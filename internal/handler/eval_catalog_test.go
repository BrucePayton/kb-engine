package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const evalCatalogTestPath = "/api/v1/internal/eval/catalog"

const (
	catalogSecretCredential = "catalog-secret-credential-marker"
	catalogSecretStorage    = "catalog-secret-storage-marker"
	catalogSecretParser     = "catalog-secret-parser-marker"
	catalogSecretPrincipal  = "catalog-secret-principal-marker"
	catalogSecretContent    = "catalog-secret-content-marker"
)

func openCatalogDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	return db
}

func execAll(t *testing.T, db *gorm.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		require.NoError(t, db.Exec(s).Error, s)
	}
}

func setupEvalCatalogCoreTables(t *testing.T, db *gorm.DB) {
	execAll(t, db,
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, description TEXT, status TEXT,
			credentials TEXT, storage_engine_config TEXT, parser_engine_config TEXT, api_principal_config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME);`,
		`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, name TEXT, description TEXT, type TEXT,
			is_temporary BOOLEAN NOT NULL DEFAULT 0, integration_storage_role TEXT NOT NULL DEFAULT '',
			embedding_model_id TEXT, summary_model_id TEXT, indexing_strategy TEXT, extract_config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME);`,
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, parse_status TEXT,
			integration_batch_id TEXT NOT NULL DEFAULT '', deleted_at DATETIME);`,
		`CREATE TABLE custom_agents (id TEXT, tenant_id INTEGER, name TEXT, is_builtin BOOLEAN, config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME, PRIMARY KEY (id, tenant_id));`,
	)
}

func setupEvalCatalogOptionalTables(t *testing.T, db *gorm.DB) {
	execAll(t, db,
		`CREATE TABLE wiki_pages (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			integration_batch_id TEXT NOT NULL DEFAULT '', slug TEXT, page_type TEXT, status TEXT, content TEXT,
			in_links TEXT, deleted_at DATETIME);`,
		`CREATE TABLE wiki_page_issues (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			integration_batch_id TEXT NOT NULL DEFAULT '', status TEXT, deleted_at DATETIME);`,
		`CREATE TABLE wiki_build_jobs (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, status TEXT,
			created_at DATETIME, updated_at DATETIME);`,
		`CREATE TABLE agent_prompt_library_states (tenant_id BIGINT NOT NULL, knowledge_base_id VARCHAR(36) NOT NULL,
			mode TEXT NOT NULL DEFAULT 'on_change', status TEXT NOT NULL DEFAULT 'pending', error_code TEXT NOT NULL DEFAULT '',
			artifact_id TEXT NOT NULL DEFAULT '', last_success_at TIMESTAMP, updated_at TIMESTAMP NOT NULL,
			PRIMARY KEY (tenant_id, knowledge_base_id));`,
	)
}

func setupEvalCatalogShareTables(t *testing.T, db *gorm.DB) {
	execAll(t, db,
		`CREATE TABLE organizations (id TEXT PRIMARY KEY, name TEXT, deleted_at DATETIME);`,
		`CREATE TABLE organization_tenant_members (id TEXT PRIMARY KEY, organization_id TEXT NOT NULL, tenant_id INTEGER NOT NULL, role TEXT NOT NULL DEFAULT 'viewer');`,
		`CREATE TABLE agent_shares (id TEXT PRIMARY KEY, agent_id TEXT NOT NULL, organization_id TEXT NOT NULL,
			shared_by_user_id TEXT NOT NULL DEFAULT '', source_tenant_id INTEGER NOT NULL, permission TEXT NOT NULL DEFAULT 'viewer',
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME);`,
	)
}

