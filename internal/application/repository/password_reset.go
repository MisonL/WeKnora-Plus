package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// ErrPasswordResetTokenNotFound is returned when no reset token matches
// the given hash.
var ErrPasswordResetTokenNotFound = errors.New("password reset token not found")

// passwordResetRepository implements interfaces.PasswordResetRepository on
// top of GORM (PostgreSQL and SQLite alike).
type passwordResetRepository struct {
	db *gorm.DB
}

// NewPasswordResetRepository creates the password-reset repository.
func NewPasswordResetRepository(db *gorm.DB) interfaces.PasswordResetRepository {
	return &passwordResetRepository{db: db}
}

// ReplaceForUser retires the user's outstanding links and inserts the new
// row in one transaction. Two concurrent requests serialize here instead
// of each retiring the other's predecessor and both inserting, which would
// leave two live links.
func (r *passwordResetRepository) ReplaceForUser(
	ctx context.Context, token *types.PasswordResetToken,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&types.PasswordResetToken{}).
			Where("user_id = ? AND consumed_at IS NULL", token.UserID).
			Update("consumed_at", token.CreatedAt).Error; err != nil {
			return err
		}
		return tx.Create(token).Error
	})
}

// GetByHash returns the row for a token hash.
func (r *passwordResetRepository) GetByHash(
	ctx context.Context, tokenHash string,
) (*types.PasswordResetToken, error) {
	var token types.PasswordResetToken
	if err := r.db.WithContext(ctx).Where("token_hash = ?", tokenHash).First(&token).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPasswordResetTokenNotFound
		}
		return nil, err
	}
	return &token, nil
}

// ConsumeIfActive flips consumed_at only when the row is still active and
// unexpired; the conditional UPDATE is the compare-and-swap behind
// single-use semantics, so two concurrent submits redeem exactly one. The
// expiry predicate lives in the same statement so a link that lapses
// between the service's read and this write is still rejected.
func (r *passwordResetRepository) ConsumeIfActive(
	ctx context.Context, id string, at time.Time,
) (bool, error) {
	res := r.db.WithContext(ctx).Model(&types.PasswordResetToken{}).
		Where("id = ? AND consumed_at IS NULL AND expires_at > ?", id, at).
		Update("consumed_at", at)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// DeleteExpired prunes rows past their expiry.
func (r *passwordResetRepository) DeleteExpired(ctx context.Context, before time.Time) error {
	return r.db.WithContext(ctx).
		Where("expires_at < ?", before).
		Delete(&types.PasswordResetToken{}).Error
}
