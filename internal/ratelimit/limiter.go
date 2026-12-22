// Package ratelimit provides a Redis-backed sliding-window rate limiter with a
// local in-memory fallback when Redis is unavailable (Lite / single-instance).
package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const localCleanupInterval = time.Minute

// rateLimitScript atomically prunes expired ZSET members, checks the count,
// and conditionally records a new hit.
var rateLimitScript = redis.NewScript(`
local key     = KEYS[1]
local now     = tonumber(ARGV[1])
local window  = tonumber(ARGV[2])
local maxReq  = tonumber(ARGV[3])
local member  = ARGV[4]

redis.call('ZREMRANGEBYSCORE', key, 0, now - window)
local count = redis.call('ZCARD', key)
if count < maxReq then
    redis.call('ZADD', key, now, member)
    redis.call('PEXPIRE', key, window + 1000)
    return 1
end
return 0
`)

// rateLimitPeekScript prunes expired ZSET members and reports whether the key
// still has room, without recording a hit.
var rateLimitPeekScript = redis.NewScript(`
local key     = KEYS[1]
local now     = tonumber(ARGV[1])
local window  = tonumber(ARGV[2])
local maxReq  = tonumber(ARGV[3])

redis.call('ZREMRANGEBYSCORE', key, 0, now - window)
if redis.call('ZCARD', key) < maxReq then
    return 1
end
return 0
`)

// rateLimitUsageScript prunes expired ZSET members and returns how many hits
// remain inside the window without recording a new one.
var rateLimitUsageScript = redis.NewScript(`
local key     = KEYS[1]
local now     = tonumber(ARGV[1])
local window  = tonumber(ARGV[2])

redis.call('ZREMRANGEBYSCORE', key, 0, now - window)
return redis.call('ZCARD', key)
`)

// Limiter enforces per-key sliding-window limits. max is evaluated per Allow
// call so callers (e.g. embed channels) can vary budgets without rebuilding
// the limiter.
type Limiter struct {
	redis      *redis.Client
	local      *localLimiter
	keyPrefix  string
	window     time.Duration
	instanceID string
	seq        atomic.Uint64
	// redisDownUntil opens a short circuit after a Redis error so one request
	// does not pay the retry budget twice (a peek and then an allow) and an
	// outage does not double request latency. While the window is open the
	// breaker also holds a probe lease: after expiry only the lease holder
	// touches Redis, so a blackholed server sees at most one dial per lease
	// instead of one dial per in-flight request.
	redisDownUntil atomic.Int64
}

const (
	redisRetryAfter = 5 * time.Second
	// redisProbeLease bounds how long a single caller may probe a Redis that
	// has already failed. Concurrent requests arriving during the probe use
	// the local budget instead of each dialing the dead server.
	redisProbeLease = time.Second
)

// redisUsable reports whether the caller may talk to Redis. The second result
// says the caller took the post-expiry probe lease, so it is the one that must
// clear or re-arm the breaker when its probe finishes.
func (l *Limiter) redisUsable() (usable bool, probing bool) {
	if l.redis == nil {
		return false, false
	}
	now := time.Now().UnixNano()
	for {
		until := l.redisDownUntil.Load()
		switch {
		case until == 0:
			return true, false
		case until > now:
			return false, false
		default:
			if l.redisDownUntil.CompareAndSwap(until, now+redisProbeLease.Nanoseconds()) {
				return true, true
			}
		}
	}
}

func (l *Limiter) markRedisDown() {
	l.redisDownUntil.Store(time.Now().Add(redisRetryAfter).UnixNano())
}

// runRedis executes op against Redis when the breaker allows it. When it
// returns ok=true the result is authoritative; ok=false means the caller must
// use the local budget. A failure caused by the caller's own cancellation does
// not open the shared breaker: otherwise any client disconnect could disable
// shared counting for every other key.
func (l *Limiter) runRedis(ctx context.Context, op func() (bool, error)) (allowed bool, ok bool) {
	return runRedisValue(l, ctx, op)
}

// runRedisValue is the generic form of runRedis shared with the read-only
// counter, so Allow, WouldAllow and Used agree on breaker transitions.
func runRedisValue[T any](l *Limiter, ctx context.Context, op func() (T, error)) (value T, ok bool) {
	usable, probing := l.redisUsable()
	if !usable {
		return value, false
	}
	value, err := op()
	if err == nil {
		if probing {
			l.redisDownUntil.Store(0)
		}
		return value, true
	}
	if ctx.Err() == nil {
		l.markRedisDown()
	} else if probing {
		l.redisDownUntil.Store(0)
	}
	var zero T
	return zero, false
}

