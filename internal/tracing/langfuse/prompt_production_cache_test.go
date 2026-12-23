package langfuse

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const productionName = "weknora/t7/agent/a/business"

func productionServer(t *testing.T, handler http.HandlerFunc) Config {
	t.Helper()
	InvalidateProductionPromptCache()
	t.Cleanup(func() { InvalidateProductionPromptCache() })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return Config{Host: server.URL, PublicKey: "pk", SecretKey: "sk"}
}

func TestProductionPromptCacheTTL(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%t", missing), func(t *testing.T) {
			var calls atomic.Int32
			cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/public/v2/prompts/"+url.PathEscape(productionName), r.URL.EscapedPath())
				assert.Equal(t, url.Values{"label": {"production"}, "resolve": {"true"}}, r.URL.Query())
				user, password, ok := r.BasicAuth()
				assert.True(t, ok)
				assert.Equal(t, "pk", user)
				assert.Equal(t, "sk", password)
				version := calls.Add(1)
				if missing && version == 1 {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprintf(w, `{"name":%q,"prompt":"body","version":%d,"config":{"flag":true}}`, productionName, version)
			})
			before := time.Now()
			for range 2 {
				rec, found, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
				require.NoError(t, err)
				require.Equal(t, !missing, found)
				if missing {
					require.Nil(t, rec)
				} else {
					require.Equal(t, "body", rec.Content)
					require.Equal(t, true, rec.Config["flag"])
					rec.Content, rec.Config["flag"] = "changed", false
				}
			}
			require.EqualValues(t, 1, calls.Load())
			key := productionPromptCacheKey{host: cfg.Host, publicKey: cfg.PublicKey, name: productionName}
			productionPromptStore.mu.Lock()
			entry := productionPromptStore.items[key]
			expiry := entry.expiresAt
			entry.expiresAt = before
			productionPromptStore.items[key] = entry
			productionPromptStore.mu.Unlock()
			require.Equal(t, missing, entry.notFound)
			require.False(t, expiry.Before(before.Add(30*time.Second)))
			require.False(t, expiry.After(time.Now().Add(30*time.Second)))
			rec, found, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, 2, rec.Version)
			require.EqualValues(t, 2, calls.Load())
		})
	}
}

type productionWaitContext struct {
	context.Context
	once   sync.Once
	joined chan<- struct{}
}

func (c *productionWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { c.joined <- struct{}{} })
	return c.Context.Done()
}

func TestProductionPromptSingleflight(t *testing.T) {
	const n = 16
	var calls atomic.Int32
	release := make(chan struct{})
	cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-release
		fmt.Fprint(w, `{"prompt":"shared","version":3}`)
	})
	joined := make(chan struct{}, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			ctx := &productionWaitContext{Context: t.Context(), joined: joined}
			rec, found, err := FetchProductionPromptCached(ctx, cfg, productionName)
			assert.NoError(t, err)
			assert.True(t, found)
			if assert.NotNil(t, rec) {
				assert.Equal(t, "shared", rec.Content)
			}
		})
	}
	timeout := time.After(2 * time.Second)
	for range n {
		select {
		case <-joined:
		case <-timeout:
			close(release)
			wg.Wait()
			t.Fatal("callers did not join the flight")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := FetchProductionPromptCached(ctx, cfg, productionName)
	close(release)
	wg.Wait()
	require.ErrorIs(t, err, context.Canceled)
	require.EqualValues(t, 1, calls.Load())
}

func TestProductionPromptInvalidateDuringFetch(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
		version := calls.Add(1)
		if version == 1 {
			close(started)
			<-release
		}
		fmt.Fprintf(w, `{"prompt":"body","version":%d}`, version)
	})
	first := make(chan error, 1)
	go func() {
		_, _, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
		first <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("first fetch did not start")
	}
	InvalidateProductionPromptCache(productionName)
	rec, found, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
	close(release)
	require.NoError(t, <-first)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, rec.Version)
	rec, found, err = FetchProductionPromptCached(t.Context(), cfg, productionName)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, 2, rec.Version)
	require.EqualValues(t, 2, calls.Load())
}

