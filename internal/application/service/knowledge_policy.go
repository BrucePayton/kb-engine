package service

import (
	"context"
	"strings"
	"time"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// KnowledgeRetrievalPolicyStatus reports the live document retrieval gate and policy receipt.
type KnowledgeRetrievalPolicyStatus struct {
	KnowledgeID           string                          `json:"knowledge_id"`
	KnowledgeBaseID       string                          `json:"knowledge_base_id"`
	EnableStatus          string                          `json:"enable_status"`
	ParseStatus           string                          `json:"parse_status"`
	WindowState           string                          `json:"window_state"`
	RetrievableNow        bool                            `json:"retrievable_now"`
	SupersededDocumentIDs []string                        `json:"superseded_document_ids,omitempty"`
	Policy                *types.KnowledgeRetrievalPolicy `json:"policy"`
}

func (s *knowledgeService) GetRetrievalPolicy(
	ctx context.Context,
	knowledgeID string,
) (*KnowledgeRetrievalPolicyStatus, error) {
	record, err := s.GetKnowledgeByID(ctx, knowledgeID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, werrors.NewNotFoundError("知识文档不存在")
	}
	now := time.Now()
	policy := record.GetRetrievalPolicy()
	windowState := "active"
	if policy != nil {
		windowState = policy.WindowState(now)
	} else if strings.EqualFold(strings.TrimSpace(record.EnableStatus), "disabled") ||
		strings.EqualFold(strings.TrimSpace(record.ParseStatus), types.ManualKnowledgeStatusDraft) {
		windowState = "disabled"
	}
	return &KnowledgeRetrievalPolicyStatus{
		KnowledgeID:     record.ID,
		KnowledgeBaseID: record.KnowledgeBaseID,
		EnableStatus:    record.EnableStatus,
		ParseStatus:     record.ParseStatus,
		WindowState:     windowState,
		RetrievableNow:  record.IsRetrievableAt(now),
		Policy:          policy,
	}, nil
}

func (s *knowledgeService) ApplyRetrievalPolicy(
	ctx context.Context,
	knowledgeID string,
	input *types.KnowledgeRetrievalPolicy,
) (*KnowledgeRetrievalPolicyStatus, error) {
	if input == nil {
		return nil, werrors.NewBadRequestError("retrieval policy payload is required")
	}
	if err := input.Validate(); err != nil {
		return nil, werrors.NewBadRequestError(err.Error())
	}
	record, _, err := loadKnowledgeWrite(ctx, s.repo, s.kbService, knowledgeID)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	prev := record.GetRetrievalPolicy()
	var rev int64 = 1
	if prev != nil && prev.PolicyRevision >= 1 {
		rev = prev.PolicyRevision + 1
	}

	caller := types.CallerFromContext(ctx)
	policy := *input
	if policy.Enabled == nil {
		defaultEnabled := true
		policy.Enabled = &defaultEnabled
	}
	policy.PolicyRevision = rev
	policy.UpdatedAt = now.UTC().Format(time.RFC3339)
	if caller.UserID != "" {
		policy.UpdatedBy = caller.UserID
	}

	if err := record.SetRetrievalPolicy(&policy); err != nil {
		return nil, werrors.NewInternalServerError(err.Error())
	}
	if *policy.Enabled && !strings.EqualFold(strings.TrimSpace(record.ParseStatus), types.ManualKnowledgeStatusDraft) {
		record.EnableStatus = "enabled"
	} else {
		record.EnableStatus = "disabled"
	}
	record.UpdatedAt = now
	if err := s.repo.UpdateKnowledge(ctx, record); err != nil {
		logger.Errorf(ctx, "Failed to update knowledge retrieval policy for %s: %v", knowledgeID, err)
		return nil, err
	}

	var superseded []string
	windowState := policy.WindowState(now)
	// When an approved version enters its active window and carries a policy_key,
	// supersede older documents in the same KB carrying the same policy_key.
	if policy.SupersedeSamePolicyKey && policy.PolicyKey != "" && windowState == "active" && record.IsRetrievableAt(now) {
		siblings, listErr := s.repo.ListKnowledgeByKnowledgeBaseID(ctx, record.TenantID, record.KnowledgeBaseID)
		if listErr == nil {
			for _, sib := range siblings {
				if sib == nil || sib.ID == record.ID {
					continue
				}
				sibPolicy := sib.GetRetrievalPolicy()
				if sibPolicy == nil || sibPolicy.PolicyKey != policy.PolicyKey {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(sib.EnableStatus), "disabled") &&
					sibPolicy.Enabled != nil && !*sibPolicy.Enabled {
					continue
				}
				disabledFlag := false
				sibCopy := *sibPolicy
				sibCopy.Enabled = &disabledFlag
				sibCopy.PolicyRevision = sibPolicy.PolicyRevision + 1
				sibCopy.UpdatedAt = now.UTC().Format(time.RFC3339)
				if caller.UserID != "" {
					sibCopy.UpdatedBy = caller.UserID
				}
				if err := sib.SetRetrievalPolicy(&sibCopy); err == nil {
					sib.EnableStatus = "disabled"
					sib.UpdatedAt = now
					if uErr := s.repo.UpdateKnowledge(ctx, sib); uErr == nil {
						superseded = append(superseded, sib.ID)
					}
				}
			}
		}
	}

	return &KnowledgeRetrievalPolicyStatus{
		KnowledgeID:           record.ID,
		KnowledgeBaseID:       record.KnowledgeBaseID,
		EnableStatus:          record.EnableStatus,
		ParseStatus:           record.ParseStatus,
		WindowState:           windowState,
		RetrievableNow:        record.IsRetrievableAt(now),
		SupersededDocumentIDs: superseded,
		Policy:                &policy,
	}, nil
}
