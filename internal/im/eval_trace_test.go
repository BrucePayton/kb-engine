package im

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse/langfusetest"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestStartIMQATrace_ExportsContractAndPersistsTraceparent(t *testing.T) {
	manager, capture := langfusetest.Start(t)

	for _, tc := range []struct {
		mode, name         string
		platform           Platform
		viaContext         bool
		kbIDs              []string
		useAgent, fallback bool
		wantMetadata       string
	}{
		{"rag", "IM knowledge-chat", PlatformFeishu, false, []string{"kb-1", "kb-2"}, false, true,
			`{"eval_contract_version":"1.0","tenant_id":"42","session_id":"session","request_id":"req-rag","user_message_id":"user","assistant_message_id":"%s","qa_mode":"rag","channel":"feishu","kb_ids":["kb-1","kb-2"],"is_fallback":true}`},
		{"agent", "IM agent-chat", PlatformSlack, true, nil, true, false,
			`{"eval_contract_version":"1.0","tenant_id":"42","session_id":"session","request_id":"req-agent","user_message_id":"user","assistant_message_id":"%s","qa_mode":"agent","channel":"slack","kb_ids":[],"is_fallback":false}`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			session := &types.Session{ID: "session", TenantID: 42}
			requestID := "req-" + tc.mode
			baseCtx := context.Background()
			explicitPlatform := tc.platform
			if tc.viaContext {
				baseCtx = withIMTracePlatform(baseCtx, tc.platform)
				explicitPlatform = ""
			}
			ctx, finish := startIMQATrace(baseCtx, session, "Question", requestID, explicitPlatform, tc.useAgent, tc.kbIDs, nil)
			message := createIMTracedAssistantMessagePayload(ctx, session.ID, requestID)
			traceparent := langfuse.TraceparentFromContext(ctx)
			require.NotEmpty(t, traceparent)
			require.Equal(t, traceparent, message.ExecutionContext.LangfuseTraceparent)

			message.ID = "assistant-" + tc.mode

			before := len(capture.Spans())
			refs := types.References{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeTitle: "Doc One", Content: "secret chunk body"}}
			finish("user", message.ID, "Answer", refs, tc.fallback, nil)
			finish("ignored", "ignored", "ignored", nil, !tc.fallback, nil)
			afterFinish := len(capture.Spans())
			require.Equal(t, before, afterFinish, "finishing an IM turn must leave export to the batch queue")

			flushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			require.NoError(t, manager.ForceFlush(flushCtx))
			exported := capture.Spans()[before:]
			require.Len(t, exported, 1)
			span := exported[0]
			require.Equal(t, tc.name, span.Name)
			require.Equal(t, "00-"+hex.EncodeToString(span.TraceId)+"-"+hex.EncodeToString(span.SpanId)+"-01", traceparent)
			attrs := make(map[string]string, len(span.Attributes))
			for _, attr := range span.Attributes {
				attrs[attr.Key] = attr.Value.GetStringValue()
			}
			require.JSONEq(t, fmt.Sprintf(tc.wantMetadata, message.ID), attrs["langfuse.trace.metadata"])
			require.JSONEq(t, fmt.Sprintf(`["qa",%q,%q]`, tc.mode, tc.platform), attrs["langfuse.trace.tags"])
			kbJSON := `[]`
			if len(tc.kbIDs) > 0 {
				kbJSON = `["kb-1","kb-2"]`
			}
			wantInput := fmt.Sprintf(`{"query":"Question","qa_mode":%q,"channel":%q,"knowledge_base_ids":%s,"agent_id":""}`, tc.mode, tc.platform, kbJSON)
			require.JSONEq(t, wantInput, attrs["langfuse.trace.input"])
			require.JSONEq(t, wantInput, attrs["langfuse.observation.input"])
			wantOutput := fmt.Sprintf(`{"answer":"Answer","answer_len":6,"http_status":200,"references":[{"title":"Doc One","knowledge_id":"doc-1","chunk_id":"chunk-1"}],"is_fallback":%t}`, tc.fallback)
			require.JSONEq(t, wantOutput, attrs["langfuse.trace.output"])
			require.JSONEq(t, wantOutput, attrs["langfuse.observation.output"])
			require.NotContains(t, attrs["langfuse.trace.output"], "secret chunk body")
		})
	}
}

