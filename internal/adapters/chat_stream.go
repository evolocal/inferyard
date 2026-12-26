package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

const (
	chatModePrism  = "prism"
	chatModeLab    = "lab"
	chatModeNative = "native"
)

var labUsageCounterKeys = []string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}

type chatStreamConfig struct {
	mode            string
	client          *LoopbackClient
	headers         map[string]string
	state           *ResponseState
	redactor        *redaction.Redactor
	emit            EmitFunc
	captureArrivals bool
	streaming       bool
	requestID       string
	instanceID      string
	timingDef       string
	clock           ClockFunc
}

type chatStreamRunner struct {
	cfg             chatStreamConfig
	contentStream   *redaction.StreamRedactor
	reasoningStream *redaction.StreamRedactor
	toolCalls       ToolCallAccumulator
	labUsage        map[string]int64
	prevPrompt      *int64
	prevComp        *int64
	hasPrevUsage    bool
	capturedTimings map[string]any
	seenDone        bool
}

func newChatStreamRunner(cfg chatStreamConfig) *chatStreamRunner {
	return &chatStreamRunner{
		cfg:             cfg,
		contentStream:   cfg.redactor.Stream(),
		reasoningStream: cfg.redactor.Stream(),
		labUsage:        make(map[string]int64, 5),
	}
}

func (r *chatStreamRunner) isPrism() bool { return r.cfg.mode == chatModePrism }

func (r *chatStreamRunner) protoErr(prismReason, labReason string) error {
	if r.isPrism() {
		return &ProtocolError{Reason: prismReason}
	}
	return &evidence.LabProtocolError{Reason: labReason}
}

func (r *chatStreamRunner) flush(ts int64) error {
	if safe := r.contentStream.Feed("", true); safe != "" {
		r.cfg.state.Content = append(r.cfg.state.Content, safe)
		if err := SafeEmit(r.cfg.emit, "content", map[string]any{"text": safe}, ts); err != nil {
			return err
		}
	}
	r.cfg.state.Redacted = r.cfg.state.Redacted || r.contentStream.Changed()
	if safe := r.reasoningStream.Feed("", true); safe != "" {
		r.cfg.state.Reasoning = append(r.cfg.state.Reasoning, safe)
		if err := SafeEmit(r.cfg.emit, "reasoning", map[string]any{"text": safe}, ts); err != nil {
			return err
		}
	}
	r.cfg.state.Redacted = r.cfg.state.Redacted || r.reasoningStream.Changed()
	return nil
}

func (r *chatStreamRunner) run(ctx context.Context, body map[string]any) (int64, error) {
	if r.cfg.captureArrivals {
		if err := SafeEmit(r.cfg.emit, "arrival_capture", map[string]any{
			"streaming": r.cfg.streaming,
			"source":    "decoded_delta",
		}, r.cfg.state.TSendNS); err != nil {
			return 0, err
		}
	}
	encoded, err := canonicaljson.Marshal(body, canonicaljson.Options{})
	if err != nil {
		if r.isPrism() {
			return 0, &evidence.ContractError{Field: "request", Reason: "invalid_json"}
		}
		return 0, err
	}
	req, err := r.cfg.client.NewRequest(ctx, http.MethodPost, "/v1/chat/completions", encoded, r.cfg.headers)
	if err != nil {
		return 0, err
	}
	resp, err := r.cfg.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if !r.isPrism() || r.cfg.captureArrivals {
		if err := SafeEmit(r.cfg.emit, "http_response", map[string]any{"status_code": resp.StatusCode}, r.cfg.clock()); err != nil {
			return 0, err
		}
	}
	if resp.StatusCode != http.StatusOK {
		return 0, r.protoErr("http_error", "http_error")
	}
	if r.cfg.streaming {
		return r.consumeSSE(ctx, resp.Body)
	}
	return r.consumeOrdinary(ctx, resp.Body)
}

