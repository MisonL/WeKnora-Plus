package middleware

import "testing"

// The global Auth middleware lets anonymous callers reach only the listed
// auth surfaces. CAS exchange and the email-verification endpoints run before
// any session exists; dropping them from this table 401s the whole flow
// (a logged-out user following a mailed link, or an SSO ticket exchange).
func TestNoAuthAPIPublicAuthSurfaces(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/auth/cas/exchange"},
		{"POST", "/api/v1/auth/verify-email"},
		{"POST", "/api/v1/auth/resend-verification"},
		{"POST", "/api/v1/auth/login"},
		{"POST", "/api/v1/auth/forgot-password"},
		{"POST", "/api/v1/auth/reset-password"},
	} {
		if !isNoAuthAPI(tc.path, tc.method) {
			t.Errorf("%s %s must be reachable without a session", tc.method, tc.path)
		}
	}
	if isNoAuthAPI("/api/v1/auth/verify-email", "GET") {
		t.Error("only POST may exchange a verification token")
	}
	if isNoAuthAPI("/api/v1/auth/cas/exchange", "GET") {
		t.Error("only POST may exchange a CAS ticket")
	}
}
