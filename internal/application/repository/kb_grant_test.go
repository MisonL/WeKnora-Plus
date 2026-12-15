package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newKBGrantDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.KnowledgeBaseGrant{}))
	return db
}

// TestKBGrantRepositoryGetScopesTenant pins the tenant filter: the same KB and
// member identifiers exist only inside one workspace, so a lookup on behalf of
// another tenant must not return the row. A zero tenant keeps the unscoped
// lookup used after the KB itself authorized the caller.
func TestKBGrantRepositoryGetScopesTenant(t *testing.T) {
	db := newKBGrantDB(t)
	repo := NewKBGrantRepository(db)
	ctx := context.Background()
	require.NoError(t, db.Create(&types.KnowledgeBaseGrant{
		ID: "grant-1", KnowledgeBaseID: "kb-1", TenantID: 1,
		UserID: "member-1", Permission: types.OrgRoleViewer,
	}).Error)

	grant, err := repo.Get(ctx, 1, "kb-1", "member-1")
	require.NoError(t, err)
	require.Equal(t, types.OrgRoleViewer, grant.Permission)

	_, err = repo.Get(ctx, 2, "kb-1", "member-1")
	require.ErrorIs(t, err, ErrKBGrantNotFound, "another workspace must not see the grant")

	unscoped, err := repo.Get(ctx, 0, "kb-1", "member-1")
	require.NoError(t, err)
	require.Equal(t, "grant-1", unscoped.ID)
}
