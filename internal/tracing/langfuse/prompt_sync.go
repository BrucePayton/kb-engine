package langfuse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PromptRecord is a registered, system-owned static prompt. Category is
// local metadata used by the CLI; Langfuse receives name/type/content/tags.
type PromptRecord struct {
	ID                         string
	ProjectID                  string
	Name                       string
	Type                       string
	Content                    string
	Labels                     []string
	Tags                       []string
	Category                   string
	Version                    int
	Digest                     string // content-addressed publication for generation templates
	CommitMessage              string
	Config                     map[string]any
	CreatedAt                  time.Time
	UpdatedAt                  time.Time
	SkipDefaultProductionLabel bool
}

type PromptSyncClient struct {
	cfg    Config
	client *http.Client
}

func NewPromptSyncClient(cfg Config) *PromptSyncClient {
	return &PromptSyncClient{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}}
}

func (c *PromptSyncClient) authHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(c.cfg.PublicKey+":"+c.cfg.SecretKey))
}

var errPromptNotFound = errors.New("Langfuse prompt version not found")

// Langfuse limits prompt labels to 36 characters. The label is only the
// lookup key; the fetched content must still match the full SHA-256 digest.
func promptDigestLabel(digest string) string { return "wk-" + digest[:32] }

func (c *PromptSyncClient) SyncPrompt(ctx context.Context, prompt PromptRecord) error {
	if !c.cfg.HasCredentials() {
		return fmt.Errorf("langfuse prompt sync requires public and secret keys")
	}
	if prompt.Digest != "" {
		if prompt.Digest != PromptContentDigest(prompt.Content) {
			return fmt.Errorf("prompt %q content digest mismatch", prompt.Name)
		}
		_, err := c.fetchPromptByDigest(ctx, prompt.Name, prompt.Digest)
		if err == nil {
			return nil
		}
		if !errors.Is(err, errPromptNotFound) {
			return fmt.Errorf("check prompt %q before publishing: %w", prompt.Name, err)
		}
		prompt.Labels = []string{promptDigestLabel(prompt.Digest)}
		prompt.Version = 0
	}
	if prompt.Type == "" {
		prompt.Type = "text"
	}
	if len(prompt.Labels) == 0 {
		prompt.Labels = []string{"production"}
	}
	body, err := json.Marshal(struct {
		Name     string   `json:"name"`
		Type     string   `json:"type"`
		Prompt   string   `json:"prompt"`
		Labels   []string `json:"labels,omitempty"`
		Tags     []string `json:"tags,omitempty"`
		Version  int      `json:"version,omitempty"`
		IsActive bool     `json:"isActive"`
	}{prompt.Name, prompt.Type, prompt.Content, prompt.Labels, prompt.Tags, prompt.Version, true})
	if err != nil {
		return fmt.Errorf("marshal prompt: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.Host, "/")+"/api/public/v2/prompts", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.authHeader())
	req.Header.Set("User-Agent", "weknora-langfuse-prompt-sync/1.0")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("langfuse prompt sync: status %d: %s", resp.StatusCode, string(data))
	}
	return nil
}

// FetchPrompt is intentionally read-only.
func (c *PromptSyncClient) FetchPrompt(ctx context.Context, name, label string) (*PromptRecord, error) {
	return c.fetchPrompt(ctx, name, label, true)
}

func (c *PromptSyncClient) fetchPrompt(ctx context.Context, name, label string, resolve bool) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt sync requires public and secret keys")
	}
	if label == "" {
		label = "production"
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		fmt.Sprintf("%s/api/public/v2/prompts/%s?label=%s&resolve=%t",
			strings.TrimRight(c.cfg.Host, "/"), url.PathEscape(name), url.QueryEscape(label), resolve),
		nil,
	)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.authHeader())
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errPromptNotFound
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("langfuse prompt fetch: status %d: %s", resp.StatusCode, string(data))
	}
	var raw struct {
		Name    string   `json:"name"`
		Type    string   `json:"type"`
		Prompt  string   `json:"prompt"`
		Labels  []string `json:"labels"`
		Tags    []string `json:"tags"`
		Version int      `json:"version"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	return &PromptRecord{Name: raw.Name, Type: raw.Type, Content: raw.Prompt, Labels: raw.Labels, Tags: raw.Tags, Version: raw.Version}, nil
}

func (c *PromptSyncClient) fetchPromptByDigest(ctx context.Context, name, digest string) (*PromptRecord, error) {
	record, err := c.fetchPrompt(ctx, name, promptDigestLabel(digest), false)
	if err != nil {
		return nil, err
	}
	if record.Name != name || record.Version <= 0 || record.Type != "text" || PromptContentDigest(record.Content) != digest {
		return nil, fmt.Errorf("Langfuse prompt %q does not match content digest %s", name, digest)
	}
	return record, nil
}
