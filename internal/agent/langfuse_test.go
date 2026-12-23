package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestBuildToolSpanInputKeepsModelAndResolvedArguments(t *testing.T) {
	tc := types.LLMToolCall{
		ID: "call-1",
		Function: types.FunctionCall{
			Name:      "wiki_read_page",
			Arguments: `{"knowledge_base_id":"kb-real","slugs":["summary/uuid"]}`,
		},
		ModelArguments:     `{"knowledge_base_id":"b1","slugs":["res://0001"]}`,
		ArgumentResolution: "resolved",
	}
	resolved := map[string]any{
		"knowledge_base_id": "kb-real",
		"slugs":             []interface{}{"summary/uuid"},
	}
	got := buildToolSpanInput(tc, resolved, false)

	if !reflect.DeepEqual(got["model_arguments"], map[string]interface{}{
		"knowledge_base_id": "b1",
		"slugs":             []interface{}{"res://0001"},
	}) {
		t.Fatalf("model_arguments = %#v", got["model_arguments"])
	}
	if !reflect.DeepEqual(got["resolved_arguments"], resolved) {
		t.Fatalf("resolved_arguments = %#v", got["resolved_arguments"])
	}
	if got["argument_resolution"] != "resolved" {
		t.Fatalf("argument_resolution = %#v", got["argument_resolution"])
	}
}

func TestBuildToolSpanInputRedactsBothArgumentViews(t *testing.T) {
	tc := types.LLMToolCall{
		ID:                 "call-sensitive",
		Function:           types.FunctionCall{Arguments: `{"sql":"select secret","knowledge_base_id":"kb-real"}`},
		ModelArguments:     `{"sql":"select secret","knowledge_base_id":"b1"}`,
		ArgumentResolution: "resolved",
		UnresolvedHandles:  []string{"d99"},
	}
	got := buildToolSpanInput(tc, map[string]any{"sql": "select secret", "knowledge_base_id": "kb-real"}, true)

	if _, ok := got["model_arguments"]; ok {
		t.Fatal("sensitive model arguments leaked")
	}
	if _, ok := got["resolved_arguments"]; ok {
		t.Fatal("sensitive resolved arguments leaked")
	}
	wantKeys := []string{"knowledge_base_id", "sql"}
	if !reflect.DeepEqual(got["model_arg_keys"], wantKeys) || !reflect.DeepEqual(got["resolved_arg_keys"], wantKeys) {
		t.Fatalf("redacted keys = model:%v resolved:%v", got["model_arg_keys"], got["resolved_arg_keys"])
	}
	if got["unresolved_handle_count"] != 1 {
		t.Fatalf("unresolved_handle_count = %#v", got["unresolved_handle_count"])
	}
}

// TestTruncateForLangfuse verifies rune-aware truncation.
// We specifically check CJK and ASCII inputs to ensure the "…" marker is
// appended exactly once without splitting multi-byte characters.
func TestTruncateForLangfuse(t *testing.T) {
	cases := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{"empty", "", 10, ""},
		{"zero-budget", "abcdef", 0, "abcdef"},
		{"under-budget", "hello", 10, "hello"},
		{"at-budget", "hello", 5, "hello"},
		{"over-budget-ascii", "hello world", 5, "hello…"},
		{"over-budget-cjk", "你好世界测试", 3, "你好世…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateForLangfuse(tc.in, tc.n)
			if got != tc.want {
				t.Fatalf("truncateForLangfuse(%q, %d) = %q; want %q", tc.in, tc.n, got, tc.want)
			}
		})
	}
}

// TestArgKeysSorted ensures argKeys returns a deterministic (sorted) list so
// Langfuse span inputs diff cleanly across runs.
func TestArgKeysSorted(t *testing.T) {
	args := map[string]any{"zeta": 1, "alpha": 2, "mu": 3}
	got := argKeys(args)
	want := []string{"alpha", "mu", "zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argKeys order = %v; want %v", got, want)
	}
}

