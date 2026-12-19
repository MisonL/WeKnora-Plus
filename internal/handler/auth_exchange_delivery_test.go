package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
)

// A browser request can set any header, including the bearer declaration and
// an Origin that matches. The CAS ticket is readable from the URL fragment by
// script on the page, so such a caller must receive HttpOnly cookies only.
func TestCASExchangeSpoofedBearerClaimGetsCookiesNotBody(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{
		Success:      true,
		Token:        "access",
		RefreshToken: "refresh",
		User:         &types.User{ID: "u1", Email: "alice@example.com"},
	}}
	h := casHandler(us)
	body, _ := json.Marshal(map[string]string{"jwt": signHS256(t, "shared-secret", casClaims())})
	req := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/cas/exchange", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://nora.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	newCASExchangeRouter(h).ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := decoded["token"]; ok {
		t.Fatalf("spoofed bearer claim received body token: %v", decoded)
	}
	if _, ok := decoded["refresh_token"]; ok {
		t.Fatalf("spoofed bearer claim received body refresh token: %v", decoded)
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	refresh := responseCookie(t, w, sessioncookie.RefreshCookieName)
	if access == nil || access.Value != "access" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v", access)
	}
	if refresh == nil || refresh.Value != "refresh" || !refresh.HttpOnly {
		t.Fatalf("refresh cookie = %+v", refresh)
	}
}

// A non-browser client (no Origin/Referer) keeps the body-token contract.
func TestCASExchangeNonBrowserClientKeepsBodyTokens(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{
		Success:      true,
		Token:        "access",
		RefreshToken: "refresh",
		User:         &types.User{ID: "u1", Email: "alice@example.com"},
	}}
	h := casHandler(us)
	body, _ := json.Marshal(map[string]string{"jwt": signHS256(t, "shared-secret", casClaims())})
	w := postVerificationJSON(t, newCASExchangeRouter(h), "/auth/cas/exchange", string(body))

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded["token"] != "access" || decoded["refresh_token"] != "refresh" {
		t.Fatalf("API client lost body tokens: %v", decoded)
	}
}

func newInviteDeliveryRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)
	return r
}

// The invite token arrives in the share-link URL, so script on the page can
// read it: a bearer declaration must not turn the registration response into
// a token handout.
func TestRegisterByInviteSpoofedBearerClaimGetsCookiesNotBody(t *testing.T) {
	users := &invitedRegistrationUserService{}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &invitedRegistrationInvitationService{},
	}
	body := []byte(`{"token":"invite-token","email":"alice@example.com","username":"alice","password":"supersecret1"}`)
	req := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/register-by-invite", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://nora.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	newInviteDeliveryRouter(h).ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := decoded["token"]; ok {
		t.Fatalf("spoofed bearer claim received body token: %v", decoded)
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	if access == nil || access.Value != "access" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v", access)
	}
}

func TestRegisterByInviteNonBrowserClientKeepsBodyTokens(t *testing.T) {
	users := &invitedRegistrationUserService{}
	h := &AuthHandler{
		userService:   users,
		tenantService: &invitedRegistrationTenantService{},
		invitationSvc: &invitedRegistrationInvitationService{},
	}
	body := []byte(`{"token":"invite-token","email":"alice@example.com","username":"alice","password":"supersecret1"}`)
	w := postVerificationJSON(t, newInviteDeliveryRouter(h), "/auth/register-by-invite", string(body))

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded["token"] != "access" || decoded["refresh_token"] != "refresh" {
		t.Fatalf("API client lost body tokens: %v", decoded)
	}
}
