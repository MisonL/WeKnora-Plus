package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type updateKeyServiceStub struct {
	interfaces.TenantAPIKeyService
	last interfaces.TenantAPIKeyUpdateRequest
}

func (s *updateKeyServiceStub) UpdateAPIKey(
	_ context.Context, req interfaces.TenantAPIKeyUpdateRequest,
) (*types.TenantAPIKey, error) {
	s.last = req
	return &types.TenantAPIKey{
		ID: req.APIKeyID, ScopeType: types.APIKeyScopeTenant, Name: req.Name, FullAccess: req.FullAccess,
	}, nil
}

func newUpdateKeyRouter(svc interfaces.TenantAPIKeyService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	h := &TenantHandler{apiKeyService: svc}
	router.PUT("/tenants/:id/api-keys/:key_id", h.UpdateAPIKey)
	return router
}

// Older callers send only the pre-r40 fields. The handler must leave the r40
// fields nil so the service keeps the stored binding and limits.
func TestUpdateAPIKeyOmitsNewFieldsWhenNotSent(t *testing.T) {
	svc := &updateKeyServiceStub{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/tenants/42/api-keys/7",
		strings.NewReader(`{"name":"renamed","full_access":true}`))
	req.Header.Set("Content-Type", "application/json")
	newUpdateKeyRouter(svc).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, uint64(42), svc.last.TenantID)
	assert.Equal(t, uint64(7), svc.last.APIKeyID)
	assert.Nil(t, svc.last.AgentID)
	assert.Nil(t, svc.last.RateLimitPerMinute)
	assert.Nil(t, svc.last.DailyQuota)
}

// Explicit empty/zero values still reach the service so the operator can clear
// a binding or remove a limit.
func TestUpdateAPIKeyForwardsExplicitClearValues(t *testing.T) {
	svc := &updateKeyServiceStub{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/tenants/42/api-keys/7",
		strings.NewReader(
			`{"name":"renamed","full_access":true,"agent_id":"","rate_limit_per_minute":0,"daily_quota":0}`))
	req.Header.Set("Content-Type", "application/json")
	newUpdateKeyRouter(svc).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotNil(t, svc.last.AgentID)
	assert.Equal(t, "", *svc.last.AgentID)
	require.NotNil(t, svc.last.RateLimitPerMinute)
	assert.Equal(t, 0, *svc.last.RateLimitPerMinute)
	require.NotNil(t, svc.last.DailyQuota)
	assert.Equal(t, 0, *svc.last.DailyQuota)
}

// Out-of-range limits are still rejected on update.
func TestUpdateAPIKeyRejectsInvalidLimit(t *testing.T) {
	svc := &updateKeyServiceStub{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/tenants/42/api-keys/7",
		strings.NewReader(`{"name":"renamed","full_access":true,"rate_limit_per_minute":-1}`))
	req.Header.Set("Content-Type", "application/json")
	newUpdateKeyRouter(svc).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
