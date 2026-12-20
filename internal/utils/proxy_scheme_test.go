package utils

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedProxyHTTPS(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		header     string
		want       bool
	}{
		{"direct TLS", "203.0.113.9:4443", "", true},
		{"loopback header", "127.0.0.1:5000", "https", true},
		{"private v4 header", "172.18.0.1:5000", "https", true},
		{"private v4 mapped v6 header", "[::ffff:10.1.2.3]:5000", "https", true},
		{"IPv6 ULA header", "[fd00::1]:5000", "https", true},
		{"public peer cannot claim https", "203.0.113.9:5000", "https", false},
		{"public peer http header", "203.0.113.9:5000", "http", false},
		{"no header", "10.0.0.5:5000", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.name == "direct TLS" {
				req.TLS = &tls.ConnectionState{}
			}
			req.RemoteAddr = tc.remoteAddr
			if tc.header != "" {
				req.Header.Set("X-Forwarded-Proto", tc.header)
			}
			if got := TrustedProxyHTTPS(req); got != tc.want {
				t.Fatalf("TrustedProxyHTTPS() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsTrustedProxyAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:1":          true,
		"[::1]:1":              true,
		"192.168.1.10:80":      true,
		"[fc00::5]:80":         true,
		"8.8.8.8:53":           false,
		"":                     false,
		"not-an-ip":            false,
		"2001:4860:4860::8888": false,
	} {
		if got := IsTrustedProxyAddr(addr); got != want {
			t.Fatalf("IsTrustedProxyAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestIsTrustedProxyAddrHonorsTrustedProxiesEnv(t *testing.T) {
	t.Setenv("WEKNORA_TRUSTED_PROXIES", "100.64.0.0/10, 2001:db8::/32, 192.0.2.7")
	for addr, want := range map[string]bool{
		"100.64.1.2:1234":   true,
		"[2001:db8::5]:443": true,
		"192.0.2.7:8080":    true,
		"10.0.0.1:80":       false, // the configured list replaces the defaults
		"127.0.0.1:1":       false,
		"8.8.8.8:53":        false,
	} {
		if got := IsTrustedProxyAddr(addr); got != want {
			t.Fatalf("IsTrustedProxyAddr(%q) = %v, want %v", addr, got, want)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "100.64.1.2:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	if !TrustedProxyHTTPS(req) {
		t.Fatal("a listed proxy range must be trusted for X-Forwarded-Proto")
	}
}

func TestIsTrustedProxyAddrExplicitEmptyTrustsNoProxy(t *testing.T) {
	t.Setenv("WEKNORA_TRUSTED_PROXIES", "")
	for _, addr := range []string{"127.0.0.1:1", "10.0.0.1:80", "100.64.1.2:1"} {
		if IsTrustedProxyAddr(addr) {
			t.Fatalf("IsTrustedProxyAddr(%q) = true, want false with an explicit empty list", addr)
		}
	}
}