func (r *chatStreamRunner) consumeSSE(ctx context.Context, body io.Reader) (int64, error) {
	decOpts := SSEDecoderOptions{}
	if !r.isPrism() {
		decOpts = SSEDecoderOptions{
			MaxBufferBytes:     MaxSSEFrameBytes,
			ErrorFactory:       func(reason string) error { return &evidence.LabProtocolError{Reason: reason} },
			TooLargeReason:     "lab_generation_size",
			IncompleteReason:   "lab_generation_truncated",
			InvalidFieldReason: "lab_generation_frame",
			AllowedPrefixes:    []string{":"},
			UTF8Reason:         "lab_generation_utf8",
		}
	}
	decoder := NewSSEDecoder(decOpts)
	var wireBytes int
	var terminalTime int64
	buf := make([]byte, 32*1024)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			now := r.cfg.clock()
			if !r.isPrism() {
				wireBytes += n
				if wireBytes > MaxGenerationWireBytes {
					return 0, &evidence.LabProtocolError{Reason: "lab_generation_size"}
				}
			}
			events, err := decoder.Feed(buf[:n])
			if err != nil {
				return 0, err
			}
			for _, ev := range events {
				if err := r.acceptSSEEvent(ev, now); err != nil {
					return 0, err
				}
				if r.seenDone && terminalTime == 0 {
					terminalTime = now
				}
			}
			if r.isPrism() && r.seenDone {
				if readErr != nil && !errors.Is(readErr, io.EOF) {
					if ctx != nil && ctx.Err() != nil {
						return 0, ctx.Err()
					}
					return 0, readErr
				}
				if err := decoder.Finish(); err != nil {
					return 0, err
				}
				if ctx != nil && ctx.Err() != nil {
					return 0, ctx.Err()
				}
				if err := r.completePrism(terminalTime); err != nil {
					return 0, err
				}
				return terminalTime, nil
			}
			if ctx != nil && ctx.Err() != nil {
				return 0, ctx.Err()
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
	if err := decoder.Finish(); err != nil {
		return 0, err
	}
	if !r.seenDone {
		return 0, r.protoErr("missing_protocol_end", "lab_generation_done")
	}
	if r.isPrism() {
		if !r.cfg.state.Done {
			if err := r.completePrism(terminalTime); err != nil {
				return 0, err
			}
		}
		return terminalTime, nil
	}
	return r.finishLabOrNative(r.cfg.clock())
}

func (r *chatStreamRunner) consumeOrdinary(ctx context.Context, body io.Reader) (int64, error) {
	maxBytes := MaxResponseBytes
	sizeErr := r.protoErr("response_too_large", "lab_generation_size")
	if !r.isPrism() {
		maxBytes = MaxGenerationWireBytes
	}
	rawBody, err := ReadBoundedBytes(ctx, body, maxBytes, sizeErr)
	if err != nil {
		return 0, err
	}
	if !utf8.Valid(rawBody) {
		if r.isPrism() {
			return 0, ErrInvalidUTF8
		}
		return 0, &evidence.LabProtocolError{Reason: "lab_generation_utf8"}
	}
	parsed, err := canonicaljson.ParseStrict(rawBody)
	if err != nil {
		if r.isPrism() {
			return 0, &evidence.ContractError{Field: "response", Reason: "invalid_json"}
		}
		return 0, &evidence.LabProtocolError{Reason: "lab_generation_json"}
	}
	ev, ok := asMap(parsed)
	if !ok {
		return 0, r.protoErr("invalid_ordinary_response", "lab_generation_json")
	}
	if err := r.checkFrameEnvelope(ev); err != nil {
		return 0, err
	}
	choices, ok := asSlice(ev["choices"])
	if !ok || len(choices) != 1 {
		return 0, r.protoErr("invalid_ordinary_response", "lab_generation_choices")
	}
	choice, ok := asMap(choices[0])
	if !ok {
		return 0, r.protoErr("invalid_ordinary_choice", "lab_generation_choices")
	}
	if !r.isPrism() {
		if idx, idxOK := asStrictInt64(choice["index"]); !idxOK || idx != 0 {
			return 0, &evidence.LabProtocolError{Reason: "lab_generation_choices"}
		}
	}
	msg, ok := asMap(choice["message"])
	if !ok {
		return 0, r.protoErr("invalid_ordinary_message", "lab_generation_delta")
	}
	if r.isPrism() {
		_, isStr := msg["content"].(string)
		hasTC := r.cfg.state.AllowToolCalls && msg["tool_calls"] != nil
		if !isStr && !(hasTC && msg["content"] == nil) {
			return 0, &ProtocolError{Reason: "invalid_ordinary_message"}
		}
	}
	now := r.cfg.clock()
	if err := r.acceptTimings(ev, true, now); err != nil {
		return 0, err
	}
	if err := r.acceptUsage(ev, now); err != nil {
		return 0, err
	}
	if err := r.acceptTextAndTools(msg, now, false); err != nil {
		return 0, err
	}
	if err := r.acceptFinishReason(choice["finish_reason"], now); err != nil {
		return 0, err
	}
	if r.isPrism() {
		if err := r.completePrism(now); err != nil {
			return 0, err
		}
		return now, nil
	}
	return r.finishLabOrNative(now)
}

func (r *chatStreamRunner) acceptSSEEvent(data string, ts int64) error {
	if r.seenDone {
		return r.protoErr("event_after_done", "lab_generation_done")
	}
	if data == "[DONE]" {
		r.seenDone = true
		return nil
	}
	parsed, err := canonicaljson.ParseStrict([]byte(data))
	if err != nil {
		return r.protoErr("invalid_sse_json", "lab_generation_json")
	}
	event, ok := asMap(parsed)
	if !ok {
		return r.protoErr("service_error_event", "lab_generation_json")
	}
	if err := r.checkFrameEnvelope(event); err != nil {
		return err
	}
	if err := r.acceptTimings(event, r.cfg.state.HasFinishReason || choicesHaveFinalFinish(event["choices"]), ts); err != nil {
		return err
	}
	if err := r.acceptUsage(event, ts); err != nil {
		return err
	}
	choices, ok := asSlice(event["choices"])
	if !ok || len(choices) > 1 {
		return r.protoErr("invalid_choices", "lab_generation_choices")
	}
	if len(choices) == 0 {
		return nil
	}
	choice, ok := asMap(choices[0])
	if !ok {
		return r.protoErr("invalid_choice", "lab_generation_choices")
	}
	if idx, idxOK := asStrictInt64(choice["index"]); !idxOK || idx != 0 {
		return r.protoErr("invalid_choice", "lab_generation_choices")
	}
	if rawDelta, hasDelta := choice["delta"]; hasDelta && rawDelta != nil {
		delta, dOK := asMap(rawDelta)
		if !dOK {
			return r.protoErr("invalid_delta", "lab_generation_delta")
		}
		if err := r.acceptTextAndTools(delta, ts, true); err != nil {
			return err
		}
	} else if hasDelta && rawDelta == nil && r.isPrism() {
		return &ProtocolError{Reason: "invalid_delta"}
	}
	if choice["finish_reason"] != nil {
		return r.acceptFinishReason(choice["finish_reason"], ts)
	}
	return nil
}

func (r *chatStreamRunner) checkFrameEnvelope(obj map[string]any) error {
	if r.isPrism() {
		if isTruthy(obj["error"]) {
			return &ProtocolError{Reason: "service_error_event"}
		}
		return nil
	}
	if obj["error"] != nil {
		return &evidence.LabProtocolError{Reason: "lab_generation_error_frame"}
	}
	if r.cfg.mode == chatModeLab {
		if obj["lab_request_id"] != r.cfg.requestID || obj["lab_server_instance_id"] != r.cfg.instanceID {
			return &evidence.LabProtocolError{Reason: "lab_generation_id"}
		}
	}
	return nil
}

func (r *chatStreamRunner) acceptTimings(event map[string]any, final bool, ts int64) error {
	if r.isPrism() {
		if r.cfg.captureArrivals {
			if raw, ok := event["timings"]; ok {
				return SafeEmit(r.cfg.emit, "engine_timings", timing.CaptureTimings(raw, final), ts)
			}
		}
		return nil
	}
	if r.cfg.mode == chatModeNative {
		if rawTimings, ok := asMap(event["timings"]); ok {
			r.capturedTimings = rawTimings
		} else if usage, ok := asMap(event["usage"]); ok {
			if extracted := ExtractOMLXTimings(usage); extracted != nil {
				r.capturedTimings = extracted
			}
		}
	}
	return nil
}

func (r *chatStreamRunner) acceptTextAndTools(container map[string]any, ts int64, streaming bool) error {
	if err := r.acceptText("content", container["content"], ts, streaming); err != nil {
		return err
	}
	if r.isPrism() {
		rawReasoning, err := r.selectPrismReasoning(container)
		if err != nil {
			return err
		}
		if err := r.acceptText("reasoning", rawReasoning, ts, streaming); err != nil {
			return err
		}
	} else {
		rawReasoning := container["reasoning"]
		if rawReasoning == nil && r.cfg.mode == chatModeNative {
			rawReasoning = container["reasoning_content"]
		}
		if err := r.acceptText("reasoning", rawReasoning, ts, streaming); err != nil {
			return err
		}
	}
	if r.cfg.state.AllowToolCalls && container["tool_calls"] != nil {
		if streaming && r.cfg.state.HasFinishReason {
			return r.protoErr("content_after_finish", "lab_generation_finish_reason")
		}
		if err := r.toolCalls.AcceptDelta(container["tool_calls"]); err != nil {
			return r.protoErr("invalid_delta", "lab_generation_delta")
		}
		if r.cfg.state.TFirstContentNS == nil {
			r.cfg.state.TFirstContentNS = int64Ptr(ts)
		}
	}
	return nil
}

func (r *chatStreamRunner) selectPrismReasoning(container map[string]any) (any, error) {
	rawRC := container["reasoning_content"]
	rawR := container["reasoning"]
	var rc string
	if rawRC != nil {
		s, ok := rawRC.(string)
		if !ok {
			return nil, r.protoErr("invalid_content_type", "lab_generation_delta")
		}
		rc = s
	}
	if rawR != nil {
		if _, ok := rawR.(string); !ok {
			return nil, r.protoErr("invalid_content_type", "lab_generation_delta")
		}
	}
	if rc != "" {
		return rc, nil
	}
	return rawR, nil
}

func (r *chatStreamRunner) acceptText(channel string, raw any, ts int64, streaming bool) error {
	if raw == nil {
		return nil
	}
	text, ok := raw.(string)
	if !ok {
		return r.protoErr("invalid_content_type", "lab_generation_delta")
	}
	if streaming && text != "" && r.cfg.state.HasFinishReason {
		return r.protoErr("content_after_finish", "lab_generation_finish_reason")
	}
	// Prism triggers TTFT/blocks on any non-empty string; Lab/Local require non-whitespace.
	triggersTTFT := text != "" && (r.isPrism() || strings.TrimSpace(text) != "")
	if triggersTTFT {
		if r.cfg.captureArrivals && r.cfg.state.BlockIntervals != nil {
			r.cfg.state.BlockIntervals.Record(ts)
		}
		if r.cfg.state.TFirstContentNS == nil {
			r.cfg.state.TFirstContentNS = int64Ptr(ts)
		}
		if channel == "content" && r.cfg.state.TFirstAnswerNS == nil {
			r.cfg.state.TFirstAnswerNS = int64Ptr(ts)
		}
	}
	stream := r.reasoningStream
	target := &r.cfg.state.Reasoning
	if channel == "content" {
		stream = r.contentStream
		target = &r.cfg.state.Content
	}
	if safe := stream.Feed(text, false); safe != "" {
		*target = append(*target, safe)
		return SafeEmit(r.cfg.emit, channel, map[string]any{"text": safe}, ts)
	}
	return nil
}

func (r *chatStreamRunner) acceptFinishReason(raw any, ts int64) error {
	reason, isStr := raw.(string)
	if !isStr || r.cfg.state.HasFinishReason {
		return r.protoErr("invalid_finish_reason", "lab_generation_finish_reason")
	}
	if !r.isPrism() && !AllowedFinishReason(reason, r.cfg.state.AllowToolCalls) {
		return &evidence.LabProtocolError{Reason: "lab_generation_finish_reason"}
	}
	r.cfg.state.FinishReason = reason
	r.cfg.state.HasFinishReason = true
	if err := SafeEmit(r.cfg.emit, "finish", map[string]any{"raw_finish_reason": reason}, ts); err != nil {
		return err
	}
	if r.isPrism() && !AllowedFinishReason(reason, r.cfg.state.AllowToolCalls) {
		return &ProtocolError{Reason: "unexpected_finish_reason"}
	}
	return nil
}

func (r *chatStreamRunner) acceptUsage(event map[string]any, ts int64) error {
	rawUsage, exists := event["usage"]
	if !exists || rawUsage == nil {
		return nil
	}
	usage, ok := asMap(rawUsage)
	if !ok {
		return r.protoErr("invalid_usage", "lab_generation_usage")
	}
	if r.isPrism() {
		nextComp := r.cfg.state.CompletionTokens
		if err := setOptUsageCounter(usage, "completion_tokens", &nextComp); err != nil {
			return err
		}
		nextPrompt := r.cfg.state.PromptTokens
		if err := setOptUsageCounter(usage, "prompt_tokens", &nextPrompt); err != nil {
			return err
		}
		r.cfg.state.CompletionTokens = nextComp
		r.cfg.state.PromptTokens = nextPrompt
		return SafeEmit(r.cfg.emit, "usage", UsagePayload(r.cfg.state.PromptTokens, r.cfg.state.CompletionTokens), ts)
	}
	for _, k := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if err := r.mergeLabCounter(usage, k); err != nil {
			return err
		}
	}
	for _, pair := range [][2]string{{"prompt_tokens_details", "cached_tokens"}, {"completion_tokens_details", "reasoning_tokens"}} {
		if sub := usage[pair[0]]; sub != nil {
			m, ok := asMap(sub)
			if !ok {
				return &evidence.LabProtocolError{Reason: "lab_generation_usage"}
			}
			if err := r.mergeLabCounter(m, pair[1]); err != nil {
				return err
			}
		}
	}
	p, hasP := r.labUsage["prompt_tokens"]
	c, hasC := r.labUsage["completion_tokens"]
	ca, hasCa := r.labUsage["cached_tokens"]
	re, hasRe := r.labUsage["reasoning_tokens"]
	tot, hasTot := r.labUsage["total_tokens"]
	if (hasCa && hasP && ca > p) || (hasRe && hasC && re > c) || (hasTot && hasP && hasC && tot != p+c) {
		return &evidence.LabProtocolError{Reason: "lab_generation_usage"}
	}
	if hasP {
		r.cfg.state.PromptTokens = int64Ptr(p)
	}
	if hasC {
		r.cfg.state.CompletionTokens = int64Ptr(c)
	}
	changed := !r.hasPrevUsage || !sameOptInt64(r.prevPrompt, r.cfg.state.PromptTokens) || !sameOptInt64(r.prevComp, r.cfg.state.CompletionTokens)
	if changed && (r.cfg.state.PromptTokens != nil || r.cfg.state.CompletionTokens != nil) {
		if err := SafeEmit(r.cfg.emit, "usage", UsagePayload(r.cfg.state.PromptTokens, r.cfg.state.CompletionTokens), ts); err != nil {
			return err
		}
		r.prevPrompt, r.prevComp, r.hasPrevUsage = r.cfg.state.PromptTokens, r.cfg.state.CompletionTokens, true
	}
	return nil
}

