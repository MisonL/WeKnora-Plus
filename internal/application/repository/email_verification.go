package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// ErrEmailVerificationTokenNotFound is returned when no verification token
// matches the given hash.
var ErrEmailVerificationTokenNotFound = errors.New("email verification token not found")

// emailVerificationRepository implements
// interfaces.EmailVerificationRepository on top of GORM (PostgreSQL and
// SQLite alike).
type emailVerificationRepository struct {
	db *gorm.DB
}

// NewEmailVerificationRepository creates the email-verification repository.
func NewEmailVerificationRepository(db *gorm.DB) interfaces.EmailVerificationRepository {
	return &emailVerificationRepository{db: db}
}

// ReplaceForUser retires the user's outstanding links and inserts the new
// row in one transaction. Two concurrent requests serialize here instead of
// each retiring the other's predecessor and both inserting, which would
// leave two live links.
func (r *emailVerificationRepository) ReplaceForUser(
	ctx context.Context, token *types.EmailVerificationToken,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&types.EmailVerificationToken{}).
			Where("user_id = ? AND consumed_at IS NULL", token.UserID).
			Update("consumed_at", token.CreatedAt).Error; err != nil {
			return err
		}
		return tx.Create(token).Error
	})
}

// GetByHash returns the row for a token hash.
func (r *emailVerificationRepository) GetByHash(
	ctx context.Context, tokenHash string,
) (*types.EmailVerificationToken, error) {
	var token types.EmailVerificationToken
	if err := r.db.WithContext(ctx).Where("token_hash = ?", tokenHash).First(&token).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrEmailVerificationTokenNotFound
		}
		return nil, err
	}
	return &token, nil
}

// ConsumeIfActive flips consumed_at only when the row is still active and
// unexpired; the conditional UPDATE is the compare-and-swap behind
// single-use semantics. The expiry predicate lives in the same statement so
// a link that lapses between the service's read and this write is still
// rejected.
func (r *emailVerificationRepository) ConsumeIfActive(
	ctx context.Context, id string, at time.Time,
) (bool, error) {
	res := r.db.WithContext(ctx).Model(&types.EmailVerificationToken{}).
		Where("id = ? AND consumed_at IS NULL AND expires_at > ?", id, at).
		Update("consumed_at", at)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ConsumeAndMarkVerified redeems the token and stamps the user's verified
// timestamp in a single transaction. Doing the two writes separately left a
// window where a failure stranded the account unverified with its only link
// already consumed.
func (r *emailVerificationRepository) ConsumeAndMarkVerified(
	ctx context.Context, tokenID, userID string, at time.Time,
) (bool, error) {
	consumed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&types.EmailVerificationToken{}).
			Where("id = ? AND consumed_at IS NULL AND expires_at > ?", tokenID, at).
			Update("consumed_at", at)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		// First verification instant wins; a double submit is a quiet no-op
		// on the user row even inside this transaction.
		if err := tx.Model(&types.User{}).
			Where("id = ? AND email_verified_at IS NULL", userID).
			Update("email_verified_at", at).Error; err != nil {
			return err
		}
		consumed = true
		return nil
	})
	return consumed, err
}

// MarkUserVerified stamps users.email_verified_at when it is still unset.
// The first verification instant is authoritative: a duplicate follow-up
// (double click on the link) is a quiet no-op, not an overwrite.
func (r *emailVerificationRepository) MarkUserVerified(
	ctx context.Context, userID string, at time.Time,
) error {
	return r.db.WithContext(ctx).Model(&types.User{}).
		Where("id = ? AND email_verified_at IS NULL", userID).
		Update("email_verified_at", at).Error
}

// DeleteExpired prunes rows past their expiry.
func (r *emailVerificationRepository) DeleteExpired(ctx context.Context, before time.Time) error {
	return r.db.WithContext(ctx).
		Where("expires_at < ?", before).
		Delete(&types.EmailVerificationToken{}).Error
}
