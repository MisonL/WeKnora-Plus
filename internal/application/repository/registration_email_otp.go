package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrRegistrationEmailOTPNotFound = errors.New("registration email OTP not found")

type registrationEmailOTPRepository struct {
	db *gorm.DB
}

func NewRegistrationEmailOTPRepository(db *gorm.DB) interfaces.RegistrationEmailOTPRepository {
	return &registrationEmailOTPRepository{db: db}
}

// IssueForAddress locks the address row before checking the persisted rolling
// window. The initial insert also acquires SQLite's write lock before reading.
func (r *registrationEmailOTPRepository) IssueForAddress(
	ctx context.Context, row *types.RegistrationEmailOTP,
) (bool, error) {
	issued := false
	row.SendTimes = []time.Time{}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "address_hash"}}, DoNothing: true,
		}).Create(row).Error; err != nil {
			return err
		}
		var previous types.RegistrationEmailOTP
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("address_hash = ?", row.AddressHash).Take(&previous).Error; err != nil {
			return err
		}
		now := row.CreatedAt
		active := make([]time.Time, 0, 5)
		for _, sent := range previous.SendTimes {
			if sent.After(now.Add(-time.Hour)) {
				active = append(active, sent)
			}
		}
		if len(active) >= 5 || (len(active) > 0 && now.Sub(active[len(active)-1]) < time.Minute) {
			return nil
		}
		row.SendTimes = append(active, now)
		if err := tx.Model(&types.RegistrationEmailOTP{}).
			Where("address_hash = ?", row.AddressHash).Select("id", "code_salt", "code_hash",
			"expires_at", "attempt_count", "consumed_at", "created_at", "send_times").Updates(row).Error; err != nil {
			return err
		}
		issued = true
		return nil
	})
	return issued, err
}

func (r *registrationEmailOTPRepository) GetByAddressHash(
	ctx context.Context, addressHash string,
) (*types.RegistrationEmailOTP, error) {
	var row types.RegistrationEmailOTP
	err := r.db.WithContext(ctx).Where("address_hash = ?", addressHash).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrRegistrationEmailOTPNotFound
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// VerifyAttempt compares the candidate code against the address's active
// challenge and records a failed attempt in the same transaction, under the
// challenge row lock (SELECT ... FOR UPDATE). The read, the budget decision
// and the increment are therefore one atomic step: concurrent requests cannot
// each pass the attempt-budget check on a stale counter. The challenge ID is
// returned only when verify accepts the code.
func (r *registrationEmailOTPRepository) VerifyAttempt(
	ctx context.Context, addressHash string, at time.Time,
	verify func(salt, codeHash string) bool,
) (string, bool, error) {
	challengeID := ""
	verified := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row types.RegistrationEmailOTP
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("address_hash = ?", addressHash).Take(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.ConsumedAt != nil || !at.Before(row.ExpiresAt) ||
			row.AttemptCount >= types.RegistrationEmailOTPMaxAttempts {
			return nil
		}
		if !verify(row.CodeSalt, row.CodeHash) {
			// The counter is incremented with the read value as an optimistic
			// guard so a backend without real row locks (SQLite) still lets
			// exactly one writer advance it.
			return tx.Model(&types.RegistrationEmailOTP{}).
				Where("id = ? AND consumed_at IS NULL AND attempt_count = ?", row.ID, row.AttemptCount).
				Updates(map[string]interface{}{
					"attempt_count": gorm.Expr("attempt_count + 1"),
					"consumed_at":   gorm.Expr("CASE WHEN attempt_count + 1 >= ? THEN ? ELSE consumed_at END", types.RegistrationEmailOTPMaxAttempts, at),
				}).Error
		}
		verified = true
		challengeID = row.ID
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return challengeID, verified, nil
}

func (r *registrationEmailOTPRepository) RetireIfActive(
	ctx context.Context, id string, at time.Time,
) error {
	return r.db.WithContext(ctx).Model(&types.RegistrationEmailOTP{}).
		Where("id = ? AND consumed_at IS NULL", id).
		Update("consumed_at", at).Error
}

func (r *registrationEmailOTPRepository) DeleteExpired(ctx context.Context, before time.Time) error {
	return r.db.WithContext(ctx).Where("expires_at <= ? AND created_at <= ?", before, before.Add(-time.Hour)).
		Delete(&types.RegistrationEmailOTP{}).Error
}
