package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/stream"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse/langfusetest"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func startTraceIOCollector(t *testing.T) func() []map[string]string {
	t.Helper()
	mgr, capture := langfusetest.Start(t)
	roots := func() []map[string]string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, mgr.ForceFlush(ctx))
		var out []map[string]string
		for _, s := range capture.Spans() {
			attrs := map[string]string{}
			for _, a := range s.Attributes {
				attrs[a.Key] = a.Value.GetStringValue()
			}
			if attrs["langfuse.observation.type"] == "trace" || attrs["langfuse.trace.name"] != "" {
				out = append(out, attrs)
			}
		}
		return out
	}
	return roots
}

type traceIOOutput struct {
	Answer     string                    `json:"answer"`
	References []langfuse.TraceReference `json:"references"`
	IsFallback bool                      `json:"is_fallback"`
	HTTPStatus int                       `json:"http_status"`
}

func TestHandleAgentEventsForSSE_RecordsFallbackRootOutputOnStop(t *testing.T) {
	roots := startTraceIOCollector(t)
	gin.SetMode(gin.TestMode)
	longChunk := strings.Repeat("答", 3000)
	h := &Handler{streamManager: &stubStreamManager{events: []interfaces.StreamEvent{
		{ID: "refs", Type: types.ResponseTypeReferences, Data: map[string]interface{}{
			"references": []interface{}{
				map[string]interface{}{"id": "c1", "knowledge_id": "k1", "knowledge_title": "Doc 1", "content": "chunk body"},
				map[string]interface{}{"id": "c2", "knowledge_id": "k2", "knowledge_filename": "f2.pdf"},
			},
		}},
		{ID: "a1", Type: types.ResponseTypeAnswer, Content: longChunk},
		{ID: "a1", Type: types.ResponseTypeAnswer, Content: longChunk, Data: map[string]interface{}{"is_fallback": true}},
		{ID: "stop-1", Type: types.ResponseType(event.EventStop), Done: true},
	}}}

	var lateCtx context.Context
	router := gin.New()
	router.Use(langfuse.GinMiddleware())
	router.POST("/api/v1/agent-chat/:session_id", func(c *gin.Context) {
		ctx := c.Request.Context()
		langfuse.SetTraceInputFromContext(ctx, langfuse.BuildQAInput("why?", "agent", "web", []string{"kb-1"}, "agent-1"))
		h.handleAgentEventsForSSE(ctx, c, "sess1", "msg1", "req-1", nil, false, nil)
		lateCtx = ctx
	})
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/agent-chat/sess1", nil))
	require.Equal(t, http.StatusOK, resp.Code)

	require.NotPanics(t, func() {
		langfuse.SetTraceOutputFromContext(lateCtx, langfuse.BuildQAOutput("late", nil, false))
	})

	got := roots()
	require.Len(t, got, 1)
	attrs := got[0]
	var input map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.observation.input"]), &input))
	require.Equal(t, "why?", input["query"])
	require.Equal(t, attrs["langfuse.trace.input"], attrs["langfuse.observation.input"])

	var out traceIOOutput
	require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.observation.output"]), &out))
	require.Equal(t, attrs["langfuse.trace.output"], attrs["langfuse.observation.output"])
	require.Equal(t, langfuse.TraceIOMaxRunes, utf8.RuneCountInString(out.Answer))
	require.True(t, strings.HasPrefix(out.Answer, "答答答"))
	require.True(t, out.IsFallback)
	require.Equal(t, http.StatusOK, out.HTTPStatus)
	require.Equal(t, []langfuse.TraceReference{
		{Title: "Doc 1", KnowledgeID: "k1", ChunkID: "c1"},
		{Title: "f2.pdf", KnowledgeID: "k2", ChunkID: "c2"},
	}, out.References)
	require.NotContains(t, attrs["langfuse.observation.output"], "chunk body")
}

func TestHandleAgentEventsForSSE_HandlerOutputWinsOverStreamFallback(t *testing.T) {
	roots := startTraceIOCollector(t)
	gin.SetMode(gin.TestMode)
	h := &Handler{messageService: &imageCompletionMessages{}, streamManager: &stubStreamManager{events: []interfaces.StreamEvent{
		{ID: "a1", Type: types.ResponseTypeAnswer, Content: "partial"},
		{ID: "done", Type: types.ResponseTypeComplete, Done: true},
	}}}
	router := gin.New()
	router.Use(langfuse.GinMiddleware())
	router.POST("/api/v1/knowledge-chat/:session_id", func(c *gin.Context) {
		ctx := types.WithExecutionTenant(c.Request.Context(), 1)
		msg := &types.Message{
			Content:    "final answer",
			IsFallback: false,
			KnowledgeReferences: types.References{
				{ID: "c9", KnowledgeID: "k9", KnowledgeTitle: "Doc 9", Content: "secret"},
			},
		}
		require.NoError(t, h.completeAssistantMessage(ctx, msg, "question", "user"))
		h.handleAgentEventsForSSE(ctx, c, "sess1", "msg1", "req-1", nil, false, nil)
	})
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/api/v1/knowledge-chat/sess1", nil))
	require.Equal(t, http.StatusOK, resp.Code)

	got := roots()
	require.Len(t, got, 1)
	var out traceIOOutput
	require.NoError(t, json.Unmarshal([]byte(got[0]["langfuse.trace.output"]), &out))
	require.Equal(t, "final answer", out.Answer)
	require.Equal(t, []langfuse.TraceReference{{Title: "Doc 9", KnowledgeID: "k9", ChunkID: "c9"}}, out.References)
	require.False(t, out.IsFallback)
	require.Equal(t, http.StatusOK, out.HTTPStatus)
}

