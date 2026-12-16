package repository

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrKBGrantNotFound is returned when the member holds no live grant.
var ErrKBGrantNotFound = errors.New("knowledge base grant not found")

type kbGrantRepository struct {
	db *gorm.DB
}

// NewKBGrantRepository creates a new knowledge base grant repository.
func NewKBGrantRepository(db *gorm.DB) interfaces.KBGrantRepository {
	return &kbGrantRepository{db: db}
}

func (r *kbGrantRepository) ListByKnowledgeBase(
	ctx context.Context, tenantID uint64, kbID string,
) ([]*types.KnowledgeBaseGrant, error) {
	var grants []*types.KnowledgeBaseGrant
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Order("created_at ASC").
		Find(&grants).Error
	return grants, err
}

func (r *kbGrantRepository) Get(
	ctx context.Context, tenantID uint64, kbID string, userID string,
) (*types.KnowledgeBaseGrant, error) {
	query := r.db.WithContext(ctx).Where("knowledge_base_id = ? AND user_id = ?", kbID, userID)
	if tenantID != 0 {
		query = query.Where("tenant_id = ?", tenantID)
	}
	var grant types.KnowledgeBaseGrant
	err := query.First(&grant).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrKBGrantNotFound
		}
		return nil, err
	}
	return &grant, nil
}

func (r *kbGrantRepository) Upsert(
	ctx context.Context, grant *types.KnowledgeBaseGrant,
) (*types.KnowledgeBaseGrant, error) {
	if grant == nil {
		return nil, errors.New("grant is required")
	}
	existing, err := r.Get(ctx, grant.TenantID, grant.KnowledgeBaseID, grant.UserID)
	switch {
	case err == nil:
		existing.Permission = grant.Permission
		if grant.CreatedBy != "" {
			existing.CreatedBy = grant.CreatedBy
		}
		if err := r.db.WithContext(ctx).Save(existing).Error; err != nil {
			return nil, err
		}
		return existing, nil
	case !errors.Is(err, ErrKBGrantNotFound):
		return nil, err
	}
	if grant.ID == "" {
		grant.ID = uuid.New().String()
	}
	if err := r.db.WithContext(ctx).Create(grant).Error; err != nil {
		// A concurrent grant may have inserted the row between Get and Create.
		// The partial unique index rejects the duplicate; retry as an update so
		// two simultaneous grants converge instead of surfacing a 500.
		existing, getErr := r.Get(ctx, grant.TenantID, grant.KnowledgeBaseID, grant.UserID)
		if getErr == nil {
			existing.Permission = grant.Permission
			if grant.CreatedBy != "" {
				existing.CreatedBy = grant.CreatedBy
			}
			if saveErr := r.db.WithContext(ctx).Save(existing).Error; saveErr != nil {
				return nil, saveErr
			}
			return existing, nil
		}
		return nil, err
	}
	return grant, nil
}

func (r *kbGrantRepository) Delete(
	ctx context.Context, tenantID uint64, kbID string, userID string,
) error {
	res := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_base_id = ? AND user_id = ?", tenantID, kbID, userID).
		Delete(&types.KnowledgeBaseGrant{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrKBGrantNotFound
	}
	return nil
}

func (r *kbGrantRepository) ListKnowledgeBaseIDsForUser(
	ctx context.Context, tenantID uint64, userID string,
) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&types.KnowledgeBaseGrant{}).
		Where("tenant_id = ? AND user_id = ?", tenantID, userID).
		Pluck("knowledge_base_id", &ids).Error
	return ids, err
}
