package handler

import (
	"context"
	stderrors "errors"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// resolvedKBAccess reuses only a grant for this caller and this resource. A
// Viewer grant cannot satisfy an Editor check after the tenant context switches.
func resolvedKBAccess(c *gin.Context, kbID string, required types.OrgMemberRole) (*access.KBAccess, bool) {
	grant, ok := middleware.KBAccessFromContext(c)
	return grant, ok && grant.KnowledgeBase != nil && grant.KnowledgeBase.ID == kbID &&
		grant.Caller == middleware.KBAccessRequest(c).Caller &&
		access.HasKBGrant(grant.WithGrant(c.Request.Context()), kbID, grant.EffectiveTenantID, required)
}

// resolveHandlerKBAccess is also used by body/query-based endpoints that cannot
// resolve a single KB in route middleware. It always enforces access, preserving
// the handler checks even when the middleware's RBAC rollout flag is disabled.
func resolveHandlerKBAccess(c *gin.Context, kbID string, kbService middleware.KBLookup,
	shares interfaces.KBShareService, agents interfaces.AgentShareService,
	grantLookups ...access.KBGrantLookup,
) (*access.KBAccess, error) {
	return resolveHandlerKBAccessFor(c, kbID, kbService, shares, agents, types.OrgRoleViewer, grantLookups...)
}

func resolveHandlerKBAccessFor(c *gin.Context, kbID string, kbService middleware.KBLookup,
	shares interfaces.KBShareService, agents interfaces.AgentShareService, required types.OrgMemberRole,
	grantLookups ...access.KBGrantLookup,
) (*access.KBAccess, error) {
	ctx := c.Request.Context()
	request := middleware.KBAccessRequest(c)
	if request.Caller.TenantID == 0 {
		return nil, apperrors.NewUnauthorizedError("Unauthorized")
	}
	if kbID == "" {
		return nil, apperrors.NewBadRequestError("Knowledge base ID cannot be empty")
	}
	if err := requireTenantAPIKeyKnowledgeBase(ctx, kbID); err != nil {
		return nil, err
	}
	if grant, ok := resolvedKBAccess(c, kbID, required); ok {
		return grant, nil
	}
	kb, err := kbService.GetKnowledgeBaseByID(ctx, kbID)
	if err != nil {
		if stderrors.Is(err, repository.ErrKnowledgeBaseNotFound) {
			return nil, apperrors.NewNotFoundError("knowledge base not found")
		}
		logger.ErrorWithFields(ctx, err, nil)
		return nil, apperrors.NewInternalServerError(err.Error())
	}
	grant, err := access.ResolveKB(ctx, request, kb, required, shares, agents, grantLookups...)
	if err == nil {
		// Preserve authorization for body-based routes without changing the
		// execution tenant until the handler performs its resource operation.
		c.Request = c.Request.WithContext(grant.WithGrant(ctx))
	}
	return grant, kbAccessHTTPError(err)
}

func kbAccessHTTPError(err error) error {
	switch {
	case stderrors.Is(err, access.ErrUnauthorized):
		return apperrors.NewUnauthorizedError("Unauthorized")
	case stderrors.Is(err, access.ErrNotFound):
		return apperrors.NewNotFoundError("knowledge base not found")
	case stderrors.Is(err, access.ErrForbidden):
		return apperrors.NewForbiddenError("Permission denied to access this knowledge base")
	case stderrors.Is(err, access.ErrInvalidAgentSource):
		return apperrors.NewBadRequestError("invalid agent_source_tenant_id")
	default:
		return err
	}
}

// filterKnowledgeRowsByKBPermission drops documents that live in a restricted
// KB the caller neither created nor was granted. Tenant-wide listing endpoints
// (document search, id-batch fetch) cannot be gated by a single KB in the URL,
// so they resolve visibility row by row after the fetch.
//
// Pagination totals from the service are left untouched: the filter only
// removes rows, so a page can come back short while total/has_more stay
// conservative rather than leaking which KBs exist.
// kbBatchLookup and kbRowVisibility narrow the filter's dependencies so the
// rule stays testable without standing up the whole KB service surface.
type kbBatchLookup interface {
	GetKnowledgeBasesByIDsOnly(ctx context.Context, ids []string) ([]*types.KnowledgeBase, error)
}

type kbRowVisibility interface {
	FilterVisible(ctx context.Context, kbs []*types.KnowledgeBase, caller types.Caller) ([]*types.KnowledgeBase, error)
}

func filterKnowledgeRowsByKBPermission(
	ctx context.Context, kbService kbBatchLookup,
	permissions kbRowVisibility, rows []*types.Knowledge,
) ([]*types.Knowledge, error) {
	if permissions == nil || len(rows) == 0 {
		return rows, nil
	}
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(ctx); isAPIKey {
		return rows, nil
	}
	caller := types.CallerFromContext(ctx).Normalize()
	if caller.UserID == "" || caller.Role.HasPermission(types.TenantRoleAdmin) {
		return rows, nil
	}
	ids := make([]string, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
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
	if len(ids) == 0 {
		return rows, nil
	}
	kbs, err := kbService.GetKnowledgeBasesByIDsOnly(ctx, ids)
	if err != nil {
		return nil, err
	}
	visible, err := permissions.FilterVisible(ctx, kbs, caller)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(visible))
	for _, kb := range visible {
		allowed[kb.ID] = struct{}{}
	}
	out := rows[:0]
	for _, row := range rows {
		if row == nil {
			continue
		}
		if _, ok := allowed[row.KnowledgeBaseID]; !ok {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}
