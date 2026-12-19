package repository

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

var ErrTenantAPIKeyNotFound = errors.New("tenant api key not found")

type tenantAPIKeyRepository struct {
	db *gorm.DB
}

func NewTenantAPIKeyRepository(db *gorm.DB) interfaces.TenantAPIKeyRepository {
	return &tenantAPIKeyRepository{db: db}
}

func (r *tenantAPIKeyRepository) CreateAPIKey(ctx context.Context, key *types.TenantAPIKey) error {
	return r.db.WithContext(ctx).Create(key).Error
}

func (r *tenantAPIKeyRepository) GetAPIKeyByHash(ctx context.Context, hash string) (*types.TenantAPIKey, error) {
	var key types.TenantAPIKey
	err := r.db.WithContext(ctx).Session(&gorm.Session{SkipHooks: true}).
		Where("key_hash = ?", hash).
		First(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrTenantAPIKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}

func (r *tenantAPIKeyRepository) GetAPIKeyByID(
	ctx context.Context, tenantID uint64, id uint64,
) (*types.TenantAPIKey, error) {
	var key types.TenantAPIKey
	err := r.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND revoked_at IS NULL", id, tenantID).
		First(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrTenantAPIKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}

func (r *tenantAPIKeyRepository) ListAPIKeys(ctx context.Context, tenantID uint64) ([]*types.TenantAPIKey, error) {
	var keys []*types.TenantAPIKey
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND revoked_at IS NULL", tenantID).
		Order("created_at DESC").
		Find(&keys).Error
	return keys, err
}

// ListAPIKeysPage returns up to limit live workspace-scoped keys with an id
// below afterID (0 starts from the newest), ordered by id descending. The
// primary key is immutable and unique, so walking with the last returned id as
// the next cursor is a keyset page: a key inserted or revoked between two page
// requests can neither repeat a row the operator already saw nor shift a
// still-live row out of the next page, which offset paging cannot guarantee on
// a mutable table.
func (r *tenantAPIKeyRepository) ListAPIKeysPage(
	ctx context.Context, afterID uint64, limit int,
) ([]*types.TenantAPIKey, error) {
	// Ids are signed BIGINT columns: a cursor above that domain cannot name a
	// row, and database/sql refuses to bind a uint64 with the high bit set, so
	// treat it as "start from the newest" rather than let the query fail.
	if afterID > math.MaxInt64 {
		afterID = 0
	}
	query := r.db.WithContext(ctx).
		Where("scope_type = ? AND revoked_at IS NULL", types.APIKeyScopeTenant)
	if afterID > 0 {
		query = query.Where("id < ?", afterID)
	}
	var keys []*types.TenantAPIKey
	err := query.Order("id DESC").Limit(limit).Find(&keys).Error
	return keys, err
}

func (r *tenantAPIKeyRepository) ListPlatformAPIKeys(ctx context.Context) ([]*types.TenantAPIKey, error) {
	var keys []*types.TenantAPIKey
	err := r.db.WithContext(ctx).
		Where("scope_type = ? AND revoked_at IS NULL", types.APIKeyScopePlatform).
		Order("created_at DESC").
		Find(&keys).Error
	return keys, err
}

// UpdateAPIKey 更新租户 API Key 的可配置属性。
// tenant_id 和 scope_type 同时参与条件，避免跨租户或误改平台级 Key。
func (r *tenantAPIKeyRepository) UpdateAPIKey(
	ctx context.Context, tenantID uint64, id uint64, update *types.TenantAPIKey,
) (*types.TenantAPIKey, error) {
	res := r.db.WithContext(ctx).
		Model(&types.TenantAPIKey{}).
		Where("id = ? AND tenant_id = ? AND scope_type = ? AND revoked_at IS NULL",
			id, tenantID, types.APIKeyScopeTenant).
		Updates(map[string]any{
			"name":                  update.Name,
			"full_access":           update.FullAccess,
			"knowledge_base_ids":    update.KnowledgeBaseIDs,
			"capabilities":          update.Capabilities,
			"agent_id":              strings.TrimSpace(update.AgentID),
			"rate_limit_per_minute": update.RateLimitPerMinute,
			"daily_quota":           update.DailyQuota,
			"expires_at":            update.ExpiresAt,
		})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrTenantAPIKeyNotFound
	}

	var updatedKey types.TenantAPIKey
	if err := r.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ? AND revoked_at IS NULL", id, tenantID).
		First(&updatedKey).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrTenantAPIKeyNotFound
		}
		return nil, err
	}
	return &updatedKey, nil
}

