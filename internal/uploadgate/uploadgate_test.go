package uploadgate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func withBudget(t *testing.T, concurrency int, bigBytes, maxBytes int64) {
	t.Helper()
	t.Setenv("UPLOAD_MAX_CONCURRENCY", itoa(concurrency))
	t.Setenv("UPLOAD_BIG_BYTES", itoa64(bigBytes))
	t.Setenv("UPLOAD_MAX_INFLIGHT_BYTES", itoa64(maxBytes))
	Reset()
	t.Cleanup(Reset)
}

func itoa(n int) string { return itoa64(int64(n)) }
func itoa64(n int64) string {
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

// The budget is process-wide: whatever entry point holds a slot, the next
// admission sees it. A per-caller gate would let chat attachments bypass the
// knowledge upload limit entirely.
func TestBudgetIsSharedAcrossEntryPoints(t *testing.T) {
	withBudget(t, 1, 1<<30, 1<<30)

	held, err := Acquire(1)
	require.NoError(t, err)

	_, err = Acquire(1)
	require.ErrorIs(t, err, ErrUploadBusy)

	held.Release()
	next, err := Acquire(1)
	require.NoError(t, err, "the released slot must be reusable")
	next.Release()
}

// The byte budget is what keeps two admitted slots from both being
// maximum-size bodies: each fits alone, together they exceed the cap.
func TestAcquireRefusesWhenDeclaredBytesExceedTheBudget(t *testing.T) {
	withBudget(t, 4, 1<<30, 100)

	first, err := Acquire(60)
	require.NoError(t, err)

	_, err = Acquire(60)
	require.ErrorIs(t, err, ErrUploadBusy)

	first.Release()
	second, err := Acquire(60)
	require.NoError(t, err, "the released bytes must be reusable")
	second.Release()
}

// Only one big upload at a time, even when the concurrency budget allows more.
func TestAcquireAllowsOneBigUpload(t *testing.T) {
	withBudget(t, 4, 32, 1<<30)

	big, err := Acquire(32)
	require.NoError(t, err)

	_, err = Acquire(32)
	require.ErrorIs(t, err, ErrUploadBusy)

	small, err := Acquire(1)
	require.NoError(t, err, "a small upload is not blocked by a running big one")

	small.Release()
	big.Release()
	again, err := Acquire(40)
	require.NoError(t, err)
	again.Release()
}

// A deferred release plus an early-return release must not double-subtract: a
// negative counter would silently disable the cap.
func TestReleaseIsIdempotent(t *testing.T) {
	withBudget(t, 2, 1<<30, 1<<30)

	slot, err := Acquire(10)
	require.NoError(t, err)
	slot.Release()
	slot.Release()

	require.Equal(t, int64(0), Inflight())
	require.Equal(t, int64(0), InflightBytes())
}

func TestAcquireForChargesAndReleasesSubjectCaps(t *testing.T) {
	withBudget(t, 2, 1<<30, 1<<30)
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_TENANT", "")
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_IP", "")

	slot, err := AcquireFor(Subject{Tenant: 7, IP: "10.0.0.1"}, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), TenantInflight(7))
	require.Equal(t, int64(1), IPInflight("10.0.0.1"))

	slot.Release()
	require.Equal(t, int64(0), TenantInflight(7))
	require.Equal(t, int64(0), IPInflight("10.0.0.1"))
}

// The loose default: with the knobs unset, one subject may hold every global
// slot, so the per-subject caps never bind below the global gate.
func TestSubjectCapsDefaultToTheGlobalConcurrency(t *testing.T) {
	withBudget(t, 3, 1<<30, 1<<30)
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_TENANT", "")
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_IP", "")

	var held []*Slot
	for i := 0; i < 3; i++ {
		slot, err := AcquireFor(Subject{Tenant: 7, IP: "10.0.0.1"}, 1)
		require.NoError(t, err, "slot %d must be admitted under the loose defaults", i)
		held = append(held, slot)
	}
	_, err := AcquireFor(Subject{Tenant: 7, IP: "10.0.0.1"}, 1)
	require.ErrorIs(t, err, ErrUploadBusy, "the global gate still bounds the subject")

	for _, slot := range held {
		slot.Release()
	}
}

// A tightened per-tenant cap refuses the second slot of one workspace while
// leaving other workspaces untouched.
func TestPerTenantCapBindsWhenTightened(t *testing.T) {
	withBudget(t, 4, 1<<30, 1<<30)
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_TENANT", "1")
	t.Setenv("UPLOAD_MAX_INFLIGHT_PER_IP", "")

	first, err := AcquireFor(Subject{Tenant: 7, IP: "10.0.0.1"}, 1)
	require.NoError(t, err)
	_, err = AcquireFor(Subject{Tenant: 7, IP: "10.0.0.2"}, 1)
	require.ErrorIs(t, err, ErrUploadBusy)

	other, err := AcquireFor(Subject{Tenant: 8, IP: "10.0.0.2"}, 1)
	require.NoError(t, err)

	first.Release()
	other.Release()
	again, err := AcquireFor(Subject{Tenant: 7, IP: "10.0.0.2"}, 1)
	require.NoError(t, err)
	again.Release()
}
