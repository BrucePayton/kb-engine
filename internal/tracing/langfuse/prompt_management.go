package langfuse

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	langfuseCommitMessageMaxRunes = 500
	langfuseLabelMaxLen           = 36
	immutablePromptCacheMaxItems  = 512
)

var validLangfuseLabelRe = regexp.MustCompile(`^[a-z0-9_\-.]{1,36}$`)

type immutablePromptCacheKey struct {
	host      string
	publicKey string
	name      string
	version   int
	resolved  bool
}

var immutablePromptCache = struct {
	mu    sync.RWMutex
	order []immutablePromptCacheKey
	items map[immutablePromptCacheKey]PromptRecord
}{
	items: make(map[immutablePromptCacheKey]PromptRecord),
}

func clonePromptRecord(in PromptRecord) *PromptRecord {
	out := in
	if in.Labels != nil {
		out.Labels = append([]string(nil), in.Labels...)
	}
	if in.Tags != nil {
		out.Tags = append([]string(nil), in.Tags...)
	}
	if in.Config != nil {
		raw, err := json.Marshal(in.Config)
		if err == nil {
			var cloned map[string]any
			if json.Unmarshal(raw, &cloned) == nil {
				out.Config = cloned
			}
		}
	}
	return &out
}

func getCachedPromptVersion(key immutablePromptCacheKey) (*PromptRecord, bool) {
	immutablePromptCache.mu.RLock()
	defer immutablePromptCache.mu.RUnlock()
	rec, ok := immutablePromptCache.items[key]
	if !ok {
		return nil, false
	}
	return clonePromptRecord(rec), true
}

func putCachedPromptVersion(key immutablePromptCacheKey, rec PromptRecord) {
	if key.name == "" || key.version <= 0 {
		return
	}
	immutablePromptCache.mu.Lock()
	defer immutablePromptCache.mu.Unlock()
	if _, exists := immutablePromptCache.items[key]; !exists {
		if len(immutablePromptCache.order) >= immutablePromptCacheMaxItems {
			evict := immutablePromptCache.order[0]
			immutablePromptCache.order = immutablePromptCache.order[1:]
			delete(immutablePromptCache.items, evict)
		}
		immutablePromptCache.order = append(immutablePromptCache.order, key)
	}
	immutablePromptCache.items[key] = *clonePromptRecord(rec)
}

type langfusePromptAPIResponse struct {
	ID            string         `json:"id"`
	ProjectID     string         `json:"projectId"`
	Name          string         `json:"name"`
	Type          string         `json:"type"`
	Prompt        string         `json:"prompt"`
	Labels        []string       `json:"labels"`
	Tags          []string       `json:"tags"`
	Version       int            `json:"version"`
	CommitMessage *string        `json:"commitMessage"`
	Config        map[string]any `json:"config"`
	CreatedAt     *time.Time     `json:"createdAt"`
	UpdatedAt     *time.Time     `json:"updatedAt"`
}

func (r langfusePromptAPIResponse) toPromptRecord() *PromptRecord {
	rec := &PromptRecord{
		ID:        r.ID,
		ProjectID: r.ProjectID,
		Name:      r.Name,
		Type:      r.Type,
		Content:   r.Prompt,
		Labels:    r.Labels,
		Tags:      r.Tags,
		Version:   r.Version,
		Digest:    PromptContentDigest(r.Prompt),
		Config:    r.Config,
	}
	if r.CommitMessage != nil {
		rec.CommitMessage = *r.CommitMessage
	}
	if r.CreatedAt != nil {
		rec.CreatedAt = *r.CreatedAt
	}
	if r.UpdatedAt != nil {
		rec.UpdatedAt = *r.UpdatedAt
	}
	return rec
}

func sanitizeLangfuseLabels(labels []string) []string {
	return sanitizeLangfuseLabelsWithDefault(labels, true)
}

