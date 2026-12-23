package langfuse

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// propagator is the W3C TraceContext propagator used to extract/inject
// traceparent across process boundaries (HTTP requests from sop3, asynq
// payloads). It is a package-level value rather than the global OTel
// propagator so tests remain isolated and Init never mutates global state.
var propagator = propagation.TraceContext{}

// Manager is the public façade of the langfuse package. A singleton is
// installed via Init(); callers should treat a nil *Manager as "disabled"
// and still invoke methods — every public method tolerates a nil receiver.
type Manager struct {
	cfg Config

	tp          *sdktrace.TracerProvider
	tracer      trace.Tracer
	batchTP     *sdktrace.TracerProvider
	batchTracer trace.Tracer
	// flushMu prevents concurrent request completions from issuing overlapping
	// ForceFlush calls against the shared BatchSpanProcessor/exporter.
	flushMu sync.Mutex

	closed         atomic.Bool
	promptVersions sync.Map // promptVersionKey -> promptVersionEntry
}

var (
	globalMu sync.RWMutex
	global   *Manager
)

// Init builds a Manager from cfg and installs it as the package-wide
// singleton. When cfg.Enabled is false this returns a disabled manager that
// behaves as a no-op for every public method.
func Init(cfg Config) (*Manager, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg}
	sampleRate := cfg.effectiveSampleRate()
	if cfg.Enabled {
		resAttrs := []attribute.KeyValue{
			attribute.String("service.name", "weknora"),
			attribute.String(attrLangfusePubKey, cfg.PublicKey),
		}
		if cfg.Environment != "" {
			resAttrs = append(resAttrs, attribute.String(attrEnvironment, cfg.Environment))
		}
		if cfg.Release != "" {
			resAttrs = append(resAttrs, attribute.String(attrRelease, cfg.Release))
		}
		res, err := resource.New(context.Background(), resource.WithAttributes(resAttrs...))
		if err != nil {
			return nil, err
		}
		sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(sampleRate))
		if sampleRate <= 0 {
			sampler = sdktrace.NeverSample()
		}
		newProvider := func() (*sdktrace.TracerProvider, error) {
			var sp sdktrace.SpanProcessor
			if cfg.testExporter != nil {
				sp = sdktrace.NewSimpleSpanProcessor(cfg.testExporter)
			} else {
				exp, err := newExporter(context.Background(), cfg)
				if err != nil {
					return nil, err
				}
				sp = sdktrace.NewBatchSpanProcessor(exp,
					sdktrace.WithBatchTimeout(cfg.FlushInterval),
					sdktrace.WithMaxExportBatchSize(cfg.FlushAt),
					sdktrace.WithMaxQueueSize(cfg.QueueSize),
				)
			}
			return sdktrace.NewTracerProvider(
				sdktrace.WithResource(res),
				sdktrace.WithSpanProcessor(sp),
				sdktrace.WithSampler(sampler),
			), nil
		}
		newTracer := func(tp *sdktrace.TracerProvider) trace.Tracer {
			return tp.Tracer(langfuseScopeName,
				trace.WithInstrumentationVersion(langfuseScopeVersion),
				trace.WithInstrumentationAttributes(attribute.String("public_key", cfg.PublicKey)),
			)
		}
		m.tp, err = newProvider()
		if err != nil {
			return nil, err
		}
		m.tracer = newTracer(m.tp)
		m.batchTracer = m.tracer
		if cfg.testExporter == nil {
			// Keep batch-only spans (IM QA, ci-eval) off the queue that online HTTP traces flush.
			m.batchTP, err = newProvider()
			if err != nil {
				_ = m.tp.Shutdown(context.Background())
				return nil, err
			}
			m.batchTracer = newTracer(m.batchTP)
		}
	}

	globalMu.Lock()
	global = m
	globalMu.Unlock()

	if cfg.Enabled {
		logger.Infof(context.Background(),
			"[Langfuse] enabled host=%s flush_at=%d flush_interval=%s sample_rate=%.2f (OTLP/OTel SDK)",
			cfg.Host, cfg.FlushAt, cfg.FlushInterval, sampleRate,
		)
	}
	return m, nil
}

// GetManager returns the installed singleton, or nil if Init has not been
// called. Callers must tolerate a nil return.
func GetManager() *Manager {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return global
}

// Enabled reports whether the manager would actually emit spans.
func (m *Manager) Enabled() bool {
	return m != nil && m.cfg.Enabled && !m.closed.Load() && m.tp != nil
}

// Tracer exposes the OTel tracer so middleware can create spans directly
// when needed (e.g. extracting a remote traceparent). Returns a no-op tracer
// when disabled.
func (m *Manager) Tracer() trace.Tracer {
	if !m.Enabled() {
		return noop.NewTracerProvider().Tracer(langfuseScopeName)
	}
	return m.tracer
}

func (m *Manager) tracerFor(ctx context.Context) trace.Tracer {
	if batchExport(ctx) && m.batchTracer != nil {
		return m.batchTracer
	}
	return m.tracer
}

// ForceFlush explicitly drains both export queues.
func (m *Manager) ForceFlush(ctx context.Context) error {
	if m == nil || !m.Enabled() {
		return nil
	}
	err := m.flushPrimary(ctx)
	if m.batchTP != nil {
		err = errors.Join(err, m.batchTP.ForceFlush(ctx))
	}
	return err
}

func (m *Manager) flushPrimary(ctx context.Context) error {
	m.flushMu.Lock()
	defer m.flushMu.Unlock()
	return m.tp.ForceFlush(ctx)
}

// flushCompletedTrace is the durability boundary for non-batch root traces.
// Batch-exported traces (IM QA, ci-eval) deliberately skip this so they never
// contend on flushMu.
func (m *Manager) flushCompletedTrace(source string) {
	if m == nil || !m.Enabled() {
		return
	}
	const timeout = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := m.flushPrimary(ctx); err != nil {
		logger.Errorf(context.Background(), "[Langfuse] force flush failed source=%s: %v", source, err)
		return
	}
	if m.cfg.Debug {
		logger.Debugf(context.Background(), "[Langfuse] force flush completed source=%s", source)
	}
}

// Shutdown flushes pending spans and releases the exporter. Safe to call
// multiple times.
func (m *Manager) Shutdown(ctx context.Context) error {
	if m == nil || !m.cfg.Enabled || m.tp == nil {
		return nil
	}
	if !m.closed.CompareAndSwap(false, true) {
		return nil
	}
	if m.batchTP == nil {
		return m.tp.Shutdown(ctx)
	}
	done := make(chan error, 1)
	go func() { done <- m.batchTP.Shutdown(ctx) }()
	return errors.Join(m.tp.Shutdown(ctx), <-done)
}
