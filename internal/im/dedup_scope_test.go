package im

import (
	"context"
	"testing"
)

// Telegram numbers message ids per chat, so two different chats under the same
// bot channel can both deliver message "1" within the dedup window. The key
// must name the chat, not only the channel, or the second conversation's
// first message is silently dropped. Slack threads have the mirror problem
// and are fixed at the adapter by keeping the per-message timestamp separate.
func TestDedupScopesMessageIDsToTheirChat(t *testing.T) {
	s := &Service{}
	ctx := context.Background()

	if s.isDuplicate(ctx, "channel-a", "chat-1", "1") {
		t.Fatal("first delivery in a chat must not be a duplicate")
	}
	if !s.isDuplicate(ctx, "channel-a", "chat-1", "1") {
		t.Fatal("a redelivery in the same chat must be a duplicate")
	}
	if s.isDuplicate(ctx, "channel-a", "chat-2", "1") {
		t.Fatal("the same message id in another chat of the same channel is a different message")
	}
	if s.isDuplicate(ctx, "channel-b", "", "1") {
		t.Fatal("first delivery in another channel must not be a duplicate")
	}
	if !s.isDuplicate(ctx, "channel-b", "", "1") {
		t.Fatal("a redelivery without a chat scope must be a duplicate")
	}
}
