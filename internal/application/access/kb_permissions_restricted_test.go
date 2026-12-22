package access

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func restrictedPermissionContext(role types.TenantRole, userID string) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(42))
	ctx = context.WithValue(ctx, types.UserIDContextKey, userID)
	return context.WithValue(ctx, types.TenantRoleContextKey, role)
}

func TestKBPermissionsCheckKBHonorsRestrictedAccessMode(t *testing.T) {
	kb := &types.KnowledgeBase{
		ID: "kb-r", TenantID: 42, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
	}
	workspaceKB := &types.KnowledgeBase{
		ID: "kb-w", TenantID: 42, AccessMode: types.KBAccessModeWorkspace,
	}
	viewer := restrictedPermissionContext(types.TenantRoleViewer, "member")

	allowed, err := NewKBPermissions(viewer, nil).CheckKB(kb, types.OrgRoleViewer)
	if err != nil || allowed {
		t.Fatalf("restricted KB without grant = %v, %v; want denied", allowed, err)
	}
	allowed, err = NewKBPermissions(viewer, nil).CheckKB(workspaceKB, types.OrgRoleViewer)
	if err != nil || !allowed {
		t.Fatalf("workspace KB viewer = %v, %v; want allowed", allowed, err)
	}

	grants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-r", userID: "member"}: types.OrgRoleViewer,
	}}
	allowed, err = NewKBPermissions(viewer, nil, grants).CheckKB(kb, types.OrgRoleViewer)
	if err != nil || !allowed {
		t.Fatalf("viewer grant for viewer = %v, %v; want allowed", allowed, err)
	}
	allowed, err = NewKBPermissions(viewer, nil, grants).CheckKB(kb, types.OrgRoleEditor)
	if err != nil || allowed {
		t.Fatalf("viewer grant for editor = %v, %v; want denied", allowed, err)
	}

	editorGrants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-r", userID: "member"}: types.OrgRoleEditor,
	}}
	allowed, err = NewKBPermissions(viewer, nil, editorGrants).CheckKB(kb, types.OrgRoleEditor)
	if err != nil || !allowed {
		t.Fatalf("editor grant for editor = %v, %v; want allowed", allowed, err)
	}

	for _, caller := range []struct {
		name string
		ctx  context.Context
	}{
		{"admin", restrictedPermissionContext(types.TenantRoleAdmin, "admin")},
		{"creator", restrictedPermissionContext(types.TenantRoleViewer, "creator")},
		{"machine", restrictedPermissionContext(types.TenantRoleViewer, "")},
	} {
		allowed, err = NewKBPermissions(caller.ctx, nil).CheckKB(kb, types.OrgRoleViewer)
		if err != nil || !allowed {
			t.Fatalf("%s restricted access = %v, %v; want allowed", caller.name, allowed, err)
		}
	}

	lookupErr := stderrors.New("grant lookup unavailable")
	_, err = NewKBPermissions(viewer, nil, &fakeGrantLookup{err: lookupErr}).CheckKB(kb, types.OrgRoleViewer)
	if !stderrors.Is(err, lookupErr) {
		t.Fatalf("grant lookup error = %v, want %v", err, lookupErr)
	}

	apiKeyCtx := types.WithTenantAPIKeyScope(viewer, types.TenantAPIKeyScope{
		KeyID: 1, FullAccess: true,
	})
	allowed, err = NewKBPermissions(apiKeyCtx, nil).CheckKB(kb, types.OrgRoleViewer)
	if err != nil || !allowed {
		t.Fatalf("API key caller restricted access = %v, %v; want allowed", allowed, err)
	}
}