func sanitizeLangfuseLabelsWithDefault(labels []string, defaultToProduction bool) []string {
	out := make([]string, 0, len(labels)+1)
	seen := make(map[string]bool, len(labels)+1)
	for _, raw := range labels {
		l := strings.ToLower(strings.TrimSpace(raw))
		if l == "" || l == "latest" || len(l) > langfuseLabelMaxLen || !validLangfuseLabelRe.MatchString(l) || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	if len(out) == 0 && defaultToProduction {
		out = append(out, "production")
	}
	return out
}

func truncateCommitMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	runes := []rune(msg)
	if len(runes) <= langfuseCommitMessageMaxRunes {
		return msg
	}
	return string(runes[:langfuseCommitMessageMaxRunes-3]) + "..."
}

func (c *PromptSyncClient) cacheKey(name string, version int) immutablePromptCacheKey {
	return c.cacheKeyWithResolve(name, version, false)
}

func (c *PromptSyncClient) cacheKeyWithResolve(name string, version int, resolved bool) immutablePromptCacheKey {
	return immutablePromptCacheKey{
		host:      strings.TrimRight(c.cfg.Host, "/"),
		publicKey: c.cfg.PublicKey,
		name:      name,
		version:   version,
		resolved:  resolved,
	}
}

// IsErrPromptNotFound reports whether an error indicates a missing Langfuse prompt/version.
func IsErrPromptNotFound(err error) bool {
	return errors.Is(err, errPromptNotFound)
}

// PublishDynamicPrompt publishes a new immutable version of a dynamic WeKnora prompt
// to Langfuse v2 Prompt Management.
func (c *PromptSyncClient) PublishDynamicPrompt(ctx context.Context, prompt PromptRecord) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt publish requires public and secret keys")
	}
	if strings.TrimSpace(prompt.Name) == "" {
		return nil, fmt.Errorf("langfuse prompt name is required")
	}
	digest := PromptContentDigest(prompt.Content)

	latest, err := c.FetchPromptByLabel(ctx, prompt.Name, "latest")
	if err == nil && latest != nil && PromptContentDigest(latest.Content) == digest {
		if sameTriggerEventID(latest.Config, prompt.Config) {
			return latest, nil
		}
		if extractConfigString(prompt.Config, "event_id") == "" || extractConfigString(prompt.Config, "force_new_version") != "true" {
			if sameAssemblyDigest(latest.Config, prompt.Config) {
				return latest, nil
			}
		}
	} else if err != nil && !errors.Is(err, errPromptNotFound) {
		return nil, fmt.Errorf("check latest langfuse prompt %q: %w", prompt.Name, err)
	}

	cfgMap := prompt.Config
	if cfgMap == nil {
		cfgMap = map[string]any{}
	}
	payload := struct {
		Name          string         `json:"name"`
		Type          string         `json:"type"`
		Prompt        string         `json:"prompt"`
		Labels        []string       `json:"labels"`
		Tags          []string       `json:"tags,omitempty"`
		CommitMessage string         `json:"commitMessage,omitempty"`
		Config        map[string]any `json:"config"`
	}{
		Name:          prompt.Name,
		Type:          "text",
		Prompt:        prompt.Content,
		Labels:        sanitizeLangfuseLabelsWithDefault(prompt.Labels, !prompt.SkipDefaultProductionLabel),
		Tags:          prompt.Tags,
		CommitMessage: truncateCommitMessage(prompt.CommitMessage),
		Config:        cfgMap,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal dynamic prompt: %w", err)
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		strings.TrimRight(c.cfg.Host, "/")+"/api/public/v2/prompts",
		bytes.NewReader(body),
	)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.authHeader())
	req.Header.Set("User-Agent", "weknora-langfuse-prompt-sync/1.0")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("langfuse prompt publish: status %d: %s", resp.StatusCode, string(data))
	}

	var parsed langfusePromptAPIResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode langfuse prompt publish response: %w", err)
	}
	rec := parsed.toPromptRecord()
	putCachedPromptVersion(c.cacheKey(rec.Name, rec.Version), *rec)
	return rec, nil
}

