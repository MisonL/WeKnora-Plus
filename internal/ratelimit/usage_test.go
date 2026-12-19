package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// TestLocalUsedCountsHitsWithoutRecording pins the read-only contract the
// management UI depends on: Used reports how many hits sit inside the window
// and never spends budget itself. Without this, simply opening the API key
// list would consume the caller's quota.
func TestLocalUsedCountsHitsWithoutRecording(t *testing.T) {
	l := New(nil, "test:", time.Minute, "inst")
	ctx := context.Background()

	if got := l.Used(ctx, "missing"); got != 0 {
		t.Fatalf("Used on an unknown key = %d, want 0", got)
	}
	for i := 0; i < 2; i++ {
		if !l.Allow(ctx, "k", 3) {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	for i := 0; i < 5; i++ {
		if got := l.Used(ctx, "k"); got != 2 {
			t.Fatalf("Used read %d = %d, want 2 (a read must not record a hit)", i+1, got)
		}
	}
	if !l.Allow(ctx, "k", 3) {
		t.Fatal("third hit should be allowed")
	}
	if got := l.Used(ctx, "k"); got != 3 {
		t.Fatalf("Used = %d, want 3", got)
	}
	if l.Allow(ctx, "k", 3) {
		t.Fatal("a request over budget should be denied")
	}
	if got := l.Used(ctx, "k"); got != 3 {
		t.Fatalf("Used = %d after a denied request, want 3 (denied requests are not counted)", got)
	}
}

// TestLocalResetClearsWindow makes the reset button honest: after Reset the
// key starts from zero again instead of staying blocked until the window ends.
func TestLocalResetClearsWindow(t *testing.T) {
	l := New(nil, "test:", time.Minute, "inst")
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if !l.Allow(ctx, "k", 2) {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	if l.Allow(ctx, "k", 2) {
		t.Fatal("budget should be exhausted before the reset")
	}
	if err := l.Reset(ctx, "k"); err != nil {
		t.Fatalf("Reset without Redis: err = %v, want nil", err)
	}
	if got := l.Used(ctx, "k"); got != 0 {
		t.Fatalf("Used after Reset = %d, want 0", got)
	}
	if !l.Allow(ctx, "k", 2) {
		t.Fatal("Reset did not free the local budget")
	}
	// Other keys keep their own counters.
	if !l.Allow(ctx, "other", 1) {
		t.Fatal("a different key should still have budget")
	}
	if l.Allow(ctx, "other", 1) {
		t.Fatal("Reset must not clear other keys")
	}
}

// TestRedisUsedReportsWindowHits proves the shared counter is what the
// management page reads, so several replicas report the same usage.
func TestRedisUsedReportsWindowHits(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })

	l := New(client, "usage:test:", time.Minute, "inst")
	ctx := context.Background()

	if got := l.Used(ctx, "k"); got != 0 {
		t.Fatalf("Used on an uncounted key = %d, want 0", got)
	}
	for i := 0; i < 3; i++ {
		if !l.Allow(ctx, "k", 10) {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	for i := 0; i < 5; i++ {
		if got := l.Used(ctx, "k"); got != 3 {
			t.Fatalf("Used read %d = %d, want 3 (a read must not record a hit)", i+1, got)
		}
	}
	if n, err := client.ZCard(ctx, "usage:test:k").Result(); err != nil {
		t.Fatalf("ZCARD: %v", err)
	} else if n != 3 {
		t.Fatalf("Redis ZSET holds %d members, want 3", n)
	}
	if !mini.Exists("usage:test:k") {
		t.Fatal("Used dropped the Redis key; a read must not delete shared state")
	}
}

// TestRedisResetClearsSharedWindow covers both halves of the reset: the Redis
// window and the process-local fallback go to zero together, otherwise a later
// Redis outage would resurrect the old count.
func TestRedisResetClearsSharedWindow(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })

	l := New(client, "usage:test:", time.Minute, "inst")
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if !l.Allow(ctx, "k", 2) {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	if l.Allow(ctx, "k", 2) {
		t.Fatal("budget should be exhausted before the reset")
	}
	if err := l.Reset(ctx, "k"); err != nil {
		t.Fatalf("Reset: err = %v, want nil", err)
	}
	if mini.Exists("usage:test:k") {
		t.Fatal("Reset left the Redis window in place")
	}
	if got := l.Used(ctx, "k"); got != 0 {
		t.Fatalf("Used after Reset = %d, want 0", got)
	}
	if !l.Allow(ctx, "k", 2) {
		t.Fatal("Reset did not free the shared budget")
	}
}

// TestUsedFallsBackToLocalWhileBreakerOpen mirrors the Allow/WouldAllow
// contract: while the breaker holds, reading usage must not dial Redis on every
// call and must still report what the local fallback counted. The server stays
// alive here so "no commands sent" is a real assertion.
func TestUsedFallsBackToLocalWhileBreakerOpen(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{
		Addr: mini.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = client.Close() })

	l := New(client, "usage:test:", time.Minute, "inst")
	ctx := context.Background()

	l.redisDownUntil.Store(time.Now().Add(redisRetryAfter).UnixNano())
	for i := 0; i < 2; i++ {
		if !l.Allow(ctx, "k", 3) {
			t.Fatalf("hit %d with the breaker open should use the local budget", i+1)
		}
	}
	before := mini.CommandCount()
	for i := 0; i < 3; i++ {
		if got := l.Used(ctx, "k"); got != 2 {
			t.Fatalf("Used read %d = %d, want 2 from the local fallback", i+1, got)
		}
	}
	if got := mini.CommandCount(); got != before {
		t.Fatalf("Used sent %d Redis commands inside the breaker window, want none", got-before)
	}
}

// TestResetReportsRedisErrorButClearsLocal: a reset that cannot reach Redis is
// reported rather than swallowed, but the process-local counters still clear so
// the operator is not left holding a stale local budget.
func TestResetReportsRedisErrorButClearsLocal(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{
		Addr: mini.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = client.Close() })

	l := New(client, "usage:test:", time.Minute, "inst")
	ctx := context.Background()

	// Redis is already down, so these hits land in the local fallback; the
	// reset must clear that fallback even though the Redis delete fails.
	mini.Close()
	for i := 0; i < 2; i++ {
		if !l.Allow(ctx, "k", 3) {
			t.Fatalf("hit %d should be allowed", i+1)
		}
	}
	if err := l.Reset(ctx, "k"); err == nil {
		t.Fatal("Reset should report the Redis failure rather than hide it")
	}
	if got := l.Used(ctx, "k"); got != 0 {
		t.Fatalf("Used after Reset = %d, want 0 (local counters must clear anyway)", got)
	}
}

// TestLocalStaleEvictionKeepsReplacementEntry pins the interleaving where a
// check or reset has already decided to evict an entry, a concurrent request
// installs a replacement in the same slot, and the stale eviction then runs.
// An unconditional delete would wipe the replacement's recorded hits and let
// the local budget drift above its limit.
func TestLocalStaleEvictionKeepsReplacementEntry(t *testing.T) {
	lm := newLocalLimiter()
	stale := &localEntry{deleted: true}
	lm.entries.Store("k", stale)

	live := &localEntry{timestamps: []time.Time{time.Now()}}
	lm.entries.Store("k", live)

	// The stale goroutine resumes its eviction with the old pointer.
	lm.evictIfCurrent("k", stale)

	if got := lm.used("k", time.Minute); got != 1 {
		t.Fatalf("used = %d after a stale eviction, want 1 (the replacement entry's hit must survive)", got)
	}
	if v, ok := lm.entries.Load("k"); !ok || v.(*localEntry) != live {
		t.Fatal("the replacement entry was removed by a stale eviction")
	}
}