func TestSSETraceOutputAccumulator_NilWhenNotRecording(t *testing.T) {
	acc := newSSETraceOutputAccumulator(context.Background())
	require.Nil(t, acc)
	require.NotPanics(t, func() {
		acc.observe(interfaces.StreamEvent{Type: types.ResponseTypeAnswer, Content: "x"})
		acc.flush(context.Background())
	})
	require.Len(t, traceReferencesFromEventData(types.References{{ID: "c", KnowledgeID: "k"}}), 1)
	require.Nil(t, traceReferencesFromEventData("bogus"))
}

type disconnectRecorder struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w disconnectRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}

func TestSSETraceOutputOnClientDisconnect(t *testing.T) {
	roots := startTraceIOCollector(t)
	h := &Handler{streamManager: &stubStreamManager{events: []interfaces.StreamEvent{
		{Type: types.ResponseTypeAnswer, Content: "received"},
		{Type: types.ResponseTypeAnswer, Content: "unsent"},
	}}}
	r := gin.New()
	r.Use(langfuse.GinMiddleware())
	r.POST("/api/v1/agent-chat/:session_id", func(c *gin.Context) {
		h.handleAgentEventsForSSE(c.Request.Context(), c, "s", "m", "r", nil, false, nil)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/agent-chat/s", nil)
	w := disconnectRecorder{httptest.NewRecorder(), cancel}
	r.ServeHTTP(w, req)
	require.Contains(t, w.Body.String(), "received")
	require.NotContains(t, w.Body.String(), "unsent")
	spans := roots()
	require.Len(t, spans, 1)
	require.JSONEq(t, `{"answer":"received","references":[],"is_fallback":false,"http_status":200}`, spans[0]["langfuse.trace.output"])
}

type traceKnowledgeSession struct {
	interfaces.SessionService
}

func (*traceKnowledgeSession) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (*traceKnowledgeSession) KnowledgeQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	refs := []*types.SearchResult{{ID: "chunk", KnowledgeID: "doc", KnowledgeTitle: "Title"}}
	if err := bus.Emit(ctx, event.Event{Type: event.EventAgentReferences, SessionID: req.Session.ID, Data: event.AgentReferencesData{References: refs}}); err != nil {
		return err
	}
	return bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, SessionID: req.Session.ID, Data: event.AgentFinalAnswerData{Content: "answer", Done: true, IsFallback: true}})
}

func (s *traceKnowledgeSession) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	if err := s.KnowledgeQA(ctx, req, bus); err != nil {
		return err
	}
	return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, SessionID: req.Session.ID, Data: event.AgentCompleteData{MessageID: req.AssistantMessageID, FinalAnswer: "answer"}})
}

func TestExecuteQARootIO(t *testing.T) {
	for _, tc := range []struct {
		path, label, agentMode string
		mode                   qaMode
	}{
		{"knowledge-chat", "rag", types.AgentModeQuickAnswer, qaModeNormal},
		{"agent-chat", "agent", types.AgentModeSmartReasoning, qaModeAgent},
	} {
		t.Run(tc.path, func(t *testing.T) {
			roots := startTraceIOCollector(t)
			h := &Handler{sessionService: &traceKnowledgeSession{}, messageService: &imageCompletionMessages{}, streamManager: stream.NewMemoryStreamManager()}
			r := gin.New()
			r.Use(langfuse.GinMiddleware())
			r.POST("/api/v1/"+tc.path+"/:session_id", func(c *gin.Context) {
				h.executeQA(&qaRequestContext{
					c: c, ctx: types.WithExecutionTenant(c.Request.Context(), 1), query: "question", channel: "api",
					customAgent:      &types.CustomAgent{ID: "assistant-config", Config: types.CustomAgentConfig{AgentMode: tc.agentMode}},
					knowledgeBaseIDs: []string{"kb"}, sessionID: "s", requestID: "r", session: &types.Session{ID: "s", TenantID: 1},
					userMessageID: "u", assistantMessage: &types.Message{ID: "m", SessionID: "s", Role: "assistant"},
				}, tc.mode, false)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/"+tc.path+"/s", nil)
			req.Header.Set("X-Langfuse-Metadata", `{"upstream_service":"lianhe-l1","l1_request_id":"l1-turn","tenant_id":"wrong","eval_contract_version":"2.0"}`)
			r.ServeHTTP(w, req)
			require.Contains(t, w.Body.String(), "answer")
			spans := roots()
			require.Len(t, spans, 1)
			var metadata map[string]any
			require.NoError(t, json.Unmarshal([]byte(spans[0]["langfuse.trace.metadata"]), &metadata))
			require.Subset(t, metadata, map[string]any{
				"eval_contract_version": "1.0", "tenant_id": "1", "session_id": "s", "request_id": "r",
				"user_message_id": "u", "assistant_message_id": "m", "qa_mode": tc.label, "channel": "api",
				"kb_ids": []any{"kb"}, "is_fallback": true, "upstream_service": "lianhe-l1", "l1_request_id": "l1-turn",
			})
			require.JSONEq(t, `{"query":"question","qa_mode":"`+tc.label+`","channel":"api","knowledge_base_ids":["kb"],"agent_id":"assistant-config"}`, spans[0]["langfuse.trace.input"])
			require.JSONEq(t, `{"answer":"answer","references":[{"title":"Title","knowledge_id":"doc","chunk_id":"chunk"}],"is_fallback":true,"http_status":200}`, spans[0]["langfuse.trace.output"])
		})
	}
}
