package repository

// PostgreSQL-specific guard: production stores chunks.metadata as JSONB, and
// the question lookups trim stored text and skip non-array similar_questions.
// SQLite's json functions are more forgiving, so these semantics get their own
// gated test against a real server.

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestFindFAQChunksByQuestionLookupsPostgres(t *testing.T) {
	dsn := os.Getenv("WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_REPOSITORY_TEST_POSTGRES_DSN for PostgreSQL lookup tests")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	adminSQL, err := admin.DB()
	require.NoError(t, err)

	schema := "faq_lookup_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		require.NoError(t, admin.Exec("DROP SCHEMA "+schema+" CASCADE").Error)
		require.NoError(t, adminSQL.Close())
	})

	separator := " "
	if strings.Contains(dsn, "://") {
		separator = "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
	}
	db, err := gorm.Open(postgres.Open(dsn+separator+"search_path="+schema), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	// Raw DDL with JSONB matches the migration-built production schema.
	require.NoError(t, db.Exec(`CREATE TABLE chunks (
		id varchar(36) PRIMARY KEY,
		tenant_id bigint,
		knowledge_base_id varchar(36),
		knowledge_id varchar(36),
		chunk_type varchar(20),
		status int,
		is_enabled boolean DEFAULT true,
		flags bigint DEFAULT 1,
		tag_id varchar(36),
		content_hash varchar(64),
		metadata jsonb,
		deleted_at timestamptz
	)`).Error)

	rows := map[string]string{
		"plain":         `{"standard_question":"alpha question","similar_questions":["beta question"],"answers":["a"]}`,
		"padded-std":    `{"standard_question":"  how to reset  ","answers":["a"]}`,
		"padded-sim":    `{"standard_question":"other question","similar_questions":["　reset help　"],"answers":["a"]}`,
		"json-null-sim": `{"standard_question":"null question","similar_questions":null,"answers":["a"]}`,
	}
	for id, metadata := range rows {
		require.NoError(t, db.Exec(
			`INSERT INTO chunks (id, tenant_id, knowledge_base_id, knowledge_id, chunk_type, status, metadata)
			 VALUES (?, ?, ?, ?, ?, ?, ?::jsonb)`,
			id, 7, "kb-1", "kn-1", "faq", 2, metadata,
		).Error)
	}

	ctx := context.Background()
	repo := NewChunkRepository(db)

	got, err := repo.FindFAQChunksByStandardQuestions(ctx, 7, "kb-1", []string{"how to reset"})
	require.NoError(t, err)
	require.Len(t, got, 1, "a padded legacy standard question must still match")
	assert.Equal(t, "padded-std", got[0].ID)

	got, err = repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"reset help"})
	require.NoError(t, err, "a JSON null similar_questions row must not abort the lookup")
	require.Len(t, got, 1, "a padded legacy similar question must still match")
	assert.Equal(t, "padded-sim", got[0].ID)

	got, err = repo.FindFAQChunksByAnyQuestions(ctx, 7, "kb-1", []string{"beta question"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "plain", got[0].ID)
}
