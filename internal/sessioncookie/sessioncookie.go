// Package sessioncookie defines the HttpOnly cookie transport for browser
// user sessions.
//
// The access token cookie is sent on every same-origin request; the refresh
// token cookie is scoped to the auth endpoints so it never rides along with
// ordinary API traffic. Both cookies are host-only (no Domain attribute),
// HttpOnly, SameSite=Lax, and Secure whenever the request reached the server
// over HTTPS (directly or through a trusted TLS-terminating proxy).
package sessioncookie

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	secutils "github.com/Tencent/WeKnora/internal/utils"
)

const (
	AccessCookieName  = "weknora_access_token"
	RefreshCookieName = "weknora_refresh_token"

	// TransportHeader is set by the browser clients that know which transport
	// they want: the web SPA sends "cookie" and the desktop shell sends
	// "bearer" (see TransportBearer). On a "cookie" request, token-issuing
	// handlers omit raw tokens from the JSON body and rely on the cookies
	// instead; on "bearer" they deliver the pair in the body and plant no
	// cookies. A client that sends no value at all (CLI, SDK, curl) keeps the
	// body-token contract, and the response still carries Set-Cookie headers:
	// Set suppresses cookies only for an explicit "bearer" request. If such a
	// client already presents a session cookie, ShouldWithholdTokens keeps
	// the raw pair out of the body.
	TransportHeader = "X-WeKnora-Session-Transport"
	TransportCookie = "cookie"
	// TransportBearer marks a request from a client that keeps its session
	// in hand (the desktop shell's in-memory pair): cookies must neither
	// authenticate the request nor be planted by the response. The Windows
	// WebView runs on http://wails.localhost — a real HTTP origin with a
	// cookie jar — so without this marker a desktop login response's
	// Set-Cookie would be stored and replayed on the next refresh; the
	// cookie-presence withholding rule would then strip the rotated pair
	// from the body and the shell would keep a dead refresh token. Claiming
	// bearer grants nothing a page script does not already need to prove
	// (a password, a body refresh token, an invite/ticket/handoff): cookie
	// credentials are ignored for such requests, so the claim cannot
	// exfiltrate a cookie session.
	TransportBearer = "bearer"

	// TakeoverHeader marks a sign-in request that takes over a logout whose
	// outcome was never observed (the client waited out its settle window).
	// The server advances the session generation before minting, so the old
	// logout — fenced on its own generation — cannot revoke the new session
	// when it arrives late.
	TakeoverHeader = "X-WeKnora-Session-Takeover"
	// TakeoverValue is the header value that requests the takeover bump.
	TakeoverValue = "takeover"

	// AccessMaxAge matches the 24h access JWT; RefreshMaxAge matches the 7d
	// refresh JWT.
	AccessMaxAge  = 24 * 60 * 60
	RefreshMaxAge = 7 * 24 * 60 * 60

	accessPath  = "/"
	refreshPath = "/api/v1/auth"
)

// AccessToken returns the access token carried by the request cookie.
func AccessToken(req *http.Request) (string, bool) {
	return cookieValue(req, AccessCookieName)
}

// RefreshToken returns the refresh token carried by the request cookie.
func RefreshToken(req *http.Request) (string, bool) {
	return cookieValue(req, RefreshCookieName)
}

func cookieValue(req *http.Request, name string) (string, bool) {
	// A bearer declaration means "this request carries its own token; do not
	// consult the cookie jar". This is what makes the bearer claim safe: a
	// page script that sets the header cannot ride an ambient cookie session
	// through the middleware, the refresh/switch/validate fallbacks, or any
	// other cookie consumer.
	if req == nil || WantsBearerTransport(req) {
		return "", false
	}
	c, err := req.Cookie(name)
	if err != nil || c == nil {
		return "", false
	}
	v := strings.TrimSpace(c.Value)
	if v == "" {
		return "", false
	}
	return v, true
}

// WantsCookieTransport reports whether the caller asked for cookie-only
// session delivery (the web SPA).
func WantsCookieTransport(req *http.Request) bool {
	if req == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(req.Header.Get(TransportHeader)), TransportCookie)
}