// New constructs a limiter. keyPrefix should include a trailing delimiter
// (e.g. "embed:ratelimit:"). When redis is nil, only the local fallback runs.
func New(redisClient *redis.Client, keyPrefix string, window time.Duration, instanceID string) *Limiter {
	if window <= 0 {
		window = time.Minute
	}
	if instanceID == "" {
		instanceID = uuid.New().String()
	}
	return &Limiter{
		redis:      redisClient,
		local:      newLocalLimiter(),
		keyPrefix:  keyPrefix,
		window:     window,
		instanceID: instanceID,
	}
}

// Allow reports whether key is within budget for the current window.
func (l *Limiter) Allow(ctx context.Context, key string, max int) bool {
	if max <= 0 {
		return true
	}
	if allowed, ok := l.runRedis(ctx, func() (bool, error) {
		return l.redisAllow(ctx, key, max)
	}); ok {
		return allowed
	}
	return l.local.allow(key, l.window, max)
}

// nextMember builds a ZSET member that is unique per request. Using only
// instanceID:nowMs collapsed every request within the same millisecond into
// a single member, so bursts were undercounted (ZCARD stayed 1 no matter how
// many requests arrived in that millisecond).
func (l *Limiter) nextMember(nowMs int64) string {
	return fmt.Sprintf("%s:%d:%d", l.instanceID, nowMs, l.seq.Add(1))
}

