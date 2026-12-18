package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// PrismAdapter implements the verified llama-server adapter for Prism builds.
type PrismAdapter struct {
	client            *LoopbackClient
	redactor          *redaction.Redactor
	buildInfo         string
	verifiedBuildInfo string
	expectedSlots     int64
	lastState         *ResponseState
	captureArrivals   bool
	cacheProtocol     string
	templateIdentity  map[string]any
	clock             ClockFunc
}

// NewPrismAdapter creates a PrismAdapter pinned to a validated loopback origin.
func NewPrismAdapter(origin string, opts Options) (*PrismAdapter, error) {
	client, err := NewLoopbackClient(origin, LoopbackClientOptions{
		Secret:     opts.Secret,
		Transport:  opts.Transport,
		LookupHost: opts.LookupHost,
	})
	if err != nil {
		return nil, err
	}
	return &PrismAdapter{
		client:        client,
		redactor:      redaction.NewRedactor(opts.Secret),
		buildInfo:     PrismBuild,
		expectedSlots: 1,
		clock:         resolveClock(opts.Clock),
	}, nil
}

func (a *PrismAdapter) AdapterID() string                  { return PrismAdapterID }
func (a *PrismAdapter) Origin() string                     { return a.client.Origin }
func (a *PrismAdapter) IdleSource() string                 { return "/slots:is_processing" }
func (a *PrismAdapter) ObservationMode() string            { return "" }
func (a *PrismAdapter) LocalProfile() bool                 { return false }
func (a *PrismAdapter) HaltOnFailed() bool                 { return false }
func (a *PrismAdapter) Redactor() *redaction.Redactor      { return a.redactor }
func (a *PrismAdapter) LastState() *ResponseState          { return a.lastState }
func (a *PrismAdapter) CapabilityEvidence() map[string]any { return nil }
func (a *PrismAdapter) TemplateIdentity() map[string]any   { return a.templateIdentity }
func (a *PrismAdapter) SetCaptureArrivals(enabled bool)    { a.captureArrivals = enabled }
func (a *PrismAdapter) SetCacheProtocol(protocol string)   { a.cacheProtocol = protocol }
func (a *PrismAdapter) Close() error                       { return a.client.Close() }

// PrismRequestBody builds the frozen Prism / llama.cpp chat-completion request body.
func PrismRequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	gen, _ := asMap(cfg["generation"])
	model, _ := asMap(cfg["model"])
	cond, _ := asMap(cfg["conditions"])
	reasoning := stringVal(gen["reasoning_mode"])
	body := map[string]any{
		"model":                model["display_name"],
		"messages":             []any{map[string]any{"role": "user", "content": prompt}},
		"n":                    int64(1),
		"stream":               stream,
		"cache_prompt":         cond["cache_policy"] == "enabled",
		"chat_template_kwargs": map[string]any{"enable_thinking": reasoning == "on"},
	}
	for k, v := range gen {
		if k != "seed_support" && k != "reasoning_mode" {
			body[k] = deepCopyValue(v)
		}
	}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	return body
}

// RequestBody constructs the Prism request body matching prism.py:request_body.
func (a *PrismAdapter) RequestBody(cfg map[string]any, prompt string, stream bool) map[string]any {
	return PrismRequestBody(cfg, prompt, stream)
}

// Management performs a GET (when body is nil) or POST JSON management call.
func (a *PrismAdapter) Management(
	ctx context.Context,
	path string,
	body map[string]any,
	timeout time.Duration,
) (any, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	method := http.MethodGet
	var encoded []byte
	if body != nil {
		method = http.MethodPost
		var err error
		encoded, err = canonicaljson.Marshal(body, canonicaljson.Options{})
		if err != nil {
			return nil, &evidence.PreflightError{Code: "management_unavailable"}
		}
	}
	req, err := a.client.NewRequest(reqCtx, method, path, encoded, nil)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, &evidence.PreflightError{Code: "management_http_error"}
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil || !utf8.Valid(raw) {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "management_unavailable"}
	}
	return parsed, nil
}

