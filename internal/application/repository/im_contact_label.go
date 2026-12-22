package repository

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type imContactLabelRepository struct {
	db *gorm.DB
}

// NewIMContactLabelRepository creates the channel-sender label repository.
func NewIMContactLabelRepository(db *gorm.DB) interfaces.IMContactLabelRepository {
	return &imContactLabelRepository{db: db}
}

func (r *imContactLabelRepository) ListByHashes(
	ctx context.Context, tenantID uint64, platform string, hashes []string,
) (map[string]*types.IMContactLabel, error) {
	out := make(map[string]*types.IMContactLabel, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	var rows []*types.IMContactLabel
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND platform = ? AND identity_hash IN ?", tenantID, platform, hashes).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.IdentityHash] = row
	}
	return out, nil
}

func (r *imContactLabelRepository) Upsert(ctx context.Context, label *types.IMContactLabel) error {
	if label.ID == "" {
		label.ID = uuid.NewString()
	}
	return r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "platform"}, {Name: "identity_hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"display_name", "updated_by", "updated_at"}),
	}).Create(label).Error
}

func (r *imContactLabelRepository) Delete(
	ctx context.Context, tenantID uint64, platform, hash string,
) (int64, error) {
	tx := r.db.WithContext(ctx).
		Where("tenant_id = ? AND platform = ? AND identity_hash = ?", tenantID, platform, hash).
		Delete(&types.IMContactLabel{})
	return tx.RowsAffected, tx.Error
}
