package handler

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type usageSystemTenantStub struct {
	interfaces.TenantService
	tenants      []*types.Tenant
	err          error
	byIDsErr     error
	byIDsCalls   [][]uint64
	listAllCalls int
}

func (s *usageSystemTenantStub) ListAllTenants(_ context.Context) ([]*types.Tenant, error) {
	s.listAllCalls++
	return s.tenants, s.err
}

func (s *usageSystemTenantStub) GetTenantsByIDs(_ context.Context, ids []uint64) (map[uint64]*types.Tenant, error) {
	s.byIDsCalls = append(s.byIDsCalls, append([]uint64(nil), ids...))
	if s.byIDsErr != nil {
		return nil, s.byIDsErr
	}
	byID := map[uint64]*types.Tenant{}
	for _, tenant := range s.tenants {
		if tenant == nil {
			continue
		}
		byID[tenant.ID] = tenant
	}
	out := map[uint64]*types.Tenant{}
	for _, id := range ids {
		if tenant, ok := byID[id]; ok {
			out[id] = tenant
		}
	}
	return out, nil
}

type usagePageCall struct {
	after uint64
	limit int
}

type usageSystemKeyStub struct {
	interfaces.TenantAPIKeyService
	page      []*types.TenantAPIKey
	err       error
	pageCalls []usagePageCall
	listCalls int
}

func (s *usageSystemKeyStub) ListAPIKeys(_ context.Context, _ uint64) ([]*types.TenantAPIKey, error) {
	s.listCalls++
	return nil, s.err
}

// ListAPIKeysPage mirrors the repository keyset query: newest first by id,
// ids below the cursor, limit applied last.
func (s *usageSystemKeyStub) ListAPIKeysPage(
	_ context.Context, afterID uint64, limit int,
) ([]*types.TenantAPIKey, uint64, bool, error) {
	s.pageCalls = append(s.pageCalls, usagePageCall{after: afterID, limit: limit})
	if s.err != nil {
		return nil, 0, false, s.err
	}
	sorted := append([]*types.TenantAPIKey(nil), s.page...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID > sorted[j].ID })
	rest := make([]*types.TenantAPIKey, 0, len(sorted))
	for _, key := range sorted {
		if afterID == 0 || key.ID < afterID {
			rest = append(rest, key)
		}
	}
	hasMore := len(rest) > limit
	if hasMore {
		rest = rest[:limit]
	}
	next := afterID
	if len(rest) > 0 {
		next = rest[len(rest)-1].ID
	}
	return rest, next, hasMore, nil
}

func usageTenantID(id uint64) *uint64 {
	return &id
}

type systemAPIKeyUsageItem struct {
	TenantID           uint64 `json:"tenant_id"`
	TenantName         string `json:"tenant_name"`
	ID                 uint64 `json:"id"`
	Name               string `json:"name"`
	RateLimitPerMinute int    `json:"rate_limit_per_minute"`
	DailyQuota         int    `json:"daily_quota"`
	Usage              *struct {
		MinuteUsed int64 `json:"minute_used"`
		DailyUsed  int64 `json:"daily_used"`
	} `json:"usage"`
}

type systemAPIKeyUsageEnvelope struct {
	Success bool                    `json:"success"`
	Data    []systemAPIKeyUsageItem `json:"data"`
}

func getSystemAPIKeyUsage(t *testing.T, h *SystemHandler) (int, []systemAPIKeyUsageItem, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/system/admin/api-key-usage", h.ListTenantAPIKeyUsage)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/system/admin/api-key-usage", nil))
	var body systemAPIKeyUsageEnvelope
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	}
	return rec.Code, body.Data, rec.Body.String()
}

