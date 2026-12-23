package langfuse

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
)

// HTTPErrorCodeKey carries an application error code without capturing response bodies.
const HTTPErrorCodeKey = "langfuse.http.error_code"

// GinMiddleware returns a Gin handler that opens a Langfuse trace for each
// incoming request that hits a traced path. The trace is auto-finished when
// the handler chain returns; individual LLM calls inside the handler attach
// their generations to this trace via the request context.
//
// Only paths matching shouldTrace are traced — static assets, health checks,
// polling endpoints, and /api/v1/internal/eval/* are excluded.
func GinMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		mgr := GetManager()
		if !mgr.Enabled() || !shouldTrace(c) {
			c.Next()
			return
		}

		ctx := c.Request.Context()
		evalEnvOverride := resolveAuthorizedEvalEnvironment(c)
		if batchExportRoute(c.Request.Method, c.FullPath()) || evalEnvOverride != "" {
			ctx = WithBatchExport(ctx)
		}
		if evalEnvOverride != "" {
			ctx = WithEnvironmentOverride(ctx, evalEnvOverride)
		}
		// Extract a W3C traceparent from the incoming request so the WeKnora
		// trace inherits the upstream caller's trace id (e.g. sop3 or
		// kb-engine-eval offline regression).
		ctx = propagator.Extract(ctx, propagation.HeaderCarrier(c.Request.Header))
		userID := extractUserID(ctx)
		sessionID := extractSessionID(c)

		opts := TraceOptions{
			Name:      c.Request.Method + " " + c.FullPath(),
			UserID:    userID,
			SessionID: sessionID,
			Metadata: map[string]interface{}{
				"http.method": c.Request.Method,
				"http.path":   c.FullPath(),
				"http.query":  c.Request.URL.RawQuery,
			},
			Tags:        []string{"http", strings.ToLower(c.Request.Method)},
			Environment: evalEnvOverride,
		}
		if rid, ok := types.RequestIDFromContext(ctx); ok {
			opts.Metadata["request_id"] = rid
		}
		for _, param := range []struct{ route, field string }{
			{"knowledgeBaseId", "knowledge_base_id"},
			{"process_job_id", "process_job_id"},
			{"generationId", "generation_id"},
		} {
			if value := c.Param(param.route); value != "" {
				opts.Metadata[param.field] = value
			}
		}
		mergeMetadataHeader(opts.Metadata, c.Request.Header.Get(langfuseMetadataHeader))

		newCtx, trace := mgr.StartTrace(ctx, opts)
		c.Request = c.Request.WithContext(newCtx)

		c.Next()

		output := map[string]interface{}{
			"status":        c.Writer.Status(),
			"response.size": c.Writer.Size(),
		}
		code := c.GetString(HTTPErrorCodeKey)
		if code != "" {
			output["error_code"] = code
		}
		if c.Writer.Status() >= http.StatusBadRequest && trace.span != nil {
			if code == "" {
				code = http.StatusText(c.Writer.Status())
			}
			trace.span.SetStatus(codes.Error, code)
		}
		// QA handlers record {answer, references, is_fallback} via SetOutput so
		// Langfuse annotation queues show the turn; other routes keep the
		// legacy {status, response.size} output.
		status := c.Writer.Status()
		trace.finish(output, nil, func(handlerOutput map[string]json.RawMessage) {
			handlerOutput["http_status"] = json.RawMessage(strconv.Itoa(status))
			if code != "" {
				handlerOutput["error_code"], _ = json.Marshal(code)
			}
		})
	}
}

// langfuseMetadataHeader is the request header carrying caller-defined JSON
// key/value pairs that are merged into the Langfuse trace metadata.
const langfuseMetadataHeader = "X-Langfuse-Metadata"

const (
	maxLangfuseMetadataHeaderBytes = 4 << 10 // 4 KiB raw header budget
	maxLangfuseMetadataHeaderKeys  = 32
)

func mergeMetadataHeader(md map[string]interface{}, raw string) {
	if md == nil || strings.TrimSpace(raw) == "" {
		return
	}
	if len(raw) > maxLangfuseMetadataHeaderBytes {
		return
	}
	var extra map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &extra); err != nil {
		return
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	merged := 0
	for _, k := range keys {
		if merged >= maxLangfuseMetadataHeaderKeys {
			break
		}
		if _, exists := md[k]; !exists && isScalarMetadataValue(extra[k]) {
			md[k] = extra[k]
			merged++
		}
	}
}

func isScalarMetadataValue(v interface{}) bool {
	switch v.(type) {
	case string, float64, bool:
		return true
	default:
		return false
	}
}

