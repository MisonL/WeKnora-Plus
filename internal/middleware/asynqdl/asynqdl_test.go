package asynqdl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

// fakeRepo records calls to Insert in memory so tests can assert how
// many dead-letter rows would have been written. It implements only
// the subset of TaskDeadLetterRepository the middleware uses; the
// Lister methods are unused in the middleware path.
type fakeRepo struct {
	mu   sync.Mutex
	rows []*types.TaskDeadLetter
	fail error
}

func (f *fakeRepo) Insert(ctx context.Context, dl *types.TaskDeadLetter) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	cp := *dl // defensive copy: callers may reuse the struct
	f.rows = append(f.rows, &cp)
	return nil
}

func (f *fakeRepo) ListByScope(context.Context, string, string, string, int) ([]*types.TaskDeadLetter, string, error) {
	return nil, "", nil
}

func (f *fakeRepo) ListByTaskType(context.Context, string, string, int) ([]*types.TaskDeadLetter, string, error) {
	return nil, "", nil
}

func (f *fakeRepo) DeleteByID(context.Context, int64) error { return nil }

// captureRow returns the i'th row safely under the lock.
func (f *fakeRepo) captureRow(i int) *types.TaskDeadLetter {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.rows) {
		return nil
	}
	return f.rows[i]
}

func (f *fakeRepo) rowCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

// runMiddleware wires up the middleware around a handler that always
// returns handlerErr. We invoke it directly (no asynq server) so retry
// counters come from the helper-injected ctx values; isFinalAttempt
// treats a missing pair as "final" for testability.
func runMiddleware(repo *fakeRepo, taskType string, payload []byte, handlerErr error) error {
	return runMiddlewareWithRepo(repo, taskType, payload, handlerErr)
}

func runMiddlewareWithRepo(
	repo interfaces.TaskDeadLetterRepository, taskType string, payload []byte, handlerErr error,
) error {
	mw := Middleware(repo)
	wrapped := mw(asynq.HandlerFunc(func(_ context.Context, _ *asynq.Task) error {
		return handlerErr
	}))
	t := asynq.NewTask(taskType, payload)
	return wrapped.ProcessTask(context.Background(), t)
}

func TestMiddleware_NilHandlerErr_NoInsert(t *testing.T) {
	repo := &fakeRepo{}
	if err := runMiddleware(repo, "any:task", []byte(`{"tenant_id":1}`), nil); err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if got := repo.rowCount(); got != 0 {
		t.Fatalf("expected zero inserts on success, got %d", got)
	}
}

func TestMiddleware_FailureWithoutAsynqCtx_RecordsRow(t *testing.T) {
	repo := &fakeRepo{}
	payload, _ := json.Marshal(map[string]any{
		"tenant_id":         42,
		"knowledge_base_id": "kb-abc",
		"knowledge_id":      "k-1",
	})
	wantErr := errors.New("boom")
	gotErr := runMiddleware(repo, "wiki:ingest", payload, wantErr)
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("expected the original task error to propagate, got %v", gotErr)
	}
	if got := repo.rowCount(); got != 1 {
		t.Fatalf("expected exactly one insert, got %d", got)
	}
	row := repo.captureRow(0)
	if row.TaskType != "wiki:ingest" {
		t.Errorf("task_type: got %q", row.TaskType)
	}
	if row.TenantID != 42 {
		t.Errorf("tenant_id: got %d", row.TenantID)
	}
	if row.Scope != types.TaskScopeKnowledgeBase || row.ScopeID != "kb-abc" {
		t.Errorf("scope tuple: got (%q, %q)", row.Scope, row.ScopeID)
	}
	if row.RelatedID != "k-1" {
		t.Errorf("related_id: got %q", row.RelatedID)
	}
	if row.LastError != "boom" {
		t.Errorf("last_error: got %q", row.LastError)
	}
	// Outside an asynq worker ctx GetRetryCount returns !ok, so the
	// middleware records 0 attempts (clearer than a misleading 1).
	if row.FailCount != 0 {
		t.Errorf("fail_count: expected 0 outside worker ctx, got %d", row.FailCount)
	}
	if row.FailedAt.IsZero() {
		t.Error("failed_at: expected non-zero timestamp")
	}
}

