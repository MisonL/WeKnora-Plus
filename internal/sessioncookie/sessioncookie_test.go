package sessioncookie

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func newRecorderContext(req *http.Request) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	return c, w
}

func findCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func TestSetWritesHardenedCookies(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://nora.example/api/v1/auth/login", nil)
	req.TLS = &tls.ConnectionState{}
	c, w := newRecorderContext(req)

	Set(c, "access-token", "refresh-token")

	access := findCookie(t, w, AccessCookieName)
	if access == nil {
		t.Fatal("access cookie not set")
	}
	if access.Value != "access-token" || !access.HttpOnly || !access.Secure ||
		access.SameSite != http.SameSiteLaxMode || access.Path != "/" || access.MaxAge != AccessMaxAge {
		t.Fatalf("unexpected access cookie: %+v", access)
	}
	if access.Domain != "" {
		t.Fatalf("access cookie must be host-only, got domain %q", access.Domain)
	}

	refresh := findCookie(t, w, RefreshCookieName)
	if refresh == nil {
		t.Fatal("refresh cookie not set")
	}
	if refresh.Value != "refresh-token" || !refresh.HttpOnly || !refresh.Secure ||
		refresh.SameSite != http.SameSiteLaxMode || refresh.Path != "/api/v1/auth" || refresh.MaxAge != RefreshMaxAge {
		t.Fatalf("unexpected refresh cookie: %+v", refresh)
	}
}

func TestSetSecureFollowsTrustedProxy(t *testing.T) {
	// Plain HTTP request from an untrusted peer: Secure must be off so local
	// http deployments keep working.
	req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/auth/login", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	c, w := newRecorderContext(req)
	Set(c, "a", "r")
	if ck := findCookie(t, w, AccessCookieName); ck == nil || ck.Secure {
		t.Fatalf("plain http access cookie must not be Secure: %+v", ck)
	}

	// HTTPS recorded by a trusted proxy in front of the app.
	req = httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/auth/login", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-Proto", "https")
	c, w = newRecorderContext(req)
	Set(c, "a", "r")
	if ck := findCookie(t, w, AccessCookieName); ck == nil || !ck.Secure {
		t.Fatalf("proxied https access cookie must be Secure: %+v", ck)
	}
}

// TestSetSkipsBearerTransport pins the bearer-transport contract: a request
// that declared bearer gets no session cookies planted. The Windows desktop
// shell's WebView has a real cookie jar, so a Set-Cookie on its responses
// would store a credential the shell never uses — and replay it on the next
// refresh. Headerless API clients keep their legacy Set-Cookie behavior.
func TestSetSkipsBearerTransport(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/auth/login", nil)
	req.Header.Set(TransportHeader, TransportBearer)
	c, w := newRecorderContext(req)
	Set(c, "a", "r")
	if ck := findCookie(t, w, AccessCookieName); ck != nil {
		t.Fatalf("access cookie planted for bearer-transport request: %+v", ck)
	}
	if ck := findCookie(t, w, RefreshCookieName); ck != nil {
		t.Fatalf("refresh cookie planted for bearer-transport request: %+v", ck)
	}

	req = httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/auth/login", nil)
	c, w = newRecorderContext(req)
	Set(c, "a", "r")
	if ck := findCookie(t, w, AccessCookieName); ck == nil {
		t.Fatal("headerless request must still receive session cookies")
	}
}

func TestClearExpiresBothCookies(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/auth/logout", nil)
	c, w := newRecorderContext(req)
	Clear(c)

	for _, name := range []string{AccessCookieName, RefreshCookieName} {
		ck := findCookie(t, w, name)
		if ck == nil {
			t.Fatalf("%s cookie missing on clear", name)
		}
		if ck.MaxAge >= 0 || ck.Value != "" {
			t.Fatalf("%s cookie not expired: %+v", name, ck)
		}
		if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
			t.Fatalf("%s cookie lost hardening on clear: %+v", name, ck)
		}
	}
	if ck := findCookie(t, w, RefreshCookieName); ck.Path != "/api/v1/auth" {
		t.Fatalf("refresh cookie clear path = %q, want /api/v1/auth", ck.Path)
	}
}

