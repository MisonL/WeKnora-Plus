// Package access resolves resource permissions independently of HTTP routing.
// Tenant roles, API-key capabilities, and resource ownership guards remain
// separate checks; a KB grant does not replace them.
package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tencent/WeKnora/internal/types"
)

// Resource access errors retain distinct adapter response mappings.
var (
	ErrUnauthorized       = errors.New("kb_access: unauthorized")
	ErrNotFound           = errors.New("kb_access: not found")
	ErrForbidden          = errors.New("kb_access: forbidden")
	ErrInvalidAgentSource = errors.New("kb_access: invalid agent source")
)

// KBRequest keeps the authenticated caller separate from the resource tenant.
// AgentSourceTenantID is parsed only when the explicit-agent fallback is used.
type KBRequest struct {
	Caller              types.Caller
	AgentID             string
	AgentSourceTenantID string
}

// KBAccess binds a resolved resource permission to its original caller.
type KBAccess struct {
	KnowledgeBase     *types.KnowledgeBase
	Caller            types.Caller
	EffectiveTenantID uint64
	Permission        types.OrgMemberRole
	// ExplicitGrant marks access delegated by a member grant or a KB share,
	// rather than the workspace-wide default. Write guards use it to let a
	// granted editor through the legacy creator-or-admin ownership check.
	ExplicitGrant bool
	// A read resolution must not mint a write grant even for the KB owner.
	operationPermission types.OrgMemberRole
}

// Context scopes resource operations without changing the authenticated caller.
func (a *KBAccess) Context(ctx context.Context) context.Context {
	if a == nil || a.KnowledgeBase == nil {
		return ctx
	}
	scoped := a.WithGrant(ctx)
	if types.CallerFromContext(scoped) != a.Caller.Normalize() {
		return ctx
	}
	return types.WithExecutionTenant(scoped, a.EffectiveTenantID)
}

// WithGrant carries this authorization without changing execution scope.
func (a *KBAccess) WithGrant(ctx context.Context) context.Context {
	if a == nil || a.KnowledgeBase == nil {
		return ctx
	}
	caller := a.Caller.Normalize()
	if existing, ok := ctx.Value(types.CallerContextKey).(types.Caller); ok && existing != caller {
		return ctx // A grant cannot replace an already authenticated caller.
	}
	grants, _ := ctx.Value(types.KBGrantsContextKey).([]kbGrant)
	permission := a.Permission
	if a.operationPermission.IsValid() && permission.HasPermission(a.operationPermission) {
		permission = a.operationPermission
	}
	grants = append(
		append([]kbGrant(nil), grants...),
		kbGrant{
			caller:     caller,
			kbID:       a.KnowledgeBase.ID,
			tenantID:   a.EffectiveTenantID,
			permission: permission,
			explicit:   a.ExplicitGrant,
		},
	)
	return context.WithValue(types.WithCaller(ctx, caller), types.KBGrantsContextKey, grants)
}

// KBShareLookup resolves organization sharing with the caller role cap.
type KBShareLookup interface {
	CheckTenantKBPermission(context.Context, string, uint64, types.TenantRole) (types.OrgMemberRole, bool, error)
}

// SharedAgentLookup verifies access to a particular shared agent.
type SharedAgentLookup interface {
	GetSharedAgentForTenant(context.Context, uint64, types.TenantRole, string, ...uint64) (*types.CustomAgent, error)
}

// AgentShareLookup also supports read access through any reachable agent.
type AgentShareLookup interface {
	SharedAgentLookup
	TenantCanAccessKBViaSomeSharedAgent(context.Context, uint64, types.TenantRole, *types.KnowledgeBase) (bool, error)
}

// KBGrantLookup resolves a member's explicit permission on a restricted
// knowledge base. Only same-tenant human callers consult it; cross-tenant
// access keeps using organization shares.
type KBGrantLookup interface {
	PermissionForUser(ctx context.Context, kbID string, userID string) (types.OrgMemberRole, bool, error)
}