func extractConfigString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, _ := cfg[key].(string)
	return v
}

func sameTriggerEventID(a, b map[string]any) bool {
	ea := extractConfigString(a, "event_id")
	eb := extractConfigString(b, "event_id")
	return ea != "" && ea == eb
}

func sameAssemblyDigest(a, b map[string]any) bool {
	ma := extractConfigString(a, "assembly_digest")
	mb := extractConfigString(b, "assembly_digest")
	return ma == mb
}

// FetchPromptByLabel fetches a prompt by label (e.g. "latest" or "production") with full metadata.
func (c *PromptSyncClient) FetchPromptByLabel(ctx context.Context, name, label string) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt fetch requires public and secret keys")
	}
	if label == "" {
		label = "production"
	}
	endpoint := fmt.Sprintf(
		"%s/api/public/v2/prompts/%s?label=%s&resolve=false",
		strings.TrimRight(c.cfg.Host, "/"),
		url.PathEscape(name),
		url.QueryEscape(label),
	)
	rec, err := c.doGetPrompt(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	putCachedPromptVersion(c.cacheKey(rec.Name, rec.Version), *rec)
	return rec, nil
}

// FetchPromptVersion fetches an immutable prompt version by exact version number, using an in-memory cache.
func (c *PromptSyncClient) FetchPromptVersion(ctx context.Context, name string, version int) (*PromptRecord, error) {
	return c.fetchPromptVersionWithResolve(ctx, name, version, false)
}

// FetchPromptVersionResolved fetches an immutable prompt version with Langfuse prompt dependency
// tags (@@@langfusePrompt:name=...|version=...@@@) resolved server-side (?resolve=true).
func (c *PromptSyncClient) FetchPromptVersionResolved(ctx context.Context, name string, version int) (*PromptRecord, error) {
	return c.fetchPromptVersionWithResolve(ctx, name, version, true)
}

func (c *PromptSyncClient) fetchPromptVersionWithResolve(ctx context.Context, name string, version int, resolve bool) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt fetch requires public and secret keys")
	}
	if version <= 0 {
		return nil, fmt.Errorf("invalid prompt version %d", version)
	}
	key := c.cacheKeyWithResolve(name, version, resolve)
	if cached, ok := getCachedPromptVersion(key); ok {
		return cached, nil
	}
	endpoint := fmt.Sprintf(
		"%s/api/public/v2/prompts/%s?version=%d&resolve=%t",
		strings.TrimRight(c.cfg.Host, "/"),
		url.PathEscape(name),
		version,
		resolve,
	)
	rec, err := c.doGetPrompt(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	putCachedPromptVersion(key, *rec)
	return rec, nil
}

func (c *PromptSyncClient) doGetPrompt(ctx context.Context, endpoint string) (*PromptRecord, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.authHeader())
	req.Header.Set("User-Agent", "weknora-langfuse-prompt-sync/1.0")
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
	var parsed langfusePromptAPIResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode langfuse prompt response: %w", err)
	}
	return parsed.toPromptRecord(), nil
}

type langfusePromptsMetaListResponse struct {
	Data []struct {
		Name          string         `json:"name"`
		Versions      []int          `json:"versions"`
		Labels        []string       `json:"labels"`
		Tags          []string       `json:"tags"`
		LastUpdatedAt *time.Time     `json:"lastUpdatedAt"`
		LastConfig    map[string]any `json:"lastConfig"`
	} `json:"data"`
}

