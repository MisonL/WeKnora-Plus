package service

// Append dry-run validation splits one legacy full-KB load into two filtered
// lookups. These tests pin the failure and conflict semantics around that
// split: any lookup failure must fall back to the old fail-open answer, and a
// successful lookup must still recognize stored standard and similar
// questions.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type appendLookupStub struct {
	interfaces.ChunkRepository
	candidates    []*types.Chunk
	candidatesErr error
	matched       []*types.Chunk
	matchedErr    error
}

func (s *appendLookupStub) FindFAQChunksByStandardQuestions(
	context.Context, uint64, string, []string,
) ([]*types.Chunk, error) {
	return s.candidates, s.candidatesErr
}

func (s *appendLookupStub) FindFAQChunksByAnyQuestions(
	context.Context, uint64, string, []string,
) ([]*types.Chunk, error) {
	return s.matched, s.matchedErr
}

// When the candidate lookup fails but the overlap lookup succeeds, the old
// single-query path failed open (KB treated as empty). Keeping the overlap
// answer alone would classify a batch standard that matches an existing
// standard question as a similar-question conflict and reject the entry, so
// any lookup failure must discard both results.
func TestAppendValidationFailsOpenWhenOneLookupFails(t *testing.T) {
	stored := makeFAQLookupChunkForService(t, "chunk-1", "stored standard", []string{"stored similar"})
	svc := &knowledgeService{chunkRepo: &appendLookupStub{
		candidatesErr: errors.New("candidate lookup failed"),
		matched:       []*types.Chunk{stored},
	}}
	progress := &types.FAQImportProgress{}
	entries := []types.FAQEntryPayload{
		{StandardQuestion: "stored similar", Answers: []string{"a"}},
	}

	valid := svc.validateEntriesForAppendModeWithProgress(context.Background(), 7, "kb-1", entries, progress)
	assert.Equal(t, 0, progress.FailedCount, "a half lookup must not resurrect the conflict")
	assert.Empty(t, progress.FailedEntries)
	assert.Equal(t, []int{0}, valid)
}

// A successful lookup pair must keep detecting stored questions: a standard
// question found in the KB marks a merge candidate, while a batch standard
// that equals a stored similar question is rejected with the conflict reason.
func TestAppendValidationDetectsStoredQuestions(t *testing.T) {
	svc, db := newAppendPlanTestService(t)
	seedAppendPlanChunk(t, db, true, true)
	ctx := context.Background()

	progress := &types.FAQImportProgress{}
	entries := []types.FAQEntryPayload{
		{StandardQuestion: "how to reset", Answers: []string{"new answer"}},
		{StandardQuestion: "reset help", Answers: []string{"a"}},
		{StandardQuestion: "brand new question", Answers: []string{"a"}},
		{StandardQuestion: "  how to reset  ", Answers: []string{"a"}},
	}

	valid := svc.validateEntriesForAppendModeWithProgress(ctx, 7, "kb-1", entries, progress)

	assert.Equal(t, []int{0, 2}, valid)
	require.Equal(t, 2, progress.FailedCount)
	require.Len(t, progress.FailedEntries, 2)
	assert.Equal(t, "pre_validation", progress.FailedEntries[0].FailureType)
	assert.Contains(t, progress.FailedEntries[0].Reason,
		`标准问冲突：与知识库中标准问"how to reset"的相似问"reset help"重复`)
	assert.Contains(t, progress.FailedEntries[1].Reason, "与批次内第 1 条标准问重复")
}

func makeFAQLookupChunkForService(t *testing.T, id, standard string, similar []string) *types.Chunk {
	t.Helper()
	chunk := &types.Chunk{
		ID:              id,
		TenantID:        7,
		KnowledgeBaseID: "kb-1",
		KnowledgeID:     "kn-1",
		ChunkType:       types.ChunkTypeFAQ,
		Status:          int(types.ChunkStatusIndexed),
	}
	require.NoError(t, chunk.SetFAQMetadata(&types.FAQChunkMetadata{
		StandardQuestion: standard,
		SimilarQuestions: similar,
		Answers:          []string{"stored answer"},
		AnswerStrategy:   types.AnswerStrategyAll,
		Version:          1,
		Source:           "faq",
	}))
	return chunk
}
