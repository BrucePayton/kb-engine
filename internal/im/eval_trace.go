package im

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
)

type imTracePlatformKey struct{}

func withIMTracePlatform(ctx context.Context, platform Platform) context.Context {
	if ctx == nil || strings.TrimSpace(string(platform)) == "" {
		return ctx
	}
	return context.WithValue(ctx, imTracePlatformKey{}, platform)
}

func imTracePlatformFromContext(ctx context.Context) Platform {
	if ctx == nil {
		return ""
	}
	p, _ := ctx.Value(imTracePlatformKey{}).(Platform)
	return p
}

func createIMTracedAssistantMessagePayload(ctx context.Context, sessionID, requestID string) *types.Message {
	msg := createIMAssistantMessagePayload(sessionID, requestID)
	if tp := langfuse.TraceparentFromContext(ctx); tp != "" {
		msg.ExecutionContext.LangfuseTraceparent = tp
	}
	return msg
}

// imQATraceFinish finalizes the IM root trace exactly once with the
// {answer, references, is_fallback} output (answer bounded to 4000 runes).
type imQATraceFinish func(userMessageID, assistantMessageID, finalAnswer string, refs types.References, isFallback bool, turnErr error)

// startIMQATrace opens a non-blocking batch-exported top-level Langfuse Trace
// for an IM question-answering turn (Contract v1.0). Using WithBatchExport
// routes IM spans through Manager.batchTP (periodic async flush) so Finish
// never contends on the global flushMu mutex or delays IM message delivery.
func startIMQATrace(
	ctx context.Context,
	session *types.Session,
	query string,
	requestID string,
	platform Platform,
	useAgent bool,
	kbIDs []string,
	customAgent *types.CustomAgent,
) (context.Context, imQATraceFinish) {
	noop := func(string, string, string, types.References, bool, error) {}
	mgr := langfuse.GetManager()
	if !mgr.Enabled() || session == nil {
		return ctx, noop
	}

	qaModeLabel := "rag"
	traceName := "IM knowledge-chat"
	if useAgent {
		qaModeLabel = "agent"
		traceName = "IM agent-chat"
	}

	channelLabel := strings.TrimSpace(string(platform))
	if channelLabel == "" {
		channelLabel = strings.TrimSpace(string(imTracePlatformFromContext(ctx)))
	}
	if channelLabel == "" {
		channelLabel = "im"
	}

	kbSlice := kbIDs
	if kbSlice == nil {
		kbSlice = []string{}
	}

	meta := map[string]interface{}{
		"eval_contract_version": "1.0",
		"tenant_id":             strconv.FormatUint(session.TenantID, 10),
		"session_id":            session.ID,
		"request_id":            requestID,
		"qa_mode":               qaModeLabel,
		"channel":               channelLabel,
		"kb_ids":                kbSlice,
		"is_fallback":           false,
	}
	agentIDForTrace := ""
	if customAgent != nil && strings.TrimSpace(customAgent.ID) != "" {
		agentIDForTrace = strings.TrimSpace(customAgent.ID)
	} else if session != nil && session.LastRequestState != nil && strings.TrimSpace(session.LastRequestState.AgentID) != "" {
		agentIDForTrace = strings.TrimSpace(session.LastRequestState.AgentID)
	}
	if agentIDForTrace != "" {
		meta["agent_id"] = agentIDForTrace
	}
	if customAgent != nil && customAgent.Config.ModelID != "" {
		meta["model_id"] = customAgent.Config.ModelID
	}

	batchCtx := langfuse.WithBatchExport(ctx)
	tracedCtx, trace := mgr.StartTrace(batchCtx, langfuse.TraceOptions{
		Name:      traceName,
		SessionID: session.ID,
		Input:     langfuse.BuildQAInput(query, qaModeLabel, channelLabel, kbSlice, agentIDForTrace),
		Metadata:  meta,
		Tags:      []string{"qa", qaModeLabel, channelLabel},
	})

	var once sync.Once
	finishFn := func(userMessageID, assistantMessageID, finalAnswer string, refs types.References, isFallback bool, turnErr error) {
		once.Do(func() {
			finishMeta := map[string]interface{}{
				"is_fallback": isFallback,
			}
			if userMessageID != "" {
				finishMeta["user_message_id"] = userMessageID
			}
			if assistantMessageID != "" {
				finishMeta["assistant_message_id"] = assistantMessageID
			}
			out := langfuse.BuildQAOutput(finalAnswer, langfuse.ReferencesFromSearchResults(refs), isFallback)
			out["answer_len"] = len(finalAnswer)
			if turnErr != nil {
				out["error"] = turnErr.Error()
			} else {
				out["http_status"] = http.StatusOK
			}
			trace.Finish(out, finishMeta)
		})
	}
	return tracedCtx, finishFn
}
