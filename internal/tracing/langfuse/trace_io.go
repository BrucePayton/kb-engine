package langfuse

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"go.opentelemetry.io/otel/attribute"
)

// Root-trace I/O budgets (cross-repo contract v2.1). Langfuse v4 Annotation
// Queues only render the root observation's input/output, so the question and
// final answer must live on the root span — but bounded, so a long answer
// cannot bloat every exported span batch.
const (
	// TraceIOMaxRunes caps every string value written to root input/output.
	TraceIOMaxRunes = 4000
	// TraceIOMaxReferences caps the references list on the root output.
	TraceIOMaxReferences = 10
	// traceIOMaxTitleRunes caps a single reference title.
	traceIOMaxTitleRunes = 256
)

// TraceReference is the compact citation shape stored on the root output.
type TraceReference struct {
	Title       string `json:"title"`
	KnowledgeID string `json:"knowledge_id"`
	ChunkID     string `json:"chunk_id"`
}

// truncateIO bounds s to at most maxRunes runes (the marker included).
func truncateIO(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) > maxRunes {
		count, last := 0, 0
		for i := range s {
			if count == maxRunes {
				return s[:last] + "…"
			}
			last = i
			count++
		}
	}
	return s
}

// BuildQAInput assembles the root-trace input for a QA turn.
func BuildQAInput(query, qaMode, channel string, kbIDs []string, agentID string) map[string]interface{} {
	if kbIDs == nil {
		kbIDs = []string{}
	}
	return map[string]interface{}{
		"agent_id":           agentID,
		"query":              truncateIO(query, TraceIOMaxRunes),
		"qa_mode":            qaMode,
		"channel":            channel,
		"knowledge_base_ids": kbIDs,
	}
}

// BuildQAOutput assembles the root-trace output for a QA turn.
func BuildQAOutput(answer string, refs []TraceReference, isFallback bool) map[string]interface{} {
	return map[string]interface{}{
		"answer":      truncateIO(answer, TraceIOMaxRunes),
		"references":  capReferences(refs),
		"is_fallback": isFallback,
	}
}

func capReferences(refs []TraceReference) []TraceReference {
	n := len(refs)
	if n > TraceIOMaxReferences {
		n = TraceIOMaxReferences
	}
	out := make([]TraceReference, 0, n)
	for _, r := range refs[:n] {
		r.Title = truncateIO(r.Title, traceIOMaxTitleRunes)
		out = append(out, r)
	}
	return out
}

// ReferencesFromSearchResults converts answer citations to the compact
// root-output shape (at most TraceIOMaxReferences entries, never content).
func ReferencesFromSearchResults(results []*types.SearchResult) []TraceReference {
	out := make([]TraceReference, 0, minInt(len(results), TraceIOMaxReferences))
	for _, r := range results {
		if len(out) >= TraceIOMaxReferences {
			break
		}
		if r == nil {
			continue
		}
		title := r.KnowledgeTitle
		if strings.TrimSpace(title) == "" {
			title = r.KnowledgeFilename
		}
		out = append(out, TraceReference{
			Title:       truncateIO(title, traceIOMaxTitleRunes),
			KnowledgeID: r.KnowledgeID,
			ChunkID:     r.ID,
		})
	}
	return out
}

// marshalTraceIO snapshots caller-owned data and applies the same limits to
// typed structs, slices and maps. Keep numbers exact across the JSON round trip.
func marshalTraceIO(v interface{}) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil || string(raw) == "null" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value interface{}
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	bounded, _ := json.Marshal(boundTraceIO(value))
	return bounded
}

func boundTraceIO(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return truncateIO(v, TraceIOMaxRunes)
	case []interface{}:
		for i, item := range v {
			v[i] = boundTraceIO(item)
		}
	case map[string]interface{}:
		if refs, ok := v["references"].([]interface{}); ok {
			refs = refs[:min(len(refs), TraceIOMaxReferences)]
			for _, item := range refs {
				if ref, ok := item.(map[string]interface{}); ok {
					if title, ok := ref["title"].(string); ok {
						ref["title"] = truncateIO(title, traceIOMaxTitleRunes)
					}
				}
			}
			v["references"] = refs
		}
		for k, item := range v {
			v[k] = boundTraceIO(item)
		}
	}
	return value
}

func (t *Trace) recording() bool {
	return t != nil && t.span != nil && t.manager != nil && t.manager.Enabled() && t.span.IsRecording()
}

// SetInput records the root input on both langfuse.trace.input and
// langfuse.observation.input. Concurrency-safe; a no-op when Langfuse is
// disabled, when the handle has no root span, or after Finish.
func (t *Trace) SetInput(input interface{}) {
	if !t.recording() || input == nil {
		return
	}
	encoded := marshalTraceIO(input)
	if encoded == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	attr := attribute.String(attrTraceInput, string(encoded))
	t.span.SetAttributes(attr, attribute.KeyValue{Key: attrObsInput, Value: attr.Value})
}

// SetOutput stores the handler's root output; Finish prefers it over the
// caller's fallback output. Later calls replace earlier ones. Concurrency-safe;
// a no-op when disabled or after Finish.
func (t *Trace) SetOutput(output interface{}) {
	t.setOutput(output, true)
}

// SetOutputIfUnset stores output only when no handler output exists yet.
func (t *Trace) SetOutputIfUnset(output interface{}) {
	t.setOutput(output, false)
}

func (t *Trace) setOutput(output interface{}, overwrite bool) {
	if !t.recording() || output == nil {
		return
	}
	encoded := marshalTraceIO(output)
	if encoded == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.finished && (overwrite || t.output == nil) {
		t.output = encoded
	}
}

// HasOutput reports whether a handler output has been recorded.
func (t *Trace) HasOutput() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.output != nil
}

// IsTraceRecording reports whether ctx carries a live root trace.
func IsTraceRecording(ctx context.Context) bool {
	t, ok := traceFromCtx(ctx)
	return ok && t.recording()
}

// SetTraceInputFromContext sets the root input on the trace carried by ctx.
func SetTraceInputFromContext(ctx context.Context, input interface{}) {
	if t, ok := traceFromCtx(ctx); ok {
		t.SetInput(input)
	}
}

// SetTraceOutputFromContext sets the root output on the trace carried by ctx.
func SetTraceOutputFromContext(ctx context.Context, output interface{}) {
	if t, ok := traceFromCtx(ctx); ok {
		t.SetOutput(output)
	}
}

// SetTraceOutputFromContextIfUnset records output only when the handler has
// not already supplied an authoritative one (e.g. client disconnect fallback).
func SetTraceOutputFromContextIfUnset(ctx context.Context, output interface{}) {
	if t, ok := traceFromCtx(ctx); ok {
		t.SetOutputIfUnset(output)
	}
}
