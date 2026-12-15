package handler

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Real-Redis verification of the CAS replay guard. The closed-port
// fail-closed path is covered by TestCASReplayGuardFailsClosedWhenStoreUnavailable;
// this test proves the mark, its per-ticket scope and its TTL against an
// actual server, which miniredis only approximates.

func casIntegrationRedis(t *testing.T) *redis.Client {
	t.Helper()
	addr := strings.TrimSpace(os.Getenv("WEKNORA_TEST_REDIS_ADDR"))
	if addr == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatalf("WEKNORA_TEST_REDIS_ADDR is required when WEKNORA_REQUIRE_INTEGRATION=1")
		}
		t.Skip("set WEKNORA_TEST_REDIS_ADDR to run against a real Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: 2 * time.Second})
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatalf("redis %s unreachable: %v", addr, err)
	}
	return client
}

func TestCASReplayGuardRealRedisMarksTicketOnce(t *testing.T) {
	client := casIntegrationRedis(t)
	guard := newCASReplayGuard(client)
	ctx := context.Background()
	ticket := "it.a." + uuid.NewString()
	other := "it.b." + uuid.NewString()
	t.Cleanup(func() {
		client.Del(ctx, "cas-jwt:replay:"+casTicketReplayKey(ticket))
		client.Del(ctx, "cas-jwt:replay:"+casTicketReplayKey(other))
	})

	if !guard.consume(ctx, ticket, time.Minute) {
		t.Fatal("the first exchange must be allowed")
	}
	if guard.consume(ctx, ticket, time.Minute) {
		t.Fatal("a replay inside the TTL must be rejected")
	}
	if !guard.consume(ctx, other, time.Minute) {
		t.Fatal("a different ticket must not be blocked")
	}

	ttl, err := client.TTL(ctx, "cas-jwt:replay:"+casTicketReplayKey(ticket)).Result()
	if err != nil || ttl <= 0 || ttl > time.Minute {
		t.Fatalf("the replay mark must expire with the ticket, ttl=%v err=%v", ttl, err)
	}
}