func seedEvalCatalog(t *testing.T, db *gorm.DB, withOptional bool) {
	execAll(t, db,
		`INSERT INTO tenants VALUES (1, 'Alpha', 'alpha space', 'active', '`+catalogSecretCredential+`', '`+catalogSecretStorage+`', '`+catalogSecretParser+`', '`+catalogSecretPrincipal+`', '2026-12-01 00:00:00', '2026-12-02 00:00:00', NULL);`,
		`INSERT INTO tenants VALUES (2, 'Beta', '', 'active', NULL, NULL, NULL, NULL, '2026-12-01 00:00:00', '2026-12-02 00:00:00', NULL);`,
		`INSERT INTO tenants VALUES (3, 'Gone', '', 'active', NULL, NULL, NULL, NULL, '2026-12-01 00:00:00', '2026-12-02 00:00:00', '2026-12-03 00:00:00');`,
		`INSERT INTO knowledge_bases VALUES ('kb-doc', 1, 'Docs', 'doc kb', 'document', 0, '', 'emb-1', 'sum-1',
			'{"vector_enabled":true,"keyword_enabled":true,"wiki_enabled":false,"graph_enabled":true}', '{"enabled":true}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-wiki', 1, 'Wiki', '', 'document', 0, '', 'emb-1', 'sum-1',
			'{"vector_enabled":true,"keyword_enabled":false,"wiki_enabled":true,"graph_enabled":true}', NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-faq', 2, 'FAQ', '', 'faq', 0, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-temp', 1, 'Temp', '', 'document', 1, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-shadow', 1, 'Shadow', '', 'document', 0, 'candidate', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-deleted', 1, 'Deleted', '', 'document', 0, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', '2026-12-03');`,
		`INSERT INTO knowledge_bases VALUES ('kb-gone-tenant', 3, 'Orphan', '', 'document', 0, '', '', '', NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledges VALUES ('d1', 1, 'kb-doc', 'completed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d2', 1, 'kb-doc', 'completed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d3', 1, 'kb-doc', 'processing', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d4', 1, 'kb-doc', 'pending', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d5', 1, 'kb-doc', 'failed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d6', 1, 'kb-doc', 'skipped', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d7', 1, 'kb-doc', 'completed', '', '2026-12-03');`,
		`INSERT INTO knowledges VALUES ('d8', 1, 'kb-doc', 'completed', 'batch-1', NULL);`,
		`INSERT INTO knowledges VALUES ('d9', 1, 'kb-temp', 'completed', '', NULL);`,
		`INSERT INTO knowledges VALUES ('d10', 2, 'kb-faq', 'finalizing', '', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-custom', 1, 'Custom', 0,
			'{"agent_mode":"smart-reasoning","agent_type":"wiki-qa","model_id":"m-1","rerank_model_id":"rr-1","temperature":0.2,"reasoning_effort":"medium","embedding_top_k":12,"vector_threshold":0.55,"keyword_threshold":0.35,"rerank_top_k":6,"rerank_threshold":0.5,"faq_priority_enabled":true,"faq_score_boost":1.2,"enable_rewrite":true,"enable_query_expansion":false,"fallback_strategy":"fixed","max_iterations":8,"web_search_enabled":false,"system_prompt":"TOP_SECRET_PROMPT_DO_NOT_LEAK","knowledge_bases":["kb-wiki"],"prompt_delivery_mode":"adaptive","prompt_refresh_status":"ready","prompt_fallback_active":true}',
			'2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-preview', 1, 'Preview', 0, '{"is_preview":true,"agent_mode":"smart-reasoning"}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-deleted', 1, 'Deleted', 0, '{"agent_mode":"smart-reasoning"}', '2026-12-01', '2026-12-02', '2026-12-03');`,
		`INSERT INTO custom_agents VALUES ('`+types.BuiltinQuickAnswerID+`', 1, 'Tuned Quick', 1, '{"agent_mode":"quick-answer","model_id":"m-override"}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-beta', 2, 'Beta Agent', 0, '{"agent_mode":"quick-answer","model_id":"m-2"}', '2026-12-01', '2026-12-02', NULL);`,
	)
	if !withOptional {
		return
	}
	execAll(t, db,
		`INSERT INTO wiki_pages VALUES ('p1', 1, 'kb-wiki', '', 'index', 'index', 'published', '`+catalogSecretContent+`', '[]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('p2', 1, 'kb-wiki', '', 'a', 'entity', 'published', 'x', '["index"]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('p3', 1, 'kb-wiki', '', 'b', 'entity', 'published', 'x', '[]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('p4', 1, 'kb-wiki', '', 'c', 'entity', 'draft', 'x', NULL, NULL);`,
		`INSERT INTO wiki_pages VALUES ('p5', 1, 'kb-wiki', '', 'd', 'entity', 'archived', 'x', '[]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('p6', 1, 'kb-wiki', '', 'e', 'entity', 'published', 'x', '[]', '2026-12-03');`,
		`INSERT INTO wiki_pages VALUES ('p7', 1, 'kb-wiki', 'batch-1', 'f', 'entity', 'published', 'x', '[]', NULL);`,
		`INSERT INTO wiki_page_issues VALUES ('i1', 1, 'kb-wiki', '', 'pending', NULL);`,
		`INSERT INTO wiki_page_issues VALUES ('i2', 1, 'kb-wiki', '', 'pending', NULL);`,
		`INSERT INTO wiki_page_issues VALUES ('i3', 1, 'kb-wiki', '', 'resolved', NULL);`,
		`INSERT INTO wiki_page_issues VALUES ('i4', 1, 'kb-wiki', '', 'pending', '2026-12-03');`,
		`INSERT INTO wiki_build_jobs VALUES ('j1', 1, 'kb-wiki', 'completed', '2026-12-01 00:00:00', '2026-12-01');`,
		`INSERT INTO wiki_build_jobs VALUES ('j2', 1, 'kb-wiki', 'running', '2026-12-05 00:00:00', '2026-12-05');`,
		`INSERT INTO agent_prompt_library_states (tenant_id, knowledge_base_id, mode, status, error_code, artifact_id, last_success_at, updated_at)
			VALUES (1, 'kb-doc', 'daily', 'ready', '', 'artifact-1', '2026-12-04 10:00:00', '2026-12-04 10:00:00');`,
		`INSERT INTO agent_prompt_library_states (tenant_id, knowledge_base_id, mode, status, error_code, artifact_id, updated_at)
			VALUES (1, 'kb-wiki', 'on_change', 'failed', 'MODEL_UNAVAILABLE', '', '2026-12-04 10:00:00');`,
	)
}

