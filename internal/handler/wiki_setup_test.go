package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWikiEnableConfigPreservesRAG(t *testing.T) {
	kb := &types.KnowledgeBase{
		Type: "document", SummaryModelID: "summary",
		ChunkingConfig:   types.ChunkingConfig{ChunkSize: 777},
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true, KeywordEnabled: true, GraphEnabled: true},
		WikiConfig:       &types.WikiConfig{IngestBatchSize: 13, ContentInstructions: "old"},
	}
	content, extraction := "内容要求", "提取重点"
	req := types.WikiEnableRequest{ContentInstructions: &content, ExtractionInstructions: &extraction}
	config, err := wikiEnableConfig(kb, req)
	require.NoError(t, err)
	require.True(t, config.IndexingStrategy.WikiEnabled)
	require.True(t, config.IndexingStrategy.VectorEnabled)
	require.True(t, config.IndexingStrategy.GraphEnabled)
	require.Equal(t, kb.ChunkingConfig, config.ChunkingConfig)
	require.Equal(t, 13, config.WikiConfig.IngestBatchSize)
	require.Equal(t, content, config.WikiConfig.ContentInstructions)
	require.Equal(t, extraction, config.WikiConfig.ExtractionInstructions)
	require.False(t, kb.IsWikiEnabled())
	require.Equal(t, "old", kb.WikiConfig.ContentInstructions)
	kb.SummaryModelID = ""
	_, err = wikiEnableConfig(kb, req)
	require.ErrorContains(t, err, "model")
	kb.Type = "faq"
	_, err = wikiEnableConfig(kb, req)
	require.ErrorContains(t, err, "document")
}

type wikiSetupKBStub struct {
	interfaces.KnowledgeBaseService
	kb      *types.KnowledgeBase
	updates int
	builds  int
}

func (s *wikiSetupKBStub) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}
func (s *wikiSetupKBStub) UpdateKnowledgeBase(
	_ context.Context, id, name, description string, config *types.KnowledgeBaseConfig, _ *types.VLMConfig,
) (*types.KnowledgeBase, error) {
	s.updates++
	copy := *s.kb
	copy.IndexingStrategy = *config.IndexingStrategy
	copy.WikiConfig = config.WikiConfig
	s.kb = &copy
	return &copy, nil
}
func (s *wikiSetupKBStub) BuildWiki(_ context.Context, id string) (*types.WikiBuildResult, error) {
	s.builds++
	return &types.WikiBuildResult{
		BuildID:         "build-1",
		KnowledgeBaseID: id,
		DocumentCount:   2,
		QueuedCount:     2,
		Status:          "queued",
	}, nil
}

type wikiSetupFoldersStub struct {
	interfaces.WikiPageService
	called bool
}

func (s *wikiSetupFoldersStub) ImportFolders(_ context.Context, kbID string, tenantID uint64, nodes []types.WikiFolderTreeNode) (*types.WikiFolderImportResult, error) {
	s.called = true
	return &types.WikiFolderImportResult{CreatedCount: len(nodes)}, nil
}

func TestWikiSetupHandlersOnRAGKnowledgeBase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	kb := &wikiSetupKBStub{kb: &types.KnowledgeBase{ID: "kb", TenantID: 7, Type: "document", SummaryModelID: "summary"}}
	folders := &wikiSetupFoldersStub{}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(7)); c.Next() })
	wh := &WikiPageHandler{kbService: kb, wikiService: folders}
	kh := &KnowledgeBaseHandler{service: kb}
	r.POST("/knowledgebase/:kb_id/wiki/folders/import", wh.ImportFolders)
	r.POST("/knowledge-bases/:id/wiki/enable", kh.EnableWiki)
	r.POST("/knowledge-bases/:id/wiki/build", kh.BuildWiki)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/knowledgebase/kb/wiki/folders/import", strings.NewReader(`{"folders":[{"name":"Root"}]}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.True(t, folders.called)
	require.False(t, kb.kb.IsWikiEnabled())

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/knowledge-bases/kb/wiki/enable", strings.NewReader(`{"content_instructions":"content","extraction_instructions":"extract"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"build_started":false`)
	require.Equal(t, 1, kb.updates)
	require.True(t, kb.kb.IsWikiEnabled())

	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/knowledge-bases/kb/wiki/build", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"status":"queued"`)
	require.Equal(t, 1, kb.builds)
}
