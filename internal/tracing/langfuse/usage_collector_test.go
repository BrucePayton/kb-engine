package langfuse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

func TestTokenUsageFromTypesPreventsCacheAndReasoningDoubleCounting(t *testing.T) {
	u := &types.TokenUsage{
		PromptTokens:     43926,
		CompletionTokens: 1044,
		TotalTokens:      44970,
		CacheReadTokens:  38912,
		CacheWriteTokens: 0,
		CacheMissTokens:  5014,
		ReasoningTokens:  244,
	}

	got := TokenUsageFromTypes(u)
	if got == nil {
		t.Fatal("expected non-nil TokenUsage")
	}
	if got.Input != 5014 {
		t.Fatalf("expected non-cached Input=5014, got %d", got.Input)
	}
	if got.CacheRead != 38912 {
		t.Fatalf("expected CacheRead=38912, got %d", got.CacheRead)
	}
	if got.Input+got.CacheRead+got.CacheWrite != u.PromptTokens {
		t.Fatalf("additive input mismatch: %d != %d", got.Input+got.CacheRead+got.CacheWrite, u.PromptTokens)
	}
	if got.Output != 800 || got.OutputReasoning != 244 {
		t.Fatalf("expected Output=800 OutputReasoning=244, got %d / %d", got.Output, got.OutputReasoning)
	}
	if got.Total != 44970 {
		t.Fatalf("expected Total=44970, got %d", got.Total)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if _, exists := m["cache_miss_input_tokens"]; exists {
		t.Fatal("cache_miss_input_tokens must not be emitted to Langfuse usage_details")
	}
	if _, exists := m["unit"]; exists {
		t.Fatal("non-numeric unit key must not be emitted to Langfuse usage_details")
	}
}

func TestUsageCollectorAccumulatesProviderUsage(t *testing.T) {
	ctx, col := WithUsageCollector(context.Background())
	if col.Snapshot() != nil {
		t.Fatal("expected nil snapshot before any observation")
	}

	ObserveUsage(ctx, &types.TokenUsage{PromptTokens: 120, TotalTokens: 120})
	ObserveUsage(ctx, &types.TokenUsage{PromptTokens: 80, CompletionTokens: 30, TotalTokens: 110, ReasoningTokens: 10})

	snap := col.Snapshot()
	if snap == nil {
		t.Fatal("expected non-nil snapshot")
	}
	if snap.Input != 200 || snap.Output != 20 || snap.OutputReasoning != 10 || snap.Total != 230 {
		t.Fatalf("unexpected accumulated snapshot: %+v", snap)
	}
}

func TestShouldTraceCoversNewlyAddedRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		method string
		route  string
		reqURL string
		want   bool
	}{
		{http.MethodPost, "/api/v1/embed/:channel_id/knowledge-chat/:session_id", "/api/v1/embed/ch1/knowledge-chat/s1", true},
		{http.MethodPost, "/api/v1/embed/:channel_id/agent-chat/:session_id", "/api/v1/embed/ch1/agent-chat/s1", true},
		{http.MethodPost, "/api/v1/knowledge/batch-reparse", "/api/v1/knowledge/batch-reparse", true},
		{http.MethodPost, "/api/v1/knowledge-bases/:id/wiki/build", "/api/v1/knowledge-bases/kb1/wiki/build", true},
		{http.MethodPost, "/api/v1/knowledge-bases/:id/profile/generate", "/api/v1/knowledge-bases/kb1/profile/generate", true},
		{http.MethodPost, "/api/v1/knowledge-bases/:id/prompt-strategy/refresh", "/api/v1/knowledge-bases/kb1/prompt-strategy/refresh", true},
		{http.MethodPost, "/api/v1/agents/:id/prompt-refresh", "/api/v1/agents/a1/prompt-refresh", true},
		{http.MethodPost, "/api/v1/knowledge-bases/:id/hybrid-search", "/api/v1/knowledge-bases/kb1/hybrid-search", true},
		{http.MethodPost, "/api/v1/memory/consolidate", "/api/v1/memory/consolidate", true},
		{http.MethodPost, "/api/v1/models/:id/debug", "/api/v1/models/m1/debug", true},
		{http.MethodPost, "/api/v1/mcp-services/:id/usage-instructions/generate", "/api/v1/mcp-services/s1/usage-instructions/generate", true},
		{http.MethodPost, "/api/v1/sessions/:session_id/attachments", "/api/v1/sessions/s1/attachments", true},
		{http.MethodPost, "/api/v1/internal/eval/context-batch", "/api/v1/internal/eval/context-batch", false},
	}

	for _, tc := range cases {
		r := gin.New()
		var got bool
		r.Handle(tc.method, tc.route, func(c *gin.Context) {
			got = shouldTrace(c)
			c.Status(http.StatusOK)
		})
		req := httptest.NewRequest(tc.method, tc.reqURL, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if got != tc.want {
			t.Errorf("%s %s: shouldTrace=%v, want %v", tc.method, tc.route, got, tc.want)
		}
	}
}