func requestEvalCatalog(t *testing.T, db *gorm.DB, token, authorization, query string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	if h := NewEvalContextHandlerFromEnv(db); h.Enabled() {
		router.GET(evalCatalogTestPath, h.GetCatalog)
	}
	req := httptest.NewRequest(http.MethodGet, evalCatalogTestPath+query, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	return resp
}

func decodeCatalog(t *testing.T, resp *httptest.ResponseRecorder) EvalCatalogResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out EvalCatalogResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	return out
}

func TestEvalCatalog_Auth(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	bearer := "Bearer " + evalContextTestToken

	require.Equal(t, http.StatusNotFound, requestEvalCatalog(t, db, "", bearer, "").Code)
	require.Equal(t, http.StatusNotFound, requestEvalCatalog(t, db, "short-token", "Bearer short-token", "").Code)
	t.Setenv("EVAL_INTERNAL_TOKEN", "short-token")
	direct := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(direct)
	ctx.Request = httptest.NewRequest(http.MethodGet, evalCatalogTestPath, nil)
	NewEvalContextHandlerFromEnv(db).GetCatalog(ctx)
	require.Equal(t, http.StatusNotFound, ctx.Writer.Status())

	for name, auth := range map[string]string{
		"missing":       "",
		"no bearer":     evalContextTestToken,
		"wrong":         "Bearer " + strings.Repeat("x", len(evalContextTestToken)),
		"short request": "Bearer synthetic",
	} {
		resp := requestEvalCatalog(t, db, evalContextTestToken, auth, "")
		require.Equal(t, http.StatusUnauthorized, resp.Code, name)
		require.Contains(t, resp.Body.String(), "UNAUTHORIZED", name)
	}
	require.Equal(t, http.StatusBadRequest, requestEvalCatalog(t, db, evalContextTestToken, bearer, "?tenant_id=abc").Code)
	require.Equal(t, http.StatusOK, requestEvalCatalog(t, db, evalContextTestToken, bearer, "").Code)
}

