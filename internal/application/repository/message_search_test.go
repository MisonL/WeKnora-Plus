package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// SearchMessagesByKeyword runs on every supported main-database dialect —
// the Lite build serves POST /messages/search from SQLite. The query used to
// be Postgres-only ILIKE, which is a syntax error everywhere else.

func newMessageSearchDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	return db
}

func TestSearchMessagesByKeywordMatchesOnSQLite(t *testing.T) {
	db := newMessageSearchDB(t)
	repo := NewMessageRepository(db)

	session := &types.Session{TenantID: 7, UserID: "web_user:alice", Title: "chat"}
	require.NoError(t, db.Create(session).Error)
	require.NoError(t, db.Create(&types.Message{
		SessionID: session.ID,
		Role:      "user",
		Content:   "How do I reset the DEVICE password?",
	}).Error)

	results, err := repo.SearchMessagesByKeyword(
		context.Background(), 7, "web_user:alice", "device", nil, 10)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, session.ID, results[0].SessionID)
}

func TestSearchMessagesByKeywordTreatsWildcardsLiterally(t *testing.T) {
	db := newMessageSearchDB(t)
	repo := NewMessageRepository(db)

	session := &types.Session{TenantID: 7, UserID: "web_user:alice", Title: "chat"}
	require.NoError(t, db.Create(session).Error)
	require.NoError(t, db.Create(&types.Message{
		SessionID: session.ID,
		Role:      "user",
		Content:   "the discount is 100% today",
	}).Error)
	require.NoError(t, db.Create(&types.Message{
		SessionID: session.ID,
		Role:      "user",
		Content:   "no percent sign here",
	}).Error)

	// A keyword containing % must match the literal character, not act as a
	// LIKE wildcard. escapeLikeKeyword emits \%, which only works when the
	// query declares ESCAPE '\' — SQLite has no default escape character.
	results, err := repo.SearchMessagesByKeyword(
		context.Background(), 7, "web_user:alice", "100%", nil, 10)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Contains(t, results[0].Content, "100%")
}

// The channel-console search is tenant-wide, so the only thing keeping it out
// of colleagues' private web chats is the im_channel_sessions join. This pins
// that boundary: a matching web session in the same tenant must never appear.
func TestSearchChannelMessagesByKeywordOnlyReturnsIMSessions(t *testing.T) {
	db := newMessageSearchDB(t)
	require.NoError(t, db.AutoMigrate(&testIMChannelSession{}))
	repo := NewMessageRepository(db)

	imSession := &types.Session{TenantID: 7, UserID: "wecom-open-id", Title: "channel"}
	webSession := &types.Session{TenantID: 7, UserID: "web_user:bob", Title: "private"}
	otherTenant := &types.Session{TenantID: 8, UserID: "wecom-open-id", Title: "other tenant"}
	for _, session := range []*types.Session{imSession, webSession, otherTenant} {
		require.NoError(t, db.Create(session).Error)
		require.NoError(t, db.Create(&types.Message{
			SessionID: session.ID, Role: "user", Content: "怎么报销差旅",
		}).Error)
	}
	require.NoError(t, db.Create(&testIMChannelSession{
		ID: "ics-1", SessionID: imSession.ID, Platform: "wecom", TenantID: 7,
	}).Error)
	require.NoError(t, db.Create(&testIMChannelSession{
		ID: "ics-2", SessionID: otherTenant.ID, Platform: "wecom", TenantID: 8,
	}).Error)

	results, err := repo.SearchChannelMessagesByKeyword(context.Background(), 7, "报销", nil, 20)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, imSession.ID, results[0].SessionID)
	require.Equal(t, "channel", results[0].SessionTitle)

	// A caller-supplied session_ids filter cannot widen the join.
	results, err = repo.SearchChannelMessagesByKeyword(
		context.Background(), 7, "报销", []string{webSession.ID}, 20)
	require.NoError(t, err)
	require.Empty(t, results)
}
