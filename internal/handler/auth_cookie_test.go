package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

type cookieTestUserService struct {
	interfaces.UserService

	loginResp *types.LoginResponse
	loginErr  error

	refreshAccess    string
	refreshRefresh   string
	refreshErr       error
	refreshCalled    string
	refreshCallCount int

	logoutTokens []string
	logoutErr    error
	// logoutErrs overrides logoutErr per presented token.
	logoutErrs map[string]error
	// logoutNoops marks tokens whose logout is a fenced no-op (valid token,
	// generation already moved on: revoked=false, err=nil).
	logoutNoops map[string]bool

	validTokens map[string]*types.User

	switchResp        *types.LoginResponse
	switchErr         error
	switchRefreshUsed string
	switchCalls       int
}

func (s *cookieTestUserService) Login(_ context.Context, _ *types.LoginRequest) (*types.LoginResponse, error) {
	if s.loginErr != nil {
		return nil, s.loginErr
	}
	return s.loginResp, nil
}

func (s *cookieTestUserService) RefreshToken(_ context.Context, token string) (string, string, error) {
	s.refreshCallCount++
	s.refreshCalled = token
	if s.refreshErr != nil {
		return "", "", s.refreshErr
	}
	return s.refreshAccess, s.refreshRefresh, nil
}

func (s *cookieTestUserService) Logout(_ context.Context, token string) (bool, error) {
	s.logoutTokens = append(s.logoutTokens, token)
	if err, ok := s.logoutErrs[token]; ok {
		return false, err
	}
	if s.logoutErr != nil {
		return false, s.logoutErr
	}
	if s.logoutNoops[token] {
		return false, nil
	}
	return true, nil
}

func (s *cookieTestUserService) ValidateToken(_ context.Context, token string) (*types.User, uint64, error) {
	if u, ok := s.validTokens[token]; ok {
		return u, u.TenantID, nil
	}
	return nil, 0, errors.New("invalid token")
}

func (s *cookieTestUserService) GetCurrentUser(ctx context.Context) (*types.User, error) {
	u, ok := ctx.Value(types.UserContextKey).(*types.User)
	if !ok || u == nil {
		return nil, errors.New("user not found in context")
	}
	return u, nil
}

func (s *cookieTestUserService) SwitchTenant(
	_ context.Context, _ *types.User, _ uint64, currentRefreshToken string,
) (*types.LoginResponse, error) {
	s.switchCalls++
	s.switchRefreshUsed = currentRefreshToken
	if s.switchErr != nil {
		return nil, s.switchErr
	}
	return s.switchResp, nil
}

func newCookieTestRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/login", h.Login)
	r.POST("/auth/refresh", h.RefreshToken)
	r.POST("/auth/logout", h.Logout)
	r.POST("/auth/switch-tenant", h.SwitchTenant)
	r.GET("/auth/session", h.GetSessionStatus)
	r.GET("/auth/validate", h.ValidateToken)
	return r
}

func responseCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func loginTestResponse() *types.LoginResponse {
	return &types.LoginResponse{
		Success:      true,
		Message:      "Login successful",
		User:         &types.User{ID: "u1", Email: "u1@example.com", TenantID: 7, IsActive: true},
		Token:        "access-1",
		RefreshToken: "refresh-1",
	}
}

