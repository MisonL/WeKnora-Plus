package file

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// A presigned URL embeds the STS token that signed it: Aliyun accepts it only
// until that token expires, whatever TTL the URL declares. Clamping the
// declared TTL to the remaining session life makes the URL's real lifetime
// honest instead of returning links that die minutes early.
func TestClampPresignToSession(t *testing.T) {
	configured := 50 * time.Minute

	t.Run("shorter session wins minus margin", func(t *testing.T) {
		got := clampPresignToSession(configured, 10*time.Minute, true)
		assert.Equal(t, 10*time.Minute-presignSessionMargin, got)
	})

	t.Run("longer session keeps the configured ttl", func(t *testing.T) {
		got := clampPresignToSession(configured, 2*time.Hour, true)
		assert.Equal(t, configured, got)
	})

	t.Run("no known expiry keeps the configured ttl", func(t *testing.T) {
		got := clampPresignToSession(configured, 0, false)
		assert.Equal(t, configured, got)
	})

	t.Run("remaining under the margin clamps to the floor", func(t *testing.T) {
		got := clampPresignToSession(configured, 30*time.Second, true)
		assert.Equal(t, time.Second, got, "PresignExpires must stay positive")
	})
}

func TestStsProviderRemaining(t *testing.T) {
	p := &ossStsProvider{}
	if _, ok := p.Remaining(); ok {
		t.Fatal("a provider without cached credentials has no known remaining life")
	}

	p.expiresAt = time.Now().Add(90 * time.Second)
	remaining, ok := p.Remaining()
	if !ok {
		t.Fatal("expected a remaining life once expiresAt is set")
	}
	assert.Greater(t, remaining, 80*time.Second)
	assert.LessOrEqual(t, remaining, 90*time.Second)
}
