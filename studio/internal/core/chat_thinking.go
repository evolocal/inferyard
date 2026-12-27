package core

import (
	"strings"
	"time"

	"inferyard/studio/internal/inferyard"
)

func isLlamaCppEngineFamily(family string) bool {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "llama-cpp", "llama.cpp", "llama_cpp", "llamacpp", "llama":
		return true
	default:
		return false
	}
}

func applyChatThinkingPayload(payload map[string]any, engineFamily string, thinkingMode bool) {
	if inferyard.UsesReasoningEffort(engineFamily) {
		payload["reasoning_effort"] = pickStr(!thinkingMode, "none", "medium")
		return
	}
	payload["chat_template_kwargs"] = map[string]any{"enable_thinking": thinkingMode}
	if !thinkingMode && isLlamaCppEngineFamily(engineFamily) {
		payload["reasoning_budget"] = 0
	}
}

func (m ChatMessage) IsThinkingHiddenByDefault() bool {
	return m.ThinkingHiddenByDefault || m.Metrics.ThinkingHiddenByDefault
}

func newAssistantTurnMessage(msgID string, params ChatParams, modelLabel, engineLabel string, createdAt time.Time) ChatMessage {
	hidden := !params.ThinkingMode
	return ChatMessage{
		ID:                      msgID,
		Role:                    "assistant",
		Status:                  pick(params.ThinkingMode, ChatStatusThinking, ChatStatusStreaming),
		ThinkingHiddenByDefault: hidden,
		Metrics:                 ChatTurnMetrics{ThinkingHiddenByDefault: hidden},
		ModelLabel:              modelLabel,
		EngineLabel:             engineLabel,
		CreatedAt:               createdAt,
	}
}

func applyChatMetricsPreserveIntent(dst *ChatMessage, src ChatTurnMetrics) {
	if dst == nil {
		return
	}
	hidden := dst.IsThinkingHiddenByDefault() || src.ThinkingHiddenByDefault
	next := src.Clone()
	next.ThinkingHiddenByDefault = hidden
	dst.ThinkingHiddenByDefault = hidden
	dst.Metrics = next
}

func hydrateChatSessionsThinkingIntent(sessions []ChatSession) {
	for i := range sessions {
		for j := range sessions[i].Messages {
			m := &sessions[i].Messages[j]
			hidden := m.IsThinkingHiddenByDefault()
			m.ThinkingHiddenByDefault = hidden
			m.Metrics.ThinkingHiddenByDefault = hidden
		}
	}
}
