// Package adapters implements inference server HTTP/SSE adapters for Prism,
// upstream llama.cpp, Lab-patched engines (kvmem/ninfer), and local OpenAI engines.
package adapters

import (
	"context"
	"net/http"
	"strings"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// Adapter identifiers and wire protocol constants.
const (
	PrismAdapterID                = "prism_llama_server_v1"
	LlamaCppAdapterID             = "llama_cpp_b11146_v1"
	KVMemAdapterID                = "kvmem"
	NInferAdapterID               = "ninfer"
	LocalOpenAIAdapterID          = evidence.LocalAdapter
	PrismBuild                    = evidence.PrismBuild
	PrismTemplateProfile          = "prism.adfffbe41.lexer_source.v1"
	CacheProtocolPrismPrefixReuse = "prism_prefix_reuse.v1"
	LlamaCppBuild                 = "b11146-7fe450e19"
	MaxResponseBytes              = 8 * 1024 * 1024
	MaxLabResponseBytes           = 2 * 1024 * 1024
	MaxGenerationWireBytes        = 16 * 1024 * 1024
	MaxSSEFrameBytes              = 256 * 1024
)

// GenerationNumericKeys lists generation parameters verified numerically against slots.params.
var GenerationNumericKeys = []string{
	"seed",
	"temperature",
	"top_k",
	"top_p",
	"min_p",
	"presence_penalty",
	"repeat_penalty",
}

// ProtocolError carries a stable wire protocol failure reason for Prism/LlamaCpp streams.
type ProtocolError struct {
	Reason string
}

func (e *ProtocolError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// FitTransportError carries a stable reason code from local engine observation/queue validation.
type FitTransportError struct {
	Reason string
}

func (e *FitTransportError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// EmitFunc receives adapter stream events during generation.
type EmitFunc func(kind string, data map[string]any, timestampNS int64) error

// BeforeSendFunc runs right before dispatching a generation HTTP request; returning false aborts without sending.
type BeforeSendFunc func(sendNS int64) bool

// ObserveFunc receives service idle/readiness polling observations.
type ObserveFunc func(state string, data any)

// ClockFunc returns a monotonically non-decreasing nanosecond timestamp (> 0).
type ClockFunc func() int64

// BindingVerifierFunc verifies the bound local service and returns its binding service map.
type BindingVerifierFunc func(ctx context.Context, cfg map[string]any) (map[string]any, error)

// StartTicksFunc returns the OS process start ticks for pid.
type StartTicksFunc func(pid int) (int64, error)

// Options configures adapter construction in BuildAdapter and concrete constructors.
type Options struct {
	Origin          string
	Secret          string
	Transport       http.RoundTripper
	Clock           ClockFunc
	LookupHost      func(ctx context.Context, host string) ([]string, error)
	BindingVerifier BindingVerifierFunc
	StartTicks      StartTicksFunc
}

// Adapter is the common contract implemented by all Wave 4a inference server adapters.
type Adapter interface {
	AdapterID() string
	Origin() string
	IdleSource() string
	ObservationMode() string
	LocalProfile() bool
	HaltOnFailed() bool
	Redactor() *redaction.Redactor
	LastState() *ResponseState
	CapabilityEvidence() map[string]any
	TemplateIdentity() map[string]any
	SetCaptureArrivals(enabled bool)
	SetCacheProtocol(protocol string)
	RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any
	VerifyProperties(ctx context.Context, cfg map[string]any) (map[string]any, error)
	TokenBudget(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error)
	VerifyEffective(ctx context.Context, cfg map[string]any, expectedInputTokens *int64, state *ResponseState) (map[string]any, error)
	Generate(ctx context.Context, body map[string]any, timeout time.Duration, emit EmitFunc, beforeSend BeforeSendFunc) (map[string]any, error)
	WaitIdle(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error)
	WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error)
	Close() error
}

// ResponseState accumulates streaming/ordinary generation state and produces the terminal summary.
type ResponseState struct {
	TSendNS           int64
	TFirstContentNS   *int64
	TFirstAnswerNS    *int64
	FinishReason      string
	HasFinishReason   bool
	CompletionTokens  *int64
	PromptTokens      *int64
	Content           []string
	Reasoning         []string
	AllowToolCalls    bool
	ToolCalls         []ToolCall
	Done              bool
	Redacted          bool
	RequestID         string
	ParameterEvidence map[string]any
	BlockIntervals    *evidence.BlockIntervalCollector
}

// Terminal returns the canonical terminal request summary matching http_stream.py:ResponseState.terminal.
func (s *ResponseState) Terminal(now int64, errCategory string, overrideState string) map[string]any {
	success := s.Done && AllowedFinishReason(s.FinishReason, s.AllowToolCalls) && errCategory == ""
	execState := overrideState
	if execState == "" {
		if success {
			execState = "completed"
		} else {
			execState = "failed"
		}
	}
	var rawFinish any
	if s.HasFinishReason {
		rawFinish = s.FinishReason
	}
	var errOut any
	if !success && errCategory != "" {
		errOut = errCategory
	}
	var tokenSource, tokenScope any
	if s.CompletionTokens != nil {
		tokenSource = "endpoint.usage"
		tokenScope = "completion_tokens"
	}
	out := map[string]any{
		"execution_state":    execState,
		"raw_finish_reason":  rawFinish,
		"budget_exhausted":   s.HasFinishReason && s.FinishReason == "length",
		"error_category":     errOut,
		"protocol_complete":  s.Done,
		"t_send_ns":          s.TSendNS,
		"t_first_content_ns": optInt64(s.TFirstContentNS),
		"t_first_answer_ns":  optInt64(s.TFirstAnswerNS),
		"t_terminal_ns":      now,
		"content":            strings.Join(s.Content, ""),
		"reasoning":          strings.Join(s.Reasoning, ""),
		"completion_tokens":  optInt64(s.CompletionTokens),
		"token_source":       tokenSource,
		"token_scope":        tokenScope,
	}
	if len(s.ToolCalls) > 0 {
		out["tool_calls"] = ToolCallsToOpenAIMaps(s.ToolCalls)
	}
	if s.BlockIntervals != nil {
		out["block_intervals"] = s.BlockIntervals.RequestSummary()
	}
	return out
}

var (
	monoOrigin = time.Now()
	monoBaseNS = computeMonoBaseNS(monoOrigin)
)

func computeMonoBaseNS(t time.Time) int64 {
	if ns := t.UnixNano(); ns >= 1_000_000_000 {
		return ns
	}
	return 1_000_000_000
}

// MonotonicNS returns a strictly monotonic positive nanosecond timestamp.
func MonotonicNS() int64 {
	return monoBaseNS + time.Since(monoOrigin).Nanoseconds()
}

func resolveClock(c ClockFunc) ClockFunc {
	if c != nil {
		return c
	}
	return MonotonicNS
}
