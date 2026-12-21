// Package adapters implements inference server HTTP/SSE adapters for Prism,
// Lab-patched engines (ninfer/kvmem), and local OpenAI engines.
package adapters

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// Adapter identifiers and wire protocol constants.
const (
	PrismAdapterID                = "prism_llama_server_v1"
	KVMemAdapterID                = "kvmem"
	NInferAdapterID               = "ninfer"
	LocalOpenAIAdapterID          = evidence.LocalAdapter
	PrismBuild                    = evidence.PrismBuild
	PrismTemplateProfile          = "prism.adfffbe41.lexer_source.v1"
	CacheProtocolPrismPrefixReuse = "prism_prefix_reuse.v1"
	MaxResponseBytes              = 8 * 1024 * 1024
	MaxLabResponseBytes           = 2 * 1024 * 1024
	MaxGenerationWireBytes        = 16 * 1024 * 1024
	MaxSSEFrameBytes              = 256 * 1024
)

// WindowsBatchAdapters lists adapters eligible for Windows Phase 2 batch live runs.
var WindowsBatchAdapters = []string{KVMemAdapterID, NInferAdapterID, PrismAdapterID}

// GenerationNumericKeys lists generation parameters verified numerically against slots.params.
var GenerationNumericKeys = []string{
	"seed", "temperature", "top_k", "top_p", "min_p", "presence_penalty", "repeat_penalty",
}

// ProtocolError carries a stable wire protocol failure reason for Prism streams.
type ProtocolError struct{ Reason string }

func (e *ProtocolError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

// FitTransportError carries a stable reason code from local engine observation/queue validation.
type FitTransportError struct{ Reason string }

func (e *FitTransportError) Error() string {
	if e == nil {
		return ""
	}
	return e.Reason
}

type (
	EmitFunc            func(kind string, data map[string]any, timestampNS int64) error
	BeforeSendFunc      func(sendNS int64) bool
	ObserveFunc         func(state string, data any)
	ClockFunc           func() int64
	BindingVerifierFunc func(ctx context.Context, cfg map[string]any) (map[string]any, error)
	StartTicksFunc      func(pid int) (int64, error)
)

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

// Adapter is the unified contract implemented by all inference server adapters.
type Adapter interface {
	AdapterID() string
	Origin() string
	IdleSource() string
	ObservationMode() string
	LocalProfile() bool
	HaltOnFailed() bool
	QueueReady() bool
	NativeUncertain() bool
	Redactor() *redaction.Redactor
	LastState() *ResponseState
	CapabilityEvidence() map[string]any
	TemplateIdentity() map[string]any
	SetCaptureArrivals(enabled bool)
	SetCacheProtocol(protocol string)
	SeedVerifiedBinding(cfg, serviceBinding map[string]any)
	VerifyService(ctx context.Context, timeout time.Duration) error
	RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any
	PrepareRequest(body map[string]any) (map[string]any, error)
	VerifyProperties(ctx context.Context, cfg map[string]any) (map[string]any, error)
	TokenBudget(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error)
	TokenBudgets(ctx context.Context, cfg map[string]any, prompts []string) ([]map[string]any, error)
	VerifyEffective(ctx context.Context, cfg map[string]any, expectedInputTokens *int64, state *ResponseState) (map[string]any, error)
	Generate(ctx context.Context, body map[string]any, timeout time.Duration, emit EmitFunc, beforeSend BeforeSendFunc) (map[string]any, error)
	WaitIdle(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error)
	WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error)
	Close() error
}

// SupportedAdapters returns all implemented adapter identifiers in canonical order.
func SupportedAdapters() []string {
	return []string{PrismAdapterID, KVMemAdapterID, NInferAdapterID, LocalOpenAIAdapterID}
}

// BuildAdapter constructs the concrete Adapter declared by cfg["engine"]["adapter"].
func BuildAdapter(cfg map[string]any, opts Options) (Adapter, error) {
	eng, _ := asMap(cfg["engine"])
	origin := opts.Origin
	if origin == "" {
		ep, _ := asMap(cfg["endpoint"])
		origin = stringVal(ep["url"])
	}
	return BuildAdapterByID(stringVal(eng["adapter"]), origin, opts)
}

// BuildAdapterByID constructs the concrete Adapter for identifier bound to origin.
func BuildAdapterByID(identifier, origin string, opts Options) (Adapter, error) {
	switch identifier {
	case PrismAdapterID:
		return NewPrismAdapter(origin, opts)
	case KVMemAdapterID, NInferAdapterID:
		return NewLabAdapter(identifier, origin, opts)
	case LocalOpenAIAdapterID:
		return NewLocalEngineAdapter(origin, opts)
	default:
		return nil, &evidence.ContractError{Field: "config.engine.adapter", Reason: "adapter is not implemented"}
	}
}

