package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

type fakeKBGrantRepo struct {
	grants map[string]*types.KnowledgeBaseGrant // kbID|userID
}

func newFakeKBGrantRepo() *fakeKBGrantRepo {
	return &fakeKBGrantRepo{grants: map[string]*types.KnowledgeBaseGrant{}}
}

func grantKey(kbID, userID string) string { return kbID + "|" + userID }

func (r *fakeKBGrantRepo) ListByKnowledgeBase(
	_ context.Context, tenantID uint64, kbID string,
) ([]*types.KnowledgeBaseGrant, error) {
	out := make([]*types.KnowledgeBaseGrant, 0)
	for _, grant := range r.grants {
		if grant.KnowledgeBaseID == kbID && grant.TenantID == tenantID {
			out = append(out, grant)
		}
	}
	return out, nil
}

func (r *fakeKBGrantRepo) Get(
	_ context.Context, tenantID uint64, kbID string, userID string,
) (*types.KnowledgeBaseGrant, error) {
	grant, ok := r.grants[grantKey(kbID, userID)]
	if !ok || (tenantID != 0 && grant.TenantID != tenantID) {
		return nil, repository.ErrKBGrantNotFound
	}
	return grant, nil
}

func (r *fakeKBGrantRepo) Upsert(
	_ context.Context, grant *types.KnowledgeBaseGrant,
) (*types.KnowledgeBaseGrant, error) {
	key := grantKey(grant.KnowledgeBaseID, grant.UserID)
	if existing, ok := r.grants[key]; ok {
		existing.Permission = grant.Permission
		return existing, nil
	}
	cloned := *grant
	r.grants[key] = &cloned
	return &cloned, nil
}

func (r *fakeKBGrantRepo) Delete(
	_ context.Context, tenantID uint64, kbID string, userID string,
) error {
	key := grantKey(kbID, userID)
	grant, ok := r.grants[key]
	if !ok || grant.TenantID != tenantID {
		return repository.ErrKBGrantNotFound
	}
	delete(r.grants, key)
	return nil
}

func (r *fakeKBGrantRepo) ListKnowledgeBaseIDsForUser(
	_ context.Context, tenantID uint64, userID string,
) ([]string, error) {
	ids := make([]string, 0)
	for _, grant := range r.grants {
		if grant.TenantID == tenantID && grant.UserID == userID {
			ids = append(ids, grant.KnowledgeBaseID)
		}
	}
	return ids, nil
}

type fakeKBUpdater struct {
	saved []*types.KnowledgeBase
}

func (u *fakeKBUpdater) UpdateKnowledgeBase(_ context.Context, kb *types.KnowledgeBase) error {
	u.saved = append(u.saved, kb)
	return nil
}

type fakeGrantUsers struct {
	users map[string]*types.User
}

func (u *fakeGrantUsers) GetUserByID(_ context.Context, id string) (*types.User, error) {
	if user, ok := u.users[id]; ok {
		return user, nil
	}
	return nil, repository.ErrUserNotFound
}

func newTestKBPermissionService() (*kbPermissionService, *fakeKBGrantRepo, *fakeKBUpdater) {
	grants := newFakeKBGrantRepo()
	updater := &fakeKBUpdater{}
	users := &fakeGrantUsers{users: map[string]*types.User{
		"user-in":  {ID: "user-in", TenantID: 42},
		"user-out": {ID: "user-out", TenantID: 7},
	}}
	return &kbPermissionService{grants: grants, kbRepo: updater, userRepo: users}, grants, updater
}

func TestKBPermissionSetGrantValidatesWorkspaceAndPermission(t *testing.T) {
	svc, grants, _ := newTestKBPermissionService()
	ctx := context.Background()

	if _, err := svc.SetGrant(ctx, 42, "kb-1", "user-out", types.OrgRoleViewer, "admin"); err == nil {
		t.Fatal("expected a member outside the workspace to be rejected")
	}
	if _, err := svc.SetGrant(ctx, 42, "kb-1", "user-in", types.OrgRoleAdmin, "admin"); err == nil {
		t.Fatal("expected admin to be rejected as a grant level")
	}
	grant, err := svc.SetGrant(ctx, 42, "kb-1", "user-in", types.OrgRoleEditor, "admin")
	if err != nil {
		t.Fatalf("SetGrant returned error: %v", err)
	}
	if grant.Permission != types.OrgRoleEditor || grant.TenantID != 42 {
		t.Fatalf("grant = %+v, want editor on tenant 42", grant)
	}
	updated, err := svc.SetGrant(ctx, 42, "kb-1", "user-in", types.OrgRoleViewer, "admin")
	if err != nil {
		t.Fatalf("second SetGrant returned error: %v", err)
	}
	if updated.Permission != types.OrgRoleViewer {
		t.Fatalf("permission = %q, want viewer", updated.Permission)
	}
	if len(grants.grants) != 1 {
		t.Fatalf("grants = %d rows, want 1", len(grants.grants))
	}
}