func TestEvalCatalog_FullCatalog(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	setupEvalCatalogOptionalTables(t, db)
	seedEvalCatalog(t, db, true)

	resp := requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "")
	body := resp.Body.String()
	for _, secret := range []string{catalogSecretCredential, catalogSecretStorage, catalogSecretParser, catalogSecretPrincipal, catalogSecretContent} {
		require.NotContains(t, body, secret)
	}
	for _, column := range []string{"credentials", "storage_engine_config", "parser_engine_config", "api_principal_config", `"content"`} {
		require.NotContains(t, body, column)
	}
	out := decodeCatalog(t, resp)
	require.Equal(t, "1.0", out.ContractVersion)
	require.False(t, out.GeneratedAt.IsZero())

	require.Len(t, out.Tenants, 2)
	require.Equal(t, EvalCatalogTenant{TenantID: "1", Name: "Alpha", Description: "alpha space", Status: "active", UpdatedAt: out.Tenants[0].UpdatedAt}, out.Tenants[0])
	require.Equal(t, "2", out.Tenants[1].TenantID)

	kbs := map[string]EvalCatalogKnowledgeBase{}
	for _, kb := range out.KnowledgeBases {
		kbs[kb.KBID] = kb
	}
	require.Len(t, kbs, 3)
	require.Contains(t, kbs, "kb-doc")
	require.Contains(t, kbs, "kb-wiki")
	require.Contains(t, kbs, "kb-faq")

	doc := kbs["kb-doc"]
	require.Equal(t, "Alpha", doc.TenantName)
	require.Equal(t, "document", doc.Type)
	require.Equal(t, types.KBCapabilities{Vector: true, Keyword: true, Graph: true}, doc.Capabilities)
	require.Equal(t, "emb-1", doc.EmbeddingModelID)
	require.Equal(t, "sum-1", doc.SummaryModelID)
	require.Equal(t, int64(6), doc.DocTotal)
	require.Equal(t, int64(2), doc.DocCompleted)
	require.Equal(t, int64(2), doc.DocProcessing)
	require.Equal(t, int64(1), doc.DocFailed)
	require.False(t, doc.Wiki.Enabled)
	require.Equal(t, EvalCatalogWiki{}, doc.Wiki)
	require.Equal(t, "ready", doc.PromptStrategy.Status)
	require.Equal(t, "daily", doc.PromptStrategy.Mode)
	require.True(t, doc.PromptStrategy.HasReadyArtifact)
	require.NotNil(t, doc.PromptStrategy.LastSuccessAt)

	wiki := kbs["kb-wiki"]
	require.Equal(t, types.KBCapabilities{Vector: true, Wiki: true}, wiki.Capabilities)
	require.Equal(t, EvalCatalogWiki{Enabled: true, PublishedPages: 3, OrphanPages: 2, PendingIssues: 2, LatestBuildStatus: "running"}, wiki.Wiki)
	require.Equal(t, EvalCatalogPromptStrategy{Status: "failed", Mode: "on_change", ErrorCode: "MODEL_UNAVAILABLE"}, wiki.PromptStrategy)

	faq := kbs["kb-faq"]
	require.Equal(t, "Beta", faq.TenantName)
	require.Equal(t, "faq", faq.Type)
	require.Equal(t, types.KBCapabilities{FAQ: true, Vector: true, Keyword: true}, faq.Capabilities)
	require.Equal(t, int64(1), faq.DocTotal)
	require.Equal(t, int64(1), faq.DocProcessing)

	agents := map[string]EvalCatalogAgent{}
	for _, a := range out.Agents {
		require.NotNil(t, a.KnowledgeBaseIDs)
		agents[a.TenantID+"/"+a.AgentID] = a
	}
	require.NotContains(t, agents, "1/agent-preview")
	require.NotContains(t, agents, "1/agent-deleted")
	require.NotContains(t, body, "TOP_SECRET_PROMPT_DO_NOT_LEAK")
	custom := agents["1/agent-custom"]
	require.Equal(t, EvalCatalogAgent{
		AgentID: "agent-custom", TenantID: "1", SourceTenantID: "1", Name: "Custom",
		IsBuiltin: false, IsShared: false,
		AgentMode: "smart-reasoning", AgentType: "wiki-qa",
		ModelID: "m-1", KBSelectionMode: "selected", KnowledgeBaseIDs: []string{"kb-wiki"},
		PromptDeliveryMode:   "adaptive",
		PromptRefreshStatus:  "ready",
		PromptFallbackActive: true,
		RuntimeConfig: EvalCatalogAgentRuntimeConfig{
			RerankModelID: "rr-1", Temperature: 0.2, ReasoningEffort: "medium",
			EmbeddingTopK: 12, VectorThreshold: 0.55, KeywordThreshold: 0.35,
			RerankTopK: 6, RerankThreshold: 0.5, FAQPriorityEnabled: true, FAQScoreBoost: 1.2,
			EnableRewrite: true, EnableQueryExpansion: false, FallbackStrategy: "fixed",
			MaxIterations: 8, WebSearchEnabled: false,
		},
	}, custom)
	require.Equal(t, "m-2", agents["2/agent-beta"].ModelID)
	require.Equal(t, types.AgentTypeCustom, agents["2/agent-beta"].AgentType)
	require.Equal(t, "none", agents["2/agent-beta"].KBSelectionMode)
	require.Empty(t, agents["2/agent-beta"].KnowledgeBaseIDs)
	require.Equal(t, "2", agents["2/agent-beta"].SourceTenantID)
	require.False(t, agents["2/agent-beta"].IsShared)

	override, ok := agents["1/"+types.BuiltinQuickAnswerID]
	require.True(t, ok)
	require.True(t, override.IsBuiltin)
	require.False(t, override.IsShared)
	require.Equal(t, "all", override.KBSelectionMode)
	require.Equal(t, "Tuned Quick", override.Name)
	require.Equal(t, "m-override", override.ModelID)
	if types.GetBuiltinAgent(types.BuiltinSmartReasoningID, 2) != nil {
		builtin, ok := agents["2/"+types.BuiltinSmartReasoningID]
		require.True(t, ok)
		require.True(t, builtin.IsBuiltin)
		require.Equal(t, "all", builtin.KBSelectionMode)
	}
}

