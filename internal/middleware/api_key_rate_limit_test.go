package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func withAPIKeyScope(scope *types.TenantAPIKeyScope) gin.HandlerFunc {
	return func(c *gin.Context) {
		if scope != nil {
			c.Request = c.Request.WithContext(types.WithTenantAPIKeyScope(c.Request.Context(), *scope))
		}
		c.Next()
	}
}

func newRateLimitRouter(scope *types.TenantAPIKeyScope) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	r.GET("/x", APIKeyRateLimit(nil), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r
}

func requestRateLimited(r *gin.Engine) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	return w
}

func TestAPIKeyRateLimitPassesThroughWithoutScopeOrLimits(t *testing.T) {
	for _, scope := range []*types.TenantAPIKeyScope{nil, {KeyID: 1}} {
		r := newRateLimitRouter(scope)
		for i := 0; i < 3; i++ {
			if w := requestRateLimited(r); w.Code != http.StatusOK {
				t.Fatalf("scope %+v request %d status = %d, want 200", scope, i+1, w.Code)
			}
		}
	}
}

func TestAPIKeyRateLimitAfterGateDenialKeepsBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	authorizer := NewAPIKeyRouteAuthorizer()
	authorizer.Register(http.MethodGet, "/denied",
		APIKeyRoutePolicy{}.WithCapability(types.APIKeyCapabilityChat))
	authorizer.Register(http.MethodGet, "/allowed",
		APIKeyRoutePolicy{}.WithCapability(types.APIKeyCapabilityRetrieve))

	scope := &types.TenantAPIKeyScope{
		KeyID:              9,
		Capabilities:       types.StringArray{string(types.APIKeyCapabilityRetrieve)},
		RateLimitPerMinute: 1,
	}
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	// Both routes must share one limiter instance: a limiter-before-gate
	// regression then consumes the denied request's token and the allowed
	// request hits 429. Two separate APIKeyRateLimit() calls would each build
	// its own local limiter and hide that regression.
	limiter := APIKeyRateLimit(nil)
	r.GET("/denied", authorizer.Middleware(), limiter, ok)
	r.GET("/allowed", authorizer.Middleware(), limiter, ok)

	denied := httptest.NewRecorder()
	r.ServeHTTP(denied, httptest.NewRequest(http.MethodGet, "/denied", nil))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("gate-denied request status = %d, want 403", denied.Code)
	}
	allowed := httptest.NewRecorder()
	r.ServeHTTP(allowed, httptest.NewRequest(http.MethodGet, "/allowed", nil))
	if allowed.Code != http.StatusOK {
		t.Fatalf("allowed request status = %d, want 200: a gate-denied call must not consume quota", allowed.Code)
	}
}

func TestAPIKeyRateLimitEnforcesMinuteBudget(t *testing.T) {
	r := newRateLimitRouter(&types.TenantAPIKeyScope{KeyID: 7, RateLimitPerMinute: 2})
	for i := 0; i < 2; i++ {
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i+1, w.Code)
		}
	}
	w := requestRateLimited(r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60", got)
	}
}

func TestAPIKeyRateLimitEnforcesDailyQuota(t *testing.T) {
	r := newRateLimitRouter(&types.TenantAPIKeyScope{KeyID: 8, DailyQuota: 1})
	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	w := requestRateLimited(r)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", w.Code)
	}
	if got := w.Header().Get("Retry-After"); got != "3600" {
		t.Fatalf("Retry-After = %q, want 3600", got)
	}
}

func TestAPIKeyRateLimitBudgetsArePerKey(t *testing.T) {
	first := newRateLimitRouter(&types.TenantAPIKeyScope{KeyID: 9, RateLimitPerMinute: 1})
	if w := requestRateLimited(first); w.Code != http.StatusOK {
		t.Fatalf("first key request status = %d, want 200", w.Code)
	}
	if w := requestRateLimited(first); w.Code != http.StatusTooManyRequests {
		t.Fatalf("first key second request status = %d, want 429", w.Code)
	}
	second := newRateLimitRouter(&types.TenantAPIKeyScope{KeyID: 10, RateLimitPerMinute: 1})
	if w := requestRateLimited(second); w.Code != http.StatusOK {
		t.Fatalf("second key request status = %d, want 200", w.Code)
	}
}

