package core

import (
	"cmp"
	"strings"
)

func extractServiceProbeReply(raw []byte) string {
	parsed, ok := unjson[struct {
		Choices []struct {
			Text    string `json:"text"`
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}](raw)
	if !ok || len(parsed.Choices) == 0 {
		return ""
	}
	m := parsed.Choices[0].Message
	cand := cmp.Or(strings.TrimSpace(m.Content), strings.TrimSpace(parsed.Choices[0].Text), strings.TrimSpace(m.ReasoningContent), strings.TrimSpace(m.Reasoning))
	if cand == "" {
		return ""
	}
	r := []rune(cand)
	return pickStr(len(r) > 160, string(r[:min(len(r), 160)])+"…", cand)
}
