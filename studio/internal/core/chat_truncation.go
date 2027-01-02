package core

import "math"

const (
	defaultChatMaxTokens         = 2048
	defaultThinkingChatMaxTokens = 8192
)

func DefaultChatParams() ChatParams {
	return ChatParams{Temperature: 0.7, TopP: 0.9, MaxTokens: defaultChatMaxTokens}
}

func normalizeChatParams(p ChatParams) ChatParams {
	tempInvalid := math.IsNaN(p.Temperature) || math.IsInf(p.Temperature, 0) || p.Temperature < 0 || p.Temperature > 2
	topPInvalid := math.IsNaN(p.TopP) || math.IsInf(p.TopP, 0) || p.TopP <= 0 || p.TopP > 1
	return ChatParams{
		SystemPrompt: p.SystemPrompt,
		ThinkingMode: p.ThinkingMode,
		Temperature:  pick(tempInvalid, 0.7, p.Temperature),
		TopP:         pick(topPInvalid, 0.9, p.TopP),
		MaxTokens:    pick(p.MaxTokens < 64 || p.MaxTokens > 65536, defaultChatMaxTokens, p.MaxTokens),
	}
}

func ApplyChatThinkingModeDefault(p *ChatParams, enabled bool) {
	if p == nil {
		return
	}
	p.ThinkingMode = enabled
	if enabled && p.MaxTokens == defaultChatMaxTokens {
		p.MaxTokens = defaultThinkingChatMaxTokens
	} else if !enabled && p.MaxTokens == defaultThinkingChatMaxTokens {
		p.MaxTokens = defaultChatMaxTokens
	}
}
