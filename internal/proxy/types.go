package proxy

import "net/http"

// ProtocolMode identifies how a turn traversed the observing proxy.
type ProtocolMode string

const (
	ProtocolModeNativeChat            ProtocolMode = "native_chat"
	ProtocolModeNativeResponses       ProtocolMode = "native_responses"
	ProtocolModeResponsesToChatBridge ProtocolMode = "responses_to_chat_bridge"
)

// TurnRole classifies an observed request within an agent benchmark session.
type TurnRole string

const (
	TurnRolePrimary    TurnRole = "primary"
	TurnRoleCompaction TurnRole = "compaction"
	TurnRoleAuxiliary  TurnRole = "auxiliary"
)

// Config configures a loopback observing proxy server.
type Config struct {
	// UpstreamBaseURL must be a loopback HTTP URL (127.0.0.1, localhost, or ::1), with or without /v1.
	UpstreamBaseURL string
	// ServedModel is written into forwarded request payloads as "model" when non-empty.
	ServedModel string
	// AuthToken authenticates /v1/* requests; when empty, a 32-byte random hex nonce is generated.
	AuthToken string
	// UpstreamSupportsResponses overrides /v1/responses detection when non-nil.
	// When nil, the proxy probes lazily on the first /v1/responses call and caches 404/405/501 fallback.
	UpstreamSupportsResponses *bool
	// TargetFloorTokens is the target prompt floor used by turn role classification.
	TargetFloorTokens int64
	// ExpectTools classifies zero-tool small side requests (e.g. auto-title) as auxiliary when true.
	ExpectTools bool
	// TurnsLogPath is an optional JSONL file where each finalized TurnRecord is appended atomically.
	TurnsLogPath string
	// OnTurn is an optional callback invoked after each finalized turn with a copy of the TurnRecord.
	OnTurn func(TurnRecord)
	// HTTPClient optionally overrides the upstream HTTP client (primarily for tests).
	HTTPClient *http.Client
}

// EngineTimings holds engine-reported timing metrics extracted from upstream responses.
// Missing fields remain nil and are never filled with zero.
type EngineTimings struct {
	Definition         string   `json:"definition,omitempty"`
	Speculative        bool     `json:"speculative"`
	CacheN             *int64   `json:"cache_n"`
	PromptN            *int64   `json:"prompt_n"`
	PredictedN         *int64   `json:"predicted_n"`
	PromptMS           *float64 `json:"prompt_ms"`
	PredictedMS        *float64 `json:"predicted_ms"`
	PromptPerSecond    *float64 `json:"prompt_per_second"`
	PredictedPerSecond *float64 `json:"predicted_per_second"`
}

// TurnRecord captures forensic timing, token, prefix-stability, and tool-call evidence for one inference request.
// Unreported numeric metrics remain nil (JSON null) rather than zero.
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
	if src.EngineTimings != nil {
		et := *src.EngineTimings
		et.CacheN = cloneInt64Ptr(et.CacheN)
		et.PromptN = cloneInt64Ptr(et.PromptN)
		et.PredictedN = cloneInt64Ptr(et.PredictedN)
		et.PromptMS = cloneFloat64Ptr(et.PromptMS)
		et.PredictedMS = cloneFloat64Ptr(et.PredictedMS)
		et.PromptPerSecond = cloneFloat64Ptr(et.PromptPerSecond)
		et.PredictedPerSecond = cloneFloat64Ptr(et.PredictedPerSecond)
		dst.EngineTimings = &et
	}
	return dst
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }
func stringPtr(v string) *string    { return &v }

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
