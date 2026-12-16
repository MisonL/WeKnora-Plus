package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newContactLabelDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.IMContactLabel{}))
	return db
}

func TestIMContactLabelRepositoryUpsertListDelete(t *testing.T) {
	db := newContactLabelDB(t)
	repo := NewIMContactLabelRepository(db)
	ctx := context.Background()
	hash := types.IMContactIdentityHash("wecom", "open-1")

	require.NoError(t, repo.Upsert(ctx, &types.IMContactLabel{
		TenantID: 1, Platform: "wecom", IdentityHash: hash,
		DisplayName: "张三", UpdatedBy: "admin-1",
	}))
	require.NoError(t, repo.Upsert(ctx, &types.IMContactLabel{
		TenantID: 1, Platform: "wecom", IdentityHash: hash,
		DisplayName: "张三（运维）", UpdatedBy: "admin-2",
	}))

	var count int64
	require.NoError(t, db.Model(&types.IMContactLabel{}).Count(&count).Error)
	require.EqualValues(t, 1, count, "upsert must replace, not duplicate")

	found, err := repo.ListByHashes(ctx, 1, "wecom", []string{hash, "absent"})
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.Equal(t, "张三（运维）", found[hash].DisplayName)
	require.Equal(t, "admin-2", found[hash].UpdatedBy)

	// Another tenant must not see tenant 1's label.
	other, err := repo.ListByHashes(ctx, 2, "wecom", []string{hash})
	require.NoError(t, err)
	require.Empty(t, other)

	removed, err := repo.Delete(ctx, 1, "wecom", hash)
	require.NoError(t, err)
	require.EqualValues(t, 1, removed)
	removed, err = repo.Delete(ctx, 1, "wecom", hash)
	require.NoError(t, err)
	require.Zero(t, removed)
}
