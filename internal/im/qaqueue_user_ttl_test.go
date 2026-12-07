package im

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// A QA turn can outlive the per-user counter TTL (5 minutes) while the turn
// itself is allowed to run for minutes. Releasing the finished turn must not
// recreate the expired counter at -1: the negative drift would permanently
// admit that user above maxPerUser.
func TestQAQueueUserReleaseNeverDriftsNegative(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	const user = "long-turn-user"
	key := RedisKeyQueueUser + user
	q := newQAQueue(1, 3, 2, 0, func(*qaRequest) {}, client)

	release, err := q.redisCheckAndIncrUser(context.Background(), user)
	require.NoError(t, err)
	server.FastForward(redisQueueUserTTL + time.Minute)
	require.False(t, server.Exists(key), "reservation key must have expired with its TTL")

	release()

	value, err := client.Get(context.Background(), key).Result()
	if err == nil {
		require.NotEqual(t, "-1", value, "release must not recreate the counter negative")
	} else {
		require.ErrorIs(t, err, redis.Nil, "release must not leave a corrupt counter behind")
	}

	// The next admission starts from a clean counter.
	_, err = q.redisCheckAndIncrUser(context.Background(), user)
	require.NoError(t, err)
	count, err := client.Get(context.Background(), key).Int()
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
