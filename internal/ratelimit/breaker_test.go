package ratelimit

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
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
	if !limiter.WouldAllow(ctx, "canceled-peek", 1) {
		t.Fatal("a canceled peek should fall back to the local budget")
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
	before = mini.CommandCount()
	if !limiter.Allow(context.Background(), "k", 15) {
		t.Fatal("the request after recovery should be allowed")
	}
	if mini.CommandCount() == before {
		t.Fatal("a successful probe must clear the breaker, not leave later requests on the lease path")
	}
	if got := limiter.redisDownUntil.Load(); got != 0 {
		t.Fatalf("breaker state after a successful probe = %d, want 0", got)
	}
}

// TestLimiterWouldAllowFallsBackToLocalAfterRedisError pins the peek side of
// the degraded path. The breaker test above can hide it: while the circuit is
// open no Redis call happens at all. Here the circuit is expired but Redis is
// still down, so the peek itself must fall back to the local budget.
func TestLimiterWouldAllowFallsBackToLocalAfterRedisError(t *testing.T) {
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
	limiter.redisDownUntil.Store(time.Now().Add(-time.Second).UnixNano())

	// Reading the local budget is different from failing closed: with one of
	// two slots used the peek must still see room. Two peeks in a row also
	// prove the peek itself records nothing.
	if !limiter.WouldAllow(context.Background(), "k", 2) {
		t.Fatal("the peek failed closed instead of reading the local budget")
	}
	if !limiter.WouldAllow(context.Background(), "k", 2) {
		t.Fatal("the peek recorded a hit")
	}
	if limiter.WouldAllow(context.Background(), "k", 1) {
		t.Fatal("the peek fell open instead of reading the used local budget")
	}
	if limiter.redisDownUntil.Load() <= time.Now().UnixNano() {
		t.Fatal("a failed peek must re-arm the breaker for other requests")
	}
}

// deadRedis accepts connections but never answers, which is how a hung or
// blackholed Redis behaves. It counts dials and how many were in flight at
// once, so tests can tell a lease-shaped bound from one dial per request.
type deadRedis struct {
	addr     string
	accepted *atomic.Int32
	peak     *atomic.Int32
}

func startDeadRedis(t *testing.T) *deadRedis {
	t.Helper()
	var accepted, inFlight, peak atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			cur := inFlight.Add(1)
			for {
				p := peak.Load()
				if cur <= p || peak.CompareAndSwap(p, cur) {
					break
				}
			}
			go func() {
				defer inFlight.Add(-1)
				defer func() { _ = conn.Close() }()
				// Read until the client gives up (its read timeout closes the
				// connection), so inFlight only counts dials still waiting.
				buf := make([]byte, 256)
				for {
					if _, err := conn.Read(buf); err != nil {
						return
					}
				}
			}()
		}
	}()
	return &deadRedis{addr: ln.Addr().String(), accepted: &accepted, peak: &peak}
}

// TestLimiterBreakerProbeLeaseBoundsConcurrentDials pins the amplification
// bound: once the breaker expires against a server that accepts connections
// but never answers, only the lease holder may dial. Without the lease every
// in-flight request would dial the dead server and pay its own read timeout.
func TestLimiterBreakerProbeLeaseBoundsConcurrentDials(t *testing.T) {
	dead := startDeadRedis(t)
	client := redis.NewClient(&redis.Options{
		Addr: dead.addr, MaxRetries: -1,
		DialTimeout: 500 * time.Millisecond, ReadTimeout: 100 * time.Millisecond,
	})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, "lease:", time.Minute, "inst")

	// Redis failed once already and the retry window just expired.
	limiter.redisDownUntil.Store(time.Now().Add(-time.Second).UnixNano())

	const callers = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if !limiter.Allow(context.Background(), "k", callers) {
				t.Error("local fallback rejected a caller within budget")
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := dead.accepted.Load(); got < 1 || got > 2 {
		t.Fatalf("%d concurrent dials reached the dead server, want 1 or 2 (probe lease)", got)
	}
	if got := dead.peak.Load(); got > 2 {
		t.Fatalf("%d dials were in flight at once, want at most 2 (probe lease)", got)
	}
}

// A probe that outlives the lease (the default client read timeout is longer
// than the lease) must still hand over at the lease rate, not let every
// waiting request dial.
func TestLimiterProbeLeaseRateHoldsWhenProbeOutlivesIt(t *testing.T) {
	dead := startDeadRedis(t)
	client := redis.NewClient(&redis.Options{
		Addr: dead.addr, MaxRetries: -1,
		DialTimeout: 500 * time.Millisecond, ReadTimeout: 1500 * time.Millisecond,
	})
	t.Cleanup(func() { _ = client.Close() })
	limiter := New(client, "lease:", time.Minute, "inst")
	limiter.redisDownUntil.Store(time.Now().Add(-time.Second).UnixNano())

	const callers = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if !limiter.Allow(context.Background(), "k", callers) {
				t.Error("local fallback rejected a caller within budget")
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := dead.accepted.Load(); got < 1 || got > 3 {
		t.Fatalf("%d dials reached the dead server, want at most 3 while probes outlive the lease", got)
	}
	if got := dead.peak.Load(); got > 3 {
		t.Fatalf("%d dials were in flight at once, want at most 3 (one per lease)", got)
	}
}