func TestEvalCatalog_PureKBEngineSchemaWithoutOptionalColumnsAndTables(t *testing.T) {
	db := openCatalogDB(t)
	execAll(t, db,
		`CREATE TABLE tenants (id INTEGER PRIMARY KEY, name TEXT, description TEXT, status TEXT,
			credentials TEXT, storage_engine_config TEXT, parser_engine_config TEXT, api_principal_config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME);`,
		// Pure kb-engine schema: NO integration_storage_role column!
		`CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, name TEXT, description TEXT, type TEXT,
			is_temporary BOOLEAN NOT NULL DEFAULT 0, embedding_model_id TEXT, summary_model_id TEXT,
			indexing_strategy TEXT, extract_config TEXT, chunking_config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME);`,
		// Pure kb-engine schema: NO integration_batch_id column!
		`CREATE TABLE knowledges (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, parse_status TEXT, deleted_at DATETIME);`,
		`CREATE TABLE custom_agents (id TEXT, tenant_id INTEGER, name TEXT, is_builtin BOOLEAN, config TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME, PRIMARY KEY (id, tenant_id));`,
		`CREATE TABLE wiki_pages (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			slug TEXT, page_type TEXT, status TEXT, content TEXT, in_links TEXT, deleted_at DATETIME);`,
		`CREATE TABLE wiki_page_issues (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT,
			status TEXT, deleted_at DATETIME);`,
		`INSERT INTO tenants VALUES (10, 'KBEngineProd', 'prod space', 'active', 'secret', NULL, NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledge_bases VALUES ('kb-prod', 10, '生产规范库', 'desc', 'document', 0, 'emb-prod', 'sum-prod',
			'{"vector_enabled":true,"keyword_enabled":true,"wiki_enabled":true}', '{"enabled":true}',
			'{"chunk_size":512,"chunk_overlap":64,"enable_parent_child":true}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO knowledges VALUES ('k1', 10, 'kb-prod', 'completed', NULL);`,
		`INSERT INTO wiki_pages VALUES ('wp1', 10, 'kb-prod', 'index', 'index', 'published', 'idx', '[]', NULL);`,
		`INSERT INTO wiki_pages VALUES ('wp2', 10, 'kb-prod', 'page-a', 'concept', 'published', 'body', '["index"]', NULL);`,
		`INSERT INTO wiki_page_issues VALUES ('wi1', 10, 'kb-prod', 'pending', NULL);`,
		`INSERT INTO custom_agents VALUES ('ag-prod', 10, '生产智能体', 0, '{"agent_mode":"smart-reasoning","model_id":"m-prod","kb_selection_mode":"selected","knowledge_bases":["kb-prod"]}', '2026-12-01', '2026-12-02', NULL);`,
	)

	out := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=10"))
	require.Len(t, out.Tenants, 1)
	require.Len(t, out.KnowledgeBases, 1)
	kb := out.KnowledgeBases[0]
	require.Equal(t, "kb-prod", kb.KBID)
	require.Equal(t, 512, kb.ChunkingConfig.ChunkSize)
	require.Equal(t, 64, kb.ChunkingConfig.ChunkOverlap)
	require.True(t, kb.ChunkingConfig.EnableParentChild)
	require.Equal(t, int64(1), kb.DocCompleted)
	require.Equal(t, EvalCatalogWiki{Enabled: true, PublishedPages: 2, OrphanPages: 0, PendingIssues: 1}, kb.Wiki)
	require.Equal(t, EvalCatalogPromptStrategy{}, kb.PromptStrategy)
}

