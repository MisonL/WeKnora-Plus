package handler

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// grantLookupKBService only needs the single lookup loadKB performs.
type grantLookupKBService struct {
	interfaces.KnowledgeBaseService
	kb  *types.KnowledgeBase
	err error
}

func (s *grantLookupKBService) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, s.err
}

// TestKBGrantLoadKBUsesCallerTenant guards the ACL takeover path: a KB-access
// guard scopes the request to the KB's owning tenant, so comparing against the
// execution tenant would let an admin of a workspace the KB is shared with
// manage the owner's grants.
func TestKBGrantLoadKBUsesCallerTenant(t *testing.T) {
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 2}
	h := &KBGrantHandler{kbService: &grantLookupKBService{kb: kb}}

	callerCtx := func(tenantID uint64) context.Context {
		ctx := types.WithCaller(context.Background(), types.Caller{
			UserID: "admin", TenantID: tenantID, Role: types.TenantRoleAdmin,
		})
		// The guard rewrites the execution tenant to the resource owner.
		return types.WithExecutionTenant(ctx, kb.TenantID)
	}

	if _, err := h.loadKB(callerCtx(kb.TenantID), kb.ID); err != nil {
		t.Fatalf("same-tenant admin rejected: %v", err)
	}
	if _, err := h.loadKB(callerCtx(3), kb.ID); err == nil {
		t.Fatal("admin of another workspace must not manage this KB's grants")
	}
}

func TestKBGrantLoadKBPropagatesNotFound(t *testing.T) {
	h := &KBGrantHandler{kbService: &grantLookupKBService{err: repository.ErrKnowledgeBaseNotFound}}
	ctx := types.WithCaller(context.Background(), types.Caller{UserID: "admin", TenantID: 2})
	if _, err := h.loadKB(ctx, "missing"); err == nil {
		t.Fatal("missing KB must surface an error")
	}
}
