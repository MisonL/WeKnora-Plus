package middleware

import (
	"net/http"
	"os"
	"strconv"
	"strings"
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

// apiKeyLimitPrefix appends WEKNORA_REDIS_NAMESPACE when set, matching the
// other Redis consumers, so deployments sharing one Redis instance do not
// collide on numeric key ids and consume each other's budgets.
func apiKeyLimitPrefix(base string) string {
	if ns := strings.TrimSpace(os.Getenv("WEKNORA_REDIS_NAMESPACE")); ns != "" {
		return base + ns + ":"
	}
	return base
}

// APIKeyRateLimiters owns one minute limiter and one daily limiter for a
// server. Create it once and mount Middleware() on every route surface that
// enforces API-key budgets (/api/v1 and /files): the local no-Redis fallback
// keeps its state per limiter instance, so two independently built instances
// would each allow the full budget and let a key exceed its combined quota.
type APIKeyRateLimiters struct {
	minute *ratelimit.Limiter
	daily  *ratelimit.Limiter
}

// NewAPIKeyRateLimiters builds the shared limiters and starts their local
// cleanup loops.
func NewAPIKeyRateLimiters(redisClient *redis.Client) *APIKeyRateLimiters {
	minute := ratelimit.New(redisClient, apiKeyLimitPrefix(apiKeyMinuteLimitKeyPrefix), time.Minute, "")
	daily := ratelimit.New(redisClient, apiKeyLimitPrefix(apiKeyDailyLimitKeyPrefix), 24*time.Hour, "")
	stopCh := make(chan struct{})
	go minute.StartCleanup(stopCh)
	go daily.StartCleanup(stopCh)
	return &APIKeyRateLimiters{minute: minute, daily: daily}
}

// Middleware enforces the per-key budgets stored on the key row. It runs
// after Auth (which puts the scope in the context) and after the API-key gate
// (so a route the key may not use never consumes budget). JWT principals and
// keys without limits pass straight through.
//
// The daily quota is a rolling 24-hour window rather than a calendar day: it
// cannot be reset by firing a burst just after midnight, and it needs no
// midnight-boundary bookkeeping.
func (l *APIKeyRateLimiters) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		scope, ok := types.TenantAPIKeyScopeFromContext(c.Request.Context())
		if !ok || (scope.RateLimitPerMinute <= 0 && scope.DailyQuota <= 0) {
			c.Next()
			return
		}
		key := strconv.FormatUint(scope.KeyID, 10)
		if scope.RateLimitPerMinute > 0 &&
			!l.minute.Allow(c.Request.Context(), key, scope.RateLimitPerMinute) {
			abortAPIKeyRateLimited(c, "rate limit exceeded", time.Minute)
			return
		}
		if scope.DailyQuota > 0 && !l.daily.Allow(c.Request.Context(), key, scope.DailyQuota) {
			abortAPIKeyRateLimited(c, "daily quota exceeded", time.Hour)
			return
		}
		c.Next()
	}
}

// APIKeyRateLimit builds a standalone limiter and returns its middleware.
// Server wiring should prefer NewAPIKeyRateLimiters + Middleware so /api/v1
// and /files share one instance.
func APIKeyRateLimit(redisClient *redis.Client) gin.HandlerFunc {
	return NewAPIKeyRateLimiters(redisClient).Middleware()
}

func abortAPIKeyRateLimited(c *gin.Context, message string, retryAfter time.Duration) {
	seconds := int((retryAfter + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	c.Header("Retry-After", strconv.Itoa(seconds))
	c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": message})
}