func TestEvalCatalog_KBSelectionModesAndStaleKBs(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	seedEvalCatalog(t, db, false)
	execAll(t, db,
		`INSERT INTO custom_agents VALUES ('agent-all-stale', 1, 'All KB Custom', 0,
			'{"agent_mode":"smart-reasoning","kb_selection_mode":"all","knowledge_bases":["kb-doc"]}',
			'2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-none-stale', 1, 'Pure Chat Custom', 0,
			'{"agent_mode":"quick-answer","kb_selection_mode":"none","knowledge_bases":["kb-doc"]}',
			'2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-selected-dedup', 1, 'Selected Dedup', 0,
			'{"agent_mode":"smart-reasoning","kb_selection_mode":"selected","knowledge_bases":["kb-doc"," ","kb-doc","kb-wiki"]}',
			'2026-12-01', '2026-12-02', NULL);`,
	)

	out := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=1"))
	byID := map[string]EvalCatalogAgent{}
	for _, a := range out.Agents {
		byID[a.AgentID] = a
	}

	allAgent := byID["agent-all-stale"]
	require.Equal(t, "all", allAgent.KBSelectionMode)
	require.Empty(t, allAgent.KnowledgeBaseIDs)

	noneAgent := byID["agent-none-stale"]
	require.Equal(t, "none", noneAgent.KBSelectionMode)
	require.Empty(t, noneAgent.KnowledgeBaseIDs)

	selAgent := byID["agent-selected-dedup"]
	require.Equal(t, "selected", selAgent.KBSelectionMode)
	require.Equal(t, []string{"kb-doc", "kb-wiki"}, selAgent.KnowledgeBaseIDs)
}

func TestEvalCatalog_SharedCustomAgents(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	setupEvalCatalogShareTables(t, db)
	seedEvalCatalog(t, db, false)
	execAll(t, db,
		`INSERT INTO tenants VALUES (4, 'Gamma', '', 'active', NULL, NULL, NULL, NULL, '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-gamma-left', 4, 'Gamma Left Org', 0, '{"agent_mode":"smart-reasoning","kb_selection_mode":"all"}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-gone-tenant', 3, 'Gone Tenant Agent', 0, '{"agent_mode":"smart-reasoning","kb_selection_mode":"all"}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO organizations VALUES ('org-live-1', 'Live Org 1', NULL);`,
		`INSERT INTO organizations VALUES ('org-live-2', 'Live Org 2', NULL);`,
		`INSERT INTO organizations VALUES ('org-deleted', 'Deleted Org', '2026-12-03');`,
		`INSERT INTO organization_tenant_members VALUES ('m1', 'org-live-1', 1, 'admin');`,
		`INSERT INTO organization_tenant_members VALUES ('m2', 'org-live-1', 2, 'viewer');`,
		`INSERT INTO organization_tenant_members VALUES ('m3', 'org-live-2', 1, 'editor');`,
		`INSERT INTO organization_tenant_members VALUES ('m4', 'org-live-2', 2, 'viewer');`,
		`INSERT INTO organization_tenant_members VALUES ('m5', 'org-deleted', 1, 'admin');`,
		`INSERT INTO organization_tenant_members VALUES ('m6', 'org-deleted', 2, 'viewer');`,
		`INSERT INTO organization_tenant_members VALUES ('m7', 'org-live-1', 3, 'editor');`,
		`INSERT INTO agent_shares VALUES ('s1', 'agent-custom', 'org-live-1', 'u1', 1, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
		`INSERT INTO agent_shares VALUES ('s2', 'agent-custom', 'org-live-2', 'u1', 1, 'viewer', '2026-12-02', '2026-12-02', NULL);`,
		`INSERT INTO agent_shares VALUES ('s3', 'agent-preview', 'org-live-1', 'u1', 1, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
		`INSERT INTO agent_shares VALUES ('s4', '`+types.BuiltinQuickAnswerID+`', 'org-live-1', 'u1', 1, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
		`INSERT INTO agent_shares VALUES ('s5', 'agent-beta', 'org-live-1', 'u2', 2, 'viewer', '2026-12-01', '2026-12-01', '2026-12-03');`,
		`INSERT INTO agent_shares VALUES ('s6', 'agent-gamma-left', 'org-live-1', 'u4', 4, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
		`INSERT INTO agent_shares VALUES ('s7', 'agent-gone-tenant', 'org-live-1', 'u3', 3, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
		`INSERT INTO custom_agents VALUES ('agent-only-deleted-org', 1, 'Only Deleted Org', 0, '{"agent_mode":"quick-answer"}', '2026-12-01', '2026-12-02', NULL);`,
		`INSERT INTO agent_shares VALUES ('s8', 'agent-only-deleted-org', 'org-deleted', 'u1', 1, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
	)

	resp := requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=2")
	require.NotContains(t, resp.Body.String(), "TOP_SECRET_PROMPT_DO_NOT_LEAK")
	out := decodeCatalog(t, resp)

	countByID := map[string]int{}
	byID := map[string]EvalCatalogAgent{}
	for _, a := range out.Agents {
		require.Equal(t, "2", a.TenantID)
		countByID[a.AgentID]++
		byID[a.AgentID] = a
	}

	require.Equal(t, 1, countByID["agent-custom"])
	shared := byID["agent-custom"]
	require.True(t, shared.IsShared)
	require.False(t, shared.IsBuiltin)
	require.Equal(t, "2", shared.TenantID)
	require.Equal(t, "1", shared.SourceTenantID)
	require.Equal(t, "Custom", shared.Name)
	require.Equal(t, "selected", shared.KBSelectionMode)
	require.Equal(t, []string{"kb-wiki"}, shared.KnowledgeBaseIDs)

	require.Contains(t, byID, "agent-beta")
	require.False(t, byID["agent-beta"].IsShared)
	require.Equal(t, "2", byID["agent-beta"].SourceTenantID)

	for _, excluded := range []string{"agent-preview", "agent-gamma-left", "agent-gone-tenant", "agent-only-deleted-org"} {
		require.NotContains(t, byID, excluded)
	}
}

func TestEvalCatalog_TenantFilter(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	setupEvalCatalogOptionalTables(t, db)
	seedEvalCatalog(t, db, true)

	out := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=2"))
	require.Len(t, out.Tenants, 1)
	require.Equal(t, "2", out.Tenants[0].TenantID)
	require.Len(t, out.KnowledgeBases, 1)
	require.Equal(t, "kb-faq", out.KnowledgeBases[0].KBID)
	for _, a := range out.Agents {
		require.Equal(t, "2", a.TenantID)
	}

	gone := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=3"))
	require.Empty(t, gone.Tenants)
	require.Empty(t, gone.KnowledgeBases)
	require.Empty(t, gone.Agents)
	require.Contains(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "?tenant_id=3").Body.String(), `"knowledge_bases":[]`)
}

func TestEvalCatalog_DegradesWithoutOptionalTables(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	seedEvalCatalog(t, db, false)

	out := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, ""))
	require.Len(t, out.KnowledgeBases, 3)
	for _, kb := range out.KnowledgeBases {
		require.Zero(t, kb.Wiki.PublishedPages)
		require.Zero(t, kb.Wiki.OrphanPages)
		require.Zero(t, kb.Wiki.PendingIssues)
		require.Empty(t, kb.Wiki.LatestBuildStatus)
		require.Equal(t, EvalCatalogPromptStrategy{}, kb.PromptStrategy)
	}
}

