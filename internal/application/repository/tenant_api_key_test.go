package repository

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestTenantAPIKeyRepositoryPersistsUTCExpiry(t *testing.T) {
	t.Setenv("TZ", "Asia/Shanghai")

	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))

	repo := NewTenantAPIKeyRepository(db)
	ctx := context.Background()

	expiresAt := time.Unix(time.Now().UTC().Add(5*time.Second).Unix(), 0).UTC()
	tenantID := uint64(42)
	key := &types.TenantAPIKey{
		TenantID:   &tenantID,
		ScopeType:  types.APIKeyScopeTenant,
		Name:       "integration",
		KeyHash:    "hash-expiry",
		APIKey:     "sk-test",
		FullAccess: true,
		ExpiresAt:  &expiresAt,
	}
	require.NoError(t, repo.CreateAPIKey(ctx, key))

	loaded, err := repo.GetAPIKeyByHash(ctx, key.KeyHash)
	require.NoError(t, err)
	require.NotNil(t, loaded.ExpiresAt)
	require.Equal(t, time.UTC, loaded.ExpiresAt.Location())
	require.True(t, loaded.ExpiresAt.Equal(expiresAt))
}

// TestTenantAPIKeyRepositoryUpdateIsTenantScoped 验证通用更新不会越过租户边界。
// 输入同租户和其他租户的 Key；前者更新全部可配置字段，后者必须返回未找到。
func TestTenantAPIKeyRepositoryUpdateIsTenantScoped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	repo := NewTenantAPIKeyRepository(db)
	ctx := context.Background()
	tenant42, tenant43 := uint64(42), uint64(43)
	keys := []*types.TenantAPIKey{
		{TenantID: &tenant42, ScopeType: types.APIKeyScopeTenant, Name: "scoped", KeyHash: "hash-scoped", APIKey: "sk-scoped"},
		{TenantID: &tenant43, ScopeType: types.APIKeyScopeTenant, Name: "other", KeyHash: "hash-other", APIKey: "sk-other"},
		{TenantID: &tenant42, ScopeType: types.APIKeyScopeTenant, Name: "full", KeyHash: "hash-full", APIKey: "sk-full", FullAccess: true},
	}
	for _, key := range keys {
		require.NoError(t, repo.CreateAPIKey(ctx, key))
	}

	expiresAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	updated, err := repo.UpdateAPIKey(ctx, tenant42, keys[0].ID, &types.TenantAPIKey{
		Name: "updated", FullAccess: false,
		KnowledgeBaseIDs:   types.StringArray{"kb-1", "kb-2"},
		Capabilities:       types.StringArray{"retrieve", "chat"},
		AgentID:            " agent-a ",
		RateLimitPerMinute: 60,
		DailyQuota:         5000,
		ExpiresAt:          &expiresAt,
	})
	require.NoError(t, err)
	require.Equal(t, "updated", updated.Name)
	require.Equal(t, types.StringArray{"kb-1", "kb-2"}, updated.KnowledgeBaseIDs)
	require.Equal(t, types.StringArray{"retrieve", "chat"}, updated.Capabilities)
	require.Equal(t, "agent-a", updated.AgentID)
	require.Equal(t, 60, updated.RateLimitPerMinute)
	require.Equal(t, 5000, updated.DailyQuota)
	require.NotNil(t, updated.ExpiresAt)
	require.True(t, updated.ExpiresAt.Equal(expiresAt))

	cleared, err := repo.UpdateAPIKey(ctx, tenant42, keys[0].ID, &types.TenantAPIKey{
		Name: "updated", Capabilities: types.StringArray{"retrieve"},
	})
	require.NoError(t, err)
	require.Empty(t, cleared.AgentID, "an empty agent_id clears the binding")
	require.Zero(t, cleared.RateLimitPerMinute, "omitted limits clear the cap (full replace)")
	require.Zero(t, cleared.DailyQuota)

	_, err = repo.UpdateAPIKey(ctx, tenant42, keys[1].ID, &types.TenantAPIKey{Name: "blocked"})
	require.ErrorIs(t, err, ErrTenantAPIKeyNotFound)

	full, err := repo.UpdateAPIKey(ctx, tenant42, keys[2].ID, &types.TenantAPIKey{
		Name: "full updated", FullAccess: false, Capabilities: types.StringArray{"retrieve"},
	})
	require.NoError(t, err)
	require.False(t, full.FullAccess)
}

