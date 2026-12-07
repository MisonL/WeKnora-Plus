package im

import (
	"context"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Two concurrent messages from one user share the userKey slot. When the
// older request finishes it must remove only its own in-flight entry; the
// old unconditional Delete removed the newer request's entry instead, after
// which /stop could neither find nor cancel it.
func TestTrackInflightReleaseKeepsReplacement(t *testing.T) {
	s := &Service{}
	older := &inflightEntry{}
	newer := &inflightEntry{}

	releaseOlder := s.trackInflight("chan:user:chat", older)
	releaseNewer := s.trackInflight("chan:user:chat", newer)

	releaseOlder()

	raw, ok := s.inflight.Load("chan:user:chat")
	require.True(t, ok, "the newer request's entry must survive the older release")
	require.Same(t, newer, raw)

	// The newer request's own release still removes it.
	releaseNewer()
	_, ok = s.inflight.Load("chan:user:chat")
	require.False(t, ok)
}

// The Redis side has the same overwrite problem: the older request's cleanup
// must not delete the mapping a newer request just stored, or cross-instance
// /stop loses the newer request.
func TestClearInflightMappingKeepsNewerOwner(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	s := &Service{redis: client}
	ctx := context.Background()
	const userKey = "chan:user:chat"

	s.storeInflightMapping(ctx, userKey, "sess-old", "msg-old")
	s.storeInflightMapping(ctx, userKey, "sess-new", "msg-new")

	s.clearInflightMapping(ctx, userKey, "sess-old", "msg-old")
	val, err := client.Get(ctx, RedisKeyInflight+userKey).Result()
	require.NoError(t, err, "the older cleanup must keep the newer mapping")
	require.Equal(t, "sess-new:msg-new", val)

	s.clearInflightMapping(ctx, userKey, "sess-new", "msg-new")
	_, err = client.Get(ctx, RedisKeyInflight+userKey).Result()
	require.ErrorIs(t, err, redis.Nil, "the owner's own cleanup removes the mapping")
}

// /stop reads sessionID/assistantMessageID while the QA goroutine writes them
// after creating the assistant message. The pair must be safe under -race and
// never expose a half-written combination.
func TestInflightEntryIDsConcurrent(t *testing.T) {
	entry := &inflightEntry{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			entry.setIDs("sess", "msg")
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			sessionID, messageID := entry.ids()
			require.Equal(t, sessionID == "", messageID == "", "IDs must never be half-written")
		}
	}()
	wg.Wait()
}
