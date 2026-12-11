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
	mu    sync.Mutex
	rows  []*types.TaskDeadLetter
	fail  error
	calls int
}

func (f *fakeRepo) Insert(ctx context.Context, dl *types.TaskDeadLetter) error {
	f.noteCall()
	return f.storeRow(dl)
}

func (f *fakeRepo) noteCall() {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
}

func (f *fakeRepo) storeRow(dl *types.TaskDeadLetter) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	cp := *dl // defensive copy: callers may reuse the struct
	f.rows = append(f.rows, &cp)
	return nil
}

func (f *fakeRepo) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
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

// waitRows waits briefly for the detached dead-letter writes to land.
func waitRows(t *testing.T, repo interface{ rowCount() int }, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if repo.rowCount() == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d dead-letter rows, got %d", want, repo.rowCount())
		}
		time.Sleep(2 * time.Millisecond)
	}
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
	waitRows(t, repo, 1)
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
	waitRows(t, repo, 1)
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
	waitRows(t, repo, 1)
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
	waitRows(t, repo, 1)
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
	waitRows(t, repo, 1)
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
	// The insert path is detached; give a wrong implementation time to
	// spawn its writer before declaring victory.
	time.Sleep(30 * time.Millisecond)
	if got := repo.callCount(); got != 0 {
		t.Fatalf("a retryable failure must not even attempt a dead-letter write, got %d calls", got)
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
	waitRows(t, repo, 1)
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

// stubWriteSlots shrinks the concurrent-writer budget and returns the
// channel it installed so tests can observe slot release on the right
// channel instead of sleeping.
func stubWriteSlots(t *testing.T, n int) chan struct{} {
	t.Helper()
	orig := deadLetterWriteSlots
	ch := make(chan struct{}, n)
	deadLetterWriteSlots = ch
	t.Cleanup(func() { deadLetterWriteSlots = orig })
	return ch
}

// panicInsertRepo explodes inside Insert.
type panicInsertRepo struct {
	fakeRepo
}

func (f *panicInsertRepo) Insert(context.Context, *types.TaskDeadLetter) error {
	panic("dead-letter insert exploded")
}

// slowInsertRepo lets Insert respond to ctx cancellation; sleep is long
// enough that an unbounded write would visibly delay the middleware.
type slowInsertRepo struct {
	fakeRepo
	settle time.Duration
}

func (f *slowInsertRepo) Insert(ctx context.Context, dl *types.TaskDeadLetter) error {
	f.noteCall()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(f.settle):
	}
	return f.storeRow(dl)
}

