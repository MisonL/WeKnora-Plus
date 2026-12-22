package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func makeFAQLookupChunk(
	t *testing.T, id string, tenantID uint64, kbID string, status types.ChunkStatus,
	stdQ string, similar []string,
) *types.Chunk {
	t.Helper()
	chunk := &types.Chunk{
		ID:              id,
		TenantID:        tenantID,
		KnowledgeBaseID: kbID,
		KnowledgeID:     "kn-" + kbID,
		ChunkType:       types.ChunkTypeFAQ,
		Status:          int(status),
		IsEnabled:       true,
		Flags:           types.ChunkFlagRecommended,
		TagID:           "tag-" + id,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
	require.NoError(t, chunk.SetFAQMetadata(&types.FAQChunkMetadata{
		StandardQuestion: stdQ,
		SimilarQuestions: similar,
		Answers:          []string{"answer for " + id},
		AnswerStrategy:   types.AnswerStrategyAll,
		Version:          1,
		Source:           "faq",
	}))
	return chunk
}

// The append planner compares an incoming entry against the stored row's
// content hash, enabled state and recommended flag. Selecting only id and
// metadata made every comparison read a zero value: unchanged entries were
// rewritten and re-indexed on every import, and an explicit flag change could
// be missed. The lookup must project the fields the planner reads.
func TestFindFAQChunksByStandardQuestionsProjectsPlannerFields(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	chunk := makeFAQLookupChunk(t, "chunk-a", 7, "kb-1",
		types.ChunkStatusIndexed, "how to reset", []string{"reset help"})
	require.NoError(t, db.Create(chunk).Error)
	require.NoError(t, db.Model(&types.Chunk{}).Where("id = ?", chunk.ID).
		Updates(map[string]interface{}{"is_enabled": false, "flags": 0}).Error)

	got, err := repo.FindFAQChunksByStandardQuestions(ctx, 7, "kb-1", []string{" how to reset ", "how to reset", ""})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "chunk-a", got[0].ID)
	assert.False(t, got[0].IsEnabled, "stored enabled state must reach the planner")
	assert.Equal(t, types.ChunkFlags(0), got[0].Flags, "stored flags must reach the planner")
	assert.Equal(t, "tag-chunk-a", got[0].TagID)
	assert.Equal(t, chunk.ContentHash, got[0].ContentHash, "stored content hash must reach the planner")

	meta, err := got[0].FAQMetadata()
	require.NoError(t, err)
	require.NotNil(t, meta)
	assert.Equal(t, "how to reset", meta.StandardQuestion)
	assert.Equal(t, []string{"reset help"}, meta.SimilarQuestions)
}

func TestFindFAQChunksByStandardQuestionsScopesToTenantKbTypeStatus(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	wanted := makeFAQLookupChunk(t, "wanted", 7, "kb-1", types.ChunkStatusIndexed, "target question", nil)
	otherTenant := makeFAQLookupChunk(t, "other-tenant", 8, "kb-1", types.ChunkStatusIndexed, "target question", nil)
	otherKB := makeFAQLookupChunk(t, "other-kb", 7, "kb-2", types.ChunkStatusIndexed, "target question", nil)
	notIndexed := makeFAQLookupChunk(t, "stored", 7, "kb-1", types.ChunkStatusStored, "target question", nil)
	textChunk := makeFAQLookupChunk(t, "text-chunk", 7, "kb-1", types.ChunkStatusIndexed, "target question", nil)
	textChunk.ChunkType = types.ChunkTypeText
	deleted := makeFAQLookupChunk(t, "deleted", 7, "kb-1", types.ChunkStatusIndexed, "target question", nil)

	for _, chunk := range []*types.Chunk{wanted, otherTenant, otherKB, notIndexed, textChunk, deleted} {
		require.NoError(t, db.Create(chunk).Error)
	}
	require.NoError(t, db.Delete(deleted).Error)

	got, err := repo.FindFAQChunksByStandardQuestions(ctx, 7, "kb-1", []string{"target question"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "wanted", got[0].ID)
}

func TestFindFAQChunksByAnyQuestionsMatchesStandardAndSimilar(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	chunk := makeFAQLookupChunk(t, "chunk-a", 7, "kb-1", types.ChunkStatusIndexed,
		"alpha question", []string{"beta question", "gamma question"})
	otherKB := makeFAQLookupChunk(t, "other-kb", 7, "kb-2", types.ChunkStatusIndexed,
		"alpha question", []string{"beta question"})
	require.NoError(t, db.Create(chunk).Error)
	require.NoError(t, db.Create(otherKB).Error)

	for _, question := range []string{"alpha question", "beta question", "gamma question"} {
		got, err := repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{question})
		require.NoError(t, err)
		require.Len(t, got, 1, "question %q must match the chunk", question)
		assert.Equal(t, "chunk-a", got[0].ID)
	}

	got, err := repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"unknown question"})
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The lookup batches questions; a chunk matching one question in each batch
// must still be returned exactly once.
func TestFindFAQChunksByAnyQuestionsDedupesAcrossBatches(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	first := "question-0000"
	last := fmt.Sprintf("question-%04d", faqQuestionLookupBatchSQLite)
	chunk := makeFAQLookupChunk(t, "chunk-a", 7, "kb-1", types.ChunkStatusIndexed, first, []string{last})
	require.NoError(t, db.Create(chunk).Error)

	// first lands in the first batch (matched via standard question), last in
	// the second (matched via similar question); the chunk must come back once.
	questions := make([]string, 0, faqQuestionLookupBatchSQLite+1)
	questions = append(questions, first)
	for i := 1; i < faqQuestionLookupBatchSQLite; i++ {
		questions = append(questions, fmt.Sprintf("question-%04d", i))
	}
	questions = append(questions, last)

	got, err := repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", questions)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "chunk-a", got[0].ID)
}