func TestCreateIMTracedAssistantMessagePayload_PersistsTraceparent(t *testing.T) {
	manager, err := langfuse.Init(langfuse.Config{
		Enabled: true, Host: "http://langfuse.invalid", PublicKey: "fixture-public", SecretKey: "fixture-secret",
		FlushAt: 8, FlushInterval: time.Hour, QueueSize: 16, RequestTimeout: time.Second, SampleRate: 1,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, manager.Shutdown(context.Background())) })

	const traceparent = "00-0123456789abcdef0123456789abcdef-abcdef0123456789-01"
	ctx := langfuse.AttachTraceparent(context.Background(), traceparent)
	message := createIMTracedAssistantMessagePayload(ctx, "session", "request")
	require.Equal(t, traceparent, message.ExecutionContext.LangfuseTraceparent)
	untraced := createIMTracedAssistantMessagePayload(context.Background(), "session", "request")
	require.Empty(t, untraced.ExecutionContext.LangfuseTraceparent)
}

func TestStartIMQATrace_RootIOBudgetIs4000Runes(t *testing.T) {
	manager, capture := langfusetest.Start(t)

	longQuery := strings.Repeat("问", 300) + strings.Repeat("q", 4700)
	longAnswer := strings.Repeat("答", 5000)
	refs := make(types.References, 0, 15)
	for i := 0; i < 15; i++ {
		refs = append(refs, &types.SearchResult{ID: fmt.Sprintf("c%d", i), KnowledgeID: "d", KnowledgeTitle: "t"})
	}
	_, finish := startIMQATrace(context.Background(), &types.Session{ID: "s", TenantID: 1}, longQuery, "r", PlatformFeishu, false, nil, nil)
	finish("u", "a", longAnswer, refs, false, nil)
	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, manager.ForceFlush(flushCtx))

	spans := capture.Spans()
	require.Len(t, spans, 1)
	attrs := map[string]string{}
	for _, attr := range spans[0].Attributes {
		attrs[attr.Key] = attr.Value.GetStringValue()
	}
	var input struct {
		Query string `json:"query"`
	}
	require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.observation.input"]), &input))
	require.Equal(t, langfuse.TraceIOMaxRunes, utf8.RuneCountInString(input.Query))
	require.True(t, strings.HasPrefix(input.Query, strings.Repeat("问", 300)+"qqq"))
	var output struct {
		Answer     string                    `json:"answer"`
		References []langfuse.TraceReference `json:"references"`
		AnswerLen  int                       `json:"answer_len"`
	}
	require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.observation.output"]), &output))
	require.Equal(t, langfuse.TraceIOMaxRunes, utf8.RuneCountInString(output.Answer))
	require.Len(t, output.References, langfuse.TraceIOMaxReferences)
	require.Equal(t, len(longAnswer), output.AnswerLen)
}

func TestStartIMQATrace_AgentIDPropagationAndFallback(t *testing.T) {
	manager, capture := langfusetest.Start(t)

	for _, tc := range []struct {
		name        string
		session     *types.Session
		customAgent *types.CustomAgent
		wantAgentID string
	}{
		{
			name:        "customAgent takes precedence",
			session:     &types.Session{ID: "s1", TenantID: 7, LastRequestState: &types.SessionLastRequestState{AgentID: "agent-session"}},
			customAgent: &types.CustomAgent{ID: "agent-custom-uuid", Config: types.CustomAgentConfig{ModelID: "m-1"}},
			wantAgentID: "agent-custom-uuid",
		},
		{
			name:        "session.LastRequestState.AgentID fallback",
			session:     &types.Session{ID: "s2", TenantID: 7, LastRequestState: &types.SessionLastRequestState{AgentID: "agent-from-session"}},
			customAgent: nil,
			wantAgentID: "agent-from-session",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(capture.Spans())
			_, finish := startIMQATrace(context.Background(), tc.session, "hello", "req-1", PlatformFeishu, true, []string{"kb-1"}, tc.customAgent)
			finish("u-msg", "a-msg", "world", nil, false, nil)
			flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			require.NoError(t, manager.ForceFlush(flushCtx))

			exported := capture.Spans()[before:]
			require.Len(t, exported, 1)
			attrs := map[string]string{}
			for _, attr := range exported[0].Attributes {
				attrs[attr.Key] = attr.Value.GetStringValue()
			}
			var meta map[string]any
			require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.trace.metadata"]), &meta))
			require.Equal(t, tc.wantAgentID, meta["agent_id"])

			var input map[string]any
			require.NoError(t, json.Unmarshal([]byte(attrs["langfuse.trace.input"]), &input))
			require.Equal(t, tc.wantAgentID, input["agent_id"])
		})
	}
}
