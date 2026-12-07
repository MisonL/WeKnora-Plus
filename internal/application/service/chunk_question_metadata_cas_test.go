package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// questionCASChunkRepo serves one chunk snapshot and records how the question
// editors persist metadata. A full-row UpdateChunk replays every field of the
// snapshot taken before the (slow) embedding/index work, so a concurrent
// content edit that already saved a new revision would be silently overwritten
// back to the old body. The editors must write only the metadata column under
// a content_revision CAS instead.
type questionCASChunkRepo struct {
	interfaces.ChunkRepository
	chunk       *types.Chunk
	casResults  []bool
	casExpected []int
	updateCalls int
}

func (r *questionCASChunkRepo) GetChunkByID(
	_ context.Context, _ uint64, _ string,
) (*types.Chunk, error) {
	copied := *r.chunk
	return &copied, nil
}

func (r *questionCASChunkRepo) UpdateChunk(context.Context, *types.Chunk) error {
	r.updateCalls++
	return errors.New("generated-question edits must not save the full chunk row")
}

func (r *questionCASChunkRepo) UpdateChunkMetadataCAS(
	_ context.Context, chunk *types.Chunk, expectedRevision int,
) (bool, error) {
	r.casExpected = append(r.casExpected, expectedRevision)
	result := r.casResults[0]
	r.casResults = r.casResults[1:]
	if result {
		copied := *chunk
		r.chunk = &copied
	}
	return result, nil
}

// questionCASKBRepo serves the one lookup writableChunk needs to grant the
// write, then fails: a second lookup means the editor started the embedding /
// vector path before its metadata CAS committed.
type questionCASKBRepo struct {
	interfaces.KnowledgeBaseRepository
	calls int
}

func (r *questionCASKBRepo) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	r.calls++
	if r.calls == 1 {
		return &types.KnowledgeBase{ID: "kb", TenantID: 1}, nil
	}
	return nil, errors.New("vector work must not start before the metadata CAS")
}

func questionCASContext() context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	return (&access.KBAccess{
		KnowledgeBase:     &types.KnowledgeBase{ID: "kb", TenantID: 1},
		Caller:            types.CallerFromContext(ctx),
		EffectiveTenantID: 1,
		Permission:        types.OrgRoleEditor,
	}).Context(ctx)
}

func questionCASChunkRow(t *testing.T) *types.Chunk {
	t.Helper()
	metadata, err := json.Marshal(&types.DocumentChunkMetadata{
		GeneratedQuestions: []types.GeneratedQuestion{{ID: "q1", Question: "keep me"}},
	})
	require.NoError(t, err)
	return &types.Chunk{
		ID: "chunk", TenantID: 1, KnowledgeID: "knowledge", KnowledgeBaseID: "kb",
		Content: "body", ContentRevision: 3, Metadata: metadata,
	}
}

func TestUpsertGeneratedQuestionConflictsWhenRevisionMoved(t *testing.T) {
	repo := &questionCASChunkRepo{chunk: questionCASChunkRow(t), casResults: []bool{false}}
	svc := &chunkService{
		chunkRepository: repo,
		knowledgeRepo:   editableChunkKnowledgeRepo{},
		kbRepository:    editableChunkKBRepo{},
	}

	item, err := svc.UpsertGeneratedQuestion(questionCASContext(), "chunk", "", "new question")

	require.Nil(t, item)
	require.ErrorIs(t, err, ErrChunkRevisionConflict)
	require.Equal(t, []int{3}, repo.casExpected,
		"the metadata write must fence on the revision the edit was built from")
	require.Zero(t, repo.updateCalls, "a lost race must not fall back to a full-row save")
}

func TestDeleteGeneratedQuestionConflictsBeforeTouchingVectors(t *testing.T) {
	repo := &questionCASChunkRepo{chunk: questionCASChunkRow(t), casResults: []bool{false}}
	kbRepo := &questionCASKBRepo{}
	svc := &chunkService{
		chunkRepository: repo,
		knowledgeRepo:   editableChunkKnowledgeRepo{},
		kbRepository:    kbRepo,
	}

	err := svc.DeleteGeneratedQuestion(questionCASContext(), "chunk", "q1")

	require.ErrorIs(t, err, ErrChunkRevisionConflict)
	require.Equal(t, []int{3}, repo.casExpected)
	require.Equal(t, 1, kbRepo.calls,
		"only writableChunk may read the KB; no embedding or vector work may start before the metadata CAS commits")
	require.Zero(t, repo.updateCalls, "a lost race must not fall back to a full-row save")
}
