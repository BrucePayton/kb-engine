package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
)

func filterKnowledgeBasesForCaller(ctx context.Context, kbs []*types.KnowledgeBase) []*types.KnowledgeBase {
	if len(kbs) == 0 {
		return kbs
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID == 0 || strings.TrimSpace(caller.UserID) == "" {
		return kbs
	}
	out := make([]*types.KnowledgeBase, 0, len(kbs))
	for _, kb := range kbs {
		if kb == nil {
			continue
		}
		if kb.TenantID == caller.TenantID {
			if _, ok := kb.ResolveSameTenantMemberPermission(ctx, caller); !ok {
				continue
			}
		}
		out = append(out, kb)
	}
	return out
}

func (s *knowledgeBaseService) GetKnowledgeBaseACL(
	ctx context.Context,
	kbID string,
) (*types.KnowledgeBaseMemberACL, error) {
	tenantID, ok := types.TenantIDFromContext(ctx)
	if !ok || tenantID == 0 {
		return nil, werrors.NewUnauthorizedError("Workspace ID not found in context")
	}
	kb, err := s.repo.GetKnowledgeBaseByIDAndTenant(ctx, kbID, tenantID)
	if err != nil {
		if err == repository.ErrKnowledgeBaseNotFound {
			return nil, werrors.NewNotFoundError("知识库不存在")
		}
		return nil, err
	}
	if kb.MemberACL == nil {
		return &types.KnowledgeBaseMemberACL{
			Restricted: false,
			OwnerID:    kb.CreatorID,
		}, nil
	}
	cp := *kb.MemberACL
	if !cp.Ownerless && cp.OwnerID == "" {
		cp.OwnerID = kb.CreatorID
	}
	return &cp, nil
}

func (s *knowledgeBaseService) UpdateKnowledgeBaseACL(
	ctx context.Context,
	kbID string,
	input *types.KnowledgeBaseMemberACL,
) (*types.KnowledgeBaseMemberACL, error) {
	if input == nil {
		return nil, werrors.NewBadRequestError("ACL payload is required")
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID == 0 {
		return nil, werrors.NewUnauthorizedError("Workspace ID not found in context")
	}
	kb, err := s.repo.GetKnowledgeBaseByIDAndTenant(ctx, kbID, caller.TenantID)
	if err != nil {
		if err == repository.ErrKnowledgeBaseNotFound {
			return nil, werrors.NewNotFoundError("知识库不存在")
		}
		return nil, err
	}

	// Authorization:
	// 1. Workspace Owner/Admin can always update ACL.
	// 2. Current effective KB Owner or listed KB Admin (with Contributor+ role) can update ACL.
	// 3. When the KB is currently marked Ownerless, a Contributor+ member may claim ownership
	//    (setting Ownerless=false and OwnerID=caller.UserID).
	if _, isAPIKey := types.TenantAPIKeyScopeFromContext(ctx); isAPIKey {
		if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbID); err != nil {
			return nil, err
		}
	}
	authorized := caller.UserID == "" || caller.Role.HasPermission(types.TenantRoleAdmin)
	if !authorized {
		_, authorized = types.TenantAPIKeyScopeFromContext(ctx)
	}
	if !authorized && caller.Role.HasPermission(types.TenantRoleContributor) {
		uid := strings.TrimSpace(caller.UserID)
		curOwner := kb.EffectiveOwnerID()
		if curOwner != "" && uid == curOwner {
			authorized = true
		} else if kb.MemberACL != nil && slices.Contains(kb.MemberACL.AdminIDs, uid) {
			authorized = true
		} else if kb.MemberACL != nil && kb.MemberACL.Ownerless && !input.Ownerless && strings.TrimSpace(input.OwnerID) == uid {
			authorized = true
		}
	}
	if !authorized {
		return nil, werrors.NewForbiddenError("无权修改该知识库成员访问权限")
	}

	acl := *input
	acl.Normalize()
	if !acl.Ownerless && acl.OwnerID == "" {
		acl.OwnerID = kb.EffectiveOwnerID()
	}
	acl.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	kb.MemberACL = &acl
	if !acl.Ownerless && acl.OwnerID != "" {
		kb.CreatorID = acl.OwnerID
	}
	kb.UpdatedAt = time.Now()
	if err := s.repo.UpdateKnowledgeBase(ctx, kb); err != nil {
		return nil, err
	}
	return &acl, nil
}
