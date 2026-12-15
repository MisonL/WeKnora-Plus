package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type strictAdminKBService struct {
	interfaces.KnowledgeBaseService
	kb *types.KnowledgeBase
}

func (s *strictAdminKBService) GetKnowledgeBaseByID(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *strictAdminKBService) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *strictAdminKBService) UpdateKnowledgeBase(
	_ context.Context, _ string, _ string, _ string,
	_ *types.KnowledgeBaseConfig, _ *types.VLMConfig,
) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

func (s *strictAdminKBService) PatchKnowledgeBase(
	_ context.Context, _ string, _ map[string]interface{},
) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

type strictAdminPermissions struct {
	interfaces.KBPermissionService
	grant types.OrgMemberRole
}

func (s *strictAdminPermissions) PermissionForUser(
	_ context.Context, _ string, _ string,
) (types.OrgMemberRole, bool, error) {
	return s.grant, s.grant != "", nil
}

// TestKBCreatorCanStillUpdateKB keeps the strict guard from over-tightening:
// the creator (a workspace Contributor) must still pass with no grant.
func TestKBCreatorCanStillUpdateKB(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enabled := true
	cfg := &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enabled}}
	kbSvc := &strictAdminKBService{kb: &types.KnowledgeBase{
		ID: "kb", TenantID: 7, CreatorID: "creator", AccessMode: types.KBAccessModeRestricted,
	}}
	kbHandler := handler.NewKnowledgeBaseHandler(cfg, kbSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	guards := newRBACGuards(cfg, kbHandler, nil, nil, nil, nil, kbSvc, nil, nil, nil, nil,
		&strictAdminPermissions{})
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), types.Caller{
			TenantID: 7, UserID: "creator", Role: types.TenantRoleContributor,
		})
		c.Request = c.Request.WithContext(types.WithExecutionTenant(ctx, 7))
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Next()
	})
	v1 := r.Group("/api/v1", guards.apiKeyAuthorizer.Middleware())
	RegisterKnowledgeBaseRoutes(v1, kbHandler, guards)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/knowledge-bases/kb", strings.NewReader(`{"name":"renamed"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
}

// TestInitializationRoutesRejectEditorGrant covers the :kbId variant of the
// strict guard used by KB re-initialization and configuration updates.
func TestInitializationRoutesRejectEditorGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	enabled := true
	cfg := &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enabled}}
	kbSvc := &strictAdminKBService{kb: &types.KnowledgeBase{
		ID: "kb", TenantID: 7, CreatorID: "creator", AccessMode: types.KBAccessModeRestricted,
	}}
	initHandler := handler.NewInitializationHandler(cfg, nil, nil, kbSvc, nil, nil, nil, nil, nil, nil)
	kbHandler := handler.NewKnowledgeBaseHandler(cfg, kbSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	guards := newRBACGuards(cfg, kbHandler, nil, nil, nil, nil, kbSvc, nil, nil, nil, nil,
		&strictAdminPermissions{grant: types.OrgRoleEditor})
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), types.Caller{
			TenantID: 7, UserID: "member", Role: types.TenantRoleContributor,
		})
		c.Request = c.Request.WithContext(types.WithExecutionTenant(ctx, 7))
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Next()
	})
	v1 := r.Group("/api/v1", guards.apiKeyAuthorizer.Middleware())
	RegisterInitializationRoutes(v1, initHandler, guards)

	for _, tc := range []struct{ method, path, body string }{
		{method: http.MethodPut, path: "/api/v1/initialization/config/kb", body: `{}`},
		{method: http.MethodPost, path: "/api/v1/initialization/initialize/kb", body: `{}`},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code, "%s body=%s", tc.path, w.Body.String())
	}
}

// TestKBAdministrationRoutesRejectEditorGrant pins the route wiring, not just
// the guard: a member who holds an editor grant on someone else's KB must get
// 403 from PUT/PATCH /knowledge-bases/:id. Swapping the route back to
// OwnedKBOrAdmin lets the explicit-grant bypass answer, so this test turns red.
func TestKBAdministrationRoutesRejectEditorGrant(t *testing.T) {
	cases := []struct{ method, path, body string }{
		{method: http.MethodPut, path: "/api/v1/knowledge-bases/kb", body: `{"name":"renamed"}`},
		{method: http.MethodPatch, path: "/api/v1/knowledge-bases/kb", body: `{"name":"renamed"}`},
		{method: http.MethodPost, path: "/api/v1/knowledge-bases/kb/profile/generate", body: ``},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			enabled := true
			cfg := &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enabled}}
			kbSvc := &strictAdminKBService{kb: &types.KnowledgeBase{
				ID: "kb", TenantID: 7, CreatorID: "creator", AccessMode: types.KBAccessModeRestricted,
			}}
			kbHandler := handler.NewKnowledgeBaseHandler(cfg, kbSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			guards := newRBACGuards(cfg, kbHandler, nil, nil, nil, nil, kbSvc, nil, nil, nil, nil,
				&strictAdminPermissions{grant: types.OrgRoleEditor})
			r := gin.New()
			r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
				ctx := types.WithCaller(c.Request.Context(), types.Caller{
					TenantID: 7, UserID: "member", Role: types.TenantRoleContributor,
				})
				c.Request = c.Request.WithContext(types.WithExecutionTenant(ctx, 7))
				c.Set(types.TenantIDContextKey.String(), uint64(7))
				c.Next()
			})
			v1 := r.Group("/api/v1", guards.apiKeyAuthorizer.Middleware())
			RegisterKnowledgeBaseRoutes(v1, kbHandler, guards)

			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusForbidden, w.Code, "body=%s", w.Body.String())
		})
	}
}
