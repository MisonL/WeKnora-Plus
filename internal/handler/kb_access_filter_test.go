package handler

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

type fakeKBBatch struct {
	kbs  []*types.KnowledgeBase
	err  error
	seen []string
}

func (f *fakeKBBatch) GetKnowledgeBasesByIDsOnly(
	_ context.Context, ids []string,
) ([]*types.KnowledgeBase, error) {
	f.seen = append(f.seen, ids...)
	return f.kbs, f.err
}

type fakeRowVisibility struct {
	denied map[string]struct{}
	err    error
	calls  int
}

func (f *fakeRowVisibility) FilterVisible(
	_ context.Context, kbs []*types.KnowledgeBase, _ types.Caller,
) ([]*types.KnowledgeBase, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := make([]*types.KnowledgeBase, 0, len(kbs))
	for _, kb := range kbs {
		if _, hidden := f.denied[kb.ID]; hidden {
			continue
		}
		out = append(out, kb)
	}
	return out, nil
}

func knowledgeRows(ids ...string) []*types.Knowledge {
	rows := make([]*types.Knowledge, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, &types.Knowledge{ID: "k-" + id, KnowledgeBaseID: id})
	}
	return rows
}

func memberCtx(userID string) context.Context {
	return types.WithCaller(context.Background(), types.Caller{
		TenantID: 7, UserID: userID, Role: types.TenantRoleViewer,
	})
}

func TestFilterKnowledgeRowsDropsHiddenKB(t *testing.T) {
	lookup := &fakeKBBatch{kbs: []*types.KnowledgeBase{
		{ID: "open", TenantID: 7, AccessMode: types.KBAccessModeWorkspace},
		{ID: "private", TenantID: 7, AccessMode: types.KBAccessModeRestricted},
	}}
	visibility := &fakeRowVisibility{denied: map[string]struct{}{"private": {}}}

	rows, err := filterKnowledgeRowsByKBPermission(
		memberCtx("member"), lookup, visibility, knowledgeRows("open", "private", "open"),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if row.KnowledgeBaseID == "private" {
			t.Fatalf("restricted row survived filtering: %+v", row)
		}
	}
	// Distinct KB ids only, so the lookup is not repeated per document.
	if len(lookup.seen) != 2 {
		t.Fatalf("lookup ids = %v, want 2 distinct", lookup.seen)
	}
}

func TestFilterKnowledgeRowsBypassesMachinesAndAdmins(t *testing.T) {
	cases := map[string]context.Context{
		"admin": types.WithCaller(context.Background(), types.Caller{
			TenantID: 7, UserID: "admin", Role: types.TenantRoleAdmin,
		}),
		"machine": types.WithCaller(context.Background(), types.Caller{TenantID: 7}),
		"api key": types.WithTenantAPIKeyScope(memberCtx("member"), types.TenantAPIKeyScope{
			KeyID: 1, ScopeType: types.APIKeyScopeTenant, FullAccess: true,
		}),
	}
	for name, ctx := range cases {
		visibility := &fakeRowVisibility{denied: map[string]struct{}{"private": {}}}
		rows, err := filterKnowledgeRowsByKBPermission(
			ctx, &fakeKBBatch{}, visibility, knowledgeRows("open", "private"),
		)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", name, err)
		}
		if len(rows) != 2 {
			t.Fatalf("%s: rows = %d, want 2", name, len(rows))
		}
		if visibility.calls != 0 {
			t.Fatalf("%s: FilterVisible called %d times, want 0", name, visibility.calls)
		}
	}
}

func TestFilterKnowledgeRowsFailsClosedOnLookupError(t *testing.T) {
	lookup := &fakeKBBatch{err: stderrors.New("db down")}
	rows, err := filterKnowledgeRowsByKBPermission(
		memberCtx("member"), lookup, &fakeRowVisibility{}, knowledgeRows("open"),
	)
	if err == nil {
		t.Fatalf("expected error, got rows %+v", rows)
	}
}

func TestFilterKnowledgeRowsWithoutPermissionServicePassesThrough(t *testing.T) {
	rows, err := filterKnowledgeRowsByKBPermission(
		memberCtx("member"), &fakeKBBatch{}, nil, knowledgeRows("open", "private"),
	)
	if err != nil || len(rows) != 2 {
		t.Fatalf("rows = %d (err %v), want 2", len(rows), err)
	}
}
