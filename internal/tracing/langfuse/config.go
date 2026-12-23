// Package langfuse implements WeKnora's Langfuse/LiteFuse LLM tracing client on
// top of the OpenTelemetry Go SDK. It records chat/embedding/rerank/VLM/ASR
// generations plus the surrounding agent/HTTP/asynq spans as OTLP/HTTP spans
// to a Langfuse v3+ or LiteFuse backend (POST /api/public/otel/v1/traces).
//
// The integration is fully opt-in: when disabled (the default), every public
// entry point is a cheap no-op, so callers can wire them unconditionally. A
// W3C traceparent propagated from upstream callers (e.g. sop3) is inherited so
// WeKnora's trace shares the upstream trace id — correlating runs across
// services in the LiteFuse UI.
package langfuse

import (
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Config holds the runtime configuration for the Langfuse client.
//
// In practice users enable Langfuse purely through environment variables —
// Host / PublicKey / SecretKey — which matches every other Langfuse SDK and
// keeps WeKnora's YAML config free of secrets.
type Config struct {
	// Enabled is the master switch. If false the entire package is a no-op.
	Enabled bool
	// Host is the Langfuse base URL, e.g. https://cloud.langfuse.com or
	// https://us.cloud.langfuse.com or a self-hosted address.
	Host string
	// PublicKey / SecretKey are the project credentials used for Basic Auth.
	PublicKey string
	SecretKey string
	// FlushAt flushes the queued events once the buffer reaches this size.
	FlushAt int
	// FlushInterval is the maximum time between automatic flushes.
	FlushInterval time.Duration
	// QueueSize bounds the in-memory buffer to avoid unbounded growth if the
	// Langfuse endpoint is unreachable.
	QueueSize int
	// RequestTimeout is the HTTP timeout for a single ingestion batch.
	RequestTimeout time.Duration
	// HTTPClient optionally supplies the OTLP transport.
	HTTPClient *http.Client
	// Release / Environment are attached to every trace for filtering in the
	// Langfuse UI (e.g. release="v0.4.2", environment="production").
	Release     string
	Environment string
	// SampleRate (0..1) controls trace sampling. An unset struct literal (zero
	// value without LoadConfigFromEnv / WithSampleRate) defaults to 1.0; an
	// explicit 0 (e.g. LANGFUSE_SAMPLE_RATE=0) disables trace sampling.
	SampleRate    float64
	sampleRateSet bool
	// Debug enables verbose logging of batch send errors.
	Debug bool

	// testExporter, when non-nil, replaces the real OTLP exporter. Tests use
	// it to inject an in-memory span exporter (tracetest.InMemoryExporter) so
	// they can assert on exported spans deterministically without an HTTP
	// server. Init registers it with a SimpleSpanProcessor (synchronous
	// export on span End) when set. Unexported — production never sets it.
	testExporter sdktrace.SpanExporter
}

// WithSampleRate returns a copy of c with an explicit sampling ratio in [0, 1],
// allowing programmatic callers to distinguish an explicit 0 from an omitted
// SampleRate field in a struct literal.
func (c Config) WithSampleRate(rate float64) Config {
	c.SampleRate = rate
	c.sampleRateSet = true
	return c
}

func (c Config) effectiveSampleRate() float64 {
	if c.sampleRateSet {
		return c.SampleRate
	}
	if c.SampleRate == 0 {
		return 1.0
	}
	return c.SampleRate
}

// LoadConfigFromEnv builds a Config by reading the LANGFUSE_* environment
// variables, mirroring the official Python / JS SDK conventions.
func LoadConfigFromEnv() Config {
	cfg := Config{
		Host:           firstNonEmpty(os.Getenv("LANGFUSE_HOST"), "https://cloud.langfuse.com"),
		PublicKey:      strings.TrimSpace(os.Getenv("LANGFUSE_PUBLIC_KEY")),
		SecretKey:      strings.TrimSpace(os.Getenv("LANGFUSE_SECRET_KEY")),
		Release:        strings.TrimSpace(os.Getenv("LANGFUSE_RELEASE")),
		Environment:    strings.TrimSpace(os.Getenv("LANGFUSE_ENVIRONMENT")),
		FlushAt:        15,
		FlushInterval:  3 * time.Second,
		QueueSize:      2048,
		RequestTimeout: 10 * time.Second,
		SampleRate:     1.0,
		sampleRateSet:  true,
	}

	if v := strings.TrimSpace(os.Getenv("LANGFUSE_ENABLED")); v != "" {
		cfg.Enabled = parseBool(v)
	} else if cfg.PublicKey != "" && cfg.SecretKey != "" {
		// Auto-enable when credentials are present — matches the Python SDK.
		cfg.Enabled = true
	}

	if v := strings.TrimSpace(os.Getenv("LANGFUSE_FLUSH_AT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.FlushAt = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGFUSE_FLUSH_INTERVAL")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.FlushInterval = d
		} else if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.FlushInterval = time.Duration(n) * time.Second
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGFUSE_QUEUE_SIZE")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.QueueSize = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGFUSE_REQUEST_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.RequestTimeout = d
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGFUSE_SAMPLE_RATE")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && f >= 0 && f <= 1 {
			cfg.SampleRate = f
			cfg.sampleRateSet = true
		}
	}
	if v := strings.TrimSpace(os.Getenv("LANGFUSE_DEBUG")); v != "" {
		cfg.Debug = parseBool(v)
	}

	return cfg
}

// HasCredentials reports whether Prompt Management requests can authenticate.
// It is intentionally independent of LANGFUSE_ENABLED so static prompt
// publication is controlled solely by its required credentials.
func (c Config) HasCredentials() bool {
	return strings.TrimSpace(c.PublicKey) != "" && strings.TrimSpace(c.SecretKey) != ""
}

// Validate verifies required fields are present when Langfuse is enabled.
func (c Config) Validate() error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Host) == "" {
		return fmt.Errorf("langfuse: host is required when enabled")
	}
	if c.PublicKey == "" || c.SecretKey == "" {
		return fmt.Errorf("langfuse: public_key and secret_key are required when enabled")
	}
	if math.IsNaN(c.SampleRate) || c.SampleRate < 0 || c.SampleRate > 1 {
		return fmt.Errorf("langfuse: sample_rate must be within [0, 1], got %v", c.SampleRate)
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "t", "yes", "y", "on":
		return true
	}
	return false
}
