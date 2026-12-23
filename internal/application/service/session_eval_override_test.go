package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse/langfusetest"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const ciEvalSplicedPrompt = "实验指令\n已展开的知识库策略"

func serveCIEvalPrompt(t *testing.T) *atomic.Int32 {
	t.Helper()
	langfuse.InvalidateProductionPromptCache()
	t.Cleanup(func() { langfuse.InvalidateProductionPromptCache() })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Query().Get("resolve") != "true" {
			http.Error(w, r.Method+" "+r.RequestURI, http.StatusBadRequest)
			return
		}
		if r.URL.EscapedPath() == "/api/public/v2/prompts/eval%2Fspliced" && r.URL.Query().Get("version") == "7" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "eval/spliced", "version": 7, "type": "text", "prompt": ciEvalSplicedPrompt,
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("LANGFUSE_HOST", server.URL)
	t.Setenv("LANGFUSE_PUBLIC_KEY", "test-public")
	t.Setenv("LANGFUSE_SECRET_KEY", "test-secret")
	return &calls
}

func TestCIEvalResolvePromptOverride(t *testing.T) {
	calls := serveCIEvalPrompt(t)
	rec, err := resolveCIEvalPromptOverride(t.Context(), nil)
	require.NoError(t, err)
	require.Nil(t, rec)
	for _, ref := range []types.EvalPromptRef{
		{Name: " ", Version: 1},
		{Name: strings.Repeat("a", 256), Version: 1},
		{Name: "eval/../other", Version: 1},
		{Name: "eval/spliced", Version: 0},
		{Name: "eval/spliced", Version: -1},
	} {
		rec, err := resolveCIEvalPromptOverride(t.Context(), &ref)
		require.ErrorContains(t, err, "invalid eval_prompt_ref")
		require.Nil(t, rec)
	}
	ref := &types.EvalPromptRef{Name: "  eval/spliced  ", Version: 7}
	t.Run("missing credentials", func(t *testing.T) {
		t.Setenv("LANGFUSE_SECRET_KEY", "")
		rec, err := resolveCIEvalPromptOverride(t.Context(), ref)
		require.ErrorContains(t, err, "credentials")
		require.Nil(t, rec)
	})
	require.Zero(t, calls.Load())

	rec, err = resolveCIEvalPromptOverride(t.Context(), ref)
	require.NoError(t, err)
	require.Equal(t, "eval/spliced", rec.Name)
	require.Equal(t, 7, rec.Version)
	require.Equal(t, ciEvalSplicedPrompt, rec.Content)
	require.EqualValues(t, 1, calls.Load())

	rec, err = resolveCIEvalPromptOverride(t.Context(), &types.EvalPromptRef{Name: "eval/spliced", Version: 8})
	require.ErrorContains(t, err, `"eval/spliced"@v8`)
	require.ErrorContains(t, err, "not found")
	require.Nil(t, rec, "an unavailable version must not fall back to v7")
	require.EqualValues(t, 2, calls.Load())
}

func ciEvalQASetup(t *testing.T, mode string) (context.Context, *sessionService, *types.QARequest) {
	t.Helper()
	t.Setenv("MYSQL_HOST", "")
	serveCIEvalPrompt(t)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(100))
	svc := newTagTargetSessionService()
	svc.cfg.Conversation = &config.ConversationConfig{Summary: &config.SummaryConfig{Prompt: "default"}}
	svc.modelService = &stubModelService{chatModel: &captureChatModel{}, modelsByID: map[string]*types.Model{
		"chat": {ID: "chat", Type: types.ModelTypeKnowledgeQA},
	}}
	svc.messageRepo = &historyRepo{}
	disabled, threshold := false, 0.0
	req := &types.QARequest{
		Query: "question", Session: &types.Session{ID: "s", TenantID: 100}, TurnLeaseHeld: true,
		KnowledgeBaseIDs: []string{"doc-kb"},
		CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 100, Config: types.CustomAgentConfig{
			AgentMode: mode, ModelID: "chat", WebSearchProviderID: "provider",
			KBSelectionMode: "selected", KnowledgeBases: []string{"doc-kb"},
			SystemPrompt:  "published",
			RerankModelID: "reranker", RerankThreshold: 0.6,
		}},
		EvalPromptRef:         &types.EvalPromptRef{Name: "eval/spliced", Version: 7},
		EvalRetrievalOverride: &types.EvalRetrievalOverride{RerankEnabled: &disabled, RerankThreshold: &threshold},
	}
	return ctx, svc, req
}