// TestListTenantAPIKeyUsageAggregatesAcrossTenants is the SystemAdmin
// overview contract: every workspace's keys appear with their tenant label,
// limits and live usage, while the secret token is never part of the payload.
func TestListTenantAPIKeyUsageAggregatesAcrossTenants(t *testing.T) {
	tenantSvc := &usageSystemTenantStub{tenants: []*types.Tenant{
		{ID: 1, Name: "Alpha"},
		{ID: 2, Name: "Beta"},
	}}
	keySvc := &usageSystemKeyStub{page: []*types.TenantAPIKey{
		{TenantID: usageTenantID(1), ID: 11, Name: "partner-portal", APIKey: "sk-secret-value", RateLimitPerMinute: 60, DailyQuota: 1000},
		{TenantID: usageTenantID(2), ID: 21, Name: "unlimited", APIKey: "sk-other-secret"},
	}}
	store := &usageStoreStub{minute: 3, daily: 40}
	h := &SystemHandler{tenantSvc: tenantSvc, apiKeySvc: keySvc, apiKeyUsage: store}

	code, items, raw := getSystemAPIKeyUsage(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 2)

	assert.Equal(t, uint64(2), items[0].TenantID)
	assert.Equal(t, "Beta", items[0].TenantName)
	assert.Equal(t, uint64(21), items[0].ID)
	assert.Equal(t, "unlimited", items[0].Name)
	require.NotNil(t, items[0].Usage)
	assert.Equal(t, int64(0), items[0].Usage.MinuteUsed)
	assert.Equal(t, int64(0), items[0].Usage.DailyUsed)

	assert.Equal(t, uint64(1), items[1].TenantID)
	assert.Equal(t, "Alpha", items[1].TenantName)
	assert.Equal(t, uint64(11), items[1].ID)
	assert.Equal(t, "partner-portal", items[1].Name)
	assert.Equal(t, 60, items[1].RateLimitPerMinute)
	assert.Equal(t, 1000, items[1].DailyQuota)
	require.NotNil(t, items[1].Usage)
	assert.Equal(t, int64(3), items[1].Usage.MinuteUsed)
	assert.Equal(t, int64(40), items[1].Usage.DailyUsed)

	assert.Equal(t, []uint64{11}, store.usageCalls, "unlimited keys must not be queried")
	assert.NotContains(t, raw, "sk-secret-value", "the overview must never carry key secrets")
	assert.NotContains(t, raw, "sk-other-secret")
	assert.NotContains(t, raw, `"api_key"`)
}

