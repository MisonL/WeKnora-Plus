package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// TenantService defines the tenant service interface
type TenantService interface {
	// CreateTenant creates a tenant
	CreateTenant(ctx context.Context, tenant *types.Tenant) (*types.Tenant, error)
	// GetTenantByID gets a tenant by ID
	GetTenantByID(ctx context.Context, id uint64) (*types.Tenant, error)
	// GetTenantsByIDs batches GetTenantByID for multiple IDs in a single
	// query. Returns a map keyed by tenant ID for O(1) lookup at the
	// call site; missing tenants are simply absent from the map.
	GetTenantsByIDs(ctx context.Context, ids []uint64) (map[uint64]*types.Tenant, error)
	// ListTenants lists all tenants
	ListTenants(ctx context.Context) ([]*types.Tenant, error)
	// UpdateTenant updates a tenant
	UpdateTenant(ctx context.Context, tenant *types.Tenant) (*types.Tenant, error)
	// SetChatHistoryConfig persists only this setting. MessageService serializes
	// calls with history indexing/cleanup; generic tenant updates must not write it.
	SetChatHistoryConfig(ctx context.Context, tenantID uint64, config *types.ChatHistoryConfig) error
	// UpdateTenantProfile changes only supplied display fields, including an empty description.
	UpdateTenantProfile(ctx context.Context, id uint64, name, description *string) (*types.Tenant, error)
	// DeleteTenant deletes a tenant
	DeleteTenant(ctx context.Context, id uint64) error
	// ListAllTenants lists all tenants (for users with cross-tenant access permission)
	ListAllTenants(ctx context.Context) ([]*types.Tenant, error)
	// BulkSetStorageQuota overwrites every tenant's storage_quota with
	// quotaBytes. Returns how many rows were affected. Used by the
	// SystemAdmin "apply default to all tenants" action; bypasses the
	// per-tenant whitelist on PUT /tenants/:id (which intentionally
	// forbids storage_quota edits for Owners). quotaBytes must be > 0;
	// callers are responsible for resolving GB→bytes.
	BulkSetStorageQuota(ctx context.Context, quotaBytes int64) (int64, error)
	// SearchTenants searches tenants with pagination and filters
	SearchTenants(ctx context.Context, keyword string, tenantID uint64, page, pageSize int) ([]*types.Tenant, int64, error)
	// GetTenantByIDForUser gets a tenant by ID with permission check
	GetTenantByIDForUser(ctx context.Context, tenantID uint64, userID string) (*types.Tenant, error)
	// GetWeKnoraCloudCredentials returns the decrypted WeKnoraCloud credentials for the current tenant.
	GetWeKnoraCloudCredentials(ctx context.Context) *types.WeKnoraCloudCredentials
}

// TenantRepository defines the tenant repository interface
type TenantRepository interface {
	// CreateTenant creates a tenant
	CreateTenant(ctx context.Context, tenant *types.Tenant) error
	// GetTenantByID gets a tenant by ID
	GetTenantByID(ctx context.Context, id uint64) (*types.Tenant, error)
	// GetTenantsByIDs batches GetTenantByID; see TenantService.GetTenantsByIDs.
	GetTenantsByIDs(ctx context.Context, ids []uint64) (map[uint64]*types.Tenant, error)
	// ListTenants lists all tenants
	ListTenants(ctx context.Context) ([]*types.Tenant, error)
	// SearchTenants searches tenants with pagination and filters
	SearchTenants(ctx context.Context, keyword string, tenantID uint64, page, pageSize int) ([]*types.Tenant, int64, error)
	// UpdateTenant updates a tenant
	UpdateTenant(ctx context.Context, tenant *types.Tenant) error
	// SetChatHistoryConfig is the only update path for the managed history config.
	SetChatHistoryConfig(ctx context.Context, tenantID uint64, config *types.ChatHistoryConfig) error
	// UpdateTenantProfile changes only supplied display fields.
	UpdateTenantProfile(ctx context.Context, id uint64, name, description *string) error
	// DeleteTenant deletes a tenant
	DeleteTenant(ctx context.Context, id uint64) error
	// AdjustStorageUsed adjusts the storage used for a tenant
	AdjustStorageUsed(ctx context.Context, tenantID uint64, delta int64) error
	// ReserveStorageQuota adds delta under a row lock only if the result stays
	// within the tenant's quota, and reports whether it did. Reading the quota
	// outside the lock lets two concurrent writers both pass a check whose sum
	// exceeds it; this makes the check and the reservation one operation.
	ReserveStorageQuota(ctx context.Context, tenantID uint64, delta int64) (bool, error)
	// BulkSetStorageQuota — see TenantService.BulkSetStorageQuota.
	BulkSetStorageQuota(ctx context.Context, quotaBytes int64) (int64, error)
}

type TenantAPIKeyCreateRequest struct {
	TenantID         uint64
	ScopeType        types.APIKeyScopeType
	Name             string
	FullAccess       bool
	KnowledgeBaseIDs []string
	Capabilities     []string
	// AgentID optionally binds the key to one agent; empty means no binding.
	AgentID string
	// RateLimitPerMinute and DailyQuota cap this key's request rate; 0 means
	// unlimited for that window.
	RateLimitPerMinute int
	DailyQuota         int
	ExpiresAt          *time.Time
}

