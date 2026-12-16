package repository

// Revoking a token must not write back the other columns of the snapshot it was
// loaded from. The reuse flag can be set by another request in between, and a
// full-row Save would erase it -- which is exactly the flag the rotation that
// won the race re-checks after minting its replacement pair.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestUpdateTokenKeepsConcurrentReuseMark(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:auth-token-update?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.AuthToken{}))

	token := &types.AuthToken{
		ID: "tok-1", UserID: "user-1", Token: "value", TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, db.Create(token).Error)
	repo := NewAuthTokenRepository(db)
	ctx := context.Background()

	// This request loaded the row before the replay was detected.
	snapshot, err := repo.GetTokenByValue(ctx, "value")
	require.NoError(t, err)

	// Another request marks the token as reused.
	require.NoError(t, repo.MarkRefreshTokenReuse(ctx, "value"))

	snapshot.IsRevoked = true
	snapshot.UpdatedAt = time.Now()
	require.NoError(t, repo.UpdateToken(ctx, snapshot))

	stored, err := repo.GetTokenByValue(ctx, "value")
	require.NoError(t, err)
	require.True(t, stored.IsRevoked, "the revocation is written")
	require.True(t, stored.ReuseMarked, "the concurrent reuse mark survives the revocation")
}

// A bulk revocation must bump the user's session generation atomically
// with revoking rows. Row revocation alone can miss a refresh rotation that
// inserts its replacement pair after the revoke statement's snapshot; the
// minted rows then carry the old generation, and validation rejects them.
func TestRevokeTokensByUserIDBumpsSessionGeneration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:auth-token-bulk-revoke?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.AuthToken{}))

	future := time.Now().Add(time.Hour)
	require.NoError(t, db.Create(&types.User{
		ID: "user-1", Username: "u1", Email: "u1@example.com", PasswordHash: "h", IsActive: true,
	}).Error)
	require.NoError(t, db.Create(&types.User{
		ID: "user-2", Username: "u2", Email: "u2@example.com", PasswordHash: "h", IsActive: true,
	}).Error)
	require.NoError(t, db.Create(&types.AuthToken{
		ID: "tok-1", UserID: "user-1", Token: "v1", TokenType: "refresh_token", ExpiresAt: future,
	}).Error)
	require.NoError(t, db.Create(&types.AuthToken{
		ID: "tok-2", UserID: "user-2", Token: "v2", TokenType: "refresh_token", ExpiresAt: future,
	}).Error)

	repo := NewAuthTokenRepository(db)
	ctx := context.Background()
	require.NoError(t, repo.RevokeTokensByUserID(ctx, "user-1"))

	revoked, err := repo.GetTokenByValue(ctx, "v1")
	require.NoError(t, err)
	require.True(t, revoked.IsRevoked)
	require.Equal(t, int64(0), revoked.Generation, "existing rows keep their generation")

	var user1, user2 types.User
	require.NoError(t, db.Where("id = ?", "user-1").First(&user1).Error)
	require.NoError(t, db.Where("id = ?", "user-2").First(&user2).Error)
	require.Equal(t, int64(1), user1.SessionsGeneration, "bulk revoke bumps the generation")
	require.Equal(t, int64(0), user2.SessionsGeneration, "another user is untouched")

	other, err := repo.GetTokenByValue(ctx, "v2")
	require.NoError(t, err)
	require.False(t, other.IsRevoked, "another user's tokens stay untouched")
}

// The conditional teardown used by the replay path must write only while the
// generation is still the expected one: a bulk revoke that already advanced
// it invalidated the leaked family on its own, and the sessions established
// after that revoke must survive a late replay report.
func TestRevokeTokensByUserIDIfGenerationRespectsGeneration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:auth-token-conditional-revoke?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.AuthToken{}))

	require.NoError(t, db.Create(&types.User{
		ID: "user-1", Username: "u1", Email: "u1@example.com", PasswordHash: "h", IsActive: true,
	}).Error)
	require.NoError(t, db.Create(&types.AuthToken{
		ID: "tok-1", UserID: "user-1", Token: "v1", TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	repo := NewAuthTokenRepository(db)
	ctx := context.Background()

	// A bulk revoke advanced the generation after the caller read it.
	revoked, err := repo.RevokeTokensByUserIDIfGeneration(ctx, "user-1", 7)
	require.NoError(t, err)
	require.False(t, revoked, "a stale expectation writes nothing")
	var user types.User
	require.NoError(t, db.Where("id = ?", "user-1").First(&user).Error)
	require.Equal(t, int64(0), user.SessionsGeneration)
	stillActive, err := repo.GetTokenByValue(ctx, "v1")
	require.NoError(t, err)
	require.False(t, stillActive.IsRevoked)

	// The expected generation matches: the teardown runs and bumps it.
	revoked, err = repo.RevokeTokensByUserIDIfGeneration(ctx, "user-1", 0)
	require.NoError(t, err)
	require.True(t, revoked)
	require.NoError(t, db.Where("id = ?", "user-1").First(&user).Error)
	require.Equal(t, int64(1), user.SessionsGeneration)
	swept, err := repo.GetTokenByValue(ctx, "v1")
	require.NoError(t, err)
	require.True(t, swept.IsRevoked)
}