func TestProductionPromptFetchFailuresAreRetryable(t *testing.T) {
	for _, failure := range []string{"503", "blank", "timeout"} {
		t.Run(failure, func(t *testing.T) {
			var calls atomic.Int32
			cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					switch failure {
					case "503":
						w.WriteHeader(http.StatusServiceUnavailable)
					case "blank":
						fmt.Fprint(w, `{"prompt":"   "}`)
					case "timeout":
						select {
						case <-r.Context().Done():
						case <-time.After(1500 * time.Millisecond):
							fmt.Fprint(w, `{"prompt":"late"}`)
						}
					}
					return
				}
				fmt.Fprint(w, `{"prompt":"recovered"}`)
			})
			start := time.Now()
			rec, found, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
			elapsed := time.Since(start)
			require.Error(t, err)
			require.False(t, found)
			require.Nil(t, rec)
			if failure == "timeout" {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.LessOrEqual(t, ProductionPromptFetchTimeout, 800*time.Millisecond)
				require.LessOrEqual(t, elapsed, 800*time.Millisecond)
			}
			rec, found, err = FetchProductionPromptCached(t.Context(), cfg, productionName)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, "recovered", rec.Content)
			require.EqualValues(t, 2, calls.Load())
		})
	}
}

func TestPublishDynamicPromptProductionLabels(t *testing.T) {
	for _, tc := range []struct {
		name         string
		skip         bool
		labels, want []string
	}{
		{"default", false, nil, []string{"production"}},
		{"background", true, nil, []string{}},
		{"reserved", true, []string{"latest", " "}, []string{}},
		{"explicit", true, []string{"review", "latest", "Review"}, []string{"review"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					assert.Equal(t, "latest", r.URL.Query().Get("label"))
					w.WriteHeader(http.StatusNotFound)
					return
				}
				posts.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/public/v2/prompts", r.URL.Path)
				var body struct {
					Labels []string `json:"labels"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.Equal(t, tc.want, body.Labels)
				fmt.Fprint(w, `{"version":1,"prompt":"body"}`)
			})
			_, err := NewPromptSyncClient(cfg).PublishDynamicPrompt(t.Context(), PromptRecord{
				Name: productionName, Content: "body", Labels: tc.labels, SkipDefaultProductionLabel: tc.skip,
			})
			require.NoError(t, err)
			require.EqualValues(t, 1, posts.Load())
		})
	}
}

func TestInvalidateProductionPromptCacheScopes(t *testing.T) {
	var calls atomic.Int32
	cfg := productionServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	for _, name := range []string{
		productionName, "weknora/t7/agent/a/enhanced", "weknora/t7/agent/a/dynamic",
		"weknora/t7/agent/ab/business", "weknora/t7/kb/k/strategy", "weknora/t70/agent/a/business",
	} {
		_, found, err := FetchProductionPromptCached(t.Context(), cfg, name)
		require.NoError(t, err)
		require.False(t, found)
	}
	cfg.PublicKey = "other"
	_, _, err := FetchProductionPromptCached(t.Context(), cfg, productionName)
	require.NoError(t, err)
	require.EqualValues(t, 7, calls.Load())
	require.Zero(t, InvalidateProductionPromptCache(" "))
	require.Equal(t, 2, InvalidateProductionPromptCache(" "+productionName+" ", productionName))
	require.Equal(t, 2, InvalidateProductionPromptCacheForTenant(7, "a"))
	require.Equal(t, 2, InvalidateProductionPromptCacheForTenant(7, ""))
	require.Equal(t, 1, InvalidateProductionPromptCache())
	require.Zero(t, InvalidateProductionPromptCache())
}
