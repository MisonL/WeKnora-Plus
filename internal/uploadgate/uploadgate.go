// Package uploadgate bounds how many document bodies one process reads at once.
//
// Both entry points that accept a document body — the knowledge upload handler
// and the chat attachment handler — charge this same process-wide budget. The
// budget lived in the handler package before, which is why chat attachments
// were admitted without any reservation and could spill as much to disk as
// fifty knowledge uploads, the pattern that exhausted the system disk on
// 2026-11-13.
//
// Besides the process-wide slot and byte budgets, an upload may be charged
// against a per-tenant and a per-IP cap. Both default to the global
// concurrency, which keeps the gate loose by default: a single workspace can
// still use every slot, exactly as before. Operators tighten them when one
// workspace or one address must not monopolise the disk-bound path.
//
// Here only the HTTP side is admitted: a slot and a byte reservation are held
// while the body is being read, and released when the request returns. The
// parse job the upload leaves behind is budgeted separately, in the service
// package (ReserveUploadWork), because it outlives the request.
package uploadgate

import (
	"log"
	"sync"
	"sync/atomic"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// Subject identifies who an admitted upload belongs to. A zero field is an
// unknown dimension and skips that per-subject cap.
type Subject struct {
	// Tenant is the workspace id; 0 for anonymous entry points.
	Tenant uint64
	// IP is the client address; "" when unknown.
	IP string
}

var (
	inflight      atomic.Int64
	inflightBytes atomic.Int64
	bigInflight   atomic.Int64

	budgetMu sync.Mutex
	// Per-subject in-flight counts. Entries exist only while at least one
	// upload of that subject is in flight, so both maps are bounded by the
	// global slot limit by construction.
	tenantInflight map[uint64]int64
	ipInflight     map[string]int64
)

// ErrUploadBusy is the admission refusal. The retry hint is a couple of
// seconds: a slot is held for one body transfer, so the wait for the next free
// slot is short relative to the retry's own backoff.
var ErrUploadBusy = apperrors.NewTooManyRequestsError(
	"服务器正在处理其他上传，请稍后重试").
	WithDetails("upload admission is full; retry after a short delay").
	WithRetryAfter(3)

// Slot is one admitted upload. Release must be called exactly once per
// admitted upload; it is idempotent, so a caller can defer it and still
// release on an early return.
type Slot struct {
	bytes   int64
	big     bool
	subject Subject
	once    sync.Once
}

// Release returns the slot and its bytes to the budget.
func (s *Slot) Release() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		budgetMu.Lock()
		inflight.Add(-1)
		inflightBytes.Add(-s.bytes)
		if s.big {
			bigInflight.Add(-1)
		}
		if s.subject.Tenant != 0 {
			decrementSubject(tenantInflight, s.subject.Tenant)
		}
		if s.subject.IP != "" {
			decrementSubject(ipInflight, s.subject.IP)
		}
		budgetMu.Unlock()
	})
}

func decrementSubject[T comparable](counts map[T]int64, key T) {
	if counts == nil {
		return
	}
	if remaining := counts[key] - 1; remaining > 0 {
		counts[key] = remaining
	} else {
		delete(counts, key)
	}
}

// Acquire takes a slot for a body of the declared size without charging a
// per-subject cap. Kept for callers that have no subject; the HTTP entry
// points use AcquireFor.
func Acquire(declaredBytes int64) (*Slot, error) {
	return AcquireFor(Subject{}, declaredBytes)
}

// AcquireFor takes a slot for a body of the declared size, charging the
// tenant and address caps when the subject carries them.
//
// The check and the accounting happen under one lock: two admissions that each
// fit on their own can still exceed the byte budget together, and reading the
// totals outside the lock is how that slips through.
func AcquireFor(subject Subject, declaredBytes int64) (*Slot, error) {
	if declaredBytes < 0 {
		declaredBytes = 0
	}
	maxInflight := int64(secutils.GetUploadMaxConcurrency())
	perTenant := secutils.GetUploadMaxInflightPerTenant()
	perIP := secutils.GetUploadMaxInflightPerIP()
	big := declaredBytes >= secutils.GetUploadBigBytes()

	budgetMu.Lock()
	defer budgetMu.Unlock()
	in, bytes, bigIn := inflight.Load(), inflightBytes.Load(), bigInflight.Load()
	if in >= maxInflight ||
		bytes+declaredBytes > secutils.GetUploadMaxInFlightBytes() ||
		(big && bigIn >= 1) {
		log.Printf("[upload] refused by admission: inflight=%d/%d bytes=%d+%d big=%d",
			in, maxInflight, bytes, declaredBytes, bigIn)
		return nil, ErrUploadBusy
	}
	if subject.Tenant != 0 && tenantInflight[subject.Tenant] >= perTenant {
		log.Printf("[upload] refused by admission: workspace %d holds %d/%d slots",
			subject.Tenant, tenantInflight[subject.Tenant], perTenant)
		return nil, ErrUploadBusy
	}
	if subject.IP != "" && ipInflight[subject.IP] >= perIP {
		log.Printf("[upload] refused by admission: client address holds %d/%d slots",
			ipInflight[subject.IP], perIP)
		return nil, ErrUploadBusy
	}

	inflight.Add(1)
	inflightBytes.Add(declaredBytes)
	if big {
		bigInflight.Add(1)
	}
	if subject.Tenant != 0 {
		if tenantInflight == nil {
			tenantInflight = make(map[uint64]int64)
		}
		tenantInflight[subject.Tenant]++
	}
	if subject.IP != "" {
		if ipInflight == nil {
			ipInflight = make(map[string]int64)
		}
		ipInflight[subject.IP]++
	}
	return &Slot{bytes: declaredBytes, big: big, subject: subject}, nil
}

// Reset clears every counter. Tests use it; production never calls it.
func Reset() {
	budgetMu.Lock()
	defer budgetMu.Unlock()
	inflight.Store(0)
	inflightBytes.Store(0)
	bigInflight.Store(0)
	tenantInflight = nil
	ipInflight = nil
}

// Inflight reports the number of admitted uploads.
func Inflight() int64 { return inflight.Load() }

// InflightBytes reports the declared bytes of admitted uploads.
func InflightBytes() int64 { return inflightBytes.Load() }

// BigInflight reports the number of admitted big uploads.
func BigInflight() int64 { return bigInflight.Load() }

// TenantInflight reports the in-flight uploads charged to one workspace.
func TenantInflight(tenant uint64) int64 {
	budgetMu.Lock()
	defer budgetMu.Unlock()
	return tenantInflight[tenant]
}

// IPInflight reports the in-flight uploads charged to one client address.
func IPInflight(ip string) int64 {
	budgetMu.Lock()
	defer budgetMu.Unlock()
	return ipInflight[ip]
}
