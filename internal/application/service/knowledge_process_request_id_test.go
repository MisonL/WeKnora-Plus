package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestTaskRequestID(t *testing.T) {
	tests := []struct {
		name      string
		payloadID string
		taskID    string
		want      string
	}{
		{name: "payload request id wins", payloadID: "req-123", taskID: "task-abc", want: "req-123"},
		{name: "falls back to asynq task id", payloadID: "", taskID: "task-abc", want: "task-abc"},
		{name: "both empty stays empty", payloadID: "", taskID: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := taskRequestID(tt.payloadID, tt.taskID); got != tt.want {
				t.Fatalf("taskRequestID() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The Lite SyncTaskExecutor never builds an Asynq worker context, so the
// task-ID fallback above is only real if it reads the executor-injected ID
// first and falls back to Asynq's native context second.
func TestTaskIDFromContext(t *testing.T) {
	if got := taskIDFromContext(context.Background()); got != "" {
		t.Fatalf("taskIDFromContext(background) = %q, want empty", got)
	}

	ctx := types.WithTaskID(context.Background(), "lite-task-1")
	if got := taskIDFromContext(ctx); got != "lite-task-1" {
		t.Fatalf("taskIDFromContext(with lite task id) = %q, want lite-task-1", got)
	}
}
