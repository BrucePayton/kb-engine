package handler

import (
	"context"
	goerrors "errors"
	"net/http"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

type knowledgeBaseACLService interface {
	GetKnowledgeBaseACL(ctx context.Context, kbID string) (*types.KnowledgeBaseMemberACL, error)
	UpdateKnowledgeBaseACL(
		ctx context.Context,
		kbID string,
		input *types.KnowledgeBaseMemberACL,
	) (*types.KnowledgeBaseMemberACL, error)
}

// GetKnowledgeBaseACL returns the member-level ACL for a knowledge base.
func (h *KnowledgeBaseHandler) GetKnowledgeBaseACL(c *gin.Context) {
	kbID := secutils.SanitizeForLog(c.Param("id"))
	if kbID == "" {
		c.Error(apperrors.NewBadRequestError("Knowledge base ID cannot be empty"))
		return
	}
	svc, ok := h.service.(knowledgeBaseACLService)
	if !ok {
		c.Error(apperrors.NewServiceUnavailableError("KB ACL service unavailable"))
		return
	}
	acl, err := svc.GetKnowledgeBaseACL(c.Request.Context(), kbID)
	if err != nil {
		var appErr *apperrors.AppError
		if goerrors.As(err, &appErr) {
			_ = c.Error(appErr)
		} else {
			_ = c.Error(apperrors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": acl})
}

// UpdateKnowledgeBaseACL updates member-level visibility, admins, owner, and ownerless state on a KB.
func (h *KnowledgeBaseHandler) UpdateKnowledgeBaseACL(c *gin.Context) {
	kbID := secutils.SanitizeForLog(c.Param("id"))
	if kbID == "" {
		c.Error(apperrors.NewBadRequestError("Knowledge base ID cannot be empty"))
		return
	}
	var req types.KnowledgeBaseMemberACL
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}
	svc, ok := h.service.(knowledgeBaseACLService)
	if !ok {
		c.Error(apperrors.NewServiceUnavailableError("KB ACL service unavailable"))
		return
	}
	acl, err := svc.UpdateKnowledgeBaseACL(c.Request.Context(), kbID, &req)
	if err != nil {
		var appErr *apperrors.AppError
		if goerrors.As(err, &appErr) {
			_ = c.Error(appErr)
		} else {
			_ = c.Error(apperrors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": acl})
}