type TenantAPIKeyCreateResult struct {
	APIKey *types.TenantAPIKey
	Token  string
}

// TenantAPIKeyUpdateRequest 修改已创建租户 API Key 的可配置属性。
// 配置语义与创建接口一致：FullAccess 为 true 时忽略细粒度能力和知识库范围。
type TenantAPIKeyUpdateRequest struct {
	TenantID         uint64
	APIKeyID         uint64
	Name             string
	FullAccess       bool
	KnowledgeBaseIDs []string
	Capabilities     []string
	// AgentID optionally binds the key to one agent; a non-nil empty string
	// clears the binding and nil keeps the stored binding.
	AgentID *string
	// RateLimitPerMinute and DailyQuota replace the stored limits when non-nil;
	// a non-nil zero removes that limit and nil keeps the stored limit.
	RateLimitPerMinute *int
	DailyQuota         *int
	ExpiresAt          *time.Time
}

type TenantAPIKeyRepository interface {
	CreateAPIKey(ctx context.Context, key *types.TenantAPIKey) error
	GetAPIKeyByHash(ctx context.Context, hash string) (*types.TenantAPIKey, error)
	// GetAPIKeyByID loads one live key of the tenant. It scopes the lookup so
	// rotation cannot read or replace another tenant's key.
	GetAPIKeyByID(ctx context.Context, tenantID uint64, id uint64) (*types.TenantAPIKey, error)
	ListAPIKeys(ctx context.Context, tenantID uint64) ([]*types.TenantAPIKey, error)
	// ListAPIKeysPage returns up to limit live workspace-scoped keys with an id
	// below afterID (0 starts from the newest), ordered by id descending.
	// Walking with the last returned id as the next afterID is a keyset cursor:
	// rows inserted or revoked between page requests can neither repeat a key
	// already shown nor shift a live key out of the next page. Platform keys
	// are excluded.
	ListAPIKeysPage(ctx context.Context, afterID uint64, limit int) ([]*types.TenantAPIKey, error)
	ListPlatformAPIKeys(ctx context.Context) ([]*types.TenantAPIKey, error)
	UpdateAPIKey(ctx context.Context, tenantID uint64, id uint64, key *types.TenantAPIKey) (*types.TenantAPIKey, error)
	// RotateAPIKey inserts replacement and revokes the old key in one
	// transaction, so a crash or failed write can neither leave two live
	// secrets nor revoke the only live secret without a replacement.
	RotateAPIKey(ctx context.Context, tenantID uint64, oldID uint64, replacement *types.TenantAPIKey) error
	RevokeAPIKey(ctx context.Context, tenantID uint64, id uint64) error
	RevokePlatformAPIKey(ctx context.Context, id uint64) error
	UpdateAPIKeyHash(ctx context.Context, id uint64, hash string) error
	UpdateAPIKeyLastUsed(ctx context.Context, id uint64, at time.Time) error
	// ListKeysWithPlaceholderHash returns keys whose key_hash is still the
	// migration placeholder (never authenticated since the 000065 upgrade),
	// so the real SHA-256 hash can be computed and backfilled.
	ListKeysWithPlaceholderHash(ctx context.Context) ([]*types.TenantAPIKey, error)
	// HasKeysWithPlaceholderHash is a cheap existence probe used at startup
	// to skip loading/decrypting api_key rows once backfill is complete.
	HasKeysWithPlaceholderHash(ctx context.Context) (bool, error)
}

type TenantAPIKeyService interface {
	CreateAPIKey(ctx context.Context, req TenantAPIKeyCreateRequest) (*TenantAPIKeyCreateResult, error)
	AuthenticateAPIKey(ctx context.Context, token string) (*types.TenantAPIKey, error)
	ListAPIKeys(ctx context.Context, tenantID uint64) ([]*types.TenantAPIKey, error)
	// ListAPIKeysPage loads one keyset page of workspace API keys across all
	// workspaces and returns the cursor (the last returned key id) to continue
	// from plus whether another page follows, so callers serving cross-workspace
	// listings never load the whole table.
	ListAPIKeysPage(ctx context.Context, afterID uint64, limit int) ([]*types.TenantAPIKey, uint64, bool, error)
	ListPlatformAPIKeys(ctx context.Context) ([]*types.TenantAPIKey, error)
	UpdateAPIKey(ctx context.Context, req TenantAPIKeyUpdateRequest) (*types.TenantAPIKey, error)
	// RotateAPIKey replaces the secret of one key while keeping its
	// configuration. Creating the replacement and revoking the old secret
	// happen in one database transaction, so a failure leaves exactly one
	// live secret.
	RotateAPIKey(ctx context.Context, tenantID uint64, id uint64) (*TenantAPIKeyCreateResult, error)
	RevokeAPIKey(ctx context.Context, tenantID uint64, id uint64) error
	RevokePlatformAPIKey(ctx context.Context, id uint64) error
	// BackfillMissingKeyHashes computes and persists the SHA-256 key_hash
	// for legacy keys still carrying the migration placeholder.
	// Returns the number of keys backfilled.
	BackfillMissingKeyHashes(ctx context.Context) (int, error)
}
