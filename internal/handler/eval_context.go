package handler

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

const (
	evalContractVersion   = "1.0"
	minEvalInternalToken  = 32
	maxEvalContextBatchSz = 200
	evalReadTimeout       = 3 * time.Second

	// evalProbeHeader selects the strict liveness probe. It is evaluated before
	// the JSON body is parsed and before any business table is read, so a
	// cleanup transaction holding locks on wiki_pages/chunks/messages cannot
	// turn the probe into a 503.
	evalProbeHeader = "X-Eval-Probe"
	// evalStrictProbeSQL is transaction-local: the 3s context deadline still
	// bounds the whole probe, and the 1500ms statement timeout keeps a stuck
	// transaction from burning the full budget.
	evalStrictProbeSQL = "SET LOCAL statement_timeout = '1500ms'"
)

// EvalContextBatchRequest matches docs/cross-repo-spec.md Section 3.1.
type EvalContextBatchRequest struct {
	Probe              bool     `json:"probe,omitempty"`
	UserMessageID      string   `json:"user_message_id,omitempty"`
	AssistantMessageID string   `json:"assistant_message_id,omitempty"`
	ChunkIDs           []string `json:"chunk_ids,omitempty"`
	WikiPageIDs        []string `json:"wiki_page_ids,omitempty"`
	IncludeContextHdr  *bool    `json:"include_context_header,omitempty"`
	IncludeToolSummary *bool    `json:"include_tool_summary,omitempty"`
}

type EvalKnowledgeRefItem struct {
	DocumentNumber  int    `json:"document_number"`
	FragmentNumber  int    `json:"fragment_number"`
	KnowledgeID     string `json:"knowledge_id,omitempty"`
	KnowledgeBaseID string `json:"knowledge_base_id,omitempty"`
	ChunkID         string `json:"chunk_id,omitempty"`
	Title           string `json:"title,omitempty"`
}

type EvalToolCallsSummary struct {
	TotalCalls  int      `json:"total_calls"`
	FailedCalls int      `json:"failed_calls"`
	ToolNames   []string `json:"tool_names"`
}

