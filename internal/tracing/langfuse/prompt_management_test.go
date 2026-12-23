package langfuse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPublishDynamicPromptAndHistoryAndDeepLink(t *testing.T) {
	var mu sync.Mutex
	store := map[string][]langfusePromptAPIResponse{}
	fetchCountByVersion := map[int]int{}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		escaped := r.URL.EscapedPath()
		switch {
		case r.Method == http.MethodPost && escaped == "/api/public/v2/prompts":
			var body struct {
				Name          string         `json:"name"`
				Type          string         `json:"type"`
				Prompt        string         `json:"prompt"`
				Labels        []string       `json:"labels"`
				Tags          []string       `json:"tags"`
				CommitMessage string         `json:"commitMessage"`
				Config        map[string]any `json:"config"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			ver := len(store[body.Name]) + 1
			now := time.Now().UTC()
			cm := body.CommitMessage
			entry := langfusePromptAPIResponse{
				ID:            "id-" + body.Name,
				ProjectID:     "proj-123",
				Name:          body.Name,
				Type:          body.Type,
				Prompt:        body.Prompt,
				Labels:        append(body.Labels, "latest"),
				Tags:          body.Tags,
				Version:       ver,
				CommitMessage: &cm,
				Config:        body.Config,
				CreatedAt:     &now,
				UpdatedAt:     &now,
			}
			store[body.Name] = append(store[body.Name], entry)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(entry)

		case r.Method == http.MethodGet && escaped == "/api/public/v2/prompts":
			name := r.URL.Query().Get("name")
			list := store[name]
			if len(list) == 0 {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
				return
			}
			vers := make([]int, 0, len(list))
			for _, item := range list {
				vers = append(vers, item.Version)
			}
			last := list[len(list)-1]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"name":          name,
						"versions":      vers,
						"labels":        last.Labels,
						"tags":          last.Tags,
						"lastUpdatedAt": last.UpdatedAt,
						"lastConfig":    last.Config,
					},
				},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(escaped, "/api/public/v2/prompts/"):
			rawName := strings.TrimPrefix(escaped, "/api/public/v2/prompts/")
			require.NotContains(t, rawName, "/")
			name, err := url.PathUnescape(rawName)
			require.NoError(t, err)
			list := store[name]
			if len(list) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if qVer := r.URL.Query().Get("version"); qVer != "" {
				for _, item := range list {
					if qVer == jsonNumber(item.Version) {
						fetchCountByVersion[item.Version]++
						_ = json.NewEncoder(w).Encode(item)
						return
					}
				}
				w.WriteHeader(http.StatusNotFound)
				return
			}
			label := r.URL.Query().Get("label")
			if label == "latest" || label == "production" || label == "" {
				_ = json.NewEncoder(w).Encode(list[len(list)-1])
				return
			}
			for i := len(list) - 1; i >= 0; i-- {
				for _, l := range list[i].Labels {
					if l == label {
						_ = json.NewEncoder(w).Encode(list[i])
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewPromptSyncClient(Config{Host: server.URL, PublicKey: "pk-test", SecretKey: "sk-test"})
	ctx := context.Background()
	promptName := "weknora/t1/agent/agent-001/enhanced"

	v1, err := client.PublishDynamicPrompt(ctx, PromptRecord{
		Name:          promptName,
		Content:       "# 业务原文\n你好 v1",
		CommitMessage: "初始业务提示词增强",
		Tags:          []string{"weknora", "enhanced"},
		Config:        map[string]any{"event_id": "ev-1", "assembly_digest": "d1"},
	})
	require.NoError(t, err)
	require.Equal(t, 1, v1.Version)
	require.Equal(t, "proj-123", v1.ProjectID)

	v1Dup, err := client.PublishDynamicPrompt(ctx, PromptRecord{
		Name:          promptName,
		Content:       "# 业务原文\n你好 v1",
		CommitMessage: "初始业务提示词增强",
		Config:        map[string]any{"event_id": "ev-1", "assembly_digest": "d1"},
	})
	require.NoError(t, err)
	require.Equal(t, 1, v1Dup.Version)

	v2, err := client.PublishDynamicPrompt(ctx, PromptRecord{
		Name:          promptName,
		Content:       "# 业务原文\n你好 v2（新增售后库）",
		CommitMessage: "挂载售后知识库",
		Config:        map[string]any{"event_id": "ev-2", "assembly_digest": "d2"},
	})
	require.NoError(t, err)
	require.Equal(t, 2, v2.Version)

	history, err := client.ListPromptHistory(ctx, promptName, 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, 2, history[0].Version)
	require.Equal(t, 1, history[1].Version)
	require.Equal(t, "挂载售后知识库", history[0].CommitMessage)

	mu.Lock()
	beforeHits := fetchCountByVersion[1]
	mu.Unlock()
	cachedV1, err := client.FetchPromptVersion(ctx, promptName, 1)
	require.NoError(t, err)
	require.Equal(t, "# 业务原文\n你好 v1", cachedV1.Content)
	mu.Lock()
	require.Equal(t, beforeHits, fetchCountByVersion[1])
	mu.Unlock()

	link := client.PromptDeepLink(v2.ProjectID, promptName, v2.Version)
	require.Equal(t, server.URL+"/project/proj-123/prompts/weknora/t1/agent/agent-001/enhanced?version=2", link)
}

func jsonNumber(v int) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestFetchPromptVersionResolvedCacheIsolation(t *testing.T) {
	const raw = "base\n@@@langfusePrompt:name=strategy|version=3@@@"
	const resolved = "base\nexpanded strategy"
	for _, first := range []string{"false", "true"} {
		t.Run("first_resolve_"+first, func(t *testing.T) {
			name := "eval/spliced-" + first
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				mode := q.Get("resolve")
				mu.Lock()
				requests = append(requests, mode)
				mu.Unlock()
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/public/v2/prompts/"+url.PathEscape(name) ||
					q.Get("version") != "7" || (mode != "true" && mode != "false") {
					http.Error(w, r.Method+" "+r.RequestURI, http.StatusBadRequest)
					return
				}
				content := raw
				if mode == "true" {
					content = resolved
				}
				_ = json.NewEncoder(w).Encode(langfusePromptAPIResponse{Name: name, Type: "text", Version: 7, Prompt: content})
			}))
			defer server.Close()
			client := NewPromptSyncClient(Config{Host: server.URL, PublicKey: "pk-test", SecretKey: "sk-test"})
			second := "true"
			if first == "true" {
				second = "false"
			}
			for _, mode := range []string{first, second, first, second} {
				fetch, want := client.FetchPromptVersion, raw
				if mode == "true" {
					fetch, want = client.FetchPromptVersionResolved, resolved
				}
				rec, err := fetch(t.Context(), name, 7)
				require.NoError(t, err)
				require.Equal(t, want, rec.Content, "resolve=%s", mode)
			}
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, []string{first, second}, requests, "each mode should fetch exactly once")
		})
	}
}
