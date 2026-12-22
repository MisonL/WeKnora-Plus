package middleware

import (
	"context"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

// usageRouter wires one shared limiter behind an API-key scope so the counted
// requests are exactly the ones the middleware let through.
func usageRouter(t *testing.T, limiter *APIKeyRateLimiters, scope *types.TenantAPIKeyScope) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(withAPIKeyScope(scope))
	r.GET("/x", limiter.Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

// TestAPIKeyUsageReflectsCountedRequests is the core promise of the feature:
// the management page shows what the throttle has already spent, and a denied
// request is not counted again by the read.
func TestAPIKeyUsageReflectsCountedRequests(t *testing.T) {
	limiter := NewAPIKeyRateLimiters(nil)
	scope := &types.TenantAPIKeyScope{KeyID: 41, RateLimitPerMinute: 2, DailyQuota: 5}
	r := usageRouter(t, limiter, scope)
	ctx := context.Background()

	if minuteUsed, dailyUsed := limiter.Usage(ctx, 41); minuteUsed != 0 || dailyUsed != 0 {
		t.Fatalf("usage before any request = (%d, %d), want (0, 0)", minuteUsed, dailyUsed)
	}
	for i := 0; i < 2; i++ {
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i+1, w.Code)
		}
	}
	if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third request status = %d, want 429", w.Code)
	}
	for i := 0; i < 4; i++ {
		minuteUsed, dailyUsed := limiter.Usage(ctx, 41)
		if minuteUsed != 2 || dailyUsed != 2 {
			t.Fatalf("usage read %d = (%d, %d), want (2, 2): reading must not spend budget",
				i+1, minuteUsed, dailyUsed)
		}
	}
}

// TestAPIKeyUsageCountsBothSurfaces covers the /api/v1 + /files contract: the
// two route surfaces share one limiter instance, so usage accumulates across
// both instead of being reported per surface.
func TestAPIKeyUsageCountsBothSurfaces(t *testing.T) {
	limiter := NewAPIKeyRateLimiters(nil)
	scope := &types.TenantAPIKeyScope{KeyID: 42, RateLimitPerMinute: 10, DailyQuota: 10}
	v1 := usageRouter(t, limiter, scope)
	files := usageRouter(t, limiter, scope)
	ctx := context.Background()

	if w := requestRateLimited(v1); w.Code != http.StatusOK {
		t.Fatalf("api surface status = %d, want 200", w.Code)
	}
	if w := requestRateLimited(files); w.Code != http.StatusOK {
		t.Fatalf("files surface status = %d, want 200", w.Code)
	}
	if minuteUsed, dailyUsed := limiter.Usage(ctx, 42); minuteUsed != 2 || dailyUsed != 2 {
		t.Fatalf("usage across surfaces = (%d, %d), want (2, 2)", minuteUsed, dailyUsed)
	}
}

// TestAPIKeyUsageReadsSharedRedisWindow proves a second process (modelled by a
// second limiter instance over the same Redis) sees the same counters, and that
// reading does not add members to the window.
func TestAPIKeyUsageReadsSharedRedisWindow(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	writer := NewAPIKeyRateLimiters(client)
	scope := &types.TenantAPIKeyScope{KeyID: 43, RateLimitPerMinute: 10, DailyQuota: 10}
	r := usageRouter(t, writer, scope)
	for i := 0; i < 3; i++ {
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i+1, w.Code)
		}
	}

	reader := NewAPIKeyRateLimiters(client)
	for i := 0; i < 3; i++ {
		minuteUsed, dailyUsed := reader.Usage(ctx, 43)
		if minuteUsed != 3 || dailyUsed != 3 {
			t.Fatalf("reader usage %d = (%d, %d), want (3, 3) from the shared Redis window",
				i+1, minuteUsed, dailyUsed)
		}
	}
	if n, err := client.ZCard(ctx, apiKeyMinuteLimitKeyPrefix+"43").Result(); err != nil {
		t.Fatalf("ZCARD: %v", err)
	} else if n != 3 {
		t.Fatalf("minute window holds %d members after reads, want 3", n)
	}
}

