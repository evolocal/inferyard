package adapters

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

// PrismStreamProtocol validates Prism / llama.cpp chat completion SSE frames and
// updates ResponseState while redacting text deltas across chunk boundaries.
type PrismStreamProtocol struct {
	state           *ResponseState
	emit            EmitFunc
	arrivals        bool
	arrivalIndex    int
	contentStream   *redaction.StreamRedactor
	reasoningStream *redaction.StreamRedactor
	toolCalls       ToolCallAccumulator
}

// NewPrismStreamProtocol constructs a PrismStreamProtocol matching prism.py:StreamProtocol.
func NewPrismStreamProtocol(
	state *ResponseState,
	red *redaction.Redactor,
	emit EmitFunc,
	arrivals bool,
	streaming bool,
) (*PrismStreamProtocol, error) {
	p := &PrismStreamProtocol{
		state:           state,
		emit:            emit,
		arrivals:        arrivals,
		contentStream:   red.Stream(),
		reasoningStream: red.Stream(),
	}
	if arrivals {
		err := SafeEmit(emit, "arrival_capture", map[string]any{
			"streaming": streaming,
			"source":    "decoded_delta",
		}, state.TSendNS)
		if err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *PrismStreamProtocol) text(channel string, raw any, ts int64) error {
	text, ok := raw.(string)
	if !ok {
		return &ProtocolError{Reason: "invalid_content_type"}
	}
	// Prism/llama.cpp parity (prism.py:61-68): ANY non-empty string, including whitespace,
	// triggers first-content / first-answer timestamps and arrival blocks.
	if text != "" {
		if p.arrivals {
			p.arrivalIndex++
			if err := SafeEmit(p.emit, "block_arrived", map[string]any{
				"index":   p.arrivalIndex,
				"channel": channel,
			}, ts); err != nil {
				return err
			}
		}
		if p.state.TFirstContentNS == nil {
			p.state.TFirstContentNS = int64Ptr(ts)
		}
		if channel == "content" && p.state.TFirstAnswerNS == nil {
			p.state.TFirstAnswerNS = int64Ptr(ts)
		}
	}
	if channel == "content" {
		safe := p.contentStream.Feed(text, false)
		p.state.Content = append(p.state.Content, safe)
		return SafeEmit(p.emit, "content", map[string]any{"text": safe}, ts)
	}
	safe := p.reasoningStream.Feed(text, false)
	p.state.Reasoning = append(p.state.Reasoning, safe)
	return SafeEmit(p.emit, "reasoning", map[string]any{"text": safe}, ts)
}

// Flush drains buffered stream-redactor bytes for content and reasoning channels.
func (p *PrismStreamProtocol) Flush(ts int64) error {
	if safe := p.contentStream.Feed("", true); safe != "" {
		p.state.Content = append(p.state.Content, safe)
		if err := SafeEmit(p.emit, "content", map[string]any{"text": safe}, ts); err != nil {
			return err
		}
	}
	p.state.Redacted = p.state.Redacted || p.contentStream.Changed()
	if safe := p.reasoningStream.Feed("", true); safe != "" {
		p.state.Reasoning = append(p.state.Reasoning, safe)
		if err := SafeEmit(p.emit, "reasoning", map[string]any{"text": safe}, ts); err != nil {
			return err
		}
	}
	p.state.Redacted = p.state.Redacted || p.reasoningStream.Changed()
	return nil
}

// Accept processes one decoded SSE event payload or "[DONE]" sentinel.
func (p *PrismStreamProtocol) Accept(data string, ts int64) error {
	if p.state.Done {
		return &ProtocolError{Reason: "event_after_done"}
	}
	if data == "[DONE]" {
		if !p.state.HasFinishReason || !AllowedFinishReason(p.state.FinishReason, p.state.AllowToolCalls) {
			return &ProtocolError{Reason: "missing_or_unexpected_finish_reason"}
		}
		if calls := p.toolCalls.Calls(); len(calls) > 0 {
			p.state.ToolCalls = calls
		}
		if p.state.FinishReason == "tool_calls" && len(p.state.ToolCalls) == 0 {
			return &ProtocolError{Reason: "empty_tool_calls"}
		}
		if err := p.Flush(ts); err != nil {
			return err
		}
		p.state.Done = true
		return SafeEmit(p.emit, "protocol_end", map[string]any{}, ts)
	}
	parsed, err := canonicaljson.ParseStrict([]byte(data))
	if err != nil {
		return &ProtocolError{Reason: "invalid_sse_json"}
	}
	event, ok := asMap(parsed)
	if !ok || isPythonTruthy(event["error"]) {
		return &ProtocolError{Reason: "service_error_event"}
	}
	if p.arrivals {
		if rawTimings, hasTimings := event["timings"]; hasTimings {
			final := p.state.HasFinishReason || choicesHaveFinalFinish(event["choices"])
			if err := SafeEmit(p.emit, "engine_timings", timing.CaptureTimings(rawTimings, final), ts); err != nil {
				return err
			}
		}
	}
	if err := p.acceptUsage(event, ts); err != nil {
		return err
	}
	return p.acceptChoices(event, ts)
}

func (p *PrismStreamProtocol) acceptUsage(event map[string]any, ts int64) error {
	rawUsage, exists := event["usage"]
	if !exists || rawUsage == nil {
		return nil
	}
	usage, ok := asMap(rawUsage)
	if !ok {
		return &ProtocolError{Reason: "invalid_usage"}
	}
	if val, has := usage["completion_tokens"]; !has || val == nil {
		p.state.CompletionTokens = nil
	} else if n, ok := asNonNegInt(val); ok {
		p.state.CompletionTokens = int64Ptr(n)
	} else {
		return &ProtocolError{Reason: "invalid_usage"}
	}
	if val, has := usage["prompt_tokens"]; !has || val == nil {
		p.state.PromptTokens = nil
	} else if n, ok := asNonNegInt(val); ok {
		p.state.PromptTokens = int64Ptr(n)
	} else {
		return &ProtocolError{Reason: "invalid_usage"}
	}
	return SafeEmit(p.emit, "usage", UsagePayload(p.state.PromptTokens, p.state.CompletionTokens), ts)
}

func (p *PrismStreamProtocol) acceptChoices(event map[string]any, ts int64) error {
	choices, ok := asSlice(event["choices"])
	if !ok || len(choices) > 1 {
		return &ProtocolError{Reason: "invalid_choices"}
	}
	if len(choices) == 0 {
		return nil
	}
	choice, ok := asMap(choices[0])
	if !ok {
		return &ProtocolError{Reason: "invalid_choice"}
	}
	if idx, idxOK := asStrictInt64(choice["index"]); !idxOK || idx != 0 {
		return &ProtocolError{Reason: "invalid_choice"}
	}
	var delta map[string]any
	if rawDelta, hasDelta := choice["delta"]; !hasDelta {
		delta = map[string]any{}
	} else {
		var dOK bool
		delta, dOK = asMap(rawDelta)
		if !dOK {
			return &ProtocolError{Reason: "invalid_delta"}
		}
	}
	for _, field := range [][2]string{
		{"content", "content"},
		{"reasoning_content", "reasoning"},
		{"reasoning", "reasoning"},
	} {
		val := delta[field[0]]
		if val == nil {
			continue
		}
		if p.state.HasFinishReason {
			if s, isStr := val.(string); !isStr || s != "" {
				return &ProtocolError{Reason: "content_after_finish"}
			}
		}
		if err := p.text(field[1], val, ts); err != nil {
			return err
		}
	}
	if p.state.AllowToolCalls && delta["tool_calls"] != nil {
		if p.state.HasFinishReason {
			return &ProtocolError{Reason: "content_after_finish"}
		}
		if err := p.toolCalls.AcceptDelta(delta["tool_calls"]); err != nil {
			return &ProtocolError{Reason: "invalid_delta"}
		}
		if p.state.TFirstContentNS == nil {
			p.state.TFirstContentNS = int64Ptr(ts)
		}
	}
	if rawReason := choice["finish_reason"]; rawReason != nil {
		reason, isStr := rawReason.(string)
		if !isStr || p.state.HasFinishReason {
			return &ProtocolError{Reason: "invalid_finish_reason"}
		}
		p.state.FinishReason = reason
		p.state.HasFinishReason = true
		if err := SafeEmit(p.emit, "finish", map[string]any{"raw_finish_reason": reason}, ts); err != nil {
			return err
		}
		if !AllowedFinishReason(reason, p.state.AllowToolCalls) {
			return &ProtocolError{Reason: "unexpected_finish_reason"}
		}
	}
	return nil
}

func choicesHaveFinalFinish(raw any) bool {
	choices, ok := asSlice(raw)
	if !ok {
		return false
	}
	for _, item := range choices {
		c, cOK := asMap(item)
		if !cOK {
			continue
		}
		if fr, _ := c["finish_reason"].(string); fr == "stop" || fr == "length" || fr == "tool_calls" {
			return true
		}
	}
	return false
}

func isPythonTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		if f, ok := asStrictFloat64(v); ok {
			return f != 0
		}
		return true
	}
}