func TestLoginCookieTransportSetsCookiesAndHidesBodyTokens(t *testing.T) {
	svc := &cookieTestUserService{loginResp: loginTestResponse()}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportCookie)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "access-1") || strings.Contains(w.Body.String(), "refresh-1") {
		t.Fatalf("cookie-transport login leaked tokens into body: %s", w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if _, ok := body["token"]; ok {
		t.Fatalf("token field must be omitted: %v", body)
	}
	if _, ok := body["refresh_token"]; ok {
		t.Fatalf("refresh_token field must be omitted: %v", body)
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	if access == nil || access.Value != "access-1" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v, want HttpOnly access-1", access)
	}
	refresh := responseCookie(t, w, sessioncookie.RefreshCookieName)
	if refresh == nil || refresh.Value != "refresh-1" || !refresh.HttpOnly {
		t.Fatalf("refresh cookie = %+v, want HttpOnly refresh-1", refresh)
	}
}

func TestLoginAPIResponseKeepsTokensInBody(t *testing.T) {
	svc := &cookieTestUserService{loginResp: loginTestResponse()}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["token"] != "access-1" || body["refresh_token"] != "refresh-1" {
		t.Fatalf("API login response lost tokens: %v", body)
	}
	if responseCookie(t, w, sessioncookie.AccessCookieName) == nil {
		t.Fatal("login must set cookies even for API responses")
	}
}

// The desktop shell declares bearer transport: it receives raw tokens in the
// body and the response must not plant session cookies in its WebView jar
// (a real HTTP origin on Windows) — otherwise the next refresh would carry
// those cookies and lose the rotated pair from the body.
func TestLoginBearerTransportKeepsBodyTokensAndPlantsNoCookies(t *testing.T) {
	svc := &cookieTestUserService{loginResp: loginTestResponse()}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["token"] != "access-1" || body["refresh_token"] != "refresh-1" {
		t.Fatalf("bearer login response lost tokens: %v", body)
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w, name); ck != nil {
			t.Fatalf("bearer login must not plant %s: %+v", name, ck)
		}
	}
}

// A bearer-declared refresh must not fall back to session cookies: the
// refresh cookie is ignored, so a page script claiming bearer gains nothing.
// With the body token it gets the legacy body-token response, cookie-free.
func TestRefreshBearerTransportIgnoresCookies(t *testing.T) {
	svc := &cookieTestUserService{refreshAccess: "access-2", refreshRefresh: "refresh-2"}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "cookie-refresh"})
	req.Header.Set("Origin", "http://wails.localhost")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bearer refresh with only a cookie must 401, got %d (body=%s)", w.Code, w.Body.String())
	}
	if svc.refreshCallCount != 0 {
		t.Fatal("bearer refresh must not consult the refresh cookie")
	}

	req2 := httptest.NewRequest(http.MethodPost, "http://wails.localhost/auth/refresh",
		strings.NewReader(`{"refreshToken":"body-refresh"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "http://wails.localhost")
	req2.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	req2.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "cookie-refresh"})
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("body-token bearer refresh status = %d, want 200 (body=%s)", w2.Code, w2.Body.String())
	}
	if svc.refreshCalled != "body-refresh" {
		t.Fatalf("service called with %q, want body-refresh", svc.refreshCalled)
	}
	var body map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["access_token"] != "access-2" || body["refresh_token"] != "refresh-2" {
		t.Fatalf("bearer refresh response lost tokens: %v", body)
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w2, name); ck != nil {
			t.Fatalf("bearer refresh must not plant %s: %+v", name, ck)
		}
	}
}

func TestRefreshFromCookieRotatesCookiesWithoutBodyTokens(t *testing.T) {
	svc := &cookieTestUserService{refreshAccess: "access-2", refreshRefresh: "refresh-2"}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if svc.refreshCalled != "refresh-1" {
		t.Fatalf("service called with %q, want refresh-1", svc.refreshCalled)
	}
	if strings.Contains(w.Body.String(), "access-2") || strings.Contains(w.Body.String(), "refresh-2") {
		t.Fatalf("cookie refresh leaked tokens into body: %s", w.Body.String())
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	if access == nil || access.Value != "access-2" {
		t.Fatalf("access cookie not rotated: %+v", access)
	}
	refresh := responseCookie(t, w, sessioncookie.RefreshCookieName)
	if refresh == nil || refresh.Value != "refresh-2" {
		t.Fatalf("refresh cookie not rotated: %+v", refresh)
	}
}

func TestRefreshWithBodyTokenKeepsLegacyResponse(t *testing.T) {
	svc := &cookieTestUserService{refreshAccess: "access-2", refreshRefresh: "refresh-2"}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh",
		strings.NewReader(`{"refreshToken":"body-refresh"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if svc.refreshCalled != "body-refresh" {
		t.Fatalf("service called with %q, want body-refresh", svc.refreshCalled)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["access_token"] != "access-2" || body["refresh_token"] != "refresh-2" {
		t.Fatalf("legacy refresh response lost tokens: %v", body)
	}
}

func TestRefreshFromCookieFailureLeavesCookiesAlone(t *testing.T) {
	svc := &cookieTestUserService{refreshErr: errors.New("refresh token is revoked")}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "dead"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	// A losing concurrent refresh must not expire the winner's rotated cookie
	// with an expiring Set-Cookie; cookie cleanup happens on client logout.
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w, name); ck != nil {
			t.Fatalf("failed refresh must not touch %s: %+v", name, ck)
		}
	}
}

func TestRefreshFromCookieRequiresSameOrigin(t *testing.T) {
	svc := &cookieTestUserService{refreshAccess: "access-2", refreshRefresh: "refresh-2"}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if svc.refreshCallCount != 0 {
		t.Fatal("cross-origin cookie refresh must not reach the service")
	}

	// Missing Origin and Referer is also rejected for the cookie path.
	req2 := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	req2.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 without origin headers", w2.Code)
	}

	// Same-origin browser refresh still works.
	req3 := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	req3.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req3.Header.Set("Origin", "http://nora.example")
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w3.Code, w3.Body.String())
	}
}

