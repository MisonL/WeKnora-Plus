// Package file — oss_metrics.go records data-plane failure metrics for OSS.
//
// Failures used to surface only as wrapped errors: a burst of 403s from
// expired STS credentials or a timeout wave looked identical to any other
// error in the logs, and nobody could count them. Every data-plane call now
// logs one structured line on failure (log-based metric, same convention as
// sts_refresh_total), classified by HTTP status / timeout so operators can
// alert on 403 and timeout rates without a Prometheus exporter.
package file

import (
	"context"
	stderrors "errors"
	"net"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
)

// classifyOSSDataPlaneError extracts (http_status, code) for the metric line.
// http_status is 0 for transport-level failures; code is a stable lowercase
// token ("timeout", "network", "unknown") or the OSS error code.
func classifyOSSDataPlaneError(err error) (status int, code string) {
	var svcErr *oss.ServiceError
	if stderrors.As(err, &svcErr) {
		c := svcErr.Code
		if c == "" {
			c = "service_error"
		}
		return svcErr.StatusCode, c
	}
	if stderrors.Is(err, context.DeadlineExceeded) {
		return 0, "timeout"
	}
	if stderrors.Is(err, context.Canceled) {
		return 0, "canceled"
	}
	var netErr net.Error
	if stderrors.As(err, &netErr) {
		if netErr.Timeout() {
			return 0, "timeout"
		}
		return 0, "network"
	}
	return 0, "unknown"
}

// logOSSDataPlaneFailure writes the metric line for one failed data-plane
// call. Never include the object path: paths carry tenant ids and file names.
func logOSSDataPlaneFailure(ctx context.Context, op string, start time.Time, err error) {
	if err == nil {
		return
	}
	status, code := classifyOSSDataPlaneError(err)
	logger.Warnf(ctx, "metric=oss_data_plane_total op=%s result=failure http_status=%d code=%s latency_ms=%d",
		op, status, code, time.Since(start).Milliseconds())
}