// Slots queries /slots and verifies the single-slot schema (id == 0, bool is_processing).
func (a *PrismAdapter) Slots(ctx context.Context) ([]map[string]any, error) {
	raw, err := a.Management(ctx, "/slots", nil, 5*time.Second)
	if err != nil {
		return nil, err
	}
	items, ok := asSlice(raw)
	if !ok || len(items) != 1 {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	slot, ok := asMap(items[0])
	if !ok {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	_, procBool := slot["is_processing"].(bool)
	slotID, idOK := asStrictInt64(slot["id"])
	if !procBool || !idOK || slotID != 0 {
		return nil, &evidence.PreflightError{Code: "unverified_slot_schema"}
	}
	return []map[string]any{slot}, nil
}

// WaitIdle polls /slots with bounded backoff until slot 0 reports is_processing == false.
func (a *PrismAdapter) WaitIdle(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	deadline := time.Now().Add(timeout)
	backoffs := []time.Duration{
		10 * time.Millisecond,
		20 * time.Millisecond,
		50 * time.Millisecond,
		100 * time.Millisecond,
		250 * time.Millisecond,
	}
	for attempt := 0; ; attempt++ {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		slotCtx, cancel := context.WithTimeout(ctx, remaining)
		slots, err := a.Slots(slotCtx)
		cancel()
		if err == nil {
			idle := slots[0]["is_processing"] == false
			if observe != nil {
				st := "busy"
				if idle {
					st = "idle"
				}
				observe(st, slots)
			}
			if idle {
				return true, nil
			}
		} else {
			if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
				return false, ctx.Err()
			}
			if observe != nil {
				observe("unknown", nil)
			}
		}
		idx := min(attempt, len(backoffs)-1)
		wait := backoffs[idx]
		if rem := time.Until(deadline); wait > rem {
			wait = rem
		}
		if err := sleepContext(ctx, wait); err != nil {
			return false, err
		}
	}
}

// WaitReady delegates to WaitIdle for slot-observable Prism adapters.
func (a *PrismAdapter) WaitReady(ctx context.Context, timeout time.Duration, observe ObserveFunc) (bool, error) {
	return a.WaitIdle(ctx, timeout, observe)
}

func (a *PrismAdapter) sendChatCompletion(
	ctx context.Context,
	body map[string]any,
	emit EmitFunc,
	protocol *PrismStreamProtocol,
	state *ResponseState,
) (int64, error) {
	encoded, err := canonicaljson.Marshal(body, canonicaljson.Options{})
	if err != nil {
		return 0, &evidence.ContractError{Field: "request", Reason: "invalid_json"}
	}
	req, err := a.client.NewRequest(ctx, http.MethodPost, "/v1/chat/completions", encoded, nil)
	if err != nil {
		return 0, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if a.captureArrivals {
		if err := SafeEmit(emit, "http_response", map[string]any{"status_code": resp.StatusCode}, a.clock()); err != nil {
			return 0, err
		}
	}
	if resp.StatusCode != http.StatusOK {
		return 0, &ProtocolError{Reason: "http_error"}
	}
	stream, _ := body["stream"].(bool)
	if stream {
		return consumePrismSSEStream(ctx, resp.Body, protocol, state, a.clock)
	}
	return consumePrismOrdinaryResponse(ctx, resp.Body, protocol, a.clock)
}

// Generate sends one /v1/chat/completions request (streaming or ordinary) and returns the terminal map.
func (a *PrismAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit EmitFunc,
	beforeSend BeforeSendFunc,
) (map[string]any, error) {
	a.lastState = nil
	sendNS := a.clock()
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	stream, _ := body["stream"].(bool)
	state := &ResponseState{TSendNS: sendNS, AllowToolCalls: BodyHasTools(body)}
	if a.captureArrivals && stream {
		state.BlockIntervals = evidence.NewBlockIntervalCollector()
	}
	a.lastState = state
	protocol, err := NewPrismStreamProtocol(state, a.redactor, emit, a.captureArrivals, stream)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	terminalTime, err := a.sendChatCompletion(reqCtx, body, emit, protocol, state)
	var errCategory string
	if err != nil {
		var fatalErr error
		errCategory, fatalErr = classifyPrismError(ctx, reqCtx, err)
		if fatalErr != nil {
			_ = protocol.Flush(a.clock())
			return nil, fatalErr
		}
	}
	now := a.clock()
	if errCategory == "" && terminalTime > 0 {
		now = terminalTime
	}
	if err := protocol.Flush(now); err != nil {
		return nil, err
	}
	return state.Terminal(now, errCategory, ""), nil
}
