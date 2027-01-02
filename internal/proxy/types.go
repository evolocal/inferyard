package proxy

import (
	"net/http"

	"inferyard/internal/contracts/stream"
)

type ProtocolMode string

const (
	ProtocolModeNativeChat            ProtocolMode = "native_chat"
	ProtocolModeNativeResponses       ProtocolMode = "native_responses"
	ProtocolModeResponsesToChatBridge ProtocolMode = "responses_to_chat_bridge"
)

type TurnRole string

const (
	TurnRolePrimary    TurnRole = "primary"
	TurnRoleCompaction TurnRole = "compaction"
	TurnRoleAuxiliary  TurnRole = "auxiliary"
)

type Config struct {
	UpstreamBaseURL           string
	ServedModel               string
	AuthToken                 string
	UpstreamSupportsResponses *bool
	TargetFloorTokens         int64
	ExpectTools               bool
	TurnsLogPath              string
	OnTurn                    func(TurnRecord)
	HTTPClient                *http.Client
}

type EngineTimings = stream.EngineTimings

type TurnRecord struct {
	TurnIndex          int            `json:"turn_index"`
	PrimaryIndex       int            `json:"primary_index"`
	Role               TurnRole       `json:"role"`
	APIEndpoint        string         `json:"api_endpoint"`
	ProtocolMode       ProtocolMode   `json:"protocol_mode"`
	StartedAt          string         `json:"started_at"`
	HTTPStatus         int            `json:"http_status"`
	ErrorCategory      *string        `json:"error_category"`
	RequestBytes       int64          `json:"request_bytes"`
	CommonPrefixRatio  *float64       `json:"common_prefix_ratio"`
	PrefixSHA256       string         `json:"prefix_sha256"`
	RequestToolsCount  int            `json:"request_tools_count"`
	PromptTokens       *int64         `json:"prompt_tokens"`
	CachedTokens       *int64         `json:"cached_tokens"`
	NewPromptTokens    *int64         `json:"new_prompt_tokens"`
	CompletionTokens   *int64         `json:"completion_tokens"`
	ReasoningTokens    *int64         `json:"reasoning_tokens"`
	TTFTMS             *float64       `json:"ttft_ms"`
	FirstAnswerMS      *float64       `json:"first_answer_ms"`
	GenerationMS       *float64       `json:"generation_ms"`
	TotalMS            *float64       `json:"total_ms"`
	ClientDecodeTPS    *float64       `json:"client_decode_tps"`
	EngineTimings      *EngineTimings `json:"engine_timings"`
	ToolCallsCount     int            `json:"tool_calls_count"`
	ToolCallsValidJSON int            `json:"tool_calls_valid_json"`
	ToolNames          []string       `json:"tool_names"`
	FinishReason       *string        `json:"finish_reason"`
	MonotonicStartNS   int64          `json:"monotonic_start_ns"`
	MonotonicEndNS     int64          `json:"monotonic_end_ns"`
}

func cloneTurnRecord(src TurnRecord) TurnRecord {
	dst := src
	dst.ErrorCategory = cloneStringPtr(src.ErrorCategory)
	dst.CommonPrefixRatio = cloneFloat64Ptr(src.CommonPrefixRatio)
	dst.PromptTokens = cloneInt64Ptr(src.PromptTokens)
	dst.CachedTokens = cloneInt64Ptr(src.CachedTokens)
	dst.NewPromptTokens = cloneInt64Ptr(src.NewPromptTokens)
	dst.CompletionTokens = cloneInt64Ptr(src.CompletionTokens)
	dst.ReasoningTokens = cloneInt64Ptr(src.ReasoningTokens)
	dst.TTFTMS = cloneFloat64Ptr(src.TTFTMS)
	dst.FirstAnswerMS = cloneFloat64Ptr(src.FirstAnswerMS)
	dst.GenerationMS = cloneFloat64Ptr(src.GenerationMS)
	dst.TotalMS = cloneFloat64Ptr(src.TotalMS)
	dst.ClientDecodeTPS = cloneFloat64Ptr(src.ClientDecodeTPS)
	dst.FinishReason = cloneStringPtr(src.FinishReason)
	if src.ToolNames != nil {
		dst.ToolNames = append([]string(nil), src.ToolNames...)
	}
	dst.EngineTimings = src.EngineTimings.Clone()
	return dst
}

func int64Ptr(v int64) *int64    { return &v }
func stringPtr(v string) *string { return &v }

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
