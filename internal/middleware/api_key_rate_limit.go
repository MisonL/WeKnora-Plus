package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const (
	apiKeyMinuteLimitKeyPrefix = "apikey:ratelimit:min:"
	apiKeyDailyLimitKeyPrefix  = "apikey:quota:day:"
)

// APIKeyRateLimit enforces the per-key budgets stored on the key row. It runs
// after Auth (which puts the scope in the context) and after the API-key gate
// (so a route the key may not use never consumes budget). JWT principals and
// keys without limits pass straight through.
//
// The daily quota is a rolling 24-hour window rather than a calendar day: it
// cannot be reset by firing a burst just after midnight, and it needs no
// midnight-boundary bookkeeping.
func APIKeyRateLimit(redisClient *redis.Client) gin.HandlerFunc {
	minute := ratelimit.New(redisClient, apiKeyMinuteLimitKeyPrefix, time.Minute, "")
	daily := ratelimit.New(redisClient, apiKeyDailyLimitKeyPrefix, 24*time.Hour, "")
	stopCh := make(chan struct{})
	go minute.StartCleanup(stopCh)
	go daily.StartCleanup(stopCh)
	return func(c *gin.Context) {
		scope, ok := types.TenantAPIKeyScopeFromContext(c.Request.Context())
		if !ok || (scope.RateLimitPerMinute <= 0 && scope.DailyQuota <= 0) {
			c.Next()
			return
		}
		key := strconv.FormatUint(scope.KeyID, 10)
		if scope.RateLimitPerMinute > 0 &&
			!minute.Allow(c.Request.Context(), key, scope.RateLimitPerMinute) {
			abortAPIKeyRateLimited(c, "rate limit exceeded", time.Minute)
			return
		}
		if scope.DailyQuota > 0 && !daily.Allow(c.Request.Context(), key, scope.DailyQuota) {
			abortAPIKeyRateLimited(c, "daily quota exceeded", time.Hour)
			return
		}
		c.Next()
	}
}

func abortAPIKeyRateLimited(c *gin.Context, message string, retryAfter time.Duration) {
	seconds := int((retryAfter + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	c.Header("Retry-After", strconv.Itoa(seconds))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": message})
}