// ListPromptVersionNumbers returns all version numbers of `name` sorted newest-first.
func (c *PromptSyncClient) ListPromptVersionNumbers(ctx context.Context, name string) ([]int, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt list requires public and secret keys")
	}
	endpoint := fmt.Sprintf(
		"%s/api/public/v2/prompts?name=%s&page=1&limit=20",
		strings.TrimRight(c.cfg.Host, "/"),
		url.QueryEscape(name),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.authHeader())
	req.Header.Set("User-Agent", "weknora-langfuse-prompt-sync/1.0")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("langfuse prompt list: status %d: %s", resp.StatusCode, string(data))
	}
	var parsed langfusePromptsMetaListResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("decode langfuse prompt list: %w", err)
	}
	for _, item := range parsed.Data {
		if item.Name == name {
			versions := append([]int(nil), item.Versions...)
			sort.Sort(sort.Reverse(sort.IntSlice(versions)))
			return versions, nil
		}
	}
	return nil, nil
}

// ListPromptHistory returns up to `limit` prompt versions sorted newest-first with full content & config.
func (c *PromptSyncClient) ListPromptHistory(ctx context.Context, name string, limit int) ([]*PromptRecord, error) {
	versions, err := c.ListPromptVersionNumbers(ctx, name)
	if err != nil || len(versions) == 0 {
		return nil, err
	}
	if limit > 0 && len(versions) > limit {
		versions = versions[:limit]
	}

	results := make([]*PromptRecord, len(versions))
	errs := make([]error, len(versions))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for idx, ver := range versions {
		wg.Add(1)
		go func(i, v int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			rec, fetchErr := c.FetchPromptVersion(ctx, name, v)
			results[i] = rec
			errs[i] = fetchErr
		}(idx, ver)
	}
	wg.Wait()

	out := make([]*PromptRecord, 0, len(versions))
	for i, rec := range results {
		if errs[i] != nil {
			if errors.Is(errs[i], errPromptNotFound) {
				continue
			}
			return nil, errs[i]
		}
		if rec != nil {
			out = append(out, rec)
		}
	}
	return out, nil
}

// EnsureContentAddressedPrompt publishes a static/fixed prompt identified by its SHA-256 digest
// if missing, and returns its authoritative Langfuse PromptRecord.
func (c *PromptSyncClient) EnsureContentAddressedPrompt(ctx context.Context, prompt PromptRecord) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse credentials not configured")
	}
	if prompt.Digest == "" {
		prompt.Digest = PromptContentDigest(prompt.Content)
	}
	rec, err := c.fetchPromptWithMetaByDigest(ctx, prompt.Name, prompt.Digest)
	if err == nil {
		return rec, nil
	}
	if !errors.Is(err, errPromptNotFound) {
		return nil, err
	}
	if err := c.SyncPrompt(ctx, prompt); err != nil {
		return nil, err
	}
	return c.fetchPromptWithMetaByDigest(ctx, prompt.Name, prompt.Digest)
}

func (c *PromptSyncClient) fetchPromptWithMetaByDigest(ctx context.Context, name, digest string) (*PromptRecord, error) {
	rec, err := c.FetchPromptByLabel(ctx, name, promptDigestLabel(digest))
	if err != nil {
		return nil, err
	}
	if rec.Name != name || rec.Version <= 0 || PromptContentDigest(rec.Content) != digest {
		return nil, fmt.Errorf("Langfuse prompt %q does not match content digest %s", name, digest)
	}
	return rec, nil
}

// PromptDeepLink builds a direct Langfuse UI link to inspect a specific prompt version.
func (c *PromptSyncClient) PromptDeepLink(projectID, name string, version int) string {
	host := strings.TrimRight(strings.TrimSpace(c.cfg.Host), "/")
	if host == "" || strings.TrimSpace(projectID) == "" || strings.TrimSpace(name) == "" {
		return ""
	}
	segments := strings.Split(name, "/")
	escaped := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		escaped = append(escaped, url.PathEscape(seg))
	}
	if len(escaped) == 0 {
		return ""
	}
	link := fmt.Sprintf("%s/project/%s/prompts/%s", host, url.PathEscape(projectID), strings.Join(escaped, "/"))
	if version > 0 {
		link = fmt.Sprintf("%s?version=%d", link, version)
	}
	return link
}