type ciEvalPipelineCapture struct{ turn *types.ChatManage }

func (*ciEvalPipelineCapture) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHAT_COMPLETION_STREAM}
}

func (p *ciEvalPipelineCapture) OnEvent(
	_ context.Context, _ types.EventType, cm *types.ChatManage, _ func() *chatpipeline.PluginError,
) *chatpipeline.PluginError {
	p.turn = cm
	return nil
}

func TestCIEvalKnowledgeQAOverrideIsTurnScoped(t *testing.T) {
	ctx, svc, req := ciEvalQASetup(t, types.AgentModeQuickAnswer)
	p := &ciEvalPipelineCapture{}
	svc.eventManager = chatpipeline.NewEventManager()
	svc.eventManager.Register(p)
	mgr, collector := langfusetest.Start(t)
	traceCtx, trace := mgr.StartTrace(ctx, langfuse.TraceOptions{Name: "eval-turn"})
	require.NoError(t, svc.KnowledgeQA(traceCtx, req, event.NewEventBus()))
	trace.Finish(nil, nil)
	require.NotNil(t, p.turn)
	require.Equal(t, ciEvalSplicedPrompt, p.turn.SummaryConfig.Prompt)
	require.Empty(t, p.turn.RerankModelID)
	require.Zero(t, p.turn.RerankThreshold)

	require.NoError(t, mgr.ForceFlush(ctx))
	var metadata map[string]any
	for _, span := range collector.Spans() {
		if span.Name != "eval-turn" {
			continue
		}
		for _, attr := range span.Attributes {
			if attr.Key == "langfuse.trace.metadata" {
				require.NoError(t, json.Unmarshal([]byte(attr.Value.GetStringValue()), &metadata))
			}
		}
	}
	require.Equal(t, "eval/spliced", metadata["eval.langfuse_prompt_name"])
	require.Equal(t, float64(7), metadata["eval.langfuse_prompt_version"])
	require.Equal(t, true, metadata["eval.prompt_spliced_override"])
	require.Equal(t, float64(utf8.RuneCountInString(ciEvalSplicedPrompt)), metadata["eval.prompt_spliced_chars"])

	req.EvalPromptRef, req.EvalRetrievalOverride = nil, nil
	require.NoError(t, svc.KnowledgeQA(ctx, req, event.NewEventBus()))
	require.Contains(t, p.turn.SummaryConfig.Prompt, "published")
	require.NotContains(t, p.turn.SummaryConfig.Prompt, ciEvalSplicedPrompt)
	require.Equal(t, "reranker", p.turn.RerankModelID)
	require.Equal(t, 0.6, p.turn.RerankThreshold)
	require.Equal(t, "published", req.CustomAgent.Config.SystemPrompt)
}

type ciEvalAgentService struct {
	interfaces.AgentService
	sessionAttachmentStager
	config *types.AgentConfig
	engine *ciEvalEngine
}

func (*ciEvalAgentService) sessionSandboxInputStore(context.Context, string, string) (sandbox.SessionFileStore, error) {
	return nil, nil
}

func (s *ciEvalAgentService) CreateAgentEngine(
	_ context.Context, cfg *types.AgentConfig, _ chat.Chat, _ rerank.Reranker, _ *event.EventBus, _, _ string,
) (interfaces.AgentEngine, error) {
	s.config = cfg
	s.engine = &ciEvalEngine{}
	return s.engine, nil
}

type ciEvalEngine struct {
	interfaces.AgentEngine
}

