package service

import (
	"context"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type restrictedSuggestionKBService struct {
	interfaces.KnowledgeBaseService
	kbs map[string]*types.KnowledgeBase
}

func (s *restrictedSuggestionKBService) GetKnowledgeBaseByIDOnly(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	if kb := s.kbs[id]; kb != nil {
		return kb, nil
	}
	return nil, ErrInvalidTenantID
}

type restrictedSuggestionPermissions struct {
	interfaces.KBPermissionService
	grants map[string]types.OrgMemberRole
}

func (s *restrictedSuggestionPermissions) PermissionForUser(
	_ context.Context, _ string, userID string,
) (types.OrgMemberRole, bool, error) {
	role, ok := s.grants[userID]
	return role, ok, nil
}

type suggestionAgentRepo struct {
	interfaces.CustomAgentRepository
	agent *types.CustomAgent
}

func (r *suggestionAgentRepo) GetAgentByID(
	_ context.Context, _ string, _ uint64,
) (*types.CustomAgent, error) {
	return r.agent, nil
}

// suggestionTargetFixture wires the minimum service needed to reach the
// explicit-target gate. The agent's starters are disabled so a request that
// passes the gate returns an empty list without touching chunk storage.
func suggestionTargetFixture(grants map[string]types.OrgMemberRole) *customAgentService {
	return &customAgentService{
		repo: &suggestionAgentRepo{agent: &types.CustomAgent{
			ID: "agent-1", TenantID: 1,
			Config: types.CustomAgentConfig{QuestionSuggestions: &types.QuestionSuggestionConfig{
				Starters: types.StarterSuggestionConfig{Enabled: false},
			}},
		}},
		kbService: &restrictedSuggestionKBService{kbs: map[string]*types.KnowledgeBase{
			"kb-r": {ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator"},
		}},
		kbPermissionService: &restrictedSuggestionPermissions{grants: grants},
	}
}

func suggestionTargetContext(role types.TenantRole) context.Context {
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "member", Role: role,
	})
	return context.WithValue(ctx, types.TenantIDContextKey, uint64(1))
}

// TestSuggestedQuestionsRejectsRestrictedExplicitTargets pins the wiring:
// the suggestion endpoint reads chunk content and returns document ids, so
// explicit kb_ids / knowledge_ids / tag scopes must run through the same
// restricted-access check as chat. Removing the gate makes these cases pass
// instead of fail.
func TestSuggestedQuestionsRejectsRestrictedExplicitTargets(t *testing.T) {
	cases := []struct {
		name         string
		kbIDs        []string
		knowledgeIDs []string
		tagScopes    []types.TagScope
	}{
		{name: "kb_ids", kbIDs: []string{"kb-r"}},
		{name: "knowledge_ids", knowledgeIDs: []string{"doc-r"}},
		{name: "tag_scopes", tagScopes: []types.TagScope{{KnowledgeBaseID: "kb-r", TagIDs: []string{"tag-1"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := suggestionTargetFixture(map[string]types.OrgMemberRole{})
			svc.knowledgeRepo = &suggestionDocRepo{docs: map[string]*types.Knowledge{
				"doc-r": {ID: "doc-r", TenantID: 1, KnowledgeBaseID: "kb-r"},
			}}
			_, err := svc.getSuggestedQuestions(
				suggestionTargetContext(types.TenantRoleContributor),
				"agent-1", tc.kbIDs, tc.knowledgeIDs, tc.tagScopes, 0, true,
			)
			require.Error(t, err)
			var appErr *apperrors.AppError
			require.ErrorAs(t, err, &appErr, "denial must be a typed app error, got %T: %v", err, err)
		})
	}
}

// TestSuggestedQuestionsAdmitsGrantedAndAdminCallers keeps the gate scoped to
// members without a grant: a viewer grant on the restricted KB and workspace
// admins must still get suggestions.
func TestSuggestedQuestionsAdmitsGrantedAndAdminCallers(t *testing.T) {
	svc := suggestionTargetFixture(map[string]types.OrgMemberRole{"member": types.OrgRoleViewer})
	_, err := svc.getSuggestedQuestions(
		suggestionTargetContext(types.TenantRoleContributor),
		"agent-1", []string{"kb-r"}, nil,
		[]types.TagScope{{KnowledgeBaseID: "kb-r", TagIDs: []string{"tag-1"}}}, 0, true,
	)
	require.NoError(t, err)

	admin := suggestionTargetFixture(map[string]types.OrgMemberRole{})
	_, err = admin.getSuggestedQuestions(
		suggestionTargetContext(types.TenantRoleAdmin),
		"agent-1", []string{"kb-r"}, nil, nil, 0, true,
	)
	require.NoError(t, err)
}