// TestTenantAPIKeyRepositoryRotateIsAtomic pins the single-transaction
// contract: when the old-key revoke cannot match, the replacement insert must
// roll back with it; on success the old row is revoked and the replacement is
// live.
func TestTenantAPIKeyRepositoryRotateIsAtomic(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	repo := NewTenantAPIKeyRepository(db)
	ctx := context.Background()
	tenant := uint64(42)
	old := &types.TenantAPIKey{
		TenantID: &tenant, ScopeType: types.APIKeyScopeTenant,
		Name: "integration", KeyHash: "hash-old", APIKey: "sk-old",
		Capabilities: types.StringArray{"retrieve"},
	}
	require.NoError(t, repo.CreateAPIKey(ctx, old))

	// Wrong tenant: revoking the old key affects zero rows, so the create
	// must roll back with it.
	failed := &types.TenantAPIKey{
		TenantID: &tenant, ScopeType: types.APIKeyScopeTenant,
		Name: "integration", KeyHash: "hash-failed", APIKey: "sk-failed",
	}
	err = repo.RotateAPIKey(ctx, 99, old.ID, failed)
	require.ErrorIs(t, err, ErrTenantAPIKeyNotFound)
	var failedCount int64
	require.NoError(t, db.Model(&types.TenantAPIKey{}).
		Where("key_hash = ?", "hash-failed").Count(&failedCount).Error)
	require.Zero(t, failedCount, "replacement insert must roll back with the failed revoke")
	stillLive, err := repo.GetAPIKeyByID(ctx, tenant, old.ID)
	require.NoError(t, err)
	require.Equal(t, "hash-old", stillLive.KeyHash)

	replacement := &types.TenantAPIKey{
		TenantID: &tenant, ScopeType: types.APIKeyScopeTenant,
		Name: "integration", KeyHash: "hash-rotated", APIKey: "sk-rotated",
		Capabilities: types.StringArray{"retrieve"},
	}
	require.NoError(t, repo.RotateAPIKey(ctx, tenant, old.ID, replacement))
	require.NotZero(t, replacement.ID)
	_, err = repo.GetAPIKeyByID(ctx, tenant, old.ID)
	require.ErrorIs(t, err, ErrTenantAPIKeyNotFound, "old key must be revoked")
	fresh, err := repo.GetAPIKeyByID(ctx, tenant, replacement.ID)
	require.NoError(t, err)
	require.Equal(t, "hash-rotated", fresh.KeyHash)
	require.Equal(t, "sk-rotated", fresh.APIKey)
	require.Equal(t, types.StringArray{"retrieve"}, fresh.Capabilities)
}

// TestTenantAPIKeyRepositoryGetByIDIsTenantScoped covers the lookup rotation
// uses: only a live key of the caller's own tenant may be loaded.
func TestTenantAPIKeyRepositoryGetByIDIsTenantScoped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	repo := NewTenantAPIKeyRepository(db)
	ctx := context.Background()
	tenant42, tenant43 := uint64(42), uint64(43)
	live := &types.TenantAPIKey{
		TenantID: &tenant42, ScopeType: types.APIKeyScopeTenant,
		Name: "live", KeyHash: "hash-live", APIKey: "sk-live", Capabilities: types.StringArray{"retrieve"},
	}
	other := &types.TenantAPIKey{
		TenantID: &tenant43, ScopeType: types.APIKeyScopeTenant,
		Name: "other", KeyHash: "hash-other", APIKey: "sk-other",
	}
	revoked := &types.TenantAPIKey{
		TenantID: &tenant42, ScopeType: types.APIKeyScopeTenant,
		Name: "revoked", KeyHash: "hash-revoked", APIKey: "sk-revoked",
	}
	for _, key := range []*types.TenantAPIKey{live, other, revoked} {
		require.NoError(t, repo.CreateAPIKey(ctx, key))
	}
	require.NoError(t, repo.RevokeAPIKey(ctx, tenant42, revoked.ID))

	loaded, err := repo.GetAPIKeyByID(ctx, tenant42, live.ID)
	require.NoError(t, err)
	require.Equal(t, "sk-live", loaded.APIKey)
	require.Equal(t, types.StringArray{"retrieve"}, loaded.Capabilities)

	_, err = repo.GetAPIKeyByID(ctx, tenant42, other.ID)
	require.ErrorIs(t, err, ErrTenantAPIKeyNotFound)
	_, err = repo.GetAPIKeyByID(ctx, tenant42, revoked.ID)
	require.ErrorIs(t, err, ErrTenantAPIKeyNotFound)
}

