package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// fetchKnowledgeData gets knowledge data in batch.
func (s *knowledgeBaseService) fetchKnowledgeData(ctx context.Context,
	tenantID uint64,
	knowledgeIDs []string,
) (map[string]*types.Knowledge, error) {
	knowledges, err := s.kgRepo.GetKnowledgeBatch(ctx, tenantID, knowledgeIDs)
	if err != nil {
		logger.ErrorWithFields(ctx, err, map[string]interface{}{
			"tenant_id":     tenantID,
			"knowledge_ids": knowledgeIDs,
		})
		return nil, err
	}

	knowledgeMap := make(map[string]*types.Knowledge, len(knowledges))
	for _, knowledge := range knowledges {
		knowledgeMap[knowledge.ID] = knowledge
	}

	return knowledgeMap, nil
}

// fetchKnowledgeDataWithShared gets knowledge data in batch, including knowledge
// from KBs authorized for the original caller. Initial tenant-scoped rows
// require the same permission check as cross-tenant expansion.
func (s *knowledgeBaseService) fetchKnowledgeDataWithShared(ctx context.Context,
	tenantID uint64,
	knowledgeIDs []string,
) (map[string]*types.Knowledge, error) {
	rows, err := s.fetchKnowledgeData(ctx, tenantID, knowledgeIDs)
	if err != nil {
		return nil, err
	}
	missing := s.findMissingIDs(knowledgeIDs, func(id string) bool { return rows[id] != nil })
	if len(missing) > 0 {
		// Knowledge of org-shared KBs lives in the sharing workspace. Fetch all
		// of it in one query; it used to be one query per ID, serially.
		crossRows, err := s.kgRepo.GetKnowledgeBatchByIDOnly(ctx, missing)
		if err != nil {
			return nil, err
		}
		for _, k := range crossRows {
			if k != nil {
				rows[k.ID] = k
			}
		}
	}
	all := make([]*types.Knowledge, 0, len(rows))
	for _, k := range rows {
		if k != nil {
			all = append(all, k)
		}
	}
	loaded := s.repo != nil
	var lookup kbByIDsLookup
	if loaded {
		lookup = s
	}
	kbByID, err := loadKBMapByIDs(ctx, lookup, uniqueKnowledgeBaseIDsFromKnowledge(all))
	if err != nil {
		return nil, err
	}
	permissions := kbReadPermissions(ctx, s.kbShareService, s.kbPermissionService)
	knowledgeMap := make(map[string]*types.Knowledge, len(all))
	for _, k := range all {
		if checkLoadedKBReadAccess(permissions, kbByID, k.KnowledgeBaseID, k.TenantID, loaded) {
			knowledgeMap[k.ID] = k
		}
	}
	return knowledgeMap, nil
}

// listChunksByIDWithShared fetches chunks by IDs, including chunks from shared KBs the user has access to.
func (s *knowledgeBaseService) listChunksByIDWithShared(ctx context.Context,
	tenantID uint64,
	chunkIDs []string,
) ([]*types.Chunk, error) {
	rows, err := s.chunkRepo.ListChunksByID(ctx, tenantID, chunkIDs)
	if err != nil {
		return nil, err
	}
	foundSet := make(map[string]bool, len(rows))
	for _, c := range rows {
		if c != nil {
			foundSet[c.ID] = true
		}
	}
	missing := s.findMissingIDs(chunkIDs, func(id string) bool { return foundSet[id] })
	var crossChunks []*types.Chunk
	if len(missing) > 0 {
		crossChunks, err = s.chunkRepo.ListChunksByIDOnly(ctx, missing)
		if err != nil {
			logger.Warnf(ctx, "[listChunksByIDWithShared] Failed to fetch chunks by ID only: %v", err)
			return nil, err
		}
	}
	all := make([]*types.Chunk, 0, len(rows)+len(crossChunks))
	seen := make(map[string]bool, len(rows)+len(crossChunks))
	for _, c := range rows {
		if c != nil && !seen[c.ID] {
			seen[c.ID] = true
			all = append(all, c)
		}
	}
	for _, c := range crossChunks {
		if c != nil && !seen[c.ID] {
			seen[c.ID] = true
			all = append(all, c)
		}
	}
	loaded := s.repo != nil
	var lookup kbByIDsLookup
	if loaded {
		lookup = s
	}
	kbByID, err := loadKBMapByIDs(ctx, lookup, uniqueKnowledgeBaseIDsFromChunks(all))
	if err != nil {
		return nil, err
	}
	permissions := kbReadPermissions(ctx, s.kbShareService, s.kbPermissionService)
	chunks := make([]*types.Chunk, 0, len(all))
	for _, c := range all {
		if checkLoadedKBReadAccess(permissions, kbByID, c.KnowledgeBaseID, c.TenantID, loaded) {
			chunks = append(chunks, c)
		}
	}
	return chunks, nil
}

// findMissingIDs returns IDs from the input slice that are not found by the exists predicate.
func (s *knowledgeBaseService) findMissingIDs(ids []string, exists func(string) bool) []string {
	var missing []string
	for _, id := range ids {
		if !exists(id) {
			missing = append(missing, id)
		}
	}
	return missing
}
