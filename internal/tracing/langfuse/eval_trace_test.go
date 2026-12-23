package langfuse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

func TestEvalEnvironmentMiddleware(t *testing.T) {
	const (
		defaultEnv    = "online-test"
		evalEnv       = "ci-eval"
		shortToken    = "phase3a-test-token-0123456789ab"
		validToken    = shortToken + "c"
		remoteTraceID = "0123456789abcdef0123456789abcdef"
		remoteSpanID  = "abcdef0123456789"
		route         = "/api/v1/agent-chat/:session_id"
		rootName      = "POST " + route
		spanName      = "retrieval"
		genName       = "generation"
	)

	tests := []struct {
		name            string
		configuredToken string
		requestToken    string
		environment     string
		withTraceparent bool
		wantOverride    bool
	}{
		{name: "authorized", configuredToken: validToken, requestToken: validToken, environment: evalEnv, wantOverride: true},
		{name: "authorized with W3C parent", configuredToken: validToken, requestToken: validToken, environment: evalEnv, withTraceparent: true, wantOverride: true},
		{name: "ordinary L1 with W3C parent", withTraceparent: true, configuredToken: validToken},
		{name: "short multibyte token", configuredToken: strings.Repeat("问", 12), requestToken: strings.Repeat("问", 12), environment: evalEnv},
		{name: "missing request token", configuredToken: validToken, environment: evalEnv},
		{name: "wrong token of matching length", configuredToken: validToken, requestToken: shortToken + "0", environment: evalEnv},
		{name: "short request token", configuredToken: validToken, requestToken: shortToken, environment: evalEnv},
		{name: "matching tokens below minimum length", configuredToken: shortToken, requestToken: shortToken, environment: evalEnv},
		{name: "server token unset", requestToken: validToken, environment: evalEnv},
		{name: "missing environment", configuredToken: validToken, requestToken: validToken},
		{name: "uppercase environment", configuredToken: validToken, requestToken: validToken, environment: "CI-eval"},
		{name: "environment starts with digit", configuredToken: validToken, requestToken: validToken, environment: "1ci-eval"},
		{name: "environment contains a slash", configuredToken: validToken, requestToken: validToken, environment: "ci/eval"},
		{name: "environment too short", configuredToken: validToken, requestToken: validToken, environment: "c"},
		{name: "environment too long", configuredToken: validToken, requestToken: validToken, environment: strings.Repeat("a", 33)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("EVAL_INTERNAL_TOKEN", tt.configuredToken)
			mgr, immediate, batch := newEvalTestManager(t, defaultEnv)
			wantEnv, exporter, unusedExporter := defaultEnv, immediate, batch
			if tt.wantOverride {
				wantEnv, exporter, unusedExporter = evalEnv, batch, immediate
			}

			// This route normally exports synchronously, so the eval headers must
			// be what switches the root and all descendants to the batch provider.
			router := gin.New()
			router.Use(GinMiddleware())
			router.POST(route, func(c *gin.Context) {
				ctx := c.Request.Context()
				root, ok := TraceFromContext(ctx)
				require.True(t, ok, "middleware did not start a trace")
				require.Equal(t, tt.wantOverride, root.batchExport)
				require.Equal(t, tt.wantOverride, batchExport(ctx))

				spanCtx, span := mgr.StartSpan(ctx, SpanOptions{Name: spanName})
				genCtx, gen := mgr.StartGeneration(spanCtx, GenerationOptions{Name: genName})
				require.Equal(t, tt.wantOverride, batchExport(spanCtx))
				require.Equal(t, tt.wantOverride, batchExport(genCtx))
				gen.Finish(nil, nil, nil)
				span.Finish(nil, nil, nil)
				c.Status(http.StatusNoContent)
			})

			req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-chat/session", nil)
			if tt.environment != "" {
				req.Header.Set("X-Eval-Environment", tt.environment)
			}
			if tt.requestToken != "" {
				req.Header.Set("X-Eval-Internal-Token", tt.requestToken)
			}
			if tt.withTraceparent {
				req.Header.Set("X-Langfuse-Metadata", `{"upstream_service":"lianhe-l1","l1_request_id":"turn-1","http.method":"wrong"}`)
				req.Header.Set("traceparent", "00-"+remoteTraceID+"-"+remoteSpanID+"-01")
			}
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			require.Equal(t, http.StatusNoContent, resp.Code)
			require.Empty(t, batch.GetSpans(), "request completion should leave the batch queue buffered")
			require.NoError(t, mgr.batchTP.ForceFlush(context.Background()))
			require.Empty(t, unusedExporter.GetSpans(), "spans reached the wrong export provider")

			spans := exporter.GetSpans()
			require.Len(t, spans, 3)
			byName := make(map[string]tracetest.SpanStub, len(spans))
			for _, span := range spans {
				require.Equal(t, wantEnv, spanAttr(span.Attributes, "langfuse.environment"), span.Name)
				byName[span.Name] = span
			}
			root, child, gen := byName[rootName], byName[spanName], byName[genName]
			require.Equal(t, obsTypeTrace, spanType(root))
			require.Equal(t, obsTypeSpan, spanType(child))
			require.Equal(t, obsTypeGeneration, spanType(gen))
			require.Equal(t, root.SpanContext, child.Parent)
			require.Equal(t, child.SpanContext, gen.Parent)
			require.Equal(t, root.SpanContext.TraceID(), child.SpanContext.TraceID())
			require.Equal(t, root.SpanContext.TraceID(), gen.SpanContext.TraceID())
			if tt.withTraceparent {
				require.Equal(t, remoteTraceID, root.SpanContext.TraceID().String())
				require.Equal(t, remoteTraceID, root.Parent.TraceID().String())
				require.Equal(t, remoteSpanID, root.Parent.SpanID().String())
				require.True(t, root.Parent.IsRemote())
				var md map[string]any
				require.NoError(t, json.Unmarshal([]byte(spanAttr(root.Attributes, attrTraceMetadata)), &md))
				require.Subset(t, md, map[string]any{"upstream_service": "lianhe-l1", "l1_request_id": "turn-1", "http.method": "POST"})
			} else {
				require.False(t, root.Parent.IsValid())
			}
		})
	}
}

