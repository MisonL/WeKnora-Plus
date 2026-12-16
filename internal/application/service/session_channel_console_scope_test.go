package service

import (
	"context"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The channel console reads IM sessions through loadSessionForRead's Admin
// fallback, but every owner-scoped mutation keeps its strict scope. This pins
// the contract the console MVP relies on: pinning and clearing a channel
// transcript through the per-user endpoints stays a no-op / not-found, while
// rename and delete are deliberately permitted by the manage path.
// TestListSessionsChatFiltersRequireAdmin pins the channel filter gate:
// chat_id/chat_kind address IM conversations whose sessions.user_id is empty,
// so without an Admin+ check a Viewer or API-key principal could page channel
// transcripts through the ordinary session list.
func TestListSessionsChatFiltersRequireAdmin(t *testing.T) {
	svc, db := newTestSessionService(t)
	require.NoError(t, db.AutoMigrate(&testListSessionsIMChannelSession{}))

	viewerCtx := context.WithValue(
		testSessionScopeContext(1, "viewer-user"), types.TenantRoleContextKey, types.TenantRoleViewer,
	)
	for _, query := range []*types.SessionListQuery{
		{ChatKind: "group"},
		{ChatID: "chat-1"},
	} {
		_, err := svc.ListSessions(viewerCtx, query)
		require.Error(t, err, "viewer must not filter channel sessions")
	}

	apiKeyCtx := types.WithTenantAPIKeyScope(viewerCtx, types.TenantAPIKeyScope{KeyID: 7})
	_, err := svc.ListSessions(apiKeyCtx, &types.SessionListQuery{ChatKind: "direct"})
	require.Error(t, err, "API-key principals must not filter channel sessions")

	adminCtx := context.WithValue(
		testSessionScopeContext(1, "admin-user"), types.TenantRoleContextKey, types.TenantRoleAdmin,
	)
	_, err = svc.ListSessions(adminCtx, &types.SessionListQuery{ChatKind: "group"})
	require.NoError(t, err)
}

func TestChannelSessionAdminReadsButOwnerOnlyPinnedAndClear(t *testing.T) {
	svc, db := newTestSessionService(t)
	require.NoError(t, db.AutoMigrate(&testListSessionsIMChannelSession{}))

	channel := &types.Session{TenantID: 1, UserID: "wecom-open-id", Title: "channel"}
	own := &types.Session{TenantID: 1, UserID: "admin-user", Title: "own"}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(own).Error)
	require.NoError(t, db.Create(&testListSessionsIMChannelSession{
		SessionID: channel.ID, Platform: "wecom",
	}).Error)

	adminCtx := context.WithValue(
		testSessionScopeContext(1, "admin-user"), types.TenantRoleContextKey, types.TenantRoleAdmin,
	)
	viewerCtx := context.WithValue(
		testSessionScopeContext(1, "viewer-user"), types.TenantRoleContextKey, types.TenantRoleViewer,
	)

	got, err := svc.GetSession(adminCtx, channel.ID)
	require.NoError(t, err, "admin console must read channel sessions")
	require.Equal(t, "wecom", got.IMPlatform)
	_, err = svc.GetSession(viewerCtx, channel.ID)
	require.ErrorIs(t, err, apperrors.ErrSessionNotFound)

	affected, err := svc.SetSessionPinned(adminCtx, channel.ID, true)
	require.NoError(t, err)
	require.Zero(t, affected, "pinning another owner's channel session must not touch rows")

	affected, err = svc.SetSessionPinned(adminCtx, own.ID, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, affected)

	messages := &messageService{sessionRepo: svc.sessionRepo}
	require.ErrorIs(t, messages.ClearSessionMessages(adminCtx, channel.ID), apperrors.ErrSessionNotFound,
		"clearing a channel transcript must stay owner-scoped")
	var stored types.Session
	require.NoError(t, db.First(&stored, "id = ?", channel.ID).Error)
	require.False(t, stored.DeletedAt.Valid)
}