func setOptUsageCounter(usage map[string]any, key string, dst **int64) error {
	val, has := usage[key]
	if !has || val == nil {
		return nil
	}
	n, ok := asNonNegInt(val)
	if !ok {
		return &ProtocolError{Reason: "invalid_usage"}
	}
	*dst = int64Ptr(n)
	return nil
}

func (r *chatStreamRunner) mergeLabCounter(src map[string]any, key string) error {
	raw, exists := src[key]
	if !exists || raw == nil {
		return nil
	}
	v, ok := asNonNegInt(raw)
	if !ok {
		return &evidence.LabProtocolError{Reason: "lab_generation_usage"}
	}
	if prev, seen := r.labUsage[key]; seen && prev != v {
		return &evidence.LabProtocolError{Reason: "lab_generation_usage"}
	}
	r.labUsage[key] = v
	return nil
}

func (r *chatStreamRunner) completePrism(ts int64) error {
	if !r.cfg.state.HasFinishReason || !AllowedFinishReason(r.cfg.state.FinishReason, r.cfg.state.AllowToolCalls) {
		return &ProtocolError{Reason: "missing_or_unexpected_finish_reason"}
	}
	calls, err := r.toolCalls.CallsStrict()
	if err != nil {
		if r.cfg.state.FinishReason == "tool_calls" && len(r.toolCalls.Calls()) == 0 {
			return &ProtocolError{Reason: "empty_tool_calls"}
		}
		return &ProtocolError{Reason: "invalid_delta"}
	}
	if len(calls) > 0 {
		r.cfg.state.ToolCalls = calls
	}
	if r.cfg.state.FinishReason == "tool_calls" && len(r.cfg.state.ToolCalls) == 0 {
		return &ProtocolError{Reason: "empty_tool_calls"}
	}
	if err := r.flush(ts); err != nil {
		return err
	}
	r.cfg.state.Done = true
	return SafeEmit(r.cfg.emit, "protocol_end", map[string]any{}, ts)
}