// TestListTenantAPIKeyUsagePagesAtTheService keeps the overview bounded: the
// handler asks the service for exactly one keyset page instead of walking
// every workspace, reads usage counters only for the rows it returns, and
// looks up tenant names only for the tenants that appear on the page.
func TestListTenantAPIKeyUsagePagesAtTheService(t *testing.T) {
	tenantSvc := &usageSystemTenantStub{tenants: []*types.Tenant{
		{ID: 1, Name: "Alpha"},
		{ID: 2, Name: "Beta"},
	}}
	keySvc := &usageSystemKeyStub{page: []*types.TenantAPIKey{
		{TenantID: usageTenantID(1), ID: 11, Name: "a1", RateLimitPerMinute: 60},
		{TenantID: usageTenantID(1), ID: 12, Name: "a2", RateLimitPerMinute: 60},
		{TenantID: usageTenantID(1), ID: 13, Name: "a3", RateLimitPerMinute: 60},
		{TenantID: usageTenantID(2), ID: 21, Name: "b1", RateLimitPerMinute: 60},
		{TenantID: usageTenantID(2), ID: 22, Name: "b2", RateLimitPerMinute: 60},
	}}
	store := &usageStoreStub{minute: 1, daily: 1}
	h := &SystemHandler{tenantSvc: tenantSvc, apiKeySvc: keySvc, apiKeyUsage: store}

	code, page, raw := getSystemAPIKeyUsagePage(t, h, "limit=2")
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, page.Data, 2, raw)
	assert.Equal(t, uint64(22), page.Data[0].ID)
	assert.Equal(t, uint64(21), page.Data[1].ID)
	assert.True(t, page.HasMore)
	assert.Equal(t, 2, page.Limit)
	assert.Equal(t, uint64(21), page.NextCursor)
	assert.Equal(t, []uint64{22, 21}, store.usageCalls, "usage may only be read for rows in the page")
	assert.Equal(t, []usagePageCall{{after: 0, limit: 2}}, keySvc.pageCalls)
	assert.Equal(t, [][]uint64{{2}}, tenantSvc.byIDsCalls, "only tenants on the page are looked up")
	assert.Zero(t, tenantSvc.listAllCalls, "the overview must not load every workspace")
	assert.Zero(t, keySvc.listCalls, "the overview must not load per-tenant key lists")

	store.usageCalls = nil
	code, page, raw = getSystemAPIKeyUsagePage(t, h, "limit=2&after=21")
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, page.Data, 2, raw)
	assert.Equal(t, uint64(13), page.Data[0].ID)
	assert.Equal(t, uint64(12), page.Data[1].ID)
	assert.True(t, page.HasMore)
	assert.Equal(t, uint64(12), page.NextCursor)
	assert.Equal(t, []uint64{13, 12}, store.usageCalls)
	assert.Equal(t, []usagePageCall{{after: 0, limit: 2}, {after: 21, limit: 2}}, keySvc.pageCalls)
	assert.Equal(t, [][]uint64{{2}, {1}}, tenantSvc.byIDsCalls, "tenant ids on a page are deduplicated")

	store.usageCalls = nil
	code, page, raw = getSystemAPIKeyUsagePage(t, h, "limit=2&after=12")
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, page.Data, 1, raw)
	assert.Equal(t, uint64(11), page.Data[0].ID)
	assert.False(t, page.HasMore)
	assert.Equal(t, uint64(11), page.NextCursor)
	assert.Equal(t, []uint64{11}, store.usageCalls)
	assert.Equal(t, [][]uint64{{2}, {1}, {1}}, tenantSvc.byIDsCalls)
}

// TestListTenantAPIKeyUsageSkipsTenantNameLookupForEmptyPage keeps the
// overview from issuing a tenant query when a page holds no rows.
func TestListTenantAPIKeyUsageSkipsTenantNameLookupForEmptyPage(t *testing.T) {
	tenantSvc := &usageSystemTenantStub{tenants: []*types.Tenant{{ID: 3, Name: "Empty"}}}
	keySvc := &usageSystemKeyStub{}
	h := &SystemHandler{tenantSvc: tenantSvc, apiKeySvc: keySvc, apiKeyUsage: &usageStoreStub{}}

	code, items, raw := getSystemAPIKeyUsage(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	assert.Empty(t, items)
	assert.Empty(t, tenantSvc.byIDsCalls, "an empty page must not trigger a tenant lookup")
}

// TestListTenantAPIKeyUsageWorksWithoutUsageStore keeps the endpoint usable on
// partially wired deployments: keys are still listed, usage renders as zeros.
func TestListTenantAPIKeyUsageWorksWithoutUsageStore(t *testing.T) {
	tenantSvc := &usageSystemTenantStub{tenants: []*types.Tenant{{ID: 1, Name: "Alpha"}}}
	keySvc := &usageSystemKeyStub{page: []*types.TenantAPIKey{
		{TenantID: usageTenantID(1), ID: 11, Name: "limited", RateLimitPerMinute: 60},
	}}
	h := &SystemHandler{tenantSvc: tenantSvc, apiKeySvc: keySvc}

	code, items, raw := getSystemAPIKeyUsage(t, h)
	require.Equal(t, http.StatusOK, code, raw)
	require.Len(t, items, 1)
	assert.Nil(t, items[0].Usage)
}

func TestListTenantAPIKeyUsageSurfacesListErrors(t *testing.T) {
	h := &SystemHandler{
		tenantSvc: &usageSystemTenantStub{},
		apiKeySvc: &usageSystemKeyStub{err: errors.New("keys down")},
	}
	code, _, raw := getSystemAPIKeyUsage(t, h)
	require.Equal(t, http.StatusInternalServerError, code, raw)

	h = &SystemHandler{
		tenantSvc: &usageSystemTenantStub{byIDsErr: errors.New("tenants down")},
		apiKeySvc: &usageSystemKeyStub{page: []*types.TenantAPIKey{
			{TenantID: usageTenantID(1), ID: 11, Name: "a1"},
		}},
	}
	code, _, raw = getSystemAPIKeyUsage(t, h)
	require.Equal(t, http.StatusInternalServerError, code, raw)
}

type systemAPIKeyUsagePage struct {
	Success    bool                    `json:"success"`
	Data       []systemAPIKeyUsageItem `json:"data"`
	HasMore    bool                    `json:"has_more"`
	Limit      int                     `json:"limit"`
	NextCursor uint64                  `json:"next_cursor"`
}

func getSystemAPIKeyUsagePage(t *testing.T, h *SystemHandler, query string) (int, systemAPIKeyUsagePage, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/system/admin/api-key-usage", h.ListTenantAPIKeyUsage)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/system/admin/api-key-usage?"+query, nil))
	var body systemAPIKeyUsagePage
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	}
	return rec.Code, body, rec.Body.String()
}

