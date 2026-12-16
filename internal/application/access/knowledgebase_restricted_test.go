package access

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

type grantScope struct {
	tenantID uint64
	kbID     string
	userID   string
}

type fakeGrantLookup struct {
	permissions map[grantScope]types.OrgMemberRole
	err         error
}

func (f *fakeGrantLookup) PermissionForUser(
	ctx context.Context, kbID string, userID string,
) (types.OrgMemberRole, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	tenantID, _ := types.TenantIDFromContext(ctx)
	if tenantID == 0 {
		// The production repository omits the tenant filter when the context
		// carries no workspace, so a zero value matches any workspace.
		for scope, permission := range f.permissions {
			if scope.kbID == kbID && scope.userID == userID {
				return permission, true, nil
			}
		}
		return "", false, nil
	}
	permission, ok := f.permissions[grantScope{tenantID: tenantID, kbID: kbID, userID: userID}]
	return permission, ok, nil
}

func restrictedKB(mode string) *types.KnowledgeBase {
	return &types.KnowledgeBase{ID: "kb-1", TenantID: 42, AccessMode: mode, CreatorID: "creator"}
}

func resolveRestricted(
	t *testing.T, mode string, caller types.Caller, required types.OrgMemberRole, grants KBGrantLookup,
) (*KBAccess, error) {
	t.Helper()
	// Production contexts carry the caller's workspace; grant lookups are
	// scoped by (tenant, KB, user), so the fixture must carry it too.
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(42))
	return ResolveKB(ctx, KBRequest{Caller: caller}, restrictedKB(mode), required, nil, nil, grants)
}

func TestResolveKBWorkspaceModeKeepsFullWorkspaceAccess(t *testing.T) {
	caller := types.Caller{TenantID: 42, UserID: "someone", Role: types.TenantRoleViewer}
	grant, err := resolveRestricted(t, types.KBAccessModeWorkspace, caller, types.OrgRoleEditor, nil)
	if err != nil {
		t.Fatalf("workspace KB denied: %v", err)
	}
	if grant.Permission != types.OrgRoleAdmin {
		t.Fatalf("permission = %q, want admin", grant.Permission)
	}
}

func TestResolveKBRestrictedWithoutGrantIsForbidden(t *testing.T) {
	caller := types.Caller{TenantID: 42, UserID: "someone", Role: types.TenantRoleContributor}
	_, err := resolveRestricted(t, types.KBAccessModeRestricted, caller, types.OrgRoleViewer, nil)
	if !stderrors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}
}

func TestResolveKBRestrictedGrantLevels(t *testing.T) {
	caller := types.Caller{TenantID: 42, UserID: "member", Role: types.TenantRoleViewer}
	grants := &fakeGrantLookup{permissions: map[grantScope]types.OrgMemberRole{
		{tenantID: 42, kbID: "kb-1", userID: "member"}: types.OrgRoleViewer,
	}}

	grant, err := resolveRestricted(t, types.KBAccessModeRestricted, caller, types.OrgRoleViewer, grants)
	if err != nil || grant.Permission != types.OrgRoleViewer {
		t.Fatalf("viewer grant = %+v (err %v), want viewer", grant, err)
	}
	if !grant.ExplicitGrant {
		t.Fatal("member grant must be marked explicit so write guards can honor it")
	}
	_, err = resolveRestricted(t, types.KBAccessModeRestricted, caller, types.OrgRoleEditor, grants)
	if !stderrors.Is(err, ErrForbidden) {
		t.Fatalf("editor requirement passed with viewer grant: %v", err)
	}
}

func TestResolveKBRestrictedAdminsAndCreatorAlwaysPass(t *testing.T) {
	for _, caller := range []types.Caller{
		{TenantID: 42, UserID: "admin", Role: types.TenantRoleAdmin},
		{TenantID: 42, UserID: "creator", Role: types.TenantRoleViewer},
	} {
		grant, err := resolveRestricted(t, types.KBAccessModeRestricted, caller, types.OrgRoleEditor, nil)
		if err != nil || grant.Permission != types.OrgRoleAdmin {
			t.Fatalf("caller %+v = %+v (err %v), want admin", caller, grant, err)
		}
		if grant.ExplicitGrant {
			t.Fatal("workspace admin/creator access is not a delegated grant")
		}
	}
}

// TestResolveKBRestrictedIgnoresOwnWorkspaceShare pins the share fallback
// boundary: a share back to an organization that contains the KB's own
// workspace must not re-admit members the restricted mode excluded.
func TestResolveKBRestrictedIgnoresOwnWorkspaceShare(t *testing.T) {
	caller := types.Caller{TenantID: 42, UserID: "member", Role: types.TenantRoleContributor}
	shares := &shareLookup{permission: types.OrgRoleAdmin}
	kb := restrictedKB(types.KBAccessModeRestricted)
	_, err := ResolveKB(context.Background(), KBRequest{Caller: caller}, kb,
		types.OrgRoleViewer, shares, nil, nil)
	if !stderrors.Is(err, ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden for a same-workspace share", err)
	}
}

func TestResolveKBRestrictedMachinePrincipalsKeepAccess(t *testing.T) {
	apiKeyCtx := types.WithTenantAPIKeyScope(context.Background(), types.TenantAPIKeyScope{
		KeyID: 1, ScopeType: types.APIKeyScopeTenant, FullAccess: true,
	})
	kb := restrictedKB(types.KBAccessModeRestricted)
	// An API key still gets the KB allowlist enforced by ResolveKB; a
	// full-access key passes that check and must not be blocked by the member
	// grant requirement.
	if _, err := ResolveKB(apiKeyCtx, KBRequest{
		Caller: types.Caller{TenantID: 42, UserID: "synthetic"},
	}, kb, types.OrgRoleEditor, nil, nil, nil); err != nil {
		t.Fatalf("API key caller denied: %v", err)
	}
	// Background/system callers carry no user id.
	if _, err := ResolveKB(context.Background(), KBRequest{
		Caller: types.Caller{TenantID: 42},
	}, kb, types.OrgRoleEditor, nil, nil); err != nil {
		t.Fatalf("machine caller denied: %v", err)
	}
}
