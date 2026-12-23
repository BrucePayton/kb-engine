package langfuse

import (
	"context"
	"encoding/hex"
	"time"
)

type promptVersionKey struct {
	name   string
	digest string
}

type promptVersionEntry struct {
	version int
	retryAt time.Time
}

// promptVersion returns only versions verified against the local content
// digest. Resolve misses off the model request's critical path, at most once
// per template during each cooldown window.
func (m *Manager) promptVersion(name, digest string) int {
	if !m.Enabled() || !m.cfg.HasCredentials() || name == "" || len(digest) != 64 {
		return 0
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return 0
	}
	key := promptVersionKey{name, digest}
	now := time.Now()
	pending := promptVersionEntry{retryAt: now.Add(time.Minute)}
	raw, loaded := m.promptVersions.LoadOrStore(key, pending)
	if loaded {
		entry := raw.(promptVersionEntry)
		if entry.version != 0 {
			return entry.version
		}
		if now.Before(entry.retryAt) || !m.promptVersions.CompareAndSwap(key, entry, pending) {
			return 0
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		record, err := NewPromptSyncClient(m.cfg).fetchPromptByDigest(ctx, name, digest)
		if err == nil {
			m.promptVersions.Store(key, promptVersionEntry{version: record.Version})
		}
	}()
	return 0
}

// WarmPromptVersions starts lookups before the first model request without
// holding startup or publishing any prompt versions.
func (m *Manager) WarmPromptVersions(entries []PromptRecord) {
	for _, entry := range entries {
		if entry.Digest != "" {
			m.promptVersion(entry.Name, entry.Digest)
		}
	}
}