func shouldTrace(c *gin.Context) bool {
	if c != nil && c.Request != nil && c.Request.URL != nil &&
		strings.HasPrefix(c.Request.URL.Path, "/api/v1/internal/eval") {
		return false
	}
	path := c.FullPath()
	if path == "" || strings.HasPrefix(path, "/api/v1/internal/eval") {
		return false
	}
	method := c.Request.Method
	if batchExportRoute(method, path) {
		return true
	}
	// Online inference
	switch {
	case strings.HasPrefix(path, "/api/v1/knowledge-chat"),
		strings.HasPrefix(path, "/api/v1/agent-chat"),
		strings.HasPrefix(path, "/api/v1/knowledge-search"),
		strings.HasPrefix(path, "/api/v1/sessions") && strings.Contains(path, "generate_title"),
		strings.HasPrefix(path, "/api/v1/initialization/remote/check"),
		strings.HasPrefix(path, "/api/v1/initialization/embedding/test"),
		strings.HasPrefix(path, "/api/v1/initialization/rerank/check"),
		strings.HasPrefix(path, "/api/v1/initialization/asr/check"),
		strings.HasPrefix(path, "/api/v1/initialization/multimodal/test"),
		strings.HasPrefix(path, "/api/v1/initialization/extract/"),
		strings.HasPrefix(path, "/api/v1/evaluation"):
		return true
	}
	// Ingestion (all POST/PUT that enqueue LLM-backed async work)
	if method == "POST" || method == "PUT" {
		switch {
		case strings.Contains(path, "/knowledge-bases/") && strings.Contains(path, "/knowledge/"):
			return true
		case strings.HasPrefix(path, "/api/v1/knowledge/") &&
			(strings.HasSuffix(path, "/reparse") ||
				strings.HasSuffix(path, "/batch-reparse") ||
				strings.HasSuffix(path, "/move") ||
				strings.Contains(path, "/manual/")):
			return true
		case path == "/api/v1/knowledge-bases/copy" ||
			strings.HasSuffix(path, "/profile/generate") ||
			strings.HasSuffix(path, "/prompt-strategy/refresh") ||
			strings.HasSuffix(path, "/prompt-refresh") ||
			strings.HasSuffix(path, "/hybrid-search") ||
			strings.HasSuffix(path, "/faq/search"):
			return true
		case strings.Contains(path, "/faq/entries") ||
			strings.Contains(path, "/faq/entry") ||
			strings.Contains(path, "/faq/import"):
			return true
		case strings.Contains(path, "/wiki/auto-fix") ||
			strings.Contains(path, "/wiki/rebuild-links") ||
			strings.HasSuffix(path, "/wiki/build") ||
			strings.HasSuffix(path, "/wiki/enable") ||
			strings.HasPrefix(path, "/api/v1/wiki/"):
			return true
		case strings.HasPrefix(path, "/api/v1/memory/"):
			return true
		case strings.HasSuffix(path, "/debug") && strings.HasPrefix(path, "/api/v1/models/") ||
			strings.HasSuffix(path, "/usage-instructions/generate") ||
			strings.HasSuffix(path, "/attachments"):
			return true
		case strings.HasPrefix(path, "/api/v1/chunks/") && method == "PUT":
			return true
		case strings.Contains(path, "/datasource/") && strings.HasSuffix(path, "/sync"):
			return true
		}
	}
	return false
}

func batchExportRoute(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	switch {
	case strings.HasPrefix(path, "/api/v1/embed/") &&
		(strings.Contains(path, "/agent-chat/") || strings.Contains(path, "/knowledge-chat/")):
		return true
	default:
		return false
	}
}

func extractUserID(ctx context.Context) string {
	if v, ok := ctx.Value(types.UserIDContextKey).(string); ok && v != "" {
		return v
	}
	if v, ok := ctx.Value(types.TenantIDContextKey).(uint64); ok && v != 0 {
		return "tenant:" + strconv.FormatUint(v, 10)
	}
	return ""
}

func extractSessionID(c *gin.Context) string {
	if v := c.Param("session_id"); v != "" {
		return v
	}
	if v := c.Param("id"); v != "" && strings.Contains(c.FullPath(), "/sessions/") {
		return v
	}
	return ""
}

var evalEnvNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// IsAuthorizedCIEvalRequest reports whether the HTTP request carries a valid
// X-Eval-Internal-Token matching EVAL_INTERNAL_TOKEN (>= 32 chars) AND
// explicitly declares X-Eval-Environment: ci-eval.
func IsAuthorizedCIEvalRequest(c *gin.Context) bool {
	if c == nil {
		return false
	}
	return resolveAuthorizedEvalEnvironment(c) == "ci-eval"
}

func resolveAuthorizedEvalEnvironment(c *gin.Context) string {
	reqEnv := strings.TrimSpace(c.GetHeader("X-Eval-Environment"))
	if reqEnv == "" || !evalEnvNameRe.MatchString(reqEnv) {
		return ""
	}
	expected := strings.TrimSpace(os.Getenv("EVAL_INTERNAL_TOKEN"))
	if utf8.RuneCountInString(expected) < 32 {
		return ""
	}
	provided := strings.TrimSpace(c.GetHeader("X-Eval-Internal-Token"))
	if len(provided) != len(expected) {
		return ""
	}
	if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
		return ""
	}
	return reqEnv
}
