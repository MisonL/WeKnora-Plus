package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newUserRepositoryTestDB(t *testing.T) (*gorm.DB, *userRepository) {
	t.Helper()
	// A shared-cache DSN keeps every pooled connection on one in-memory
	// database; plain ":memory:" gives each connection its own, so a query
	// can land on a connection that never saw the migration.
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.User{}))
	return db, &userRepository{db: db}
}

func seedUser(t *testing.T, db *gorm.DB, user *types.User) {
	t.Helper()
	require.NoError(t, user.Preferences.Scan([]byte(`{"last_active_tenant_id":5}`)))
	require.NoError(t, db.Create(user).Error)
}

// A preferences save must not replay stale protected columns. This is the P1
// window: the caller loaded the user, an administrator revoked system-admin in
// between, and a full-row Save would write is_system_admin=true back.
func TestUpdateUserPreferencesOnlySurvivesConcurrentRevoke(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	ctx := context.Background()
	user := &types.User{
		ID:            "u1",
		Username:      "alice",
		Email:         "alice@example.com",
		PasswordHash:  "old-hash",
		TenantID:      5,
		IsActive:      true,
		IsSystemAdmin: true,
	}
	seedUser(t, db, user)

	// The caller's snapshot still says "system admin, active".
	stale, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.True(t, stale.IsSystemAdmin)

	// Concurrent revocation.
	require.NoError(t, db.Model(&types.User{}).Where("id = ?", "u1").
		Updates(map[string]interface{}{"is_system_admin": false, "is_active": false}).Error)

	prefs := stale.Preferences
	instructions := "search help"
	prefs.BrowserSearchInstructions = &instructions
	require.NoError(t, repo.UpdateUserPreferencesOnly(ctx, "u1", prefs))

	stored, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.False(t, stored.IsSystemAdmin, "preference save must not resurrect system-admin")
	require.False(t, stored.IsActive, "preference save must not re-enable a disabled account")
	require.NotNil(t, stored.Preferences.BrowserSearchInstructions)
	require.Equal(t, instructions, *stored.Preferences.BrowserSearchInstructions)
}

// UpdateUser is a full-row edit of editable columns only: it must not touch
// status, admin flag, tenant, password hash or the OIDC binding.
func TestUpdateUserOmitsProtectedColumns(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	ctx := context.Background()
	user := &types.User{
		ID:            "u1",
		Username:      "alice",
		Email:         "alice@example.com",
		PasswordHash:  "old-hash",
		TenantID:      5,
		IsActive:      true,
		IsSystemAdmin: true,
	}
	seedUser(t, db, user)

	stale, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	stale.Avatar = "https://avatar.example.com/a.png"

	require.NoError(t, db.Model(&types.User{}).Where("id = ?", "u1").Updates(map[string]interface{}{
		"is_active":       false,
		"is_system_admin": false,
		"tenant_id":       9,
		"password_hash":   "rotated-hash",
	}).Error)

	require.NoError(t, repo.UpdateUser(ctx, stale))

	stored, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, "https://avatar.example.com/a.png", stored.Avatar, "editable profile field lands")
	require.False(t, stored.IsActive)
	require.False(t, stored.IsSystemAdmin)
	require.Equal(t, uint64(9), stored.TenantID)
	require.Equal(t, "rotated-hash", stored.PasswordHash)
}

// Column-scoped setters write exactly their column and nothing else.
func TestUserColumnSetters(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	ctx := context.Background()
	seedUser(t, db, &types.User{
		ID: "u1", Username: "alice", Email: "alice@example.com", PasswordHash: "hash", TenantID: 5,
	})

	require.NoError(t, repo.UpdateUserPasswordHash(ctx, "u1", "new-hash"))
	require.NoError(t, repo.UpdateUserSystemAdmin(ctx, "u1", true))
	require.NoError(t, repo.UpdateUserTenantID(ctx, "u1", 0))

	stored, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, "new-hash", stored.PasswordHash)
	require.True(t, stored.IsSystemAdmin)
	require.Zero(t, stored.TenantID)
}

