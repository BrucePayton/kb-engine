package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestAgentRerankThresholdPropagatesWithoutBreakingDefaultZero(t *testing.T) {
	t.Run("unset zero threshold preserves global fallback", func(t *testing.T) {
		agent := &types.CustomAgent{Config: types.CustomAgentConfig{
			RerankThreshold:     0,
			WebSearchProviderID: "provider",
		}}
		svc := newTagTargetSessionService()
		req := &types.QARequest{Session: &types.Session{ID: "session", TenantID: 100}, CustomAgent: agent}
		cfg, err := svc.buildAgentConfig(tagTargetContext(), req, &types.Tenant{ID: 100}, 100)
		require.NoError(t, err)
		require.Nil(t, cfg.RerankThreshold)
		require.True(t, cfg.ParallelToolCalls)
	})

	t.Run("positive custom threshold propagates to AgentConfig", func(t *testing.T) {
		agent := &types.CustomAgent{Config: types.CustomAgentConfig{
			RerankThreshold:     0.45,
			WebSearchProviderID: "provider",
		}}
		svc := newTagTargetSessionService()
		req := &types.QARequest{Session: &types.Session{ID: "session", TenantID: 100}, CustomAgent: agent}
		cfg, err := svc.buildAgentConfig(tagTargetContext(), req, &types.Tenant{ID: 100}, 100)
		require.NoError(t, err)
		require.NotNil(t, cfg.RerankThreshold)
		require.Equal(t, 0.45, *cfg.RerankThreshold)
		require.True(t, cfg.ParallelToolCalls)
	})
}
