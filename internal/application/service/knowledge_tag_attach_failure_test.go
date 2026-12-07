package service

import (
	"context"
	"errors"
	"testing"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// tagAttachFailureRepo fails the tag join write after the knowledge row was
// already inserted, and records what state (if anything) the service wrote
// back to the row.
type tagAttachFailureRepo struct {
	interfaces.KnowledgeRepository

	created  *types.Knowledge
	updated  *types.Knowledge
	updateNo int
}

func (r *tagAttachFailureRepo) CheckKnowledgeExists(
	context.Context, uint64, string, *types.KnowledgeCheckParams,
) (bool, *types.Knowledge, error) {
	return false, nil, nil
}

func (r *tagAttachFailureRepo) CreateKnowledge(_ context.Context, knowledge *types.Knowledge) error {
	copied := *knowledge
	r.created = &copied
	return nil
}

func (r *tagAttachFailureRepo) UpdateKnowledge(_ context.Context, knowledge *types.Knowledge) error {
	r.updateNo++
	copied := *knowledge
	r.updated = &copied
	return nil
}

func (r *tagAttachFailureRepo) SetKnowledgeTags(context.Context, string, []string) error {
	return errors.New("tag join write failed")
}

func (r *tagAttachFailureRepo) GetKnowledgeTags(
	context.Context, []string,
) (map[string][]*types.KnowledgeTag, error) {
	return map[string][]*types.KnowledgeTag{}, nil
}

// tagAttachFailureTagRepo resolves the requested tag so validation passes and
// the failure lands on the join write, the realistic mid-creation failure.
type tagAttachFailureTagRepo struct {
	interfaces.KnowledgeTagRepository
}

func (r *tagAttachFailureTagRepo) GetByIDs(
	context.Context, uint64, []string,
) ([]*types.KnowledgeTag, error) {
	return []*types.KnowledgeTag{{ID: "tag-1", KnowledgeBaseID: "kb-1"}}, nil
}

// A tag-attach failure happens after the knowledge row and its file already
// exist. Returning a bare error said "nothing was created": the caller retried
// the upload and hit the duplicate check, while the row sat pending until the
// housekeeping threshold hours later. The failure must name the stored row
// and leave it failed, exactly like an unqueued parse.
func TestCreateKnowledgeFromFileMarksRowFailedWhenTagAttachFails(t *testing.T) {
	t.Parallel()

	repo := &tagAttachFailureRepo{}
	enqueuer := &createKnowledgeTaskEnqueuerStub{}
	svc := &knowledgeService{
		repo:      repo,
		kbService: &createKnowledgeFileKBServiceStub{kb: &types.KnowledgeBase{ID: "kb-1"}},
		fileSvc:   &createKnowledgeFileServiceStub{},
		task:      enqueuer,
		tagRepo:   &tagAttachFailureTagRepo{},
	}

	knowledge, err := svc.CreateKnowledgeFromFile(
		newCreateKnowledgeFileContext(),
		"kb-1",
		newMultipartFileHeader(t, "doc.txt", "hello"),
		nil,
		nil,
		"",
		[]string{"tag-1"},
		"",
		nil,
	)

	require.Error(t, err)
	require.Equal(t, 0, enqueuer.calls, "no parse task may be queued after a failed tag attach")

	require.NotNil(t, knowledge, "the stored row must accompany the error so the client does not re-upload")
	require.NotEmpty(t, knowledge.ID)

	appErr, ok := werrors.IsAppError(err)
	require.True(t, ok, "the failure must be a typed application error, got %T", err)
	require.Equal(t, werrors.ErrKnowledgeEnqueueFailed, appErr.Code)

	require.NotNil(t, repo.created)
	require.Equal(t, 1, repo.updateNo, "the failed status must be written back exactly once")
	require.NotNil(t, repo.updated)
	require.Equal(t, types.ParseStatusFailed, repo.updated.ParseStatus,
		"a row nothing will ever process must not stay pending")
}
