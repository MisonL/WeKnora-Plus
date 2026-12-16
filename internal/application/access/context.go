package access

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

// Context grants contain values, not mutable KB objects. Deriving a context
// copies the grant slice so parallel search branches cannot widen each other.
type kbGrant struct {
	caller     types.Caller
	kbID       string
	tenantID   uint64
	permission types.OrgMemberRole
	explicit   bool
	task       bool
}

type agentGrant struct {
	caller types.Caller
	scope  types.SharedAgentKBScope
}

// WithSharedAgent scopes execution after the caller has authorized this exact
// agent. Only its configured KBs receive read access; other source-tenant KBs
// and the source tenant's organization memberships are not inherited.
func WithSharedAgent(ctx context.Context, agent *types.CustomAgent) context.Context {
	grant := agentGrant{caller: types.CallerFromContext(ctx), scope: types.NewSharedAgentKBScope(agent)}
	ctx = context.WithValue(ctx, types.SharedAgentGrantContextKey, grant)
	if agent == nil {
		return ctx
	}
	return types.WithExecutionTenant(ctx, agent.TenantID)
}

// HasKBGrant checks only previously resolved resource access. It never infers
// ownership from the execution tenant, and always reapplies API-key scope.
func HasKBGrant(ctx context.Context, kbID string, tenantID uint64, required types.OrgMemberRole) bool {
	if !required.IsValid() || types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbID) != nil {
		return false
	}
	caller := types.CallerFromContext(ctx)
	if kbID == "" || tenantID == 0 {
		return false
	}
	grants, _ := ctx.Value(types.KBGrantsContextKey).([]kbGrant)
	for _, grant := range grants {
		if (caller.TenantID != 0 || grant.task) && grant.caller == caller && grant.kbID == kbID &&
			grant.tenantID == tenantID &&
			grant.permission.HasPermission(required) {
			return true
		}
	}
	grant, ok := ctx.Value(types.SharedAgentGrantContextKey).(agentGrant)
	return ok && caller.TenantID != 0 && required == types.OrgRoleViewer && grant.caller == caller &&
		grant.scope.Allows(kbID, tenantID)
}

// HasExplicitKBGrant reports whether the context carries a delegated grant
// (member grant or KB share) for kbID meeting required. Unlike HasKBGrant it
// ignores the workspace-wide default, so it can stand in for the legacy
// creator-or-admin write check without widening plain workspace access.
func HasExplicitKBGrant(ctx context.Context, kbID string, required types.OrgMemberRole) bool {
	if !required.IsValid() || kbID == "" ||
		types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbID) != nil {
		return false
	}
	caller := types.CallerFromContext(ctx)
	grants, _ := ctx.Value(types.KBGrantsContextKey).([]kbGrant)
	for _, grant := range grants {
		if grant.explicit && grant.caller == caller && grant.kbID == kbID &&
			grant.permission.HasPermission(required) {
			return true
		}
	}
	return false
}

// KBPermissions combines caller ownership, exact context grants and organization
// shares for one service operation. Pass nil shares when that entry point does
// not permit organization expansion (for example, a caller without a user).
type KBPermissions struct {
	ctx    context.Context
	caller types.Caller
	shares *KBSharePermissions
	grants KBGrantLookup

	mu         sync.Mutex
	grantCache map[string]kbGrantCacheEntry
}

type kbGrantCacheEntry struct {
	permission types.OrgMemberRole
	found      bool
	err        error
}

// NewKBPermissions resolves reads for one caller and operation. An optional
// KBGrantLookup supplies member grants for same-workspace restricted KBs.
func NewKBPermissions(ctx context.Context, shares KBShareLookup, grantLookups ...KBGrantLookup) *KBPermissions {
	caller := types.CallerFromContext(ctx)
	var grants KBGrantLookup
	if len(grantLookups) > 0 {
		grants = grantLookups[0]
	}
	return &KBPermissions{
		ctx:    ctx,
		caller: caller,
		shares: NewKBSharePermissions(ctx, shares, caller.TenantID, caller.Role),
		grants: grants,
	}
}

// Check combines caller ownership, exact grants and organization sharing for a
// caller that only holds a KB ID. It treats the KB as workspace-visible because
// the access mode is unknown; callers that loaded a KB must use CheckKB so
// restricted knowledge bases enforce their member grants.
func (p *KBPermissions) Check(kbID string, ownerTenantID uint64, required types.OrgMemberRole) (bool, error) {
	return p.check(kbID, ownerTenantID, types.KBAccessModeWorkspace, "", required)
}

