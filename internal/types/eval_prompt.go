package types

import "fmt"

// LangfuseAgentBusinessPromptName returns the canonical Langfuse prompt registry
// name for a tenant agent's business system prompt.
func LangfuseAgentBusinessPromptName(tenantID uint64, agentID string) string {
	return fmt.Sprintf("weknora/t%d/agent/%s/business", tenantID, agentID)
}

// LangfuseAgentDynamicPromptName returns the canonical Langfuse prompt registry
// name for a tenant agent's dynamic routing prompt.
func LangfuseAgentDynamicPromptName(tenantID uint64, agentID string) string {
	return fmt.Sprintf("weknora/t%d/agent/%s/dynamic", tenantID, agentID)
}

// LangfuseAgentEnhancedPromptName returns the canonical Langfuse prompt registry
// name for a tenant agent's compiled enhanced prompt.
func LangfuseAgentEnhancedPromptName(tenantID uint64, agentID string) string {
	return fmt.Sprintf("weknora/t%d/agent/%s/enhanced", tenantID, agentID)
}

// LangfuseKBStrategyPromptName returns the canonical Langfuse prompt registry
// name for a knowledge base's QA strategy prompt.
func LangfuseKBStrategyPromptName(tenantID uint64, kbID string) string {
	return fmt.Sprintf("weknora/t%d/kb/%s/strategy", tenantID, kbID)
}