func TestAPIKeyRateLimitUsesRedisBudget(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(withAPIKeyScope(&types.TenantAPIKeyScope{KeyID: 11, RateLimitPerMinute: 1}))
	r.GET("/x", APIKeyRateLimit(client), func(c *gin.Context) { c.Status(http.StatusOK) })

	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", w.Code)
	}
	found := false
	for _, key := range mini.Keys() {
		if key == apiKeyMinuteLimitKeyPrefix+"11" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected redis key %q, got %v", apiKeyMinuteLimitKeyPrefix+"11", mini.Keys())
	}
}

func TestAPIKeyRateLimitSharesLimiterAcrossSurfaces(t *testing.T) {
	// /api/v1 and /files share one NewAPIKeyRateLimiters instance. Two routes
	// built from separate Middleware() calls on that instance must draw from
	// the same local budget.
	limiter := NewAPIKeyRateLimiters(nil)
	gin.SetMode(gin.TestMode)
	build := func() *gin.Engine {
		r := gin.New()
		r.Use(withAPIKeyScope(&types.TenantAPIKeyScope{KeyID: 121, RateLimitPerMinute: 1}))
		r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })
		return r
	}
	if w := requestRateLimited(build()); w.Code != http.StatusOK {
		t.Fatalf("first surface status = %d, want 200", w.Code)
	}
	if w := requestRateLimited(build()); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second surface status = %d, want 429 (shared budget)", w.Code)
	}
}

func TestAPIKeyRateLimitRedisKeysCarryNamespace(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "stg-42")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(withAPIKeyScope(&types.TenantAPIKeyScope{KeyID: 13, RateLimitPerMinute: 1}))
	r.GET("/x", APIKeyRateLimit(client), func(c *gin.Context) { c.Status(http.StatusOK) })
	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", w.Code)
	}
	want := apiKeyMinuteLimitKeyPrefix + "stg-42:13"
	for _, key := range mini.Keys() {
		if key == want {
			return
		}
	}
	t.Fatalf("expected namespaced redis key %q, got %v", want, mini.Keys())
}

// dailyRejectionKeepsMinuteBudget drives one limiter whose daily quota is
// raised after a daily rejection. If the rejected request had spent a minute
// slot, the minute budget would run out one request early.
func dailyRejectionKeepsMinuteBudget(t *testing.T, redisClient *redis.Client) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	scope := types.TenantAPIKeyScope{KeyID: 31, RateLimitPerMinute: 3, DailyQuota: 1}
	limiter := NewAPIKeyRateLimiters(redisClient)
	r := gin.New()
	r.Use(withAPIKeyScope(&scope))
	r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })

	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	rejected := requestRateLimited(r)
	if rejected.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429 for the daily quota", rejected.Code)
	}
	if got := rejected.Header().Get("Retry-After"); got != "3600" {
		t.Fatalf("Retry-After = %q, want 3600", got)
	}

	scope.DailyQuota = 10
	for i := 0; i < 2; i++ {
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf(
				"request after daily rejection %d status = %d, want 200: "+
					"a daily-rejected call must not spend a minute slot", i+1, w.Code,
			)
		}
	}
	if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 once the minute budget is exhausted", w.Code)
	}
}

func TestAPIKeyRateLimitDailyRejectionKeepsMinuteBudget(t *testing.T) {
	dailyRejectionKeepsMinuteBudget(t, nil)
}

func TestAPIKeyRateLimitRedisDailyRejectionKeepsMinuteBudget(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	dailyRejectionKeepsMinuteBudget(t, client)
}

// minuteRejectionKeepsDailyBudget is the symmetric case: a minute-denied
// request must not spend a daily slot, or bursts would exhaust the 24h quota.
func minuteRejectionKeepsDailyBudget(t *testing.T, redisClient *redis.Client) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	scope := types.TenantAPIKeyScope{KeyID: 32, RateLimitPerMinute: 1, DailyQuota: 2}
	limiter := NewAPIKeyRateLimiters(redisClient)
	r := gin.New()
	r.Use(withAPIKeyScope(&scope))
	r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })

	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request status = %d, want 200", w.Code)
	}
	rejected := requestRateLimited(r)
	if rejected.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429 for the minute budget", rejected.Code)
	}
	if got := rejected.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60", got)
	}

	scope.RateLimitPerMinute = 5
	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf(
			"request after minute rejection status = %d, want 200: "+
				"a minute-rejected call must not spend a daily slot", w.Code,
		)
	}
	exhausted := requestRateLimited(r)
	if exhausted.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 once the daily quota is exhausted", exhausted.Code)
	}
	if got := exhausted.Header().Get("Retry-After"); got != "3600" {
		t.Fatalf("Retry-After = %q, want 3600", got)
	}
}

func TestAPIKeyRateLimitMinuteRejectionKeepsDailyBudget(t *testing.T) {
	minuteRejectionKeepsDailyBudget(t, nil)
}

