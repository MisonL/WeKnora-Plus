package utils

import (
	"net"
	"net/http"
	"strings"
)

// TrustedProxyHTTPS reports whether the request was served over HTTPS, either
// directly (TLS) or through a loopback/private-network TLS terminator that
// recorded the original scheme in X-Forwarded-Proto.
//
// X-Forwarded-Proto is honored only when the peer address is trusted: the app
// port may be published directly, and a public client must not be able to
// claim https through a header. Secure cookies, OAuth redirect origins and
// embed origin checks all key off this value.
func TrustedProxyHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return false
	}
	return IsTrustedProxyAddr(r.RemoteAddr)
}

// IsTrustedProxyAddr reports whether remoteAddr (host or host:port) is a
// loopback or private address (RFC 1918, IPv6 ULA, IPv4-mapped variants).
func IsTrustedProxyAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}