// CheckKB combines caller ownership, exact grants, access mode and organization
// sharing for a loaded knowledge base.
func (p *KBPermissions) CheckKB(kb *types.KnowledgeBase, required types.OrgMemberRole) (bool, error) {
	if kb == nil {
		return false, nil
	}
	return p.check(kb.ID, kb.TenantID, kb.AccessMode, kb.CreatorID, required)
}

// CheckWriteKB reports whether the caller may modify kb's content. Same-tenant
// workspace KBs need no explicit grant; restricted same-tenant KBs require an
// admin, creator, machine principal or at least an editor member grant;
// cross-tenant KBs require an editor organization share. Callers still gate
// the workspace-level role (Viewer/embed principals stay read-only).
func (p *KBPermissions) CheckWriteKB(kb *types.KnowledgeBase) (bool, error) {
	if kb == nil || kb.ID == "" || kb.TenantID == 0 {
		return false, nil
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(p.ctx, kb.ID); err != nil {
		return false, err
	}
	if HasKBGrant(p.ctx, kb.ID, kb.TenantID, types.OrgRoleEditor) {
		return true, nil
	}
	if p.caller.TenantID == kb.TenantID {
		if types.NormalizeKBAccessMode(kb.AccessMode) != types.KBAccessModeRestricted {
			return true, nil
		}
		if p.caller.Role.HasPermission(types.TenantRoleAdmin) ||
			(kb.CreatorID != "" && kb.CreatorID == p.caller.UserID) {
			return true, nil
		}
		if _, isAPIKey := types.TenantAPIKeyScopeFromContext(p.ctx); isAPIKey ||
			p.caller.UserID == "" || types.IsSyntheticUserID(p.caller.UserID) {
			return true, nil
		}
		if p.grants == nil {
			return false, nil
		}
		permission, found, err := p.permissionForUser(kb.ID)
		if err != nil {
			return false, err
		}
		if !found {
			return false, nil
		}
		return permission.HasPermission(types.OrgRoleEditor), nil
	}
	if p.caller.TenantID == 0 {
		return false, nil
	}
	return p.shares.Check(kb.ID, types.OrgRoleEditor)
}

func (p *KBPermissions) check(
	kbID string, ownerTenantID uint64, accessMode, creatorID string, required types.OrgMemberRole,
) (bool, error) {
	if kbID == "" || ownerTenantID == 0 || !required.IsValid() {
		return false, nil
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(p.ctx, kbID); err != nil {
		return false, err
	}
	if HasKBGrant(p.ctx, kbID, ownerTenantID, required) {
		return true, nil
	}
	if p.caller.TenantID == ownerTenantID {
		return p.checkSameTenant(kbID, accessMode, creatorID, required)
	}
	if p.caller.TenantID == 0 {
		return false, nil
	}
	return p.shares.Check(kbID, required)
}

func (p *KBPermissions) checkSameTenant(
	kbID, accessMode, creatorID string, required types.OrgMemberRole,
) (bool, error) {
	if types.NormalizeKBAccessMode(accessMode) != types.KBAccessModeRestricted {
		return required == types.OrgRoleViewer, nil
	}
	// Embed channels stay outside the restricted-mode tightening this round
	// (docs/specs/2026-12-14-per-kb-permissions.md): their public token is
	// scoped by the channel/agent configuration, and embed principals are
	// read-only viewers.
	if types.PrincipalAuthSourceFromContext(p.ctx) == types.AuthSourceEmbed {
		return required == types.OrgRoleViewer, nil
	}
	// Mirrors resolveSameTenantKB in ResolveKB: workspace admins and the
	// creator keep access; machine principals are bounded by their own scope.
	if p.caller.Role.HasPermission(types.TenantRoleAdmin) ||
		(creatorID != "" && creatorID == p.caller.UserID) {
		return true, nil
	}
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(p.ctx); isAPIKey ||
		p.caller.UserID == "" || types.IsSyntheticUserID(p.caller.UserID) {
		return true, nil
	}
	if p.grants == nil {
		return false, nil
	}
	permission, found, err := p.permissionForUser(kbID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	return permission.HasPermission(required), nil
}

func (p *KBPermissions) permissionForUser(kbID string) (types.OrgMemberRole, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry, ok := p.grantCache[kbID]; ok {
		return entry.permission, entry.found, entry.err
	}
	permission, found, err := p.grants.PermissionForUser(p.ctx, kbID, p.caller.UserID)
	if p.grantCache == nil {
		p.grantCache = make(map[string]kbGrantCacheEntry)
	}
	p.grantCache[kbID] = kbGrantCacheEntry{permission: permission, found: found, err: err}
	return permission, found, err
}
