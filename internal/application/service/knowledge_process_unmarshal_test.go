package service

import (
	"context"
	"testing"

	"github.com/hibiken/asynq"
)

// An unmarshalable payload must not be acknowledged as a successful task:
// returning nil told asynq the work was done, so the task vanished without a
// retry, without a dead-letter row and without a state update, leaving the
// knowledge row stuck in processing forever. A plain error lets the retry
// budget run out and the dead-letter middleware record the payload.
func TestProcessDocumentRejectsUnmarshalableTask(t *testing.T) {
	s := &knowledgeService{}
	err := s.ProcessDocument(context.Background(), asynq.NewTask("document:process", []byte("not-json")))
	if err == nil {
		t.Fatal("ProcessDocument acked an unmarshalable payload with nil error")
	}
}

func TestProcessSummaryGenerationRejectsUnmarshalableTask(t *testing.T) {
	s := &knowledgeService{}
	err := s.ProcessSummaryGeneration(context.Background(), asynq.NewTask("knowledge:summary", []byte("not-json")))
	if err == nil {
		t.Fatal("ProcessSummaryGeneration acked an unmarshalable payload with nil error")
	}
}

func TestProcessQuestionGenerationRejectsUnmarshalableTask(t *testing.T) {
	s := &knowledgeService{}
	err := s.ProcessQuestionGeneration(context.Background(), asynq.NewTask("knowledge:question", []byte("not-json")))
	if err == nil {
		t.Fatal("ProcessQuestionGeneration acked an unmarshalable payload with nil error")
	}
}
