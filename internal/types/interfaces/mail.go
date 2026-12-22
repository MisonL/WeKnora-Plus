package interfaces

import (
	"context"

	"github.com/hibiken/asynq"
)

// MailMessage is one outbound email request. Vars feed the localized
// template (see internal/infrastructure/mailer.Render); the payload never
// carries credentials or full message bodies.
//
// Templates whose Vars hold bearer values (reset links, invitation links)
// set SealVars on the way in: the mail service encrypts Vars into
// SealedVars before the payload reaches Redis and the worker decrypts it
// before rendering, so the queue and its snapshots never hold a live
// link. SealedVars is an opaque enc:v1: envelope; leave it empty.
type MailMessage struct {
	To         string            `json:"to"`
	Template   string            `json:"template"`
	Locale     string            `json:"locale,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	SealedVars string            `json:"sealed_vars,omitempty"`
	// SealVars requests encryption of Vars at enqueue time. It is never
	// serialized: the wire form carries only the envelope.
	SealVars bool `json:"-"`
	// Test marks an operator-triggered test mail: the mail layer prefixes the
	// subject so the recipient cannot mistake it for a real transactional
	// message. It travels in the task payload because delivery is async.
	Test bool `json:"test,omitempty"`
}

// MailStatus reports the delivery state of this replica. It is in-memory:
// a restart resets it, and multi-replica deployments show per-replica
// counters (documented on the settings page).
type MailStatus struct {
	Enabled       bool   `json:"enabled"`
	Configured    bool   `json:"configured"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	LastFailureAt string `json:"last_failure_at,omitempty"`
	// LastError is the classified failure category (connect/tls/auth/
	// protocol/timeout/config/rate_limited), not the server's raw reply.
	LastError   string `json:"last_error,omitempty"`
	SentTotal   int64  `json:"sent_total"`
	FailedTotal int64  `json:"failed_total"`
}

// MailService renders and delivers outbound email. Business code enqueues
// asynchronously (retries and backoff come from the task queue); the admin
// test endpoint sends synchronously so the operator sees the classified
// error immediately.
type MailService interface {
	// SendTest sends the localized test template to `to`, bypassing the
	// enabled switch and the rate limiter so misconfiguration is
	// diagnosable before mail is turned on.
	SendTest(ctx context.Context, to string) error
	// SendNow renders and delivers synchronously, honouring the enabled
	// switch and the per-domain rate limit.
	SendNow(ctx context.Context, msg MailMessage) error
	// EnqueueAsync schedules an asynchronous delivery. When mail is
	// disabled it is a silent no-op so business flows never fail because
	// of mail configuration.
	EnqueueAsync(ctx context.Context, msg MailMessage) error
	// Configured reports whether a message could actually be delivered
	// right now: the enabled switch is on and the selected transport
	// resolves to a valid configuration. Flows that must fail closed
	// when mail is required check this instead of reading settings fields
	// themselves, so a half-filled or unknown transport counts as
	// unavailable up front rather than failing every delivery later.
	Configured(ctx context.Context) bool
	// Status returns the latest delivery state for the settings page.
	Status() MailStatus
	// HandleSend is the asynq task handler for types.TypeMailSend.
	HandleSend(ctx context.Context, task *asynq.Task) error
}