func (*ciEvalEngine) SetRunMode(types.RunMode) {}

func (*ciEvalEngine) SetContextCheckpointSink(types.ContextCheckpointSink) {}

func (*ciEvalEngine) Execute(
	context.Context, string, string, string, []chat.Message, ...[]string,
) (*types.AgentState, error) {
	return &types.AgentState{}, nil
}

type ciEvalModelService struct {
	interfaces.ModelService
	rerankLookups []string
}

func (s *ciEvalModelService) GetRerankModel(_ context.Context, id string) (rerank.Reranker, error) {
	s.rerankLookups = append(s.rerankLookups, id)
	return nil, nil
}

func TestCIEvalAgentQAOverrideIsTurnScoped(t *testing.T) {
	ctx, svc, req := ciEvalQASetup(t, types.AgentModeSmartReasoning)
	models := &ciEvalModelService{ModelService: svc.modelService}
	svc.modelService = models
	agents := &ciEvalAgentService{}
	svc.agentService = agents
	require.NoError(t, svc.AgentQA(ctx, req, event.NewEventBus()))
	require.True(t, agents.config.UseCustomSystemPrompt)
	require.Equal(t, ciEvalSplicedPrompt, agents.config.SystemPrompt)
	require.Empty(t, models.rerankLookups)
	require.Equal(t, req.EvalRetrievalOverride.RerankThreshold, agents.config.RerankThreshold)

	req.EvalPromptRef, req.EvalRetrievalOverride = nil, nil
	require.NoError(t, svc.AgentQA(ctx, req, event.NewEventBus()))
	require.Contains(t, agents.config.SystemPrompt, "published")
	require.NotContains(t, agents.config.SystemPrompt, ciEvalSplicedPrompt)
	require.Equal(t, []string{"reranker"}, models.rerankLookups)
	require.Equal(t, 0.6, *agents.config.RerankThreshold)
	require.Equal(t, "published", req.CustomAgent.Config.SystemPrompt)
}

func TestResolveLangfuseProductionAgentPrompts_CacheAndFallback(t *testing.T) {
	langfuse.InvalidateProductionPromptCache()
	t.Cleanup(func() { langfuse.InvalidateProductionPromptCache() })

	var shouldFail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldFail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/public/v2/prompts/weknora%2Ft7%2Fagent%2Fag-1%2Fbusiness":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "weknora/t7/agent/ag-1/business", "version": 2, "prompt": "prod business",
			})
		case "/api/public/v2/prompts/weknora%2Ft7%2Fagent%2Fag-1%2Fenhanced":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "weknora/t7/agent/ag-1/enhanced", "version": 5, "prompt": "prod enhanced",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	t.Setenv("LANGFUSE_HOST", server.URL)
	t.Setenv("LANGFUSE_PUBLIC_KEY", "pk")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk")

	agent := &types.CustomAgent{
		ID:       "ag-1",
		TenantID: 7,
		Config:   types.CustomAgentConfig{SystemPrompt: "local db prompt"},
	}

	resolved := resolveLangfuseProductionAgentPrompts(t.Context(), agent)
	require.Equal(t, "prod enhanced", resolved.agent.Config.SystemPrompt)
	require.Equal(t, "local db prompt", agent.Config.SystemPrompt, "original agent struct must not be mutated")
	require.Equal(t, "langfuse_production", resolved.traceMeta["eval.prompt_source"])
	require.Equal(t, 2, resolved.traceMeta["eval.langfuse_business_version"])
	require.Equal(t, 5, resolved.traceMeta["eval.langfuse_enhanced_version"])

	// When cache is invalidated and Langfuse returns 503, seamlessly fall back to local DB.
	langfuse.InvalidateProductionPromptCache()
	shouldFail.Store(true)
	fallback := resolveLangfuseProductionAgentPrompts(t.Context(), agent)
	require.Equal(t, "local db prompt", fallback.agent.Config.SystemPrompt)
	require.Equal(t, "local_db_fallback", fallback.traceMeta["eval.prompt_source"])
}
