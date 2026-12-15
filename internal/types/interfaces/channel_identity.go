package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// IMContactLabelRepository stores operator-assigned display names for channel
// session senders, keyed by (tenant, platform, identity hash).
type IMContactLabelRepository interface {
	// ListByHashes returns the labels that exist for the given hashes, keyed
	// by hash. Missing hashes are simply absent from the map.
	ListByHashes(
		ctx context.Context, tenantID uint64, platform string, hashes []string,
	) (map[string]*types.IMContactLabel, error)
	// Upsert inserts or replaces the label for its (tenant, platform, hash).
	Upsert(ctx context.Context, label *types.IMContactLabel) error
	// Delete removes one label and reports how many rows were removed.
	Delete(ctx context.Context, tenantID uint64, platform, hash string) (int64, error)
}