func consumePrismSSEStream(
	ctx context.Context,
	body io.Reader,
	protocol *PrismStreamProtocol,
	state *ResponseState,
	clock ClockFunc,
) (int64, error) {
	decoder := NewSSEDecoder(SSEDecoderOptions{})
	var terminalTime int64
	hasTerminal := false
	buf := make([]byte, 32*1024)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			now := clock()
			events, err := decoder.Feed(buf[:n])
			if err != nil {
				return 0, err
			}
			for _, ev := range events {
				if err := protocol.Accept(ev, now); err != nil {
					return 0, err
				}
				if state.Done {
					terminalTime = now
					hasTerminal = true
				}
			}
			if state.Done {
				break
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if ctx != nil && ctx.Err() != nil {
				return 0, ctx.Err()
			}
			return 0, readErr
		}
	}
	if !state.Done || !hasTerminal {
		if err := decoder.Finish(); err != nil {
			return 0, err
		}
		return 0, &ProtocolError{Reason: "missing_protocol_end"}
	}
	return terminalTime, nil
}

func consumePrismOrdinaryResponse(
	ctx context.Context,
	body io.Reader,
	protocol *PrismStreamProtocol,
	clock ClockFunc,
) (int64, error) {
	rawBody, err := ReadBoundedBytes(ctx, body, MaxResponseBytes, &ProtocolError{Reason: "response_too_large"})
	if err != nil {
		return 0, err
	}
	if !utf8.Valid(rawBody) {
		return 0, ErrInvalidUTF8
	}
	parsed, err := canonicaljson.ParseStrict(rawBody)
	if err != nil {
		return 0, &evidence.ContractError{Field: "response", Reason: "invalid_json"}
	}
	ev, ok := asMap(parsed)
	if !ok {
		return 0, &ProtocolError{Reason: "invalid_ordinary_response"}
	}
	choices, ok := asSlice(ev["choices"])
	if !ok || len(choices) != 1 {
		return 0, &ProtocolError{Reason: "invalid_ordinary_response"}
	}
	choice, ok := asMap(choices[0])
	if !ok {
		return 0, &ProtocolError{Reason: "invalid_ordinary_choice"}
	}
	msg, ok := asMap(choice["message"])
	if !ok {
		return 0, &ProtocolError{Reason: "invalid_ordinary_message"}
	}
	_, isStr := msg["content"].(string)
	hasToolCalls := protocol.state.AllowToolCalls && msg["tool_calls"] != nil
	if !isStr && !(hasToolCalls && msg["content"] == nil) {
		return 0, &ProtocolError{Reason: "invalid_ordinary_message"}
	}
	now := clock()
	synthetic := map[string]any{
		"choices": []any{
			map[string]any{
				"index":         int64(0),
				"delta":         msg,
				"finish_reason": choice["finish_reason"],
			},
		},
		"usage": ev["usage"],
	}
	if timingsRaw, hasTimings := ev["timings"]; hasTimings {
		synthetic["timings"] = timingsRaw
	}
	encoded, err := canonicaljson.Marshal(synthetic, canonicaljson.Options{})
	if err != nil {
		return 0, err
	}
	if err := protocol.Accept(string(encoded), now); err != nil {
		return 0, err
	}
	if err := protocol.Accept("[DONE]", now); err != nil {
		return 0, err
	}
	return now, nil
}

func classifyPrismError(parentCtx, reqCtx context.Context, err error) (string, error) {
	var evErr *evidence.EvidenceError
	if errors.As(err, &evErr) {
		return "", err
	}
	if parentCtx != nil && errors.Is(parentCtx.Err(), context.Canceled) {
		return "", parentCtx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || (reqCtx != nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded)) {
		return "total_timeout", nil
	}
	var protoErr *ProtocolError
	if errors.As(err, &protoErr) {
		return protoErr.Reason, nil
	}
	var contractErr *evidence.ContractError
	if errors.As(err, &contractErr) || errors.Is(err, ErrInvalidUTF8) {
		return "protocol_error", nil
	}
	return "transport_error", nil
}
