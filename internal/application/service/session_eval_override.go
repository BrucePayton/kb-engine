package service

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
)

const ciEvalPromptFetchTimeout = 5 * time.Second

// resolveCIEvalPromptOverride fetches an immutable, server-resolved Langfuse prompt version
// (?version=N&resolve=true, expanding all @@@langfusePrompt:...@@@ composition blocks) for
// an authorized ci-eval turn. It never writes to the database.
func resolveCIEvalPromptOverride(
	ctx context.Context,
	ref *types.EvalPromptRef,
) (*langfuse.PromptRecord, error) {
	if ref == nil {
		return nil, nil
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" || len(name) > 255 || strings.Contains(name, "..") || ref.Version <= 0 {
		return nil, fmt.Errorf("invalid eval_prompt_ref (%q, v%d)", ref.Name, ref.Version)
	}
	cfg := langfuse.LoadConfigFromEnv()
	if !cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse credentials are required to resolve eval_prompt_ref %q@v%d", name, ref.Version)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, ciEvalPromptFetchTimeout)
	defer cancel()
	rec, err := langfuse.NewPromptSyncClient(cfg).FetchPromptVersionResolved(fetchCtx, name, ref.Version)
	if err != nil {
		return nil, fmt.Errorf("resolve langfuse eval_prompt_ref %q@v%d: %w", name, ref.Version, err)
	}
	return rec, nil
}

func enrichCIEvalPromptTrace(ctx context.Context, rec *langfuse.PromptRecord) {
	if rec == nil {
		return
	}
	langfuse.EnrichTraceFromContext(ctx, map[string]interface{}{
		"eval.prompt_source":           "langfuse_ci_eval_override",
		"eval.langfuse_prompt_name":    rec.Name,
		"eval.langfuse_prompt_version": rec.Version,
		"eval.prompt_spliced_override": true,
		"eval.prompt_spliced_chars":    utf8.RuneCountInString(rec.Content),
	})
}

type resolvedProductionAgentPrompts struct {
	agent          *types.CustomAgent
	enhancedRecord *langfuse.PromptRecord
	traceMeta      map[string]interface{}
}

// resolveLangfuseProductionAgentPrompts reads Langfuse `production`-labeled Business and
// Enhanced prompts (30s TTL cache + Singleflight + <= 800ms timeout) for a live custom Agent.
// On any Langfuse outage or timeout it seamlessly falls back 100% to local DB configuration.
func resolveLangfuseProductionAgentPrompts(
	ctx context.Context,
	agent *types.CustomAgent,
) resolvedProductionAgentPrompts {
	if agent == nil || agent.IsBuiltin || types.IsBuiltinAgentID(agent.ID) || agent.TenantID == 0 || strings.TrimSpace(agent.ID) == "" {
		return resolvedProductionAgentPrompts{agent: agent}
	}
	cfg := langfuse.LoadConfigFromEnv()
	if !cfg.HasCredentials() {
		return resolvedProductionAgentPrompts{
			agent:     agent,
			traceMeta: map[string]interface{}{"eval.prompt_source": "local_db"},
		}
	}

	enhName := types.LangfuseAgentEnhancedPromptName(agent.TenantID, agent.ID)
	bizName := types.LangfuseAgentBusinessPromptName(agent.TenantID, agent.ID)

	fetchCtx, cancel := context.WithTimeout(ctx, langfuse.ProductionPromptFetchTimeout)
	defer cancel()
	var enhRec *langfuse.PromptRecord
	var enhErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		enhRec, _, enhErr = langfuse.FetchProductionPromptCached(fetchCtx, cfg, enhName)
	})
	bizRec, _, bizErr := langfuse.FetchProductionPromptCached(fetchCtx, cfg, bizName)
	wg.Wait()

	if enhErr != nil || bizErr != nil {
		return resolvedProductionAgentPrompts{
			agent:     agent,
			traceMeta: map[string]interface{}{"eval.prompt_source": "local_db_fallback"},
		}
	}
	if enhRec == nil && bizRec == nil {
		return resolvedProductionAgentPrompts{
			agent:     agent,
			traceMeta: map[string]interface{}{"eval.prompt_source": "local_db"},
		}
	}

	copyAgent := *agent
	meta := map[string]interface{}{"eval.prompt_source": "langfuse_production"}
	if bizRec != nil {
		meta["eval.langfuse_business_version"] = bizRec.Version
	}
	effective := bizRec
	if enhRec != nil {
		effective = enhRec
		meta["eval.langfuse_enhanced_version"] = enhRec.Version
	}
	copyAgent.Config.SystemPrompt = effective.Content
	copyAgent.Config.SystemPromptID = ""
	meta["eval.langfuse_prompt_name"] = effective.Name
	meta["eval.langfuse_prompt_version"] = effective.Version
	return resolvedProductionAgentPrompts{
		agent:          &copyAgent,
		enhancedRecord: enhRec,
		traceMeta:      meta,
	}
}
