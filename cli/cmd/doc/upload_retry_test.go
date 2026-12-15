// Idempotent upload retry (todo #31): a transient failure on the first attempt
// is replayed under the same operation id, so the server can reattach a
// half-finished upload instead of storing a second copy. Definite outcomes
// (duplicates, validation errors, stored-unparsed rows) never retry.
package doc

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
	sdk "github.com/Tencent/WeKnora/client"
)

// retryProbeSvc fails a scripted number of times, then succeeds. It records
// the operation id of every attempt and the call count. A non-zero
// rateLimited makes that many first attempts fail with a 429 carrying
// retryAfter (default 1s) so the backoff path is exercised.
type retryProbeSvc struct {
	failFirst   int
	rateLimited int
	retryAfter  int
	calls       int
	opIDs       []string
}

func (s *retryProbeSvc) CreateKnowledgeFromFile(
	ctx context.Context,
	_ string, _ string,
	_ map[string]string,
	_ *bool,
	_ string, _ string,
	_ *sdk.KnowledgeProcessOverrides,
) (*sdk.Knowledge, error) {
	s.calls++
	s.opIDs = append(s.opIDs, sdk.OperationIDFromContext(ctx))
	if s.calls <= s.rateLimited {
		after := s.retryAfter
		if after <= 0 {
			after = 1
		}
		return nil, &sdk.APIError{
			StatusCode: http.StatusTooManyRequests, Body: "busy", RetryAfter: after,
		}
	}
	if s.calls <= s.rateLimited+s.failFirst {
		return nil, &sdk.APIError{StatusCode: http.StatusServiceUnavailable, Body: "busy"}
	}
	return &sdk.Knowledge{ID: "doc_ok", FileName: "a.md"}, nil
}

func TestUploadRetriesTransientFailureWithSameOperationID(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "a.md")
	svc := &retryProbeSvc{failFirst: 1, calls: 0}

	err := runUpload(context.Background(), &UploadOptions{},
		&cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.NoError(t, err, "a transient 5xx on the first attempt must be retried")
	assert.Equal(t, 2, svc.calls)
	require.Len(t, svc.opIDs, 2)
	assert.NotEmpty(t, svc.opIDs[0], "the first attempt must carry an operation id")
	assert.Equal(t, svc.opIDs[0], svc.opIDs[1],
		"the retry must reuse the same operation id so the server can reattach")
}

func TestUploadDoesNotRetryDuplicate(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "dup.md")
	svc := &fakeUploadSvc{resp: &sdk.Knowledge{ID: "doc_existing"}, err: sdk.ErrDuplicateFile}

	err := runUpload(context.Background(), &UploadOptions{},
		&cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.Error(t, err)

	var typed *cmdutil.Error
	require.ErrorAs(t, err, &typed)
	assert.Equal(t, cmdutil.CodeResourceAlreadyExists, typed.Code)
}

func TestUploadDoesNotRetryStoredUnparsed(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "x.md")
	svc := &fakeUploadSvc{err: &sdk.APIError{
		StatusCode: http.StatusServiceUnavailable,
		Code:       sdk.ServerErrKnowledgeEnqueueFailed,
		Details:    []byte(`{"knowledge_id":"kn-1","parse_status":"failed"}`),
	}}

	err := runUpload(context.Background(), &UploadOptions{},
		&cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.Error(t, err)

	var typed *cmdutil.Error
	require.ErrorAs(t, err, &typed)
	assert.Equal(t, cmdutil.CodeResourceStoredUnparsed, typed.Code,
		"a stored-unparsed 2500 must map to the reparse hint, never a retry")
}

func TestNewUploadOperationIDIsFreshAndWellFormed(t *testing.T) {
	a, b := newUploadOperationID(), newUploadOperationID()
	assert.NotEqual(t, a, b, "each logical upload gets a fresh id")
	assert.Regexp(t, `^[0-9a-f]{32}$`, a)
	assert.LessOrEqual(t, len(a), 64)
}

func TestUploadRetryableClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"network error", errors.New("connection reset"), true},
		{"500", &sdk.APIError{StatusCode: 500, Body: "boom"}, true},
		{"503", &sdk.APIError{StatusCode: 503, Body: "busy"}, true},
		{"429", &sdk.APIError{StatusCode: 429, Body: "slow down", RetryAfter: 3}, true},
		{"400", &sdk.APIError{StatusCode: 400, Body: "bad"}, false},
		{"409 duplicate", &sdk.APIError{StatusCode: 409, Body: "dup"}, false},
		{"stored unparsed", &sdk.APIError{
			StatusCode: 503, Code: sdk.ServerErrKnowledgeEnqueueFailed,
		}, false},
	}
	for _, tc := range cases {
		assert.Equalf(t, tc.want, uploadRetryable(tc.err), "%s", tc.name)
	}
}

// A retry refused by the admission gate must wait the advertised Retry-After:
// retrying immediately gets refused again while the slot is still held.
func TestUploadHonorsRetryAfterBeforeRetrying(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "rate.md")
	svc := &retryProbeSvc{rateLimited: 1}
	start := time.Now()

	err := runUpload(context.Background(), &UploadOptions{},
		&cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.NoError(t, err)
	assert.Equal(t, 2, svc.calls)
	assert.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond,
		"the retry must pause for the server-advertised Retry-After")
}

func TestUploadRetryWaitIsBounded(t *testing.T) {
	assert.Equal(t, time.Duration(0), retryWait(errors.New("connection reset")),
		"only an explicit Retry-After sets a wait")
	assert.Equal(t, 3*time.Second, retryWait(&sdk.APIError{StatusCode: 429, RetryAfter: 3}))
	assert.Equal(t, maxRetryAfterWait, retryWait(&sdk.APIError{StatusCode: 429, RetryAfter: 3600}),
		"a hostile header must not stall the CLI")
}

func TestUploadAbortsRetryWhenContextCancelledDuringWait(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "cancel.md")
	svc := &retryProbeSvc{rateLimited: 1, retryAfter: 3}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	err := runUpload(ctx, &UploadOptions{},
		&cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.Error(t, err)
	assert.Equal(t, 1, svc.calls, "cancellation during the wait must not fire another attempt")
}
