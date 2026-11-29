package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/Tencent/WeKnora/internal/application/conflict"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

type ConflictScanSettingsRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

type ConflictDecisionRequest struct {
	Action   string `json:"action" binding:"required,oneof=keep_a keep_b no_conflict undo"`
	Revision int64  `json:"revision" binding:"min=1"`
}

type ConflictHandler struct {
	bases   *KnowledgeBaseHandler
	service *conflict.Service
}

func NewConflictHandler(bases *KnowledgeBaseHandler, s *conflict.Service) *ConflictHandler {
	return &ConflictHandler{bases, s}
}

func (h *ConflictHandler) scope(c *gin.Context) *types.KnowledgeBase {
	kb, _, _, _, err := h.bases.validateAndGetKnowledgeBase(c)
	if err != nil {
		_ = c.Error(err)
		return nil
	}
	return kb
}

func conflictResult(c *gin.Context, status int, data any, err error) {
	if errors.Is(err, conflict.ErrStale) {
		_ = c.Error(apperrors.NewConflictError("The evidence or decision has changed. Refresh before retrying."))
		return
	}
	if err != nil {
		_ = c.Error(err)
		return
	}
	c.JSON(status, gin.H{"success": true, "data": data})
}

// List godoc
// @Summary 查看知识库冲突、扫描进度与设置
// @Tags 知识库
// @Produce json
// @Security Bearer
// @Security ApiKeyAuth
// @Param id path string true "知识库 ID"
// @Param page query int false "页码，从 1 开始"
// @Success 200 {object} handler.DataResponse{data=conflict.Overview}
// @Router /knowledge-bases/{id}/conflicts [get]
func (h *ConflictHandler) List(c *gin.Context) {
	kb := h.scope(c)
	if kb == nil {
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 1000000 {
		_ = c.Error(apperrors.NewBadRequestError("invalid page"))
		return
	}
	v, err := h.service.Overview(c.Request.Context(), kb, page)
	conflictResult(c, http.StatusOK, v, err)
}

// Start godoc
// @Summary 提交知识库冲突扫描
// @Tags 知识库
// @Produce json
// @Security Bearer
// @Security ApiKeyAuth
// @Param id path string true "知识库 ID"
// @Success 202 {object} handler.DataResponse{data=conflict.Scan}
// @Router /knowledge-bases/{id}/conflict-scans [post]
func (h *ConflictHandler) Start(c *gin.Context) {
	kb := h.scope(c)
	if kb == nil {
		return
	}
	if kb.SummaryModelID == "" {
		_ = c.Error(apperrors.NewBadRequestError("Configure a knowledge base summary model before scanning"))
		return
	}
	v, err := h.service.Start(c.Request.Context(), kb)
	conflictResult(c, http.StatusAccepted, v, err)
}

// Configure godoc
// @Summary 设置知识库增量冲突扫描
// @Tags 知识库
// @Produce json
// @Security Bearer
// @Security ApiKeyAuth
// @Param id path string true "知识库 ID"
// @Accept json
// @Param request body handler.ConflictScanSettingsRequest true "扫描设置"
// @Success 200 {object} handler.DataResponse
// @Router /knowledge-bases/{id}/conflict-scans/settings [put]
func (h *ConflictHandler) Configure(c *gin.Context) {
	kb := h.scope(c)
	if kb == nil {
		return
	}
	var req ConflictScanSettingsRequest
	if c.ShouldBindJSON(&req) != nil {
		_ = c.Error(apperrors.NewBadRequestError("enabled is required"))
		return
	}
	if *req.Enabled && kb.SummaryModelID == "" {
		_ = c.Error(apperrors.NewBadRequestError("Configure a knowledge base summary model before scanning"))
		return
	}
	conflictResult(c, http.StatusOK, nil, h.service.Enable(c.Request.Context(), kb, *req.Enabled))
}

// History godoc
// @Summary 查看冲突裁决记录
// @Tags 知识库
// @Produce json
// @Security Bearer
// @Security ApiKeyAuth
// @Param id path string true "知识库 ID"
// @Param case_id path string true "冲突 ID"
// @Success 200 {object} handler.DataResponse{data=[]conflict.Decision}
// @Router /knowledge-bases/{id}/conflicts/{case_id}/decisions [get]
func (h *ConflictHandler) History(c *gin.Context) {
	kb := h.scope(c)
	if kb == nil {
		return
	}
	rows, err := h.service.History(c.Request.Context(), kb, c.Param("case_id"))
	conflictResult(c, http.StatusOK, rows, err)
}

// Decide godoc
// @Summary 提交或撤销冲突裁决
// @Tags 知识库
// @Produce json
// @Security Bearer
// @Security ApiKeyAuth
// @Param id path string true "知识库 ID"
// @Accept json
// @Param case_id path string true "冲突 ID"
// @Param request body handler.ConflictDecisionRequest true "裁决与预期版本"
// @Success 200 {object} handler.DataResponse
// @Router /knowledge-bases/{id}/conflicts/{case_id}/decisions [post]
func (h *ConflictHandler) Decide(c *gin.Context) {
	kb := h.scope(c)
	if kb == nil {
		return
	}
	var req ConflictDecisionRequest
	if c.ShouldBindJSON(&req) != nil {
		_ = c.Error(apperrors.NewBadRequestError("invalid action or expected revision"))
		return
	}
	ctx := c.Request.Context()
	principal, _ := types.PrincipalFromContext(ctx)
	actor := principal.StorageID()
	if scope, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		actor = fmt.Sprintf("api-key:%d", scope.KeyID)
	}
	if actor == "" {
		_ = c.Error(apperrors.NewForbiddenError("An identified reviewer is required"))
		return
	}
	conflictResult(c, http.StatusOK, nil, h.service.Decide(ctx, kb, c.Param("case_id"), actor, req.Action, req.Revision))
}