func TestAPIKeyRateLimitRedisMinuteRejectionKeepsDailyBudget(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	minuteRejectionKeepsDailyBudget(t, client)
}

// TestAPIKeyRateLimitFallsBackToLocalWhenRedisFails pins the degraded path:
// peek and consume must both fall back to the same local budget, or a Redis
// outage would either disable the limit or double-count it.
func TestAPIKeyRateLimitFallsBackToLocalWhenRedisFails(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	mini.Close()

	gin.SetMode(gin.TestMode)
	scope := &types.TenantAPIKeyScope{KeyID: 34, RateLimitPerMinute: 2, DailyQuota: 1}
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	r.GET("/x", NewAPIKeyRateLimiters(client).Middleware(), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("first request with Redis down status = %d, want 200", w.Code)
	}
	rejected := requestRateLimited(r)
	if rejected.Code != http.StatusTooManyRequests || rejected.Header().Get("Retry-After") != "3600" {
		t.Fatalf("second request = %d/%q, want 429/3600 (daily fallback budget)",
			rejected.Code, rejected.Header().Get("Retry-After"))
	}

	// A daily rejection must not consume the minute budget: with two minute
	// slots, this request would already be refused. The next request then
	// pins the minute side. The peek-side fail-open guard lives in
	// TestLimiterWouldAllowFallsBackToLocalAfterRedisError, where the closed
	// circuit does not mask it.
	scope.DailyQuota = 10
	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("request after daily rejection status = %d, want 200: daily must not spend minute budget", w.Code)
	}
	if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 once the local minute budget is exhausted", w.Code)
	}
}

// TestAPIKeyRateLimitConcurrentMinuteRejectsDoNotSpendDaily pins the burst
// behavior the sequential tests cannot see: when many requests pass both peeks
// and only one gets the minute slot, the losers must not have spent a daily
// slot. The old daily-first order left one daily hit per rejected request.
func TestAPIKeyRateLimitConcurrentMinuteRejectsDoNotSpendDaily(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	gin.SetMode(gin.TestMode)
	scope := &types.TenantAPIKeyScope{KeyID: 51, RateLimitPerMinute: 1, DailyQuota: 1000}
	limiter := NewAPIKeyRateLimiters(client)
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })

	const burst = 200
	start := make(chan struct{})
	results := make(chan int, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- requestRateLimited(r).Code
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	ok := 0
	for code := range results {
		if code == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("burst served %d requests, want 1", ok)
	}
	zcard, err := client.ZCard(context.Background(), apiKeyDailyLimitKeyPrefix+"51").Result()
	if err != nil {
		t.Fatalf("read daily zset: %v", err)
	}
	if zcard != 1 {
		t.Fatalf("daily zset cardinality = %d, want 1: minute-rejected bursts must not spend daily quota", zcard)
	}
}

// TestAPIKeyRateLimitConcurrentMinuteRejectsKeepLocalDaily is the local
// fallback counterpart: after a burst that only one request survived, the
// daily budget must still have all but that one slot left. The local variant
// is deterministic too: under the old daily-first order a request that lost
// the minute slot had already recorded a daily hit, so once the three daily
// slots are gone the post-burst request is refused by the daily quota
// regardless of interleaving. The Redis variant above additionally covers the
// race between peek and record across instances.
func TestAPIKeyRateLimitConcurrentMinuteRejectsKeepLocalDaily(t *testing.T) {
	gin.SetMode(gin.TestMode)
	scope := &types.TenantAPIKeyScope{KeyID: 52, RateLimitPerMinute: 1, DailyQuota: 3}
	limiter := NewAPIKeyRateLimiters(nil)
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })

	const burst = 100
	start := make(chan struct{})
	results := make(chan int, burst)
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- requestRateLimited(r).Code
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	ok := 0
	for code := range results {
		if code == http.StatusOK {
			ok++
		}
	}
	if ok != 1 {
		t.Fatalf("burst served %d requests, want 1", ok)
	}

	scope.RateLimitPerMinute = 10
	for i := 0; i < 2; i++ {
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf(
				"post-burst request %d status = %d, want 200: "+
					"only the served request may spend a daily slot", i+1, w.Code,
			)
		}
	}
	exhausted := requestRateLimited(r)
	if exhausted.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 once the daily quota is exhausted", exhausted.Code)
	}
	if got := exhausted.Header().Get("Retry-After"); got != "3600" {
		t.Fatalf("Retry-After = %q, want 3600", got)
	}
}