// TestDataKeysSorted mirrors TestArgKeysSorted for tool result Data maps.
func TestDataKeysSorted(t *testing.T) {
	data := map[string]interface{}{"z": nil, "a": nil, "m": nil}
	got := dataKeys(data)
	want := []string{"a", "m", "z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dataKeys order = %v; want %v", got, want)
	}
}

// TestFinishToolSpanNilSafe is a regression check: callers always invoke
// finishToolSpan unconditionally (Langfuse is may-be-disabled) so a nil span
// must not panic.
func TestFinishToolSpanNilSafe(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("finishToolSpan panicked on nil span: %v", r)
		}
	}()
	finishToolSpan(nil, types.ToolCall{}, errors.New("boom"), 123)
	finishToolSpan(nil, types.ToolCall{Result: &types.ToolResult{Success: true}}, nil, 0)
}

// TestIterOutcomeString locks in the string labels that surface in Langfuse
// span outputs so dashboards built on those values don't silently break.
func TestIterOutcomeString(t *testing.T) {
	cases := []struct {
		o    iterOutcome
		want string
	}{
		{iterOutcomeNext, "next"},
		{iterOutcomeContinue, "continue"},
		{iterOutcomeBreak, "break"},
		{iterOutcome(42), "unknown"},
	}
	for _, tc := range cases {
		if got := tc.o.String(); got != tc.want {
			t.Errorf("iterOutcome(%d).String() = %q; want %q", tc.o, got, tc.want)
		}
	}
}

// TestTruncateRunesEngine verifies the engine-local rune truncator (separate
// budget from act.go's helper) behaves identically for the common cases.
func TestTruncateRunesEngine(t *testing.T) {
	if got := truncateRunes("abcde", 3); got != "abc…" {
		t.Fatalf("truncateRunes short = %q; want %q", got, "abc…")
	}
	if got := truncateRunes("abc", 10); got != "abc" {
		t.Fatalf("truncateRunes under-budget = %q; want abc", got)
	}
	if got := truncateRunes("", 10); got != "" {
		t.Fatalf("truncateRunes empty = %q; want empty", got)
	}
}

func TestExtractToolDataChunkIDs_PreservesOrderAndDeduplicates(t *testing.T) {
	t.Run("search_results", func(t *testing.T) {
		data := map[string]interface{}{
			"results": nil,
			"search_results": []*types.SearchResult{
				{ID: "z", Score: 0.2}, nil, {ID: "a", Score: 0.9}, {ID: "z"}, {},
			},
		}
		require.Equal(t, []string{"z", "a"}, extractToolDataChunkIDs(data))
	})
	t.Run("map_slice", func(t *testing.T) {
		data := map[string]interface{}{
			"chunks": []map[string]interface{}{
				{"chunk_id": "z", "id": "ignored"},
				nil,
				{"id": "a"},
				{"chunk_id": "z"},
				{"chunk_id": 5},
				{"id": "m"},
			},
		}
		require.Equal(t, []string{"z", "a", "m"}, extractToolDataChunkIDs(data))
	})
}

func TestFinishAgentSpan_ExportsOrderedKnowledgeRefs(t *testing.T) {
	t.Run("eight output keys", func(t *testing.T) { testAgentSpanExport(t, false) })
	t.Run("wiki read metrics", func(t *testing.T) { testAgentSpanExport(t, true) })
}

type spanExportTransport http.HandlerFunc

func (serve spanExportTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	recorder := httptest.NewRecorder()
	serve(recorder, r)
	return recorder.Result(), nil
}

