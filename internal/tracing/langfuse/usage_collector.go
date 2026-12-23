package langfuse

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

type usageCollectorKey struct{}

// UsageCollector accumulates provider-reported TokenUsage across one or more
// underlying HTTP calls within a single Langfuse Generation span (for example,
// embedding/rerank/VLM wrappers whose public Go interface does not return usage).
type UsageCollector struct {
	mu       sync.Mutex
	observed bool
	usage    types.TokenUsage
}

// WithUsageCollector attaches a fresh UsageCollector to ctx.
func WithUsageCollector(ctx context.Context) (context.Context, *UsageCollector) {
	c := &UsageCollector{}
	return context.WithValue(ctx, usageCollectorKey{}, c), c
}

// ObserveUsage records provider-reported token usage into the nearest
// UsageCollector in ctx, if any. Safe to call with nil ctx or nil usage.
func ObserveUsage(ctx context.Context, u *types.TokenUsage) {
	if ctx == nil || u == nil {
		return
	}
	if u.PromptTokens == 0 && u.CompletionTokens == 0 && u.TotalTokens == 0 &&
		u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 && u.ReasoningTokens == 0 {
		return
	}
	c, ok := ctx.Value(usageCollectorKey{}).(*UsageCollector)
	if !ok || c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observed = true
	c.usage.PromptTokens += max(0, u.PromptTokens)
	c.usage.CompletionTokens += max(0, u.CompletionTokens)
	if u.TotalTokens > 0 {
		c.usage.TotalTokens += u.TotalTokens
	} else {
		c.usage.TotalTokens += max(0, u.PromptTokens) + max(0, u.CompletionTokens)
	}
	c.usage.CacheReadTokens += max(0, u.CacheReadTokens)
	c.usage.CacheWriteTokens += max(0, u.CacheWriteTokens)
	c.usage.ReasoningTokens += max(0, u.ReasoningTokens)
}

// Snapshot returns the accumulated TokenUsage converted to Langfuse's additive
// usage_details schema, or nil if no provider usage was observed.
func (c *UsageCollector) Snapshot() *TokenUsage {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.observed {
		return nil
	}
	u := c.usage
	return TokenUsageFromTypes(&u)
}

// TokenUsageFromTypes converts internal types.TokenUsage (where PromptTokens
// includes cached tokens and CompletionTokens includes reasoning tokens) into
// Langfuse's additive usage_details schema so ClickHouse & cost pricing never
// double-count cached input or reasoning output tokens.
func TokenUsageFromTypes(u *types.TokenUsage) *TokenUsage {
	if u == nil {
		return nil
	}
	prompt := max(0, u.PromptTokens)
	completion := max(0, u.CompletionTokens)
	cacheRead := max(0, u.CacheReadTokens)
	cacheWrite := max(0, u.CacheWriteTokens)
	reasoning := max(0, u.ReasoningTokens)
	total := max(0, u.TotalTokens)
	if total == 0 {
		total = prompt + completion
	}
	if prompt == 0 && completion == 0 && total == 0 && cacheRead == 0 && cacheWrite == 0 && reasoning == 0 {
		return nil
	}

	nonCachedInput := prompt - cacheRead - cacheWrite
	if nonCachedInput < 0 {
		nonCachedInput = 0
	}
	nonReasoningOutput := completion - reasoning
	if nonReasoningOutput < 0 {
		nonReasoningOutput = 0
	}

	return &TokenUsage{
		Input:           nonCachedInput,
		Output:          nonReasoningOutput,
		Total:           total,
		CacheRead:       cacheRead,
		CacheWrite:      cacheWrite,
		OutputReasoning: reasoning,
	}
}