func (r *chatStreamRunner) finishLabOrNative(now int64) (int64, error) {
	if !r.cfg.state.HasFinishReason {
		return 0, &evidence.LabProtocolError{Reason: "lab_generation_finish_reason"}
	}
	calls, err := r.toolCalls.CallsStrict()
	if err != nil {
		if r.cfg.state.FinishReason == "tool_calls" && len(r.toolCalls.Calls()) == 0 {
			return 0, &evidence.LabProtocolError{Reason: "empty_tool_calls"}
		}
		return 0, &evidence.LabProtocolError{Reason: "lab_generation_delta"}
	}
	if len(calls) > 0 {
		r.cfg.state.ToolCalls = calls
	}
	if r.cfg.state.FinishReason == "tool_calls" && len(r.cfg.state.ToolCalls) == 0 {
		return 0, &evidence.LabProtocolError{Reason: "empty_tool_calls"}
	}
	if err := r.flush(now); err != nil {
		return 0, err
	}
	if r.cfg.captureArrivals && r.cfg.timingDef != "" && r.capturedTimings != nil {
		captured := timing.CaptureTimings(r.capturedTimings, r.cfg.state.HasFinishReason, r.cfg.timingDef)
		if err := SafeEmit(r.cfg.emit, "engine_timings", captured, now); err != nil {
			return 0, err
		}
	}
	r.cfg.state.Done = true
	if err := SafeEmit(r.cfg.emit, "usage", UsagePayload(r.cfg.state.PromptTokens, r.cfg.state.CompletionTokens), now); err != nil {
		return 0, err
	}
	labUsage := make(map[string]any, 5)
	missing := make(map[string]any, 4)
	for _, k := range labUsageCounterKeys {
		if v, ok := r.labUsage[k]; ok {
			labUsage[k] = v
			missing[k] = nil
		} else {
			labUsage[k] = nil
			missing[k] = "not_reported"
		}
	}
	labUsage["usage_missing_reasons"] = missing
	if err := SafeEmit(r.cfg.emit, "lab_usage", labUsage, now); err != nil {
		return 0, err
	}
	if err := SafeEmit(r.cfg.emit, "protocol_end", map[string]any{}, now); err != nil {
		return 0, err
	}
	return now, nil
}

