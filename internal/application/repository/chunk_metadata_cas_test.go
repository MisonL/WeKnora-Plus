package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// The generated-question editors base their metadata edit on a chunk snapshot
// that can be seconds old by the time the embedding call returns. The write
// must touch only the metadata column and only while the row still carries the
// revision the edit was built from; otherwise a stale snapshot would replay
// its old content and revision over a concurrent edit.
func TestUpdateChunkMetadataCASWritesOnlyMetadataAtThePinnedRevision(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Chunk{}))
	repo := NewChunkRepository(db)
	ctx := context.Background()
	now := time.Now()

	initialMetadata, err := json.Marshal(&types.DocumentChunkMetadata{})
	require.NoError(t, err)
	row := &types.Chunk{
		ID: uuid.NewString(), TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
		Content: "fresh body", SourceContent: "fresh body", ChunkType: types.ChunkTypeText,
		ContentRevision: 2, IsEnabled: true, IndexStatus: "ready",
		Metadata: initialMetadata, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, repo.CreateChunks(ctx, []*types.Chunk{row}))

	snapshot, err := repo.GetChunkByID(ctx, 1, row.ID)
	require.NoError(t, err)

	updatedMetadata, err := json.Marshal(&types.DocumentChunkMetadata{
		GeneratedQuestions: []types.GeneratedQuestion{{ID: "q1", Question: "what is it"}},
	})
	require.NoError(t, err)
	snapshot.Metadata = updatedMetadata
	// The snapshot's other fields are stale by design; the CAS must ignore them.
	snapshot.Content = "stale body"
	snapshot.ContentRevision = 0

	applied, err := repo.UpdateChunkMetadataCAS(ctx, snapshot, 2)
	require.NoError(t, err)
	require.True(t, applied)

	stored, err := repo.GetChunkByID(ctx, 1, row.ID)
	require.NoError(t, err)
	require.Equal(t, "fresh body", stored.Content, "metadata CAS must not replay the stale content")
	require.Equal(t, 2, stored.ContentRevision, "metadata CAS must not replay the stale revision")
	meta, err := stored.DocumentMetadata()
	require.NoError(t, err)
	require.Len(t, meta.GeneratedQuestions, 1)

	// A snapshot built from an older revision is refused without writing.
	staleMetadata, err := json.Marshal(&types.DocumentChunkMetadata{})
	require.NoError(t, err)
	snapshot.Metadata = staleMetadata
	applied, err = repo.UpdateChunkMetadataCAS(ctx, snapshot, 1)
	require.NoError(t, err)
	require.False(t, applied, "a stale expected revision must leave the row untouched")
	stored, err = repo.GetChunkByID(ctx, 1, row.ID)
	require.NoError(t, err)
	meta, err = stored.DocumentMetadata()
	require.NoError(t, err)
	require.Len(t, meta.GeneratedQuestions, 1, "the refused CAS must not clear the saved questions")

	// The tenant is part of the fence: another tenant's row id never matches.
	foreign := *snapshot
	foreign.TenantID = 2
	applied, err = repo.UpdateChunkMetadataCAS(ctx, &foreign, 2)
	require.NoError(t, err)
	require.False(t, applied)
}