func TestMiddleware_UnknownPayload_StillRecords(t *testing.T) {
	repo := &fakeRepo{}
	// Payload that doesn't carry any of the well-known identifier keys.
	payload := []byte(`{"some_unrelated":"value"}`)
	_ = runMiddleware(repo, "future:weird", payload, errors.New("nope"))
	if got := repo.rowCount(); got != 1 {
		t.Fatalf("expected one insert for unknown payload, got %d", got)
	}
	row := repo.captureRow(0)
	if row.Scope != types.TaskScopeUnknown {
		t.Errorf("expected scope=unknown for unparseable payload, got %q", row.Scope)
	}
	if row.ScopeID != "" {
		t.Errorf("expected empty scope_id for unknown scope, got %q", row.ScopeID)
	}
	if string(row.Payload) != string(payload) {
		t.Errorf("expected payload preserved verbatim, got %s", string(row.Payload))
	}
}

func TestMiddleware_NilPayload_DefaultsToEmptyObject(t *testing.T) {
	repo := &fakeRepo{}
	_ = runMiddleware(repo, "any:task", nil, errors.New("err"))
	row := repo.captureRow(0)
	if row == nil {
		t.Fatal("expected a row")
	}
	if string(row.Payload) != "{}" {
		t.Errorf("expected payload normalized to {}, got %s", string(row.Payload))
	}
}

func TestMiddleware_LongErrorTruncated(t *testing.T) {
	repo := &fakeRepo{}
	long := make([]byte, 16384)
	for i := range long {
		long[i] = 'x'
	}
	_ = runMiddleware(repo, "any", []byte("{}"), errors.New(string(long)))
	row := repo.captureRow(0)
	if got := len(row.LastError); got > 8192 {
		t.Errorf("expected last_error truncated to <=8192 bytes, got %d", got)
	}
	const suffix = "...(truncated)"
	if got := row.LastError[len(row.LastError)-len(suffix):]; got != suffix {
		t.Errorf("expected truncation suffix %q, got %q", suffix, got)
	}
}

func TestMiddleware_LongMultiByteErrorStaysValidUTF8(t *testing.T) {
	repo := &fakeRepo{}
	// Each CJK rune is 3 bytes; the leading "E" shifts the 8178-byte cut
	// (8192 minus the suffix) into the middle of one.
	long := "E" + strings.Repeat("解析失败", 1000)
	_ = runMiddleware(repo, "any", []byte("{}"), errors.New(long))
	row := repo.captureRow(0)
	if got := len(row.LastError); got > 8192 {
		t.Errorf("expected last_error truncated to <=8192 bytes, got %d", got)
	}
	if !utf8.ValidString(row.LastError) {
		t.Errorf("expected last_error to be valid UTF-8, got trailing bytes %q", row.LastError[len(row.LastError)-20:])
	}
	if !strings.HasSuffix(row.LastError, "...(truncated)") {
		t.Errorf("expected truncation suffix, got %q", row.LastError[len(row.LastError)-20:])
	}
}

func TestMiddleware_RepoFailure_DoesNotMaskTaskError(t *testing.T) {
	repo := &fakeRepo{fail: errors.New("db down")}
	wantErr := errors.New("task boom")
	gotErr := runMiddleware(repo, "any", []byte(`{"tenant_id":1}`), wantErr)
	if !errors.Is(gotErr, wantErr) {
		t.Fatalf("repo failure must not mask task error; got %v", gotErr)
	}
}

func TestInferScope_Priority(t *testing.T) {
	tests := []struct {
		name      string
		probe     payloadProbe
		wantScope string
		wantID    string
	}{
		{
			name:      "knowledge_base_id wins over knowledge_id",
			probe:     payloadProbe{KnowledgeBaseID: "kb1", KnowledgeID: "k1"},
			wantScope: types.TaskScopeKnowledgeBase,
			wantID:    "kb1",
		},
		{
			name:      "kb_id alias resolves to knowledge_base scope",
			probe:     payloadProbe{KBID: "kb-faq"},
			wantScope: types.TaskScopeKnowledgeBase,
			wantID:    "kb-faq",
		},
		{
			name:      "source_kb_id from KnowledgeMovePayload",
			probe:     payloadProbe{SourceKBID: "src-kb"},
			wantScope: types.TaskScopeKnowledgeBase,
			wantID:    "src-kb",
		},
		{
			name:      "knowledge_id only",
			probe:     payloadProbe{KnowledgeID: "k-only"},
			wantScope: types.TaskScopeKnowledge,
			wantID:    "k-only",
		},
		{
			name:      "tenant_id fallback",
			probe:     payloadProbe{TenantID: 7},
			wantScope: types.TaskScopeTenant,
			wantID:    "7",
		},
		{
			name:      "no identifiers — unknown scope",
			probe:     payloadProbe{},
			wantScope: types.TaskScopeUnknown,
			wantID:    "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotScope, gotID := inferScope(tc.probe)
			if gotScope != tc.wantScope || gotID != tc.wantID {
				t.Errorf("inferScope: got (%q, %q), want (%q, %q)",
					gotScope, gotID, tc.wantScope, tc.wantID)
			}
		})
	}
}