func TestEvalCatalogReadsMetadataOnly(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	setupEvalCatalogOptionalTables(t, db)
	setupEvalCatalogShareTables(t, db)
	seedEvalCatalog(t, db, true)
	execAll(t, db,
		`CREATE TABLE chunks (id TEXT PRIMARY KEY, knowledge_base_id TEXT, content TEXT)`,
		`INSERT INTO chunks VALUES ('c1', 'kb-doc', 'private chunk text')`,
		`INSERT INTO organizations VALUES ('org-1', 'Org 1', NULL);`,
		`INSERT INTO organization_tenant_members VALUES ('m1', 'org-1', 1, 'admin');`,
		`INSERT INTO organization_tenant_members VALUES ('m2', 'org-1', 2, 'viewer');`,
		`INSERT INTO agent_shares VALUES ('s1', 'agent-custom', 'org-1', 'u1', 1, 'viewer', '2026-12-01', '2026-12-01', NULL);`,
	)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	conn, err := sqlDB.Conn(t.Context())
	require.NoError(t, err)
	require.NoError(t, conn.Raw(func(driverConn any) error {
		driverConn.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, table, column, _ string) int {
			if op == sqlite3.SQLITE_READ {
				switch table + "." + column {
				case "tenants.credentials", "tenants.storage_engine_config", "tenants.parser_engine_config", "tenants.api_principal_config", "chunks.content", "wiki_pages.content":
					return sqlite3.SQLITE_DENY
				}
			}
			return sqlite3.SQLITE_OK
		})
		return nil
	}))
	require.NoError(t, conn.Close())
	out := decodeCatalog(t, requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, ""))
	require.Len(t, out.KnowledgeBases, 3)
}

func TestEvalCatalogDeadlineIncludesConnectionWait(t *testing.T) {
	db := openCatalogDB(t)
	pool, err := db.DB()
	require.NoError(t, err)
	held, err := pool.Conn(t.Context())
	require.NoError(t, err)
	defer held.Close()
	start := time.Now()
	response := requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "")
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.Contains(t, response.Body.String(), "DB_TIMEOUT")
	require.InDelta(t, 3, time.Since(start).Seconds(), 1)
}