func TestKBPermissionRemoveGrant(t *testing.T) {
	svc, _, _ := newTestKBPermissionService()
	ctx := context.Background()
	if _, err := svc.SetGrant(ctx, 42, "kb-1", "user-in", types.OrgRoleViewer, "admin"); err != nil {
		t.Fatalf("SetGrant returned error: %v", err)
	}
	if err := svc.RemoveGrant(ctx, 42, "kb-1", "user-in"); err != nil {
		t.Fatalf("RemoveGrant returned error: %v", err)
	}
	if err := svc.RemoveGrant(ctx, 42, "kb-1", "user-in"); err == nil {
		t.Fatal("expected removing a missing grant to fail")
	}
}

func TestKBPermissionSetAccessModeSeedsCreatorGrant(t *testing.T) {
	svc, grants, updater := newTestKBPermissionService()
	ctx := context.Background()
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 42, CreatorID: "creator", AccessMode: types.KBAccessModeWorkspace}

	updated, err := svc.SetAccessMode(ctx, kb, types.KBAccessModeRestricted, "admin")
	if err != nil {
		t.Fatalf("SetAccessMode returned error: %v", err)
	}
	if updated.AccessMode != types.KBAccessModeRestricted {
		t.Fatalf("access mode = %q, want restricted", updated.AccessMode)
	}
	if len(updater.saved) != 1 {
		t.Fatalf("saved %d KBs, want 1", len(updater.saved))
	}
	creator, ok := grants.grants[grantKey("kb-1", "creator")]
	if !ok || creator.Permission != types.OrgRoleAdmin {
		t.Fatalf("creator grant = %+v, want admin", creator)
	}
	if _, err := svc.SetAccessMode(ctx, kb, types.KBAccessModeRestricted, "admin"); err != nil {
		t.Fatalf("idempotent SetAccessMode returned error: %v", err)
	}
	if len(updater.saved) != 1 {
		t.Fatalf("no-op SetAccessMode saved the KB again")
	}
}

func TestKBPermissionFilterVisible(t *testing.T) {
	svc, _, _ := newTestKBPermissionService()
	ctx := context.Background()
	if _, err := svc.SetGrant(ctx, 42, "kb-granted", "user-in", types.OrgRoleViewer, "admin"); err != nil {
		t.Fatalf("SetGrant returned error: %v", err)
	}
	kbs := []*types.KnowledgeBase{
		{ID: "kb-open", TenantID: 42, AccessMode: types.KBAccessModeWorkspace},
		{ID: "kb-restricted", TenantID: 42, AccessMode: types.KBAccessModeRestricted},
		{ID: "kb-granted", TenantID: 42, AccessMode: types.KBAccessModeRestricted},
		{ID: "kb-mine", TenantID: 42, AccessMode: types.KBAccessModeRestricted, CreatorID: "user-in"},
		// Another workspace's restricted KB reaches the caller through an
		// explicit KB share, so it must stay visible.
		{ID: "kb-shared-in", TenantID: 99, AccessMode: types.KBAccessModeRestricted},
	}
	caller := types.Caller{TenantID: 42, UserID: "user-in", Role: types.TenantRoleViewer}
	visible, err := svc.FilterVisible(ctx, kbs, caller)
	if err != nil {
		t.Fatalf("FilterVisible returned error: %v", err)
	}
	got := map[string]bool{}
	for _, kb := range visible {
		got[kb.ID] = true
	}
	for _, want := range []string{"kb-open", "kb-granted", "kb-mine", "kb-shared-in"} {
		if !got[want] {
			t.Fatalf("expected %s to be visible, got %v", want, got)
		}
	}
	if got["kb-restricted"] {
		t.Fatal("restricted KB without a grant must be hidden")
	}

	admin := types.Caller{TenantID: 42, UserID: "admin", Role: types.TenantRoleAdmin}
	visible, err = svc.FilterVisible(ctx, kbs, admin)
	if err != nil || len(visible) != len(kbs) {
		t.Fatalf("admin visible = %d (err %v), want all %d", len(visible), err, len(kbs))
	}
	machine := types.Caller{TenantID: 42}
	visible, err = svc.FilterVisible(ctx, kbs, machine)
	if err != nil || len(visible) != len(kbs) {
		t.Fatalf("machine visible = %d (err %v), want all %d", len(visible), err, len(kbs))
	}
	embedCtx := types.WithPrincipalAuthSource(ctx, types.AuthSourceEmbed)
	embedCaller := types.Caller{TenantID: 42, UserID: "embed-ch1", Role: types.TenantRoleViewer}
	visible, err = svc.FilterVisible(embedCtx, kbs, embedCaller)
	if err != nil || len(visible) != len(kbs) {
		t.Fatalf("embed visible = %d (err %v), want all %d", len(visible), err, len(kbs))
	}
}
