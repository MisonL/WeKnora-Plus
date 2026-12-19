package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// cookieAuthUserService validates a fixed map of token -> user and fails on
// anything else.
type cookieAuthUserService struct {
	interfaces.UserService
	tokens map[string]*types.User
}

func (s *cookieAuthUserService) ValidateToken(_ context.Context, token string) (*types.User, uint64, error) {
	if u, ok := s.tokens[token]; ok {
		return u, u.TenantID, nil
	}
	return nil, 0, errors.New("invalid token")
}

func TestAuthAcceptsAccessCookieAndMarksCookieTransport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	members.seedActive("u1", 7, types.TenantRoleContributor)
	users := &cookieAuthUserService{tokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	var gotTransport, gotUser string
	r.GET("/api/v1/knowledge/:id", func(c *gin.Context) {
		gotTransport = types.AuthTransportFromContext(c.Request.Context())
		gotUser, _ = types.UserIDFromContext(c.Request.Context())
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/api/v1/knowledge/k1", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", w.Code, w.Body.String())
	}
	if gotTransport != types.AuthTransportCookie {
		t.Fatalf("transport = %q, want %q", gotTransport, types.AuthTransportCookie)
	}
	if gotUser != "u1" {
		t.Fatalf("user = %q, want u1", gotUser)
	}
}

func TestAuthBearerStillWinsAndMarksBearerTransport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	members.seedActive("u1", 7, types.TenantRoleContributor)
	users := &cookieAuthUserService{tokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	var gotTransport string
	r.GET("/api/v1/knowledge/:id", func(c *gin.Context) {
		gotTransport = types.AuthTransportFromContext(c.Request.Context())
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/api/v1/knowledge/k1", nil)
	req.Header.Set("Authorization", "Bearer good-access")
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", w.Code, w.Body.String())
	}
	if gotTransport != types.AuthTransportBearer {
		t.Fatalf("transport = %q, want %q", gotTransport, types.AuthTransportBearer)
	}
}

func TestAuthCookieUnsafeRequestsRequireSameOrigin(t *testing.T) {
	cookie := &http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"}
	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"same-origin origin", map[string]string{"Origin": "http://nora.example"}, http.StatusNoContent},
		{"cross-site origin", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"same-origin referer", map[string]string{"Referer": "http://nora.example/platform"}, http.StatusNoContent},
		{"cross-site referer", map[string]string{"Referer": "https://evil.example/x"}, http.StatusForbidden},
		{"no origin headers rejected", nil, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			members := newFakeMemberService()
			members.seedActive("u1", 7, types.TenantRoleContributor)
			users := &cookieAuthUserService{tokens: map[string]*types.User{
				"good-access": {ID: "u1", TenantID: 7, IsActive: true},
			}}
			r := gin.New()
			r.Use(Auth(
				&fakeTenantService{tenant: &types.Tenant{ID: 7}},
				users, members, nil, cfgWithRBAC(true),
			))
			r.POST("/api/v1/knowledge/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })

			req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/knowledge/k1", strings.NewReader("{}"))
			req.AddCookie(cookie)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestAuthCookieUnsafeRequestUsesTrustedProxyScheme(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	members.seedActive("u1", 7, types.TenantRoleContributor)
	users := &cookieAuthUserService{tokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	r.POST("/api/v1/knowledge/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/api/v1/knowledge/k1", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://nora.example")
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", w.Code, w.Body.String())
	}
}

func TestAuthCookieInvalidReportsExpiredToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	users := &cookieAuthUserService{tokens: map[string]*types.User{}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	r.GET("/api/v1/knowledge/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/api/v1/knowledge/k1", nil)
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "stale"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid or expired token") {
		t.Fatalf("body = %s, want expired-token hint", w.Body.String())
	}
}

func TestAuthInvalidBearerFallsBackToCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	members.seedActive("u1", 7, types.TenantRoleContributor)
	users := &cookieAuthUserService{tokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	var gotTransport string
	r.GET("/api/v1/knowledge/:id", func(c *gin.Context) {
		gotTransport = types.AuthTransportFromContext(c.Request.Context())
		c.Status(http.StatusNoContent)
	})

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/api/v1/knowledge/k1", nil)
	req.Header.Set("Authorization", "Bearer stale")
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body=%s)", w.Code, w.Body.String())
	}
	if gotTransport != types.AuthTransportCookie {
		t.Fatalf("transport = %q, want cookie", gotTransport)
	}
}

// A request that declares bearer transport keeps its credential in hand: the
// cookie channel is not consulted, so a page script that sets the bearer
// header cannot ride an ambient cookie session through the middleware.
func TestAuthBearerDeclarationIgnoresCookies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	members := newFakeMemberService()
	members.seedActive("u1", 7, types.TenantRoleContributor)
	users := &cookieAuthUserService{tokens: map[string]*types.User{
		"good-access": {ID: "u1", TenantID: 7, IsActive: true},
	}}
	r := gin.New()
	r.Use(Auth(
		&fakeTenantService{tenant: &types.Tenant{ID: 7}},
		users, members, nil, cfgWithRBAC(true),
	))
	r.GET("/api/v1/knowledge/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	req := httptest.NewRequest(http.MethodGet, "http://nora.example/api/v1/knowledge/k1", nil)
	req.Header.Set(sessioncookie.TransportHeader, sessioncookie.TransportBearer)
	req.Header.Set("Authorization", "Bearer stale")
	req.AddCookie(&http.Cookie{Name: sessioncookie.AccessCookieName, Value: "good-access"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 when bearer claims ignore cookies (body=%s)", w.Code, w.Body.String())
	}
}
