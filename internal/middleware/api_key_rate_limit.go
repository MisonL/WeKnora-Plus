package middleware

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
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
// It owns no goroutine; expired local entries are swept inline at most once
// per cleanup interval.
type APIKeyRateLimiters struct {
	minute    *ratelimit.Limiter
	daily     *ratelimit.Limiter
	lastSweep atomic.Int64
}

// NewAPIKeyRateLimiters builds the shared limiters.
func NewAPIKeyRateLimiters(redisClient *redis.Client) *APIKeyRateLimiters {
	return &APIKeyRateLimiters{
		minute: ratelimit.New(redisClient, apiKeyLimitPrefix(apiKeyMinuteLimitKeyPrefix), time.Minute, ""),
		daily:  ratelimit.New(redisClient, apiKeyLimitPrefix(apiKeyDailyLimitKeyPrefix), 24*time.Hour, ""),
	}
}

// sweepLocal evicts expired local entries at most once per cleanup interval.
func (l *APIKeyRateLimiters) sweepLocal() {
	now := time.Now().UnixNano()
	last := l.lastSweep.Load()
	if now-last < int64(time.Minute) {
		return
	}
	if !l.lastSweep.CompareAndSwap(last, now) {
		return
	}
	l.minute.CleanupExpired()
	l.daily.CleanupExpired()
}

// Middleware enforces the per-key budgets stored on the key row. It runs
// after Auth (which puts the scope in the context) and after the API-key gate
// (so a route the key may not use never consumes budget). JWT principals and
// keys without limits pass straight through.
//
// Both budgets are peeked before either is spent, so a request rejected by the
// daily quota does not consume a minute slot (and vice versa). In the record
// step the minute budget is spent first: when concurrent requests race past
// the peeks, a minute rejection costs at most a seat that recovers within 60
// seconds, never a rolling-24h slot.
//
// While Redis is unreachable both limiters use process-local counters, which
// start empty: a key that already spent its Redis budget can get a fresh
// local budget during the outage. Single instance, the worst case is roughly
// twice the quota for the overlap window; with several replicas the factor
// grows with the replica count, and Lite (no Redis) has only local counters.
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
		ctx := c.Request.Context()
		l.sweepLocal()
		if scope.DailyQuota > 0 && !l.daily.WouldAllow(ctx, key, scope.DailyQuota) {
			abortAPIKeyRateLimited(c, "daily quota exceeded", time.Hour)
			return
		}
		if scope.RateLimitPerMinute > 0 && !l.minute.WouldAllow(ctx, key, scope.RateLimitPerMinute) {
			abortAPIKeyRateLimited(c, "rate limit exceeded", time.Minute)
			return
		}
		if scope.RateLimitPerMinute > 0 && !l.minute.Allow(ctx, key, scope.RateLimitPerMinute) {
			abortAPIKeyRateLimited(c, "rate limit exceeded", time.Minute)
			return
		}
		if scope.DailyQuota > 0 && !l.daily.Allow(ctx, key, scope.DailyQuota) {
			abortAPIKeyRateLimited(c, "daily quota exceeded", time.Hour)
			return
		}
		c.Next()
	}
}

// Usage reports how much of each window's budget keyID has already spent. It
// reads the same counters Middleware writes to and records nothing, so an
// operator can watch a key's live usage without the management page itself
// burning quota. A key that has never been throttled (Lite restart, or a
// budget that was just raised) reads as zero.
func (l *APIKeyRateLimiters) Usage(ctx context.Context, keyID uint64) (minuteUsed int64, dailyUsed int64) {
	if l == nil || l.minute == nil || l.daily == nil {
		return 0, 0
	}
	key := strconv.FormatUint(keyID, 10)
	return l.minute.Used(ctx, key), l.daily.Used(ctx, key)
}

// Reset clears keyID's counters in both windows so its budget starts over,
// which is how an operator unblocks a key after raising a limit that was
// already spent. Both windows are attempted even if one fails, and any failure
// is returned: a reset that silently missed the shared Redis window would leave
// the key throttled while the UI showed it back at zero.
func (l *APIKeyRateLimiters) Reset(ctx context.Context, keyID uint64) error {
	if l == nil || l.minute == nil || l.daily == nil {
		return nil
	}
	key := strconv.FormatUint(keyID, 10)
	return errors.Join(l.minute.Reset(ctx, key), l.daily.Reset(ctx, key))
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