// A failed mail:send task must not persist its Vars (reset links,
// verification codes) into the dead-letter table; the template name is
// kept for diagnosis.
func TestBuildDeadLetter_RedactsMailPayload(t *testing.T) {
	payload := `{"to":"u@example.com","template":"password_reset",` +
		`"vars":{"ResetURL":"https://x/reset?t=sekret","Code":"123456"}}`
	task := asynq.NewTask(types.TypeMailSend, []byte(payload))
	dl := buildDeadLetter(task, errors.New("connect: refused"), 5)
	if dl == nil {
		t.Fatal("dead letter must be produced")
	}
	var got map[string]any
	if err := json.Unmarshal(dl.Payload, &got); err != nil {
		t.Fatalf("payload must stay valid JSON: %v", err)
	}
	if got["redacted"] != true {
		t.Fatalf("mail payload must be redacted, got %v", got)
	}
	if got["template"] != "password_reset" {
		t.Fatalf("template name must be kept for diagnosis, got %v", got)
	}
	raw := string(dl.Payload)
	for _, secret := range []string{"sekret", "123456", "u@example.com"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("dead-letter payload must not contain %q: %s", secret, raw)
		}
	}
}

// stubRetryCounters plants fake retry counters so isFinalAttempt sees a
// non-final attempt. asynq exposes no public way to inject these into a
// context, hence the package-level seams in asynqdl.go.
func stubRetryCounters(t *testing.T, retried, maxRetry int) {
	t.Helper()
	origRetry, origMax := getRetryCount, getMaxRetry
	getRetryCount = func(context.Context) (int, bool) { return retried, true }
	getMaxRetry = func(context.Context) (int, bool) { return maxRetry, true }
	t.Cleanup(func() {
		getRetryCount, getMaxRetry = origRetry, origMax
	})
}

func TestMiddleware_NonFinalPlainFailure_NoInsert(t *testing.T) {
	repo := &fakeRepo{}
	stubRetryCounters(t, 1, 5)
	gotErr := runMiddleware(repo, "wiki:ingest", []byte(`{"tenant_id":1}`), errors.New("boom"))
	if gotErr == nil {
		t.Fatal("a retryable failure must propagate so asynq backs off and retries")
	}
	if got := repo.rowCount(); got != 0 {
		t.Fatalf("a retryable failure must not write a dead-letter row, got %d", got)
	}
}

// asynq archives a task immediately when the handler error wraps
// asynq.SkipRetry, regardless of the remaining retry budget. The dead
// letter must therefore be recorded on the spot — waiting for the final
// attempt would never come, and the failure (plus its redacted payload)
// would vanish without a trace.
func TestMiddleware_NonFinalSkipRetry_RecordsRow(t *testing.T) {
	repo := &fakeRepo{}
	stubRetryCounters(t, 1, 5)
	payload := []byte(`{"template":"password_reset","to":"a@example.com",` +
		`"vars":{"ResetURL":"https://nora.example.com/reset?t=bearer-secret"}}`)
	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	gotErr := runMiddleware(repo, types.TypeMailSend, payload, skipErr)
	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("SkipRetry must propagate to asynq, got %v", gotErr)
	}
	if got := repo.rowCount(); got != 1 {
		t.Fatalf("SkipRetry is archived immediately; expected one dead letter, got %d", got)
	}
	row := repo.captureRow(0)
	if row.TaskType != types.TypeMailSend {
		t.Errorf("task_type: got %q", row.TaskType)
	}
	var stored map[string]any
	if err := json.Unmarshal(row.Payload, &stored); err != nil {
		t.Fatalf("dead-letter payload must stay valid JSON: %v", err)
	}
	if stored["redacted"] != true || stored["template"] != "password_reset" {
		t.Errorf("mail payload must be redacted with the template kept: %s", row.Payload)
	}
	if strings.Contains(string(row.Payload), "bearer-secret") {
		t.Fatalf("bearer secret leaked into the dead letter: %s", row.Payload)
	}
}

