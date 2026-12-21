package types

import "time"

// LoginVerificationMaxAttempts bounds how many codes one challenge accepts
// before it is burned.
const LoginVerificationMaxAttempts = 5

// TrustedLoginDevice records a device the account has proven control of by
// passing the new-device verification code. Only the digest of the device
// cookie is stored.
type TrustedLoginDevice struct {
	ID          string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	UserID      string    `json:"user_id" gorm:"type:varchar(36);not null;uniqueIndex:idx_trusted_login_devices_user_device,priority:1"`
	DeviceHash  string    `json:"device_hash" gorm:"type:char(64);not null;uniqueIndex:idx_trusted_login_devices_user_device,priority:2"`
	FirstSeenAt time.Time `json:"first_seen_at" gorm:"not null"`
	LastSeenAt  time.Time `json:"last_seen_at" gorm:"not null"`
}

func (TrustedLoginDevice) TableName() string { return "trusted_login_devices" }

// LoginVerificationChallenge binds one code to a (user, device) pair. A new
// sign-in from the same device replaces the previous row.
type LoginVerificationChallenge struct {
	ID           string     `json:"id" gorm:"type:varchar(36);primaryKey"`
	UserID       string     `json:"user_id" gorm:"type:varchar(36);not null;index"`
	DeviceHash   string     `json:"device_hash" gorm:"type:char(64);not null"`
	CodeSalt     string     `json:"code_salt" gorm:"type:char(32);not null"`
	CodeHash     string     `json:"code_hash" gorm:"type:char(64);not null"`
	ExpiresAt    time.Time  `json:"expires_at" gorm:"not null;index"`
	AttemptCount int        `json:"attempt_count" gorm:"not null;default:0"`
	ConsumedAt   *time.Time `json:"consumed_at"`
	CreatedAt    time.Time  `json:"created_at" gorm:"not null"`
}

func (LoginVerificationChallenge) TableName() string { return "login_verification_challenges" }