// TestAPIKeyUsageResetFreesBudget checks the reset against the live throttle:
// after clearing, a request that was getting 429 succeeds and usage restarts
// from zero, in both the shared (Redis) and the local fallback.
func TestAPIKeyUsageResetFreesBudget(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		limiter := NewAPIKeyRateLimiters(nil)
		scope := &types.TenantAPIKeyScope{KeyID: 44, RateLimitPerMinute: 1, DailyQuota: 1}
		r := usageRouter(t, limiter, scope)
		ctx := context.Background()

		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("first request status = %d, want 200", w.Code)
		}
		if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request status = %d, want 429", w.Code)
		}
		if err := limiter.Reset(ctx, 44); err != nil {
			t.Fatalf("Reset: err = %v, want nil", err)
		}
		if minuteUsed, dailyUsed := limiter.Usage(ctx, 44); minuteUsed != 0 || dailyUsed != 0 {
			t.Fatalf("usage after Reset = (%d, %d), want (0, 0)", minuteUsed, dailyUsed)
		}
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("request after Reset status = %d, want 200", w.Code)
		}
	})

	t.Run("redis", func(t *testing.T) {
		t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
		mini := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		ctx := context.Background()

		limiter := NewAPIKeyRateLimiters(client)
		scope := &types.TenantAPIKeyScope{KeyID: 45, RateLimitPerMinute: 1, DailyQuota: 1}
		r := usageRouter(t, limiter, scope)
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("first request status = %d, want 200", w.Code)
		}
		if w := requestRateLimited(r); w.Code != http.StatusTooManyRequests {
			t.Fatalf("second request status = %d, want 429", w.Code)
		}
		if err := limiter.Reset(ctx, 45); err != nil {
			t.Fatalf("Reset: err = %v, want nil", err)
		}
		for _, key := range []string{apiKeyMinuteLimitKeyPrefix + "45", apiKeyDailyLimitKeyPrefix + "45"} {
			if mini.Exists(key) {
				t.Fatalf("Reset left %q in Redis", key)
			}
		}
		if minuteUsed, dailyUsed := limiter.Usage(ctx, 45); minuteUsed != 0 || dailyUsed != 0 {
			t.Fatalf("usage after Reset = (%d, %d), want (0, 0)", minuteUsed, dailyUsed)
		}
		if w := requestRateLimited(r); w.Code != http.StatusOK {
			t.Fatalf("request after Reset status = %d, want 200", w.Code)
		}
	})
}

// TestAPIKeyUsageResetIsNamespaced pins that reset targets the same Redis keys
// the throttle writes, namespace included. A reset built on the un-prefixed key
// would report success while the budget stayed spent.
func TestAPIKeyUsageResetIsNamespaced(t *testing.T) {
	t.Setenv("WEKNORA_REDIS_NAMESPACE", "stg-7")
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	limiter := NewAPIKeyRateLimiters(client)
	scope := &types.TenantAPIKeyScope{KeyID: 46, RateLimitPerMinute: 2, DailyQuota: 2}
	r := usageRouter(t, limiter, scope)
	if w := requestRateLimited(r); w.Code != http.StatusOK {
		t.Fatalf("request status = %d, want 200", w.Code)
	}
	minuteKey := apiKeyMinuteLimitKeyPrefix + "stg-7:46"
	dailyKey := apiKeyDailyLimitKeyPrefix + "stg-7:46"
	if !mini.Exists(minuteKey) || !mini.Exists(dailyKey) {
		t.Fatalf("expected namespaced windows %q and %q, got %v", minuteKey, dailyKey, mini.Keys())
	}
	if minuteUsed, dailyUsed := limiter.Usage(ctx, 46); minuteUsed != 1 || dailyUsed != 1 {
		t.Fatalf("namespaced usage = (%d, %d), want (1, 1)", minuteUsed, dailyUsed)
	}
	if err := limiter.Reset(ctx, 46); err != nil {
		t.Fatalf("Reset: err = %v, want nil", err)
	}
	if mini.Exists(minuteKey) || mini.Exists(dailyKey) {
		t.Fatalf("Reset left namespaced windows behind: %v", mini.Keys())
	}
}

// TestAPIKeyUsageReportsNothingForUnknownKey is the Lite / cold-start default:
// a key that never made a request reads as zero rather than an error, so the
// list can render it directly.
func TestAPIKeyUsageReportsNothingForUnknownKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limiter *APIKeyRateLimiters
	}{
		{"local", NewAPIKeyRateLimiters(nil)},
		{"redis", func() *APIKeyRateLimiters {
			t.Setenv("WEKNORA_REDIS_NAMESPACE", "")
			mini := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			return NewAPIKeyRateLimiters(client)
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if minuteUsed, dailyUsed := tc.limiter.Usage(context.Background(), 999); minuteUsed != 0 || dailyUsed != 0 {
				t.Fatalf("usage for an unused key = (%d, %d), want (0, 0)", minuteUsed, dailyUsed)
			}
		})
	}
}