type EvalChunkItem struct {
	ChunkID         string `json:"chunk_id"`
	KnowledgeID     string `json:"knowledge_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	KnowledgeTitle  string `json:"knowledge_title"`
	ChunkType       string `json:"chunk_type"`
	ChunkIndex      int    `json:"chunk_index"`
	Content         string `json:"content"`
	ContextHeader   string `json:"context_header,omitempty"`
	RenderedText    string `json:"rendered_text"`
	ContentRevision int    `json:"content_revision"`
	IsEnabled       bool   `json:"is_enabled"`
	IsDeleted       bool   `json:"is_deleted"`
}

type EvalWikiPageItem struct {
	PageID             string   `json:"page_id"`
	KnowledgeBaseID    string   `json:"knowledge_base_id"`
	Slug               string   `json:"slug"`
	Title              string   `json:"title"`
	PageType           string   `json:"page_type"`
	Summary            string   `json:"summary,omitempty"`
	Content            string   `json:"content"`
	RenderedText       string   `json:"rendered_text"`
	SourceKnowledgeIDs []string `json:"source_knowledge_ids"`
	Status             string   `json:"status"`
	IsDeleted          bool     `json:"is_deleted"`
}

type evalWikiPageRow struct {
	ID              string
	KnowledgeBaseID string
	Slug            string
	Title           string
	PageType        string
	Summary         string
	Content         string
	SourceRefs      string
	Status          string
	DeletedAt       sql.NullTime
}

type EvalAnswerFeedbackSummary struct {
	Likes           int       `json:"likes"`
	Dislikes        int       `json:"dislikes"`
	LatestVote      int       `json:"latest_vote"`
	LatestReason    string    `json:"latest_reason,omitempty"`
	FeedbackVersion uint64    `json:"feedback_version"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type EvalFeedbackEventItem struct {
	AssistantMessageID string    `json:"assistant_message_id"`
	UserMessageID      string    `json:"user_message_id"`
	SessionID          string    `json:"session_id"`
	TenantID           string    `json:"tenant_id"`
	TraceID            string    `json:"trace_id,omitempty"`
	Channel            string    `json:"channel"`
	Likes              int       `json:"likes"`
	Dislikes           int       `json:"dislikes"`
	LatestVote         int       `json:"latest_vote"`
	Reason             string    `json:"reason,omitempty"`
	FeedbackVersion    uint64    `json:"feedback_version"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// EvalContextHandler serves read-only primary-key context lookups for kb-engine-eval.
// It strictly bypasses JWT/RBAC/SSO, Langfuse GinMiddleware, VectorStore, and Asynq.
type EvalContextHandler struct {
	db    *gorm.DB
	token string
}

// NewEvalContextHandler constructs an EvalContextHandler from DB and EVAL_INTERNAL_TOKEN.
func NewEvalContextHandler(db *gorm.DB, token string) *EvalContextHandler {
	return &EvalContextHandler{
		db:    db,
		token: strings.TrimSpace(token),
	}
}

// NewEvalContextHandlerFromEnv reads EVAL_INTERNAL_TOKEN from process env.
func NewEvalContextHandlerFromEnv(db *gorm.DB) *EvalContextHandler {
	return NewEvalContextHandler(db, os.Getenv("EVAL_INTERNAL_TOKEN"))
}

// Enabled reports whether EVAL_INTERNAL_TOKEN meets the >= 32-char security bar.
func (h *EvalContextHandler) Enabled() bool {
	return h != nil && h.db != nil && utf8.RuneCountInString(h.token) >= minEvalInternalToken
}

func (h *EvalContextHandler) writeError(c *gin.Context, status int, code, msg string) {
	c.Header("X-Eval-Contract-Version", evalContractVersion)
	c.JSON(status, gin.H{
		"error": gin.H{
			"code":    code,
			"message": msg,
		},
	})
}

func (h *EvalContextHandler) authenticate(c *gin.Context) bool {
	authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(authHeader, prefix) {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(authHeader, prefix))
	if len(provided) != len(h.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(h.token)) == 1
}

func isStrictEvalProbeRequest(c *gin.Context) bool {
	switch strings.ToLower(strings.TrimSpace(c.GetHeader(evalProbeHeader))) {
	case "1", "true":
		return true
	default:
		return false
	}
}

func (h *EvalContextHandler) runStrictEvalProbe(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, evalReadTimeout)
	defer cancel()
	db := h.db.WithContext(ctx)
	if db.Dialector.Name() != "postgres" {
		var one int
		return db.Raw("SELECT 1").Scan(&one).Error
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(evalStrictProbeSQL).Error; err != nil {
			return err
		}
		var one int
		return tx.Raw("SELECT 1").Scan(&one).Error
	}, &sql.TxOptions{ReadOnly: true})
}

type evalMessageRow struct {
	ID                  string
	SessionID           string
	RequestID           string
	Content             string
	Role                string
	KnowledgeReferences string
	AgentSteps          string
	IsCompleted         bool
	IsFallback          bool
	Channel             string
	AgentID             string
	ModelID             string
}

type evalSessionRow struct {
	ID       string
	TenantID uint64
}

type evalChunkRow struct {
	ID              string
	KnowledgeID     string
	KnowledgeBaseID string
	Content         string
	ContextHeader   string
	ChunkIndex      int
	ChunkType       string
	ContentRevision int
	IsEnabled       bool
	DeletedAt       sql.NullTime
}

type evalKnowledgeRow struct {
	ID       string
	Title    string
	FileName string
}

// GetContextBatch handles POST /api/v1/internal/eval/context-batch.
func (h *EvalContextHandler) GetContextBatch(c *gin.Context) {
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
		major := strings.SplitN(reqVer, ".", 2)[0]
		if major != "1" {
			h.writeError(
				c,
				http.StatusBadRequest,
				"UNSUPPORTED_CONTRACT_VERSION",
				"Only contract major version 1.x is supported",
			)
			return
		}
	}

	if isStrictEvalProbeRequest(c) {
		if err := h.runStrictEvalProbe(c.Request.Context()); err != nil {
			h.writeError(c, http.StatusServiceUnavailable, "INTERNAL_DB_ERROR", err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"contract_version": evalContractVersion,
			"probe":            "ok",
		})
		return
	}

	var req EvalContextBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), evalReadTimeout)
	defer cancel()

	if req.Probe {
		var one int
		if err := h.db.WithContext(ctx).Raw("SELECT 1").Scan(&one).Error; err != nil {
			h.writeError(c, http.StatusServiceUnavailable, "INTERNAL_DB_ERROR", err.Error())
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"contract_version": evalContractVersion,
			"probe":            "ok",
		})
		return
	}

	if len(req.ChunkIDs) > maxEvalContextBatchSz {
		h.writeError(
			c,
			http.StatusBadRequest,
			"INVALID_BATCH_SIZE",
			"chunk_ids exceeds maximum allowed batch size of 200",
		)
		return
	}
	if len(req.WikiPageIDs) > maxEvalContextBatchSz {
		h.writeError(
			c,
			http.StatusBadRequest,
			"INVALID_BATCH_SIZE",
			"wiki_page_ids exceeds maximum allowed batch size of 200",
		)
		return
	}
	assistantID := strings.TrimSpace(req.AssistantMessageID)
	if assistantID == "" {
		h.writeError(c, http.StatusBadRequest, "MISSING_ASSISTANT_MESSAGE_ID", "assistant_message_id is required")
		return
	}

	includeHeader := req.IncludeContextHdr == nil || *req.IncludeContextHdr
	includeTools := req.IncludeToolSummary == nil || *req.IncludeToolSummary

	var payload gin.H
	var statusCode int
	var errCode, errMsg string

	runQueries := func(tx *gorm.DB) error {
		var assistant evalMessageRow
		res := tx.Table("messages").
			Select("id, session_id, request_id, content, role, knowledge_references, agent_steps, is_completed, is_fallback, channel, agent_id, model_id").
			Where("id = ? AND deleted_at IS NULL", assistantID).
			Limit(1).
			Scan(&assistant)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 || assistant.ID == "" {
			statusCode = http.StatusNotFound
			errCode = "MESSAGE_NOT_FOUND"
			errMsg = "assistant_message_id not found"
			return nil
		}
		if !assistant.IsCompleted {
			statusCode = http.StatusConflict
			errCode = "MESSAGE_INCOMPLETE"
			errMsg = "assistant message stream has not completed yet"
			return nil
		}

		// Resolve user query by explicit user_message_id or (session_id, request_id, role='user')
		var userRow evalMessageRow
		userID := strings.TrimSpace(req.UserMessageID)
		if userID != "" {
			if err := tx.Table("messages").
				Select("id, content").
				Where("id = ? AND deleted_at IS NULL", userID).
				Limit(1).
				Scan(&userRow).Error; err != nil {
				return err
			}
		} else if assistant.SessionID != "" && assistant.RequestID != "" {
			if err := tx.Table("messages").
				Select("id, content").
				Where("session_id = ? AND request_id = ? AND role = ? AND deleted_at IS NULL",
					assistant.SessionID, assistant.RequestID, "user").
				Order("created_at ASC").
				Limit(1).
				Scan(&userRow).Error; err != nil {
				return err
			}
		}

		// Resolve tenant_id via sessions PK lookup
		tenantStr := "0"
		if assistant.SessionID != "" && evalCatalogHasTable(tx, "sessions") {
			var sess evalSessionRow
			if err := tx.Table("sessions").
				Select("id, tenant_id").
				Where("id = ?", assistant.SessionID).
				Limit(1).
				Scan(&sess).Error; err != nil {
				return err
			}
			if sess.TenantID != 0 {
				tenantStr = strconv.FormatUint(sess.TenantID, 10)
			}
		}

		refs := parseEvalKnowledgeRefs(assistant.KnowledgeReferences)
		var toolSummary *EvalToolCallsSummary
		var stepWikiPageIDs []string
		hasAgentSteps := false
		if assistant.AgentSteps != "" && assistant.AgentSteps != "[]" && assistant.AgentSteps != "null" {
			var steps []types.AgentStep
			if json.Unmarshal([]byte(assistant.AgentSteps), &steps) == nil && len(steps) > 0 {
				hasAgentSteps = true
				stepWikiPageIDs = extractAgentStepWikiPageIDs(steps)
				if includeTools {
					toolSummary = summarizeAgentTools(steps)
				}
			}
		}
		if includeTools && toolSummary == nil {
			toolSummary = &EvalToolCallsSummary{ToolNames: []string{}}
		}

		qaMode := "rag"
		if assistant.AgentID != "" || hasAgentSteps {
			qaMode = "agent"
		}
		channel := assistant.Channel
		if channel == "" {
			channel = "web"
		}

		// Batch fetch chunks by PK using Unscoped semantics (includes soft-deleted rows)
		orderedChunks := make([]EvalChunkItem, 0, len(req.ChunkIDs))
		missingIDs := make([]string, 0)
		if len(req.ChunkIDs) > 0 {
			uniqueChunkIDs := dedupNonEmpty(req.ChunkIDs)
			var chunkRows []evalChunkRow
			if len(uniqueChunkIDs) > 0 && evalCatalogHasTable(tx, "chunks") {
				if err := tx.Unscoped().Table("chunks").
					Select("id, knowledge_id, knowledge_base_id, content, context_header, chunk_index, chunk_type, content_revision, is_enabled, deleted_at").
					Where("id IN ?", uniqueChunkIDs).
					Scan(&chunkRows).Error; err != nil {
					return err
				}
			}
			chunkMap := make(map[string]evalChunkRow, len(chunkRows))
			knowledgeIDs := make([]string, 0, len(chunkRows))
			docSeen := make(map[string]struct{}, len(chunkRows))
			for _, cr := range chunkRows {
				chunkMap[cr.ID] = cr
				if cr.KnowledgeID != "" {
					if _, ok := docSeen[cr.KnowledgeID]; !ok {
						docSeen[cr.KnowledgeID] = struct{}{}
						knowledgeIDs = append(knowledgeIDs, cr.KnowledgeID)
					}
				}
			}

			titleMap := make(map[string]string, len(knowledgeIDs))
			if len(knowledgeIDs) > 0 && evalCatalogHasTable(tx, "knowledges") {
				var kRows []evalKnowledgeRow
				if err := tx.Unscoped().Table("knowledges").
					Select("id, title, file_name").
					Where("id IN ?", knowledgeIDs).
					Scan(&kRows).Error; err != nil {
					return err
				}
				for _, kr := range kRows {
					title := strings.TrimSpace(kr.Title)
					if title == "" {
						title = strings.TrimSpace(kr.FileName)
					}
					titleMap[kr.ID] = title
				}
			}

			for _, cid := range req.ChunkIDs {
				if cid == "" {
					continue
				}
				cr, ok := chunkMap[cid]
				if !ok {
					missingIDs = append(missingIDs, cid)
					continue
				}
				body := strings.TrimSpace(cr.Content)
				rendered := body
				ctxHdr := ""
				if includeHeader && cr.ContextHeader != "" {
					ctxHdr = cr.ContextHeader
					rendered = cr.ContextHeader + "\n\n" + body
				}
				orderedChunks = append(orderedChunks, EvalChunkItem{
					ChunkID:         cr.ID,
					KnowledgeID:     cr.KnowledgeID,
					KnowledgeBaseID: cr.KnowledgeBaseID,
					KnowledgeTitle:  titleMap[cr.KnowledgeID],
					ChunkType:       cr.ChunkType,
					ChunkIndex:      cr.ChunkIndex,
					Content:         cr.Content,
					ContextHeader:   ctxHdr,
					RenderedText:    rendered,
					ContentRevision: cr.ContentRevision,
					IsEnabled:       cr.IsEnabled,
					IsDeleted:       cr.DeletedAt.Valid,
				})
			}
		}

		// Batch fetch Wiki pages by PK (from explicit req.WikiPageIDs or fallback from AgentSteps)
		requestedWikiIDs := req.WikiPageIDs
		if len(requestedWikiIDs) == 0 && len(stepWikiPageIDs) > 0 {
			requestedWikiIDs = stepWikiPageIDs
		}
		orderedWikiPages := make([]EvalWikiPageItem, 0, len(requestedWikiIDs))
		missingWikiIDs := make([]string, 0)
		if len(requestedWikiIDs) > 0 {
			uniqueWikiIDs := dedupNonEmpty(requestedWikiIDs)
			wikiMap := make(map[string]evalWikiPageRow, len(uniqueWikiIDs))
			if len(uniqueWikiIDs) > 0 && evalCatalogHasTable(tx, "wiki_pages") {
				var wikiRows []evalWikiPageRow
				if err := tx.Unscoped().Table("wiki_pages").
					Select("id, knowledge_base_id, slug, title, page_type, summary, content, source_refs, status, deleted_at").
					Where("id IN ?", uniqueWikiIDs).
					Scan(&wikiRows).Error; err != nil {
					return err
				}
				for _, wr := range wikiRows {
					wikiMap[wr.ID] = wr
				}
			}
			for _, wid := range requestedWikiIDs {
				if wid == "" {
					continue
				}
				wr, ok := wikiMap[wid]
				if !ok {
					missingWikiIDs = append(missingWikiIDs, wid)
					continue
				}
				title := strings.TrimSpace(wr.Title)
				if title == "" {
					title = strings.TrimSpace(wr.Slug)
				}
				body := truncateEvalRunes(strings.TrimSpace(wr.Content), 16000)
				if body == "" {
					body = truncateEvalRunes(strings.TrimSpace(wr.Summary), 4000)
				}
				rendered := body
				if includeHeader && title != "" {
					rendered = "# Wiki: " + title + " (" + wr.Slug + ")\n\n" + body
				}
				srcIDs := parseWikiSourceRefIDs(wr.SourceRefs)
				if srcIDs == nil {
					srcIDs = []string{}
				}
				orderedWikiPages = append(orderedWikiPages, EvalWikiPageItem{
					PageID:             wr.ID,
					KnowledgeBaseID:    wr.KnowledgeBaseID,
					Slug:               wr.Slug,
					Title:              title,
					PageType:           wr.PageType,
					Summary:            truncateEvalRunes(strings.TrimSpace(wr.Summary), 1000),
					Content:            body,
					RenderedText:       rendered,
					SourceKnowledgeIDs: srcIDs,
					Status:             wr.Status,
					IsDeleted:          wr.DeletedAt.Valid,
				})
			}
		}

		payload = gin.H{
			"contract_version":      evalContractVersion,
			"message_status":        "completed",
			"tenant_id":             tenantStr,
			"session_id":            assistant.SessionID,
			"request_id":            assistant.RequestID,
			"user_message_id":       userRow.ID,
			"assistant_message_id":  assistant.ID,
			"qa_mode":               qaMode,
			"channel":               channel,
			"model_id":              assistant.ModelID,
			"agent_id":              assistant.AgentID,
			"is_fallback":           assistant.IsFallback,
			"query":                 userRow.Content,
			"final_answer":          assistant.Content,
			"knowledge_references": refs,
			"chunks":               orderedChunks,
			"missing_chunk_ids":    missingIDs,
		}
		if len(requestedWikiIDs) > 0 {
			payload["wiki_pages"] = orderedWikiPages
			payload["missing_wiki_page_ids"] = missingWikiIDs
		}
		if includeTools {
			payload["tool_calls_summary"] = toolSummary
		}
		if fb := readTurnFeedbackSummary(tx, assistant.ID); fb != nil {
			payload["answer_feedback"] = fb
		}
		statusCode = http.StatusOK
		return nil
	}

	var dbErr error
	if h.db.Dialector.Name() == "postgres" {
		dbErr = h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL statement_timeout = '3000ms'").Error; err != nil {
				return err
			}
			return runQueries(tx)
		}, &sql.TxOptions{ReadOnly: true})
	} else {
		dbErr = runQueries(h.db.WithContext(ctx))
	}

	if dbErr != nil {
		code := "INTERNAL_DB_ERROR"
		if errors.Is(dbErr, context.DeadlineExceeded) {
			code = "DB_TIMEOUT"
		}
		h.writeError(c, http.StatusInternalServerError, code, dbErr.Error())
		return
	}
	if errCode != "" {
		h.writeError(c, statusCode, errCode, errMsg)
		return
	}
	c.JSON(statusCode, payload)
}

func parseEvalKnowledgeRefs(raw string) []EvalKnowledgeRefItem {
	out := make([]EvalKnowledgeRefItem, 0)
	if raw == "" || raw == "[]" || raw == "null" {
		return out
	}
	var refs []*types.SearchResult
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return out
	}
	docOrder := make(map[string]int)
	docFragCount := make(map[string]int)
	nextDoc := 1
	for _, r := range refs {
		if r == nil {
			continue
		}
		docKey := r.KnowledgeID
		if docKey == "" {
			docKey = r.ID
		}
		docNum, exists := docOrder[docKey]
		if !exists {
			docNum = nextDoc
			docOrder[docKey] = docNum
			nextDoc++
		}
		docFragCount[docKey]++
		out = append(out, EvalKnowledgeRefItem{
			DocumentNumber:  docNum,
			FragmentNumber:  docFragCount[docKey],
			KnowledgeID:     r.KnowledgeID,
			KnowledgeBaseID: r.KnowledgeBaseID,
			ChunkID:         r.ID,
			Title:           r.KnowledgeTitle,
		})
	}
	return out
}

func summarizeAgentTools(steps []types.AgentStep) *EvalToolCallsSummary {
	summary := &EvalToolCallsSummary{ToolNames: []string{}}
	seen := make(map[string]struct{})
	for _, st := range steps {
		for _, tc := range st.ToolCalls {
			summary.TotalCalls++
			if tc.Result == nil || !tc.Result.Success {
				summary.FailedCalls++
			}
			if tc.Name != "" {
				if _, ok := seen[tc.Name]; !ok {
					seen[tc.Name] = struct{}{}
					summary.ToolNames = append(summary.ToolNames, tc.Name)
				}
			}
		}
	}
	return summary
}

func dedupNonEmpty(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

type evalTurnFeedbackRow struct {
	TenantID        uint64
	TurnID          string
	SessionID       string
	UserMessageID   string
	FeedbackVersion uint64
	Payload         string
	Feedback        string
	UpdatedAt       time.Time
}

type evalStoredVote struct {
	Vote    int       `json:"vote"`
	Reason  string    `json:"reason"`
	EventID string    `json:"event_id"`
	EventAt time.Time `json:"event_at"`
}

func (v evalStoredVote) isLaterThan(other evalStoredVote) bool {
	return v.EventAt.After(other.EventAt) || (v.EventAt.Equal(other.EventAt) && v.EventID > other.EventID)
}

func summarizeStoredFeedback(raw string, version uint64, updatedAt time.Time) *EvalAnswerFeedbackSummary {
	if version == 0 || raw == "" || raw == "{}" || raw == "null" {
		return nil
	}
	var states map[string]evalStoredVote
	if err := json.Unmarshal([]byte(raw), &states); err != nil || len(states) == 0 {
		return nil
	}
	var (
		likes, dislikes      int
		latest, latestReason evalStoredVote
		hasLatest            bool
	)
	for _, v := range states {
		switch v.Vote {
		case 1:
			likes++
		case -1:
			dislikes++
			if v.Reason = strings.TrimSpace(v.Reason); v.Reason != "" &&
				(latestReason.Reason == "" || v.isLaterThan(latestReason)) {
				latestReason = v
			}
		}
		if !hasLatest || v.isLaterThan(latest) {
			latest = v
			hasLatest = true
		}
	}
	return &EvalAnswerFeedbackSummary{
		Likes:           likes,
		Dislikes:        dislikes,
		LatestVote:      latest.Vote,
		LatestReason:    latestReason.Reason,
		FeedbackVersion: version,
		UpdatedAt:       updatedAt.UTC(),
	}
}

func readTurnFeedbackSummary(tx *gorm.DB, assistantMessageID string) *EvalAnswerFeedbackSummary {
	if assistantMessageID == "" || !evalCatalogHasTable(tx, "agent_statistics_turns") {
		return nil
	}
	var row evalTurnFeedbackRow
	err := tx.Table("agent_statistics_turns").
		Select("turn_id, feedback_version, feedback, updated_at").
		Where("turn_id = ? AND feedback_version > 0", assistantMessageID).
		Order("updated_at DESC").
		Limit(1).
		Take(&row).Error
	if err != nil {
		return nil
	}
	return summarizeStoredFeedback(row.Feedback, row.FeedbackVersion, row.UpdatedAt)
}

func extractTraceIDFromTraceparent(tp string) string {
	tp = strings.TrimSpace(tp)
	if parts := strings.Split(tp, "-"); len(parts) >= 4 {
		tp = parts[1]
	}
	id, err := trace.TraceIDFromHex(strings.ToLower(tp))
	if err != nil {
		return ""
	}
	return id.String()
}

func extractTraceIDFromPayloadOrExecCtx(rawPayload string, rawExecCtx string) string {
	if rawPayload != "" && rawPayload != "{}" {
		var p map[string]any
		if json.Unmarshal([]byte(rawPayload), &p) == nil {
			if tp, ok := p["langfuse_traceparent"].(string); ok {
				if tid := extractTraceIDFromTraceparent(tp); tid != "" {
					return tid
				}
			}
		}
	}
	if rawExecCtx != "" && rawExecCtx != "{}" {
		var ec struct {
			LangfuseTraceparent string `json:"langfuse_traceparent"`
		}
		if json.Unmarshal([]byte(rawExecCtx), &ec) == nil {
			return extractTraceIDFromTraceparent(ec.LangfuseTraceparent)
		}
	}
	return ""
}

// GetFeedbackEvents handles GET /api/v1/internal/eval/feedback-events?since=<RFC3339>&limit=<1..200>.
func (h *EvalContextHandler) GetFeedbackEvents(c *gin.Context) {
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
		major := strings.SplitN(reqVer, ".", 2)[0]
		if major != "1" {
			h.writeError(
				c,
				http.StatusBadRequest,
				"UNSUPPORTED_CONTRACT_VERSION",
				"Only contract major version 1.x is supported",
			)
			return
		}
	}

	var sinceTime time.Time
	if rawSince := strings.TrimSpace(c.Query("since")); rawSince != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawSince)
		if err != nil {
			parsed, err = time.Parse(time.RFC3339, rawSince)
		}
		if err != nil {
			h.writeError(c, http.StatusBadRequest, "INVALID_SINCE_TIMESTAMP", "since must be RFC3339 timestamp")
			return
		}
		sinceTime = parsed.UTC()
	}

	limit := 50
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 || n > maxEvalContextBatchSz {
			h.writeError(c, http.StatusBadRequest, "INVALID_BATCH_SIZE", "limit must be between 1 and 200")
			return
		}
		limit = n
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), evalReadTimeout)
	defer cancel()

	items := make([]EvalFeedbackEventItem, 0)
	runQueries := func(tx *gorm.DB) error {
		if !evalCatalogHasTable(tx, "agent_statistics_turns") {
			return nil
		}
		q := tx.Table("agent_statistics_turns").
			Select("tenant_id, turn_id, session_id, user_message_id, feedback_version, payload, feedback, updated_at").
			Where("feedback_version > 0")
		if !sinceTime.IsZero() {
			q = q.Where("updated_at >= ?", sinceTime)
		}
		var rows []evalTurnFeedbackRow
		if err := q.Order("updated_at ASC, turn_id ASC").Limit(limit).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}

		missingTraceMsgIDs := make([]string, 0)
		temp := make([]struct {
			row     evalTurnFeedbackRow
			summary *EvalAnswerFeedbackSummary
			traceID string
			channel string
		}, 0, len(rows))

		for _, r := range rows {
			sum := summarizeStoredFeedback(r.Feedback, r.FeedbackVersion, r.UpdatedAt)
			if sum == nil {
				continue
			}
			tid := extractTraceIDFromPayloadOrExecCtx(r.Payload, "")
			ch := "web"
			if r.Payload != "" {
				var pm map[string]any
				if json.Unmarshal([]byte(r.Payload), &pm) == nil {
					if cstr, ok := pm["channel"].(string); ok && cstr != "" {
						ch = cstr
					}
				}
			}
			if tid == "" && r.TurnID != "" {
				missingTraceMsgIDs = append(missingTraceMsgIDs, r.TurnID)
			}
			temp = append(temp, struct {
				row     evalTurnFeedbackRow
				summary *EvalAnswerFeedbackSummary
				traceID string
				channel string
			}{row: r, summary: sum, traceID: tid, channel: ch})
		}

		fallbackExecMap := make(map[string]string)
		if len(missingTraceMsgIDs) > 0 && evalCatalogHasTable(tx, "messages") {
			var msgRows []struct {
				ID               string
				ExecutionContext string
			}
			if err := tx.Table("messages").
				Select("id, execution_context").
				Where("id IN ?", dedupNonEmpty(missingTraceMsgIDs)).
				Find(&msgRows).Error; err == nil {
				for _, mr := range msgRows {
					fallbackExecMap[mr.ID] = mr.ExecutionContext
				}
			}
		}

		for _, item := range temp {
			tid := item.traceID
			if tid == "" {
				tid = extractTraceIDFromPayloadOrExecCtx("", fallbackExecMap[item.row.TurnID])
			}
			items = append(items, EvalFeedbackEventItem{
				AssistantMessageID: item.row.TurnID,
				UserMessageID:      item.row.UserMessageID,
				SessionID:          item.row.SessionID,
				TenantID:           strconv.FormatUint(item.row.TenantID, 10),
				TraceID:            tid,
				Channel:            item.channel,
				Likes:              item.summary.Likes,
				Dislikes:           item.summary.Dislikes,
				LatestVote:         item.summary.LatestVote,
				Reason:             item.summary.LatestReason,
				FeedbackVersion:    item.summary.FeedbackVersion,
				UpdatedAt:          item.summary.UpdatedAt,
			})
		}
		return nil
	}

	var dbErr error
	if h.db.Dialector.Name() == "postgres" {
		dbErr = h.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL statement_timeout = '3000ms'").Error; err != nil {
				return err
			}
			return runQueries(tx)
		}, &sql.TxOptions{ReadOnly: true})
	} else {
		dbErr = runQueries(h.db.WithContext(ctx))
	}

	if dbErr != nil {
		code := "INTERNAL_DB_ERROR"
		if errors.Is(dbErr, context.DeadlineExceeded) {
			code = "DB_TIMEOUT"
		}
		h.writeError(c, http.StatusInternalServerError, code, dbErr.Error())
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"contract_version": evalContractVersion,
		"items":            items,
	})
}

func extractAgentStepWikiPageIDs(steps []types.AgentStep) []string {
	out := make([]string, 0, 8)
	seen := make(map[string]struct{}, 8)
	appendID := func(raw string) {
		pid := strings.TrimSpace(raw)
		if pid == "" || len(out) >= maxEvalContextBatchSz {
			return
		}
		if _, dup := seen[pid]; !dup {
			seen[pid] = struct{}{}
			out = append(out, pid)
		}
	}
	for _, step := range steps {
		for _, tc := range step.ToolCalls {
			if tc.Result == nil || len(tc.Result.Data) == 0 {
				continue
			}
			if direct, ok := tc.Result.Data["wiki_page_ids"].([]interface{}); ok {
				for _, elem := range direct {
					if s, ok := elem.(string); ok {
						appendID(s)
					}
				}
			}
			for _, key := range []string{"pages", "results", "wiki_pages"} {
				arr, ok := tc.Result.Data[key].([]interface{})
				if !ok {
					continue
				}
				for _, elem := range arr {
					if m, ok := elem.(map[string]interface{}); ok {
						if pid, _ := m["wiki_page_id"].(string); pid != "" {
							appendID(pid)
						}
					}
				}
			}
		}
	}
	return out
}
