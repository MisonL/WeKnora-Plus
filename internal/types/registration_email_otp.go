package types

import "time"

const RegistrationEmailOTPMaxAttempts = 5

// RegistrationEmailOTP stores the current registration challenge for an
// address. The address, code salt, and code digest are never returned by an
// API.
type RegistrationEmailOTP struct {
	ID           string      `json:"id" gorm:"type:varchar(36);primaryKey"`
	AddressHash  string      `json:"address_hash" gorm:"type:char(64);uniqueIndex;not null"`
	CodeSalt     string      `json:"code_salt" gorm:"type:char(32);not null"`
	CodeHash     string      `json:"code_hash" gorm:"type:char(64);not null"`
	ExpiresAt    time.Time   `json:"expires_at" gorm:"not null;index"`
	AttemptCount int         `json:"attempt_count" gorm:"not null;default:0"`
	ConsumedAt   *time.Time  `json:"consumed_at"`
	SendTimes    []time.Time `json:"-" gorm:"serializer:json;type:text;not null"`
	CreatedAt    time.Time   `json:"created_at" gorm:"not null"`
}

func (RegistrationEmailOTP) TableName() string {
	return "registration_email_otps"
}
