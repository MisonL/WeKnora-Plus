package router

import (
	"testing"

	"github.com/redis/go-redis/v9"
)

// The notification goroutine's budget only reaches the Redis socket when
// the go-redis client honours per-call context deadlines; asynq's plain
// RedisClientOpt builds a client with ContextTimeoutEnabled unset.
func TestAsynqRedisClientHonoursContextDeadlines(t *testing.T) {
	t.Setenv("REDIS_ADDR", "127.0.0.1:6379")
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
