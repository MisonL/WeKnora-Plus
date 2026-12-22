// Package handler — auth_email_domain.go implements the registration
// email-domain allowlist (system setting auth.allowed_email_domains).
//
// When the allowlist is non-empty, the password registration paths only
// accept emails whose domain matches an entry exactly (case-insensitive,
// a leading "@" on the entry is tolerated). An empty list means no
// restriction, which keeps every deployment's behaviour unchanged until
// an operator opts in. Admin-created users and OIDC provisioning do not
// pass through these handlers and are intentionally unaffected.
package handler

import (
	"context"
	"strings"
)

// allowedEmailDomainsKey is the system-settings registry key backing
// the allowlist. The ENV fallback (AUTH_ALLOWED_EMAIL_DOMAINS) mirrors
// the registry entry so deployments can pin it without DB writes.
const allowedEmailDomainsKey = "auth.allowed_email_domains"

// resolveAllowedEmailDomains returns the configured allowlist (nil when
// no settings service is wired, e.g. legacy test fixtures).
func (h *AuthHandler) resolveAllowedEmailDomains(ctx context.Context) []string {
	if h.systemSettingSvc == nil {
		return nil
	}
	return h.systemSettingSvc.GetStringList(ctx, allowedEmailDomainsKey, "AUTH_ALLOWED_EMAIL_DOMAINS", nil)
}

// emailDomainAllowed reports whether email passes the allowlist.
// Exact domain match only: "example.com" does not admit
// "mail.example.com" or "notexample.com". Subdomains must be listed
// explicitly so a typo cannot widen the allowlist.
func emailDomainAllowed(email string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(email[at+1:]))
	for _, entry := range allowed {
		entry = strings.ToLower(strings.TrimSpace(entry))
		entry = strings.TrimPrefix(entry, "@")
		if entry != "" && domain == entry {
			return true
		}
	}
	return false
}
