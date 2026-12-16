package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// EmailVerificationRepository is the persistence surface of the email
// ownership verification flow.
type EmailVerificationRepository interface {
	// ReplaceForUser retires the user's outstanding tokens and inserts the
	// new one atomically.
	ReplaceForUser(ctx context.Context, token *types.EmailVerificationToken) error
	// GetByHash returns the row for a token hash.
	GetByHash(ctx context.Context, tokenHash string) (*types.EmailVerificationToken, error)
	// ConsumeIfActive redeems a still-active, unexpired token exactly once.
	ConsumeIfActive(ctx context.Context, id string, at time.Time) (bool, error)
	// ConsumeAndMarkVerified redeems the token and stamps the user's
	// verified timestamp in one transaction: a failure between the two
	// writes cannot leave the account unverified with its link already
	// spent.
	ConsumeAndMarkVerified(ctx context.Context, tokenID, userID string, at time.Time) (bool, error)
	// MarkUserVerified stamps users.email_verified_at when it is still
	// unset; the first verification instant is authoritative.
	MarkUserVerified(ctx context.Context, userID string, at time.Time) error
	// DeleteExpired prunes rows past their expiry.
	DeleteExpired(ctx context.Context, before time.Time) error
}

// EmailVerificationService drives the opt-in email ownership check for
// local password accounts. It activates only when
// auth.require_email_verification is enabled AND the mail channel is
// usable; otherwise every method is a no-op.
type EmailVerificationService interface {
	// Required reports whether the verification gate is active under the
	// current settings.
	Required(ctx context.Context) bool
	// SendForUser emails a fresh verification link to an unverified user.
	// It is a no-op when the gate is inactive or the account is already
	// verified.
	SendForUser(ctx context.Context, user *types.User, frontendBaseURL string) error
	// Verify consumes a plaintext token and marks the owning account
	// verified.
	Verify(ctx context.Context, token string) error
	// ResendForEmail re-issues a verification link for an address. Every
	// exit is silent: unknown addresses and internal failures produce the
	// same nil result, so the endpoint cannot enumerate accounts.
	ResendForEmail(ctx context.Context, email, frontendBaseURL string) error
}