func TestKBPermissionsCheckWriteKBHonorsRestrictedGrants(t *testing.T) {
	kb := &types.KnowledgeBase{
		ID: "kb-r", TenantID: 42, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
	}
	workspaceKB := &types.KnowledgeBase{
		ID: "kb-w", TenantID: 42, AccessMode: types.KBAccessModeWorkspace,
	}
	member := restrictedPermissionContext(types.TenantRoleContributor, "member")

	writable, err := NewKBPermissions(member, nil).CheckWriteKB(kb)
	if err != nil || writable {
		t.Fatalf("restricted KB without grant write = %v, %v; want denied", writable, err)
	}
	writable, err = NewKBPermissions(member, nil).CheckWriteKB(workspaceKB)
	if err != nil || !writable {
		t.Fatalf("workspace KB write = %v, %v; want allowed", writable, err)
	}

	viewerGrants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-r", userID: "member"}: types.OrgRoleViewer,
	}}
	writable, err = NewKBPermissions(member, nil, viewerGrants).CheckWriteKB(kb)
	if err != nil || writable {
		t.Fatalf("viewer member grant write = %v, %v; want denied", writable, err)
	}
	editorGrants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-r", userID: "member"}: types.OrgRoleEditor,
	}}
	writable, err = NewKBPermissions(member, nil, editorGrants).CheckWriteKB(kb)
	if err != nil || !writable {
		t.Fatalf("editor member grant write = %v, %v; want allowed", writable, err)
	}

	for _, caller := range []struct {
		name string
		ctx  context.Context
	}{
		{"admin", restrictedPermissionContext(types.TenantRoleAdmin, "admin")},
		{"creator", restrictedPermissionContext(types.TenantRoleViewer, "creator")},
		{"machine", restrictedPermissionContext(types.TenantRoleViewer, "")},
	} {
		writable, err = NewKBPermissions(caller.ctx, nil).CheckWriteKB(kb)
		if err != nil || !writable {
			t.Fatalf("%s restricted write = %v, %v; want allowed", caller.name, writable, err)
		}
	}

	lookupErr := stderrors.New("grant lookup unavailable")
	_, err = NewKBPermissions(member, nil, &fakeGrantLookup{err: lookupErr}).CheckWriteKB(kb)
	if !stderrors.Is(err, lookupErr) {
		t.Fatalf("grant lookup error = %v, want %v", err, lookupErr)
	}

	// Embed channels stay read-only and are exempt from the restricted-mode
	// tightening this round (docs/specs/2026-12-14-per-kb-permissions.md).
	embedCtx := restrictedPermissionContext(types.TenantRoleViewer, "embed-ch1")
	embedCtx = types.WithPrincipalAuthSource(embedCtx, types.AuthSourceEmbed)
	allowed, err := NewKBPermissions(embedCtx, nil).CheckKB(kb, types.OrgRoleViewer)
	if err != nil || !allowed {
		t.Fatalf("embed viewer read = %v, %v; want allowed", allowed, err)
	}
	allowed, err = NewKBPermissions(embedCtx, nil).CheckKB(kb, types.OrgRoleEditor)
	if err != nil || allowed {
		t.Fatalf("embed editor check = %v, %v; want denied", allowed, err)
	}
	writable, err = NewKBPermissions(embedCtx, nil).CheckWriteKB(kb)
	if err != nil || writable {
		t.Fatalf("embed write = %v, %v; want denied", writable, err)
	}

	caller := types.Caller{TenantID: 42, UserID: "embed-ch1", Role: types.TenantRoleViewer}
	grant, err := ResolveKB(embedCtx, KBRequest{Caller: caller}, kb, types.OrgRoleViewer, nil, nil)
	if err != nil || grant == nil {
		t.Fatalf("ResolveKB embed viewer = %v, %v; want allowed", grant, err)
	}
	if _, err := ResolveKB(embedCtx, KBRequest{Caller: caller}, kb, types.OrgRoleEditor, nil, nil); err == nil {
		t.Fatal("ResolveKB embed editor must be denied")
	}
}

// TestKBPermissionsGrantLookupIsScopedByWorkspaceAndKB pins the lookup
// contract: a grant for another KB, another workspace or another user must not
// admit the caller. When the context carries a workspace, the production
// repository filters on all three.
func TestKBPermissionsGrantLookupIsScopedByWorkspaceAndKB(t *testing.T) {
	kb := &types.KnowledgeBase{
		ID: "kb-r", TenantID: 42, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
	}
	ctx := restrictedPermissionContext(types.TenantRoleViewer, "member")

	cases := map[string]*fakeGrantLookup{
		"other KB": {permissions: map[grantScope]types.OrgMemberRole{
			{tenantID: 42, kbID: "kb-other", userID: "member"}: types.OrgRoleEditor,
		}},
		"other workspace": {permissions: map[grantScope]types.OrgMemberRole{
			{tenantID: 99, kbID: "kb-r", userID: "member"}: types.OrgRoleEditor,
		}},
		"other user": {permissions: map[grantScope]types.OrgMemberRole{
			{tenantID: 42, kbID: "kb-r", userID: "someone-else"}: types.OrgRoleEditor,
		}},
	}
	for name, grants := range cases {
		allowed, err := NewKBPermissions(ctx, nil, grants).CheckKB(kb, types.OrgRoleViewer)
		if err != nil || allowed {
			t.Fatalf("%s grant leaked into kb-r: allowed=%v err=%v", name, allowed, err)
		}
	}
}

