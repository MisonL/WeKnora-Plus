package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetKnowledgeByOperationID(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db)
	ctx := context.Background()

	rowID := uuid.NewString()
	require.NoError(t, db.Exec(`
		INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, file_name, operation_id, parse_status)
		VALUES (?, 1, 'kb-1', 'file', 'doc.md', 'op-42', 'pending')
	`, rowID).Error)

	t.Run("finds the row for its tenant", func(t *testing.T) {
		got, err := repo.GetKnowledgeByOperationID(ctx, 1, "op-42")
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, rowID, got.ID)
	})

	t.Run("other tenant sees nothing", func(t *testing.T) {
		got, err := repo.GetKnowledgeByOperationID(ctx, 2, "op-42")
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("unknown operation returns nil", func(t *testing.T) {
		got, err := repo.GetKnowledgeByOperationID(ctx, 1, "op-unknown")
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("empty operation is a no-op", func(t *testing.T) {
		got, err := repo.GetKnowledgeByOperationID(ctx, 1, "")
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("soft-deleted rows are invisible", func(t *testing.T) {
		require.NoError(t, db.Exec(
			`UPDATE knowledges SET deleted_at = CURRENT_TIMESTAMP WHERE id = ?`, rowID).Error)
		got, err := repo.GetKnowledgeByOperationID(ctx, 1, "op-42")
		require.NoError(t, err)
		assert.Nil(t, got)
	})
}

// The unique index rejects a second live row with the same
// (tenant_id, operation_id); the service maps that rejection to a replay.
func TestOperationIDUniqueIndexRejectsSecondLiveRow(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	insert := func(id string) error {
		return db.Exec(`
			INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, file_name, operation_id, parse_status)
			VALUES (?, 1, 'kb-1', 'file', 'doc.md', 'op-dup', 'pending')
		`, id).Error
	}
	require.NoError(t, insert(uuid.NewString()))
	require.Error(t, insert(uuid.NewString()), "second live row with the same operation id must be rejected")

	// A soft-deleted holder must not block reuse of the same operation id.
	require.NoError(t, db.Exec(`UPDATE knowledges SET deleted_at = CURRENT_TIMESTAMP`).Error)
	require.NoError(t, insert(uuid.NewString()))
}

// Guard: without an operation id the column stays NULL and multiple rows
// coexist (historical rows and non-CLI paths never collide).
func TestOperationIDNullRowsDoNotCollide(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	for i := 0; i < 3; i++ {
		require.NoError(t, db.Exec(`
			INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, file_name, parse_status)
			VALUES (?, 1, 'kb-1', 'file', 'doc.md', 'pending')
		`, uuid.NewString()).Error)
	}
	var count int64
	require.NoError(t, db.Model(&types.Knowledge{}).Where("tenant_id = 1").Count(&count).Error)
	assert.Equal(t, int64(3), count)
}
