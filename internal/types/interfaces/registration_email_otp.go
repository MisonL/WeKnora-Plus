package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// RegistrationEmailOTPRepository persists one active challenge per address.
type RegistrationEmailOTPRepository interface {
	IssueForAddress(ctx context.Context, row *types.RegistrationEmailOTP) (bool, error)
	GetByAddressHash(ctx context.Context, addressHash string) (*types.RegistrationEmailOTP, error)
	// VerifyAttempt compares the submitted code against the address's active
	// challenge and records a failed attempt in the same transaction, under
	// the challenge row lock, so concurrent requests cannot each pass the
	// attempt-budget check on a stale counter. It returns the challenge ID
	// only when verify accepts the code.
	VerifyAttempt(ctx context.Context, addressHash string, at time.Time, verify func(salt, codeHash string) bool) (string, bool, error)
	RetireIfActive(ctx context.Context, id string, at time.Time) error
	DeleteExpired(ctx context.Context, before time.Time) error
}

// RegistrationEmailOTPService issues and verifies one-time codes for the two
// public local-password registration paths.
type RegistrationEmailOTPService interface {
	SendCode(ctx context.Context, email, locale string) error
	PrepareRegistration(ctx context.Context, email, code string) (string, error)
	PurgeExpired(ctx context.Context, before time.Time) error
}
