package router

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// The notification goroutine's budget only reaches the Redis socket when
// the go-redis client honours per-call context deadlines; asynq's plain
// RedisClientOpt builds a client with ContextTimeoutEnabled unset.
func TestAsynqRedisClientHonoursContextDeadlines(t *testing.T) {
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	t.Setenv("REDIS_USE_TLS", "false")
	opt := getAsynqRedisClientOpt()
	client, ok := opt.MakeRedisClient().(*redis.Client)
	if !ok {
		t.Fatalf("unexpected redis client type %T", opt.MakeRedisClient())
	}
	defer func() { _ = client.Close() }()
	if !client.Options().ContextTimeoutEnabled {
		t.Fatal("asynq's redis client must honour per-call context deadlines")
	}
	if got := client.Options().Addr; got != "127.0.0.1:6379" {
		t.Fatalf("addr not carried over: %q", got)
	}
}

// With TLS enabled, go-redis's stock dialer hands the handshake to
// tls.DialWithDialer, which ignores the caller's context and can outlive
// the enqueue deadline by the full dial timeout. The handshake must obey
// the caller's context instead — while still inferring ServerName from
// the address, or default certificate verification would fail before a
// byte hits the wire.
func TestAsynqRedisTLSDialHonoursContext(t *testing.T) {
	// A listener that accepts and then stays silent: the TCP dial succeeds
	// instantly and only the TLS handshake can run into the deadline.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		<-done // hold the socket open without ever answering TLS
	}()

	// Certificate verification stays ON (no skip-verify): the handshake
	// must reach the wire, which requires ServerName inference.
	t.Setenv("REDIS_USE_TLS", "true")
	t.Setenv("REDIS_TLS_INSECURE_SKIP_VERIFY", "false")
	// An inherited ServerName would mask the inference the test verifies.
	t.Setenv("REDIS_TLS_SERVER_NAME", "")
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
	opt := getAsynqRedisClientOpt()
	client, ok := opt.MakeRedisClient().(*redis.Client)
	if !ok {
		t.Fatalf("unexpected redis client type %T", opt.MakeRedisClient())
	}
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = client.Options().Dialer(ctx, "tcp", ln.Addr().String())
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a silent TLS peer must not dial successfully")
	}
	if strings.Contains(err.Error(), "either ServerName or InsecureSkipVerify") {
		t.Fatalf("ServerName must be inferred from the address: %v", err)
	}
	// A rejected config fails instantly; a real handshake waits for the
	// deadline (~40ms), so the lower bound proves the handshake happened.
	if elapsed < 30*time.Millisecond || elapsed > 500*time.Millisecond {
		t.Fatalf("the TLS handshake must wait for and honour the caller deadline; took %v", elapsed)
	}
}
