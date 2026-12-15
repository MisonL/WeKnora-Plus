package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/types"
)

// Real-Redis verification of the verification-mail counter: the Lua script
// keeps INCR and EXPIRE in one step, so the cap holds on an actual server and
// a counter that lost its TTL heals on the next request. miniredis covers the
// script logic; these tests prove the semantics against the real engine.

func verificationIntegrationRedis(t *testing.T) *redis.Client {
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

func newRedisVerificationService(client *redis.Client, mail *verificationMailStub) *emailVerificationService {
	return NewEmailVerificationService(&verificationRepoStub{}, &verificationUserSvcStub{}, mail,
		activeVerificationSettings(), client).(*emailVerificationService)
}

func verificationSendKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(email)))
	return "email-verification:send:" + hex.EncodeToString(sum[:])
}

func TestEmailVerificationRateLimitRealRedisCapsPerAddress(t *testing.T) {
	client := verificationIntegrationRedis(t)
	svc := newRedisVerificationService(client, &verificationMailStub{})
	ctx := context.Background()
	email := "it-" + uuid.NewString() + "@example.com"
	other := "it-" + uuid.NewString() + "@example.com"
	t.Cleanup(func() {
		client.Del(ctx, verificationSendKey(email))
		client.Del(ctx, verificationSendKey(other))
	})

	for i := 1; i <= emailVerificationEmailCap; i++ {
		if !svc.allowEmailRequest(ctx, email) {
			t.Fatalf("request %d inside the cap must be allowed", i)
		}
	}
	if svc.allowEmailRequest(ctx, email) {
		t.Fatal("the request over the cap must be denied")
	}
	if !svc.allowEmailRequest(ctx, other) {
		t.Fatal("the cap must be per address")
	}

	ttl, err := client.TTL(ctx, verificationSendKey(email)).Result()
	if err != nil || ttl <= 0 || ttl > emailVerificationEmailWindow {
		t.Fatalf("counter must carry the window TTL, ttl=%v err=%v", ttl, err)
	}
}

func TestEmailVerificationRateLimitRealRedisHealsMissingTTL(t *testing.T) {
	client := verificationIntegrationRedis(t)
	svc := newRedisVerificationService(client, &verificationMailStub{})
	ctx := context.Background()
	email := "it-" + uuid.NewString() + "@example.com"
	key := verificationSendKey(email)
	t.Cleanup(func() { client.Del(ctx, key) })

	if err := client.Set(ctx, key, 2, 0).Err(); err != nil {
		t.Fatalf("seed TTL-less counter: %v", err)
	}
	if !svc.allowEmailRequest(ctx, email) {
		t.Fatal("a count inside the cap must be allowed even if the key lost its TTL")
	}
	ttl, err := client.TTL(ctx, key).Result()
	if err != nil || ttl <= 0 {
		t.Fatalf("the script must restore the window TTL, ttl=%v err=%v", ttl, err)
	}
}

func TestEmailVerificationRateLimitFailsClosedWhenStoreUnavailable(t *testing.T) {
	client := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 200 * time.Millisecond,
		MaxRetries:  0,
	})
	t.Cleanup(func() { _ = client.Close() })
	mail := &verificationMailStub{}
	svc := newRedisVerificationService(client, mail)

	if svc.allowEmailRequest(context.Background(), "user@example.com") {
		t.Fatal("an unreachable shared counter must deny, never multiply the budget per replica")
	}
	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "user@example.com"}, "https://app.example")
	if err != nil {
		t.Fatalf("the fail-closed send is a silent skip, got %v", err)
	}
	if len(mail.messages) != 0 {
		t.Fatalf("no mail may be enqueued while the counter is unavailable: %d", len(mail.messages))
	}
}