// RotateAPIKey inserts the replacement row and revokes oldID in a single
// transaction. Either both changes commit or neither does, so a process
// crash or database error between the two writes cannot leave two live
// secrets active.
func (r *tenantAPIKeyRepository) RotateAPIKey(
	ctx context.Context, tenantID uint64, oldID uint64, replacement *types.TenantAPIKey,
) error {
	now := time.Now().UTC()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(replacement).Error; err != nil {
			return err
		}
		res := tx.Model(&types.TenantAPIKey{}).
			Where("id = ? AND tenant_id = ? AND scope_type = ? AND revoked_at IS NULL",
				oldID, tenantID, types.APIKeyScopeTenant).
			Update("revoked_at", &now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrTenantAPIKeyNotFound
		}
		return nil
	})
}

func (r *tenantAPIKeyRepository) RevokeAPIKey(ctx context.Context, tenantID uint64, id uint64) error {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).
		Model(&types.TenantAPIKey{}).
		Where("id = ? AND tenant_id = ? AND revoked_at IS NULL", id, tenantID).
		Update("revoked_at", &now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrTenantAPIKeyNotFound
	}
	return nil
}

func (r *tenantAPIKeyRepository) RevokePlatformAPIKey(ctx context.Context, id uint64) error {
	now := time.Now().UTC()
	res := r.db.WithContext(ctx).
		Model(&types.TenantAPIKey{}).
		Where("id = ? AND scope_type = ? AND revoked_at IS NULL", id, types.APIKeyScopePlatform).
		Update("revoked_at", &now)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrTenantAPIKeyNotFound
	}
	return nil
}

func (r *tenantAPIKeyRepository) UpdateAPIKeyHash(ctx context.Context, id uint64, hash string) error {
	return r.db.WithContext(ctx).
		Model(&types.TenantAPIKey{}).
		Where("id = ? AND revoked_at IS NULL", id).
		Update("key_hash", hash).Error
}

// placeholderKeyHashPrefix mirrors the value written by migration
// 000065_tenant_api_keys.up.sql ('migrated-tenant-' || id). Rows still
// carrying it have never been authenticated since the upgrade, so their
// key_hash is not the real SHA-256 of the API key yet.
const placeholderKeyHashPrefix = "migrated-tenant-"

func (r *tenantAPIKeyRepository) HasKeysWithPlaceholderHash(ctx context.Context) (bool, error) {
	var id uint64
	err := r.db.WithContext(ctx).Session(&gorm.Session{SkipHooks: true}).
		Model(&types.TenantAPIKey{}).
		Select("id").
		Where("key_hash LIKE ? AND revoked_at IS NULL", placeholderKeyHashPrefix+"%").
		Limit(1).
		Scan(&id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return id != 0, nil
}

func (r *tenantAPIKeyRepository) ListKeysWithPlaceholderHash(
	ctx context.Context,
) ([]*types.TenantAPIKey, error) {
	var keys []*types.TenantAPIKey
	// AfterFind decrypts api_key, so callers get the plaintext token needed
	// to compute the real hash.
	err := r.db.WithContext(ctx).
		Where("key_hash LIKE ? AND revoked_at IS NULL", placeholderKeyHashPrefix+"%").
		Find(&keys).Error
	return keys, err
}

func (r *tenantAPIKeyRepository) UpdateAPIKeyLastUsed(ctx context.Context, id uint64, at time.Time) error {
	return r.db.WithContext(ctx).
		Model(&types.TenantAPIKey{}).
		Where("id = ? AND revoked_at IS NULL", id).
		Update("last_used_at", &at).Error
}
