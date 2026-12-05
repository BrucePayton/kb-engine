package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	wikiWebhookURLEnv    = "WEKNORA_WIKI_WEBHOOK_URL"
	wikiWebhookSecretEnv = "WEKNORA_WIKI_WEBHOOK_SECRET"

	wikiWebhookSignatureHeader = "X-KBEngine-Signature"
	wikiWebhookEventHeader     = "X-KBEngine-Event"

	WikiWebhookEventCreated  = "wiki.page.created"
	WikiWebhookEventUpdated  = "wiki.page.updated"
	WikiWebhookEventReverted = "wiki.page.reverted"
	WikiWebhookEventDeleted  = "wiki.page.deleted"

	wikiWebhookHTTPTimeout    = 5 * time.Second
	wikiWebhookMaxInflight    = 128
	wikiWebhookMaxResponseLog = 512
)

// WikiWebhookPayload is the JSON body delivered to WEKNORA_WIKI_WEBHOOK_URL on
// wiki page mutations.
type WikiWebhookPayload struct {
	Event           string `json:"event"`
	TenantID        uint64 `json:"tenant_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Slug            string `json:"slug"`
	PageID          string `json:"page_id"`
	Version         int    `json:"version"`
	ContentSHA256   string `json:"content_sha256"`
	Status          string `json:"status"`
	OccurredAt      string `json:"occurred_at"`
}

type wikiWebhookEmitter struct {
	client *http.Client
	sem    chan struct{}
	// Optional overrides for unit tests; empty falls back to environment variables.
	urlOverride    string
	secretOverride string
}

var defaultWikiWebhookEmitter = newWikiWebhookEmitter("", "")

func newWikiWebhookEmitter(urlOverride, secretOverride string) *wikiWebhookEmitter {
	return &wikiWebhookEmitter{
		client:         &http.Client{Timeout: wikiWebhookHTTPTimeout},
		sem:            make(chan struct{}, wikiWebhookMaxInflight),
		urlOverride:    strings.TrimSpace(urlOverride),
		secretOverride: strings.TrimSpace(secretOverride),
	}
}

func (e *wikiWebhookEmitter) resolveTarget() (string, string) {
	if e != nil && e.urlOverride != "" {
		return e.urlOverride, e.secretOverride
	}
	targetURL := strings.TrimSpace(os.Getenv(wikiWebhookURLEnv))
	secret := strings.TrimSpace(os.Getenv(wikiWebhookSecretEnv))
	return targetURL, secret
}

func buildWikiWebhookPayload(event string, page *types.WikiPage) WikiWebhookPayload {
	sha := page.ContentSHA256
	if sha == "" {
		sha = types.ComputeWikiContentSHA256(page.Content)
	}
	return WikiWebhookPayload{
		Event:           event,
		TenantID:        page.TenantID,
		KnowledgeBaseID: page.KnowledgeBaseID,
		Slug:            page.Slug,
		PageID:          page.ID,
		Version:         page.Version,
		ContentSHA256:   sha,
		Status:          page.Status,
		OccurredAt:      time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func signWikiWebhookBody(secret string, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(rawBody)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (e *wikiWebhookEmitter) Emit(event string, page *types.WikiPage) {
	if page == nil || strings.TrimSpace(event) == "" {
		return
	}
	if e == nil {
		e = defaultWikiWebhookEmitter
	}
	targetURL, secret := e.resolveTarget()
	if targetURL == "" {
		return
	}

	payload := buildWikiWebhookPayload(event, page)
	rawBody, err := json.Marshal(payload)
	if err != nil {
		logger.Warnf(context.Background(), "wiki webhook marshal failed (event=%s slug=%s): %v", event, page.Slug, err)
		return
	}

	select {
	case e.sem <- struct{}{}:
		go func(url, sec, ev string, body []byte) {
			defer func() { <-e.sem }()
			e.post(url, sec, ev, body)
		}(targetURL, secret, event, rawBody)
	default:
		logger.Warnf(context.Background(), "wiki webhook queue saturated, dropping event=%s slug=%s", event, page.Slug)
	}
}

func (e *wikiWebhookEmitter) post(targetURL, secret, event string, rawBody []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), wikiWebhookHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		logger.Warnf(ctx, "wiki webhook build request failed (event=%s): %v", event, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(wikiWebhookEventHeader, event)
	if secret != "" {
		req.Header.Set(wikiWebhookSignatureHeader, signWikiWebhookBody(secret, rawBody))
	}

	client := e.client
	if client == nil {
		client = &http.Client{Timeout: wikiWebhookHTTPTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		logger.Warnf(ctx, "wiki webhook delivery failed (event=%s): %v", event, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, wikiWebhookMaxResponseLog))
		logger.Warnf(ctx, "wiki webhook returned non-2xx (event=%s status=%d body=%q)",
			event, resp.StatusCode, strings.TrimSpace(string(snippet)))
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, wikiWebhookMaxResponseLog))
}
