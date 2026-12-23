package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const invalidatePath = "/api/v1/internal/eval/prompts/invalidate"

func requestInvalidation(t *testing.T, token, auth, version, body string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("EVAL_INTERNAL_TOKEN", token)
	router := gin.New()
	router.POST(invalidatePath, NewEvalContextHandlerFromEnv(&gorm.DB{}).InvalidatePrompts)
	req := httptest.NewRequest(http.MethodPost, invalidatePath, strings.NewReader(body))
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Eval-Contract-Version", version)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestEvalPromptInvalidateGuards(t *testing.T) {
	token := strings.Repeat("x", 32)
	auth := "Bearer " + token
	const flush = `{"invalidate_all":true}`
	for _, tc := range []struct {
		name, token, auth, version, body string
		status                           int
		code                             string
	}{
		{"disabled", "", auth, "", flush, 404, ""},
		{"short", token[:31], auth, "", flush, 404, ""},
		{"unicode short", strings.Repeat("问", 31), auth, "", flush, 404, ""},
		{"missing bearer", token, "", "", flush, 401, "UNAUTHORIZED"},
		{"wrong scheme", token, "Basic " + token, "", flush, 401, "UNAUTHORIZED"},
		{"wrong bearer", token, "Bearer " + strings.Repeat("y", 32), "2.0", "{", 401, "UNAUTHORIZED"},
		{"contract", token, auth, "2.0", flush, 400, "UNSUPPORTED_CONTRACT_VERSION"},
		{"malformed", token, auth, "", "{", 400, "INVALID_JSON"},
		{"empty", token, auth, "", "", 400, "MISSING_TARGET"},
		{"no target", token, auth, "", "{}", 400, "MISSING_TARGET"},
		{"agent alone", token, auth, "", `{"agent_id":"a"}`, 400, "MISSING_TARGET"},
		{"invalid tenant", token, auth, "", `{"tenant_id":"0"}`, 400, "MISSING_TARGET"},
		{"blank names", token, auth, "", `{"tenant_id":"7","prompt_names":[" "]}`, 400, "MISSING_TARGET"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := requestInvalidation(t, tc.token, tc.auth, tc.version, tc.body)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status == 404 {
				require.Empty(t, w.Header().Get("X-Eval-Contract-Version"))
				return
			}
			require.Equal(t, "1.0", w.Header().Get("X-Eval-Contract-Version"))
			var result struct{ Error struct{ Code string } }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, tc.code, result.Error.Code)
		})
	}
}

func TestEvalPromptInvalidateEvictsOnlyRequestedEntries(t *testing.T) {
	token := strings.Repeat("x", 32)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.HasSuffix(r.URL.Path, "/enhanced") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"prompt":"body","version":1}`)
	}))
	defer server.Close()
	cfg := langfuse.Config{Host: server.URL, PublicKey: "pk", SecretKey: "sk"}
	names := []string{
		"weknora/t7/agent/a/business", "weknora/t7/agent/a/enhanced",
		"weknora/t7/agent/ab/business", "weknora/t70/agent/a/business",
	}
	for _, tc := range []struct {
		name, body string
		evict      []bool
	}{
		{"names", `{"prompt_names":[" weknora/t7/agent/a/enhanced ","weknora/t7/agent/a/enhanced"]}`, []bool{false, true, false, false}},
		{"names with scope", `{"tenant_id":"7","agent_id":"a","prompt_names":["weknora/t7/agent/a/business"]}`, []bool{true, false, false, false}},
		{"agent", `{"tenant_id":"7","agent_id":"a"}`, []bool{true, true, false, false}},
		{"tenant", `{"tenant_id":"7"}`, []bool{true, true, true, false}},
		{"all", `{"invalidate_all":true}`, []bool{true, true, true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			langfuse.InvalidateProductionPromptCache()
			defer langfuse.InvalidateProductionPromptCache()
			fetch := func(name string) {
				rec, found, err := langfuse.FetchProductionPromptCached(t.Context(), cfg, name)
				require.NoError(t, err)
				require.Equal(t, !strings.HasSuffix(name, "/enhanced"), found)
				require.Equal(t, found, rec != nil)
			}
			count := 0
			for i, name := range names {
				fetch(name)
				if tc.evict[i] {
					count++
				}
			}
			w := requestInvalidation(t, token, "Bearer "+token, "1.1", tc.body)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Equal(t, "1.0", w.Header().Get("X-Eval-Contract-Version"))
			var result map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.Equal(t, float64(count), result["evicted_entries"])
			require.Equal(t, "1.0", result["contract_version"])
			require.Equal(t, tc.name == "all", result["invalidate_all"])
			if tc.name == "names" {
				require.Equal(t, []any{names[1]}, result["prompt_names"])
			}
			for i, name := range names {
				before := calls.Load()
				fetch(name)
				require.Equal(t, tc.evict[i], calls.Load() != before, name)
			}
		})
	}
}
