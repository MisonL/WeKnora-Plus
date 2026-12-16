package service

// Append-mode planning reads the stored row's content hash, enabled state and
// recommended flag to decide whether a merge is a no-op. When those fields
// never reached the planner, every unchanged entry was rewritten and
// re-indexed on each import, and explicit flag changes could be missed.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

func newAppendPlanTestService(t *testing.T) (*knowledgeService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Chunk{}))
	return &knowledgeService{chunkRepo: repository.NewChunkRepository(db)}, db
}

func seedAppendPlanChunk(t *testing.T, db *gorm.DB, isEnabled bool, recommended bool) *types.Chunk {
	t.Helper()
	chunk := &types.Chunk{
		ID:              "chunk-1",
		TenantID:        7,
		KnowledgeBaseID: "kb-1",
		KnowledgeID:     "kn-1",
		ChunkType:       types.ChunkTypeFAQ,
		Status:          int(types.ChunkStatusIndexed),
		IsEnabled:       true,
		Flags:           types.ChunkFlagRecommended,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	require.NoError(t, chunk.SetFAQMetadata(&types.FAQChunkMetadata{
		StandardQuestion:  "how to reset",
		SimilarQuestions:  []string{"reset help"},
		NegativeQuestions: []string{"how to delete"},
		Answers:           []string{"step 1"},
		AnswerStrategy:    types.AnswerStrategyAll,
		Version:           1,
		Source:            "faq",
	}))
	require.NoError(t, db.Create(chunk).Error)
	flags := types.ChunkFlags(0)
	if recommended {
		flags = types.ChunkFlagRecommended
	}
	require.NoError(t, db.Model(&types.Chunk{}).Where("id = ?", chunk.ID).
		Updates(map[string]interface{}{"is_enabled": isEnabled, "flags": flags}).Error)
	return chunk
}

func unchangedAppendEntry() types.FAQEntryPayload {
	return types.FAQEntryPayload{
		StandardQuestion:  "how to reset",
		SimilarQuestions:  []string{"reset help"},
		NegativeQuestions: []string{"how to delete"},
		Answers:           []string{"step 1"},
	}
}

func TestCalculateAppendOperationsSkipsUnchangedEntry(t *testing.T) {
	svc, db := newAppendPlanTestService(t)
	ctx := context.Background()
	seedAppendPlanChunk(t, db, true, true)

	newEntries, newIndices, mergeOps, skipped, err := svc.calculateAppendOperations(
		ctx, 7, "kb-1", []types.FAQEntryPayload{unchangedAppendEntry()})
	require.NoError(t, err)
	assert.Empty(t, newEntries)
	assert.Empty(t, newIndices)
	assert.Empty(t, mergeOps, "an unchanged entry must not be rewritten and re-indexed")
	assert.Equal(t, 1, skipped)
}

func TestCalculateAppendOperationsSkipsUnchangedEntryWhenStoredDisabled(t *testing.T) {
	svc, db := newAppendPlanTestService(t)
	ctx := context.Background()
	seedAppendPlanChunk(t, db, false, false)

	_, _, mergeOps, skipped, err := svc.calculateAppendOperations(
		ctx, 7, "kb-1", []types.FAQEntryPayload{unchangedAppendEntry()})
	require.NoError(t, err)
	assert.Empty(t, mergeOps)
	assert.Equal(t, 1, skipped,
		"a stored disabled/non-recommended row with unchanged content is still a no-op")
}

func TestCalculateAppendOperationsMergesExplicitEnabledChange(t *testing.T) {
	svc, db := newAppendPlanTestService(t)
	ctx := context.Background()
	seedAppendPlanChunk(t, db, true, true)

	entry := unchangedAppendEntry()
	disabled := false
	entry.IsEnabled = &disabled

	_, _, mergeOps, skipped, err := svc.calculateAppendOperations(
		ctx, 7, "kb-1", []types.FAQEntryPayload{entry})
	require.NoError(t, err)
	require.Len(t, mergeOps, 1, "an explicit disable must reach the merge executor")
	assert.Equal(t, 0, skipped)
	require.NotNil(t, mergeOps[0].Entry.IsEnabled)
	assert.False(t, *mergeOps[0].Entry.IsEnabled)
}

func TestCalculateAppendOperationsMergesExplicitRecommendedChange(t *testing.T) {
	svc, db := newAppendPlanTestService(t)
	ctx := context.Background()
	seedAppendPlanChunk(t, db, true, true)

	entry := unchangedAppendEntry()
	notRecommended := false
	entry.IsRecommended = &notRecommended

	_, _, mergeOps, skipped, err := svc.calculateAppendOperations(
		ctx, 7, "kb-1", []types.FAQEntryPayload{entry})
	require.NoError(t, err)
	require.Len(t, mergeOps, 1, "an explicit un-recommend must reach the merge executor")
	assert.Equal(t, 0, skipped)
	require.NotNil(t, mergeOps[0].Entry.IsRecommended)
	assert.False(t, *mergeOps[0].Entry.IsRecommended)
}
