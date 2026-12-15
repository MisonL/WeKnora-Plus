package access

import (
	"context"
	stderrors "errors"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// AuthorizeKBAccess rejects multi-KB operations whose scope includes a KB
// that the original caller may not read. Authorization reuses ResolveKB, so
// same-workspace restricted KBs require a member grant instead of admitting
// every workspace viewer, and foreign KBs keep the organization-share check
// with the 3-D cap (share role + caller's tenant-org role + tenant Viewer cap)
// introduced in Plan 3 of #1303.
//
// Returning NotFound rather than Forbidden avoids leaking the existence
// of unauthorized KB IDs that the caller could not otherwise observe.
// Structured logs record the rejection with the offending kb_id (always
// safe — KB IDs are UUIDs without sensitive content) and the requesting
// tenant for audit.
func AuthorizeKBAccess(
	ctx context.Context,
	shares KBShareLookup,
	kbs []*types.KnowledgeBase,
	grantLookups ...KBGrantLookup,
) error {
	if len(kbs) == 0 {
		return nil
	}

	kbIDs := make([]string, 0, len(kbs))
	for _, kb := range kbs {
		kbIDs = append(kbIDs, kb.ID)
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbIDs...); err != nil {
		return err
	}

	request := KBRequest{Caller: types.CallerFromContext(ctx)}
	requestTenantID := request.Caller.TenantID

	for _, kb := range kbs {
		// An execution context may already carry a resolved grant (shared KB or
		// shared agent); reuse it instead of re-resolving through shares.
		if HasKBGrant(ctx, kb.ID, kb.TenantID, types.OrgRoleViewer) {
			continue
		}
		recorded := &shareLookupRecorder{}
		var lookup KBShareLookup
		if shares != nil {
			recorded.inner = shares
			lookup = recorded
		}
		_, permErr := ResolveKB(ctx, request, kb, types.OrgRoleViewer, lookup, nil, grantLookups...)
		if permErr == nil {
			continue
		}
		// ResolveKB deliberately fails closed to Forbidden when the share
		// lookup errors so an independent agent grant can still apply. Here
		// there is no agent fallback, and an infrastructure failure must stay
		// distinguishable from a plain permission denial.
		if recorded.err != nil {
			logger.ErrorWithFields(ctx, recorded.err, map[string]interface{}{
				"caller_tenant_id": requestTenantID,
				"kb_tenant_id":     kb.TenantID,
				"kb_id":            kb.ID,
				"reason":           "shared-KB permission lookup failed",
			})
			return apperrors.NewInternalServerError("failed to verify knowledge base access")
		}
		if !stderrors.Is(permErr, ErrForbidden) &&
			!stderrors.Is(permErr, ErrNotFound) &&
			!stderrors.Is(permErr, ErrUnauthorized) {
			logger.ErrorWithFields(ctx, permErr, map[string]interface{}{
				"caller_tenant_id": requestTenantID,
				"kb_tenant_id":     kb.TenantID,
				"kb_id":            kb.ID,
				"reason":           "shared-KB permission lookup failed",
			})
			return apperrors.NewInternalServerError("failed to verify knowledge base access")
		}
		logger.WarnWithFields(ctx, logger.Fields{
			"caller_tenant_id": requestTenantID,
			"kb_tenant_id":     kb.TenantID,
			"kb_id":            kb.ID,
			"reason":           "caller lacks viewer permission for knowledge base",
		}, "multi-KB scope rejected: unauthorized knowledge base")
		return apperrors.NewNotFoundError("knowledge base not found")
	}
	return nil
}

// shareLookupRecorder captures organization-share lookup errors so callers
// that must distinguish infrastructure failures from denials can inspect them
// without changing ResolveKB's fail-closed behavior.
type shareLookupRecorder struct {
	inner KBShareLookup
	err   error
}

func (r *shareLookupRecorder) CheckTenantKBPermission(
	ctx context.Context, kbID string, tenantID uint64, role types.TenantRole,
) (types.OrgMemberRole, bool, error) {
	permission, shared, err := r.inner.CheckTenantKBPermission(ctx, kbID, tenantID, role)
	if err != nil && r.err == nil {
		r.err = err
	}
	return permission, shared, err
}
