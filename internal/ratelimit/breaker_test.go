package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// TestLimiterCanceledContextDoesNotOpenBreaker pins the breaker's input: a
// caller that disconnects must not disable shared Redis counting for every
// other key.
func TestLimiterCanceledContextDoesNotOpenBreaker(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, "breaker:test:", time.Minute, "inst")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !limiter.Allow(ctx, "canceled", 1) {
		t.Fatal("a canceled caller should fall back to the local budget")
	}

	if !limiter.Allow(context.Background(), "other", 1) {
		t.Fatal("the healthy request should be allowed")
	}
	if !mini.Exists("breaker:test:other") {
		t.Fatal("canceled context opened the breaker; the next key bypassed Redis")
	}
}

// TestLimiterBreakerWindowSkipsRedisThenRecovers pins the short circuit itself:
// within the window no Redis command is sent, and once it expires the limiter
// probes Redis again instead of staying stuck on the local budget.
func TestLimiterBreakerWindowSkipsRedisThenRecovers(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{
		Addr: mini.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond,
	})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, "breaker:", time.Minute, "inst")

	mini.Close()
	if !limiter.Allow(context.Background(), "k", 2) {
		t.Fatal("first hit while Redis is down should use the local budget")
	}
	if !limiter.Allow(context.Background(), "k", 2) {
		t.Fatal("second hit while Redis is down should use the local budget")
	}
	if limiter.Allow(context.Background(), "k", 2) {
		t.Fatal("the local fallback budget must count")
	}

	if err := mini.Restart(); err != nil {
		t.Fatalf("restart miniredis: %v", err)
	}
	before := mini.CommandCount()
	if !limiter.Allow(context.Background(), "k", 10) {
		t.Fatal("a request inside the breaker window should still be allowed")
	}
	if got := mini.CommandCount(); got != before {
		t.Fatalf("breaker window sent %d Redis commands, want none", got-before)
	}

	limiter.redisDownUntil.Store(time.Now().Add(-time.Second).UnixNano())
	if !limiter.Allow(context.Background(), "k", 10) {
		t.Fatal("the first request after the breaker window should be allowed")
	}
	if mini.CommandCount() == before {
		t.Fatal("expired breaker must probe Redis again")
	}
	if !mini.Exists("breaker:k") {
		t.Fatal("expired breaker did not record the hit in Redis")
	}
}