// WantsBearerTransport reports whether the caller declared that it carries
// its own tokens (the desktop shell) and must not be switched to, or
// hijacked by, the cookie transport.
func WantsBearerTransport(req *http.Request) bool {
	if req == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(req.Header.Get(TransportHeader)), TransportBearer)
}

// WantsSessionTakeover reports whether the sign-in request asks the server to
// advance the session generation before minting (see TakeoverHeader).
func WantsSessionTakeover(req *http.Request) bool {
	if req == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(req.Header.Get(TakeoverHeader)), TakeoverValue)
}

// ShouldWithholdTokens decides whether a token-issuing response must omit the
// raw tokens from its JSON body. Two independent signals request it, and
// either one is sufficient:
//
//   - the caller declared cookie transport (the web SPA), and
//   - the request itself carried session cookies. Browsers attach HttpOnly
//     cookies to same-origin requests automatically, so a cookie-bearing
//     request comes from a browser no matter what headers page script sets;
//     honoring only this signal would let a spoofed "desktop" claim pull raw
//     tokens into page script and defeat the HttpOnly transport.
//
// An explicit bearer declaration wins over the cookie-presence signal. That
// is safe because a bearer-declared request never authenticates with cookies
// anywhere (middleware skips the cookie channel, and the refresh, switch
// tenant, validate and session-probe handlers skip their cookie fallbacks),
// and its responses never plant cookies — so a page script that claims
// bearer gains nothing: every remaining token-issuing path requires proof it
// does not hold (a password, a body refresh token, an invite/ticket/handoff
// value). Without this exemption the Windows desktop shell, whose WebView
// runs on http://wails.localhost with a real cookie jar, would have its
// rotated tokens stripped from the refresh response and keep a dead pair.
func ShouldWithholdTokens(req *http.Request) bool {
	if WantsCookieTransport(req) {
		return true
	}
	if WantsBearerTransport(req) {
		return false
	}
	if _, ok := AccessToken(req); ok {
		return true
	}
	if _, ok := RefreshToken(req); ok {
		return true
	}
	return false
}

func secure(req *http.Request) bool {
	return secutils.TrustedProxyHTTPS(req)
}

// Set writes both session cookies. Empty values are skipped, and nothing is
// planted for a caller that declared bearer transport: the desktop shell
// keeps its tokens in hand, and a Set-Cookie on its responses would store a
// session credential in the WebView's cookie jar (a real HTTP origin on
// Windows) that the shell never uses and must not replay.
func Set(c *gin.Context, accessToken, refreshToken string) {
	if c == nil {
		return
	}
	if WantsBearerTransport(c.Request) {
		return
	}
	setSessionCookies(c, accessToken, refreshToken)
}

// SetForced writes both session cookies even when the request declared bearer
// transport. Token-issuing endpoints whose credential is readable by page
// script (the OIDC hand-off and CAS ticket in URL fragments, the invite token
// in a share link) use it to fall back to the HttpOnly cookie transport: a
// browser request that spoofs the bearer declaration must not receive the
// pair in the body, so the cookie becomes the only delivery channel left.
// Callers must gate it on a non-desktop decision; the desktop shell proves
// itself and keeps the body delivery instead.
func SetForced(c *gin.Context, accessToken, refreshToken string) {
	if c == nil {
		return
	}
	setSessionCookies(c, accessToken, refreshToken)
}

func setSessionCookies(c *gin.Context, accessToken, refreshToken string) {
	sec := secure(c.Request)
	c.SetSameSite(http.SameSiteLaxMode)
	if accessToken != "" {
		c.SetCookie(AccessCookieName, accessToken, AccessMaxAge, accessPath, "", sec, true)
	}
	if refreshToken != "" {
		c.SetCookie(RefreshCookieName, refreshToken, RefreshMaxAge, refreshPath, "", sec, true)
	}
}

// Clear expires both session cookies.
func Clear(c *gin.Context) {
	if c == nil {
		return
	}
	sec := secure(c.Request)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(AccessCookieName, "", -1, accessPath, "", sec, true)
	c.SetCookie(RefreshCookieName, "", -1, refreshPath, "", sec, true)
}