func TestResolveKBRestrictedSharedAgentGrantsViewerReadOnly(t *testing.T) {
	caller := types.Caller{TenantID: 42, UserID: "member", Role: types.TenantRoleViewer}
	ctx := restrictedPermissionContext(types.TenantRoleViewer, "member")
	agents := &agentLookup{any: true}

	grant, err := ResolveKB(ctx, KBRequest{Caller: caller},
		restrictedKB(types.KBAccessModeRestricted), types.OrgRoleViewer, nil, agents)
	if err != nil || grant == nil || grant.Permission != types.OrgRoleViewer {
		t.Fatalf("shared agent read = %+v (err %v), want viewer", grant, err)
	}
	if grant.ExplicitGrant {
		t.Fatal("a shared agent scope is not a member grant")
	}
	forbidden, err := ResolveKB(ctx, KBRequest{Caller: caller},
		restrictedKB(types.KBAccessModeRestricted), types.OrgRoleEditor, nil, agents)
	if !stderrors.Is(err, ErrForbidden) {
		t.Fatalf("shared agent editor requirement = %+v (err %v), want ErrForbidden", forbidden, err)
	}
}

func TestResolveKBRestrictedSyntheticAndAPIKeyCallers(t *testing.T) {
	kb := restrictedKB(types.KBAccessModeRestricted)
	synthetic := types.Caller{TenantID: 42, UserID: "system-42", Role: types.TenantRoleViewer}
	ctx := restrictedPermissionContext(types.TenantRoleViewer, "system-42")
	if _, err := ResolveKB(ctx, KBRequest{Caller: synthetic}, kb, types.OrgRoleEditor, nil, nil); err != nil {
		t.Fatalf("system-<digits> caller denied: %v", err)
	}

	apiKeyCtx := func(kbs ...string) context.Context {
		return types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{
			KeyID:            1,
			ScopeType:        types.APIKeyScopeTenant,
			KnowledgeBaseIDs: types.StringArray(kbs),
		})
	}
	if _, err := ResolveKB(apiKeyCtx("kb-1"), KBRequest{Caller: synthetic}, kb,
		types.OrgRoleEditor, nil, nil); err != nil {
		t.Fatalf("KB-allowlisted API key denied: %v", err)
	}
	if _, err := ResolveKB(apiKeyCtx("kb-2"), KBRequest{Caller: synthetic}, kb,
		types.OrgRoleEditor, nil, nil); err == nil {
		t.Fatal("API key outside the KB allowlist must be denied")
	}
}

// TestResolveKBRestrictedZeroTenantContextStillFindsGrant pins the access
// layer and the fixture's zero-tenant branch: with no workspace in the
// context the fake, like the repository, drops the tenant filter and still
// finds the grant. The repository's own no-filter behavior is covered in
// internal/application/repository/kb_grant_test.go.
func TestResolveKBRestrictedZeroTenantContextStillFindsGrant(t *testing.T) {
	kb := restrictedKB(types.KBAccessModeRestricted)
	caller := types.Caller{TenantID: 42, UserID: "member", Role: types.TenantRoleViewer}
	grants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-1", userID: "member"}: types.OrgRoleViewer,
	}}

	grant, err := ResolveKB(context.Background(), KBRequest{Caller: caller}, kb,
		types.OrgRoleViewer, nil, nil, grants)
	if err != nil || grant == nil || grant.Permission != types.OrgRoleViewer {
		t.Fatalf("zero-tenant context grant = %+v (err %v), want viewer", grant, err)
	}
	if !grant.ExplicitGrant {
		t.Fatal("the permission must come from the stored grant, not the fallback")
	}
}
