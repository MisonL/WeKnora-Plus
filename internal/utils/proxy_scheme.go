package utils

import (
	"net"
	"net/http"
	"os"
	"strings"
)

// TrustedProxyHTTPS reports whether the request was served over HTTPS, either
// directly (TLS) or through a trusted TLS terminator that recorded the original
// scheme in X-Forwarded-Proto.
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
// trusted TLS-terminating proxy. By default that is a loopback or private
// address (RFC 1918, IPv6 ULA, IPv4-mapped variants). When
// WEKNORA_TRUSTED_PROXIES is set — the same comma-separated CIDR/IP list gin
// trusts for X-Forwarded-For — only those entries are trusted, and an
// explicitly empty value trusts no proxy at all. A terminator whose peer
// address falls outside the defaults (CGNAT, a public or IPv6 GUA load
// balancer) therefore works by listing its range there instead of being
// refused.
func IsTrustedProxyAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if networks, configured := trustedProxyNetworksFromEnv(); configured {
		for _, network := range networks {
			if network.Contains(ip) {
				return true
			}
		}
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// trustedProxyNetworksFromEnv parses WEKNORA_TRUSTED_PROXIES. The bool reports
// whether the variable is set at all: an explicitly empty value means "trust
// no proxy", which is different from "use the default ranges".
func trustedProxyNetworksFromEnv() ([]*net.IPNet, bool) {
	raw, ok := os.LookupEnv("WEKNORA_TRUSTED_PROXIES")
	if !ok {
		return nil, false
	}
	var networks []*net.IPNet
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			networks = append(networks, network)
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	return networks, true
}
