package service

import (
	"testing"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestBuildEvalPromptComponents_Breakdown(t *testing.T) {
	raw := &types.CustomAgent{
		Config: types.CustomAgentConfig{
			SystemPrompt: "你是企业知识助手。",
		},
	}
	effective := &types.CustomAgent{
		Config: types.CustomAgentConfig{
			SystemPrompt: raw.Config.SystemPrompt + "\n\n[增强路由指南：优先检索差旅规范]",
		},
	}

	comp := buildEvalPromptComponents(raw, effective, "术语A=定义A")
	require.Equal(t, "", comp["delivery_mode"])
	require.Equal(t, false, comp["prompt_fallback_active"])
	require.Equal(t, 9, comp["business_chars"])
	require.Equal(t, utf8.RuneCountInString("\n\n[增强路由指南：优先检索差旅规范]"), comp["enhanced_chars"])
	require.Equal(t, 7, comp["dynamic_chars"])
	require.Equal(t, 0, comp["fixed_chars"])

	same := buildEvalPromptComponents(raw, raw, "")
	require.Equal(t, 9, same["business_chars"])
	require.Equal(t, 0, same["enhanced_chars"])
}

func TestBuildEvalPromptComponents_NoAgent(t *testing.T) {
	require.Equal(t, map[string]interface{}{
		"business_chars": 0, "enhanced_chars": 0, "dynamic_chars": 2, "fixed_chars": 0,
		"delivery_mode": "", "prompt_fallback_active": false,
	}, buildEvalPromptComponents(nil, nil, " 词😀 "))
}

func TestResolveEvalRetrievalMode(t *testing.T) {
	require.Equal(t, "hybrid", resolveEvalRetrievalMode(nil))
	require.Equal(t, "web", resolveEvalRetrievalMode(&types.ChatManage{
		PipelineRequest: types.PipelineRequest{WebSearchEnabled: true},
		PipelineState:   types.PipelineState{Intent: types.IntentWebSearch},
	}))
	require.Equal(t, "vector", resolveEvalRetrievalMode(&types.ChatManage{
		PipelineRequest: types.PipelineRequest{VectorThreshold: 0.4, KeywordThreshold: 0},
	}))
	require.Equal(t, "hybrid", resolveEvalRetrievalMode(&types.ChatManage{
		PipelineRequest: types.PipelineRequest{VectorThreshold: 0.4, KeywordThreshold: 0.3},
	}))
}
