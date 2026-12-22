package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrLoginVerificationChallengeNotFound = errors.New("login verification challenge not found")

type loginVerificationRepository struct {
	db *gorm.DB
}

func NewLoginVerificationRepository(db *gorm.DB) interfaces.LoginVerificationRepository {
	return &loginVerificationRepository{db: db}
}

func (r *loginVerificationRepository) IsTrustedDevice(
	ctx context.Context, userID, deviceHash string,
) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.TrustedLoginDevice{}).
		Where("user_id = ? AND device_hash = ?", userID, deviceHash).Count(&count).Error
	return count > 0, err
}

func (r *loginVerificationRepository) TouchTrustedDevice(
	ctx context.Context, userID, deviceHash string, at time.Time,
) error {
	return r.db.WithContext(ctx).Model(&types.TrustedLoginDevice{}).
		Where("user_id = ? AND device_hash = ?", userID, deviceHash).
		Update("last_seen_at", at).Error
}

func (r *loginVerificationRepository) TrustDevice(
	ctx context.Context, userID, deviceHash string, at time.Time,
) error {
	row := &types.TrustedLoginDevice{
		ID:          uuid.NewString(),
		UserID:      userID,
		DeviceHash:  deviceHash,
		FirstSeenAt: at,
		LastSeenAt:  at,
	}
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}, {Name: "device_hash"}},
		DoNothing: true,
	}).Create(row).Error
}

func (r *loginVerificationRepository) ReplaceChallenge(
	ctx context.Context, row *types.LoginVerificationChallenge,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&types.LoginVerificationChallenge{}).
			Where("user_id = ? AND device_hash = ? AND consumed_at IS NULL", row.UserID, row.DeviceHash).
			Update("consumed_at", row.CreatedAt).Error; err != nil {
			return err
		}
		return tx.Create(row).Error
	})
}

func (r *loginVerificationRepository) GetChallenge(
	ctx context.Context, id string,
) (*types.LoginVerificationChallenge, error) {
	var row types.LoginVerificationChallenge
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrLoginVerificationChallengeNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *loginVerificationRepository) RetireChallenges(
	ctx context.Context, userID, deviceHash string, at time.Time,
) error {
	return r.db.WithContext(ctx).Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND device_hash = ? AND consumed_at IS NULL", userID, deviceHash).
		Update("consumed_at", at).Error
}

func (r *loginVerificationRepository) SumAttemptCountSince(
	ctx context.Context, userID string, since time.Time,
) (int64, error) {
	var total int64
	err := r.db.WithContext(ctx).Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND created_at >= ?", userID, since).
		Select("COALESCE(SUM(attempt_count), 0)").Scan(&total).Error
	return total, err
}

func (r *loginVerificationRepository) CountChallengesSince(
	ctx context.Context, userID string, since time.Time,
) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND created_at >= ?", userID, since).Count(&count).Error
	return count, err
}

func (r *loginVerificationRepository) DeleteExpiredChallenges(
	ctx context.Context, at time.Time,
) error {
	return r.db.WithContext(ctx).
		Where("expires_at < ?", at).
		Delete(&types.LoginVerificationChallenge{}).Error
}

func (r *loginVerificationRepository) RecordFailedAttempt(
	ctx context.Context, id string, at time.Time,
) error {
	return r.db.WithContext(ctx).Model(&types.LoginVerificationChallenge{}).
		Where("id = ? AND consumed_at IS NULL AND expires_at > ? AND attempt_count < ?",
			id, at, types.LoginVerificationMaxAttempts).
		Updates(map[string]interface{}{
			"attempt_count": gorm.Expr("attempt_count + 1"),
			"consumed_at": gorm.Expr("CASE WHEN attempt_count + 1 >= ? THEN ? ELSE consumed_at END",
				types.LoginVerificationMaxAttempts, at),
		}).Error
}

// ConsumeChallenge burns the challenge when the code matched. The device hash
// must match the one the challenge was issued for, so a code cannot be
// replayed from another device.
func (r *loginVerificationRepository) ConsumeChallenge(
	ctx context.Context, id, deviceHash string, at time.Time,
) (bool, error) {
	result := r.db.WithContext(ctx).Model(&types.LoginVerificationChallenge{}).
		Where("id = ? AND device_hash = ? AND consumed_at IS NULL AND expires_at > ? AND attempt_count < ?",
			id, deviceHash, at, types.LoginVerificationMaxAttempts).
		Update("consumed_at", at)
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}