// Two OIDC logins that both read an unbound account must not take turns
// overwriting the binding. The conditional write is what makes the second one
// lose; it has to report that it lost so the caller refuses instead of
// silently moving the account to a second identity.
func TestUpdateUserOIDCIdentityRefusesToOverwriteAnExistingBinding(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	ctx := context.Background()
	user := &types.User{ID: "u2", Username: "bob", Email: "bob@example.com", TenantID: 1}
	seedUser(t, db, user)

	bound, err := repo.UpdateUserOIDCIdentity(ctx, "u2", "https://idp-a", "sub-a")
	require.NoError(t, err)
	require.True(t, bound)

	// Same identity again is idempotent.
	bound, err = repo.UpdateUserOIDCIdentity(ctx, "u2", "https://idp-a", "sub-a")
	require.NoError(t, err)
	require.True(t, bound)

	// A different identity must not win.
	bound, err = repo.UpdateUserOIDCIdentity(ctx, "u2", "https://idp-b", "sub-b")
	require.NoError(t, err)
	require.False(t, bound, "a second stale snapshot must not rebind the account")

	reloaded, err := repo.GetUserByID(ctx, "u2")
	require.NoError(t, err)
	require.Equal(t, "https://idp-a", *reloaded.OIDCIssuer)
	require.Equal(t, "sub-a", *reloaded.OIDCSubject)
}

// The self-service reset commits the new hash, the session revoke and the
// generation bump together: the final state must show all three, and the
// generation bump is what invalidates a rotation that raced the revoke.
func TestResetPasswordHashAndRevokeCommitsTogether(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.AuthToken{}))
	ctx := context.Background()

	user := &types.User{
		ID: "u1", Username: "alice", Email: "alice@example.com",
		PasswordHash: "old-hash", IsActive: true,
	}
	seedUser(t, db, user)
	require.NoError(t, db.Create(&types.AuthToken{
		ID: "t1", UserID: "u1", Token: "v1", TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	require.NoError(t, repo.ResetPasswordHashAndRevoke(ctx, "u1", "new-hash", time.Now()))

	updated, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, "new-hash", updated.PasswordHash)
	require.Equal(t, int64(1), updated.SessionsGeneration)

	var token types.AuthToken
	require.NoError(t, db.Where("id = ?", "t1").First(&token).Error)
	require.True(t, token.IsRevoked)
}

// A full-row profile save must not roll back the session generation a
// reset advanced: a stale snapshot loaded before the reset would otherwise
// resurrect tokens the reset invalidated.
func TestUpdateUserDoesNotRewriteSessionGeneration(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	ctx := context.Background()

	user := &types.User{
		ID: "u1", Username: "alice", Email: "alice@example.com",
		PasswordHash: "h", IsActive: true,
	}
	seedUser(t, db, user)

	stale, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)

	// A reset commits between the load and the save.
	require.NoError(t, db.Model(&types.User{}).Where("id = ?", "u1").
		UpdateColumn("sessions_generation", 3).Error)

	stale.Username = "alice2"
	require.NoError(t, repo.UpdateUser(ctx, stale))

	updated, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.Equal(t, "alice2", updated.Username)
	require.Equal(t, int64(3), updated.SessionsGeneration,
		"the protected generation column must survive a full-row save")
}

// Disabling an account bumps the generation in the same transaction, so a
// rotation that minted its pair after the revoke statement's snapshot is
// still rejected once the account is re-enabled.
func TestSetUserActiveDisableBumpsGeneration(t *testing.T) {
	db, repo := newUserRepositoryTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.AuthToken{}))
	ctx := context.Background()

	user := &types.User{
		ID: "u1", Username: "alice", Email: "alice@example.com",
		PasswordHash: "h", IsActive: true,
	}
	seedUser(t, db, user)
	require.NoError(t, db.Create(&types.AuthToken{
		ID: "t1", UserID: "u1", Token: "v1", TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}).Error)

	_, err := repo.SetUserActive(ctx, "u1", "actor", false)
	require.NoError(t, err)

	updated, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.False(t, updated.IsActive)
	require.Equal(t, int64(1), updated.SessionsGeneration)

	var token types.AuthToken
	require.NoError(t, db.Where("id = ?", "t1").First(&token).Error)
	require.True(t, token.IsRevoked)

	// Re-enabling must not bump again: sessions minted after the disable
	// settled stay tied to the generation the disable established.
	_, err = repo.SetUserActive(ctx, "u1", "actor", true)
	require.NoError(t, err)
	reenabled, err := repo.GetUserByID(ctx, "u1")
	require.NoError(t, err)
	require.True(t, reenabled.IsActive)
	require.Equal(t, int64(1), reenabled.SessionsGeneration,
		"re-enable keeps the generation: a disabled account's tokens stay dead")
}
