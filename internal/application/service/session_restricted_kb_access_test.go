package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type restrictedKBListService struct {
	interfaces.KnowledgeBaseService
	kbs []*types.KnowledgeBase
}

func (s *restrictedKBListService) ListKnowledgeBases(context.Context) ([]*types.KnowledgeBase, error) {
	return s.kbs, nil
}

func (s *restrictedKBListService) GetKnowledgeBasesByIDsOnly(
	_ context.Context, ids []string,
) ([]*types.KnowledgeBase, error) {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	out := make([]*types.KnowledgeBase, 0, len(ids))
	for _, kb := range s.kbs {
		if wanted[kb.ID] {
			out = append(out, kb)
		}
	}
	return out, nil
}

type restrictedGrantService struct {
	interfaces.KBPermissionService
	grants map[string]map[string]types.OrgMemberRole // userID -> kbID -> permission
}

func (s *restrictedGrantService) PermissionForUser(
	_ context.Context, kbID string, userID string,
) (types.OrgMemberRole, bool, error) {
	permission, ok := s.grants[userID][kbID]
	return permission, ok, nil
}

func restrictedKBFixture() ([]*types.KnowledgeBase, *restrictedKBListService, *restrictedGrantService) {
	kbs := []*types.KnowledgeBase{
		{ID: "kb-open", TenantID: 10000, Name: "open", AccessMode: types.KBAccessModeWorkspace},
		{
			ID: "kb-granted", TenantID: 10000, Name: "granted",
			AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		},
		{
			ID: "kb-secret", TenantID: 10000, Name: "secret",
			AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		},
	}
	list := &restrictedKBListService{kbs: kbs}
	grants := &restrictedGrantService{grants: map[string]map[string]types.OrgMemberRole{
		"member": {"kb-granted": types.OrgRoleViewer},
	}}
	return kbs, list, grants
}

func restrictedCallerContext(role types.TenantRole, userID string) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	return types.WithCaller(ctx, types.Caller{TenantID: 10000, UserID: userID, Role: role})
}

func TestResolveKnowledgeBasesFromAgentAllSkipsRestrictedWithoutGrant(t *testing.T) {
	_, kbService, grants := restrictedKBFixture()
	svc := &sessionService{
		knowledgeBaseService: kbService,
		kbPermissionService:  grants,
	}
	agent := &types.CustomAgent{
		ID: "agent-all", TenantID: 10000,
		Config: types.CustomAgentConfig{KBSelectionMode: "all"},
	}

	viewerCtx := restrictedCallerContext(types.TenantRoleViewer, "member")
	kbIDs := svc.resolveKnowledgeBasesFromAgent(viewerCtx, agent, 10000)
	require.ElementsMatch(t, []string{"kb-open", "kb-granted"}, kbIDs,
		"all-mode agent must not expose a restricted KB without a member grant")

	adminCtx := restrictedCallerContext(types.TenantRoleAdmin, "admin")
	kbIDs = svc.resolveKnowledgeBasesFromAgent(adminCtx, agent, 10000)
	require.ElementsMatch(t, []string{"kb-open", "kb-granted", "kb-secret"}, kbIDs,
		"workspace admins keep access to restricted KBs")
}

func TestBuildSearchTargetsSkipsRestrictedKBWithoutGrant(t *testing.T) {
	_, kbService, grants := restrictedKBFixture()
	svc := &sessionService{
		knowledgeBaseService: kbService,
		kbPermissionService:  grants,
	}
	viewerCtx := restrictedCallerContext(types.TenantRoleViewer, "member")
	targets, err := svc.buildSearchTargets(viewerCtx, 10000,
		[]string{"kb-open", "kb-secret", "kb-granted"}, nil, nil)
	require.NoError(t, err)
	got := make([]string, 0, len(targets))
	for _, target := range targets {
		got = append(got, target.KnowledgeBaseID)
	}
	require.ElementsMatch(t, []string{"kb-open", "kb-granted"}, got)

	adminCtx := restrictedCallerContext(types.TenantRoleAdmin, "admin")
	targets, err = svc.buildSearchTargets(adminCtx, 10000,
		[]string{"kb-open", "kb-secret", "kb-granted"}, nil, nil)
	require.NoError(t, err)
	got = got[:0]
	for _, target := range targets {
		got = append(got, target.KnowledgeBaseID)
	}
	require.ElementsMatch(t, []string{"kb-open", "kb-secret", "kb-granted"}, got)
}

func TestSuggestionKBLookupSkipsRestrictedWithoutGrant(t *testing.T) {
	_, kbService, grants := restrictedKBFixture()
	svc := &customAgentService{
		kbService:           kbService,
		kbPermissionService: grants,
	}
	viewerCtx := restrictedCallerContext(types.TenantRoleViewer, "member")
	groups := svc.groupKBIDsByEffectiveTenant(viewerCtx, []string{"kb-open", "kb-secret", "kb-granted"})
	require.Equal(t, []string{"kb-open", "kb-granted"}, groups[10000])

	adminCtx := restrictedCallerContext(types.TenantRoleAdmin, "admin")
	groups = svc.groupKBIDsByEffectiveTenant(adminCtx, []string{"kb-open", "kb-secret", "kb-granted"})
	require.ElementsMatch(t, []string{"kb-open", "kb-secret", "kb-granted"}, groups[10000])
}

func TestGetKnowledgeBatchWithSharedAccessSkipsRestrictedWithoutGrant(t *testing.T) {
	svc, db := newKnowledgeSharedAccessService(t, nil)
	_, kbService, grants := restrictedKBFixture()
	svc.kbService = kbService
	svc.kbPermissionService = grants
	seedKnowledge(t, db, &types.Knowledge{
		ID: "doc-secret", TenantID: 10000, KnowledgeBaseID: "kb-secret", Type: "file",
	})
	seedKnowledge(t, db, &types.Knowledge{
		ID: "doc-granted", TenantID: 10000, KnowledgeBaseID: "kb-granted", Type: "file",
	})

	viewerCtx := restrictedCallerContext(types.TenantRoleViewer, "member")
	rows, err := svc.GetKnowledgeBatchWithSharedAccess(viewerCtx, 10000, []string{"doc-secret", "doc-granted"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "doc-granted", rows[0].ID)
}
