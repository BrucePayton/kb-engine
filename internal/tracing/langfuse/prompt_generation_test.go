package langfuse

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPromptRegistryPublishesOnlyUnseenContent(t *testing.T) {
	prompt := PromptRecord{Name: "agent_prompt_batch", Type: "text", Content: "# Analyze"}
	prompt.Digest = PromptContentDigest(prompt.Content)
	var mu sync.Mutex
	versions := map[string]map[string]interface{}{}
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Method {
		case http.MethodGet:
			record, ok := versions[req.URL.Query().Get("label")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(record)
		case http.MethodPost:
			var record struct {
				Name    string   `json:"name"`
				Type    string   `json:"type"`
				Content string   `json:"prompt"`
				Labels  []string `json:"labels"`
				Version int      `json:"version"`
			}
			if err := json.NewDecoder(req.Body).Decode(&record); err != nil || len(record.Labels) != 1 || record.Version != 0 {
				t.Errorf("invalid registration: %+v, %v", record, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			label := record.Labels[0]
			if label != promptDigestLabel(PromptContentDigest(record.Content)) {
				t.Errorf("expected content-addressed label, got %q", label)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			posts++
			versions[label] = map[string]interface{}{
				"name": record.Name, "type": record.Type, "prompt": record.Content, "version": 16 + posts,
			}
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer server.Close()
	client := NewPromptSyncClient(Config{Host: server.URL, PublicKey: "pk", SecretKey: "sk"})
	ctx := context.Background()

	require.NoError(t, client.SyncPrompt(ctx, prompt))
	require.NoError(t, client.SyncPrompt(ctx, prompt))
	registered, err := client.fetchPromptByDigest(ctx, prompt.Name, prompt.Digest)
	require.NoError(t, err)
	require.Equal(t, 17, registered.Version)

	changed := prompt
	changed.Content += "\nNew instruction"
	changed.Digest = PromptContentDigest(changed.Content)
	require.NoError(t, client.SyncPrompt(ctx, changed))
	require.NoError(t, client.SyncPrompt(ctx, prompt))

	mu.Lock()
	versions[promptDigestLabel(prompt.Digest)]["prompt"] = "# Different content"
	mu.Unlock()
	require.ErrorContains(t, client.SyncPrompt(ctx, prompt), "does not match content digest")

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 2, posts)
}

func TestPromptWorkLinksOnlyMatchingRegisteredVersion(t *testing.T) {
	m, exporter := newTestManager(t)
	const templateID = "agent_prompt_batch"
	content := "# Batch"
	digest := PromptContentDigest(content)
	notRegisteredDigest := PromptContentDigest("# New batch")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("label") != promptDigestLabel(digest) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"name": templateID, "type": "text", "prompt": content, "version": 17,
		})
	}))
	defer server.Close()
	m.cfg.Host = server.URL
	m.WarmPromptVersions([]PromptRecord{{Name: templateID, Content: content, Digest: digest}})
	require.Eventually(t, func() bool { return m.promptVersion(templateID, digest) == 17 }, time.Second, time.Millisecond)

	workerCtx, work := StartPromptWork(context.Background(), PromptGenerationTrace{
		JobID: "job", Attempt: 2, Epoch: 3, WorkKey: "work-key", WorkAttempt: 4, Stage: "batch",
	}, time.Now().Add(-time.Second))
	BeginPromptResourceWait(workerCtx)()
	for _, digest := range []string{digest, notRegisteredDigest} {
		callCtx := WithPromptGeneration(workerCtx, PromptGenerationTrace{
			Stage: "source_repair", Batch: "1.2", Call: 2, SourceCount: 117,
			TemplateID: templateID, TemplateDigest: digest, ContractVersion: "v2",
		})
		_, generation := m.StartGeneration(callCtx, GenerationOptions{Name: "model"})
		generation.Finish("{}", nil, nil)
	}
	work.Finish(nil, map[string]interface{}{"work_status": "completed"}, nil)

	linked, unlinked, workSeen := false, false, false
	for _, span := range exporter.GetSpans() {
		if span.Name != "model" && spanType(span) != obsTypeSpan {
			continue
		}
		var metadata map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(spanAttr(span.Attributes, attrObsMetadata)), &metadata))
		require.Equal(t, "job", metadata["prompt_generation_id"])
		require.Equal(t, float64(3), metadata["prompt_epoch"])
		require.Equal(t, "work-key", metadata["prompt_work_key"])
		if span.Name == "agent.prompt.work" {
			workSeen = true
			require.Equal(t, float64(2), metadata["model_observations"])
			require.GreaterOrEqual(t, metadata["queue_wait_ms"], float64(1000))
			require.Equal(t, "completed", metadata["work_status"])
			continue
		}
		require.Equal(t, "source_repair", metadata["prompt_stage"])
		require.Equal(t, "v2", metadata["prompt_contract"])
		require.Equal(t, float64(117), metadata["prompt_source_count"])
		require.Equal(t, templateID, metadata["prompt_template_id"])
		switch metadata["prompt_digest"] {
		case digest:
			linked = true
			require.Equal(t, templateID, spanAttr(span.Attributes, attrObsPromptName))
			var version int64
			for _, attribute := range span.Attributes {
				if string(attribute.Key) == attrObsPromptVersion {
					version = attribute.Value.AsInt64()
				}
			}
			require.Equal(t, int64(17), version)
		case notRegisteredDigest:
			unlinked = true
			require.Empty(t, spanAttr(span.Attributes, attrObsPromptName))
		default:
			t.Fatalf("unexpected prompt digest: %v", metadata["prompt_digest"])
		}
	}
	require.True(t, linked && unlinked && workSeen)
}
