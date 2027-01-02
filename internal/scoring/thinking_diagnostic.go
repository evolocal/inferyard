package scoring

import (
	"regexp"
	"strings"
)

const (
	ReasonThinkingTagLeak         = "thinking_tag_leak"
	ReasonThinkingBudgetExhausted = "thinking_budget_exhausted"
)

var thinkTagLeakRe = regexp.MustCompile(`(?i)<think(?:\s[^>]*)?>|</think\s*>`)

type ScoreMetadata struct {
	FinishReason     string
	ReasoningTokens  int64
	ReasoningContent string
}

func ContainsThinkTag(answer string) bool {
	return thinkTagLeakRe.MatchString(answer)
}

func AnnotateThinkingDiagnostic(res map[string]any, answer string, meta ScoreMetadata) {
	if res == nil || stringField(res, "quality_state") != "fail" {
		return
	}
	if strings.TrimSpace(stringField(res, "reason")) != "" {
		return
	}
	if ContainsThinkTag(answer) {
		res["reason"] = ReasonThinkingTagLeak
		return
	}
	if strings.TrimSpace(answer) == "" && (meta.ReasoningTokens > 0 || strings.TrimSpace(meta.ReasoningContent) != "" || strings.EqualFold(strings.TrimSpace(meta.FinishReason), "length")) {
		res["reason"] = ReasonThinkingBudgetExhausted
	}
}
