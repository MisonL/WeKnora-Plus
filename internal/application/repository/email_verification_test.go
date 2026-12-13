// Email verification tokens: same shape as password-reset tokens (hashed,
// single-use, one live token per user) so the two flows share their safety
// properties. Also covers MarkUserVerified, the write that flips the account
// into the verified state.
package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const emailVerificationTestDDL = `
CREATE TABLE IF NOT EXISTS users (
    id VARCHAR(36) PRIMARY KEY,
    email VARCHAR(255) NOT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME,
    deleted_at DATETIME,
    email_verified_at DATETIME
);
CREATE TABLE IF NOT EXISTS email_verification_tokens (
    id VARCHAR(36) PRIMARY KEY,
    user_id VARCHAR(36) NOT NULL,
    token_hash CHAR(64) NOT NULL UNIQUE,
    expires_at DATETIME NOT NULL,
    consumed_at DATETIME NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_email_verification_tokens_user
    ON email_verification_tokens (user_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_email_verification_tokens_active_user
    ON email_verification_tokens (user_id) WHERE consumed_at IS NULL;
`

func setupEmailVerificationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := "file:" + uuid.New().String() + "?mode=memory&cache=shared&_busy_timeout=5000"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.Exec(emailVerificationTestDDL).Error)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func newVerificationTokenRow(userID, hash string, expires time.Time) *types.EmailVerificationToken {
	return &types.EmailVerificationToken{
		ID:        uuid.NewString(),
		UserID:    userID,
		TokenHash: hash,
		ExpiresAt: expires,
		CreatedAt: time.Now(),
	}
}

func TestEmailVerificationReplaceForUserRetiresPreviousToken(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	now := time.Now()

	first := newVerificationTokenRow("u1", "hash-first", now.Add(time.Hour))
	require.NoError(t, repo.ReplaceForUser(ctx, first))
	second := newVerificationTokenRow("u1", "hash-second", now.Add(2*time.Hour))
	require.NoError(t, repo.ReplaceForUser(ctx, second))

	old, err := repo.GetByHash(ctx, "hash-first")
	require.NoError(t, err)
	assert.NotNil(t, old.ConsumedAt, "the superseded token must be retired")

	newRow, err := repo.GetByHash(ctx, "hash-second")
	require.NoError(t, err)
	assert.Nil(t, newRow.ConsumedAt)

	// The unique index leaves room for exactly one live row per user.
	third := newVerificationTokenRow("u1", "hash-third", now.Add(3*time.Hour))
	require.NoError(t, repo.ReplaceForUser(ctx, third), "ReplaceForUser serialises retirement and insert")
}

func TestEmailVerificationConsumeIfActiveSingleUse(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	now := time.Now()

	row := newVerificationTokenRow("u1", "hash-a", now.Add(time.Hour))
	require.NoError(t, repo.ReplaceForUser(ctx, row))

	consumed, err := repo.ConsumeIfActive(ctx, row.ID, now)
	require.NoError(t, err)
	assert.True(t, consumed)

	consumed, err = repo.ConsumeIfActive(ctx, row.ID, now)
	require.NoError(t, err)
	assert.False(t, consumed, "a redeemed token must not be redeemable twice")
}

func TestEmailVerificationConsumeIfActiveRejectsExpired(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	now := time.Now()

	row := newVerificationTokenRow("u1", "hash-exp", now.Add(-time.Minute))
	require.NoError(t, repo.ReplaceForUser(ctx, row))

	consumed, err := repo.ConsumeIfActive(ctx, row.ID, now)
	require.NoError(t, err)
	assert.False(t, consumed, "the expiry predicate must live inside the UPDATE")
}

func TestEmailVerificationGetByHashUnknown(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)

	_, err := repo.GetByHash(context.Background(), "no-such-hash")
	assert.ErrorIs(t, err, ErrEmailVerificationTokenNotFound)
}

func TestEmailVerificationMarkUserVerifiedSetsOnce(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	require.NoError(t, db.Exec(`INSERT INTO users (id, email) VALUES ('u1', 'a@example.com')`).Error)

	first := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	require.NoError(t, repo.MarkUserVerified(ctx, "u1", first))

	var got *time.Time
	require.NoError(t, db.Raw(`SELECT email_verified_at FROM users WHERE id = 'u1'`).Scan(&got).Error)
	require.NotNil(t, got)
	assert.True(t, got.Equal(first))

	// The first verification instant is authoritative; a later call must
	// not rewrite it.
	later := first.Add(time.Hour)
	require.NoError(t, repo.MarkUserVerified(ctx, "u1", later))
	require.NoError(t, db.Raw(`SELECT email_verified_at FROM users WHERE id = 'u1'`).Scan(&got).Error)
	assert.True(t, got.Equal(first), "email_verified_at must not be overwritten")
}

func TestEmailVerificationDeleteExpired(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	now := time.Now()

	require.NoError(t, repo.ReplaceForUser(ctx, newVerificationTokenRow("u1", "hash-old", now.Add(-time.Hour))))
	require.NoError(t, repo.ReplaceForUser(ctx, newVerificationTokenRow("u2", "hash-live", now.Add(time.Hour))))

	require.NoError(t, repo.DeleteExpired(ctx, now))

	var count int64
	require.NoError(t, db.Model(&types.EmailVerificationToken{}).Count(&count).Error)
	assert.Equal(t, int64(1), count, "only the live row survives the prune")
}

// Consume-and-verify is one transaction: the token is spent and the account
// stamped together, so a failure between the writes cannot strand the user.
func TestEmailVerificationConsumeAndMarkVerifiedAtomic(t *testing.T) {
	db := setupEmailVerificationTestDB(t)
	repo := NewEmailVerificationRepository(db)
	ctx := context.Background()
	now := time.Now()

	require.NoError(t, db.Exec(`INSERT INTO users (id, email) VALUES ('u1', 'u1@example.com')`).Error)
	row := newVerificationTokenRow("u1", "hash-atomic", now.Add(time.Hour))
	require.NoError(t, repo.ReplaceForUser(ctx, row))

	consumed, err := repo.ConsumeAndMarkVerified(ctx, row.ID, "u1", now)
	require.NoError(t, err)
	require.True(t, consumed)

	var verified *time.Time
	require.NoError(t, db.Raw(`SELECT email_verified_at FROM users WHERE id = 'u1'`).Scan(&verified).Error)
	require.NotNil(t, verified, "the user must be marked verified in the same call")

	// A second redemption of the same row is rejected and leaves the state
	// untouched (single-use CAS).
	consumed, err = repo.ConsumeAndMarkVerified(ctx, row.ID, "u1", now.Add(time.Minute))
	require.NoError(t, err)
	assert.False(t, consumed)
}