func newEvalTestManager(t testing.TB, environment string) (*Manager, *tracetest.InMemoryExporter, *tracetest.InMemoryExporter) {
	t.Helper()
	immediate := tracetest.NewInMemoryExporter()
	batch := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(immediate))
	batchTP := sdktrace.NewTracerProvider(sdktrace.WithBatcher(batch,
		sdktrace.WithBatchTimeout(time.Hour),
		sdktrace.WithBlocking(),
		sdktrace.WithMaxExportBatchSize(32),
	))
	mgr := &Manager{
		cfg:         Config{Enabled: true, Environment: environment},
		tp:          tp,
		tracer:      tp.Tracer(langfuseScopeName),
		batchTP:     batchTP,
		batchTracer: batchTP.Tracer(langfuseScopeName),
	}
	globalMu.Lock()
	previous := global
	global = mgr
	globalMu.Unlock()
	t.Cleanup(func() {
		globalMu.Lock()
		global = previous
		globalMu.Unlock()
		require.NoError(t, mgr.Shutdown(context.Background()))
	})
	return mgr, immediate, batch
}

func TestTrace_ConcurrentEnrichmentAndFinish(t *testing.T) {
	mgr, exporter := newTestManager(t)
	ctx, trace := mgr.StartTrace(context.Background(), TraceOptions{
		Name:     "eval trace",
		Metadata: map[string]interface{}{"session_id": "session", "status": "started"},
		Tags:     []string{"qa", "", "rag", "qa"},
	})
	EnrichTraceFromContext(ctx, map[string]interface{}{"status": "enriched", "request_id": "request"}, "web", "rag")
	const workers = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	wantMetadata := map[string]interface{}{
		"session_id": "session", "request_id": "request", "status": "finished",
	}
	wantTags := []string{"qa", "rag", "web", "shared"}
	for i := range workers {
		direct := fmt.Sprintf("direct-%d", i)
		fromContext := fmt.Sprintf("context-%d", i)
		wantMetadata[direct] = direct
		wantMetadata[fromContext] = fromContext
		wantTags = append(wantTags, direct, fromContext)
		wg.Go(func() {
			<-start
			trace.MergeMetadata(map[string]interface{}{direct: direct})
			trace.AddTags(direct, "", "shared", direct)
		})
		wg.Go(func() {
			<-start
			EnrichTraceFromContext(ctx, map[string]interface{}{fromContext: fromContext}, fromContext, "shared", "qa")
		})
	}
	close(start)
	wg.Wait()
	trace.Finish("answer", map[string]interface{}{"status": "finished"})

	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	require.Equal(t, "eval trace", spans[0].Name)
	var metadata map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(spanAttr(spans[0].Attributes, attrTraceMetadata)), &metadata))
	require.Equal(t, wantMetadata, metadata)
	var tags []string
	require.NoError(t, json.Unmarshal([]byte(spanAttr(spans[0].Attributes, attrTraceTags)), &tags))
	require.ElementsMatch(t, wantTags, tags)
	require.Equal(t, []string{"qa", "rag", "web"}, tags[:3])
}

