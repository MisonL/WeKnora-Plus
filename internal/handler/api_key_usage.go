package handler

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// APIKeyUsageStore reads and clears the sliding-window counters behind the
// per-key request limits. *middleware.APIKeyRateLimiters implements it, and the
// router binds that very instance to the handlers so the numbers an operator
// sees are the numbers the throttle enforces (a second instance would carry its
// own local fallback state and disagree during a Redis outage).
type APIKeyUsageStore interface {
	Usage(ctx context.Context, keyID uint64) (minuteUsed int64, dailyUsed int64)
	Reset(ctx context.Context, keyID uint64) error
}

// apiKeyUsageResponse is the per-key usage block returned to the management UI.
// Both counters are absolute hits inside the active window, never a remaining
// budget: the caller subtracts them from rate_limit_per_minute / daily_quota, so
// an operator who raises a limit sees the same usage drop to "more remaining"
// without any reset.
type apiKeyUsageResponse struct {
	MinuteUsed int64 `json:"minute_used"`
	DailyUsed  int64 `json:"daily_used"`
}

// apiKeyUsageFor reads one key's counters.
//
// A key with neither limit configured is never counted by the middleware, so it
// reports zeros without a read (this keeps an unlimited key out of the Redis
// round-trips a list request would otherwise pay per row). For a limited key, a
// window the key does not limit is reported as zero even when the store has a
// number: a limit that was just removed leaves its counter behind until the
// window passes, and showing it would suggest the key is still being throttled.
// A nil store means usage tracking was never wired (unit tests, a handler
// constructed without the router), and the caller omits the block entirely.
func apiKeyUsageFor(ctx context.Context, store APIKeyUsageStore, key *types.TenantAPIKey) *apiKeyUsageResponse {
	if store == nil || key == nil {
		return nil
	}
	if key.RateLimitPerMinute <= 0 && key.DailyQuota <= 0 {
		return &apiKeyUsageResponse{}
	}
	minuteUsed, dailyUsed := store.Usage(ctx, key.ID)
	usage := &apiKeyUsageResponse{}
	if key.RateLimitPerMinute > 0 {
		usage.MinuteUsed = minuteUsed
	}
	if key.DailyQuota > 0 {
		usage.DailyUsed = dailyUsed
	}
	return usage
}