func (l *Limiter) redisAllow(ctx context.Context, key string, max int) (bool, error) {
	redisKey := l.keyPrefix + key
	nowMs := time.Now().UnixMilli()
	windowMs := l.window.Milliseconds()
	member := l.nextMember(nowMs)

	result, err := rateLimitScript.Run(ctx, l.redis,
		[]string{redisKey},
		nowMs, windowMs, max, member,
	).Int64()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

// WouldAllow reports whether key has room for another hit without recording
// one. It lets a caller check several budgets before spending any of them;
// the answer is only a snapshot, so a concurrent request can still take the
// last slot before a following Allow.
func (l *Limiter) WouldAllow(ctx context.Context, key string, limit int) bool {
	if limit <= 0 {
		return true
	}
	if allowed, ok := l.runRedis(ctx, func() (bool, error) {
		return l.redisWouldAllow(ctx, key, limit)
	}); ok {
		return allowed
	}
	return l.local.wouldAllow(key, l.window, limit)
}

func (l *Limiter) redisWouldAllow(ctx context.Context, key string, limit int) (bool, error) {
	redisKey := l.keyPrefix + key
	result, err := rateLimitPeekScript.Run(ctx, l.redis,
		[]string{redisKey},
		time.Now().UnixMilli(), l.window.Milliseconds(), limit,
	).Int64()
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

// Used reports how many hits sit inside the current window for key without
// recording one. It reads the shared Redis counter when the breaker allows it
// and the process-local counter otherwise, so management pages keep working on
// Lite deployments and during Redis outages.
func (l *Limiter) Used(ctx context.Context, key string) int64 {
	if used, ok := runRedisValue(l, ctx, func() (int64, error) {
		return l.redisUsed(ctx, key)
	}); ok {
		return used
	}
	return l.local.used(key, l.window)
}

func (l *Limiter) redisUsed(ctx context.Context, key string) (int64, error) {
	redisKey := l.keyPrefix + key
	return rateLimitUsageScript.Run(ctx, l.redis,
		[]string{redisKey},
		time.Now().UnixMilli(), l.window.Milliseconds(),
	).Int64()
}

// Reset clears the current window for key in both Redis and the local
// fallback so the next request starts from zero. A Redis failure is returned
// instead of swallowed: the caller is resetting a budget on purpose, and
// pretending success while the shared counter survives would make the limit
// fire again right after the reset. The local counter clears either way.
func (l *Limiter) Reset(ctx context.Context, key string) error {
	var redisErr error
	if l.redis != nil {
		if err := l.redis.Del(ctx, l.keyPrefix+key).Err(); err != nil {
			if ctx.Err() == nil {
				l.markRedisDown()
			}
			redisErr = err
		}
	}
	l.local.reset(key)
	return redisErr
}

// StartCleanup runs periodic eviction for the local fallback map. No-op when
// only Redis is in use, but cheap to call either way.
func (l *Limiter) StartCleanup(stopCh <-chan struct{}) {
	l.local.startCleanup(l.window, stopCh)
}

// CleanupExpired evicts local entries whose hits have all expired. Long-lived
// limiters shared by the whole process call it opportunistically instead of
// owning a cleanup goroutine that needs a shutdown hook.
func (l *Limiter) CleanupExpired() {
	l.local.cleanup(l.window)
}

type localEntry struct {
	mu         sync.Mutex
	timestamps []time.Time
	deleted    bool
}

type localLimiter struct {
	entries sync.Map // key -> *localEntry
}

func newLocalLimiter() *localLimiter {
	return &localLimiter{}
}

func (l *localLimiter) allow(key string, window time.Duration, max int) bool {
	return l.check(key, window, max, true)
}

func (l *localLimiter) wouldAllow(key string, window time.Duration, limit int) bool {
	return l.check(key, window, limit, false)
}

func (l *localLimiter) check(key string, window time.Duration, limit int, record bool) bool {
	now := time.Now()
	cutoff := now.Add(-window)

	for {
		val, _ := l.entries.LoadOrStore(key, &localEntry{})
		entry := val.(*localEntry)

		entry.mu.Lock()
		if entry.deleted {
			entry.mu.Unlock()
			l.evictIfCurrent(key, entry)
			continue
		}

		valid := entry.timestamps[:0]
		for _, t := range entry.timestamps {
			if t.After(cutoff) {
				valid = append(valid, t)
			}
		}
		entry.timestamps = valid

		if len(entry.timestamps) >= limit {
			entry.mu.Unlock()
			return false
		}
		if record {
			entry.timestamps = append(entry.timestamps, now)
		}
		entry.mu.Unlock()
		return true
	}
}

// used counts hits inside the window without creating an entry or recording
// one. Expired timestamps are pruned on the way so the map stays bounded.
func (l *localLimiter) used(key string, window time.Duration) int64 {
	val, ok := l.entries.Load(key)
	if !ok {
		return 0
	}
	entry := val.(*localEntry)
	cutoff := time.Now().Add(-window)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.deleted {
		return 0
	}
	valid := entry.timestamps[:0]
	for _, t := range entry.timestamps {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	entry.timestamps = valid
	return int64(len(valid))
}

// reset drops the entry the same way cleanup does, so a concurrent check that
// already holds the old entry observes deleted and starts a fresh one.
func (l *localLimiter) reset(key string) {
	val, ok := l.entries.Load(key)
	if !ok {
		return
	}
	entry := val.(*localEntry)
	entry.mu.Lock()
	entry.deleted = true
	entry.timestamps = nil
	entry.mu.Unlock()
	l.evictIfCurrent(key, entry)
}

// evictIfCurrent removes the map slot for key only while it still points at
// entry. A concurrent check or reset may already have replaced the entry with
// a fresh one; an unconditional delete would drop the replacement's recorded
// hits and let the local limiter under-count.
func (l *localLimiter) evictIfCurrent(key string, entry *localEntry) {
	l.entries.CompareAndDelete(key, entry)
}

func (l *localLimiter) startCleanup(window time.Duration, stopCh <-chan struct{}) {
	if window <= 0 {
		window = time.Minute
	}
	ticker := time.NewTicker(localCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.cleanup(window)
		case <-stopCh:
			return
		}
	}
}

func (l *localLimiter) cleanup(window time.Duration) {
	if window <= 0 {
		window = time.Minute
	}
	// Evict against the limiter's own window, not a hardcoded minute, so
	// non-minute limiters (e.g. a per-day cap) are not dropped early.
	cutoff := time.Now().Add(-window)
	l.entries.Range(func(key, val any) bool {
		entry := val.(*localEntry)
		entry.mu.Lock()
		allExpired := true
		for _, t := range entry.timestamps {
			if t.After(cutoff) {
				allExpired = false
				break
			}
		}
		if allExpired {
			entry.deleted = true
			// Every key in this map is written by the limiter itself as a string.
			l.evictIfCurrent(key.(string), entry)
		}
		entry.mu.Unlock()
		return true
	})
}
