package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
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
	permissions := kbReadPermissions(ctx, s.kbShareService)
	caller := types.CallerFromContext(ctx)
	kbAllowedCache := make(map[string]bool)
	canReadKB := func(kbID string, ownerTenantID uint64) bool {
		if val, seen := kbAllowedCache[kbID]; seen {
			return val
		}
		allowed, err := permissions.Check(kbID, ownerTenantID, types.OrgRoleViewer)
		if err != nil || !allowed {
			kbAllowedCache[kbID] = false
			return false
		}
		if s.repo != nil && ownerTenantID == caller.TenantID && caller.UserID != "" && !access.HasKBGrant(ctx, kbID, ownerTenantID, types.OrgRoleViewer) {
			if kb, kbErr := s.repo.GetKnowledgeBaseByID(ctx, kbID); kbErr == nil && kb != nil {
				_, ok := kb.ResolveSameTenantMemberPermission(ctx, caller)
				kbAllowedCache[kbID] = ok
				return ok
			}
		}
		kbAllowedCache[kbID] = true
		return true
	}
	knowledgeMap := make(map[string]*types.Knowledge, len(rows))
	appendAllowed := func(k *types.Knowledge) {
		if k == nil {
			return
		}
		if canReadKB(k.KnowledgeBaseID, k.TenantID) {
			knowledgeMap[k.ID] = k
		}
	}
	for _, k := range rows {
		appendAllowed(k)
	}
	// Knowledge of org-shared KBs lives in the sharing workspace. Fetch all
	// of it in one query; it used to be one query per ID, serially.
	missing := s.findMissingIDs(knowledgeIDs, func(id string) bool { return rows[id] != nil })
	if len(missing) == 0 {
		return knowledgeMap, nil
	}
	crossRows, err := s.kgRepo.GetKnowledgeBatchByIDOnly(ctx, missing)
	if err != nil {
		return nil, err
	}
	for _, k := range crossRows {
		appendAllowed(k)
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
	permissions := kbReadPermissions(ctx, s.kbShareService)
	caller := types.CallerFromContext(ctx)
	kbAllowedCache := make(map[string]bool)
	canReadKB := func(kbID string, ownerTenantID uint64) bool {
		if val, seen := kbAllowedCache[kbID]; seen {
			return val
		}
		allowed, err := permissions.Check(kbID, ownerTenantID, types.OrgRoleViewer)
		if err != nil || !allowed {
			kbAllowedCache[kbID] = false
			return false
		}
		if s.repo != nil && ownerTenantID == caller.TenantID && caller.UserID != "" && !access.HasKBGrant(ctx, kbID, ownerTenantID, types.OrgRoleViewer) {
			if kb, kbErr := s.repo.GetKnowledgeBaseByID(ctx, kbID); kbErr == nil && kb != nil {
				_, ok := kb.ResolveSameTenantMemberPermission(ctx, caller)
				kbAllowedCache[kbID] = ok
				return ok
			}
		}
		kbAllowedCache[kbID] = true
		return true
	}
	chunks := make([]*types.Chunk, 0, len(rows))
	foundSet := make(map[string]bool)
	appendAllowed := func(c *types.Chunk) {
		if c == nil || foundSet[c.ID] {
			return
		}
		if canReadKB(c.KnowledgeBaseID, c.TenantID) {
			chunks = append(chunks, c)
			foundSet[c.ID] = true
		}
	}
	for _, c := range rows {
		appendAllowed(c)
		if c != nil {
			foundSet[c.ID] = true
		}
	}
	missing := s.findMissingIDs(chunkIDs, func(id string) bool { return foundSet[id] })
	if len(missing) == 0 {
		return chunks, nil
	}
	crossChunks, err := s.chunkRepo.ListChunksByIDOnly(ctx, missing)
	if err != nil {
		logger.Warnf(ctx, "[listChunksByIDWithShared] Failed to fetch chunks by ID only: %v", err)
		return nil, err
	}
	for _, c := range crossChunks {
		appendAllowed(c)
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
