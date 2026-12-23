package langfuse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func rootSpan(t *testing.T, exp *tracetest.InMemoryExporter) tracetest.SpanStub {
	t.Helper()
	for _, s := range exp.GetSpans() {
		if spanType(s) == obsTypeTrace {
			return s
		}
	}
	t.Fatal("no root span exported")
	return tracetest.SpanStub{}
}

func decodeAttr(t *testing.T, s tracetest.SpanStub, key string) map[string]interface{} {
	t.Helper()
	raw := spanAttr(s.Attributes, key)
	require.NotEmpty(t, raw, "attribute %s missing", key)
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(raw), &out))
	return out
}

func TestTraceSetInputOutput_MirrorsTraceAndObservationAttrs(t *testing.T) {
	m, exp := newTestManager(t)
	ctx, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	require.True(t, IsTraceRecording(ctx))

	SetTraceInputFromContext(ctx, BuildQAInput("what is x?", "rag", "web", nil, "agent-1"))
	SetTraceOutputFromContext(ctx, BuildQAOutput("x is y", []TraceReference{{Title: "Doc", KnowledgeID: "k1", ChunkID: "c1"}}, true))
	tr.Finish(map[string]interface{}{"status": 200, "response.size": 10}, nil)

	root := rootSpan(t, exp)
	for _, key := range []string{attrTraceInput, attrObsInput} {
		in := decodeAttr(t, root, key)
		require.Equal(t, "what is x?", in["query"])
		require.Equal(t, "rag", in["qa_mode"])
		require.Equal(t, "web", in["channel"])
		require.Equal(t, "agent-1", in["agent_id"])
		require.Equal(t, []interface{}{}, in["knowledge_base_ids"])
	}
	for _, key := range []string{attrTraceOutput, attrObsOutput} {
		out := decodeAttr(t, root, key)
		require.Equal(t, "x is y", out["answer"])
		require.Equal(t, true, out["is_fallback"])
		require.NotContains(t, out, "response.size", "handler output must win over the fallback")
		refs := out["references"].([]interface{})
		require.Len(t, refs, 1)
		require.Equal(t, map[string]interface{}{"title": "Doc", "knowledge_id": "k1", "chunk_id": "c1"}, refs[0])
	}
}

func TestTraceFinish_FallsBackWithoutHandlerOutput(t *testing.T) {
	m, exp := newTestManager(t)
	_, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	tr.Finish(map[string]interface{}{"status": 202, "response.size": 3}, nil)
	out := decodeAttr(t, rootSpan(t, exp), attrObsOutput)
	require.Equal(t, float64(202), out["status"])
	require.Equal(t, float64(3), out["response.size"])
}

func TestTraceIO_TruncatesTo4000RunesAndCapsReferences(t *testing.T) {
	m, exp := newTestManager(t)
	ctx, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	long := strings.Repeat("中", 4500)
	refs := make([]TraceReference, 0, 25)
	for i := 0; i < 25; i++ {
		refs = append(refs, TraceReference{Title: strings.Repeat("t", 1000), KnowledgeID: "k", ChunkID: "c"})
	}
	SetTraceInputFromContext(ctx, BuildQAInput(long, "agent", "api", []string{"kb"}, ""))
	SetTraceOutputFromContext(ctx, map[string]interface{}{"answer": long, "references": refs, "is_fallback": false})
	tr.Finish(nil, nil)

	root := rootSpan(t, exp)
	in := decodeAttr(t, root, attrObsInput)
	require.Equal(t, TraceIOMaxRunes, utf8.RuneCountInString(in["query"].(string)))
	require.Equal(t, "", in["agent_id"])
	out := decodeAttr(t, root, attrObsOutput)
	require.Equal(t, TraceIOMaxRunes, utf8.RuneCountInString(out["answer"].(string)))
	gotRefs := out["references"].([]interface{})
	require.Len(t, gotRefs, TraceIOMaxReferences)
	require.LessOrEqual(t, utf8.RuneCountInString(gotRefs[0].(map[string]interface{})["title"].(string)), 256)

	require.Equal(t, "short", truncateIO("short", TraceIOMaxRunes))
	require.Equal(t, strings.Repeat("a", 4000), truncateIO(strings.Repeat("a", 4000), TraceIOMaxRunes))
}

