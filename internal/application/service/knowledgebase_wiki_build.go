package service

import (
	"context"
	"fmt"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// BuildWiki queues Wiki ingestion for every existing document that has
// completed parsing and is currently enabled. The pending rows are durable;
// one KB-scoped trigger is enough for the Wiki worker to drain them in batches.
func (s *knowledgeBaseService) BuildWiki(ctx context.Context, id string) (*types.WikiBuildResult, error) {
	if id == "" {
		return nil, apperrors.NewBadRequestError("knowledge base ID cannot be empty")
	}

	kb, err := s.GetKnowledgeBaseByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !kb.IsWikiEnabled() {
		return nil, apperrors.NewBadRequestError("Wiki indexing must be enabled before building the Wiki")
	}

	synthesisModelID := kb.SummaryModelID
	if kb.WikiConfig != nil && kb.WikiConfig.SynthesisModelID != "" {
		synthesisModelID = kb.WikiConfig.SynthesisModelID
	}
	if synthesisModelID == "" {
		return nil, apperrors.NewBadRequestError("a Wiki synthesis model or summary model must be configured before building the Wiki")
	}
	if s.kgRepo == nil || s.taskPendingRepo == nil || s.asynqClient == nil {
		return nil, apperrors.NewServiceUnavailableError("Wiki build queue is unavailable")
	}

	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok {
		return nil, apperrors.NewUnauthorizedError("tenant context is required")
	}
	knowledgeList, err := s.kgRepo.ListKnowledgeByKnowledgeBaseID(ctx, tenantID, id)
	if err != nil {
		return nil, fmt.Errorf("list knowledge for Wiki build: %w", err)
	}

	result := &types.WikiBuildResult{
		BuildID:         uuid.NewString(),
		KnowledgeBaseID: id,
		Status:          "queued",
	}
	for _, knowledge := range knowledgeList {
		if knowledge == nil || knowledge.ParseStatus != types.ParseStatusCompleted || knowledge.EnableStatus != "enabled" {
			result.SkippedCount++
			continue
		}
		result.DocumentCount++

		pendingOp, opErr := newWikiIngestPendingOp(ctx, tenantID, id, knowledge.ID)
		if opErr != nil {
			return nil, fmt.Errorf("create Wiki build operation for knowledge %s: %w", knowledge.ID, opErr)
		}
		accepted, enqueueErr := enqueueWikiPendingOp(ctx, s.taskPendingRepo, pendingOp)
		if enqueueErr != nil {
			if result.QueuedCount > 0 {
				_ = enqueueWikiIngestTrigger(ctx, s.asynqClient, tenantID, id)
			}
			return nil, fmt.Errorf("enqueue Wiki build operation for knowledge %s: %w", knowledge.ID, enqueueErr)
		}
		if accepted {
			result.QueuedCount++
		} else {
			result.SkippedCount++
		}
	}

	if result.QueuedCount == 0 {
		result.Status = "no_eligible_documents"
		return result, nil
	}
	if err := enqueueWikiIngestTrigger(ctx, s.asynqClient, tenantID, id); err != nil {
		return nil, err
	}

	logger.Infof(ctx, "Queued Wiki build for knowledge base %s: eligible=%d queued=%d skipped=%d",
		id, result.DocumentCount, result.QueuedCount, result.SkippedCount)
	return result, nil
}
