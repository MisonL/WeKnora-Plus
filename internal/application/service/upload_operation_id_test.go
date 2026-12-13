// Upload idempotency (todo #31): a client that timed out mid-upload retries
// with the same X-Operation-ID and must reattach to the row the first attempt
// stored — never a second copy, even when the first row ended up failed.
package service

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// operationRepoStub records the lookups and lets a test plant an existing row.
// existingAfterCreate simulates the insert race: the pre-insert lookup misses,
// the insert is rejected by the unique index, and the post-race lookup finds
// the winner's row.
type operationRepoStub struct {
	*createKnowledgeFileRepoStub
	operationLookups    []string
	existing            *types.Knowledge
	existingAfterCreate *types.Knowledge
	lookupErr           error
	createErr           error
}

func (r *operationRepoStub) GetKnowledgeByOperationID(
	_ context.Context, _ uint64, operationID string,
) (*types.Knowledge, error) {
	r.operationLookups = append(r.operationLookups, operationID)
	if r.lookupErr != nil {
		return nil, r.lookupErr
	}
	if len(r.operationLookups) > 1 && r.existingAfterCreate != nil {
		return r.existingAfterCreate, nil
	}
	return r.existing, nil
}

func (r *operationRepoStub) CreateKnowledge(ctx context.Context, knowledge *types.Knowledge) error {
	if r.createErr != nil {
		return r.createErr
	}
	return r.createKnowledgeFileRepoStub.CreateKnowledge(ctx, knowledge)
}

func newOperationTestService(repo *operationRepoStub) *knowledgeService {
	return &knowledgeService{
		repo:      repo,
		kbService: &createKnowledgeFileKBServiceStub{kb: &types.KnowledgeBase{ID: "kb", EmbeddingModelID: "emb"}},
		fileSvc:   &createKnowledgeFileServiceStub{},
		task:      &createKnowledgeTaskEnqueuerStub{},
	}
}

func uploadCtx(t *testing.T, operationID string) context.Context {
	t.Helper()
	ctx := context.Background()
	ctx = context.WithValue(ctx, types.TenantIDContextKey, uint64(1))
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, &types.Tenant{ID: 1})
	if operationID != "" {
		ctx = WithUploadOperationID(ctx, operationID)
	}
	return ctx
}

func multipartFile(t *testing.T, name, content string) *multipart.FileHeader {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", name)
	require.NoError(t, err)
	_, err = part.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	req := httptest.NewRequest("POST", "/", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	require.NoError(t, req.ParseMultipartForm(1<<20))
	return req.MultipartForm.File["file"][0]
}

func TestCreateKnowledgeFromFileReplaysRecordedOperation(t *testing.T) {
	existing := &types.Knowledge{ID: "kn-existing", KnowledgeBaseID: "kb", ParseStatus: types.ParseStatusPending}
	repo := &operationRepoStub{
		createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{},
		existing:                    existing,
	}
	svc := newOperationTestService(repo)

	got, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-1"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.NoError(t, err, "a replay of a recorded operation is a success")
	require.Same(t, existing, got)
	require.Equal(t, []string{"op-1"}, repo.operationLookups)
	require.Zero(t, repo.createCalls, "replay must not insert another row")
}

func TestCreateKnowledgeFromFileRejectsOperationIDReusedAcrossKBs(t *testing.T) {
	existing := &types.Knowledge{
		ID: "kn-other-kb", KnowledgeBaseID: "kb-other", ParseStatus: types.ParseStatusPending,
	}
	repo := &operationRepoStub{
		createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{},
		existing:                    existing,
	}
	svc := newOperationTestService(repo)

	got, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-cross"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.Error(t, err, "reusing an operation id in another KB must be rejected")
	require.Nil(t, got)
	require.Zero(t, repo.createCalls)
}

func TestCreateKnowledgeFromFileReplayOfFailedRowReportsStoredUnparsed(t *testing.T) {
	existing := &types.Knowledge{ID: "kn-failed", KnowledgeBaseID: "kb", ParseStatus: types.ParseStatusFailed}
	repo := &operationRepoStub{
		createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{},
		existing:                    existing,
	}
	svc := newOperationTestService(repo)

	got, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-2"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.Error(t, err)
	require.Same(t, existing, got)
	require.Zero(t, repo.createCalls)

	// The stored-unparsed envelope: the row is named, so the caller can point
	// at reparse instead of uploading again.
	var appErr interface{ Error() string }
	require.ErrorAs(t, err, &appErr)
	require.Contains(t, err.Error(), "2500")
}

func TestCreateKnowledgeFromFileRecordsOperationOnFreshUpload(t *testing.T) {
	repo := &operationRepoStub{createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{}}
	svc := newOperationTestService(repo)

	_, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-3"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"op-3"}, repo.operationLookups)
	require.Equal(t, 1, repo.createCalls)
	require.NotNil(t, repo.createdKnowledge)
	require.Equal(t, "op-3", repo.createdKnowledge.OperationID,
		"a fresh row must carry the operation id so a retry can find it")
}

func TestCreateKnowledgeFromFileWithoutOperationKeepsOldBehaviour(t *testing.T) {
	repo := &operationRepoStub{createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{}}
	svc := newOperationTestService(repo)

	_, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, ""), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.NoError(t, err)
	require.Empty(t, repo.operationLookups, "no operation id means no idempotency lookup")
	require.Equal(t, 1, repo.createCalls)
	require.Empty(t, repo.createdKnowledge.OperationID)
}