// TestTenantAPIKeyRepositoryListAPIKeysPageIsAStableCursor pins the query
// behind the SystemAdmin usage overview: live workspace-scoped keys only,
// newest first by id, and a keyset cursor that walks past the last row shown.
// The walk must survive changes between page requests: a key inserted after
// page one is newer than the cursor and is not repeated, and revoking a key
// that was already shown does not shift a still-live key out of the next page
// (both are counterexamples that offset paging cannot pass on a mutable table).
func TestTenantAPIKeyRepositoryListAPIKeysPageIsAStableCursor(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.TenantAPIKey{}))
	repo := NewTenantAPIKeyRepository(db)
	ctx := context.Background()

	tenant1 := uint64(1)
	seed := []*types.TenantAPIKey{
		{TenantID: &tenant1, ScopeType: types.APIKeyScopeTenant, Name: "oldest", KeyHash: "cursor-h1"},
		{TenantID: &tenant1, ScopeType: types.APIKeyScopeTenant, Name: "middle", KeyHash: "cursor-h2"},
		{TenantID: &tenant1, ScopeType: types.APIKeyScopeTenant, Name: "newest", KeyHash: "cursor-h3"},
		{TenantID: &tenant1, ScopeType: types.APIKeyScopeTenant, Name: "revoked", KeyHash: "cursor-h4"},
		{ScopeType: types.APIKeyScopePlatform, Name: "platform", KeyHash: "cursor-h5"},
	}
	for _, key := range seed {
		require.NoError(t, repo.CreateAPIKey(ctx, key))
	}
	require.NoError(t, repo.RevokeAPIKey(ctx, tenant1, seed[3].ID))

	all, err := repo.ListAPIKeysPage(ctx, 0, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"newest", "middle", "oldest"}, pageNames(all),
		"revoked and platform keys must not be listed")

	page1, err := repo.ListAPIKeysPage(ctx, 0, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"newest", "middle"}, pageNames(page1))
	cursor := page1[len(page1)-1].ID

	// Between pages: a newer key appears (it sits above the cursor) and a key
	// that page one already returned is revoked.
	require.NoError(t, repo.CreateAPIKey(ctx, &types.TenantAPIKey{
		TenantID: &tenant1, ScopeType: types.APIKeyScopeTenant, Name: "inserted-later", KeyHash: "cursor-h6",
	}))
	require.NoError(t, repo.RevokeAPIKey(ctx, tenant1, seed[2].ID))

	page2, err := repo.ListAPIKeysPage(ctx, cursor, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"oldest"}, pageNames(page2),
		"cursor paging must neither repeat a shown key nor skip a live one")

	done, err := repo.ListAPIKeysPage(ctx, page2[0].ID, 2)
	require.NoError(t, err)
	require.Empty(t, done)

	// The cursor arrives from an HTTP query parameter, so it must also survive the
	// driver: ids are signed BIGINT, and database/sql refuses a uint64 with the
	// high bit set rather than returning rows.
	fromTop, err := repo.ListAPIKeysPage(ctx, uint64(math.MaxInt64), 2)
	require.NoError(t, err)
	require.Equal(t, []string{"inserted-later", "middle"}, pageNames(fromTop))

	beyond, err := repo.ListAPIKeysPage(ctx, uint64(math.MaxInt64)+1, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"inserted-later", "middle"}, pageNames(beyond),
		"a cursor above the signed id domain must fall back to the newest page instead of a driver error")
}

func pageNames(keys []*types.TenantAPIKey) []string {
	names := make([]string, 0, len(keys))
	for _, key := range keys {
		names = append(names, key.Name)
	}
	return names
}
