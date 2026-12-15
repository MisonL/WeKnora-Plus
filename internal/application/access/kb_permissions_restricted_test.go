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

	grants := &fakeGrantLookup{permissions: map[string]types.OrgMemberRole{
		"member": types.OrgRoleViewer,
	}}
	allowed, err = NewKBPermissions(viewer, nil, grants).CheckKB(kb, types.OrgRoleViewer)
	if err != nil || !allowed {
		t.Fatalf("viewer grant for viewer = %v, %v; want allowed", allowed, err)
	}
	allowed, err = NewKBPermissions(viewer, nil, grants).CheckKB(kb, types.OrgRoleEditor)
	if err != nil || allowed {
		t.Fatalf("viewer grant for editor = %v, %v; want denied", allowed, err)
	}

	editorGrants := &fakeGrantLookup{permissions: map[string]types.OrgMemberRole{
		"member": types.OrgRoleEditor,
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