func TestRefreshWithoutAnyTokenIsUnauthorized(t *testing.T) {
	svc := &cookieTestUserService{}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/refresh", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if svc.refreshCallCount != 0 {
		t.Fatal("service must not be called without a refresh token")
	}
}

func TestLogoutRevokesCookieTokenAndClearsCookies(t *testing.T) {
	svc := &cookieTestUserService{}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "access-1"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if len(svc.logoutTokens) != 1 || svc.logoutTokens[0] != "access-1" {
		t.Fatalf("logout tokens = %v, want [access-1]", svc.logoutTokens)
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		ck := responseCookie(t, w, name)
		if ck == nil || ck.MaxAge >= 0 {
			t.Fatalf("%s must be cleared: %+v", name, ck)
		}
	}
}

func TestLogoutFallsBackToRefreshCookieWhenAccessExpired(t *testing.T) {
	svc := &cookieTestUserService{}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if len(svc.logoutTokens) != 1 || svc.logoutTokens[0] != "refresh-1" {
		t.Fatalf("logout tokens = %v, want [refresh-1]", svc.logoutTokens)
	}
}

func TestLogoutWithoutCredentialsStillClearsCookies(t *testing.T) {
	svc := &cookieTestUserService{}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if len(svc.logoutTokens) != 0 {
		t.Fatalf("logout must not call service without a token: %v", svc.logoutTokens)
	}
	if ck := responseCookie(t, w, sessioncookie.AccessCookieName); ck == nil || ck.MaxAge >= 0 {
		t.Fatalf("access cookie must still be cleared: %+v", ck)
	}
}

func TestLogoutWithCookiesRequiresSameOrigin(t *testing.T) {
	svc := &cookieTestUserService{}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "access-1"})
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if len(svc.logoutTokens) != 0 {
		t.Fatalf("cross-origin logout must not revoke tokens: %v", svc.logoutTokens)
	}

	// Missing both Origin and Referer is rejected when cookies are present.
	req2 := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req2.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 without origin headers", w2.Code)
	}

	// Bearer logout (CLI / desktop) carries no cookies and needs no origin.
	req3 := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req3.Header.Set("Authorization", "Bearer cli-token")
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for bearer logout (body=%s)", w3.Code, w3.Body.String())
	}
}

func TestLogoutTriesRefreshCookieWhenAccessRevokeFails(t *testing.T) {
	svc := &cookieTestUserService{
		logoutErrs: map[string]error{"expired-access": service.ErrInvalidAuthToken},
	}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "expired-access"})
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if len(svc.logoutTokens) != 2 || svc.logoutTokens[0] != "expired-access" || svc.logoutTokens[1] != "refresh-1" {
		t.Fatalf("logout tokens = %v, want both cookies tried", svc.logoutTokens)
	}
}

