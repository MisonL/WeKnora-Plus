// Tests for the OSS data-plane failure metric and the storage-backend
// alias promote warning (todo #19):
//   - OSS 403s and timeouts used to surface only as opaque wrapped
//     errors with no metric line; operators had no way to count them.
//   - The startup alias promote discarded its Update error, so a
//     failing promote was invisible.
package file

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
)

func TestClassifyOSSDataPlaneError(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "service error 403",
			err:        fmt.Errorf("wrap: %w", &oss.ServiceError{StatusCode: 403, Code: "AccessDenied"}),
			wantStatus: 403,
			wantCode:   "AccessDenied",
		},
		{
			name:       "service error 404",
			err:        &oss.ServiceError{StatusCode: 404, Code: "NoSuchKey"},
			wantStatus: 404,
			wantCode:   "NoSuchKey",
		},
		{
			name:       "deadline exceeded",
			err:        fmt.Errorf("wrap: %w", context.DeadlineExceeded),
			wantStatus: 0,
			wantCode:   "timeout",
		},
		{
			name:       "generic error",
			err:        stderrors.New("connection reset"),
			wantStatus: 0,
			wantCode:   "unknown",
		},
	}
	for _, tc := range cases {
		status, code := classifyOSSDataPlaneError(tc.err)
		if status != tc.wantStatus || code != tc.wantCode {
			t.Errorf("%s: got (%d, %q), want (%d, %q)",
				tc.name, status, code, tc.wantStatus, tc.wantCode)
		}
	}
}

func TestLogOSSDataPlaneFailureEmitsMetric(t *testing.T) {
	var buf bytes.Buffer
	logger.SetOutput(&buf)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })

	logOSSDataPlaneFailure(context.Background(), "get_object", time.Now(),
		fmt.Errorf("wrap: %w", &oss.ServiceError{StatusCode: 403, Code: "AccessDenied"}))

	out := buf.String()
	for _, want := range []string{
		"metric=oss_data_plane_total",
		"op=get_object",
		"result=failure",
		"http_status=403",
		"code=AccessDenied",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("metric line missing %q:\n%s", want, out)
		}
	}
}
