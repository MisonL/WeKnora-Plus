package service

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

var (
	// ErrKBGrantInvalidUser means the target user does not belong to this workspace.
	ErrKBGrantInvalidUser = errors.New("grant target does not belong to this workspace")
	// ErrKBGrantInvalidPermission means only viewer and editor may be granted.
	ErrKBGrantInvalidPermission = errors.New("grant permission must be viewer or editor")
)

type kbPermissionService struct {
	grants   interfaces.KBGrantRepository
	kbRepo   interfaces.KBGrantKBUpdater
	userRepo interfaces.KBGrantUserLookup
	audit    interfaces.AuditLogService
}

// NewKBPermissionService creates the per-KB member access service.
func NewKBPermissionService(
	grants interfaces.KBGrantRepository,
	kbRepo interfaces.KBGrantKBUpdater,
	userRepo interfaces.KBGrantUserLookup,
	audit interfaces.AuditLogService,
) interfaces.KBPermissionService {
	return &kbPermissionService{grants: grants, kbRepo: kbRepo, userRepo: userRepo, audit: audit}
}

func (s *kbPermissionService) ListGrants(
	ctx context.Context, tenantID uint64, kbID string,
) ([]*types.KnowledgeBaseGrant, error) {
	if tenantID == 0 || kbID == "" {
		return nil, errors.New("tenant_id and knowledge_base_id are required")
	}
	return s.grants.ListByKnowledgeBase(ctx, tenantID, kbID)
}

func (s *kbPermissionService) SetGrant(
	ctx context.Context, tenantID uint64, kbID string,
	userID string, permission types.OrgMemberRole, actorUserID string,
) (*types.KnowledgeBaseGrant, error) {
	userID = strings.TrimSpace(userID)
	permission = types.OrgMemberRole(strings.ToLower(strings.TrimSpace(string(permission))))
	if tenantID == 0 || kbID == "" || userID == "" {
		return nil, errors.New("tenant_id, knowledge_base_id and user_id are required")
	}
	if permission != types.OrgRoleViewer && permission != types.OrgRoleEditor {
		return nil, ErrKBGrantInvalidPermission
	}
	if s.userRepo != nil {
		user, err := s.userRepo.GetUserByID(ctx, userID)
		if err != nil || user == nil {
			return nil, ErrKBGrantInvalidUser
		}
		if user.TenantID != tenantID {
			return nil, ErrKBGrantInvalidUser
		}
	}
	previous, getErr := s.grants.Get(ctx, tenantID, kbID, userID)
	if getErr != nil && !errors.Is(getErr, repository.ErrKBGrantNotFound) {
		// A transient read failure must not be reported as a fresh grant.
		return nil, getErr
	}
	grant, err := s.grants.Upsert(ctx, &types.KnowledgeBaseGrant{
		KnowledgeBaseID: kbID,
		TenantID:        tenantID,
		UserID:          userID,
		Permission:      permission,
		CreatedBy:       actorUserID,
	})
	if err != nil {
		return nil, err
	}
	action := types.AuditActionKBGrantAdded
	details := map[string]any{"user_id": userID, "permission": string(permission)}
	if getErr == nil && previous != nil {
		action = types.AuditActionKBGrantPermissionChanged
		details["previous_permission"] = string(previous.Permission)
	}
	recordKBActivity(ctx, s.audit, tenantID, kbID, action, "user", userID,
		types.AuditOutcomeSuccess, details)
	return grant, nil
}

func (s *kbPermissionService) RemoveGrant(
	ctx context.Context, tenantID uint64, kbID string, userID string,
) error {
	userID = strings.TrimSpace(userID)
	if tenantID == 0 || kbID == "" || userID == "" {
		return errors.New("tenant_id, knowledge_base_id and user_id are required")
	}
	if err := s.grants.Delete(ctx, tenantID, kbID, userID); err != nil {
		return err
	}
	recordKBActivity(ctx, s.audit, tenantID, kbID, types.AuditActionKBGrantRemoved,
		"user", userID, types.AuditOutcomeSuccess, nil)
	return nil
}

