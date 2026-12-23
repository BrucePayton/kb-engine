package service

import (
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
)

// buildEvalPromptComponents computes a zero-dependency rune-length breakdown of
// the assembled prompt components so kb-engine-eval can attribute prompt bloat
// and fallback drift proportionally against real provider-reported qa_prompt_tokens
// without loading a BPE tokenizer.
func buildEvalPromptComponents(
	rawAgent *types.CustomAgent,
	effectiveAgent *types.CustomAgent,
	dynamicBlock string,
) map[string]interface{} {
	dynamicChars := utf8.RuneCountInString(strings.TrimSpace(dynamicBlock))
	if rawAgent == nil {
		return map[string]interface{}{
			"business_chars":         0,
			"enhanced_chars":         0,
			"dynamic_chars":          dynamicChars,
			"fixed_chars":            0,
			"delivery_mode":          "",
			"prompt_fallback_active": false,
		}
	}

	bizText := strings.TrimSpace(rawAgent.Config.SystemPrompt)
	bizChars := utf8.RuneCountInString(bizText)

	effectiveSys := bizText
	if effectiveAgent != nil {
		effectiveSys = strings.TrimSpace(effectiveAgent.Config.SystemPrompt)
	}
	effectiveChars := utf8.RuneCountInString(effectiveSys)

	enhancedChars := 0
	if effectiveChars > bizChars {
		enhancedChars = effectiveChars - bizChars
	}

	return map[string]interface{}{
		"business_chars":         bizChars,
		"enhanced_chars":         enhancedChars,
		"dynamic_chars":          dynamicChars,
		"fixed_chars":            0,
		"delivery_mode":          "",
		"prompt_fallback_active": false,
	}
}

func resolveEvalRetrievalMode(chatManage *types.ChatManage) string {
	if chatManage == nil {
		return "hybrid"
	}
	if chatManage.Intent == types.IntentWebSearch && chatManage.WebSearchEnabled {
		return "web"
	}
	if chatManage.VectorThreshold > 0 && chatManage.KeywordThreshold <= 0 {
		return "vector"
	}
	return "hybrid"
}
