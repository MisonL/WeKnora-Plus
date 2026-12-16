package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func enforceRBACConfig() *config.Config {
	on := true
	return &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &on}}
}

// TestOwnershipGuardHonorsExplicitKBGrant covers the per-KB editor grant: the
// KB access guard runs first on the route, and an explicit editor grant must
// satisfy the legacy creator-or-admin ownership check.
func TestOwnershipGuardHonorsExplicitKBGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	caller := types.Caller{UserID: "member", TenantID: 1, Role: types.TenantRoleContributor}

	run := func(explicit bool) int {
		grant := &access.KBAccess{
			KnowledgeBase:     &types.KnowledgeBase{ID: "kb-1", TenantID: 1},
			Caller:            caller,
			EffectiveTenantID: 1,
			Permission:        types.OrgRoleEditor,
			ExplicitGrant:     explicit,
		}
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(types.WithCaller(c.Request.Context(), caller))
			c.Set(KBAccessContextKey, grant)
			c.Next()
		})
		r.GET("/kb", RequireOwnershipOrRole(types.TenantRoleAdmin,
			func(*gin.Context) (string, error) { return "someone-else", nil }, enforceRBACConfig()),
			func(c *gin.Context) { c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/kb", nil))
		return w.Code
	}

	if code := run(true); code != http.StatusOK {
		t.Fatalf("explicit editor grant status = %d, want 200", code)
	}
	if code := run(false); code != http.StatusForbidden {
		t.Fatalf("workspace default status = %d, want 403", code)
	}
}

// TestStrictOwnershipGuardRejectsExplicitKBGrant covers KB administration:
// an editor member grant must not satisfy the creator-or-admin rule for
// settings/re-initialization routes, while the creator and Admins still pass.
func TestStrictOwnershipGuardRejectsExplicitKBGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	run := func(role types.TenantRole, lookupCreator string) int {
		caller := types.Caller{UserID: "member", TenantID: 1, Role: role}
		grant := &access.KBAccess{
			KnowledgeBase:     &types.KnowledgeBase{ID: "kb-1", TenantID: 1},
			Caller:            caller,
			EffectiveTenantID: 1,
			Permission:        types.OrgRoleEditor,
			ExplicitGrant:     true,
		}
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(types.WithCaller(c.Request.Context(), caller))
			c.Set(KBAccessContextKey, grant)
			c.Next()
		})
		r.GET("/kb", RequireStrictOwnershipOrRole(types.TenantRoleAdmin,
			func(*gin.Context) (string, error) { return lookupCreator, nil }, enforceRBACConfig()),
			func(c *gin.Context) { c.Status(http.StatusOK) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/kb", nil))
		return w.Code
	}

	if code := run(types.TenantRoleContributor, "someone-else"); code != http.StatusForbidden {
		t.Fatalf("editor grant on another creator's KB status = %d, want 403", code)
	}
	if code := run(types.TenantRoleContributor, "member"); code != http.StatusOK {
		t.Fatalf("creator with editor grant status = %d, want 200", code)
	}
	if code := run(types.TenantRoleAdmin, "someone-else"); code != http.StatusOK {
		t.Fatalf("admin status = %d, want 200", code)
	}
}
