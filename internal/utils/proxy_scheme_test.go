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
