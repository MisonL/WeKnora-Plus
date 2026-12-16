package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/uploadgate"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func withUploadLimits(t *testing.T, concurrency int, bigBytes, maxBytes int64) {
	t.Helper()
	t.Setenv(UploadMaxConcurrencyEnv, itoaInt(concurrency))
	t.Setenv(UploadBigBytesEnv, itoaInt64(bigBytes))
	t.Setenv(UploadMaxInFlightBytesEnv, itoaInt64(maxBytes))
	// Follow the global concurrency (the loose default) unless a test
	// overrides the per-subject knobs.
	t.Setenv(secutils.EnvUploadMaxInflightPerTenant, "")
	t.Setenv(secutils.EnvUploadMaxInflightPerIP, "")
	resetUploadAdmission()
	t.Cleanup(resetUploadAdmission)
}

func itoaInt(n int) string { return itoaInt64(int64(n)) }
func itoaInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// admissionCtx builds a request context carrying the tenant and client
// address the per-subject caps charge.
func admissionCtx(tenant uint64, ip string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "/upload", nil)
	if tenant != 0 {
		req = req.WithContext(context.WithValue(req.Context(), types.TenantIDContextKey, tenant))
	}
	if ip != "" {
		req.RemoteAddr = ip + ":1234"
	}
	c.Request = req
	return c
}

// The byte budget is what keeps two admitted slots from both being
// maximum-size bodies: each fits alone, together they exceed the cap.
func TestAdmitUploadRefusesWhenDeclaredBytesExceedTheBudget(t *testing.T) {
	withUploadLimits(t, 4, 1<<30, 100)
	ctx := admissionCtx(7, "10.0.0.1")

	first, err := admitUpload(ctx, 60)
	require.NoError(t, err)

	_, err = admitUpload(ctx, 60)
	require.ErrorIs(t, err, errUploadBusy)

	first.release()
	second, err := admitUpload(ctx, 60)
	require.NoError(t, err, "the released bytes must be reusable")
	second.release()
}

// Only one big upload at a time, even when the concurrency budget allows more
// and the bytes would fit.
func TestAdmitUploadAllowsOneBigUpload(t *testing.T) {
	withUploadLimits(t, 4, 32, 1<<30)
	ctx := admissionCtx(7, "10.0.0.1")

	big, err := admitUpload(ctx, 32)
	require.NoError(t, err)

	_, err = admitUpload(ctx, 32)
	require.ErrorIs(t, err, errUploadBusy)

	small, err := admitUpload(ctx, 1)
	require.NoError(t, err, "a small upload is not blocked by a running big one")

	small.release()
	big.release()
	again, err := admitUpload(ctx, 40)
	require.NoError(t, err)
	again.release()
}

// The slot count itself is a ceiling.
func TestAdmitUploadRefusesBeyondTheSlotCount(t *testing.T) {
	withUploadLimits(t, 2, 1<<30, 1<<30)

	a, err := admitUpload(admissionCtx(7, "10.0.0.1"), 1)
	require.NoError(t, err)
	b, err := admitUpload(admissionCtx(8, "10.0.0.2"), 1)
	require.NoError(t, err)
	_, err = admitUpload(admissionCtx(9, "10.0.0.3"), 1)
	require.ErrorIs(t, err, errUploadBusy)

	a.release()
	c, err := admitUpload(admissionCtx(9, "10.0.0.3"), 1)
	require.NoError(t, err)
	b.release()
	c.release()

	require.Equal(t, int64(0), uploadgate.Inflight())
	require.Equal(t, int64(0), uploadgate.InflightBytes())
	require.Equal(t, int64(0), uploadgate.BigInflight())
}

// The default per-tenant and per-IP caps follow the global concurrency, so
// distinct workspaces and addresses keep sharing slots exactly as before the
// knobs existed: the loose default must not introduce new refusals.
func TestAdmitUploadSubjectCapsAreLooseByDefault(t *testing.T) {
	withUploadLimits(t, 2, 1<<30, 1<<30)

	first, err := admitUpload(admissionCtx(7, "10.0.0.1"), 1)
	require.NoError(t, err)
	second, err := admitUpload(admissionCtx(8, "10.0.0.1"), 1)
	require.NoError(t, err, "another workspace must still get a slot from the same address")
	first.release()
	second.release()
}

