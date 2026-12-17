package core

import "time"

type ChatMessageStatus string

const (
	ChatStatusDone      ChatMessageStatus = "done"
	ChatStatusThinking  ChatMessageStatus = "thinking"
	ChatStatusStreaming ChatMessageStatus = "streaming"
	ChatStatusStopped   ChatMessageStatus = "stopped"
	ChatStatusError     ChatMessageStatus = "error"
)

type ChatTurnMetrics struct {
	TTFTMs                    *int64   `json:"ttft_ms,omitempty"`
	DecodeTokPerSec           *float64 `json:"decode_tok_per_sec,omitempty"`
	OutputThroughputTokPerSec *float64 `json:"output_throughput_tok_per_sec,omitempty"`
	PromptTokens              int      `json:"prompt_tokens,omitempty"`
	CompletionTokens          int      `json:"completion_tokens,omitempty"`
	ThinkingMs                int64    `json:"thinking_ms,omitempty"`
}

func (m ChatTurnMetrics) Clone() ChatTurnMetrics {
	out := m
	if m.TTFTMs != nil {
		v := *m.TTFTMs
		out.TTFTMs = &v
	}
	if m.DecodeTokPerSec != nil {
		v := *m.DecodeTokPerSec
		out.DecodeTokPerSec = &v
	}
	if m.OutputThroughputTokPerSec != nil {
		v := *m.OutputThroughputTokPerSec
		out.OutputThroughputTokPerSec = &v
	}
	return out
}

type ChatMessage struct {
	ID          string            `json:"id"`
	Role        string            `json:"role"`
	Content     string            `json:"content"`
	Thinking    string            `json:"thinking,omitempty"`
	Status      ChatMessageStatus `json:"status"`
	ErrorText   string            `json:"error_text,omitempty"`
	Metrics     ChatTurnMetrics   `json:"metrics,omitempty"`
	ModelLabel  string            `json:"model_label,omitempty"`
	EngineLabel string            `json:"engine_label,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
}

func (m ChatMessage) Clone() ChatMessage {
	out := m
	out.Metrics = m.Metrics.Clone()
	return out
}

type ChatParams struct {
	SystemPrompt string  `json:"system_prompt,omitempty"`
	ThinkingMode bool    `json:"thinking_mode"`
	Temperature  float64 `json:"temperature"`
	TopP         float64 `json:"top_p"`
	MaxTokens    int     `json:"max_tokens"`
}

func DefaultChatParams() ChatParams {
	return ChatParams{
		ThinkingMode: false,
		Temperature:  0.7,
		TopP:         0.9,
		MaxTokens:    2048,
	}
}

func normalizeChatParams(p ChatParams) ChatParams {
	if p.Temperature < 0 || p.Temperature > 2 {
		p.Temperature = 0.7
	}
	if p.TopP <= 0 || p.TopP > 1 {
		p.TopP = 0.9
	}
	if p.MaxTokens < 64 || p.MaxTokens > 65536 {
		p.MaxTokens = 2048
	}
	return p
}

type ChatSession struct {
	ID        string        `json:"id"`
	Title     string        `json:"title"`
	TargetID  string        `json:"target_id,omitempty"`
	Messages  []ChatMessage `json:"messages,omitempty"`
	Params    ChatParams    `json:"params"`
	UpdatedAt time.Time     `json:"updated_at"`
}

func (s ChatSession) Clone() ChatSession {
	out := s
	if len(s.Messages) > 0 {
		out.Messages = make([]ChatMessage, len(s.Messages))
		for i := range s.Messages {
			out.Messages[i] = s.Messages[i].Clone()
		}
	}
	return out
}

type ChatSendRequest struct {
	SessionID    string     `json:"session_id"`
	TargetID     string     `json:"target_id,omitempty"`
	Endpoint     string     `json:"endpoint"`
	Model        string     `json:"model"`
	ModelLabel   string     `json:"model_label,omitempty"`
	EngineLabel  string     `json:"engine_label,omitempty"`
	EngineFamily string     `json:"engine_family,omitempty"`
	Prompt       string     `json:"prompt"`
	Params       ChatParams `json:"params"`
}

type ChatSnapshot struct {
	Sessions           []ChatSession `json:"sessions"`
	StreamingSessionID string        `json:"streaming_session_id,omitempty"`
	StreamingMessageID string        `json:"streaming_message_id,omitempty"`
	Seq                uint64        `json:"seq"`
}

type ChatStreamDelta struct {
	Thinking string
	Content  string
	Status   ChatMessageStatus
	Metrics  ChatTurnMetrics
}