func TestCreateKnowledgeFromFileInsertRaceReattachesToWinner(t *testing.T) {
	winner := &types.Knowledge{ID: "kn-winner", KnowledgeBaseID: "kb", ParseStatus: types.ParseStatusPending}
	repo := &operationRepoStub{
		createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{},
		createErr:                   errors.New("UNIQUE constraint failed: knowledges.tenant_id, knowledges.operation_id"),
		existingAfterCreate:         winner,
	}
	svc := newOperationTestService(repo)

	got, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-race"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.NoError(t, err, "the losing side of the insert race must reattach, not error")
	require.Same(t, winner, got)
	// One pre-insert lookup and one post-race lookup.
	require.Equal(t, []string{"op-race", "op-race"}, repo.operationLookups)
}

func TestValidUploadOperationID(t *testing.T) {
	for _, ok := range []string{"op-1", "A1b2C3", "9f8e7d6c-1234-5678-9abc-def012345678", "a.b_c-d"} {
		require.True(t, ValidUploadOperationID(ok), "%q must be accepted", ok)
	}
	for _, bad := range []string{"", "has space", "semi;colon", "slash/here", string(make([]byte, 65))} {
		require.False(t, ValidUploadOperationID(bad), "%q must be rejected", bad)
	}
}

// The race-recovery path must not hand back a row recorded under the same
// operation id in another knowledge base: the pre-insert path rejects that
// reuse, and a concurrent loser of the insert race has to answer the same.
func TestCreateKnowledgeFromFileRejectsCrossKBRaceRecovery(t *testing.T) {
	foreign := &types.Knowledge{
		ID: "kn-other-kb", KnowledgeBaseID: "kb-other", ParseStatus: types.ParseStatusPending,
	}
	repo := &operationRepoStub{
		createKnowledgeFileRepoStub: &createKnowledgeFileRepoStub{},
		existingAfterCreate:         foreign,
		createErr:                   errors.New("UNIQUE constraint failed: knowledges.tenant_id, knowledges.operation_id"),
	}
	svc := newOperationTestService(repo)

	got, err := svc.CreateKnowledgeFromFile(
		uploadCtx(t, "op-race-x"), "kb", multipartFile(t, "doc.md", "content"), nil, nil, "", nil, "", nil)
	require.Error(t, err, "a cross-KB race must fail like the pre-insert rejection")
	require.Nil(t, got)
	require.Contains(t, err.Error(), "another knowledge base")
}