// IdleEvidence constructs an idle_observed event payload.
func IdleEvidence(adapter Adapter, state string, observation any) map[string]any {
	source := "/slots:is_processing"
	if adapter != nil && adapter.IdleSource() != "" {
		source = adapter.IdleSource()
	}
	result := map[string]any{"state": state, "source": source}
	if source == "/lab/v1/lifecycle" {
		result["lab_snapshot"] = observation
	}
	return result
}

func IsNative(adapter Adapter) bool         { return adapter != nil && adapter.ObservationMode() == "native" }
func ObservesBeforeIdle(id string) bool     { return evidence.ObservesBeforeIdle(id) }
func MonotonicNS() int64                    { return evidence.MonotonicNS() }
func resolveClock(c ClockFunc) ClockFunc {
	if c != nil {
		return c
	}
	return MonotonicNS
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

// Terminal returns the canonical terminal request summary.
func (s *ResponseState) Terminal(now int64, errCategory, overrideState string) map[string]any {
	success := s.Done && AllowedFinishReason(s.FinishReason, s.AllowToolCalls) && errCategory == ""
	execState := overrideState
	if execState == "" {
		if success {
			execState = "completed"
		} else {
			execState = "failed"
		}
	}
	var rawFinish, errOut, tokenSource, tokenScope any
	if s.HasFinishReason {
		rawFinish = s.FinishReason
	}
	if !success && errCategory != "" {
		errOut = errCategory
	}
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

func fetchParallelBudgets(
	ctx context.Context,
	prompts []string,
	fn func(context.Context, string) (map[string]any, error),
) ([]map[string]any, error) {
	out := make([]map[string]any, len(prompts))
	if len(prompts) <= 1 {
		for i, p := range prompts {
			b, err := fn(ctx, p)
			if err != nil {
				return nil, err
			}
			out[i] = b
		}
		return out, nil
	}
	sem := make(chan struct{}, 12)
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for i, prompt := range prompts {
		wg.Add(1)
		go func(idx int, p string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-bctx.Done():
				return
			}
			b, err := fn(bctx, p)
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				errMu.Unlock()
				return
			}
			out[idx] = b
		}(i, prompt)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// Value and collection helpers.
func optInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func int64Ptr(v int64) *int64 { return &v }

func sameOptInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && m != nil
}

func asSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, s != nil
	case []string:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	case []map[string]any:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}

func stringSliceField(m map[string]any, key string) ([]string, bool) {
	raw, ok := m[key]
	if !ok {
		return nil, false
	}
	if ss, ok := raw.([]string); ok {
		return append([]string(nil), ss...), true
	}
	sl, ok := raw.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(sl))
	for i, item := range sl {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func asStrictInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint64:
		return int64(n), n <= math.MaxInt64
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		i, err := strconv.ParseInt(s, 10, 64)
		return i, err == nil
	default:
		return 0, false
	}
}

func asNonNegInt(v any) (int64, bool) { n, ok := asStrictInt64(v); return n, ok && n >= 0 }
func asPosInt(v any) (int64, bool)    { n, ok := asStrictInt64(v); return n, ok && n >= 1 }

func asStrictFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func normalizeScalar(v any) any {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int32:
		return int64(n)
	case float32:
		return float64(n)
	case json.Number:
		s := string(n)
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
		} else if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return n
	default:
		return v
	}
}

func isHex(v any, length int) bool {
	s, ok := v.(string)
	if !ok || len(s) != length {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func hasExactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func deepCopyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCopyMap(val)
	case []any:
		if val == nil {
			return nil
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = deepCopyValue(item)
		}
		return out
	case []string:
		if val == nil {
			return nil
		}
		return append([]string(nil), val...)
	case []map[string]any:
		if val == nil {
			return nil
		}
		out := make([]map[string]any, len(val))
		for i, item := range val {
			out[i] = deepCopyMap(item)
		}
		return out
	default:
		return v
	}
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

func stringVal(v any) string { s, _ := v.(string); return s }

func floatSeconds(v any, fallback float64) float64 {
	if f, ok := asStrictFloat64(v); ok && f > 0 {
		return f
	}
	return fallback
}

func durationFromSeconds(sec float64) time.Duration {
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec * float64(time.Second))
}