func TestGinMiddleware_ExcludesEvalRoutes(t *testing.T) {
	_, exporter := newTestManager(t)
	router := gin.New()
	router.Use(GinMiddleware())
	for _, ep := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/internal/eval/context-batch"},
		{http.MethodGet, "/api/v1/internal/eval/feedback-events"},
		{http.MethodPost, "/api/v1/internal/eval/kb-sample-units"},
		{http.MethodGet, "/api/v1/internal/eval/catalog"},
		{http.MethodPost, "/api/v1/internal/eval/prompts/invalidate"},
	} {
		router.Handle(ep.method, ep.path, func(c *gin.Context) {
			require.False(t, shouldTrace(c))
			require.False(t, oteltrace.SpanContextFromContext(c.Request.Context()).IsValid())
			c.Status(http.StatusOK)
		})
	}
	router.POST("/api/v1/agent-chat/:session_id", func(c *gin.Context) {
		require.True(t, shouldTrace(c))
		require.True(t, oteltrace.SpanContextFromContext(c.Request.Context()).IsValid())
		c.Status(http.StatusOK)
	})

	call := func(method, path string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(`{"probe":true}`))
		req.Header.Set("traceparent", "00-0123456789abcdef0123456789abcdef-abcdef0123456789-01")
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		require.Equal(t, http.StatusOK, resp.Code)
	}
	call(http.MethodPost, "/api/v1/internal/eval/context-batch")
	call(http.MethodGet, "/api/v1/internal/eval/feedback-events")
	call(http.MethodPost, "/api/v1/internal/eval/kb-sample-units")
	call(http.MethodGet, "/api/v1/internal/eval/catalog")
	call(http.MethodPost, "/api/v1/internal/eval/prompts/invalidate")
	require.Empty(t, exporter.GetSpans())
	call(http.MethodPost, "/api/v1/agent-chat/session")
	require.Len(t, exporter.GetSpans(), 1)
}

func TestIsAuthorizedCIEvalRequest(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	require.False(t, IsAuthorizedCIEvalRequest(nil))
	for _, tc := range []struct {
		name, configured, provided, environment string
		want                                    bool
	}{
		{"minimum length", token, token, "ci-eval", true},
		{"longer token", token + "x", token + "x", "ci-eval", true},
		{"ordinary traffic", token, "", "", false},
		{"production", token, token, "production", false},
		{"staging", token, token, "staging", false},
		{"missing environment", token, token, "", false},
		{"wrong case", token, token, "CI-EVAL", false},
		{"unset token", "", token, "ci-eval", false},
		{"matching short token", token[:31], token[:31], "ci-eval", false},
		{"missing header", token, "", "ci-eval", false},
		{"prefix only", token + "x", token, "ci-eval", false},
		{"same length mismatch", token, token[:31] + "0", "ci-eval", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("EVAL_INTERNAL_TOKEN", tc.configured)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/agent-chat/s", nil)
			if tc.provided != "" {
				c.Request.Header.Set("X-Eval-Internal-Token", tc.provided)
			}
			if tc.environment != "" {
				c.Request.Header.Set("X-Eval-Environment", tc.environment)
			}
			require.Equal(t, tc.want, IsAuthorizedCIEvalRequest(c))
		})
	}
}

// BenchmarkExportPaths measures concurrent producer cost. Drain outside the
// timed region and verify that every trace reached the selected exporter.
func BenchmarkExportPaths(b *testing.B) {
	for _, name := range []string{"immediate", "batch"} {
		b.Run(name, func(b *testing.B) {
			mgr, immediate, batch := newEvalTestManager(b, "test")
			ctx := context.Background()
			want, other := immediate, batch
			if name == "batch" {
				ctx = WithBatchExport(ctx)
				want, other = batch, immediate
			}
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					_, root := mgr.StartTrace(ctx, TraceOptions{Name: "qa"})
					root.Finish("answer", nil)
				}
			})
			b.StopTimer()
			require.NoError(b, mgr.ForceFlush(ctx))
			require.Len(b, want.GetSpans(), b.N)
			require.Empty(b, other.GetSpans())
		})
	}
}

func TestEvalBatchFinishDoesNotWaitForPrimaryFlush(t *testing.T) {
	mgr, immediate, batch := newEvalTestManager(t, "test")
	ctx := WithBatchExport(t.Context())
	_, root := mgr.StartTrace(ctx, TraceOptions{Name: "ci-eval"})
	done := make(chan struct{})
	// Simulate an online request blocked in ForceFlush.
	mgr.flushMu.Lock()
	go func() {
		defer close(done)
		root.Finish("answer", nil)
	}()
	select {
	case <-done:
		mgr.flushMu.Unlock()
	case <-time.After(2 * time.Second):
		mgr.flushMu.Unlock()
		t.Fatal("batch completion waited for primary flush")
	}
	require.Empty(t, immediate.GetSpans())
	require.Empty(t, batch.GetSpans())
	require.NoError(t, mgr.ForceFlush(ctx))
	require.Len(t, batch.GetSpans(), 1)
}
