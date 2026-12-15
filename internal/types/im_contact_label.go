package types

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// IMContactLabel is an operator-assigned display name for a channel sender
// (see docs/specs/2026-12-14-channel-session-console.md). It is keyed by a
// hash of the platform identity so the raw open_userid never has to be stored
// or returned by the label API, and works even when the WeCom directory lookup
// is not configured or the member is outside the app's visible range.
type IMContactLabel struct {
	ID           string    `json:"id"            gorm:"primaryKey;type:varchar(36)"`
	TenantID     uint64    `json:"tenant_id"     gorm:"not null;uniqueIndex:im_contact_labels_identity"`
	Platform     string    `json:"platform"      gorm:"type:varchar(32);not null;uniqueIndex:im_contact_labels_identity"` //nolint:lll // one-line struct tag
	IdentityHash string    `json:"identity_hash" gorm:"type:varchar(64);not null;uniqueIndex:im_contact_labels_identity"` //nolint:lll // one-line struct tag
	DisplayName  string    `json:"display_name"  gorm:"type:varchar(128);not null"`
	UpdatedBy    string    `json:"updated_by"    gorm:"type:varchar(64);not null;default:''"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// TableName pins the physical table name.
func (IMContactLabel) TableName() string { return "im_contact_labels" }

// IMContactIdentityHash derives the stored key for a platform identity. The
// platform is mixed in so the same string on two platforms cannot collide.
func IMContactIdentityHash(platform, identity string) string {
	sum := sha256.Sum256([]byte(platform + "\x00" + identity))
	return hex.EncodeToString(sum[:])
}
