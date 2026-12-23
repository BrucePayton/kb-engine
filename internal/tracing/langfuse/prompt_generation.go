package langfuse

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync/atomic"
	"time"
)

// PromptGenerationTrace correlates model requests and resumable work belonging
// to the same generation, even when they run in different Asynq traces.
type PromptGenerationTrace struct {
	JobID           string
	Attempt         int
	Epoch           int
	WorkKey         string
	WorkAttempt     int
	Stage           string
	LibraryID       string
	Batch           string
	Call            int
	SourceCount     int
	TemplateID      string
	TemplateDigest  string
	ContractVersion string
}

type promptGenerationContextKey struct{}

// WithPromptGeneration adds stage metadata without discarding the enclosing
// work's identity. All fields are identifiers or counters, not prompt text.
func WithPromptGeneration(ctx context.Context, fields PromptGenerationTrace) context.Context {
	current, _ := ctx.Value(promptGenerationContextKey{}).(PromptGenerationTrace)
	if fields.JobID == "" {
		fields.JobID = current.JobID
	}
	if fields.Attempt == 0 {
		fields.Attempt = current.Attempt
	}
	if fields.Epoch == 0 {
		fields.Epoch = current.Epoch
	}
	if fields.WorkKey == "" {
		fields.WorkKey = current.WorkKey
	}
	if fields.WorkAttempt == 0 {
		fields.WorkAttempt = current.WorkAttempt
	}
	if fields.Stage == "" {
		fields.Stage = current.Stage
	}
	if fields.LibraryID == "" {
		fields.LibraryID = current.LibraryID
	}
	if fields.Batch == "" {
		fields.Batch = current.Batch
	}
	if fields.SourceCount == 0 {
		fields.SourceCount = current.SourceCount
	}
	if fields.ContractVersion == "" {
		fields.ContractVersion = current.ContractVersion
	}
	return context.WithValue(ctx, promptGenerationContextKey{}, fields)
}

func (f PromptGenerationTrace) metadata() map[string]interface{} {
	metadata := make(map[string]interface{})
	for name, value := range map[string]string{
		"prompt_generation_id": f.JobID,
		"prompt_work_key":      f.WorkKey,
		"prompt_stage":         f.Stage,
		"knowledge_base_id":    f.LibraryID,
		"prompt_batch":         f.Batch,
		"prompt_template_id":   f.TemplateID,
		"prompt_digest":        f.TemplateDigest,
		"prompt_contract":      f.ContractVersion,
	} {
		if value != "" {
			metadata[name] = value
		}
	}
	for name, value := range map[string]int{
		"prompt_attempt":      f.Attempt,
		"prompt_epoch":        f.Epoch,
		"prompt_work_attempt": f.WorkAttempt,
		"prompt_call":         f.Call,
		"prompt_source_count": f.SourceCount,
	} {
		if value != 0 {
			metadata[name] = value
		}
	}
	return metadata
}

type promptWorkTiming struct {
	started    time.Time
	resource   atomic.Int64
	model      atomic.Int64
	modelCalls atomic.Int64
}

type promptWorkTimingKey struct{}

// StartPromptWork records queue latency after the work became eligible.
func StartPromptWork(ctx context.Context, fields PromptGenerationTrace, readyAt time.Time) (context.Context, *Span) {
	manager := GetManager()
	ctx = WithPromptGeneration(ctx, fields)
	if !manager.Enabled() {
		return ctx, &Span{manager: manager}
	}
	started := time.Now()
	merged, _ := ctx.Value(promptGenerationContextKey{}).(PromptGenerationTrace)
	metadata := merged.metadata()
	if !readyAt.IsZero() {
		metadata["queue_wait_ms"] = max(int64(0), started.Sub(readyAt).Milliseconds())
	}
	ctx, span := manager.StartSpan(ctx, SpanOptions{Name: "agent.prompt.work", Metadata: metadata})
	timing := &promptWorkTiming{started: started}
	span.promptWork = timing
	ctx = context.WithValue(ctx, promptWorkTimingKey{}, timing)
	return ctx, span
}

// BeginPromptResourceWait is active only inside a traced prompt work.
func BeginPromptResourceWait(ctx context.Context) func() {
	timing, _ := ctx.Value(promptWorkTimingKey{}).(*promptWorkTiming)
	if timing == nil {
		return func() {}
	}
	start := time.Now()
	return func() { timing.resource.Add(int64(time.Since(start))) }
}

func (t *promptWorkTiming) metadata() map[string]interface{} {
	elapsed := time.Since(t.started)
	resource := time.Duration(t.resource.Load())
	model := time.Duration(t.model.Load())
	return map[string]interface{}{
		"resource_admission_ms": resource.Milliseconds(),
		"model_request_ms":      model.Milliseconds(),
		"model_observations":    t.modelCalls.Load(),
		"local_processing_ms":   max(time.Duration(0), elapsed-resource-model).Milliseconds(),
	}
}

// PromptContentDigest hashes the precise template content sent to the static
// prompt registry.
func PromptContentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
