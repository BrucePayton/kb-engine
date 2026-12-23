package langfuse

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// ProductionPromptTTL bounds staleness when active invalidation is not triggered.
	ProductionPromptTTL = 30 * time.Second
	// Leave 20ms of the 800ms live QA budget for cancellation and scheduling.
	ProductionPromptFetchTimeout = 780 * time.Millisecond
	productionPromptCacheMaxKeys = 512
)

type productionPromptCacheKey struct {
	host      string
	publicKey string
	name      string
}

type productionPromptCacheEntry struct {
	record    *PromptRecord
	notFound  bool
	expiresAt time.Time
}

type productionPromptFlight struct {
	done     chan struct{}
	record   *PromptRecord
	notFound bool
	err      error
}

var productionPromptStore = struct {
	mu      sync.Mutex
	items   map[productionPromptCacheKey]productionPromptCacheEntry
	flights map[productionPromptCacheKey]*productionPromptFlight
}{
	items:   make(map[productionPromptCacheKey]productionPromptCacheEntry),
	flights: make(map[productionPromptCacheKey]*productionPromptFlight),
}

// FetchPromptByLabelResolved fetches a prompt by label (e.g. "production") with ?resolve=true
// so any @@@langfusePrompt:...@@@ composition blocks are expanded server-side by Langfuse.
func (c *PromptSyncClient) FetchPromptByLabelResolved(ctx context.Context, name, label string) (*PromptRecord, error) {
	if !c.cfg.HasCredentials() {
		return nil, fmt.Errorf("langfuse prompt fetch requires public and secret keys")
	}
	if strings.TrimSpace(label) == "" {
		label = "production"
	}
	endpoint := fmt.Sprintf(
		"%s/api/public/v2/prompts/%s?label=%s&resolve=true",
		strings.TrimRight(c.cfg.Host, "/"),
		url.PathEscape(strings.TrimSpace(name)),
		url.QueryEscape(strings.TrimSpace(label)),
	)
	return c.doGetPrompt(ctx, endpoint)
}

func putProductionCachedEntryLocked(key productionPromptCacheKey, entry productionPromptCacheEntry) {
	if _, exists := productionPromptStore.items[key]; !exists && len(productionPromptStore.items) >= productionPromptCacheMaxKeys {
		now := time.Now()
		evicted := false
		for k, v := range productionPromptStore.items {
			if !now.Before(v.expiresAt) {
				delete(productionPromptStore.items, k)
				evicted = true
				break
			}
		}
		if !evicted {
			for k := range productionPromptStore.items {
				delete(productionPromptStore.items, k)
				break
			}
		}
	}
	productionPromptStore.items[key] = entry
}

// FetchProductionPromptCached fetches the `production`-labeled prompt from Langfuse with:
//   - 30s in-memory TTL cache (both positive records and 404 misses),
//   - per-key Singleflight deduplication across concurrent QA requests,
//   - strict <= 800ms timeout so Langfuse hiccups seamlessly fall back to local DB.
func FetchProductionPromptCached(
	ctx context.Context,
	cfg Config,
	promptName string,
) (*PromptRecord, bool, error) {
	cleanedName := strings.TrimSpace(promptName)
	if cleanedName == "" || !cfg.HasCredentials() {
		return nil, false, nil
	}
	key := productionPromptCacheKey{
		host:      strings.TrimRight(strings.TrimSpace(cfg.Host), "/"),
		publicKey: strings.TrimSpace(cfg.PublicKey),
		name:      cleanedName,
	}
	productionPromptStore.mu.Lock()
	if cached, ok := productionPromptStore.items[key]; ok && time.Now().Before(cached.expiresAt) {
		productionPromptStore.mu.Unlock()
		if cached.notFound {
			return nil, false, nil
		}
		return clonePromptRecord(*cached.record), true, nil
	}
	flight := productionPromptStore.flights[key]
	if flight == nil {
		flight = &productionPromptFlight{done: make(chan struct{})}
		productionPromptStore.flights[key] = flight
		go fetchProductionPrompt(cfg, key, flight)
	}
	productionPromptStore.mu.Unlock()

	select {
	case <-flight.done:
		if flight.err != nil {
			return nil, false, flight.err
		}
		if flight.notFound || flight.record == nil {
			return nil, false, nil
		}
		return clonePromptRecord(*flight.record), true, nil
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func fetchProductionPrompt(cfg Config, key productionPromptCacheKey, flight *productionPromptFlight) {
	ctx, cancel := context.WithTimeout(context.Background(), ProductionPromptFetchTimeout)
	defer cancel()
	client := NewPromptSyncClient(cfg)
	rec, err := client.FetchPromptByLabelResolved(ctx, key.name, "production")
	switch {
	case errors.Is(err, errPromptNotFound):
		flight.notFound = true
	case err != nil:
		flight.err = err
	case strings.TrimSpace(rec.Content) == "":
		flight.err = fmt.Errorf("empty production prompt %q", key.name)
	default:
		flight.record = rec
	}

	productionPromptStore.mu.Lock()
	defer productionPromptStore.mu.Unlock()
	defer close(flight.done)
	if productionPromptStore.flights[key] != flight {
		return
	}
	delete(productionPromptStore.flights, key)
	if flight.err == nil {
		putProductionCachedEntryLocked(key, productionPromptCacheEntry{
			record: flight.record, notFound: flight.notFound, expiresAt: time.Now().Add(ProductionPromptTTL),
		})
	}
}

// InvalidateProductionPromptCache evicts matching prompt names from the 30s production cache.
// When no promptNames are given, all cached production prompt entries are cleared.
func InvalidateProductionPromptCache(promptNames ...string) int {
	targets := make(map[string]struct{}, len(promptNames))
	for _, raw := range promptNames {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			targets[trimmed] = struct{}{}
		}
	}
	return invalidateProductionPrompts(func(name string) bool {
		_, match := targets[name]
		return len(promptNames) == 0 || match
	})
}

// InvalidateProductionPromptCacheForTenant evicts a tenant's prompts, optionally limited to one agent.
func InvalidateProductionPromptCacheForTenant(tenantID uint64, agentID string) int {
	prefix := fmt.Sprintf("weknora/t%d/", tenantID)
	if agentID != "" {
		prefix += "agent/" + agentID + "/"
	}
	return invalidateProductionPrompts(func(name string) bool { return strings.HasPrefix(name, prefix) })
}

func invalidateProductionPrompts(matches func(string) bool) int {
	productionPromptStore.mu.Lock()
	defer productionPromptStore.mu.Unlock()
	for key := range productionPromptStore.flights {
		if matches(key.name) {
			delete(productionPromptStore.flights, key)
		}
	}
	evicted := 0
	for key := range productionPromptStore.items {
		if matches(key.name) {
			delete(productionPromptStore.items, key)
			evicted++
		}
	}
	return evicted
}
