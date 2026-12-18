package handler

import (
	"context"
	goerrors "errors"
	"net/http"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

type knowledgePolicyService interface {
	GetRetrievalPolicy(ctx context.Context, knowledgeID string) (*service.KnowledgeRetrievalPolicyStatus, error)
	ApplyRetrievalPolicy(
		ctx context.Context,
		knowledgeID string,
		input *types.KnowledgeRetrievalPolicy,
	) (*service.KnowledgeRetrievalPolicyStatus, error)
}

// GetRetrievalPolicy returns the live retrieval policy and effective window evaluation for a document.
func (h *KnowledgeHandler) GetRetrievalPolicy(c *gin.Context) {
	id := secutils.SanitizeForLog(c.Param("id"))
	if id == "" {
		c.Error(errors.NewBadRequestError("Knowledge ID cannot be empty"))
		return
	}
	_, effCtx, err := h.resolveKnowledgeAndValidateKBAccess(c, id, types.OrgRoleViewer)
	if err != nil {
		c.Error(err)
		return
	}
	svc, ok := h.kgService.(knowledgePolicyService)
	if !ok {
		c.Error(errors.NewServiceUnavailableError("retrieval policy service unavailable"))
		return
	}
	status, err := svc.GetRetrievalPolicy(effCtx, id)
	if err != nil {
		var appErr *errors.AppError
		if goerrors.As(err, &appErr) {
			_ = c.Error(appErr)
		} else {
			_ = c.Error(errors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}

// ApplyRetrievalPolicy persists document enablement and effective-date retrieval policy.
func (h *KnowledgeHandler) ApplyRetrievalPolicy(c *gin.Context) {
	id := secutils.SanitizeForLog(c.Param("id"))
	if id == "" {
		c.Error(errors.NewBadRequestError("Knowledge ID cannot be empty"))
		return
	}
	_, effCtx, err := h.resolveKnowledgeAndValidateKBAccess(c, id, types.OrgRoleEditor)
	if err != nil {
		c.Error(err)
		return
	}
	var req types.KnowledgeRetrievalPolicy
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	svc, ok := h.kgService.(knowledgePolicyService)
	if !ok {
		c.Error(errors.NewServiceUnavailableError("retrieval policy service unavailable"))
		return
	}
	status, err := svc.ApplyRetrievalPolicy(effCtx, id, &req)
	if err != nil {
		var appErr *errors.AppError
		if goerrors.As(err, &appErr) {
			_ = c.Error(appErr)
		} else {
			_ = c.Error(errors.NewInternalServerError(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": status})
}
