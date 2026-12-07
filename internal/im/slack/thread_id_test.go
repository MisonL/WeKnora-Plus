package slack

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
)

// Slack thread replies carry the thread's parent timestamp in ThreadTimeStamp
// and the reply's own timestamp in TimeStamp. Using the thread timestamp as
// the message id made every follow-up reply look like a redelivery of the
// parent and get dropped by the 5-minute dedup window, silently truncating
// multi-turn threads.
func TestParseIncomingMessageKeepsMessageAndThreadIDs(t *testing.T) {
	msg := parseIncomingMessage(
		"U1", "C1", "hello",
		"1712345678.000200", // this message
		"1712345600.000100", // its thread
		im.ChatTypeGroup, nil,
	)
	if msg.MessageID != "1712345678.000200" {
		t.Fatalf("MessageID = %q, want the per-message timestamp", msg.MessageID)
	}
	if msg.ThreadID != "1712345600.000100" {
		t.Fatalf("ThreadID = %q, want the thread timestamp", msg.ThreadID)
	}
}

// A top-level message has no ThreadTimeStamp; the adapter falls back to the
// message's own timestamp for the thread id.
func TestParseIncomingMessageThreadFallbackToMessageTS(t *testing.T) {
	msg := parseIncomingMessage(
		"U1", "C1", "hello",
		"1712345678.000200",
		"1712345678.000200",
		im.ChatTypeDirect, nil,
	)
	if msg.MessageID != "1712345678.000200" || msg.ThreadID != "1712345678.000200" {
		t.Fatalf("MessageID=%q ThreadID=%q, want both = message ts", msg.MessageID, msg.ThreadID)
	}
}
