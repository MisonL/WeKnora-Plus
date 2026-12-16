// Package doc — upload_retry.go retries transient upload failures idempotently (todo #31).
//
// A timed-out upload leaves the client unable to tell whether the server
// stored the row. Retrying is safe only when the server can recognize the
// retry: every attempt of one logical upload carries the same X-Operation-ID,
// and the server reattaches to the row the earlier attempt recorded.
//
// Only transient failures are retried (network errors, 5xx server errors,
// 429 rate limits): a duplicate, a validation error, or a stored-unparsed
// row is a definite outcome and goes straight back to the caller.
package doc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	sdk "github.com/Tencent/WeKnora/client"
)

// uploadAttempts bounds the retry loop: the first attempt plus one retry.
// Uploads move real bytes, so more attempts risk doubling the host's write
// load without improving the common failure (a dropped connection mid-body).
const uploadAttempts = 2

// newUploadOperationID returns a fresh idempotency key for one logical upload.
// 16 random bytes hex-encoded: stable across retries, unique across uploads.
func newUploadOperationID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// rand.Read never fails on supported platforms; a zero-length key
		// would silently disable idempotency, so surface the anomaly.
		panic(fmt.Sprintf("crypto/rand unavailable: %v", err))
	}
	return hex.EncodeToString(buf)
}

// maxRetryAfterWait caps the pause before a retry so a hostile or
// misconfigured Retry-After cannot stall the CLI.
const maxRetryAfterWait = 15 * time.Second

// retryWait returns how long to wait before replaying a failed attempt. Only
// an explicit Retry-After is honored: the admission gate sends one, and a
// retry sooner than that gets refused again while the slot is still held.
func retryWait(err error) time.Duration {
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter <= 0 {
		return 0
	}
	wait := time.Duration(apiErr.RetryAfter) * time.Second
	if wait > maxRetryAfterWait {
		return maxRetryAfterWait
	}
	return wait
}

// waitRetry pauses for d, reporting false when the caller cancelled first.
func waitRetry(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// uploadWithRetry runs one logical upload, retrying transient failures under
// the same operation id. The service's return value is passed through
// unchanged on success and on non-transient failure.
func uploadWithRetry(
	ctx context.Context,
	svc UploadService,
	kbID, path string,
	meta map[string]string,
	enableMultimodel *bool,
	customFileName, channel string,
) (*sdk.Knowledge, error) {
	opCtx := sdk.WithOperationID(ctx, newUploadOperationID())
	var lastErr error
	for attempt := 0; attempt < uploadAttempts; attempt++ {
		k, err := svc.CreateKnowledgeFromFile(
			opCtx, kbID, path, meta, enableMultimodel, customFileName, channel, nil)
		if err == nil {
			return k, nil
		}
		lastErr = err
		if !uploadRetryable(err) {
			return k, err
		}
		if attempt == uploadAttempts-1 {
			break
		}
		if !waitRetry(ctx, retryWait(err)) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// uploadRetryable reports whether the attempt may be replayed. Duplicates and
// stored-unparsed rows are excluded: both say the server already has the
// bytes, so a retry adds nothing. A 503 (or 429) carrying the enqueue-failed
// domain code (2500) means the row EXISTS and only its parse job is missing;
// replaying it would burn an attempt for nothing.
func uploadRetryable(err error) bool {
	// The duplicate sentinel has no "HTTP error <n>:" prefix (the SDK detects
	// it by body shape), so ClassifyHTTPError alone would call it a network
	// error and retry a definite outcome.
	if errors.Is(err, sdk.ErrDuplicateFile) {
		return false
	}
	var apiErr *sdk.APIError
	if errors.As(err, &apiErr) && apiErr.Code == sdk.ServerErrKnowledgeEnqueueFailed {
		return false
	}
	code := cmdutil.ClassifyHTTPError(err)
	switch code {
	case cmdutil.CodeNetworkError, cmdutil.CodeServerError, cmdutil.CodeServerTimeout:
		return true
	case cmdutil.CodeServerRateLimited:
		// The admission gate refused before storing; the next attempt is
		// admitted once a slot frees. A blind immediate retry could hammer a
		// busy host, so callers relying on automatic retry get exactly one.
		return true
	default:
		return false
	}
}
