package types

import "time"

// PasswordResetToken is one self-service password-reset capability. Only
// the SHA-256 hex of the emailed token is stored; the plaintext lives
// exclusively in the mail link. ConsumedAt makes each row single-use, and
// expired rows are pruned opportunistically by the service.
type PasswordResetToken struct {
	// Unique identifier of the row.
	ID string `json:"id"         gorm:"type:varchar(36);primaryKey"`
	// User who requested the reset.
	UserID string `json:"user_id"    gorm:"type:varchar(36);index;not null"`
	// SHA-256 hex of the emailed token.
	TokenHash string `json:"token_hash" gorm:"type:char(64);uniqueIndex;not null"`
	// Moment the link stops working.
	ExpiresAt time.Time `json:"expires_at" gorm:"not null"`
	// Set exactly once when the token is redeemed or superseded.
	ConsumedAt *time.Time `json:"consumed_at"`
	// Creation time of the row.
	CreatedAt time.Time `json:"created_at"`
}
