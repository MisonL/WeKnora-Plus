// Upload idempotency: a client that times out mid-upload cannot know whether
// the server stored its row. Retrying is only safe when the server can
// recognize the retry, which is what the client-supplied operation id is for:
// the first attempt records it on the row, and a retry carrying the same id
// reattaches to that row instead of storing a second copy.
package service

import (
	"context"
	"regexp"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// WithUploadOperationID records a client-supplied idempotency key on the
// request context. Paths without one (IM, datasource sync) never set it and
// keep the old behaviour.
func WithUploadOperationID(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, types.UploadOperationIDContextKey, id)
}

func uploadOperationID(ctx context.Context) string {
	id, _ := ctx.Value(types.UploadOperationIDContextKey).(string)
	return id
}

// operationIDPattern is the accepted shape for client operation ids: URL-safe
// tokens up to 64 chars (UUIDs and hex ids both fit). Anything else is
// rejected at the HTTP boundary rather than persisted.
var operationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// ValidUploadOperationID reports whether a client-supplied operation id is
// acceptable. Exported for the HTTP handler's 400 check.
func ValidUploadOperationID(id string) bool {
	return operationIDPattern.MatchString(id)
}

// isDuplicateKeyError detects the unique-index rejection on
// (tenant_id, operation_id) that two concurrent retries can race into.
// The gorm sentinel covers translated drivers; the string match covers raw
// driver messages (Postgres "duplicate key", SQLite "UNIQUE constraint").
func isDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate") || strings.Contains(msg, "unique constraint")
}

// recoverUploadRetryAfterInsertRace re-reads the row a concurrent retry just
// inserted under the same operation id. Returns (nil, false) when the insert
// error was not a duplicate-key race, so the caller falls through to its
// normal error handling. The freshly saved file of THIS attempt is left for the
// caller's cleanup path (its row was never inserted).
func (s *knowledgeService) recoverUploadRetryAfterInsertRace(
	ctx context.Context, tenantID uint64, operationID string, insertErr error,
) (*types.Knowledge, bool) {
	if operationID == "" || !isDuplicateKeyError(insertErr) {
		return nil, false
	}
	existing, err := s.repo.GetKnowledgeByOperationID(ctx, tenantID, operationID)
	if err != nil || existing == nil {
		return nil, false
	}
	return existing, true
}