func TestReadTokensAndTransport(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, ok := AccessToken(req); ok {
		t.Fatal("missing access cookie must not be reported")
	}
	if _, ok := RefreshToken(req); ok {
		t.Fatal("missing refresh cookie must not be reported")
	}
	req.AddCookie(&http.Cookie{Name: AccessCookieName, Value: "a"})
	req.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: "r"})
	if got, ok := AccessToken(req); !ok || got != "a" {
		t.Fatalf("AccessToken = %q, %v", got, ok)
	}
	if got, ok := RefreshToken(req); !ok || got != "r" {
		t.Fatalf("RefreshToken = %q, %v", got, ok)
	}

	if WantsCookieTransport(req) {
		t.Fatal("no transport header must not request cookie transport")
	}
	req.Header.Set(TransportHeader, TransportCookie)
	if !WantsCookieTransport(req) {
		t.Fatal("cookie transport header not detected")
	}
	req.Header.Set(TransportHeader, "bearer")
	if WantsCookieTransport(req) {
		t.Fatal("unrelated transport value must not request cookie transport")
	}
	if !WantsBearerTransport(req) {
		t.Fatal("bearer transport header not detected")
	}
}

// TestBearerDeclarationIgnoresCookies pins the other half of the bearer
// contract: a request that declares bearer keeps its credential in hand, so
// cookies on it are neither read as tokens nor treated as a cookie-session
// signal. This is what lets the request receive raw tokens in the body
// without handing page script a way around the HttpOnly transport.
func TestBearerDeclarationIgnoresCookies(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.AddCookie(&http.Cookie{Name: AccessCookieName, Value: "a"})
	req.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: "r"})
	req.Header.Set(TransportHeader, TransportBearer)

	if got, ok := AccessToken(req); ok {
		t.Fatalf("bearer request must not read the access cookie, got %q", got)
	}
	if got, ok := RefreshToken(req); ok {
		t.Fatalf("bearer request must not read the refresh cookie, got %q", got)
	}
	if ShouldWithholdTokens(req) {
		t.Fatal("bearer request must keep raw tokens in the body even with cookies attached")
	}
}

func TestShouldWithholdTokens(t *testing.T) {
	withCookies := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.AddCookie(&http.Cookie{Name: AccessCookieName, Value: "a"})
		req.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: "r"})
		return req
	}

	// Cookie transport always withholds, cookies or not.
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set(TransportHeader, TransportCookie)
	if !ShouldWithholdTokens(req) {
		t.Fatal("cookie transport must withhold tokens")
	}
	// Cookies present and no declaration: withhold, so a script cannot fake
	// a bearer claim away by simply omitting the header.
	if !ShouldWithholdTokens(withCookies()) {
		t.Fatal("cookie-bearing request without declaration must withhold tokens")
	}
	// Plain API client: body tokens stay.
	if ShouldWithholdTokens(httptest.NewRequest(http.MethodPost, "/", nil)) {
		t.Fatal("bare API request must receive body tokens")
	}
}

func TestBlankCookieValueIgnored(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: AccessCookieName, Value: "   "})
	if _, ok := AccessToken(req); ok {
		t.Fatal("blank cookie value must be ignored")
	}
}

// SetForced is the fallback for endpoints whose URL-visible credential a page
// script can read: even a request that declared bearer must receive the
// HttpOnly cookie so a spoofed declaration cannot be left with no credential.
func TestSetForcedPlantsCookiesForBearerTransport(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://nora.example/api/v1/auth/oidc/exchange", nil)
	req.TLS = &tls.ConnectionState{}
	req.Header.Set(TransportHeader, TransportBearer)
	c, w := newRecorderContext(req)
	Set(c, "a", "r")
	if ck := findCookie(t, w, AccessCookieName); ck != nil {
		t.Fatalf("Set must still skip bearer transport: %+v", ck)
	}
	c, w = newRecorderContext(req)
	SetForced(c, "a", "r")
	access := findCookie(t, w, AccessCookieName)
	if access == nil || access.Value != "a" || !access.HttpOnly || !access.Secure {
		t.Fatalf("forced access cookie = %+v", access)
	}
	refresh := findCookie(t, w, RefreshCookieName)
	if refresh == nil || refresh.Value != "r" || !refresh.HttpOnly || refresh.Path != "/api/v1/auth" {
		t.Fatalf("forced refresh cookie = %+v", refresh)
	}
}
