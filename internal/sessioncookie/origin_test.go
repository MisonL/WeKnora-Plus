package sessioncookie

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSameOriginRequestAllowsSafeMethodsWithoutHeaders(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		req := httptest.NewRequest(method, "https://nora.example/api/v1/kb", nil)
		if !SameOriginRequest(req) {
			t.Fatalf("%s should be exempt from origin check", method)
		}
	}
}

func TestSameOriginRequestMatchesOrigin(t *testing.T) {
	cases := []struct {
		name    string
		reqURL  string
		tls     bool
		headers map[string]string
		want    bool
	}{
		{"same origin", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://nora.example"}, true},
		{"cross origin host", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://evil.example"}, false},
		{"cross origin port", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://nora.example:8443"}, false},
		{"cross site sibling", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://other.example.com"}, false},
		{"cross scheme", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "http://nora.example"}, false},
		{"explicit default port matches implicit", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://nora.example:443"}, true},
		{"explicit default port in Host matches", "https://nora.example:443/api/v1/x", true, map[string]string{"Origin": "https://nora.example"}, true},
		{"trailing dot hostname", "https://nora.example./api/v1/x", true, map[string]string{"Origin": "https://nora.example"}, true},
		{"upper-case host", "https://NORA.Example/api/v1/x", true, map[string]string{"Origin": "https://nora.example"}, true},
		{"referer fallback", "https://nora.example/api/v1/x", true, map[string]string{"Referer": "https://nora.example/platform/chat"}, true},
		{"referer cross origin", "https://nora.example/api/v1/x", true, map[string]string{"Referer": "https://evil.example/x"}, false},
		{"origin wins over referer", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "https://evil.example", "Referer": "https://nora.example/"}, false},
		{"missing headers rejected", "https://nora.example/api/v1/x", true, map[string]string{}, false},
		{"malformed origin rejected", "https://nora.example/api/v1/x", true, map[string]string{"Origin": "null"}, false},
		{"custom port matches", "https://nora.example:8443/api/v1/x", true, map[string]string{"Origin": "https://nora.example:8443"}, true},
		{"custom port mismatch", "https://nora.example:8443/api/v1/x", true, map[string]string{"Origin": "https://nora.example"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.reqURL, nil)
			if tc.tls {
				req.TLS = &tls.ConnectionState{}
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := SameOriginRequest(req); got != tc.want {
				t.Fatalf("SameOriginRequest = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSameOriginRequestRespectsTrustedProxyScheme(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/x", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://nora.example")
	if !SameOriginRequest(req) {
		t.Fatal("trusted proxy https should match https origin")
	}
	req.Header.Set("Origin", "http://nora.example")
	if SameOriginRequest(req) {
		t.Fatal("http origin must not match an https request")
	}
	// Untrusted remote peer cannot claim https.
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("Origin", "https://nora.example")
	if SameOriginRequest(req) {
		t.Fatal("untrusted proxy proto header must be ignored")
	}
}

func TestSameOriginRequestHTTPDefaults(t *testing.T) {
	req := httptest.NewRequest(http.MethodDelete, "http://nora.example:80/api/v1/x", nil)
	req.Header.Set("Origin", "http://nora.example")
	if !SameOriginRequest(req) {
		t.Fatal("implicit and explicit default http port should match")
	}
}

func TestSameOriginRequestAllowsWailsDesktopOrigin(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		headers map[string]string
		want    bool
	}{
		{"wails origin on desktop host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "wails://wails.localhost"}, true},
		{"wails referer on desktop host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Referer": "wails://wails.localhost/platform/chat"}, true},
		{"wails origin upper-case host", "http://WAILS.LOCALHOST/api/v1/auth/login", map[string]string{"Origin": "WAILS://wails.localhost"}, true},
		{"wails origin wrong host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "wails://evil.localhost"}, false},
		{"wails origin with port", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "wails://wails.localhost:1234"}, false},
		{"other scheme on desktop host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "other://wails.localhost"}, false},
		{"wails origin on web host", "https://nora.example/api/v1/auth/login", map[string]string{"Origin": "wails://wails.localhost"}, false},
		{"wails origin suffix spoof", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "wails://wails.localhost.evil.example"}, false},
		{"http origin on desktop host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "http://wails.localhost"}, true},
		{"https origin on desktop http host", "http://wails.localhost/api/v1/auth/login", map[string]string{"Origin": "https://wails.localhost"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.url, nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if got := SameOriginRequest(req); got != tc.want {
				t.Fatalf("SameOriginRequest = %v, want %v", got, tc.want)
			}
		})
	}
	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/api/v1/auth/login", nil)
	req.Header.Set("Origin", "wails://wails.localhost")
	if !SameOriginOrNonBrowser(req) {
		t.Fatal("wails desktop origin must pass the anonymous-endpoint gate")
	}
}

func TestSameOriginOrNonBrowser(t *testing.T) {
	tlsReq := func(origin string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "https://nora.example/api/v1/auth/login", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		return req
	}
	if !SameOriginOrNonBrowser(tlsReq("")) {
		t.Fatal("non-browser client without Origin must be allowed")
	}
	if !SameOriginOrNonBrowser(tlsReq("https://nora.example")) {
		t.Fatal("same-origin browser request must be allowed")
	}
	if SameOriginOrNonBrowser(tlsReq("https://evil.example.com")) {
		t.Fatal("same-site sibling origin must be rejected")
	}
	if SameOriginOrNonBrowser(tlsReq("null")) {
		t.Fatal("opaque origin must be rejected")
	}
}

func TestHasBrowserOrigin(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "https://nora.example/api/v1/auth/login", nil)
	if HasBrowserOrigin(req) {
		t.Fatal("header-less request must read as non-browser")
	}
	req.Header.Set("Origin", "https://nora.example")
	if !HasBrowserOrigin(req) {
		t.Fatal("Origin header must read as browser")
	}
	req.Header.Set("Origin", "null")
	if !HasBrowserOrigin(req) {
		t.Fatal("opaque 'null' Origin is still a browser")
	}
	req.Header.Del("Origin")
	req.Header.Set("Referer", "https://nora.example/login")
	if !HasBrowserOrigin(req) {
		t.Fatal("Referer must read as browser")
	}
	req.Header.Del("Referer")
	req.Header.Set("Origin", "   ")
	if HasBrowserOrigin(req) {
		t.Fatal("blank Origin must not read as browser")
	}
}
