package handler

import (
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

type evalPromptInvalidateRequest struct {
	TenantID      string   `json:"tenant_id"`
	AgentID       string   `json:"agent_id"`
	PromptNames   []string `json:"prompt_names"`
	InvalidateAll bool     `json:"invalidate_all"`
}

// InvalidatePrompts handles POST /api/v1/internal/eval/prompts/invalidate.
// Mounted outside Auth and Langfuse GinMiddleware so cache invalidations
// require Bearer EVAL_INTERNAL_TOKEN (>= 32 chars) and emit zero OTel traces.
func (h *EvalContextHandler) InvalidatePrompts(c *gin.Context) {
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

	var req evalPromptInvalidateRequest
	if c.Request.Body != nil {
		if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
			h.writeError(c, http.StatusBadRequest, "INVALID_JSON", "Malformed JSON body")
			return
		}
	}

	if req.InvalidateAll {
		evicted := langfuse.InvalidateProductionPromptCache()
		c.JSON(http.StatusOK, gin.H{
			"contract_version": evalContractVersion,
			"invalidate_all":   true,
			"evicted_entries":  evicted,
			"prompt_names":     []string{},
		})
		return
	}

	seen := make(map[string]struct{})
	names := make([]string, 0, len(req.PromptNames)+2)
	addName := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || len(trimmed) > 255 {
			return
		}
		if _, dup := seen[trimmed]; !dup {
			seen[trimmed] = struct{}{}
			names = append(names, trimmed)
		}
	}
	for _, p := range req.PromptNames {
		addName(p)
	}
	var evicted int
	tid, err := strconv.ParseUint(strings.TrimSpace(req.TenantID), 10, 64)
	aid := strings.TrimSpace(req.AgentID)
	switch {
	case len(names) > 0:
		evicted = langfuse.InvalidateProductionPromptCache(names...)
	case len(req.PromptNames) == 0 && err == nil && tid != 0 && (req.AgentID == "" || aid != ""):
		if aid != "" {
			addName(types.LangfuseAgentBusinessPromptName(tid, aid))
			addName(types.LangfuseAgentEnhancedPromptName(tid, aid))
		}
		evicted = langfuse.InvalidateProductionPromptCacheForTenant(tid, aid)
	default:
		h.writeError(
			c,
			http.StatusBadRequest,
			"MISSING_TARGET",
			"Provide prompt_names, tenant_id with optional agent_id, or invalidate_all=true",
		)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"contract_version": evalContractVersion,
		"invalidate_all":   false,
		"evicted_entries":  evicted,
		"prompt_names":     names,
	})
}
