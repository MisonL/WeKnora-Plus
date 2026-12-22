// Tests for the registration email-domain allowlist
// (system setting auth.allowed_email_domains).
//
// The allowlist is a self-serve hardening knob: when non-empty, both
// password registration paths (POST /auth/register and
// POST /auth/register-by-invite) reject emails whose domain is not
// listed. An empty list means "no restriction" so every existing
// deployment keeps its behaviour without touching settings.
package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// domainListSettings returns the configured allowlist for the registration
// domain key and defers to the defaults for everything else.
type domainListSettings struct {
	interfaces.SystemSettingService
	domains []string
}

func (s *domainListSettings) GetString(_ context.Context, _, _, def string) string { return def }
func (s *domainListSettings) GetBool(_ context.Context, _, _ string, def bool) bool {
	return def
}

func (s *domainListSettings) GetStringList(_ context.Context, key, _ string, def []string) []string {
	if key == "auth.allowed_email_domains" {
		return s.domains
	}
	return def
}

func TestEmailDomainAllowed(t *testing.T) {
	cases := []struct {
		name    string
		email   string
		allowed []string
		want    bool
	}{
		{"empty list allows everything", "alice@anywhere.example", nil, true},
		{"exact domain allowed", "alice@example.com", []string{"example.com"}, true},
		{"other domain rejected", "alice@evil.example", []string{"example.com"}, false},
		{"case insensitive", "alice@Example.COM", []string{"example.com"}, true},
		{"entry case and @ prefix tolerated", "alice@example.com", []string{"@Example.com"}, true},
		{"subdomain is not the listed domain", "alice@mail.example.com", []string{"example.com"}, false},
		{"suffix trick rejected", "alice@notexample.com", []string{"example.com"}, false},
		{"missing @ rejected when list set", "alice.example.com", []string{"example.com"}, false},
		{"trailing @ rejected", "alice@", []string{"example.com"}, false},
		{"multiple entries", "alice@corp.example", []string{"example.com", "corp.example"}, true},
	}
	for _, tc := range cases {
		if got := emailDomainAllowed(tc.email, tc.allowed); got != tc.want {
			t.Errorf("%s: emailDomainAllowed(%q, %v) = %v, want %v",
				tc.name, tc.email, tc.allowed, got, tc.want)
		}
	}
}

func TestRegisterRejectsEmailDomainOutsideAllowlist(t *testing.T) {
	called := false
	us := &stubRegisterUserService{
		register: func(context.Context, *types.RegisterRequest) (*types.User, error) {
			called = true
			return &types.User{ID: "u1"}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, &domainListSettings{domains: []string{"example.com"}}, nil)

	body := validRegisterBody()
	body["email"] = "alice@evil.example"
	w := doRegister(t, newRegisterTestRouter(h), body)

	if w.Code != http.StatusForbidden {
		t.Fatalf("allowlist must reject %q with 403, got %d body=%s",
			body["email"], w.Code, w.Body.String())
	}
	if called {
		t.Fatalf("UserService.Register must not run for a rejected email domain")
	}
}

func TestRegisterAllowsListedEmailDomain(t *testing.T) {
	called := false
	us := &stubRegisterUserService{
		register: func(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
			called = true
			return &types.User{ID: "u1", Email: req.Email}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, &domainListSettings{domains: []string{"example.com"}}, nil)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("listed domain must pass, got %d body=%s", w.Code, w.Body.String())
	}
	if !called {
		t.Fatalf("UserService.Register should have been invoked")
	}
}

func TestRegisterByInviteRejectsEmailDomainOutsideAllowlist(t *testing.T) {
	users := &invitedRegistrationUserService{}
	h := &AuthHandler{
		userService:      users,
		tenantService:    &invitedRegistrationTenantService{},
		invitationSvc:    &invitedRegistrationInvitationService{},
		systemSettingSvc: &domainListSettings{domains: []string{"example.com"}},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)

	body := []byte(`{"token":"invite-token","email":"alice@evil.example",` +
		`"username":"alice","password":"supersecret1"}`)
	req := httptest.NewRequest(http.MethodPost, "/auth/register-by-invite", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("invite registration with a non-listed domain must 403, got %d body=%s",
			w.Code, w.Body.String())
	}
	if users.registeredMode != "" {
		t.Fatalf("user must not be created for a rejected email domain")
	}
}
