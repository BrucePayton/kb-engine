// Package langfusetest captures serialized OTLP requests in memory for integration tests.
package langfusetest

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/stretchr/testify/require"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type Collector struct {
	mu    sync.Mutex
	spans []*tracepb.Span
}

func Start(t *testing.T) (*langfuse.Manager, *Collector) {
	t.Helper()
	c := &Collector{}
	mgr, err := langfuse.Init(langfuse.Config{
		Enabled: true, Host: "http://collector.test", PublicKey: "fixture-public", SecretKey: "fixture-secret",
		FlushAt: 16, FlushInterval: time.Hour, QueueSize: 32, RequestTimeout: time.Second, SampleRate: 1,
		HTTPClient: &http.Client{Transport: c},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, mgr.Shutdown(context.Background())) })
	return mgr, c
}

func (c *Collector) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var batch collector.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &batch); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, resource := range batch.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			c.spans = append(c.spans, scope.Spans...)
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-protobuf"}}, Body: http.NoBody}, nil
}

func (c *Collector) Spans() []*tracepb.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*tracepb.Span(nil), c.spans...)
}
