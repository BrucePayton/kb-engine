package session

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// traceAnswerByteBudget bounds how much streamed answer text the fallback
// accumulator retains (4 bytes per rune covers the 4000-rune trace budget).
const traceAnswerByteBudget = langfuse.TraceIOMaxRunes * 4

// sseTraceOutputAccumulator mirrors the answer forwarded over SSE so the root
// Langfuse trace still gets {answer, references, is_fallback} when the stream
// ends before async persistence records the authoritative output (client
// disconnect, user stop). It is nil — and every method a no-op — when the
// request carries no recording trace, keeping the hot path allocation-free.
type sseTraceOutputAccumulator struct {
	answer     strings.Builder
	refs       []langfuse.TraceReference
	isFallback bool
	observed   bool
}

func newSSETraceOutputAccumulator(ctx context.Context) *sseTraceOutputAccumulator {
	if !langfuse.IsTraceRecording(ctx) {
		return nil
	}
	return &sseTraceOutputAccumulator{}
}

func (a *sseTraceOutputAccumulator) observe(evt interfaces.StreamEvent) {
	if a == nil {
		return
	}
	switch evt.Type {
	case types.ResponseTypeAnswer:
		a.observed = true
		if remaining := traceAnswerByteBudget - a.answer.Len(); remaining > 0 && evt.Content != "" {
			chunk := evt.Content
			if len(chunk) > remaining {
				cut := remaining
				for cut > 0 && !utf8.RuneStart(chunk[cut]) {
					cut--
				}
				chunk = chunk[:cut]
			}
			a.answer.WriteString(chunk)
		}
		if fb, ok := evt.Data["is_fallback"].(bool); ok && fb {
			a.isFallback = true
		}
	case types.ResponseTypeReferences:
		refs := traceReferencesFromEventData(evt.Data["references"])
		if refs == nil {
			return
		}
		a.observed = true
		a.refs = refs
	}
}

// flush records the accumulated output only if the handler has not already
// set the authoritative one. Safe after the trace finished (no-op).
func (a *sseTraceOutputAccumulator) flush(ctx context.Context) {
	if a == nil || !a.observed {
		return
	}
	output := langfuse.BuildQAOutput(a.answer.String(), a.refs, a.isFallback)
	langfuse.SetTraceOutputFromContextIfUnset(ctx, output)
}

func traceReferencesFromEventData(raw interface{}) []langfuse.TraceReference {
	switch refs := raw.(type) {
	case types.References:
		return langfuse.ReferencesFromSearchResults(refs)
	case []*types.SearchResult:
		return langfuse.ReferencesFromSearchResults(refs)
	case []interface{}:
		results := make([]*types.SearchResult, 0, min(len(refs), langfuse.TraceIOMaxReferences))
		for _, item := range refs {
			if len(results) >= langfuse.TraceIOMaxReferences {
				break
			}
			switch ref := item.(type) {
			case *types.SearchResult:
				results = append(results, ref)
			case map[string]interface{}:
				id, _ := ref["id"].(string)
				kid, _ := ref["knowledge_id"].(string)
				kTitle, _ := ref["knowledge_title"].(string)
				kFile, _ := ref["knowledge_filename"].(string)
				results = append(results, &types.SearchResult{
					ID:                id,
					KnowledgeID:       kid,
					KnowledgeTitle:    kTitle,
					KnowledgeFilename: kFile,
				})
			}
		}
		return langfuse.ReferencesFromSearchResults(results)
	}
	return nil
}