func classifyChatError(parentCtx, reqCtx context.Context, err error, prism bool) (string, error) {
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
	var lpe *evidence.LabProtocolError
	if errors.As(err, &lpe) {
		return lpe.Reason, nil
	}
	if prism {
		var ce *evidence.ContractError
		if errors.As(err, &ce) || errors.Is(err, ErrInvalidUTF8) {
			return "protocol_error", nil
		}
	} else if errors.Is(err, ErrInvalidUTF8) {
		return "lab_generation_utf8", nil
	}
	return "transport_error", nil
}

func choicesHaveFinalFinish(raw any) bool {
	choices, ok := asSlice(raw)
	if !ok {
		return false
	}
	for _, item := range choices {
		if c, ok := asMap(item); ok {
			if fr, _ := c["finish_reason"].(string); fr == "stop" || fr == "length" || fr == "tool_calls" {
				return true
			}
		}
	}
	return false
}

func isTruthy(v any) bool {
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

// ExtractOMLXTimings synthesizes a canonical timings dict from oMLX usage fields.
func ExtractOMLXTimings(usage map[string]any) map[string]any {
	if usage == nil {
		return nil
	}
	_, hasGenDur := usage["generation_duration"]
	_, hasGenTPS := usage["generation_tokens_per_second"]
	_, hasPromptTPS := usage["prompt_tokens_per_second"]
	if !hasGenDur && !hasGenTPS && !hasPromptTPS {
		return nil
	}
	promptTokens, pOK := asNonNegInt(usage["prompt_tokens"])
	completionTokens, cOK := asNonNegInt(usage["completion_tokens"])
	if !pOK || !cOK {
		return nil
	}
	var cached int64
	if details := usage["prompt_tokens_details"]; details != nil {
		m, ok := asMap(details)
		if !ok {
			return nil
		}
		if raw := m["cached_tokens"]; raw != nil {
			v, ok := asNonNegInt(raw)
			if !ok {
				return nil
			}
			cached = v
		}
	}
	optFloat := func(key string) (float64, bool, bool) {
		raw := usage[key]
		if raw == nil {
			return 0, false, true
		}
		f, ok := asStrictFloat64(raw)
		return f, true, ok && f >= 0
	}
	promptDur, _, pdOK := optFloat("prompt_eval_duration")
	genDur, _, gdOK := optFloat("generation_duration")
	promptTPS, hasPTPS, ptOK := optFloat("prompt_tokens_per_second")
	genTPS, hasGTPS, gtOK := optFloat("generation_tokens_per_second")
	if !pdOK || !gdOK || !ptOK || !gtOK {
		return nil
	}
	promptN := max(promptTokens-cached, 0)
	var pTPSAny, gTPSAny any
	if hasPTPS {
		pTPSAny = promptTPS
	}
	if hasGTPS {
		gTPSAny = genTPS
	}
	return map[string]any{
		"cache_n": cached, "prompt_n": promptN, "predicted_n": completionTokens,
		"prompt_ms": promptDur * 1000.0, "predicted_ms": genDur * 1000.0,
		"prompt_per_second": pTPSAny, "predicted_per_second": gTPSAny,
	}
}
