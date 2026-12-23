package handler

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	maxEvalSampleKBCount        = 20
	defaultEvalPerStratumLimit  = 6
	maxEvalPerStratumLimit      = 25
	defaultEvalMaxTotalUnits    = 24
	maxEvalMaxTotalUnits        = 60
	maxEvalUnitContentRunes     = 4000
	maxEvalStratumCandidateRows = 120
)

// EvalKBSampleUnitsRequest describes a read-only stratified sampling request
// for building KB-bound Golden Dataset drafts in kb-engine-eval (Phase V2.4).
type EvalKBSampleUnitsRequest struct {
	TenantID        string   `json:"tenant_id"`
	KBIDs           []string `json:"kb_ids"`
	PerStratumLimit int      `json:"per_stratum_limit,omitempty"`
	MaxTotalUnits   int      `json:"max_total_units,omitempty"`
	Seed            string   `json:"seed,omitempty"`
}

// EvalKBSampleUnit is a single sampled knowledge unit from one of the 4 strata:
// doc_text | table | faq | wiki_page.
type EvalKBSampleUnit struct {
	UnitID             string   `json:"unit_id"`
	Stratum            string   `json:"stratum"`
	KBID               string   `json:"kb_id"`
	KBName             string   `json:"kb_name"`
	KnowledgeID        string   `json:"knowledge_id,omitempty"`
	Title              string   `json:"title"`
	ContextHeader      string   `json:"context_header,omitempty"`
	Content            string   `json:"content"`
	SourceKnowledgeIDs []string `json:"source_knowledge_ids"`
}

// EvalKBSampleUnitsResponse returns stratified knowledge units strictly bounded
// to the requested tenant and live knowledge bases.
type EvalKBSampleUnitsResponse struct {
	ContractVersion string             `json:"contract_version"`
	TenantID        string             `json:"tenant_id"`
	KBIDs           []string           `json:"kb_ids"`
	StratumCounts   map[string]int     `json:"stratum_counts"`
	Units           []EvalKBSampleUnit `json:"units"`
}

type evalSampleKBRow struct {
	ID   string
	Name string
	Type string
}

type evalSampleKnowledgeMeta struct {
	ID       string
	Title    string
	FileName string
}

type evalSampleChunkRow struct {
	ID              string
	KnowledgeID     string
	KnowledgeBaseID string
	ChunkType       string
	ChunkIndex      int
	ContextHeader   string
	Content         string
}

type evalSampleWikiRow struct {
	ID              string
	KnowledgeBaseID string
	Slug            string
	Title           string
	PageType        string
	Summary         string
	Content         string
	SourceRefs      string
}

// GetKBSampleUnits handles POST /api/v1/internal/eval/kb-sample-units.
func (h *EvalContextHandler) GetKBSampleUnits(c *gin.Context) {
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
			h.writeError(
				c,
				http.StatusBadRequest,
				"UNSUPPORTED_CONTRACT_VERSION",
				"Only contract major version 1.x is supported",
			)
			return
		}
	}

	var req EvalKBSampleUnitsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	tenantRaw := strings.TrimSpace(req.TenantID)
	tenantID, err := strconv.ParseUint(tenantRaw, 10, 64)
	if err != nil || tenantID == 0 {
		h.writeError(c, http.StatusBadRequest, "INVALID_TENANT_ID", "tenant_id must be a positive integer string")
		return
	}

	kbIDs := dedupTrimmedIDs(req.KBIDs)
	if len(kbIDs) == 0 || len(kbIDs) > maxEvalSampleKBCount {
		h.writeError(
			c,
			http.StatusBadRequest,
			"INVALID_KB_IDS",
			"kb_ids must contain between 1 and 20 knowledge base IDs",
		)
		return
	}

	perStratum := req.PerStratumLimit
	if perStratum == 0 {
		perStratum = defaultEvalPerStratumLimit
	}
	if perStratum < 1 || perStratum > maxEvalPerStratumLimit {
		h.writeError(
			c,
			http.StatusBadRequest,
			"INVALID_BATCH_SIZE",
			"per_stratum_limit must be between 1 and 25",
		)
		return
	}

	maxTotal := req.MaxTotalUnits
	if maxTotal == 0 {
		maxTotal = defaultEvalMaxTotalUnits
	}
	if maxTotal < 1 || maxTotal > maxEvalMaxTotalUnits {
		h.writeError(
			c,
			http.StatusBadRequest,
			"INVALID_BATCH_SIZE",
			"max_total_units must be between 1 and 60",
		)
		return
	}

	seed := strings.TrimSpace(req.Seed)
	if seed == "" {
		seed = "default"
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), evalReadTimeout)
	defer cancel()

	var payload *EvalKBSampleUnitsResponse
	var statusCode int
	var errCode, errMsg string

	run := func(tx *gorm.DB) error {
		out, code, eCode, eMsg, qErr := buildEvalKBSampleUnits(
			tx,
			tenantID,
			kbIDs,
			perStratum,
			maxTotal,
			seed,
		)
		if qErr != nil {
			return qErr
		}
		payload = out
		statusCode = code
		errCode = eCode
		errMsg = eMsg
		return nil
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
	if errCode != "" {
		h.writeError(c, statusCode, errCode, errMsg)
		return
	}
	c.JSON(http.StatusOK, payload)
}

