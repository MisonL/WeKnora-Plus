package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
)

// A WeCom bot that stops replying is the deployment's worst P0, and its
// failure lines (QA failed, reply failed, queue drop) used to carry no
// channel, user or message identifiers at all. HandleMessage must stamp them
// once so every downstream line derived from its context can be grouped.
func TestWithIMMessageFields(t *testing.T) {
	msg := &IncomingMessage{UserID: "user-1", MessageID: "msg-1", ChatID: "chat-1"}
	ctx := withIMMessageFields(context.Background(), "chan-1", msg)

	data := logger.GetLogger(ctx).Data
	if got := data["im_channel"]; got != "chan-1" {
		t.Fatalf("im_channel = %v, want chan-1", got)
	}
	if got := data["im_user"]; got != "user-1" {
		t.Fatalf("im_user = %v, want user-1", got)
	}
	if got := data["im_msg"]; got != "msg-1" {
		t.Fatalf("im_msg = %v, want msg-1", got)
	}
}