// stubInsertTimeout shrinks the dead-letter write budget so a test can
// exercise the timeout path quickly.
func stubInsertTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	orig := deadLetterInsertTimeout
	deadLetterInsertTimeout = d
	t.Cleanup(func() { deadLetterInsertTimeout = orig })
}

// slowInsertRepo lets Insert respond to ctx cancellation; sleep is long
// enough that an unbounded write would visibly delay the middleware.
type slowInsertRepo struct {
	fakeRepo
	settle time.Duration
	calls  int
}

func (f *slowInsertRepo) Insert(ctx context.Context, dl *types.TaskDeadLetter) error {
	f.calls++
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(f.settle):
	}
	return f.fakeRepo.Insert(ctx, dl)
}

func TestMiddleware_SlowDeadLetterInsertIsBounded(t *testing.T) {
	repo := &slowInsertRepo{settle: 500 * time.Millisecond}
	stubRetryCounters(t, 1, 5)
	stubInsertTimeout(t, 50*time.Millisecond)

	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	start := time.Now()
	gotErr := runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"test"}`), skipErr)
	elapsed := time.Since(start)

	// The permanent error must reach asynq promptly even when the
	// dead-letter write stalls: blowing the task deadline would turn the
	// archive into an ordinary retry.
	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("the original error must still reach asynq, got %v", gotErr)
	}
	if elapsed > 250*time.Millisecond {
		t.Fatalf("dead-letter insert must be bounded; middleware took %v", elapsed)
	}
	if got := repo.rowCount(); got != 0 {
		t.Fatalf("a timed-out insert must record nothing, got %d rows", got)
	}
}

// runMiddlewareWithCtx lets a test hand the middleware a task context with
// its own deadline, as asynq's processor does.
func runMiddlewareWithCtx(
	ctx context.Context, repo interfaces.TaskDeadLetterRepository, taskType string, payload []byte, handlerErr error,
) error {
	mw := Middleware(repo)
	wrapped := mw(asynq.HandlerFunc(func(_ context.Context, _ *asynq.Task) error {
		return handlerErr
	}))
	t := asynq.NewTask(taskType, payload)
	return wrapped.ProcessTask(ctx, t)
}

// The insert must finish clearly BEFORE the task deadline: asynq's
// processor races the handler's return value against a lease-expiry timer,
// and a write that finishes after the deadline turns the permanent
// SkipRetry into an ordinary retry. The middleware therefore keeps a
// margin of the remaining budget untouched.
func TestMiddleware_InsertLeavesMarginBeforeTaskDeadline(t *testing.T) {
	repo := &slowInsertRepo{settle: 500 * time.Millisecond}
	stubRetryCounters(t, 1, 5)
	// Remaining budget 400ms minus the 300ms margin leaves ~100ms for the
	// write; the settling repo would need 500ms.
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	start := time.Now()
	gotErr := runMiddlewareWithCtx(
		ctx, repo, types.TypeMailSend, []byte(`{"template":"test"}`),
		fmt.Errorf("%w: bad payload", asynq.SkipRetry),
	)
	elapsed := time.Since(start)

	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("the original error must still reach asynq, got %v", gotErr)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("the insert must leave a margin before the task deadline; took %v", elapsed)
	}
	if got := repo.rowCount(); got != 0 {
		t.Fatalf("an aborted insert must record nothing, got %d rows", got)
	}
}

// When the remaining budget is already inside the margin, no insert is
// attempted at all: the permanent error must reach asynq before its
// lease-expiry timer fires, and the row is best-effort anyway.
func TestMiddleware_InsertSkippedInsideDeadlineMargin(t *testing.T) {
	repo := &slowInsertRepo{settle: 500 * time.Millisecond}
	stubRetryCounters(t, 1, 5)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	gotErr := runMiddlewareWithCtx(
		ctx, repo, types.TypeMailSend, []byte(`{"template":"test"}`),
		fmt.Errorf("%w: bad payload", asynq.SkipRetry),
	)
	elapsed := time.Since(start)

	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("the original error must still reach asynq, got %v", gotErr)
	}
	if elapsed > 30*time.Millisecond {
		t.Fatalf("no write should be attempted inside the margin; took %v", elapsed)
	}
	if repo.calls != 0 || repo.rowCount() != 0 {
		t.Fatalf("insert must be skipped inside the margin: calls=%d rows=%d", repo.calls, repo.rowCount())
	}
}
