package langfuse

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Trace represents an active root observation. A Trace is conceptually one
// "request" (e.g. a chat turn). Generations and spans attached to it roll up
// as children in the Langfuse UI. It wraps an OpenTelemetry root span; its
// ID is the OTel trace id (W3C 32-hex), which — when the request carried a
// traceparent header — is the upstream caller's trace id (sop3 correlation).
type Trace struct {
	ID          string
	span        trace.Span
	manager     *Manager
	batchExport bool
	environment string
	mu          sync.Mutex
	// metadata holds the metadata set at StartTrace and enriched via
	// MergeMetadata so Finish can serialize the unified map.
	metadata map[string]interface{}
	tags     []string
	// output is the handler-supplied root output (SetOutput); when set it
	// takes precedence over the fallback passed to Finish.
	output json.RawMessage
	// finished turns later SetInput/SetOutput/Finish calls into no-ops.
	finished bool
}

type envOverrideContextKey struct{}

// WithEnvironmentOverride binds a per-request Langfuse environment override
// (e.g. "ci-eval" for authorized offline regression runs) onto ctx so both the
// root Trace and all child Spans/Generations emit that environment attribute.
func WithEnvironmentOverride(ctx context.Context, env string) context.Context {
	if env == "" {
		return ctx
	}
	return context.WithValue(ctx, envOverrideContextKey{}, env)
}

func resolveEffectiveEnvironment(ctx context.Context, explicit, fallback string) string {
	if explicit != "" {
		return explicit
	}
	if ctx != nil {
		if v, ok := ctx.Value(envOverrideContextKey{}).(string); ok && v != "" {
			return v
		}
	}
	if t, ok := traceFromCtx(ctx); ok && t != nil && t.environment != "" {
		return t.environment
	}
	return fallback
}

// Generation represents a single model invocation (LLM / embedding / VLM / ASR).
type Generation struct {
	ID      string
	span    trace.Span
	manager *Manager
	model   string
	name    string
	// autoTrace is a non-nil root trace this generation implicitly opened
	// because ctx carried none; Finish must End it so the root is exported.
	autoTrace  *Trace
	promptWork *promptWorkTiming
	started    time.Time
}

// Span represents a logical unit of work that isn't itself an LLM call — for
// example an asynq task execution, a pipeline stage, or a document-processing
// step. Generations and nested spans attach as children via the OTel span
// context (parenting is automatic through trace.SpanFromContext).
type Span struct {
	ID      string
	span    trace.Span
	manager *Manager
	name    string
	// metadata holds the metadata set at StartSpan so Finish can merge (not
	// overwrite) the finish-time metadata into it before serializing.
	metadata map[string]interface{}
	// autoTrace is a non-nil root trace this span implicitly opened because
	// ctx carried none; Finish must End it so the root is exported.
	autoTrace  *Trace
	promptWork *promptWorkTiming
}

// TraceOptions configures a new trace.
type TraceOptions struct {
	Name        string
	UserID      string
	SessionID   string
	Input       interface{}
	Metadata    map[string]interface{}
	Tags        []string
	Environment string
	Release     string
}

// GenerationOptions configures a new generation observation.
type GenerationOptions struct {
	Name            string
	Model           string
	Input           interface{}
	Metadata        map[string]interface{}
	ModelParameters map[string]interface{}
}

// SpanOptions configures a new SPAN observation.
type SpanOptions struct {
	Name     string
	Input    interface{}
	Metadata map[string]interface{}
}