// The write must never sit between the handler's return and asynq's
// archive/retry decision: the task deadline and the broker lease expire on
// independent timers, and a synchronous insert outliving either turns the
// permanent SkipRetry into an ordinary retry.
func TestMiddleware_DeadLetterInsertIsDetachedFromReturn(t *testing.T) {
	repo := &slowInsertRepo{settle: 500 * time.Millisecond}
	stubRetryCounters(t, 1, 5)
	stubInsertTimeout(t, 50*time.Millisecond)

	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	start := time.Now()
	gotErr := runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"test"}`), skipErr)
	elapsed := time.Since(start)

	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("the original error must still reach asynq, got %v", gotErr)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("the middleware must not wait for the dead-letter write; took %v", elapsed)
	}
	// The detached writer still attempts the insert and drops it when its
	// own 50ms budget runs out.
	deadline := time.Now().Add(2 * time.Second)
	for repo.callCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the detached writer never attempted the insert")
		}
		time.Sleep(2 * time.Millisecond)
	}
	// Wait past the repo's settle delay: without the writer budget the row
	// would land at ~500ms and this check must catch it.
	time.Sleep(650 * time.Millisecond)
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

// Expiry of the task context during the write must not abort it: the row
// still lands after the deadline that triggered the failure has passed.
func TestMiddleware_DeadLetterInsertSurvivesTaskDeadline(t *testing.T) {
	repo := &slowInsertRepo{settle: 100 * time.Millisecond}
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
		t.Fatalf("the return must not wait for the write or the deadline; took %v", elapsed)
	}
	waitRows(t, repo, 1)
}

// A plain error on the FINAL attempt is the dead-letter main path; the
// retried == maxRetry boundary itself must be exercised, or an off-by-one
// in isFinalAttempt would go unnoticed.
func TestMiddleware_FinalAttemptPlainErrorRecords(t *testing.T) {
	repo := &fakeRepo{}
	stubRetryCounters(t, 5, 5)
	gotErr := runMiddleware(repo, "wiki:ingest", []byte(`{"tenant_id":1}`), errors.New("boom"))
	if gotErr == nil {
		t.Fatal("error must propagate")
	}
	waitRows(t, repo, 1)
}

// SkipRetry records on a non-final attempt for every task type, not just
// mail: asynq archives any task whose error wraps SkipRetry.
func TestMiddleware_NonFinalSkipRetryNonMailType(t *testing.T) {
	repo := &fakeRepo{}
	stubRetryCounters(t, 1, 5)
	skipErr := fmt.Errorf("%w: permanent", asynq.SkipRetry)
	_ = runMiddleware(repo, "wiki:ingest", []byte(`{"tenant_id":1}`), skipErr)
	waitRows(t, repo, 1)
}

// A burst of permanent failures against a stalled database must not pile
// up unbounded writers: with every slot busy, further rows are dropped.
func TestMiddleware_DeadLetterWriteSlotsExhausted(t *testing.T) {
	stubRetryCounters(t, 1, 5)
	slots := stubWriteSlots(t, 1)
	repo := &slowInsertRepo{settle: 300 * time.Millisecond}

	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	_ = runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"a"}`), skipErr)
	deadline := time.Now().Add(2 * time.Second)
	for repo.callCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first writer never started")
		}
		time.Sleep(2 * time.Millisecond)
	}
	// The slot is held; this second failure must be dropped, not queued.
	// The drop also schedules an alert; wait for it to reach a sink owned by
	// this test before returning, so a late goroutine cannot load the next
	// test's sink and attribute a foreign notice to it. The probe text
	// makes the wait specific to THIS drop: a notice from a late goroutine
	// of an earlier test must not satisfy it.
	deadLetterDropped.Store(0)
	deadLetterAlerting.Store(false)
	alerted := make(chan struct{}, 1)
	sink := func(_ context.Context, format string, args ...interface{}) {
		if !strings.Contains(fmt.Sprintf(format, args...), "slots-exhausted-probe") {
			return
		}
		select {
		case alerted <- struct{}{}:
		default:
		}
	}
	origWarn := deadLetterWarn.Load()
	deadLetterWarn.Store(&sink)
	t.Cleanup(func() { deadLetterWarn.Store(origWarn) })

	probeErr := fmt.Errorf("%w: slots-exhausted-probe", asynq.SkipRetry)
	_ = runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"b"}`), probeErr)
	select {
	case <-alerted:
	case <-time.After(2 * time.Second):
		t.Fatal("the drop notice was never emitted")
	}
	// If the release defer re-read the package-level variable instead of
	// the channel its acquire captured, the slot lands in `fresh` and the
	// original channel stays full — making the wait below time out.
	fresh := make(chan struct{}, 1)
	deadLetterWriteSlots = fresh
	// Wait for the first writer to actually release its slot on the
	// channel the acquire captured; a sleep would race the swap above.
	deadline = time.Now().Add(2 * time.Second)
	for len(slots) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first writer never released its captured slot")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := repo.callCount(); got != 1 {
		t.Fatalf("a second concurrent write must be dropped while the slot is busy, got %d calls", got)
	}
}

// The drop notice must never run on the task return path: with the log
// seam blocked, the middleware must still return promptly, AND the notice
// must actually have been emitted (otherwise the timing probe proves
// nothing).
func TestMiddleware_DeadLetterDropNoticeStaysOffReturnPath(t *testing.T) {
	stubRetryCounters(t, 1, 5)
	stubWriteSlots(t, 1)
	// Reset the sampling state so this test's first drop is the sampled
	// one regardless of what earlier tests counted.
	deadLetterDropped.Store(0)
	deadLetterAlerting.Store(false)

	block := make(chan struct{})
	entered := make(chan struct{})
	var enterOnce sync.Once
	blocking := func(_ context.Context, format string, args ...interface{}) {
		// Ignore notices from a late goroutine of an earlier test: only
		// this test's drop carries the probe text, and only it may block
		// here and signal `entered`.
		if !strings.Contains(fmt.Sprintf(format, args...), "off-return-path-probe") {
			return
		}
		enterOnce.Do(func() { close(entered) })
		<-block
	}
	origWarn := deadLetterWarn.Load()
	deadLetterWarn.Store(&blocking)
	t.Cleanup(func() { deadLetterWarn.Store(origWarn) })

	repo := &slowInsertRepo{settle: 300 * time.Millisecond}
	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	_ = runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"a"}`), skipErr)
	deadline := time.Now().Add(2 * time.Second)
	for repo.callCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the first writer never started")
		}
		time.Sleep(2 * time.Millisecond)
	}

	// Second failure drops (and is the sampled first drop) while the sink
	// is blocked; the call itself must still return promptly.
	probeErr := fmt.Errorf("%w: off-return-path-probe", asynq.SkipRetry)
	done := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		_ = runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"b"}`), probeErr)
		done <- time.Since(start)
	}()
	select {
	case elapsed := <-done:
		if elapsed > 150*time.Millisecond {
			close(block)
			t.Fatalf("the drop path must not log synchronously, took %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		close(block)
		t.Fatal("the drop path never returned; it is waiting on the log sink")
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(block)
		t.Fatal("the drop notice was never emitted to the sink")
	}
	close(block)
}

// The writer goroutine is outside asynq's own recover; a repository panic
// must neither kill the process nor disturb the returned error.
func TestMiddleware_DeadLetterWriterPanicIsRecovered(t *testing.T) {
	repo := &panicInsertRepo{}
	stubRetryCounters(t, 1, 5)

	skipErr := fmt.Errorf("%w: bad payload", asynq.SkipRetry)
	gotErr := runMiddlewareWithRepo(repo, types.TypeMailSend, []byte(`{"template":"a"}`), skipErr)
	if !errors.Is(gotErr, asynq.SkipRetry) {
		t.Fatalf("the task error must be unaffected by the writer panic, got %v", gotErr)
	}
	// Give the panicking goroutine time to recover; an escaped panic takes
	// the whole test binary down instead.
	time.Sleep(100 * time.Millisecond)
}