// A tightened per-tenant cap bounds one workspace without touching others.
func TestAdmitUploadPerTenantCapBindsWhenTightened(t *testing.T) {
	withUploadLimits(t, 4, 1<<30, 1<<30)
	t.Setenv(secutils.EnvUploadMaxInflightPerTenant, "1")

	first, err := admitUpload(admissionCtx(7, "10.0.0.1"), 1)
	require.NoError(t, err)
	_, err = admitUpload(admissionCtx(7, "10.0.0.2"), 1)
	require.ErrorIs(t, err, errUploadBusy, "the second upload of the same workspace must be refused")

	other, err := admitUpload(admissionCtx(8, "10.0.0.3"), 1)
	require.NoError(t, err, "another workspace must not pay for the first one's cap")

	first.release()
	other.release()
	retry, err := admitUpload(admissionCtx(7, "10.0.0.2"), 1)
	require.NoError(t, err, "releasing the slot must re-open the workspace cap")
	retry.release()
}

// A tightened per-IP cap bounds one address without touching other addresses.
func TestAdmitUploadPerIPCapBindsWhenTightened(t *testing.T) {
	withUploadLimits(t, 4, 1<<30, 1<<30)
	t.Setenv(secutils.EnvUploadMaxInflightPerIP, "1")

	first, err := admitUpload(admissionCtx(7, "10.0.0.1"), 1)
	require.NoError(t, err)
	_, err = admitUpload(admissionCtx(8, "10.0.0.1"), 1)
	require.ErrorIs(t, err, errUploadBusy, "the same address must not hold two slots")

	other, err := admitUpload(admissionCtx(9, "10.0.0.2"), 1)
	require.NoError(t, err, "another address must not pay for the first one's cap")

	first.release()
	other.release()
	retry, err := admitUpload(admissionCtx(8, "10.0.0.1"), 1)
	require.NoError(t, err)
	retry.release()
}

// A deferred release plus an early-return release must not double-subtract: a
// negative counter would silently disable the cap.
func TestUploadSlotReleaseIsIdempotent(t *testing.T) {
	withUploadLimits(t, 2, 1<<30, 1<<30)

	slot, err := admitUpload(admissionCtx(7, "10.0.0.1"), 10)
	require.NoError(t, err)
	slot.release()
	slot.release()

	require.Equal(t, int64(0), uploadgate.Inflight())
	require.Equal(t, int64(0), uploadgate.InflightBytes())
	require.Equal(t, int64(0), uploadgate.TenantInflight(7))
	require.Equal(t, int64(0), uploadgate.IPInflight("10.0.0.1"))
}

// The admission decision is made before the body is read, so it can only use
// Content-Length; a missing or oversized length has to resolve to the cap (the
// conservative side), never to zero.
func TestUploadDeclaredBytesFallsBackToTheCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	makeCtx := func(contentLength int64) *gin.Context {
		c, _ := gin.CreateTestContext(nil)
		req := httptest.NewRequest(http.MethodPost, "/upload", nil)
		// A negative ContentLength is how net/http marks "unknown" for a
		// chunked body; 0 is a genuinely empty one.
		req.ContentLength = contentLength
		c.Request = req
		return c
	}

	const capBytes = int64(50 << 20)
	require.Equal(t, int64(1024), uploadDeclaredBytes(makeCtx(1024+uploadEnvelopeSlack), capBytes))
	require.Equal(t, capBytes, uploadDeclaredBytes(makeCtx(-1), capBytes), "no length means unknown")
	require.Equal(t, capBytes, uploadDeclaredBytes(makeCtx(0), capBytes), "no length means unknown")
	require.Equal(t, capBytes, uploadDeclaredBytes(makeCtx(capBytes*2), capBytes), "a longer body cannot cost more than the cap")
	// A file at exactly the cap is a legal maximum-size upload, not a bigger one.
	require.Equal(t, capBytes, uploadDeclaredBytes(makeCtx(capBytes+uploadEnvelopeSlack), capBytes))
}
