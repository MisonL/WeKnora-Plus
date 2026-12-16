// The upload endpoint accepts an optional client idempotency key. Malformed
// values are rejected at the boundary; valid values reach the service through
// the request context.
package handler

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// captureOperationKnowledgeService records the idempotency key the handler
// forwarded via context.
type captureOperationKnowledgeService struct {
	interfaces.KnowledgeService
	seenOperationID string
}

func (s *captureOperationKnowledgeService) CreateKnowledgeFromFile(
	ctx context.Context,
	_ string,
	file *multipart.FileHeader,
	_ map[string]string,
	_ *bool,
	_ string,
	_ []string,
	_ string,
	_ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	s.seenOperationID, _ = ctx.Value(types.UploadOperationIDContextKey).(string)
	return &types.Knowledge{ID: "doc", Title: file.Filename}, nil
}

func uploadRequestWithOperationID(t *testing.T, filename, operationID string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filename)
	require.NoError(t, err)
	_, err = part.Write([]byte("payload"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/kb/knowledge/file", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if operationID != "" {
		req.Header.Set("X-Operation-ID", operationID)
	}
	return req
}

func newOperationHandler(svc *captureOperationKnowledgeService) *KnowledgeHandler {
	return &KnowledgeHandler{
		kgService: svc,
		kbService: &stubKBService{get: func(context.Context, string) (*types.KnowledgeBase, error) {
			return &types.KnowledgeBase{ID: "kb", TenantID: 7}, nil
		}},
	}
}

func TestCreateKnowledgeFromFileRejectsMalformedOperationID(t *testing.T) {
	svc := &captureOperationKnowledgeService{}
	h := newOperationHandler(svc)
	r := documentHandlerRouter()
	r.POST("/:id/knowledge/file", h.CreateKnowledgeFromFile)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequestWithOperationID(t, "notes.md", "bad id;drop"))

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "X-Operation-ID")
	require.Empty(t, svc.seenOperationID, "rejected operation ids must not reach the service")
}

func TestCreateKnowledgeFromFileForwardsOperationID(t *testing.T) {
	svc := &captureOperationKnowledgeService{}
	h := newOperationHandler(svc)
	r := documentHandlerRouter()
	r.POST("/:id/knowledge/file", h.CreateKnowledgeFromFile)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequestWithOperationID(t, "notes.md", "op-abc123"))

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "op-abc123", svc.seenOperationID)
}

func TestCreateKnowledgeFromFileWithoutOperationIDIsUnchanged(t *testing.T) {
	svc := &captureOperationKnowledgeService{}
	h := newOperationHandler(svc)
	r := documentHandlerRouter()
	r.POST("/:id/knowledge/file", h.CreateKnowledgeFromFile)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, uploadRequestWithOperationID(t, "notes.md", ""))

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, svc.seenOperationID)
}