func TestListTenantAPIKeyUsageClampsPagingParameters(t *testing.T) {
	tenantSvc := &usageSystemTenantStub{tenants: []*types.Tenant{{ID: 1, Name: "Alpha"}}}
	keySvc := &usageSystemKeyStub{page: []*types.TenantAPIKey{
		{TenantID: usageTenantID(1), ID: 11, Name: "a1"},
	}}
	h := &SystemHandler{tenantSvc: tenantSvc, apiKeySvc: keySvc, apiKeyUsage: &usageStoreStub{}}

	code, page, raw := getSystemAPIKeyUsagePage(t, h, "limit=100000")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, apiKeyUsageOverviewMaxLimit, page.Limit)
	assert.Equal(t, []usagePageCall{{after: 0, limit: apiKeyUsageOverviewMaxLimit}}, keySvc.pageCalls,
		"the clamped limit must be the one requested from the service")

	code, page, raw = getSystemAPIKeyUsagePage(t, h, "limit=abc&after=abc")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, apiKeyUsageOverviewDefaultLimit, page.Limit)
	assert.Equal(t, usagePageCall{after: 0, limit: apiKeyUsageOverviewDefaultLimit}, keySvc.pageCalls[1],
		"an invalid cursor falls back to the first page")
	assert.Equal(t, uint64(11), page.NextCursor, "the replayed cursor is the last row of the page")

	code, _, raw = getSystemAPIKeyUsagePage(t, h, "after=-1")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, usagePageCall{after: 0, limit: apiKeyUsageOverviewDefaultLimit}, keySvc.pageCalls[2],
		"a negative cursor falls back to the first page")

	// Key ids are signed BIGINT, so the top of that domain is still a usable
	// cursor; anything above it cannot name a row and would be rejected by the
	// database driver if forwarded.
	code, _, raw = getSystemAPIKeyUsagePage(t, h, "after=9223372036854775807")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, usagePageCall{after: math.MaxInt64, limit: apiKeyUsageOverviewDefaultLimit}, keySvc.pageCalls[3])

	for _, beyond := range []string{"9223372036854775808", "18446744073709551615"} {
		code, _, raw = getSystemAPIKeyUsagePage(t, h, "after="+beyond)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, usagePageCall{after: 0, limit: apiKeyUsageOverviewDefaultLimit}, keySvc.pageCalls[len(keySvc.pageCalls)-1],
			"a cursor above the database id domain falls back to the first page")
	}
}