// A fenced no-op (valid token, generation already moved on) must not stop
// the candidate loop: the refresh cookie may still hold a live session.
func TestLogoutContinuesPastFencedNoOpToRefreshCookie(t *testing.T) {
	svc := &cookieTestUserService{logoutNoops: map[string]bool{"stale-access": true}}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "stale-access"})
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "live-refresh"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if len(svc.logoutTokens) != 2 || svc.logoutTokens[0] != "stale-access" || svc.logoutTokens[1] != "live-refresh" {
		t.Fatalf("logout tokens = %v, want no-op access then live refresh", svc.logoutTokens)
	}
}

// A logout whose only credentials are not tokens of ours has nothing to
// revoke; being garbage is not a revocation failure, so it stays idempotent.
func TestLogoutWithOnlyInvalidTokensStaysIdempotent(t *testing.T) {
	svc := &cookieTestUserService{logoutErr: service.ErrInvalidAuthToken}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "junk"})
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "junk2"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for invalid-only logout (body=%s)", w.Code, w.Body.String())
	}
}

// When every presented credential failed to revoke for an infrastructure
// reason, the server-side session lives on. Reporting 200 would let the SPA
// settle its session marker as ended while the tokens remain valid; the
// handler must surface the failure (the cookies are expired regardless).
func TestLogoutRevocationFailureReturns503(t *testing.T) {
	svc := &cookieTestUserService{logoutErr: errors.New("database is down")}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "access-1"})
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	req.Header.Set("Origin", "http://nora.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body=%s)", w.Code, w.Body.String())
	}
	if len(svc.logoutTokens) != 2 {
		t.Fatalf("logout tokens = %v, want both candidates tried", svc.logoutTokens)
	}
	cookies := w.Result().Cookies()
	cleared := false
	for _, ck := range cookies {
		if ck.Name == sessioncookie.AccessCookieName && ck.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("session cookies not expired on failed logout: %v", cookies)
	}
}

func TestGetSessionStatus(t *testing.T) {
	svc := &cookieTestUserService{validTokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	t.Run("anonymous", func(t *testing.T) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://nora.example/auth/session", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var out SessionStatusResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out.Authenticated || out.Refreshable {
			t.Fatalf("anonymous probe = %+v", out)
		}
	})

	t.Run("valid access cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://nora.example/auth/session", nil)
		req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out SessionStatusResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if !out.Authenticated || out.Refreshable {
			t.Fatalf("authenticated probe = %+v", out)
		}
	})

	t.Run("expired access with refresh cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://nora.example/auth/session", nil)
		req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "expired"})
		req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out SessionStatusResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out.Authenticated || !out.Refreshable {
			t.Fatalf("refreshable probe = %+v", out)
		}
	})
}