func (s *kbPermissionService) SetAccessMode(
	ctx context.Context, kb *types.KnowledgeBase, mode string, actorUserID string,
) (*types.KnowledgeBase, error) {
	if kb == nil || kb.ID == "" {
		return nil, errors.New("knowledge base is required")
	}
	mode = types.NormalizeKBAccessMode(mode)
	if kb.AccessMode == mode {
		return kb, nil
	}
	previous := types.NormalizeKBAccessMode(kb.AccessMode)
	kb.AccessMode = mode
	if err := s.kbRepo.UpdateKnowledgeBase(ctx, kb); err != nil {
		return nil, err
	}
	// Switching to restricted must never lock the creator out: seed an admin
	// grant once, so later role changes cannot strand the KB without an owner.
	if mode == types.KBAccessModeRestricted && kb.CreatorID != "" {
		_, grantErr := s.grants.Get(ctx, kb.TenantID, kb.ID, kb.CreatorID)
		if errors.Is(grantErr, repository.ErrKBGrantNotFound) {
			if _, seedErr := s.grants.Upsert(ctx, &types.KnowledgeBaseGrant{
				KnowledgeBaseID: kb.ID,
				TenantID:        kb.TenantID,
				UserID:          kb.CreatorID,
				Permission:      types.OrgRoleAdmin,
				CreatedBy:       actorUserID,
			}); seedErr != nil {
				// The mode change is already persisted; log the seed failure
				// instead of pretending the creator is safely locked in.
				logger.Warnf(ctx, "[kb-permission] creator grant seed failed: kb=%s err=%v", kb.ID, seedErr)
			}
		}
	}
	recordKBActivity(ctx, s.audit, kb.TenantID, kb.ID, types.AuditActionKBAccessModeChanged,
		"knowledge_base", kb.ID, types.AuditOutcomeSuccess,
		map[string]any{"access_mode": mode, "previous_access_mode": previous})
	return kb, nil
}

// kbTenantScope returns the workspace a grant lookup should be confined to.
// PermissionForUser is called after the KB has been resolved inside the
// caller's workspace, so the execution tenant names the owning workspace; a
// context without a tenant keeps the historical unscoped lookup, which is
// already keyed by the globally unique KB id.
func kbTenantScope(ctx context.Context) uint64 {
	if tenantID, ok := types.TenantIDFromContext(ctx); ok {
		return tenantID
	}
	return 0
}

func (s *kbPermissionService) PermissionForUser(
	ctx context.Context, kbID string, userID string,
) (types.OrgMemberRole, bool, error) {
	userID = strings.TrimSpace(userID)
	if kbID == "" || userID == "" {
		return "", false, nil
	}
	grant, err := s.grants.Get(ctx, kbTenantScope(ctx), kbID, userID)
	if err != nil {
		if errors.Is(err, repository.ErrKBGrantNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return grant.Permission, true, nil
}

func (s *kbPermissionService) FilterVisible(
	ctx context.Context, kbs []*types.KnowledgeBase, caller types.Caller,
) ([]*types.KnowledgeBase, error) {
	if len(kbs) == 0 {
		return kbs, nil
	}
	caller = caller.Normalize()
	// Machine principals (API keys, IM/system workers) and workspace admins
	// keep today's visibility; only a human member can be restricted. API-key
	// requests carry a real first-user or synthetic system identity, so the
	// user-id check alone would otherwise filter by an unrelated member's
	// grants even though the key's own KB allowlist already scoped the call.
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(ctx); isAPIKey {
		return kbs, nil
	}
	// Embed channels stay outside the restricted-mode tightening this round
	// (docs/specs/2026-12-14-per-kb-permissions.md); the channel/agent scope
	// owns their visibility.
	if types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceEmbed {
		return kbs, nil
	}
	if caller.UserID == "" || types.IsSyntheticUserID(caller.UserID) ||
		caller.Role.HasPermission(types.TenantRoleAdmin) {
		return kbs, nil
	}
	grantedIDs, err := s.grants.ListKnowledgeBaseIDsForUser(ctx, caller.TenantID, caller.UserID)
	if err != nil {
		return nil, err
	}
	granted := make(map[string]struct{}, len(grantedIDs))
	for _, id := range grantedIDs {
		granted[id] = struct{}{}
	}
	visible := make([]*types.KnowledgeBase, 0, len(kbs))
	for _, kb := range kbs {
		if kb == nil {
			continue
		}
		if kb.TenantID != caller.TenantID {
			// Cross-workspace KBs reach the caller through an explicit KB
			// share; that share is the delegation, so the owning workspace's
			// restricted mode must not hide it here.
			visible = append(visible, kb)
			continue
		}
		if types.NormalizeKBAccessMode(kb.AccessMode) != types.KBAccessModeRestricted {
			visible = append(visible, kb)
			continue
		}
		if kb.CreatorID != "" && kb.CreatorID == caller.UserID {
			visible = append(visible, kb)
			continue
		}
		if _, ok := granted[kb.ID]; ok {
			visible = append(visible, kb)
		}
	}
	return visible, nil
}
