package service

import (
	"testing"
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