func testAgentSpanExport(t *testing.T, wiki bool) {
	var mu sync.Mutex
	var outputs, metadata []string
	transport := spanExportTransport(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var batch collector.ExportTraceServiceRequest
		if err != nil || proto.Unmarshal(body, &batch) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, resource := range batch.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					if span.Name != "agent.execute" {
						continue
					}
					for _, attr := range span.Attributes {
						if attr.Key == "langfuse.observation.output" {
							outputs = append(outputs, attr.Value.GetStringValue())
						} else if attr.Key == "langfuse.observation.metadata" {
							metadata = append(metadata, attr.Value.GetStringValue())
						}
					}
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	manager, err := langfuse.Init(langfuse.Config{
		Enabled: true, Host: "http://collector.test", HTTPClient: &http.Client{Transport: transport}, PublicKey: "fixture-public", SecretKey: "fixture-secret",
		FlushAt: 8, FlushInterval: time.Hour, QueueSize: 16, RequestTimeout: time.Second, SampleRate: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Shutdown(context.Background())) })
	ctx := langfuse.WithBatchExport(context.Background())
	ctx, root := manager.StartTrace(ctx, langfuse.TraceOptions{Name: "agent-turn"})
	_, span := manager.StartChildSpan(ctx, langfuse.SpanOptions{Name: "agent.execute"})
	state := &types.AgentState{
		CurrentRound: 2,
		RoundSteps:   []types.AgentStep{{ToolCalls: []types.ToolCall{{Name: "search"}}}},
		KnowledgeRefs: []*types.SearchResult{
			{ID: "chunk-z", KnowledgeID: "doc-z", Score: 0.1},
			nil,
			{ID: "chunk-a", KnowledgeID: "doc-a", Score: 0.9},
			{ID: "chunk-z", KnowledgeID: "doc-z"},
			{ID: "chunk-m", KnowledgeID: "doc-z"},
		},
		IsComplete:  true,
		FinalAnswer: "Answer",
	}
	if wiki {
		read := func(truncated any) types.ToolCall {
			return types.ToolCall{Name: "wiki_read_page", Result: &types.ToolResult{Success: true, Data: map[string]any{
				"pages":           []any{map[string]any{"wiki_page_id": "id-a", "slug": "a"}, map[string]any{"wiki_page_id": "id-b", "slug": "b"}},
				"truncated_slugs": truncated,
			}}}
		}
		state.RoundSteps = []types.AgentStep{
			{ToolCalls: []types.ToolCall{{Name: "wiki_search", Result: &types.ToolResult{Success: true, Data: map[string]any{"wiki_page_ids": []string{"id-a"}}}}, read([]string{"b", "b"})}},
			{ToolCalls: []types.ToolCall{read([]any{"a", "b", ""}), {Name: "wiki_read_page", Result: &types.ToolResult{Success: false}}}},
		}
		state.TurnUsage = types.TokenUsage{PromptTokens: 23, CompletionTokens: 7, ReasoningTokens: 3}
	}
	finishAgentSpan(span, state, nil)
	root.Finish(nil, nil)
	flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, manager.ForceFlush(flushCtx))
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, outputs, 1)
	require.Len(t, metadata, 1)
	if wiki {
		require.JSONEq(t, `{"rounds":2,"steps":2,"tool_calls":4,"complete":true,"final_answer_len":6,"final_answer":"Answer",
 "chunk_ids":["chunk-z","chunk-a","chunk-m"],"knowledge_ids":["doc-z","doc-a"],"wiki_page_ids":["id-a","id-b"]}`, outputs[0])
		require.JSONEq(t, `{"rounds":2,"steps":2,"tool_calls":4,"complete":true,
 "eval.agent_iterations":2,"eval.tool_calls_total":4,"eval.tool_calls_failed":1,"eval.wiki_search_calls":1,"eval.wiki_read_calls":3,
 "eval.repeated_slug_reads":2,"eval.wiki_truncated_slugs":["b","a"],"eval.qa_prompt_tokens":23,"eval.qa_completion_tokens":7,"eval.qa_reasoning_tokens":3}`, metadata[0])
		return
	}
	require.JSONEq(t, `{
		"rounds":2,"steps":1,"tool_calls":1,"complete":true,"final_answer_len":6,"final_answer":"Answer",
		"chunk_ids":["chunk-z","chunk-a","chunk-m"],"knowledge_ids":["doc-z","doc-a"]
	}`, outputs[0])
}