func buildEvalKBSampleUnits(
	tx *gorm.DB,
	tenantID uint64,
	requestedKBs []string,
	perStratum int,
	maxTotal int,
	seed string,
) (*EvalKBSampleUnitsResponse, int, string, string, error) {
	// Verify tenant exists without touching encrypted credentials/config columns.
	var tenantCheck struct{ ID uint64 }
	tRes := tx.Table("tenants").
		Select("id").
		Where("id = ? AND deleted_at IS NULL", tenantID).
		Limit(1).
		Scan(&tenantCheck)
	if tRes.Error != nil {
		return nil, 0, "", "", tRes.Error
	}
	if tRes.RowsAffected == 0 || tenantCheck.ID == 0 {
		return nil, http.StatusNotFound, "TENANT_NOT_FOUND", "tenant not found or inactive", nil
	}

	// Verify requested knowledge bases belong to this tenant and are live (non-temp, non-shadow).
	kbQuery := tx.Table("knowledge_bases").
		Select("id, name, type").
		Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL AND NOT is_temporary", tenantID, requestedKBs)
	if evalCatalogHasColumn(tx, "knowledge_bases", "integration_storage_role") {
		kbQuery = kbQuery.Where("integration_storage_role = ''")
	}
	var kbRows []evalSampleKBRow
	if err := kbQuery.Order("id ASC").Scan(&kbRows).Error; err != nil {
		return nil, 0, "", "", err
	}
	if len(kbRows) == 0 {
		return nil, http.StatusNotFound, "KB_NOT_FOUND", "no live knowledge bases found for tenant", nil
	}

	kbMap := make(map[string]evalSampleKBRow, len(kbRows))
	validKBIDs := make([]string, 0, len(kbRows))
	kbOrder := make(map[string]int, len(requestedKBs))
	for i, id := range requestedKBs {
		kbOrder[id] = i
	}
	sort.Slice(kbRows, func(i, j int) bool {
		return kbOrder[kbRows[i].ID] < kbOrder[kbRows[j].ID]
	})
	for _, kb := range kbRows {
		kbMap[kb.ID] = kb
		validKBIDs = append(validKBIDs, kb.ID)
	}

	byStratum := map[string][]EvalKBSampleUnit{
		"doc_text":  {},
		"table":     {},
		"faq":       {},
		"wiki_page": {},
	}

	candidateCap := perStratum * 6
	if candidateCap > maxEvalStratumCandidateRows {
		candidateCap = maxEvalStratumCandidateRows
	}
	if candidateCap < 24 {
		candidateCap = 24
	}

	// 1-3. Sample doc_text, table, and faq from active chunks joined to live knowledges.
	if evalCatalogHasTable(tx, "chunks") {
		hasKnowledges := evalCatalogHasTable(tx, "knowledges")
		activeDocs := make(map[string]string)
		if hasKnowledges {
			kq := tx.Table("knowledges").
				Select("id, title, file_name").
				Where("tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL", tenantID, validKBIDs)
			if evalCatalogHasColumn(tx, "knowledges", "integration_batch_id") {
				kq = kq.Where("integration_batch_id = ''")
			}
			var kRows []evalSampleKnowledgeMeta
			if err := kq.Scan(&kRows).Error; err != nil {
				return nil, 0, "", "", err
			}
			for _, kr := range kRows {
				t := strings.TrimSpace(kr.Title)
				if t == "" {
					t = strings.TrimSpace(kr.FileName)
				}
				activeDocs[kr.ID] = t
			}
		}

		cq := tx.Table("chunks").
			Select("id, knowledge_id, knowledge_base_id, chunk_type, chunk_index, context_header, content").
			Where(
				"tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL AND is_enabled = ?",
				tenantID,
				validKBIDs,
				true,
			)
		if evalCatalogHasColumn(tx, "chunks", "integration_batch_id") {
			cq = cq.Where("integration_batch_id = ''")
		}
		var chunkRows []evalSampleChunkRow
		if err := cq.Order("knowledge_base_id ASC, chunk_index ASC, id ASC").
			Limit(candidateCap * 2).
			Scan(&chunkRows).Error; err != nil {
			return nil, 0, "", "", err
		}

		for _, cr := range chunkRows {
			trimmed := strings.TrimSpace(cr.Content)
			if trimmed == "" {
				continue
			}
			kbInfo, ok := kbMap[cr.KnowledgeBaseID]
			if !ok {
				continue
			}
			docTitle := ""
			if hasKnowledges && cr.KnowledgeID != "" {
				var docLive bool
				docTitle, docLive = activeDocs[cr.KnowledgeID]
				if !docLive {
					continue
				}
			}
			if docTitle == "" {
				docTitle = kbInfo.Name
			}

			stratum := classifyChunkStratum(cr.ChunkType, kbInfo.Type, trimmed)
			if stratum == "" {
				continue
			}
			srcIDs := []string{}
			if cr.KnowledgeID != "" {
				srcIDs = []string{cr.KnowledgeID}
			}
			byStratum[stratum] = append(byStratum[stratum], EvalKBSampleUnit{
				UnitID:             "chunk:" + cr.ID,
				Stratum:            stratum,
				KBID:               cr.KnowledgeBaseID,
				KBName:             kbInfo.Name,
				KnowledgeID:        cr.KnowledgeID,
				Title:              docTitle,
				ContextHeader:      truncateEvalRunes(strings.TrimSpace(cr.ContextHeader), 400),
				Content:            truncateEvalRunes(trimmed, maxEvalUnitContentRunes),
				SourceKnowledgeIDs: srcIDs,
			})
		}
	}

	// 4. Sample published non-index Wiki pages when wiki_pages table exists.
	if evalCatalogHasTable(tx, "wiki_pages") {
		wq := tx.Table("wiki_pages").
			Select("id, knowledge_base_id, slug, title, page_type, summary, content, source_refs").
			Where(
				"tenant_id = ? AND knowledge_base_id IN ? AND deleted_at IS NULL AND status = ? AND page_type <> ?",
				tenantID,
				validKBIDs,
				types.WikiPageStatusPublished,
				types.WikiPageTypeIndex,
			)
		if evalCatalogHasColumn(tx, "wiki_pages", "integration_batch_id") {
			wq = wq.Where("integration_batch_id = ''")
		}
		var wikiRows []evalSampleWikiRow
		if err := wq.Order("knowledge_base_id ASC, id ASC").
			Limit(candidateCap).
			Scan(&wikiRows).Error; err != nil {
			return nil, 0, "", "", err
		}
		for _, wr := range wikiRows {
			body := strings.TrimSpace(wr.Content)
			if body == "" {
				body = strings.TrimSpace(wr.Summary)
			}
			if body == "" {
				continue
			}
			kbInfo, ok := kbMap[wr.KnowledgeBaseID]
			if !ok {
				continue
			}
			title := strings.TrimSpace(wr.Title)
			if title == "" {
				title = strings.TrimSpace(wr.Slug)
			}
			srcIDs := parseWikiSourceRefIDs(wr.SourceRefs)
			hdr := ""
			if strings.TrimSpace(wr.Slug) != "" {
				hdr = "wiki:" + strings.TrimSpace(wr.Slug)
			}
			byStratum["wiki_page"] = append(byStratum["wiki_page"], EvalKBSampleUnit{
				UnitID:             "wiki:" + wr.ID,
				Stratum:            "wiki_page",
				KBID:               wr.KnowledgeBaseID,
				KBName:             kbInfo.Name,
				KnowledgeID:        firstOrEmpty(srcIDs),
				Title:              title,
				ContextHeader:      hdr,
				Content:            truncateEvalRunes(body, maxEvalUnitContentRunes),
				SourceKnowledgeIDs: srcIDs,
			})
		}
	}

	strataOrder := []string{"doc_text", "table", "faq", "wiki_page"}
	sampledByStratum := make(map[string][]EvalKBSampleUnit, len(strataOrder))
	for _, st := range strataOrder {
		sampledByStratum[st] = deterministicSampleEvalUnits(byStratum[st], seed+":"+st, perStratum)
	}

	merged := make([]EvalKBSampleUnit, 0, maxTotal)
	counts := map[string]int{
		"doc_text":  0,
		"table":     0,
		"faq":       0,
		"wiki_page": 0,
	}
	for cursor := 0; len(merged) < maxTotal; cursor++ {
		addedAny := false
		for _, st := range strataOrder {
			bucket := sampledByStratum[st]
			if cursor < len(bucket) {
				merged = append(merged, bucket[cursor])
				counts[st]++
				addedAny = true
				if len(merged) >= maxTotal {
					break
				}
			}
		}
		if !addedAny {
			break
		}
	}

	return &EvalKBSampleUnitsResponse{
		ContractVersion: evalContractVersion,
		TenantID:        strconv.FormatUint(tenantID, 10),
		KBIDs:           validKBIDs,
		StratumCounts:   counts,
		Units:           merged,
	}, http.StatusOK, "", "", nil
}

