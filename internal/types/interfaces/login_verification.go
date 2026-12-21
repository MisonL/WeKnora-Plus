package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// LoginVerificationRepository persists trusted devices and the active
// new-device challenge per (user, device).
type LoginVerificationRepository interface {
	IsTrustedDevice(ctx context.Context, userID, deviceHash string) (bool, error)
	TouchTrustedDevice(ctx context.Context, userID, deviceHash string, at time.Time) error
	TrustDevice(ctx context.Context, userID, deviceHash string, at time.Time) error
	CreateChallenge(ctx context.Context, row *types.LoginVerificationChallenge) error
	GetChallenge(ctx context.Context, id string) (*types.LoginVerificationChallenge, error)
	// RetireChallenges burns any challenge still active for the pair.
	RetireChallenges(ctx context.Context, userID, deviceHash string, at time.Time) error
	RecordFailedAttempt(ctx context.Context, id string, at time.Time) error
	// ConsumeChallenge burns the challenge when the code matched; false when
	// another request already consumed or burned it.
	ConsumeChallenge(ctx context.Context, id, deviceHash string, at time.Time) (bool, error)
}

// LoginVerificationService runs the new-device secondary verification used
// by the password login path.
type LoginVerificationService interface {
	PrepareChallenge(ctx context.Context, userID, email, deviceHash string) (challengeID string, required bool, err error)
	VerifyChallenge(ctx context.Context, challengeID, code, deviceHash string) (userID string, err error)
}