func TestReferencesFromSearchResults_NoContentAndCapped(t *testing.T) {
	results := []*types.SearchResult{nil}
	for i := 0; i < 12; i++ {
		results = append(results, &types.SearchResult{ID: "c", KnowledgeID: "k", KnowledgeFilename: "file.pdf", Content: "body"})
	}
	refs := ReferencesFromSearchResults(results)
	require.Len(t, refs, TraceIOMaxReferences)
	require.Equal(t, TraceReference{Title: "file.pdf", KnowledgeID: "k", ChunkID: "c"}, refs[0])
	b, err := json.Marshal(refs)
	require.NoError(t, err)
	require.NotContains(t, string(b), "body")
	require.Equal(t, []TraceReference{}, ReferencesFromSearchResults(nil))
}

func TestTraceIO_SetAfterFinishIsNoopAndRaceFree(t *testing.T) {
	m, exp := newTestManager(t)
	ctx, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			SetTraceInputFromContext(ctx, BuildQAInput("q", "rag", "web", nil, ""))
			SetTraceOutputFromContext(ctx, BuildQAOutput("a", nil, i%2 == 0))
			SetTraceOutputFromContextIfUnset(ctx, BuildQAOutput("fallback", nil, false))
			_ = tr.HasOutput()
		}(i)
	}
	wg.Wait()
	tr.Finish(nil, nil)
	require.NotPanics(t, func() {
		tr.SetInput(map[string]interface{}{"query": "late"})
		tr.SetOutput(map[string]interface{}{"answer": "late"})
		tr.Finish(map[string]interface{}{"status": 500}, nil)
	})
	spans := exp.GetSpans()
	require.Len(t, spans, 1, "double Finish must not export twice")
	out := decodeAttr(t, spans[0], attrObsOutput)
	require.Equal(t, "a", out["answer"])
	require.Equal(t, "q", decodeAttr(t, spans[0], attrObsInput)["query"])
}

func TestTraceIO_IfUnsetDoesNotOverrideHandlerOutput(t *testing.T) {
	m, exp := newTestManager(t)
	ctx, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	SetTraceOutputFromContextIfUnset(ctx, BuildQAOutput("partial", nil, false))
	SetTraceOutputFromContext(ctx, BuildQAOutput("final", nil, false))
	SetTraceOutputFromContextIfUnset(ctx, BuildQAOutput("partial-again", nil, false))
	tr.Finish(nil, nil)
	require.Equal(t, "final", decodeAttr(t, rootSpan(t, exp), attrObsOutput)["answer"])
}

func TestTraceIO_DisabledIsNoop(t *testing.T) {
	m := &Manager{cfg: Config{Enabled: false}}
	require.False(t, m.Enabled())
	ctx, tr := m.StartTrace(context.Background(), TraceOptions{Name: "root"})
	require.False(t, IsTraceRecording(ctx))
	require.NotPanics(t, func() {
		tr.SetInput(map[string]interface{}{"query": "q"})
		tr.SetOutput(map[string]interface{}{"answer": "a"})
		SetTraceInputFromContext(ctx, "q")
		SetTraceOutputFromContext(ctx, "a")
		SetTraceOutputFromContextIfUnset(context.Background(), "a")
		var nilTrace *Trace
		nilTrace.SetInput("q")
		nilTrace.SetOutput("a")
		require.False(t, nilTrace.HasOutput())
	})
	require.False(t, tr.HasOutput(), "disabled trace must not retain output")
	m2, _ := newTestManager(t)
	rctx, rt := m2.ResumeTrace(context.Background(), "0123456789abcdef0123456789abcdef", "")
	require.NotNil(t, rt)
	require.False(t, IsTraceRecording(rctx))
	rt.SetOutput("a")
	require.False(t, rt.HasOutput())
}

