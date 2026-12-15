package session

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

// ensureExplicitKBTargetsVisible rejects explicit knowledge-base and document
// targets the caller may not read under a restricted access mode. Document ids
// are resolved to their parent KB so the same check covers @file mentions and
// knowledge_ids that bypass a plain kb_ids filter. Agent-configured KBs do not
// pass through here: the agent binding is the delegation, and its own share
// scope is enforced where the agent is resolved.
//
// API-key callers keep their existing path (allowlist enforced elsewhere), and
// workspace Admin/Owner plus the KB creator always pass.
func (h *Handler) ensureExplicitKBTargetsVisible(
	ctx context.Context, kbIDs, knowledgeIDs []string,
) error {
	if h.kbPermissionService == nil || (len(kbIDs) == 0 && len(knowledgeIDs) == 0) {
		return nil
	}
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(ctx); isAPIKey {
		return nil
	}
	caller := types.CallerFromContext(ctx).Normalize()
	if caller.UserID == "" {
		return nil
	}
	role := types.TenantRoleFromContext(ctx)
	if role.HasPermission(types.TenantRoleAdmin) {
		return nil
	}

	seen := make(map[string]struct{}, len(kbIDs))
	checkKB := func(id string) error {
		id = strings.TrimSpace(id)
		if id == "" {
			return nil
		}
		if _, ok := seen[id]; ok {
			return nil
		}
		seen[id] = struct{}{}
		kb, err := h.knowledgebaseService.GetKnowledgeBaseByID(ctx, id)
		if err != nil {
			if errors.Is(err, repository.ErrKnowledgeBaseNotFound) {
				return apperrors.NewNotFoundError("knowledge base not found")
			}
			return apperrors.NewInternalServerError("cannot verify knowledge base access")
		}
		if kb.TenantID != caller.TenantID {
			// Cross-tenant targets are resolved by the shared-agent path.
			return nil
		}
		if types.NormalizeKBAccessMode(kb.AccessMode) != types.KBAccessModeRestricted {
			return nil
		}
		if kb.CreatorID != "" && kb.CreatorID == caller.UserID {
			return nil
		}
		permission, found, err := h.kbPermissionService.PermissionForUser(ctx, kb.ID, caller.UserID)
		if err != nil {
			return apperrors.NewInternalServerError("cannot verify knowledge base access")
		}
		if !found || !permission.HasPermission(types.OrgRoleViewer) {
			return apperrors.NewForbiddenError("Permission denied to access this knowledge base")
		}
		return nil
	}

	for _, id := range kbIDs {
		if err := checkKB(id); err != nil {
			return err
		}
	}
	if h.knowledgeLookup == nil {
		return nil
	}
	for _, id := range knowledgeIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		knowledge, err := h.knowledgeLookup.GetKnowledgeByIDOnly(ctx, id)
		if err != nil || knowledge == nil {
			if err == nil || errors.Is(err, repository.ErrKnowledgeNotFound) {
				return apperrors.NewNotFoundError("knowledge not found")
			}
			return apperrors.NewInternalServerError("cannot verify knowledge access")
		}
		if err := checkKB(knowledge.KnowledgeBaseID); err != nil {
			return err
		}
	}
	return nil
}