// StartTrace opens a root span. When ctx carries a remote SpanContext (from a
// W3C traceparent extracted by GinMiddleware), the root span inherits the
// upstream trace id — this is what makes a sop3 or kb-engine-eval run and its
// WeKnora call land under the same trace in Langfuse.
func (m *Manager) StartTrace(ctx context.Context, opts TraceOptions) (context.Context, *Trace) {
	if !m.Enabled() {
		return ctx, &Trace{manager: m}
	}
	name := opts.Name
	attrs := []attribute.KeyValue{attribute.String(attrObsType, obsTypeTrace)}
	if opts.Name != "" {
		attrs = append(attrs, attribute.String(attrTraceName, opts.Name))
	}
	if opts.UserID != "" {
		attrs = append(attrs, attribute.String(attrUserID, opts.UserID))
	}
	if opts.SessionID != "" {
		attrs = append(attrs, attribute.String(attrSessionID, opts.SessionID))
	}
	env := resolveEffectiveEnvironment(ctx, opts.Environment, m.cfg.Environment)
	if env != "" {
		attrs = append(attrs, attribute.String(attrEnvironment, env))
	}
	rel := opts.Release
	if rel == "" {
		rel = m.cfg.Release
	}
	if rel != "" {
		attrs = append(attrs, attribute.String(attrRelease, rel))
	}
	input := jsonAttr(attrTraceInput, opts.Input)
	attrs = append(attrs, input, attribute.KeyValue{Key: attrObsInput, Value: input.Value})
	attrs = append(attrs, jsonAttr(attrTraceMetadata, opts.Metadata))
	if len(opts.Tags) > 0 {
		attrs = append(attrs, jsonAttr(attrTraceTags, opts.Tags))
	}
	ctx, span := m.tracerFor(ctx).Start(ctx, name, trace.WithTimestamp(time.Now()), trace.WithAttributes(attrs...))
	t := &Trace{
		ID:          span.SpanContext().TraceID().String(),
		span:        span,
		manager:     m,
		metadata:    mergeMetadata(nil, opts.Metadata),
		tags:        dedupStrings(opts.Tags),
		batchExport: batchExport(ctx),
		environment: env,
	}
	return withTrace(ctx, t), t
}

// MergeMetadata safely merges extra key-value fields into an active Trace's
// metadata so async QA handlers can attach tenant/session/message IDs before
// GinMiddleware or IM finishes the root trace.
func (t *Trace) MergeMetadata(fields map[string]interface{}) {
	if t == nil || len(fields) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.metadata = mergeMetadata(t.metadata, fields)
}

// AddTags appends unique non-empty tags onto an active Trace.
func (t *Trace) AddTags(tags ...string) {
	if t == nil || len(tags) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tags = dedupStrings(append(t.tags, tags...))
}

// EnrichTraceFromContext merges metadata and tags onto the root Trace carried
// by ctx (if any). Safe no-op when Langfuse is disabled or ctx has no Trace.
func EnrichTraceFromContext(ctx context.Context, metadata map[string]interface{}, tags ...string) {
	t, ok := traceFromCtx(ctx)
	if !ok || t == nil {
		return
	}
	t.MergeMetadata(metadata)
	t.AddTags(tags...)
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// Finish updates the trace with its final output and merges any finish-time
// metadata into the metadata set at StartTrace. Safe to call on a disabled
// trace (no-op).
//
// When a handler recorded an output via SetOutput, that output wins over the
// output argument (which callers use as a generic fallback).
func (t *Trace) Finish(output interface{}, metadata map[string]interface{}) {
	t.finish(output, metadata, nil)
}

// finish is Finish with an optional decorator applied to a copy of the
// handler-supplied map output (used by GinMiddleware to add http_status).
func (t *Trace) finish(output interface{}, metadata map[string]interface{}, decorate func(map[string]json.RawMessage)) {
	if t == nil || t.manager == nil || !t.manager.Enabled() || t.span == nil {
		return
	}
	t.mu.Lock()
	if t.finished {
		t.mu.Unlock()
		return
	}
	t.finished = true
	if len(t.output) > 0 {
		output = t.output
		if decorate != nil && t.output[0] == '{' {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(t.output, &fields); err == nil {
				decorate(fields)
				output = fields
			}
		}
	}
	merged := mergeMetadata(t.metadata, metadata)
	tags := append([]string(nil), t.tags...)
	isBatch := t.batchExport
	t.mu.Unlock()

	legacyOutput := jsonAttr(attrTraceOutput, output)
	attrs := []attribute.KeyValue{legacyOutput, {Key: attrObsOutput, Value: legacyOutput.Value}}
	if merged != nil {
		attrs = append(attrs, jsonAttr(attrTraceMetadata, merged))
	}
	if len(tags) > 0 {
		attrs = append(attrs, jsonAttr(attrTraceTags, tags))
	}
	t.span.SetAttributes(attrs...)
	t.span.End()
	if !isBatch {
		t.manager.flushCompletedTrace("trace.finish")
	}
}

// ResumeTrace reconstructs a *Trace handle from an externally-provided W3C
// trace id (and optional parent span id), without creating a new root span.
func (m *Manager) ResumeTrace(ctx context.Context, traceID, parentSpanID string) (context.Context, *Trace) {
	if m == nil || !m.Enabled() || traceID == "" {
		return ctx, nil
	}
	tid, err := trace.TraceIDFromHex(traceID)
	if err != nil {
		return ctx, nil
	}
	var sid trace.SpanID
	if parentSpanID != "" {
		if s, err := trace.SpanIDFromHex(parentSpanID); err == nil {
			sid = s
		}
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    tid,
		SpanID:     sid,
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})
	ctx = trace.ContextWithRemoteSpanContext(ctx, sc)
	t := &Trace{ID: traceID, manager: m, batchExport: batchExport(ctx)}
	return withTrace(ctx, t), t
}