// ResolveKB authorizes a server-loaded KB (or a document's persisted KB/tenant
// reference). Its tenant is authoritative; resolving the owner from a share
// record again would add a lookup and a second source of truth. It never treats
// an effective resource tenant as the caller.
// Share lookup errors do not grant access; an independent agent grant may still
// allow reading. An explicit agent selector never falls back to another agent.
func ResolveKB(ctx context.Context, request KBRequest, kb *types.KnowledgeBase, required types.OrgMemberRole,
	shares KBShareLookup, agents AgentShareLookup, grantLookups ...KBGrantLookup,
) (*KBAccess, error) {
	if request.Caller.TenantID == 0 {
		return nil, ErrUnauthorized
	}
	if kb == nil || kb.ID == "" {
		return nil, ErrNotFound
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kb.ID); err != nil {
		return nil, err
	}
	request.Caller = request.Caller.Normalize()
	if caller, ok := ctx.Value(types.CallerContextKey).(types.Caller); ok && caller != request.Caller {
		return nil, ErrForbidden
	}
	grant := func(permission types.OrgMemberRole) (*KBAccess, error) {
		return &KBAccess{
			KnowledgeBase: kb, Caller: request.Caller,
			EffectiveTenantID: kb.TenantID, Permission: permission, operationPermission: required,
		}, nil
	}
	// grantExplicit marks delegation (a member grant or a KB share) so write
	// guards can distinguish it from the workspace-wide default.
	grantExplicit := func(permission types.OrgMemberRole) (*KBAccess, error) {
		access, err := grant(permission)
		if access != nil {
			access.ExplicitGrant = true
		}
		return access, err
	}
	var grantLookup KBGrantLookup
	if len(grantLookups) > 0 {
		grantLookup = grantLookups[0]
	}
	if kb.TenantID == request.Caller.TenantID {
		access, handled, err := resolveSameTenantKB(
			ctx, request, kb, required, grant, grantExplicit, grantLookup,
		)
		if handled {
			return access, err
		}
	}
	// Organization shares only bridge other workspaces. A share back to the
	// owning workspace's own organization must not re-admit members that the
	// restricted access mode just excluded.
	if shares != nil && kb.TenantID != request.Caller.TenantID {
		permissions := NewKBSharePermissions(ctx, shares, request.Caller.TenantID, request.Caller.Role)
		permission, shared, err := permissions.Permission(kb.ID)
		if err == nil && shared && permission.HasPermission(required) {
			return grantExplicit(permission)
		}
	}
	if required != types.OrgRoleViewer || agents == nil {
		return nil, ErrForbidden
	}
	if request.AgentID != "" {
		source, err := types.ParseAgentSourceTenantID(request.AgentSourceTenantID)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidAgentSource, err)
		}
		agent, err := agents.GetSharedAgentForTenant(
			ctx,
			request.Caller.TenantID,
			request.Caller.Role,
			request.AgentID,
			source,
		)
		if err == nil && types.SharedAgentIncludesKB(agent, kb) {
			return grant(types.OrgRoleViewer)
		}
	} else {
		allowed,
			err := agents.TenantCanAccessKBViaSomeSharedAgent(ctx,
			request.Caller.TenantID,
			request.Caller.Role,
			kb)
		if err == nil && allowed {
			return grant(types.OrgRoleViewer)
		}
	}
	return nil, ErrForbidden
}

// resolveSameTenantKB applies the access mode of a knowledge base inside its
// owning workspace. handled=false means the caller may still be admitted
// through the agent-share fallback below (restricted KB, viewer-level need).
func resolveSameTenantKB(
	ctx context.Context,
	request KBRequest,
	kb *types.KnowledgeBase,
	required types.OrgMemberRole,
	grant func(types.OrgMemberRole) (*KBAccess, error),
	grantExplicit func(types.OrgMemberRole) (*KBAccess, error),
	grants KBGrantLookup,
) (*KBAccess, bool, error) {
	if types.NormalizeKBAccessMode(kb.AccessMode) != types.KBAccessModeRestricted {
		access, err := grant(types.OrgRoleAdmin)
		return access, true, err
	}
	// Embed channels stay outside the restricted-mode tightening this round
	// (docs/specs/2026-12-14-per-kb-permissions.md): read-only viewer access,
	// never write.
	if types.PrincipalAuthSourceFromContext(ctx) == types.AuthSourceEmbed {
		if required != types.OrgRoleViewer {
			return nil, true, ErrForbidden
		}
		access, err := grant(types.OrgRoleViewer)
		return access, true, err
	}
	// Workspace admins and the creator manage every restricted KB. Machine
	// principals (API keys, synthetic/system callers) keep their existing
	// path: their scope is enforced by the API-key allowlist and the service
	// layer, not by a human member grant.
	if request.Caller.Role.HasPermission(types.TenantRoleAdmin) ||
		(kb.CreatorID != "" && kb.CreatorID == request.Caller.UserID) {
		access, err := grant(types.OrgRoleAdmin)
		return access, true, err
	}
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(ctx); isAPIKey ||
		request.Caller.UserID == "" || types.IsSyntheticUserID(request.Caller.UserID) {
		access, err := grant(types.OrgRoleAdmin)
		return access, true, err
	}
	if grants != nil {
		permission, found, err := grants.PermissionForUser(ctx, kb.ID, request.Caller.UserID)
		if err != nil {
			return nil, true, err
		}
		if found {
			if !permission.HasPermission(required) {
				return nil, true, ErrForbidden
			}
			access, err := grantExplicit(permission)
			return access, true, err
		}
	}
	if required != types.OrgRoleViewer {
		return nil, true, ErrForbidden
	}
	return nil, false, nil
}
