package sessioncookie

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// isSafeHTTPMethod reports whether a method is exempt from the cookie
// same-origin check.
func isSafeHTTPMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

// SameOriginRequest reports whether a cookie-authenticated request with an
// unsafe method comes from the application's own origin.
//
// The browser sends the cookies of the request that made it; SameSite=Lax
// already stops most cross-site unsafe requests, but same-site sibling
// origins (a subdomain, another port on the same site) still reach the
// server. This check is the second line.
//
// Rules:
//   - safe methods (GET/HEAD/OPTIONS) are always allowed;
//   - the browser-supplied Origin is authoritative; without it, the Referer
//     supplies the origin;
//   - a cookie-authenticated unsafe request with neither header is rejected.
//     Browsers always send Origin on unsafe fetch/XHR calls; non-browser
//     clients holding a session cookie must present one (or use Bearer,
//     which is not cookie-authenticated and skips this check);
//   - scheme, host and effective port are compared after normalization:
//     hostnames are lower-cased and stripped of a trailing dot, default
//     ports (80/443) are implied so an explicit default port matches;
//   - the expected scheme follows the request itself: TLS terminates either
//     directly or at a trusted proxy that recorded X-Forwarded-Proto.
func SameOriginRequest(req *http.Request) bool {
	if req == nil {
		return false
	}
	if isSafeHTTPMethod(req.Method) {
		return true
	}
	scheme := "http"
	if secutils.TrustedProxyHTTPS(req) {
		scheme = "https"
	}
	want, ok := normalizeOrigin(scheme, req.Host)
	got, gotOK := requestOrigin(req)
	// macOS/Linux Wails serves the page from wails://wails.localhost and the
	// desktop API proxy keeps that Host on all other routes. Only that exact
	// page origin is a same-origin match here; any other custom scheme
	// claiming the host stays rejected.
	if !gotOK && strings.EqualFold(requestHost(req.Host), desktopPageHost) &&
		desktopPageOrigin(firstHeaderValue(req.Header.Get("Origin"), req.Header.Get("Referer"))) {
		return true
	}
	if !ok || !gotOK {
		return false
	}
	return got == want
}

func requestHost(hostport string) string {
	host := strings.TrimSpace(hostport)
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		return parsed
	}
	return host
}

func firstHeaderValue(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// requestOrigin extracts the normalized origin of a request from its Origin
// header, falling back to Referer. Returns false when neither is usable.
func requestOrigin(req *http.Request) (string, bool) {
	if origin := strings.TrimSpace(req.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "", false
		}
		return normalizeOrigin(u.Scheme, u.Host)
	}
	if ref := strings.TrimSpace(req.Header.Get("Referer")); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "", false
		}
		return normalizeOrigin(u.Scheme, u.Host)
	}
	return "", false
}

const desktopPageScheme = "wails"
const desktopPageHost = "wails.localhost"

// desktopPageOrigin reports whether the value is the Wails WebView's own
// page origin on macOS/Linux. The desktop API proxy forwards requests with
// Host=wails.localhost, so this is the only custom-scheme origin that may
// match this host: a page on any other scheme must not pass an origin check
// by claiming the desktop host.
func desktopPageOrigin(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	// Host must be the bare desktop host: an explicit port would make this
	// a different origin than the page the WebView actually loads.
	return strings.EqualFold(u.Scheme, desktopPageScheme) &&
		strings.EqualFold(u.Host, desktopPageHost)
}

// normalizeOrigin returns scheme://host[:port] in canonical form, or false
// when the scheme/host pair is not a plain http(s) origin.
func normalizeOrigin(scheme, hostport string) (string, bool) {
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.TrimSpace(hostport)
	if host == "" {
		return "", false
	}
	// url.Parse on a bare host:port pair supplies the same default-port and
	// IPv6 handling as a full URL.
	u, err := url.Parse(scheme + "://" + host)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", false
	}
	name := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if strings.Contains(name, ":") {
		// IPv6 literal
		name = "[" + name + "]"
	}
	return scheme + "://" + name + ":" + port, true
}

// SameOriginOrNonBrowser reports whether a request that may write session
// cookies came from our own origin or from a non-browser client.
//
// Anonymous endpoints (login, CAS exchange, invite registration, refresh with
// a body token) are reachable by CLI/SDK callers that send neither Origin nor
// Referer; for them the cookie is harmless. A browser unsafe request always
// carries Origin (even cross-site form posts), so when either header is
// present it must match the request origin exactly, with the same
// normalization as SameOriginRequest. This closes login CSRF from a
// same-site sibling origin while keeping API clients working.
func SameOriginOrNonBrowser(req *http.Request) bool {
	if req == nil {
		return false
	}
	if isSafeHTTPMethod(req.Method) {
		return true
	}
	if !HasBrowserOrigin(req) {
		return true
	}
	return SameOriginRequest(req)
}

// HasBrowserOrigin reports whether the request carries a browser-supplied
// Origin (or, as fallback, Referer). Browsers send these on unsafe requests —
// a sandboxed document sends the literal "null" origin — while non-browser
// API clients send neither. Token-issuing endpoints that accept a credential
// page script can read use this to tell a browser caller (which must go
// through HttpOnly cookies) from an API client (which may keep the body-token
// contract).
func HasBrowserOrigin(req *http.Request) bool {
	if req == nil {
		return false
	}
	return strings.TrimSpace(req.Header.Get("Origin")) != "" ||
		strings.TrimSpace(req.Header.Get("Referer")) != ""
}