func TestValidateTokenAcceptsAccessCookie(t *testing.T) {
	svc := &cookieTestUserService{validTokens: map[string]*types.User{
		"good-access": {ID: "u1", Email: "u1@example.com", TenantID: 7, IsActive: true},
	}}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/auth/validate", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"success":true`) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestSwitchTenantUsesCookieRefreshAndHidesTokens(t *testing.T) {
	svc := &cookieTestUserService{
		switchResp: &types.LoginResponse{
			Success:      true,
			User:         &types.User{ID: "u1", Email: "u1@example.com", TenantID: 7, IsActive: true},
			Token:        "access-2",
			RefreshToken: "refresh-2",
		},
	}
	h := &AuthHandler{userService: svc}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/switch-tenant", func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), types.UserContextKey,
			&types.User{ID: "u1", TenantID: 7, IsActive: true}))
		h.SwitchTenant(c)
	})

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/switch-tenant",
		strings.NewReader(`{"tenant_id":7}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportCookie)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "access-1"})
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "refresh-1"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if svc.switchRefreshUsed != "refresh-1" {
		t.Fatalf("SwitchTenant refresh token = %q, want cookie value", svc.switchRefreshUsed)
	}
	if strings.Contains(w.Body.String(), "access-2") || strings.Contains(w.Body.String(), "refresh-2") {
		t.Fatalf("switch-tenant leaked tokens into body: %s", w.Body.String())
	}
	if ck := responseCookie(t, w, sessioncookie.AccessCookieName); ck == nil || ck.Value != "access-2" {
		t.Fatalf("access cookie not updated: %+v", ck)
	}
}

type oidcCallbackStub struct {
	interfaces.UserService
	resp *types.OIDCCallbackResponse
	// validateErr, when set, makes the parked-pair liveness check fail.
	// Wrap with service.ErrSessionRejected to model a definitive rejection;
	// a plain error models an infrastructure failure.
	validateErr error
	// validated records every token presented to ValidateToken.
	validated []string
	// user and getUserErr drive the takeover branch's GetUserByID.
	user       *types.User
	getUserErr error
	// generateCalls counts takeover-branch GenerateTokens calls.
	generateCalls int
}

func (s *oidcCallbackStub) LoginWithOIDC(
	_ context.Context, _, _ string, _ types.TenantProvisioningMode, _ string,
) (*types.OIDCCallbackResponse, error) {
	return s.resp, nil
}

func (s *oidcCallbackStub) ValidateToken(_ context.Context, token string) (*types.User, uint64, error) {
	s.validated = append(s.validated, token)
	if s.validateErr != nil {
		return nil, 0, s.validateErr
	}
	return &types.User{ID: "u1", Email: "u1@example.com"}, 1, nil
}

func (s *oidcCallbackStub) GetUserByID(_ context.Context, _ string) (*types.User, error) {
	if s.getUserErr != nil {
		return nil, s.getUserErr
	}
	if s.user != nil {
		return s.user, nil
	}
	return &types.User{ID: "u1", Email: "u1@example.com", IsActive: true}, nil
}

func (s *oidcCallbackStub) GenerateTokens(_ context.Context, _ *types.User) (string, string, error) {
	s.generateCalls++
	return "access-takeover", "refresh-takeover", nil
}

func oidcResultFragment(t *testing.T, location string) map[string]any {
	t.Helper()
	marker := "#oidc_result="
	index := strings.Index(location, marker)
	if index < 0 {
		t.Fatalf("Location = %q, want an oidc_result fragment", location)
	}
	raw, err := base64.RawURLEncoding.DecodeString(location[index+len(marker):])
	if err != nil {
		t.Fatalf("decode fragment: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal fragment: %v", err)
	}
	return decoded
}

func TestOIDCCallbackParksSessionBehindHandoff(t *testing.T) {
	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce: "nonce", RedirectURI: "https://app.example/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := &oidcCallbackStub{resp: &types.OIDCCallbackResponse{
		Success:      true,
		User:         &types.User{ID: "u1", Email: "u1@example.com"},
		Token:        "access-1",
		RefreshToken: "refresh-1",
	}}
	h := &AuthHandler{
		userService: svc,
		configInfo:  &config.Config{FrontendBaseURL: "https://app.example"},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.GET("/auth/oidc/callback", h.OIDCRedirectCallback)
	r.POST("/auth/oidc/exchange", h.ExchangeOIDCHandoff)

	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=code&state="+url.QueryEscape(state), nil)
	req.AddCookie(&http.Cookie{Name: oidcNonceCookieName, Value: "nonce"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body=%s)", w.Code, w.Body.String())
	}
	// The redirect itself must not set the session cookies: the SPA writes
	// them under its cross-tab lock when it redeems the hand-off.
	for _, ck := range w.Result().Cookies() {
		if ck.Name == sessioncookie.AccessCookieName || ck.Name == sessioncookie.RefreshCookieName {
			t.Fatalf("callback must not set %s", ck.Name)
		}
	}
	fragment := oidcResultFragment(t, w.Header().Get("Location"))
	if _, ok := fragment["token"]; ok {
		t.Fatal("fragment leaked token")
	}
	if _, ok := fragment["refresh_token"]; ok {
		t.Fatal("fragment leaked refresh_token")
	}
	handoff, _ := fragment["handoff"].(string)
	if handoff == "" {
		t.Fatalf("fragment has no hand-off id: %v", fragment)
	}

	exchange := func(body string, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := exchange(`{"handoff":"`+handoff+`"}`, "https://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin exchange status = %d, want 403", rec.Code)
	}
	ok := exchange(`{"handoff":"`+handoff+`"}`, "https://app.example")
	if ok.Code != http.StatusOK {
		t.Fatalf("exchange status = %d, want 200 (body=%s)", ok.Code, ok.Body.String())
	}
	access := responseCookie(t, ok, sessioncookie.AccessCookieName)
	refresh := responseCookie(t, ok, sessioncookie.RefreshCookieName)
	if access == nil || access.Value != "access-1" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v, want HttpOnly access-1", access)
	}
	if refresh == nil || refresh.Value != "refresh-1" || !refresh.HttpOnly {
		t.Fatalf("refresh cookie = %+v, want HttpOnly refresh-1", refresh)
	}
	if strings.Contains(ok.Body.String(), "access-1") || strings.Contains(ok.Body.String(), "refresh-1") {
		t.Fatalf("exchange leaked tokens into body: %s", ok.Body.String())
	}
	if replay := exchange(`{"handoff":"`+handoff+`"}`, "https://app.example"); replay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed hand-off status = %d, want 401", replay.Code)
	}
}

// oidcExchangeFixture parks a session behind a hand-off and returns the
// router, the stub, and the hand-off id.
func oidcExchangeFixture(t *testing.T) (*gin.Engine, *oidcCallbackStub, string) {
	t.Helper()
	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce: "nonce", RedirectURI: "https://app.example/callback",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := &oidcCallbackStub{resp: &types.OIDCCallbackResponse{
		Success:      true,
		User:         &types.User{ID: "u1", Email: "u1@example.com"},
		Token:        "access-1",
		RefreshToken: "refresh-1",
	}}
	h := &AuthHandler{
		userService: svc,
		configInfo:  &config.Config{FrontendBaseURL: "https://app.example"},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.GET("/auth/oidc/callback", h.OIDCRedirectCallback)
	r.POST("/auth/oidc/exchange", h.ExchangeOIDCHandoff)

	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=code&state="+url.QueryEscape(state), nil)
	req.AddCookie(&http.Cookie{Name: oidcNonceCookieName, Value: "nonce"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (body=%s)", w.Code, w.Body.String())
	}
	fragment := oidcResultFragment(t, w.Header().Get("Location"))
	handoff, _ := fragment["handoff"].(string)
	if handoff == "" {
		t.Fatalf("fragment has no hand-off id: %v", fragment)
	}
	return r, svc, handoff
}

// The hand-off id arrives in the URL fragment, so any same-origin script can
// read it. A bare "bearer" header must therefore not deliver the pair in the
// body: a browser caller is downgraded to HttpOnly cookies, which script
// cannot read.
func TestOIDCExchangeSpoofedBearerClaimGetsCookiesNotBody(t *testing.T) {
	r, _, handoff := oidcExchangeFixture(t)

	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if _, ok := body["token"]; ok {
		t.Fatalf("spoofed bearer claim received body token: %v", body)
	}
	if _, ok := body["refresh_token"]; ok {
		t.Fatalf("spoofed bearer claim received body refresh token: %v", body)
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	refresh := responseCookie(t, w, sessioncookie.RefreshCookieName)
	if access == nil || access.Value != "access-1" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v, want HttpOnly access-1", access)
	}
	if refresh == nil || refresh.Value != "refresh-1" || !refresh.HttpOnly {
		t.Fatalf("refresh cookie = %+v, want HttpOnly refresh-1", refresh)
	}
}

// The desktop shell proves its bearer transport with the native per-launch
// capability token; only then does the exchange answer with the pair in the
// body (and plant no cookies, so its WebView jar stays empty).
func TestOIDCExchangeTrustedDesktopDeliversPairInBody(t *testing.T) {
	SetLiteSetupToken("native-capability")
	t.Cleanup(func() { SetLiteSetupToken("") })
	r, svc, handoff := oidcExchangeFixture(t)

	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	req.Header.Set("X-WeKnora-Desktop-Token", "native-capability")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["token"] != "access-1" || body["refresh_token"] != "refresh-1" {
		t.Fatalf("trusted desktop exchange lost tokens: %v", body)
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w, name); ck != nil {
			t.Fatalf("desktop exchange must not plant %s: %+v", name, ck)
		}
	}
	if len(svc.validated) != 1 || svc.validated[0] != "access-1" {
		t.Fatalf("parked pair liveness check = %v, want [access-1]", svc.validated)
	}
}

// A CLI/SDK caller sends neither Origin nor Referer. It must not be locked out
// by the browser origin gate: with the bearer transport declared it keeps the
// documented body-token contract and gets no cookies.
func TestOIDCExchangeNonBrowserClientKeepsBodyTokens(t *testing.T) {
	r, _, handoff := oidcExchangeFixture(t)

	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["token"] != "access-1" || body["refresh_token"] != "refresh-1" {
		t.Fatalf("non-browser exchange lost body tokens: %v", body)
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w, name); ck != nil {
			t.Fatalf("bearer-transport exchange must not plant %s: %+v", name, ck)
		}
	}
}

// The macOS/Linux desktop WebView sends Origin: wails://wails.localhost, which
// is not an http(s) origin. It has to pass the same-origin gate, otherwise the
// shell cannot redeem its own OIDC hand-off.
func TestOIDCExchangeWailsDesktopOriginIsRedeemable(t *testing.T) {
	SetLiteSetupToken("native-capability")
	t.Cleanup(func() { SetLiteSetupToken("") })
	r, _, handoff := oidcExchangeFixture(t)

	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "wails://wails.localhost")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	req.Header.Set("X-WeKnora-Desktop-Token", "native-capability")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["token"] != "access-1" || body["refresh_token"] != "refresh-1" {
		t.Fatalf("desktop exchange lost body tokens: %v", body)
	}
}

// Without the native capability token, a page on the desktop origin is just
// another browser: the pair goes into HttpOnly cookies only.
func TestOIDCExchangeWailsOriginWithoutCapabilityGetsCookies(t *testing.T) {
	r, _, handoff := oidcExchangeFixture(t)

	req := httptest.NewRequest(http.MethodPost, "http://wails.localhost/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "wails://wails.localhost")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if _, ok := body["token"]; ok {
		t.Fatalf("unproven desktop claim received body token: %v", body)
	}
	if _, ok := body["refresh_token"]; ok {
		t.Fatalf("unproven desktop claim received body refresh token: %v", body)
	}
	access := responseCookie(t, w, sessioncookie.AccessCookieName)
	if access == nil || access.Value != "access-1" || !access.HttpOnly {
		t.Fatalf("access cookie = %+v, want HttpOnly access-1", access)
	}
}

// A bulk revoke (logout, password reset) that commits between the IdP
// callback and the redemption invalidates the parked pair. The exchange must
// not deliver it as success — the session would be dead on the next request.
func TestOIDCExchangeRejectsRevokedParkedPair(t *testing.T) {
	r, svc, handoff := oidcExchangeFixture(t)
	svc.validateErr = fmt.Errorf("%w: token is revoked", service.ErrSessionRejected)

	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportCookie)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a revoked parked pair (body=%s)", w.Code, w.Body.String())
	}
	for _, name := range []string{sessioncookie.AccessCookieName, sessioncookie.RefreshCookieName} {
		if ck := responseCookie(t, w, name); ck != nil {
			t.Fatalf("failed exchange must not plant %s: %+v", name, ck)
		}
	}
}

// An infrastructure failure while validating the parked pair must not
// consume the single-use hand-off: answering 503 and keeping it lets the
// redemption be retried within the TTL instead of forcing a whole IdP login.
func TestOIDCExchangeInfraValidationFailureKeepsHandoffRetryable(t *testing.T) {
	r, svc, handoff := oidcExchangeFixture(t)
	svc.validateErr = errors.New("database is down")

	exchange := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
			strings.NewReader(`{"handoff":"`+handoff+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://app.example")
		req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportCookie)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	first := exchange()
	if first.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 while validation cannot run (body=%s)", first.Code, first.Body.String())
	}
	if ck := responseCookie(t, first, sessioncookie.AccessCookieName); ck != nil {
		t.Fatalf("failed exchange must not plant cookies: %+v", ck)
	}

	// The store recovered: the same hand-off must still redeem.
	svc.validateErr = nil
	second := exchange()
	if second.Code != http.StatusOK {
		t.Fatalf("retry status = %d, want 200 (body=%s)", second.Code, second.Body.String())
	}
	if ck := responseCookie(t, second, sessioncookie.AccessCookieName); ck == nil || ck.Value != "access-1" {
		t.Fatalf("retry must plant the session cookie: %+v", ck)
	}
}

