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
	RecordFailedAttempt(ctx context.Context, id string, at time.Time) error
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
