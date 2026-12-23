package handler

import (
	"context"
	"net/http"
	"strings"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

type wikiBuilderService interface {
	BuildWiki(ctx context.Context, id string) (*types.WikiBuildResult, error)
}

// ImportFolders godoc
// @Summary 批量预置 Wiki 目录（支持尚未启用 Wiki 的文档知识库）
// @Description 事务合并目录树，同名同父目录复用，不删除已有目录；最多1000个节点、16层。不启用Wiki，不触发生成。
// @Tags Wiki
// @Accept json
// @Produce json
// @Param kb_id path string true "知识库ID"
// @Param request body types.WikiFolderImportRequest true "目录树"
// @Success 200 {object} types.WikiFolderImportResult
// @Failure 400 {object} apperrors.AppError
// @Failure 403 {object} apperrors.AppError
// @Security Bearer
// @Security ApiKeyAuth
// @Router /knowledgebase/{kb_id}/wiki/folders/import [post]
func (h *WikiPageHandler) ImportFolders(c *gin.Context) {
	kb, err := h.kbService.GetKnowledgeBaseByID(c.Request.Context(), c.Param("kb_id"))
	if err != nil {
		c.Error(apperrors.NewNotFoundError("knowledge base not found"))
		return
	}
	if kb.Type != "document" && kb.Type != "" {
		c.Error(apperrors.NewBadRequestError("Wiki folder import requires a document knowledge base"))
		return
	}
	var req types.WikiFolderImportRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewBadRequestError("Invalid folder tree").WithDetails(err.Error()))
		return
	}
	result, err := h.wikiService.ImportFolders(c.Request.Context(), kb.ID, kb.TenantID, req.Folders)
	if err != nil {
		if appErr, ok := apperrors.IsAppError(err); ok {
			c.Error(appErr)
		} else {
			c.Error(apperrors.NewInternalServerError("Failed to import Wiki folders"))
		}
		return
	}
	c.JSON(http.StatusOK, result)
}

// EnableWiki godoc
// @Summary 启用 Wiki 并保存内容生成要求和提取重点
// @Description 保留现有RAG、分块和模型配置。仅保存配置，不触发历史文档生成；随后调用 /knowledge-bases/{id}/wiki/build。省略 synthesis_model_id 时保留当前值，空字符串回退到知识库摘要模型。
// @Tags 知识库
// @Accept json
// @Produce json
// @Param id path string true "知识库ID"
// @Param request body types.WikiEnableRequest true "两个Prompt和可选生成模型ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} apperrors.AppError
// @Failure 403 {object} apperrors.AppError
// @Security Bearer
// @Security ApiKeyAuth
// @Router /knowledge-bases/{id}/wiki/enable [post]
func (h *KnowledgeBaseHandler) EnableWiki(c *gin.Context) {
	kb, id, _, permission, err := h.validateAndGetKnowledgeBase(c)
	if err != nil {
		c.Error(err)
		return
	}
	if permission != types.OrgRoleAdmin && permission != types.OrgRoleEditor {
		c.Error(apperrors.NewForbiddenError("No permission to enable Wiki"))
		return
	}
	var req types.WikiEnableRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewBadRequestError("Both content_instructions and extraction_instructions must be supplied").WithDetails(err.Error()))
		return
	}
	config, err := wikiEnableConfig(kb, req)
	if err != nil {
		c.Error(err)
		return
	}
	updated, err := h.service.UpdateKnowledgeBase(c.Request.Context(), id, kb.Name, kb.Description, config, nil)
	if err != nil {
		c.Error(apperrors.NewInternalServerError("Failed to enable Wiki"))
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{
		"knowledge_base_id": updated.ID, "wiki_enabled": updated.IsWikiEnabled(), "wiki_config": updated.WikiConfig, "build_started": false,
	}})
}

// BuildWiki godoc
// @Summary      为知识库历史文档触发 Wiki 构建
// @Tags         知识库
// @Produce      json
// @Param        id   path      string  true  "知识库ID"
// @Success      202  {object}  map[string]interface{}  "Wiki 构建任务已提交"
// @Failure      400  {object}  apperrors.AppError      "Wiki 未启用或模型未配置"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/wiki/build [post]
func (h *KnowledgeBaseHandler) BuildWiki(c *gin.Context) {
	ctx := c.Request.Context()
	_, id, _, permission, err := h.validateAndGetKnowledgeBase(c)
	if err != nil {
		c.Error(err)
		return
	}
	if permission != types.OrgRoleAdmin && permission != types.OrgRoleEditor {
		c.Error(apperrors.NewForbiddenError("No permission to build knowledge base Wiki"))
		return
	}
	builder, ok := h.service.(wikiBuilderService)
	if !ok {
		c.Error(apperrors.NewServiceUnavailableError("Wiki build service unavailable"))
		return
	}
	result, err := builder.BuildWiki(ctx, id)
	if err != nil {
		if appErr, ok := apperrors.IsAppError(err); ok {
			c.Error(appErr)
			return
		}
		logger.ErrorWithFields(ctx, err, map[string]interface{}{"knowledge_base_id": id})
		c.Error(apperrors.NewInternalServerError(err.Error()))
		return
	}
	c.JSON(http.StatusAccepted, gin.H{
		"success": true,
		"data":    result,
	})
}

func wikiEnableConfig(kb *types.KnowledgeBase, req types.WikiEnableRequest) (*types.KnowledgeBaseConfig, error) {
	if kb.Type != "document" && kb.Type != "" {
		return nil, apperrors.NewBadRequestError("Wiki requires a document knowledge base")
	}
	if req.ContentInstructions == nil || req.ExtractionInstructions == nil {
		return nil, apperrors.NewBadRequestError("Both Wiki prompts must be supplied")
	}
	wiki := types.WikiConfig{}
	if kb.WikiConfig != nil {
		wiki = *kb.WikiConfig
	}
	wiki.ContentInstructions = *req.ContentInstructions
	wiki.ExtractionInstructions = *req.ExtractionInstructions
	if req.SynthesisModelID != nil {
		wiki.SynthesisModelID = strings.TrimSpace(*req.SynthesisModelID)
	}
	if wiki.SynthesisModelID == "" && kb.SummaryModelID == "" {
		return nil, apperrors.NewBadRequestError("Configure synthesis_model_id or a knowledge base summary model before enabling Wiki")
	}
	if err := validateKnowledgeBasePromptInstructions(&types.KnowledgeBase{WikiConfig: &wiki}); err != nil {
		return nil, err
	}
	strategy := kb.IndexingStrategy
	strategy.WikiEnabled = true
	return &types.KnowledgeBaseConfig{
		ChunkingConfig:   kb.ChunkingConfig,
		FAQConfig:        kb.FAQConfig,
		WikiConfig:       &wiki,
		IndexingStrategy: &strategy,
	}, nil
}