// makeRawFAQChunk stores metadata verbatim, bypassing SetFAQMetadata: legacy
// rows and manual edits can carry padded question text or JSON null arrays,
// and the in-memory loader used to sanitize them on read.
func makeRawFAQChunk(id string, metadata string) *types.Chunk {
	return &types.Chunk{
		ID:              id,
		TenantID:        7,
		KnowledgeBaseID: "kb-1",
		KnowledgeID:     "kn-kb-1",
		ChunkType:       types.ChunkTypeFAQ,
		Status:          int(types.ChunkStatusIndexed),
		IsEnabled:       true,
		Metadata:        types.JSON(metadata),
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}
}

// The in-memory loader trimmed stored questions through FAQMetadata before
// comparing them; the SQL lookups must trim the same way or a padded legacy
// row is treated as a new entry / a missed conflict.
func TestFindFAQChunksByQuestionLookupsTrimStoredWhitespace(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	for _, chunk := range []*types.Chunk{
		makeRawFAQChunk("padded-std", `{"standard_question":"  how to reset  ","answers":["a"]}`),
		makeRawFAQChunk("padded-similar",
			`{"standard_question":"other question",`+
				`"similar_questions":["　reset help　"],"answers":["a"]}`),
	} {
		require.NoError(t, db.Create(chunk).Error)
	}

	got, err := repo.FindFAQChunksByStandardQuestions(ctx, 7, "kb-1", []string{"how to reset"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "padded-std", got[0].ID)

	got, err = repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"reset help"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "padded-similar", got[0].ID)
}

// A legacy row whose similar_questions is JSON null must not abort the lookup:
// the array expansion has to skip it instead of failing the whole query.
func TestFindFAQChunksByAnyQuestionsToleratesJSONNullSimilarQuestions(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	jsonNull := makeRawFAQChunk("json-null",
		`{"standard_question":"null question","similar_questions":null,"answers":["a"]}`)
	require.NoError(t, db.Create(jsonNull).Error)
	plain := makeFAQLookupChunk(t, "plain", 7, "kb-1", types.ChunkStatusIndexed,
		"alpha question", []string{"beta question"})
	require.NoError(t, db.Create(plain).Error)

	got, err := repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"beta question"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "plain", got[0].ID)
}

// Malformed metadata can carry numbers or booleans where questions belong.
// Trim coerces those to text, so the predicates must restrict matching to JSON
// strings; the previous untyped comparison never matched them.
func TestFindFAQChunksByQuestionLookupsIgnoreNonTextStoredValues(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	for _, chunk := range []*types.Chunk{
		makeRawFAQChunk("numeric-similar",
			`{"standard_question":"other","similar_questions":[42,true],"answers":["a"]}`),
		makeRawFAQChunk("numeric-standard", `{"standard_question":42,"answers":["a"]}`),
	} {
		require.NoError(t, db.Create(chunk).Error)
	}

	got, err := repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"42", "1"})
	require.NoError(t, err)
	assert.Empty(t, got, "numeric/boolean elements must not match as text")

	got, err = repo.FindFAQChunksByStandardQuestions(ctx, 7, "kb-1", []string{"42"})
	require.NoError(t, err)
	assert.Empty(t, got, "a non-string standard question must not match as text")
}
