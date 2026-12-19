package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rotateKeyServiceStub struct {
	interfaces.TenantAPIKeyService
	result  *interfaces.TenantAPIKeyCreateResult
	err     error
	calls   int
	lastArg [2]uint64
}

func (s *rotateKeyServiceStub) RotateAPIKey(
	_ context.Context, tenantID uint64, id uint64,
) (*interfaces.TenantAPIKeyCreateResult, error) {
	s.calls++
	s.lastArg = [2]uint64{tenantID, id}
	return s.result, s.err
}

func newRotateKeyRouter(svc interfaces.TenantAPIKeyService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	h := &TenantHandler{apiKeyService: svc}
	router.POST("/tenants/:id/api-keys/:key_id/rotate", h.RotateAPIKey)
	return router
}

func TestRotateAPIKeyReturnsTheNewSecret(t *testing.T) {
	tenantID := uint64(42)
	svc := &rotateKeyServiceStub{result: &interfaces.TenantAPIKeyCreateResult{
		APIKey: &types.TenantAPIKey{
			ID: 9, TenantID: &tenantID, ScopeType: types.APIKeyScopeTenant,
			Name: "example-project", Capabilities: types.StringArray{"retrieve", "chat"},
		},
		Token: "sk-new-secret",
	}}
	rec := httptest.NewRecorder()
	newRotateKeyRouter(svc).ServeHTTP(rec,
		httptest.NewRequest(http.MethodPost, "/tenants/42/api-keys/7/rotate", nil))

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"token":"sk-new-secret"`)
	assert.Contains(t, rec.Body.String(), `"name":"example-project"`)
	assert.Equal(t, [2]uint64{42, 7}, svc.lastArg, "the handler must pass the path workspace and key")
}

func TestRotateAPIKeyMapsUnknownKeyTo404(t *testing.T) {
	svc := &rotateKeyServiceStub{err: apprepo.ErrTenantAPIKeyNotFound}
	rec := httptest.NewRecorder()
	newRotateKeyRouter(svc).ServeHTTP(rec,
		httptest.NewRequest(http.MethodPost, "/tenants/42/api-keys/7/rotate", nil))

	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}

// A failure that is not "key not found" (e.g. the replacement could not be
// stored) must not read as a missing key: integrations would treat it as a
// rotation that never happened when the real state may be halfway.
func TestRotateAPIKeyReportsInternalFailure(t *testing.T) {
	svc := &rotateKeyServiceStub{err: errors.New("store unavailable")}
	rec := httptest.NewRecorder()
	newRotateKeyRouter(svc).ServeHTTP(rec,
		httptest.NewRequest(http.MethodPost, "/tenants/42/api-keys/7/rotate", nil))

	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.NotEqual(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "Failed to rotate API key")
}
