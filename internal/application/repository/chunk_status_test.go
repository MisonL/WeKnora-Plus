package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Status transitions happen for every chunk after indexing. A full-row Save
// rewrites Content/Metadata and their indexes for a one-integer change; on a
// slow disk that is the difference between a small WAL record and a whole-row
// rewrite.
func TestUpdateChunkStatusWritesOnlyThatColumn(t *testing.T) {
	db := setupChunkTestDB(t)
	repo := NewChunkRepository(db)
	ctx := context.Background()

	chunk := &types.Chunk{
		ID: "chunk-1", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "kn",
		Content: "original content", Status: int(types.ChunkStatusStored),
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	require.NoError(t, db.Create(chunk).Error)

	require.NoError(t, repo.UpdateChunkStatus(ctx, chunk.ID, int(types.ChunkStatusIndexed)))

	var reloaded types.Chunk
	require.NoError(t, db.First(&reloaded, "id = ?", chunk.ID).Error)
	assert.Equal(t, int(types.ChunkStatusIndexed), reloaded.Status)
	assert.Equal(t, "original content", reloaded.Content,
		"a status update must not rewrite the content column")
}