func TestGinMiddleware_UsesHandlerOutputWithHTTPStatus(t *testing.T) {
	_, exp := newTestManager(t)
	router := gin.New()
	router.Use(GinMiddleware())
	router.POST("/api/v1/agent-chat/:session_id", func(c *gin.Context) {
		ctx := c.Request.Context()
		SetTraceInputFromContext(ctx, BuildQAInput("hello", "agent", "web", []string{"kb-1"}, "a1"))
		SetTraceOutputFromContext(ctx, BuildQAOutput("world", nil, false))
		c.String(http.StatusOK, "data: ok\n\n")
	})
	router.POST("/api/v1/knowledge-chat/:session_id", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/agent-chat/s1", nil))
	require.Equal(t, http.StatusOK, resp.Code)
	root := rootSpan(t, exp)
	out := decodeAttr(t, root, attrObsOutput)
	require.Equal(t, "world", out["answer"])
	require.Equal(t, float64(200), out["http_status"])
	require.Equal(t, false, out["is_fallback"])
	require.Equal(t, []interface{}{}, out["references"])
	require.Equal(t, spanAttr(root.Attributes, attrTraceOutput), spanAttr(root.Attributes, attrObsOutput))
	in := decodeAttr(t, root, attrTraceInput)
	require.Equal(t, "hello", in["query"])
	require.Equal(t, []interface{}{"kb-1"}, in["knowledge_base_ids"])

	exp.Reset()
	resp = httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/knowledge-chat/s1", nil))
	legacy := decodeAttr(t, rootSpan(t, exp), attrObsOutput)
	require.Equal(t, float64(200), legacy["status"])
	require.Contains(t, legacy, "response.size")
	require.NotContains(t, legacy, "answer")
}

func TestTraceOutputSnapshotsNestedValues(t *testing.T) {
	m, exp := newTestManager(t)
	_, tr := m.StartTrace(context.Background(), TraceOptions{Name: "snapshot"})
	ref := map[string]string{"title": "before"}
	tr.SetOutput(map[string]interface{}{"references": []interface{}{ref}})
	ref["title"] = "after"
	tr.Finish(nil, nil)
	require.JSONEq(t, `{"references":[{"title":"before"}]}`, spanAttr(rootSpan(t, exp).Attributes, attrTraceOutput))
}

func TestTraceIO_FinishConcurrentWithSetters(t *testing.T) {
	m, exp := newTestManager(t)
	_, tr := m.StartTrace(context.Background(), TraceOptions{Name: "concurrent"})
	tr.SetOutput(BuildQAOutput("first", nil, false))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); <-start; tr.SetInput("query"); tr.SetOutput(BuildQAOutput("last", nil, true)) }()
		go func() { defer wg.Done(); <-start; tr.Finish(nil, nil) }()
	}
	close(start)
	wg.Wait()
	spans := exp.GetSpans()
	require.Len(t, spans, 1)
	out := decodeAttr(t, spans[0], attrTraceOutput)
	require.Contains(t, []string{"first", "last"}, out["answer"])
	require.Equal(t, out["answer"] == "last", out["is_fallback"])
	require.False(t, tr.recording())
}

func TestTraceIOAcceptsTypedPayloads(t *testing.T) {
	m, exp := newTestManager(t)
	_, tr := m.StartTrace(context.Background(), TraceOptions{Name: "typed"})
	long := strings.Repeat("问", TraceIOMaxRunes+1)
	tr.SetInput(map[string]string{"query": long})
	tr.SetOutput(struct {
		Answer     string              `json:"answer"`
		References []map[string]string `json:"references"`
	}{long, make([]map[string]string, TraceIOMaxReferences+1)})
	tr.Finish(nil, nil)
	root := rootSpan(t, exp)
	require.Equal(t, TraceIOMaxRunes, utf8.RuneCountInString(decodeAttr(t, root, attrTraceInput)["query"].(string)))
	out := decodeAttr(t, root, attrTraceOutput)
	require.Len(t, out["references"], TraceIOMaxReferences)
	require.Equal(t, TraceIOMaxRunes, utf8.RuneCountInString(out["answer"].(string)))
}
