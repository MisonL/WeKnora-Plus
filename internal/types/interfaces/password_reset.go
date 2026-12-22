package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// PasswordResetRepository persists single-use password-reset tokens.
type PasswordResetRepository interface {
	// ReplaceForUser atomically retires every outstanding row of the user
	// and inserts the new one, so concurrent requests can never leave two
	// usable links behind.
	ReplaceForUser(ctx context.Context, token *types.PasswordResetToken) error
	// GetByHash returns the row for a token hash; a miss returns
	// repository.ErrPasswordResetTokenNotFound.
	GetByHash(ctx context.Context, tokenHash string) (*types.PasswordResetToken, error)
	// ConsumeIfActive atomically marks the row consumed when it is still
	// unconsumed AND unexpired, and reports whether this caller won the
	// single-use race. The expiry predicate is evaluated inside the
	// UPDATE so a token that expires between the read and the consume
	// cannot slip through.
	ConsumeIfActive(ctx context.Context, id string, at time.Time) (bool, error)
	// DeleteExpired prunes rows past their expiry to keep the table small.
	DeleteExpired(ctx context.Context, before time.Time) error
}

// PasswordResetService is the public forgot/reset-password flow.
type PasswordResetService interface {
	// RequestReset emails a reset link when the address belongs to an
	// account. It returns nil for unknown addresses, a disabled mail
	// channel, and enqueue failures alike, so callers cannot distinguish
	// "no such account" from any other outcome.
	RequestReset(ctx context.Context, email, frontendBaseURL string) error
	// ResetPassword consumes a plaintext token and sets the new password,
	// revoking every existing session of the account.
	ResetPassword(ctx context.Context, token, newPassword string) error
}
