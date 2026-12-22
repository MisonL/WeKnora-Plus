package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type channelScopeRepo struct {
	interfaces.MessageRepository
	ownerCalls     int
	channelCalls   int
	channelKeyword string
	channelLimit   int
	channelIDs     int
}

func (r *channelScopeRepo) SearchMessagesByKeyword(
	_ context.Context, _ uint64, ownerID, _ string, _ []string, _ int,
) ([]*types.MessageWithSession, error) {
	r.ownerCalls++
	if ownerID != "alice" {
		return nil, nil
	}
	return nil, nil
}

func (r *channelScopeRepo) SearchChannelMessagesByKeyword(
	_ context.Context, _ uint64, keyword string, sessionIDs []string, limit int,
) ([]*types.MessageWithSession, error) {
	r.channelCalls++
	r.channelKeyword = keyword
	r.channelLimit = limit
	r.channelIDs = len(sessionIDs)
	return []*types.MessageWithSession{{
		Message:      types.Message{ID: "m1", SessionID: "s1", Role: "user", Content: "报销流程"},
		SessionTitle: "怎么报销",
	}}, nil
}

func TestSearchMessagesChannelScopeUsesChannelRepo(t *testing.T) {
	repo := &channelScopeRepo{}
	svc := &messageService{messageRepo: repo}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "alice")

	result, err := svc.SearchMessages(ctx, &types.MessageSearchParams{
		Query: "报销", Limit: 5, Scope: types.MessageSearchScopeChannel,
	})
	require.NoError(t, err)
	require.Equal(t, 1, repo.channelCalls)
	require.Zero(t, repo.ownerCalls, "channel scope must not fall back to the owner query")
	require.Equal(t, "报销", repo.channelKeyword)
	require.Equal(t, 15, repo.channelLimit, "channel search keeps the bounded over-fetch")
	require.Len(t, result.Items, 1)

	_, err = svc.SearchMessages(ctx, &types.MessageSearchParams{Query: "报销", Limit: 5})
	require.NoError(t, err)
	require.Equal(t, 1, repo.ownerCalls, "the default path stays owner-scoped")
	require.Equal(t, 1, repo.channelCalls)
}