func classifyChunkStratum(chunkType, kbType, content string) string {
	ct := strings.ToLower(strings.TrimSpace(chunkType))
	kt := strings.ToLower(strings.TrimSpace(kbType))
	if ct == string(types.ChunkTypeFAQ) || kt == "faq" {
		return "faq"
	}
	switch types.ChunkType(ct) {
	case types.ChunkTypeTableSummary, types.ChunkTypeTableColumn:
		return "table"
	case types.ChunkTypeWikiPage, types.ChunkTypeWebSearch, types.ChunkTypeParentText,
		types.ChunkTypeEntity, types.ChunkTypeRelationship:
		return ""
	}
	if looksLikeMarkdownTable(content) {
		return "table"
	}
	if ct == "" || ct == string(types.ChunkTypeText) || ct == string(types.ChunkTypeSummary) {
		return "doc_text"
	}
	return ""
}

func looksLikeMarkdownTable(content string) bool {
	pipeLines := 0
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Count(trimmed, "|") >= 2 {
			pipeLines++
			if pipeLines >= 2 {
				return true
			}
		}
	}
	return false
}

func deterministicSampleEvalUnits(units []EvalKBSampleUnit, seed string, limit int) []EvalKBSampleUnit {
	if len(units) == 0 || limit <= 0 {
		return nil
	}
	type scored struct {
		score uint64
		unit  EvalKBSampleUnit
	}
	items := make([]scored, len(units))
	for i, u := range units {
		sum := sha256.Sum256([]byte(seed + "|" + u.UnitID))
		items[i] = scored{
			score: binary.BigEndian.Uint64(sum[:8]),
			unit:  u,
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score < items[j].score
		}
		return items[i].unit.UnitID < items[j].unit.UnitID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	out := make([]EvalKBSampleUnit, len(items))
	for i, it := range items {
		out[i] = it.unit
	}
	return out
}

func parseWikiSourceRefIDs(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return []string{}
	}
	var entries []string
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return []string{}
	}
	seen := make(map[string]struct{}, len(entries))
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		kid, _ := types.ParseWikiSourceRef(entry)
		if kid == "" {
			continue
		}
		if _, ok := seen[kid]; !ok {
			seen[kid] = struct{}{}
			out = append(out, kid)
		}
	}
	return out
}

func dedupTrimmedIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		cleaned := strings.TrimSpace(raw)
		if cleaned == "" {
			continue
		}
		if _, ok := seen[cleaned]; !ok {
			seen[cleaned] = struct{}{}
			out = append(out, cleaned)
		}
	}
	return out
}

func truncateEvalRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func firstOrEmpty(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return items[0]
}