func (m *Manager) reestablishParentSpan(ctx context.Context) context.Context {
	if !m.Enabled() {
		return ctx
	}
	if sp := trace.SpanFromContext(ctx); sp.IsRecording() {
		return ctx
	}
	if t, ok := traceFromCtx(ctx); ok && t != nil && t.span != nil {
		return trace.ContextWithSpan(ctx, t.span)
	}
	return ctx
}

// StartSpan opens a child span under the trace/span carried by ctx.
func (m *Manager) StartSpan(ctx context.Context, opts SpanOptions) (context.Context, *Span) {
	return m.startSpan(ctx, opts, true)
}

// StartChildSpan records a low-level operation only when its caller is already traced.
func (m *Manager) StartChildSpan(ctx context.Context, opts SpanOptions) (context.Context, *Span) {
	ctx = m.reestablishParentSpan(ctx)
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, &Span{manager: m}
	}
	return m.startSpan(ctx, opts, false)
}

func (m *Manager) startSpan(ctx context.Context, opts SpanOptions, createTrace bool) (context.Context, *Span) {
	if !m.Enabled() {
		return ctx, &Span{manager: m}
	}
	ctx = m.reestablishParentSpan(ctx)
	var autoTrace *Trace
	if _, ok := traceFromCtx(ctx); !ok && createTrace {
		ctx, autoTrace = m.StartTrace(ctx, TraceOptions{Name: opts.Name})
	}
	attrs := []attribute.KeyValue{
		attribute.String(attrObsType, obsTypeSpan),
		jsonAttr(attrObsInput, opts.Input),
		jsonAttr(attrObsMetadata, opts.Metadata),
	}
	if env := resolveEffectiveEnvironment(ctx, "", m.cfg.Environment); env != "" {
		attrs = append(attrs, attribute.String(attrEnvironment, env))
	}
	ctx, span := m.tracerFor(ctx).Start(ctx, opts.Name, trace.WithTimestamp(time.Now()), trace.WithAttributes(attrs...))
	return ctx, &Span{
		ID:        span.SpanContext().SpanID().String(),
		span:      span,
		manager:   m,
		name:      opts.Name,
		metadata:  opts.Metadata,
		autoTrace: autoTrace,
	}
}

// Finish updates a span with its final output, extra metadata and any error.
func (s *Span) Finish(output interface{}, metadata map[string]interface{}, err error) {
	if s == nil || s.manager == nil || !s.manager.Enabled() || s.span == nil {
		return
	}
	attrs := []attribute.KeyValue{jsonAttr(attrObsOutput, output)}
	if s.promptWork != nil {
		metadata = mergeMetadata(metadata, s.promptWork.metadata())
	}
	if merged := mergeMetadata(s.metadata, metadata); merged != nil {
		attrs = append(attrs, jsonAttr(attrObsMetadata, merged))
	}
	s.span.SetAttributes(attrs...)
	if err != nil {
		s.span.RecordError(err)
		s.span.SetStatus(codes.Error, err.Error())
	}
	s.span.End()
	if s.autoTrace != nil {
		s.autoTrace.Finish(nil, nil)
	}
}

