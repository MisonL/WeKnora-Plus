package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type usageListKeyServiceStub struct {
	interfaces.TenantAPIKeyService
	keys         []*types.TenantAPIKey
	listTenantID uint64
	listErr      error
}

func (s *usageListKeyServiceStub) ListAPIKeys(_ context.Context, tenantID uint64) ([]*types.TenantAPIKey, error) {
	s.listTenantID = tenantID
	return s.keys, s.listErr
}

type usageStoreStub struct {
	minute     int64
	daily      int64
	usageCalls []uint64
	resetCalls []uint64
	resetErr   error
}

func (s *usageStoreStub) Usage(_ context.Context, keyID uint64) (int64, int64) {
	s.usageCalls = append(s.usageCalls, keyID)
	return s.minute, s.daily
}

func (s *usageStoreStub) Reset(_ context.Context, keyID uint64) error {
	s.resetCalls = append(s.resetCalls, keyID)
	return s.resetErr
}

func newUsageListRouter(h *TenantHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/tenants/:id/api-keys", h.ListAPIKeys)
	r.POST("/tenants/:id/api-keys/:key_id/reset-usage", h.ResetAPIKeyUsage)
	return r
}

type apiKeyListItem struct {
	ID                 uint64 `json:"id"`
	RateLimitPerMinute int    `json:"rate_limit_per_minute"`
	DailyQuota         int    `json:"daily_quota"`
	Usage              *struct {
		MinuteUsed int64 `json:"minute_used"`
		DailyUsed  int64 `json:"daily_used"`
	} `json:"usage"`
}

func listAPIKeysForTest(t *testing.T, h *TenantHandler) (int, []apiKeyListItem, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	newUsageListRouter(h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tenants/42/api-keys", nil))
	var body struct {
		Success bool             `json:"success"`
		Data    []apiKeyListItem `json:"data"`
	}
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	}
	return rec.Code, body.Data, rec.Body.String()
}

// TestListAPIKeysReportsUsageForLimitedKeys is the main contract: the list
// shows how much of each budget the key has spent, only for the windows the key
// actually limits, and a key without limits is not even queried.
func TestListAPIKeysReportsUsageForLimitedKeys(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{
		{ID: 5, Name: "limited", RateLimitPerMinute: 60, DailyQuota: 1000},
		{ID: 6, Name: "minute-only", RateLimitPerMinute: 30},
		{ID: 7, Name: "unlimited"},
	}}
	store := &usageStoreStub{minute: 7, daily: 120}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: store}

	code, items, raw := listAPIKeysForTest(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 3)
	assert.Equal(t, uint64(42), svc.listTenantID, "list must stay scoped to the path tenant")

	require.NotNil(t, items[0].Usage)
	assert.Equal(t, int64(7), items[0].Usage.MinuteUsed)
	assert.Equal(t, int64(120), items[0].Usage.DailyUsed)

	// minute-only key: no daily quota, so the daily figure is not reported as
	// used even though the stub would return a number.
	require.NotNil(t, items[1].Usage)
	assert.Equal(t, int64(7), items[1].Usage.MinuteUsed)
	assert.Equal(t, int64(0), items[1].Usage.DailyUsed)

	// unlimited key: zero usage and no usage-store read for it.
	require.NotNil(t, items[2].Usage)
	assert.Equal(t, int64(0), items[2].Usage.MinuteUsed)
	assert.Equal(t, int64(0), items[2].Usage.DailyUsed)

	assert.Equal(t, []uint64{5, 6}, store.usageCalls,
		"usage must be read once per limited key and never for an unlimited key")
}

// TestListAPIKeysOmitsUsageWithoutStore keeps partially wired handlers (and the
// no-Redis fallback path) rendering the list instead of failing on a nil store.
func TestListAPIKeysOmitsUsageWithoutStore(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{
		{ID: 5, Name: "limited", RateLimitPerMinute: 60},
	}}
	h := &TenantHandler{apiKeyService: svc}

	code, items, raw := listAPIKeysForTest(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 1)
	assert.Nil(t, items[0].Usage)
	assert.NotContains(t, raw, `"usage"`)
}

// TestListAPIKeysReportsZeroUsageForColdCounter: the store answers zero when no
// counter exists (Lite after restart, Redis key expired or never written); the
// response still carries an explicit 0/0 object so the UI can render "0 / 60".
func TestListAPIKeysReportsZeroUsageForColdCounter(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{
		{ID: 5, Name: "fresh", RateLimitPerMinute: 60, DailyQuota: 1000},
	}}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: &usageStoreStub{}}

	code, items, raw := listAPIKeysForTest(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 1)
	require.NotNil(t, items[0].Usage)
	assert.Equal(t, int64(0), items[0].Usage.MinuteUsed)
	assert.Equal(t, int64(0), items[0].Usage.DailyUsed)
}

func postResetUsage(t *testing.T, h *TenantHandler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	newUsageListRouter(h).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
	return rec
}

func TestResetAPIKeyUsageClearsTenantKey(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{{ID: 7, Name: "k"}}}
	store := &usageStoreStub{}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: store}

	rec := postResetUsage(t, h, "/tenants/42/api-keys/7/reset-usage")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, uint64(42), svc.listTenantID)
	assert.Equal(t, []uint64{7}, store.resetCalls)
}

// TestResetAPIKeyUsageRejectsForeignKey: a key that is not part of the tenant
// in the path must not be reset, even though key ids are globally unique.
func TestResetAPIKeyUsageRejectsForeignKey(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{{ID: 8, Name: "other"}}}
	store := &usageStoreStub{}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: store}

	rec := postResetUsage(t, h, "/tenants/42/api-keys/7/reset-usage")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.Empty(t, store.resetCalls, "a key outside the tenant must not be reset")
}

func TestResetAPIKeyUsageRejectsInvalidIDs(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{{ID: 7, Name: "k"}}}
	store := &usageStoreStub{}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: store}
	for _, path := range []string{
		"/tenants/abc/api-keys/7/reset-usage",
		"/tenants/0/api-keys/7/reset-usage",
		"/tenants/42/api-keys/abc/reset-usage",
		"/tenants/42/api-keys/0/reset-usage",
	} {
		rec := postResetUsage(t, h, path)
		assert.Equal(t, http.StatusBadRequest, rec.Code, path)
	}
	assert.Empty(t, store.resetCalls)
}

// TestResetAPIKeyUsageSurfacesStoreFailure: a reset that could not reach the
// shared counter must fail the request instead of answering success while the
// key stays throttled.
func TestResetAPIKeyUsageSurfacesStoreFailure(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{{ID: 7, Name: "k"}}}
	store := &usageStoreStub{resetErr: errors.New("redis unavailable")}
	h := &TenantHandler{apiKeyService: svc, apiKeyUsage: store}

	rec := postResetUsage(t, h, "/tenants/42/api-keys/7/reset-usage")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Equal(t, []uint64{7}, store.resetCalls)
}

func TestResetAPIKeyUsageUnavailableWithoutStore(t *testing.T) {
	svc := &usageListKeyServiceStub{keys: []*types.TenantAPIKey{{ID: 7, Name: "k"}}}
	h := &TenantHandler{apiKeyService: svc}

	rec := postResetUsage(t, h, "/tenants/42/api-keys/7/reset-usage")
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
