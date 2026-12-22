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
	// ReplaceChallenge retires any live challenge for the row's (user, device)
	// and stores the new one in one transaction.
	ReplaceChallenge(ctx context.Context, row *types.LoginVerificationChallenge) error
	GetChallenge(ctx context.Context, id string) (*types.LoginVerificationChallenge, error)
	// RetireChallenges burns any challenge still active for the pair.
	RetireChallenges(ctx context.Context, userID, deviceHash string, at time.Time) error
	RecordFailedAttempt(ctx context.Context, id string, at time.Time) error
	// SumAttemptCountSince reports how many code comparisons the account has
	// spent since `since` across every challenge. It is the cross-challenge
	// budget: retiring a challenge must not buy new guesses.
	SumAttemptCountSince(ctx context.Context, userID string, since time.Time) (int64, error)
	// CountChallengesSince bounds how many codes one account can request in
	// the window, so a password holder cannot flood the mailbox or reset the
	// budget by re-signing in.
	CountChallengesSince(ctx context.Context, userID string, since time.Time) (int64, error)
	// DeleteExpiredChallenges opportunistically removes rows no caller can
	// redeem any more.
	DeleteExpiredChallenges(ctx context.Context, at time.Time) error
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