// StartGeneration opens a generation observation under the trace carried by ctx.
func (m *Manager) StartGeneration(ctx context.Context, opts GenerationOptions) (context.Context, *Generation) {
	if !m.Enabled() {
		return ctx, &Generation{manager: m, model: opts.Model, name: opts.Name}
	}
	ctx = m.reestablishParentSpan(ctx)
	var autoTrace *Trace
	if _, ok := traceFromCtx(ctx); !ok {
		ctx, autoTrace = m.StartTrace(ctx, TraceOptions{Name: opts.Name})
	}
	var promptFields PromptGenerationTrace
	if ctx != nil {
		promptFields, _ = ctx.Value(promptGenerationContextKey{}).(PromptGenerationTrace)
	}
	metadata := opts.Metadata
	if promptFields.JobID != "" || promptFields.TemplateID != "" {
		metadata = mergeMetadata(metadata, promptFields.metadata())
	}
	attrs := []attribute.KeyValue{
		attribute.String(attrObsType, obsTypeGeneration),
		attribute.String(attrObsModel, opts.Model),
		jsonAttr(attrObsInput, opts.Input),
		jsonAttr(attrObsMetadata, metadata),
		jsonAttr(attrObsModelParams, opts.ModelParameters),
	}
	if env := resolveEffectiveEnvironment(ctx, "", m.cfg.Environment); env != "" {
		attrs = append(attrs, attribute.String(attrEnvironment, env))
	}
	if version := m.promptVersion(promptFields.TemplateID, promptFields.TemplateDigest); version > 0 {
		attrs = append(attrs, attribute.String(attrObsPromptName, promptFields.TemplateID), attribute.Int(attrObsPromptVersion, version))
	}
	started := time.Now()
	var timing *promptWorkTiming
	if ctx != nil {
		timing, _ = ctx.Value(promptWorkTimingKey{}).(*promptWorkTiming)
	}
	ctx, span := m.tracerFor(ctx).Start(ctx, opts.Name, trace.WithTimestamp(started), trace.WithAttributes(attrs...))
	g := &Generation{
		ID:         span.SpanContext().SpanID().String(),
		span:       span,
		manager:    m,
		model:      opts.Model,
		name:       opts.Name,
		autoTrace:  autoTrace,
		promptWork: timing,
		started:    started,
	}
	return ctx, g
}

// Finish updates a generation with its final output, token usage and any error.
func (g *Generation) Finish(output interface{}, usage *TokenUsage, err error) {
	if g == nil || g.manager == nil || !g.manager.Enabled() || g.span == nil {
		return
	}
	attrs := []attribute.KeyValue{jsonAttr(attrObsOutput, output)}
	if usage != nil {
		attrs = append(attrs, jsonAttr(attrObsUsageDetails, usage))
	}
	if g.promptWork != nil {
		g.promptWork.model.Add(int64(time.Since(g.started)))
		g.promptWork.modelCalls.Add(1)
	}
	g.span.SetAttributes(attrs...)
	if err != nil {
		g.span.RecordError(err)
		g.span.SetStatus(codes.Error, err.Error())
	}
	g.span.End()
	if g.autoTrace != nil {
		g.autoTrace.Finish(nil, nil)
	}
}

// MarkCompletionStart records the time at which the first token was received
// in a streaming generation. Langfuse surfaces this as time-to-first-token.
func (g *Generation) MarkCompletionStart(t time.Time) {
	if g == nil || g.manager == nil || !g.manager.Enabled() || g.span == nil {
		return
	}
	g.span.SetAttributes(attribute.String(attrObsCompletionStart, isoTime(t)))
}

func mergeMetadata(start, finish map[string]interface{}) map[string]interface{} {
	if len(start) == 0 && len(finish) == 0 {
		return nil
	}
	merged := make(map[string]interface{}, len(start)+len(finish))
	for k, v := range start {
		merged[k] = v
	}
	for k, v := range finish {
		merged[k] = v
	}
	return merged
}

func jsonAttr(key string, v interface{}) attribute.KeyValue {
	if v == nil {
		return attribute.KeyValue{Key: attribute.Key(key)}
	}
	b, err := json.Marshal(v)
	if err != nil {
		logger.Warnf(context.Background(), "[Langfuse] marshal attr %s failed: %v", key, err)
		return attribute.KeyValue{Key: attribute.Key(key)}
	}
	if len(b) == 0 || string(b) == "null" {
		return attribute.KeyValue{Key: attribute.Key(key)}
	}
	return attribute.String(key, string(b))
}
