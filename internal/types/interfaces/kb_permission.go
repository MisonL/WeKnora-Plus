package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// KBGrantRepository stores per-member permissions on restricted knowledge
// bases. All lookups are scoped by the owning workspace.
type KBGrantRepository interface {
	ListByKnowledgeBase(ctx context.Context, tenantID uint64, kbID string) ([]*types.KnowledgeBaseGrant, error)
	// Get returns the live grant for one member, or ErrKBGrantNotFound.
	// tenantID narrows the lookup to the workspace holding the grant; 0 means
	// "any" for callers that already resolved access through the KB itself.
	Get(ctx context.Context, tenantID uint64, kbID string, userID string) (*types.KnowledgeBaseGrant, error)
	// Upsert creates the grant or updates its permission when one already
	// exists for the same (kb, member) pair.
	Upsert(ctx context.Context, grant *types.KnowledgeBaseGrant) (*types.KnowledgeBaseGrant, error)
	Delete(ctx context.Context, tenantID uint64, kbID string, userID string) error
	// ListKnowledgeBaseIDsForUser returns the KB ids this member holds a live
	// grant on inside the workspace.
	ListKnowledgeBaseIDsForUser(ctx context.Context, tenantID uint64, userID string) ([]string, error)
}

// KBGrantUserLookup resolves a grant target inside the workspace. Narrow so the
// service can be unit-tested without the full user repository.
type KBGrantUserLookup interface {
	GetUserByID(ctx context.Context, id string) (*types.User, error)
}

// KBGrantKBUpdater persists the access mode change.
type KBGrantKBUpdater interface {
	UpdateKnowledgeBase(ctx context.Context, kb *types.KnowledgeBase) error
}

// KBPermissionService is the single decision point for per-KB member access.
type KBPermissionService interface {
	ListGrants(ctx context.Context, tenantID uint64, kbID string) ([]*types.KnowledgeBaseGrant, error)
	// SetGrant validates the member belongs to the workspace and upserts the
	// permission. The creator and workspace Admin/Owner cannot be downgraded
	// by a grant — they already hold admin through their role.
	SetGrant(
		ctx context.Context, tenantID uint64, kbID string,
		userID string, permission types.OrgMemberRole, actorUserID string,
	) (*types.KnowledgeBaseGrant, error)
	RemoveGrant(ctx context.Context, tenantID uint64, kbID string, userID string) error
	// SetAccessMode switches a KB between workspace-visible and restricted.
	// Switching to restricted seeds an admin grant for the creator so the
	// caller never locks themselves out.
	SetAccessMode(
		ctx context.Context, kb *types.KnowledgeBase, mode string, actorUserID string,
	) (*types.KnowledgeBase, error)
	// PermissionForUser resolves the explicit grant level, if any.
	PermissionForUser(ctx context.Context, kbID string, userID string) (types.OrgMemberRole, bool, error)
	// FilterVisible drops restricted KBs the caller may not read. Workspace
	// Admin/Owner and machine principals (empty user id) see everything.
	FilterVisible(
		ctx context.Context, kbs []*types.KnowledgeBase, caller types.Caller,
	) ([]*types.KnowledgeBase, error)
}
