package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Catalog contract v1.0.
// GET /api/v1/internal/eval/catalog returns lightweight tenant / knowledge
// base / agent metadata so kb-engine-eval can offer a tenant ▸ KB ▸ agent
// picker. Projection is restricted to metadata columns and grouped counts:
// chunk / wiki page content and tenant encrypted config columns
// (credentials, storage_engine_config, parser_engine_config,
// api_principal_config) are never selected.

const previewAgentNamePrefix = "临时预览_"

// EvalCatalogTenant is one tenant (workspace) entry.
type EvalCatalogTenant struct {
	TenantID    string    `json:"tenant_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// EvalCatalogWiki summarizes wiki health for a knowledge base.
type EvalCatalogWiki struct {
	Enabled           bool   `json:"enabled"`
	PublishedPages    int64  `json:"published_pages"`
	OrphanPages       int64  `json:"orphan_pages"`
	PendingIssues     int64  `json:"pending_issues"`
	LatestBuildStatus string `json:"latest_build_status"`
}

// EvalCatalogPromptStrategy summarizes the KB prompt-library state.
type EvalCatalogPromptStrategy struct {
	Status             string     `json:"status"`
	Mode               string     `json:"mode"`
	ErrorCode          string     `json:"error_code"`
	HasReadyArtifact   bool       `json:"has_ready_artifact"`
	LastSuccessAt      *time.Time `json:"last_success_at"`
	LangfusePromptName string     `json:"langfuse_prompt_name,omitempty"`
	LangfuseVersion    int        `json:"langfuse_version,omitempty"`
}

// EvalCatalogChunkingSummary exposes static non-sensitive chunking parameters.
type EvalCatalogChunkingSummary struct {
	ChunkSize         int    `json:"chunk_size"`
	ChunkOverlap      int    `json:"chunk_overlap"`
	Strategy          string `json:"strategy,omitempty"`
	EnableParentChild bool   `json:"enable_parent_child"`
}

// EvalCatalogKnowledgeBase is one live knowledge base entry.
type EvalCatalogKnowledgeBase struct {
	KBID             string                     `json:"kb_id"`
	TenantID         string                     `json:"tenant_id"`
	TenantName       string                     `json:"tenant_name"`
	Name             string                     `json:"name"`
	Description      string                     `json:"description"`
	Type             string                     `json:"type"`
	Capabilities     types.KBCapabilities       `json:"capabilities"`
	EmbeddingModelID string                     `json:"embedding_model_id"`
	SummaryModelID   string                     `json:"summary_model_id"`
	ChunkingConfig   EvalCatalogChunkingSummary `json:"chunking_config"`
	DocTotal         int64                      `json:"doc_total"`
	DocCompleted     int64                      `json:"doc_completed"`
	DocProcessing    int64                      `json:"doc_processing"`
	DocFailed        int64                      `json:"doc_failed"`
	Wiki             EvalCatalogWiki            `json:"wiki"`
	PromptStrategy   EvalCatalogPromptStrategy  `json:"prompt_strategy"`
	UpdatedAt        time.Time                  `json:"updated_at"`
}

// EvalCatalogAgentRuntimeConfig exposes non-sensitive retrieval, rerank, and
// generation parameters so kb-engine-eval can align offline regression runs
// with the live agent and compare L1-L4 quality across baseline configs.
type EvalCatalogAgentRuntimeConfig struct {
	RerankModelID        string  `json:"rerank_model_id,omitempty"`
	Temperature          float64 `json:"temperature"`
	ReasoningEffort      string  `json:"reasoning_effort,omitempty"`
	Thinking             *bool   `json:"thinking,omitempty"`
	EmbeddingTopK        int     `json:"embedding_top_k"`
	VectorThreshold      float64 `json:"vector_threshold"`
	KeywordThreshold     float64 `json:"keyword_threshold"`
	RerankTopK           int     `json:"rerank_top_k"`
	RerankThreshold      float64 `json:"rerank_threshold"`
	FAQPriorityEnabled   bool    `json:"faq_priority_enabled"`
	FAQScoreBoost        float64 `json:"faq_score_boost,omitempty"`
	EnableRewrite        bool    `json:"enable_rewrite"`
	EnableQueryExpansion bool    `json:"enable_query_expansion"`
	FallbackStrategy     string  `json:"fallback_strategy,omitempty"`
	MaxIterations        int     `json:"max_iterations,omitempty"`
	WebSearchEnabled     bool    `json:"web_search_enabled"`
}

// EvalCatalogAgent is one (non-preview) agent entry.
type EvalCatalogAgent struct {
	AgentID                    string                        `json:"agent_id"`
	TenantID                   string                        `json:"tenant_id"`
	SourceTenantID             string                        `json:"source_tenant_id"`
	Name                       string                        `json:"name"`
	IsBuiltin                  bool                          `json:"is_builtin"`
	IsShared                   bool                          `json:"is_shared"`
	AgentMode                  string                        `json:"agent_mode"`
	AgentType                  string                        `json:"agent_type"`
	ModelID                    string                        `json:"model_id"`
	KBSelectionMode            string                        `json:"kb_selection_mode"`
	KnowledgeBaseIDs           []string                      `json:"knowledge_base_ids"`
	PromptDeliveryMode         string                        `json:"prompt_delivery_mode"`
	PromptRefreshStatus        string                        `json:"prompt_refresh_status"`
	PromptFallbackActive       bool                          `json:"prompt_fallback_active"`
	LangfuseBusinessPromptName string                        `json:"langfuse_business_prompt_name,omitempty"`
	LangfuseBusinessVersion    int                           `json:"langfuse_business_version,omitempty"`
	LangfuseEnhancedPromptName string                        `json:"langfuse_enhanced_prompt_name,omitempty"`
	LangfuseEnhancedVersion    int                           `json:"langfuse_enhanced_version,omitempty"`
	RuntimeConfig              EvalCatalogAgentRuntimeConfig `json:"runtime_config"`
}

// EvalCatalogResponse is the full catalog payload.
type EvalCatalogResponse struct {
	ContractVersion string                     `json:"contract_version"`
	GeneratedAt     time.Time                  `json:"generated_at"`
	Tenants         []EvalCatalogTenant        `json:"tenants"`
	KnowledgeBases  []EvalCatalogKnowledgeBase `json:"knowledge_bases"`
	Agents          []EvalCatalogAgent         `json:"agents"`
}

type evalCatalogTenantRow struct {
	ID          uint64
	Name        string
	Description string
	Status      string
	UpdatedAt   time.Time
}

type evalCatalogKBRow struct {
	ID               string
	TenantID         uint64
	Name             string
	Description      string
	Type             string
	EmbeddingModelID string
	SummaryModelID   string
	IndexingStrategy []byte
	ChunkingConfig   []byte
	ExtractConfig    []byte
	UpdatedAt        time.Time
}

type evalCatalogCountRow struct {
	KnowledgeBaseID string
	ParseStatus     string
	Cnt             int64
}

type evalCatalogBuildRow struct {
	KnowledgeBaseID string
	Status          string
}

type evalCatalogPromptRow struct {
	TenantID                uint64
	KnowledgeBaseID         string
	Mode                    string
	Status                  string
	ErrorCode               string
	ArtifactID              string
	LastSuccessAt           *time.Time
	LangfuseStrategyVersion int
}

type evalCatalogAgentRow struct {
	ID        string
	TenantID  uint64
	Name      string
	IsBuiltin bool
	Config    []byte
}

type evalCatalogSharedAgentRow struct {
	ReceiverTenantID uint64
	SourceTenantID   uint64
	ID               string
	Name             string
	IsBuiltin        bool
	Config           []byte
}

// evalAgentConfigOverlay reads optional prompt-adaptive / preview fields from
// custom_agents.config JSON without requiring columns or struct fields that
// only exist in certain WeKnora distributions.
type evalAgentConfigOverlay struct {
	IsPreview            bool   `json:"is_preview"`
	PromptDeliveryMode   string `json:"prompt_delivery_mode"`
	PromptRefreshStatus  string `json:"prompt_refresh_status"`
	PromptFallbackActive bool   `json:"prompt_fallback_active"`
}

// GetCatalog handles GET /api/v1/internal/eval/catalog.
func (h *EvalContextHandler) GetCatalog(c *gin.Context) {
	if !h.Enabled() {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("X-Eval-Contract-Version", evalContractVersion)
	if !h.authenticate(c) {
		h.writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid or missing EVAL_INTERNAL_TOKEN")
		return
	}
	if reqVer := strings.TrimSpace(c.GetHeader("X-Eval-Contract-Version")); reqVer != "" {
		if strings.SplitN(reqVer, ".", 2)[0] != "1" {
			h.writeError(c, http.StatusBadRequest, "UNSUPPORTED_CONTRACT_VERSION",
				"Only contract major version 1.x is supported")
			return
		}
	}
	var tenantFilter uint64
	if raw := strings.TrimSpace(c.Query("tenant_id")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || v == 0 {
			h.writeError(c, http.StatusBadRequest, "INVALID_TENANT_ID", "tenant_id must be a positive integer")
			return
		}
		tenantFilter = v
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), evalReadTimeout)
	defer cancel()

	var payload *EvalCatalogResponse
	run := func(tx *gorm.DB) error {
		var err error
		payload, err = buildEvalCatalog(tx, tenantFilter)
		return err
	}
	var dbErr error
	if h.db.Dialector.Name() == "postgres" {
		dbErr = h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL statement_timeout = '3000ms'").Error; err != nil {
				return err
			}
			return run(tx)
		}, &sql.TxOptions{ReadOnly: true})
	} else {
		dbErr = run(h.db.WithContext(ctx))
	}
	if dbErr == nil {
		dbErr = ctx.Err()
	}
	if dbErr != nil {
		code := "INTERNAL_DB_ERROR"
		if errors.Is(dbErr, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "DB_TIMEOUT"
		}
		h.writeError(c, http.StatusInternalServerError, code, dbErr.Error())
		return
	}
	c.JSON(http.StatusOK, payload)
}

func evalTenantScope(q *gorm.DB, tenantFilter uint64) *gorm.DB {
	if tenantFilter != 0 {
		return q.Where("tenant_id = ?", tenantFilter)
	}
	return q
}

type evalCatalogMetadataKey struct {
	pool   gorm.ConnPool
	table  string
	column string
}

var evalCatalogMetadataCache sync.Map // evalCatalogMetadataKey -> bool

func evalCatalogMetadataProbe(tx *gorm.DB, table, column string, probe func() bool) bool {
	key, cacheable := evalCatalogMetadataKeyFor(tx, table, column)
	if !cacheable {
		return probe()
	}
	if cached, hit := evalCatalogMetadataCache.Load(key); hit {
		return cached.(bool)
	}
	result := probe()
	evalCatalogMetadataCache.Store(key, result)
	return result
}

func evalCatalogMetadataKeyFor(tx *gorm.DB, table, column string) (evalCatalogMetadataKey, bool) {
	if tx == nil || tx.Config == nil || tx.Config.ConnPool == nil || table == "" {
		return evalCatalogMetadataKey{}, false
	}
	pool := tx.Config.ConnPool
	if rv := reflect.ValueOf(pool); !rv.IsValid() || !rv.Type().Comparable() {
		return evalCatalogMetadataKey{}, false
	}
	return evalCatalogMetadataKey{pool: pool, table: table, column: column}, true
}

func evalCatalogHasTable(tx *gorm.DB, table string) bool {
	return evalCatalogMetadataProbe(tx, table, "", func() bool {
		return tx.Migrator().HasTable(table)
	})
}

func evalCatalogHasColumn(tx *gorm.DB, table, column string) bool {
	return evalCatalogMetadataProbe(tx, table, column, func() bool {
		return tx.Migrator().HasColumn(table, column)
	})
}

func buildEvalCatalog(tx *gorm.DB, tenantFilter uint64) (*EvalCatalogResponse, error) {
	out := &EvalCatalogResponse{
		ContractVersion: evalContractVersion,
		GeneratedAt:     time.Now().UTC().Truncate(time.Second),
		Tenants:         []EvalCatalogTenant{},
		KnowledgeBases:  []EvalCatalogKnowledgeBase{},
		Agents:          []EvalCatalogAgent{},
	}

	if !evalCatalogHasTable(tx, "tenants") {
		return out, nil
	}

	// Tenants: metadata columns only — never the encrypted config columns.
	var tenantRows []evalCatalogTenantRow
	tq := tx.Table("tenants").Select("id, name, description, status, updated_at").Where("deleted_at IS NULL")
	if tenantFilter != 0 {
		tq = tq.Where("id = ?", tenantFilter)
	}
	if err := tq.Order("id ASC").Scan(&tenantRows).Error; err != nil {
		return nil, err
	}
	tenantNames := make(map[uint64]string, len(tenantRows))
	tenantIDs := make([]uint64, 0, len(tenantRows))
	for _, t := range tenantRows {
		tenantNames[t.ID] = t.Name
		tenantIDs = append(tenantIDs, t.ID)
		out.Tenants = append(out.Tenants, EvalCatalogTenant{
			TenantID:    strconv.FormatUint(t.ID, 10),
			Name:        t.Name,
			Description: t.Description,
			Status:      t.Status,
			UpdatedAt:   t.UpdatedAt,
		})
	}
	if len(tenantRows) == 0 {
		return out, nil
	}

	if evalCatalogHasTable(tx, "knowledge_bases") {
		kbSelect := "id, tenant_id, name, description, type, embedding_model_id, summary_model_id, updated_at"
		if evalCatalogHasColumn(tx, "knowledge_bases", "indexing_strategy") {
			kbSelect += ", indexing_strategy"
		}
		if evalCatalogHasColumn(tx, "knowledge_bases", "chunking_config") {
			kbSelect += ", chunking_config"
		}
		if evalCatalogHasColumn(tx, "knowledge_bases", "extract_config") {
			kbSelect += ", extract_config"
		}
		kbQuery := tx.Table("knowledge_bases").
			Select(kbSelect).
			Where("deleted_at IS NULL AND NOT is_temporary")
		if evalCatalogHasColumn(tx, "knowledge_bases", "integration_storage_role") {
			kbQuery = kbQuery.Where("integration_storage_role = ''")
		}
		var kbRows []evalCatalogKBRow
		if err := evalTenantScope(kbQuery, tenantFilter).
			Order("tenant_id ASC, name ASC, id ASC").
			Scan(&kbRows).Error; err != nil {
			return nil, err
		}
		kbIndex := make(map[string]int, len(kbRows))
		var wikiKBIDs []string
		for _, row := range kbRows {
			tenantName, ok := tenantNames[row.TenantID]
			if !ok {
				continue
			}
			var extractEnabled bool
			if len(row.ExtractConfig) > 0 {
				var ec struct {
					Enabled bool `json:"enabled"`
				}
				if json.Unmarshal(row.ExtractConfig, &ec) == nil {
					extractEnabled = ec.Enabled
				}
			}
			kb := &types.KnowledgeBase{
				ID:            row.ID,
				Type:          row.Type,
				ExtractConfig: &types.ExtractConfig{Enabled: extractEnabled},
			}
			if err := kb.IndexingStrategy.Scan(row.IndexingStrategy); err != nil {
				return nil, err
			}
			var chunkSummary EvalCatalogChunkingSummary
			if len(row.ChunkingConfig) > 0 {
				var parsedChunkCfg types.ChunkingConfig
				if err := parsedChunkCfg.Scan(row.ChunkingConfig); err == nil {
					chunkSummary = EvalCatalogChunkingSummary{
						ChunkSize:         parsedChunkCfg.ChunkSize,
						ChunkOverlap:      parsedChunkCfg.ChunkOverlap,
						Strategy:          parsedChunkCfg.Strategy,
						EnableParentChild: parsedChunkCfg.EnableParentChild,
					}
				}
			}

			kbType := row.Type
			if kbType == "" {
				kbType = types.KnowledgeBaseTypeDocument
			}
			entry := EvalCatalogKnowledgeBase{
				KBID:             row.ID,
				TenantID:         strconv.FormatUint(row.TenantID, 10),
				TenantName:       tenantName,
				Name:             row.Name,
				Description:      row.Description,
				Type:             kbType,
				Capabilities:     kb.Capabilities(),
				EmbeddingModelID: row.EmbeddingModelID,
				SummaryModelID:   row.SummaryModelID,
				ChunkingConfig:   chunkSummary,
				Wiki:             EvalCatalogWiki{Enabled: kb.IsWikiEnabled()},
				UpdatedAt:        row.UpdatedAt,
			}
			if entry.Wiki.Enabled {
				wikiKBIDs = append(wikiKBIDs, row.ID)
			}
			kbIndex[row.ID] = len(out.KnowledgeBases)
			out.KnowledgeBases = append(out.KnowledgeBases, entry)
		}

		if len(out.KnowledgeBases) > 0 {
			if err := fillEvalCatalogDocCounts(tx, tenantFilter, out, kbIndex); err != nil {
				return nil, err
			}
			if err := fillEvalCatalogWiki(tx, out, kbIndex, wikiKBIDs); err != nil {
				return nil, err
			}
			if err := fillEvalCatalogPromptStrategy(tx, tenantFilter, out, kbIndex); err != nil {
				return nil, err
			}
		}
	}

	agents, err := loadEvalCatalogAgents(tx, tenantFilter, tenantIDs)
	if err != nil {
		return nil, err
	}
	out.Agents = agents
	return out, nil
}

func fillEvalCatalogDocCounts(tx *gorm.DB, tenantFilter uint64, out *EvalCatalogResponse, kbIndex map[string]int) error {
	if !evalCatalogHasTable(tx, "knowledges") {
		return nil
	}
	q := tx.Table("knowledges").
		Select("knowledge_base_id, parse_status, COUNT(*) AS cnt").
		Where("deleted_at IS NULL")
	if evalCatalogHasColumn(tx, "knowledges", "integration_batch_id") {
		q = q.Where("integration_batch_id = ''")
	}
	var rows []evalCatalogCountRow
	if err := evalTenantScope(q, tenantFilter).Group("knowledge_base_id, parse_status").Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		i, ok := kbIndex[r.KnowledgeBaseID]
		if !ok {
			continue
		}
		kb := &out.KnowledgeBases[i]
		kb.DocTotal += r.Cnt
		switch r.ParseStatus {
		case types.ParseStatusCompleted:
			kb.DocCompleted += r.Cnt
		case types.ParseStatusPending, types.ParseStatusProcessing, types.ParseStatusFinalizing:
			kb.DocProcessing += r.Cnt
		case types.ParseStatusFailed:
			kb.DocFailed += r.Cnt
		}
	}
	return nil
}

func evalCatalogGroupCount(q *gorm.DB) (map[string]int64, error) {
	var rows []evalCatalogCountRow
	if err := q.Select("knowledge_base_id, COUNT(*) AS cnt").Group("knowledge_base_id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.KnowledgeBaseID] = r.Cnt
	}
	return out, nil
}

func fillEvalCatalogWiki(tx *gorm.DB, out *EvalCatalogResponse, kbIndex map[string]int, wikiKBIDs []string) error {
	if len(wikiKBIDs) == 0 {
		return nil
	}
	apply := func(counts map[string]int64, set func(*EvalCatalogWiki, int64)) {
		for kbID, n := range counts {
			if i, ok := kbIndex[kbID]; ok {
				set(&out.KnowledgeBases[i].Wiki, n)
			}
		}
	}
	if evalCatalogHasTable(tx, "wiki_pages") {
		base := func() *gorm.DB {
			q := tx.Table("wiki_pages").Where("deleted_at IS NULL AND knowledge_base_id IN ?", wikiKBIDs)
			if evalCatalogHasColumn(tx, "wiki_pages", "integration_batch_id") {
				q = q.Where("integration_batch_id = ''")
			}
			return q
		}
		published, err := evalCatalogGroupCount(base().Where("status = ?", types.WikiPageStatusPublished))
		if err != nil {
			return err
		}
		apply(published, func(w *EvalCatalogWiki, n int64) { w.PublishedPages = n })

		emptyInLinks := "(in_links IS NULL OR in_links = '[]'::JSONB)"
		if tx.Dialector.Name() != "postgres" {
			emptyInLinks = "(in_links IS NULL OR in_links = '' OR in_links = '[]' OR json_array_length(in_links) = 0)"
		}
		orphans, err := evalCatalogGroupCount(base().
			Where("status <> ?", types.WikiPageStatusArchived).
			Where("page_type <> ?", types.WikiPageTypeIndex).
			Where(emptyInLinks))
		if err != nil {
			return err
		}
		apply(orphans, func(w *EvalCatalogWiki, n int64) { w.OrphanPages = n })
	}
	if evalCatalogHasTable(tx, "wiki_page_issues") {
		q := tx.Table("wiki_page_issues").
			Where("deleted_at IS NULL AND status = ? AND knowledge_base_id IN ?", "pending", wikiKBIDs)
		if evalCatalogHasColumn(tx, "wiki_page_issues", "integration_batch_id") {
			q = q.Where("integration_batch_id = ''")
		}
		pending, err := evalCatalogGroupCount(q)
		if err != nil {
			return err
		}
		apply(pending, func(w *EvalCatalogWiki, n int64) { w.PendingIssues = n })
	}
	if evalCatalogHasTable(tx, "wiki_build_jobs") {
		var rows []evalCatalogBuildRow
		if err := tx.Table("wiki_build_jobs AS j").
			Select("j.knowledge_base_id, j.status").
			Where("j.knowledge_base_id IN ?", wikiKBIDs).
			Where("j.id = (SELECT j2.id FROM wiki_build_jobs j2 WHERE j2.tenant_id = j.tenant_id AND j2.knowledge_base_id = j.knowledge_base_id ORDER BY j2.created_at DESC, j2.id DESC LIMIT 1)").
			Scan(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			if i, ok := kbIndex[r.KnowledgeBaseID]; ok {
				out.KnowledgeBases[i].Wiki.LatestBuildStatus = r.Status
			}
		}
	}
	return nil
}

func fillEvalCatalogPromptStrategy(tx *gorm.DB, tenantFilter uint64, out *EvalCatalogResponse, kbIndex map[string]int) error {
	if !evalCatalogHasTable(tx, "agent_prompt_library_states") {
		return nil
	}
	selectCols := "tenant_id, knowledge_base_id, mode, status, error_code, artifact_id, last_success_at"
	if evalCatalogHasColumn(tx, "agent_prompt_library_states", "langfuse_strategy_version") {
		selectCols += ", langfuse_strategy_version"
	}
	var rows []evalCatalogPromptRow
	if err := evalTenantScope(tx.Table("agent_prompt_library_states").
		Select(selectCols), tenantFilter).
		Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		i, ok := kbIndex[r.KnowledgeBaseID]
		if !ok || out.KnowledgeBases[i].TenantID != strconv.FormatUint(r.TenantID, 10) {
			continue
		}
		hasReady := r.ArtifactID != ""
		var lfPromptName string
		if hasReady || r.LangfuseStrategyVersion > 0 {
			lfPromptName = types.LangfuseKBStrategyPromptName(r.TenantID, r.KnowledgeBaseID)
		}
		out.KnowledgeBases[i].PromptStrategy = EvalCatalogPromptStrategy{
			Status:             r.Status,
			Mode:               r.Mode,
			ErrorCode:          r.ErrorCode,
			HasReadyArtifact:   hasReady,
			LastSuccessAt:      r.LastSuccessAt,
			LangfusePromptName: lfPromptName,
			LangfuseVersion:    r.LangfuseStrategyVersion,
		}
	}
	return nil
}

func evalCatalogKBScope(isBuiltin bool, cfg types.CustomAgentConfig) (string, []string) {
	cleanKBs := make([]string, 0, len(cfg.KnowledgeBases))
	seen := make(map[string]struct{}, len(cfg.KnowledgeBases))
	for _, raw := range cfg.KnowledgeBases {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanKBs = append(cleanKBs, id)
	}
	switch strings.ToLower(strings.TrimSpace(cfg.KBSelectionMode)) {
	case "all":
		return "all", []string{}
	case "none":
		return "none", []string{}
	case "selected":
		return "selected", cleanKBs
	default:
		if len(cleanKBs) > 0 {
			return "selected", cleanKBs
		}
		if isBuiltin {
			return "all", []string{}
		}
		return "none", []string{}
	}
}

func evalCatalogAgentEntry(agent *types.CustomAgent, overlay evalAgentConfigOverlay) EvalCatalogAgent {
	mode := types.AgentModeQuickAnswer
	if agent.IsAgentMode() {
		mode = types.AgentModeSmartReasoning
	}
	agentType := agent.Config.AgentType
	switch agentType {
	case types.AgentTypeRAGQA, types.AgentTypeWikiQA, types.AgentTypeHybridRAGWiki, types.AgentTypeDataAnalysis:
	default:
		agentType = types.AgentTypeCustom
	}
	isBuiltin := agent.IsBuiltin || types.IsBuiltinAgentID(agent.ID)
	kbMode, kbIDs := evalCatalogKBScope(isBuiltin, agent.Config)
	cfg := agent.Config
	var thinking *bool
	if cfg.Thinking != nil {
		v := *cfg.Thinking
		thinking = &v
	}
	tenantID := strconv.FormatUint(agent.TenantID, 10)
	return EvalCatalogAgent{
		AgentID:              agent.ID,
		TenantID:             tenantID,
		SourceTenantID:       tenantID,
		Name:                 agent.Name,
		IsBuiltin:            isBuiltin,
		IsShared:             false,
		AgentMode:            mode,
		AgentType:            agentType,
		ModelID:              cfg.ModelID,
		KBSelectionMode:      kbMode,
		KnowledgeBaseIDs:     kbIDs,
		PromptDeliveryMode:   overlay.PromptDeliveryMode,
		PromptRefreshStatus:  overlay.PromptRefreshStatus,
		PromptFallbackActive: overlay.PromptFallbackActive,
		RuntimeConfig: EvalCatalogAgentRuntimeConfig{
			RerankModelID:        cfg.RerankModelID,
			Temperature:          cfg.Temperature,
			ReasoningEffort:      cfg.ReasoningEffort,
			Thinking:             thinking,
			EmbeddingTopK:        cfg.EmbeddingTopK,
			VectorThreshold:      cfg.VectorThreshold,
			KeywordThreshold:     cfg.KeywordThreshold,
			RerankTopK:           cfg.RerankTopK,
			RerankThreshold:      cfg.RerankThreshold,
			FAQPriorityEnabled:   cfg.FAQPriorityEnabled,
			FAQScoreBoost:        cfg.FAQScoreBoost,
			EnableRewrite:        cfg.EnableRewrite,
			EnableQueryExpansion: cfg.EnableQueryExpansion,
			FallbackStrategy:     cfg.FallbackStrategy,
			MaxIterations:        cfg.MaxIterations,
			WebSearchEnabled:     cfg.WebSearchEnabled,
		},
	}
}

type evalDecodedAgent struct {
	Agent   *types.CustomAgent
	Overlay evalAgentConfigOverlay
}

type evalCatalogSharedAgent struct {
	SourceTenantID uint64
	Decoded        evalDecodedAgent
}

func isPreviewAgentRow(name string, overlay evalAgentConfigOverlay) bool {
	return overlay.IsPreview || strings.HasPrefix(strings.TrimSpace(name), previewAgentNamePrefix)
}

func loadEvalCatalogAgents(tx *gorm.DB, tenantFilter uint64, tenantIDs []uint64) ([]EvalCatalogAgent, error) {
	byTenant := make(map[uint64][]evalDecodedAgent)
	if evalCatalogHasTable(tx, "custom_agents") {
		var rows []evalCatalogAgentRow
		if err := evalTenantScope(tx.Table("custom_agents").
			Select("id, tenant_id, name, is_builtin, config").
			Where("deleted_at IS NULL"), tenantFilter).
			Order("tenant_id ASC, created_at ASC, id ASC").
			Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			var cfg types.CustomAgentConfig
			var overlay evalAgentConfigOverlay
			if len(r.Config) > 0 {
				if err := json.Unmarshal(r.Config, &cfg); err != nil {
					return nil, err
				}
				_ = json.Unmarshal(r.Config, &overlay)
			}
			if isPreviewAgentRow(r.Name, overlay) {
				continue
			}
			byTenant[r.TenantID] = append(byTenant[r.TenantID], evalDecodedAgent{
				Agent: &types.CustomAgent{
					ID: r.ID, TenantID: r.TenantID, Name: r.Name, IsBuiltin: r.IsBuiltin, Config: cfg,
				},
				Overlay: overlay,
			})
		}
	}

	sharedByReceiver := make(map[uint64][]evalCatalogSharedAgent)
	if len(tenantIDs) > 0 &&
		evalCatalogHasTable(tx, "custom_agents") &&
		evalCatalogHasTable(tx, "agent_shares") &&
		evalCatalogHasTable(tx, "organizations") &&
		evalCatalogHasTable(tx, "organization_tenant_members") {
		var sharedRows []evalCatalogSharedAgentRow
		sq := tx.Table("agent_shares AS s").
			Select("otm.tenant_id AS receiver_tenant_id, s.source_tenant_id AS source_tenant_id, c.id AS id, c.name AS name, c.is_builtin AS is_builtin, c.config AS config").
			Joins("JOIN organizations AS o ON o.id = s.organization_id AND o.deleted_at IS NULL").
			Joins("JOIN organization_tenant_members AS otm ON otm.organization_id = s.organization_id").
			Joins("JOIN organization_tenant_members AS src_m ON src_m.organization_id = s.organization_id AND src_m.tenant_id = s.source_tenant_id").
			Joins("JOIN tenants AS src_t ON src_t.id = s.source_tenant_id AND src_t.deleted_at IS NULL").
			Joins("JOIN custom_agents AS c ON c.id = s.agent_id AND c.tenant_id = s.source_tenant_id AND c.deleted_at IS NULL").
			Where("s.deleted_at IS NULL").
			Where("otm.tenant_id <> s.source_tenant_id").
			Where("NOT c.is_builtin")
		if tenantFilter != 0 {
			sq = sq.Where("otm.tenant_id = ?", tenantFilter)
		} else {
			sq = sq.Where("otm.tenant_id IN ?", tenantIDs)
		}
		if err := sq.Order("otm.tenant_id ASC, s.created_at ASC, s.id ASC").Scan(&sharedRows).Error; err != nil {
			return nil, err
		}
		for _, r := range sharedRows {
			if r.IsBuiltin || types.IsBuiltinAgentID(r.ID) {
				continue
			}
			var cfg types.CustomAgentConfig
			var overlay evalAgentConfigOverlay
			if len(r.Config) > 0 {
				if err := json.Unmarshal(r.Config, &cfg); err != nil {
					return nil, err
				}
				_ = json.Unmarshal(r.Config, &overlay)
			}
			if isPreviewAgentRow(r.Name, overlay) {
				continue
			}
			sharedByReceiver[r.ReceiverTenantID] = append(sharedByReceiver[r.ReceiverTenantID], evalCatalogSharedAgent{
				SourceTenantID: r.SourceTenantID,
				Decoded: evalDecodedAgent{
					Agent: &types.CustomAgent{
						ID: r.ID, TenantID: r.SourceTenantID, Name: r.Name, IsBuiltin: false, Config: cfg,
					},
					Overlay: overlay,
				},
			})
		}
	}

	out := []EvalCatalogAgent{}
	for _, tenantID := range tenantIDs {
		dbAgents := byTenant[tenantID]
		seen := make(map[string]struct{}, len(dbAgents)+len(types.GetBuiltinAgentIDs()))
		overrides := make(map[string]evalDecodedAgent)
		for _, a := range dbAgents {
			if types.IsBuiltinAgentID(a.Agent.ID) {
				overrides[a.Agent.ID] = a
			}
		}
		for _, builtinID := range types.GetBuiltinAgentIDs() {
			dec, hasOverride := overrides[builtinID]
			if !hasOverride {
				agent := types.GetBuiltinAgent(builtinID, tenantID)
				if agent == nil {
					continue
				}
				dec = evalDecodedAgent{Agent: agent}
			}
			if dec.Agent == nil || isPreviewAgentRow(dec.Agent.Name, dec.Overlay) {
				continue
			}
			agentCopy := *dec.Agent
			agentCopy.IsBuiltin = true
			entry := evalCatalogAgentEntry(&agentCopy, dec.Overlay)
			seen[entry.AgentID] = struct{}{}
			out = append(out, entry)
		}
		for _, a := range dbAgents {
			if types.IsBuiltinAgentID(a.Agent.ID) {
				continue
			}
			entry := evalCatalogAgentEntry(a.Agent, a.Overlay)
			seen[entry.AgentID] = struct{}{}
			out = append(out, entry)
		}
		for _, shared := range sharedByReceiver[tenantID] {
			if _, dup := seen[shared.Decoded.Agent.ID]; dup {
				continue
			}
			entry := evalCatalogAgentEntry(shared.Decoded.Agent, shared.Decoded.Overlay)
			entry.TenantID = strconv.FormatUint(tenantID, 10)
			entry.SourceTenantID = strconv.FormatUint(shared.SourceTenantID, 10)
			entry.IsShared = true
			seen[entry.AgentID] = struct{}{}
			out = append(out, entry)
		}
	}

	if len(out) > 0 &&
		evalCatalogHasTable(tx, "agent_prompt_refreshes") &&
		evalCatalogHasColumn(tx, "agent_prompt_refreshes", "langfuse_enhanced_version") &&
		evalCatalogHasColumn(tx, "agent_prompt_refreshes", "langfuse_business_version") {
		type refreshVerRow struct {
			TenantID                uint64
			AgentID                 string
			LangfuseBusinessVersion int
			LangfuseEnhancedVersion int
		}
		var verRows []refreshVerRow
		if err := tx.Table("agent_prompt_refreshes").
			Select("tenant_id, agent_id, langfuse_business_version, langfuse_enhanced_version").
			Scan(&verRows).Error; err == nil && len(verRows) > 0 {
			verMap := make(map[string]refreshVerRow, len(verRows))
			for _, vr := range verRows {
				verMap[strconv.FormatUint(vr.TenantID, 10)+":"+vr.AgentID] = vr
			}
			for i := range out {
				if out[i].IsBuiltin {
					continue
				}
				if vr, ok := verMap[out[i].SourceTenantID+":"+out[i].AgentID]; ok {
					srcTID, _ := strconv.ParseUint(out[i].SourceTenantID, 10, 64)
					if vr.LangfuseBusinessVersion > 0 && srcTID != 0 {
						out[i].LangfuseBusinessPromptName = types.LangfuseAgentBusinessPromptName(srcTID, out[i].AgentID)
						out[i].LangfuseBusinessVersion = vr.LangfuseBusinessVersion
					}
					if vr.LangfuseEnhancedVersion > 0 && srcTID != 0 {
						out[i].LangfuseEnhancedPromptName = types.LangfuseAgentEnhancedPromptName(srcTID, out[i].AgentID)
						out[i].LangfuseEnhancedVersion = vr.LangfuseEnhancedVersion
					}
				}
			}
		}
	}

	return out, nil
}
