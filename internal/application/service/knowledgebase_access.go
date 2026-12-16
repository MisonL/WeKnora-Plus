package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// Service reads accept exact upstream grants. Otherwise cross-tenant reads
// require a user and organization permission resolved for the original caller.
func kbReadPermissions(
	ctx context.Context, shares access.KBShareLookup, grants ...access.KBGrantLookup,
) *access.KBPermissions {
	if types.CallerFromContext(ctx).UserID == "" {
		shares = nil
	}
	return access.NewKBPermissions(ctx, shares, grants...)
}

// kbWritableIDs returns the target KBs the caller may modify: workspace KBs
// in its own workspace, restricted KBs it can edit (admin, creator, machine
// principal or an editor member grant), and KBs shared to it with at least
// editor permission (capped by the caller's tenant role). A read grant — a
// viewer member grant, a viewer share or a shared agent's scope — never makes
// a KB writable.
//
// The caller must also be allowed to write KB content at all, as on the HTTP
// write routes: Contributor+ (a tenant Viewer stays read-only), or for a scoped
// API key the ingest capability, as in access.RequireKBWrite. Embed visitors
// stay read-only even when RBAC is not enforced. roleEnforced mirrors the RBAC
// rollout switch, under which role checks only log.
//
// KB metadata is loaded from lookup; a load failure fails closed (no writable
// KBs) instead of treating every target as a same-tenant workspace KB.
func kbWritableIDs(
	ctx context.Context,
	shares access.KBShareLookup,
	grants access.KBGrantLookup,
	lookup kbByIDsLookup,
	targets types.SearchTargets,
	roleEnforced bool,
) []string {
	caller := types.CallerFromContext(ctx)
	if scope, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		if !scope.FullAccess && !scope.HasCapability(types.APIKeyCapabilityIngest) {
			return nil
		}
	} else if types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceEmbed {
		// Embed visitors are read-only regardless of the RBAC rollout switch:
		// the role check below is skipped when RBAC is not enforced.
		return nil
	} else if roleEnforced && !caller.Role.HasPermission(types.TenantRoleContributor) {
		return nil
	}
	targetIDs := make([]string, 0, len(targets))
	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		if target == nil || target.KnowledgeBaseID == "" || seen[target.KnowledgeBaseID] {
			continue
		}
		seen[target.KnowledgeBaseID] = true
		targetIDs = append(targetIDs, target.KnowledgeBaseID)
	}
	if len(targetIDs) == 0 {
		return nil
	}
	kbByID, err := loadKBMapByIDs(ctx, lookup, targetIDs)
	if err != nil {
		return nil
	}
	permissions := kbReadPermissions(ctx, shares, grants)
	var ids []string
	for _, id := range targetIDs {
		kb := kbByID[id]
		if kb == nil {
			continue
		}
		writable, checkErr := permissions.CheckWriteKB(kb)
		if checkErr != nil || !writable {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

func resolveKBReadTenant(
	ctx context.Context, kb *types.KnowledgeBase, shares access.KBShareLookup,
	grants ...access.KBGrantLookup,
) (uint64, error) {
	if kb != nil {
		allowed, err := kbReadPermissions(ctx, shares, grants...).CheckKB(kb, types.OrgRoleViewer)
		if err == nil && allowed {
			return kb.TenantID, nil
		}
	}
	return 0, apperrors.NewForbiddenError("无权访问该知识库")
}

func requireKBWrite(ctx context.Context, kb *types.KnowledgeBase) (context.Context, error) {
	if err := access.RequireKBWrite(ctx, kb); err != nil {
		return ctx, apperrors.NewForbiddenError("无权修改该知识库")
	}
	return types.WithExecutionTenant(ctx, kb.TenantID), nil
}

func (s *knowledgeService) writableFAQKnowledgeBase(
	ctx context.Context,
	kbID string,
) (*types.KnowledgeBase, context.Context, error) {
	kb, err := s.validateFAQKnowledgeBase(ctx, kbID)
	if err != nil {
		return nil, ctx, err
	}
	ctx, err = requireKBWrite(ctx, kb)
	if err == nil {
		ctx, err = withKBWriteTenantInfo(ctx, kb, s.tenantRepo)
	}
	return kb, ctx, err
}

// A shared KB mutation must also resolve models/index backends against its
// owner. The authenticated caller remains unchanged when TenantInfo changes.
func withKBWriteTenantInfo(
	ctx context.Context,
	kb *types.KnowledgeBase,
	tenants interfaces.TenantRepository,
) (context.Context, error) {
	if tenant, ok := types.TenantInfoFromContext(ctx); ok && tenant != nil && tenant.ID == kb.TenantID {
		return ctx, nil
	}
	if tenants == nil {
		return ctx, apperrors.NewServiceUnavailableError("无法获取知识库所属空间")
	}
	tenant, err := tenants.GetTenantByID(ctx, kb.TenantID)
	if err != nil {
		return ctx, err
	}
	if tenant == nil || tenant.ID != kb.TenantID {
		return ctx, apperrors.NewNotFoundError("知识库所属空间不存在")
	}
	return context.WithValue(ctx, types.TenantInfoContextKey, tenant), nil
}

// kbByIDsLookup is the narrow KB batch loader used to enrich permission checks
// with access_mode metadata. Services whose test harnesses omit the loader keep
// the legacy ID-only check.
type kbByIDsLookup interface {
	GetKnowledgeBasesByIDsOnly(ctx context.Context, ids []string) ([]*types.KnowledgeBase, error)
}

func loadKBMapByIDs(
	ctx context.Context, lookup kbByIDsLookup, ids []string,
) (map[string]*types.KnowledgeBase, error) {
	out := make(map[string]*types.KnowledgeBase, len(ids))
	if lookup == nil || len(ids) == 0 {
		return out, nil
	}
	kbs, err := lookup.GetKnowledgeBasesByIDsOnly(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, kb := range kbs {
		if kb != nil {
			out[kb.ID] = kb
		}
	}
	return out, nil
}

// checkLoadedKBReadAccess checks a KB reference using the loaded KB metadata
// when available. A missing KB row is treated as denied.
func checkLoadedKBReadAccess(
	permissions *access.KBPermissions,
	kbByID map[string]*types.KnowledgeBase,
	kbID string,
	tenantID uint64,
	loaded bool,
) bool {
	if loaded {
		kb := kbByID[kbID]
		if kb == nil {
			return false
		}
		allowed, err := permissions.CheckKB(kb, types.OrgRoleViewer)
		return err == nil && allowed
	}
	allowed, err := permissions.Check(kbID, tenantID, types.OrgRoleViewer)
	return err == nil && allowed
}

func uniqueKnowledgeBaseIDsFromKnowledge(rows []*types.Knowledge) []string {
	seen := make(map[string]struct{}, len(rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row == nil || row.KnowledgeBaseID == "" {
			continue
		}
		if _, ok := seen[row.KnowledgeBaseID]; ok {
			continue
		}
		seen[row.KnowledgeBaseID] = struct{}{}
		ids = append(ids, row.KnowledgeBaseID)
	}
	return ids
}

func uniqueKnowledgeBaseIDsFromChunks(rows []*types.Chunk) []string {
	seen := make(map[string]struct{}, len(rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		if row == nil || row.KnowledgeBaseID == "" {
			continue
		}
		if _, ok := seen[row.KnowledgeBaseID]; ok {
			continue
		}
		seen[row.KnowledgeBaseID] = struct{}{}
		ids = append(ids, row.KnowledgeBaseID)
	}
	return ids
}