// TestListSessionsFullAccessAPIKeyChannelRead pins the external channel API:
// a full-access machine key may read tenant-wide channel traffic, while a
// chat/retrieve key stays outside it. Passing the route gate is not enough at
// the service boundary because the same query can be issued through the
// ordinary session list.
func TestListSessionsFullAccessAPIKeyChannelRead(t *testing.T) {
	svc, db := newTestSessionService(t)
	require.NoError(t, db.AutoMigrate(&testListSessionsIMChannelSession{}))
	channel := &types.Session{TenantID: 1, UserID: "wecom-open-id", Title: "channel"}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(&testListSessionsIMChannelSession{
		SessionID: channel.ID, Platform: "wecom",
	}).Error)

	viewerCtx := context.WithValue(
		testSessionScopeContext(1, "viewer-user"), types.TenantRoleContextKey, types.TenantRoleViewer,
	)
	chatKeyCtx := types.WithTenantAPIKeyScope(viewerCtx, types.TenantAPIKeyScope{KeyID: 7})
	_, err := svc.ListSessions(chatKeyCtx, &types.SessionListQuery{Source: "wecom"})
	require.Error(t, err, "a non-full-access API key must not read tenant-wide channel traffic")

	fullKeyCtx := types.WithTenantAPIKeyScope(viewerCtx, types.TenantAPIKeyScope{
		KeyID: 8, FullAccess: true, RateLimitPerMinute: 60,
	})
	page, err := svc.ListSessions(fullKeyCtx, &types.SessionListQuery{Source: "wecom"})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)

	page, err = svc.ListSessions(fullKeyCtx, &types.SessionListQuery{SessionID: channel.ID})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total)
}

// TestListSessionsOrdinaryListHidesIMChannelSessions pins the channel-metadata
// boundary for the unfiltered session list and the agent_id filter. A Viewer or
// chat-capability API key must not discover IM channel sessions (whose
// sessions.user_id is empty, matching the legacy ownerless fallback) nor filter
// by their IM agent; only Admin+ or a full-access API key may do either.
func TestListSessionsOrdinaryListHidesIMChannelSessions(t *testing.T) {
	svc, db := newTestSessionService(t)
	require.NoError(t, db.AutoMigrate(&testListSessionsIMChannelSession{}))

	channel := &types.Session{TenantID: 1, Title: "customer question title"}
	own := &types.Session{TenantID: 1, UserID: "viewer-user", Title: "own web chat"}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, db.Create(own).Error)
	require.NoError(t, db.Create(&testListSessionsIMChannelSession{
		SessionID: channel.ID, Platform: "wecom", AgentID: "builtin-quick-answer",
		UserID: "wecom-open-id",
	}).Error)

	viewerCtx := context.WithValue(
		testSessionScopeContext(1, "viewer-user"), types.TenantRoleContextKey, types.TenantRoleViewer,
	)
	page, err := svc.ListSessions(viewerCtx, &types.SessionListQuery{})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total, "unfiltered viewer list must not include IM channel sessions")
	items := page.Data.([]*types.SessionListItem)
	require.Len(t, items, 1)
	require.Equal(t, own.ID, items[0].ID)

	for _, query := range []*types.SessionListQuery{
		{AgentID: "builtin-quick-answer"},
		{SessionID: channel.ID},
	} {
		_, err = svc.ListSessions(viewerCtx, query)
		require.Error(t, err, "viewer must not reach channel filters")
	}

	apiKeyCtx := types.WithTenantAPIKeyScope(viewerCtx, types.TenantAPIKeyScope{KeyID: 7})
	page, err = svc.ListSessions(apiKeyCtx, &types.SessionListQuery{})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total,
		"chat-capability API key must not see IM channel sessions in the ordinary list")
	require.Equal(t, own.ID, page.Data.([]*types.SessionListItem)[0].ID)

	_, err = svc.ListSessions(apiKeyCtx, &types.SessionListQuery{AgentID: "builtin-quick-answer"})
	require.Error(t, err, "chat-capability API key must not filter by IM agent")

	adminCtx := context.WithValue(
		testSessionScopeContext(1, "admin-user"), types.TenantRoleContextKey, types.TenantRoleAdmin,
	)
	page, err = svc.ListSessions(adminCtx, &types.SessionListQuery{AgentID: "builtin-quick-answer"})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total, "admin may filter channel sessions by agent")
	require.Equal(t, channel.ID, page.Data.([]*types.SessionListItem)[0].ID)

	fullKeyCtx := types.WithTenantAPIKeyScope(viewerCtx, types.TenantAPIKeyScope{
		KeyID: 8, FullAccess: true, RateLimitPerMinute: 60,
	})
	page, err = svc.ListSessions(fullKeyCtx, &types.SessionListQuery{AgentID: "builtin-quick-answer"})
	require.NoError(t, err)
	require.EqualValues(t, 1, page.Total, "full-access API key may filter channel sessions by agent")
}
