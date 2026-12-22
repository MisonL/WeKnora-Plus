package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// writableShareLookup mimics CheckTenantKBPermission: editor shares are capped
// at viewer for a tenant Viewer caller.
type writableShareLookup map[string]types.OrgMemberRole

func (l writableShareLookup) CheckTenantKBPermission(
	_ context.Context, kbID string, _ uint64, role types.TenantRole,
) (types.OrgMemberRole, bool, error) {
	permission, ok := l[kbID]
	if ok && role == types.TenantRoleViewer {
		permission = types.OrgRoleViewer
	}
	return permission, ok, nil
}

type writableKBLookup map[string]*types.KnowledgeBase

func (l writableKBLookup) GetKnowledgeBasesByIDsOnly(
	_ context.Context, ids []string,
) ([]*types.KnowledgeBase, error) {
	out := make([]*types.KnowledgeBase, 0, len(ids))
	for _, id := range ids {
		if kb := l[id]; kb != nil {
			out = append(out, kb)
		}
	}
	return out, nil
}

type failingWritableKBLookup struct{}

func (failingWritableKBLookup) GetKnowledgeBasesByIDsOnly(
	context.Context, []string,
) ([]*types.KnowledgeBase, error) {
	return nil, errors.New("metadata unavailable")
}

type writableGrantLookup map[string]map[string]types.OrgMemberRole

func (l writableGrantLookup) PermissionForUser(
	_ context.Context, kbID string, userID string,
) (types.OrgMemberRole, bool, error) {
	permission, ok := l[userID][kbID]
	return permission, ok, nil
}

func writableKBFixture() (types.SearchTargets, writableShareLookup, writableKBLookup, writableGrantLookup) {
	targets := types.SearchTargets{
		{KnowledgeBaseID: "own", TenantID: 42},
		{KnowledgeBaseID: "shared-editor", TenantID: 7},
		{KnowledgeBaseID: "shared-viewer", TenantID: 7},
		{KnowledgeBaseID: "agent-scope", TenantID: 7},
		{KnowledgeBaseID: "restricted-viewer", TenantID: 42},
		{KnowledgeBaseID: "restricted-editor", TenantID: 42},
	}
	shares := writableShareLookup{"shared-editor": types.OrgRoleEditor, "shared-viewer": types.OrgRoleViewer}
	kbs := writableKBLookup{
		"own":           {ID: "own", TenantID: 42, AccessMode: types.KBAccessModeWorkspace},
		"shared-editor": {ID: "shared-editor", TenantID: 7, AccessMode: types.KBAccessModeWorkspace},
		"shared-viewer": {ID: "shared-viewer", TenantID: 7, AccessMode: types.KBAccessModeWorkspace},
		"agent-scope":   {ID: "agent-scope", TenantID: 7, AccessMode: types.KBAccessModeWorkspace},
		"restricted-viewer": {
			ID: "restricted-viewer", TenantID: 42,
			AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		},
		"restricted-editor": {
			ID: "restricted-editor", TenantID: 42,
			AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		},
	}
	grants := writableGrantLookup{
		"u": {
			"restricted-viewer": types.OrgRoleViewer,
			"restricted-editor": types.OrgRoleEditor,
		},
	}
	return targets, shares, kbs, grants
}

func TestKBWritableIDs(t *testing.T) {
	targets, shares, kbs, grants := writableKBFixture()
	caller := func(role types.TenantRole, userID string) context.Context {
		return types.WithCaller(context.Background(), types.Caller{TenantID: 42, UserID: userID, Role: role})
	}
	apiKey := func(scope types.TenantAPIKeyScope) context.Context {
		return types.WithTenantAPIKeyScope(caller(types.TenantRoleViewer, "system-42"), scope)
	}

	require.Equal(t, []string{"own", "shared-editor", "restricted-editor"},
		kbWritableIDs(caller(types.TenantRoleContributor, "u"), shares, grants, kbs, targets, true))
	require.Equal(t, []string{"own", "restricted-viewer", "restricted-editor"},
		kbWritableIDs(caller(types.TenantRoleContributor, ""), shares, grants, kbs, targets, true),
		"callers without a user do not expand through org shares; machine principals keep restricted KBs")
	require.NotContains(t,
		kbWritableIDs(caller(types.TenantRoleContributor, "u"), shares, grants, kbs, targets, true),
		"restricted-viewer", "a viewer member grant must never make a restricted KB writable")

	// A tenant Viewer (also the IM / embed / MCP endpoint principals) is
	// read-only, like on the HTTP write routes; with RBAC enforcement off the
	// role check only logs, but a share never grants a Viewer more than read.
	require.Empty(t, kbWritableIDs(caller(types.TenantRoleViewer, "u"), shares, grants, kbs, targets, true))
	require.Equal(t, []string{"own", "restricted-editor"},
		kbWritableIDs(caller(types.TenantRoleViewer, "u"), shares, grants, kbs, targets, false))

	// Embed visitors stay read-only regardless of the RBAC switch: with RBAC
	// off the role check above is skipped, which must not turn an embed Viewer
	// into a writer of workspace KBs.
	embedCaller := types.WithPrincipalAuthSource(caller(types.TenantRoleViewer, "u"), types.AuthSourceEmbed)
	require.Empty(t, kbWritableIDs(embedCaller, shares, grants, kbs, targets, false))

	// Scoped API keys write only with the ingest capability.
	chatOnly := types.TenantAPIKeyScope{Capabilities: types.StringArray{string(types.APIKeyCapabilityChat)}}
	require.Empty(t, kbWritableIDs(apiKey(chatOnly), shares, grants, kbs, targets, true))
	ingest := types.TenantAPIKeyScope{Capabilities: types.StringArray{string(types.APIKeyCapabilityIngest)}}
	require.Equal(t, []string{"own", "restricted-viewer", "restricted-editor"},
		kbWritableIDs(apiKey(ingest), shares, grants, kbs, targets, true))

	// A metadata load failure must fail closed rather than treat every target
	// as a same-tenant workspace KB.
	require.Empty(t, kbWritableIDs(caller(types.TenantRoleContributor, "u"), shares, grants,
		failingWritableKBLookup{}, targets, true))
}