// The takeover branch must not mint for a disabled account: the pair would
// carry the post-disable generation and become valid again on re-enable.
func TestOIDCExchangeTakeoverRejectsDisabledAccount(t *testing.T) {
	r, svc, handoff := oidcExchangeFixture(t)
	svc.user = &types.User{ID: "u1", Email: "u1@example.com", IsActive: false}

	req := httptest.NewRequest(http.MethodPost, "https://app.example/auth/oidc/exchange",
		strings.NewReader(`{"handoff":"`+handoff+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportCookie)
	req.Header.Set(sessioncookie.TakeoverHeader, sessioncookie.TakeoverValue)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for a disabled account (body=%s)", w.Code, w.Body.String())
	}
	if svc.generateCalls != 0 {
		t.Fatalf("tokens minted for a disabled account: %d", svc.generateCalls)
	}
	if len(svc.validated) != 0 {
		t.Fatal("takeover branch must not fall back to parked-pair validation")
	}
}

func TestLoginRejectsCrossSiteBrowserOrigin(t *testing.T) {
	svc := &cookieTestUserService{loginResp: loginTestResponse()}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "https://evil.example.com")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if responseCookie(t, w, sessioncookie.AccessCookieName) != nil {
		t.Fatal("cross-site login must not set session cookies")
	}

	// Same-origin browser login still works.
	req2 := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "https://nora.example")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("same-origin login status = %d, want 200 (body=%s)", w2.Code, w2.Body.String())
	}

	// CLI/SDK clients send no browser metadata at all and keep working.
	req3 := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req3.Header.Set("Content-Type", "application/json")
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("headerless login status = %d, want 200 (body=%s)", w3.Code, w3.Body.String())
	}
}

func TestRefreshWithBodyTokenRejectsCrossSiteOrigin(t *testing.T) {
	svc := &cookieTestUserService{refreshAccess: "access-2", refreshRefresh: "refresh-2"}
	h := &AuthHandler{userService: svc}
	r := newCookieTestRouter(h)

	req := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/refresh",
		strings.NewReader(`{"refreshToken":"stolen-or-own"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Origin", "https://evil.example.com")
	req.AddCookie(&http.Cookie{Name: sessioncookie.RefreshCookieName, Value: "victim-refresh"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if svc.refreshCallCount != 0 {
		t.Fatal("cross-site refresh must not reach the service")
	}

	// CLI/desktop callers hold the token themselves and send no Origin.
	req2 := httptest.NewRequest(http.MethodPost, "https://nora.example/auth/refresh",
		strings.NewReader(`{"refreshToken":"body-refresh"}`))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("body-token refresh status = %d, want 200 (body=%s)", w2.Code, w2.Body.String())
	}
}