func TestEvalCatalog_ChunkingConfig(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	seedEvalCatalog(t, db, false)
	execAll(t, db,
		`ALTER TABLE knowledge_bases ADD COLUMN chunking_config TEXT`,
		`UPDATE knowledge_bases SET chunking_config='{"chunk_size":768,"chunk_overlap":96,"strategy":"heading","enable_parent_child":true,"parent_chunk_size":2048}' WHERE id='kb-doc'`,
		`UPDATE knowledge_bases SET chunking_config='{}' WHERE id='kb-faq'`,
	)
	resp := requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out struct {
		KBs []struct {
			ID     string          `json:"kb_id"`
			Config json.RawMessage `json:"chunking_config"`
		} `json:"knowledge_bases"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	configs := map[string]json.RawMessage{}
	for _, kb := range out.KBs {
		configs[kb.ID] = kb.Config
	}
	require.JSONEq(t, `{"chunk_size":768,"chunk_overlap":96,"strategy":"heading","enable_parent_child":true}`, string(configs["kb-doc"]))
	for _, id := range []string{"kb-faq", "kb-wiki"} {
		require.JSONEq(t, `{"chunk_size":0,"chunk_overlap":0,"enable_parent_child":false}`, string(configs[id]), id)
	}
}

func TestEvalCatalog_LangfusePromptVersions(t *testing.T) {
	db := openCatalogDB(t)
	setupEvalCatalogCoreTables(t, db)
	setupEvalCatalogOptionalTables(t, db)
	seedEvalCatalog(t, db, true)
	execAll(t, db,
		`ALTER TABLE agent_prompt_library_states ADD COLUMN langfuse_strategy_version INTEGER NOT NULL DEFAULT 0`,
		`UPDATE agent_prompt_library_states SET langfuse_strategy_version=17 WHERE knowledge_base_id='kb-wiki'`,
		`INSERT INTO agent_prompt_library_states (tenant_id, knowledge_base_id, updated_at) VALUES (2, 'kb-faq', '2026-12-05')`,
		`CREATE TABLE agent_prompt_refreshes (tenant_id INTEGER, agent_id TEXT, langfuse_business_version INTEGER, langfuse_enhanced_version INTEGER)`,
		`INSERT INTO agent_prompt_refreshes VALUES (1, 'agent-custom', 4, 9), (2, 'agent-custom', 77, 88)`,
	)

	resp := requestEvalCatalog(t, db, evalContextTestToken, "Bearer "+evalContextTestToken, "")
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var out struct {
		KBs []struct {
			ID       string         `json:"kb_id"`
			Strategy map[string]any `json:"prompt_strategy"`
		} `json:"knowledge_bases"`
		Agents []map[string]any `json:"agents"`
	}
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
	strategies := map[string]map[string]any{}
	for _, kb := range out.KBs {
		require.NotNil(t, kb.Strategy)
		strategies[kb.ID] = kb.Strategy
	}
	require.Len(t, strategies, 3)
	versionOnly := strategies["kb-wiki"]
	require.Equal(t, false, versionOnly["has_ready_artifact"])
	require.Equal(t, "weknora/t1/kb/kb-wiki/strategy", versionOnly["langfuse_prompt_name"])
	require.Equal(t, float64(17), versionOnly["langfuse_version"])

	artifactOnly := strategies["kb-doc"]
	require.Equal(t, true, artifactOnly["has_ready_artifact"])
	require.Equal(t, "weknora/t1/kb/kb-doc/strategy", artifactOnly["langfuse_prompt_name"])
	require.NotContains(t, artifactOnly, "langfuse_version")
	require.Contains(t, strategies, "kb-faq")
	require.NotContains(t, strategies["kb-faq"], "langfuse_prompt_name")
	require.NotContains(t, strategies["kb-faq"], "langfuse_version")

	var custom map[string]any
	for _, a := range out.Agents {
		if a["agent_id"] == "agent-custom" {
			custom = a
		}
	}
	require.Equal(t, "weknora/t1/agent/agent-custom/business", custom["langfuse_business_prompt_name"])
	require.Equal(t, float64(4), custom["langfuse_business_version"])
	require.Equal(t, "weknora/t1/agent/agent-custom/enhanced", custom["langfuse_enhanced_prompt_name"])
	require.Equal(t, float64(9), custom["langfuse_enhanced_version"])
}
