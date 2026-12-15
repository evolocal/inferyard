package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

type labGenerationSyncer struct {
	adapter         *LabAdapter
	emit            EmitFunc
	native          bool
	requestID       string
	instanceID      string
	state           *ResponseState
	genDec          *GenerationDecoder
	contentStream   *redaction.StreamRedactor
	reasoningStream *redaction.StreamRedactor
	wireStream      *redaction.StreamRedactor
	wireUTF8        IncrementalUTF8Decoder
	contentLen      int
	reasoningLen    int
	arrivalIndex    int
	prevPrompt      *int64
	prevComp        *int64
	hasPrevUsage    bool
}

func newLabGenerationSyncer(
	adapter *LabAdapter,
	emit EmitFunc,
	native bool,
	requestID, instanceID string,
	state *ResponseState,
	genDec *GenerationDecoder,
) *labGenerationSyncer {
	return &labGenerationSyncer{
		adapter:         adapter,
		emit:            emit,
		native:          native,
		requestID:       requestID,
		instanceID:      instanceID,
		state:           state,
		genDec:          genDec,
		contentStream:   adapter.redactor.Stream(),
		reasoningStream: adapter.redactor.Stream(),
		wireStream:      adapter.redactor.Stream(),
	}
}

func (s *labGenerationSyncer) sync(now int64, final bool) error {
	val := s.genDec.Snapshot()
	s.state.PromptTokens = optionalInt64Ptr(val["prompt_tokens"])
	s.state.CompletionTokens = optionalInt64Ptr(val["completion_tokens"])
	s.state.TFirstContentNS = optionalInt64Ptr(val["t_first_content_ns"])
	s.state.TFirstAnswerNS = optionalInt64Ptr(val["t_first_answer_ns"])
	for _, ch := range []struct {
		key    string
		stream *redaction.StreamRedactor
		length *int
		target *[]string
	}{
		{"content", s.contentStream, &s.contentLen, &s.state.Content},
		{"reasoning", s.reasoningStream, &s.reasoningLen, &s.state.Reasoning},
	} {
		full := stringVal(val[ch.key])
		delta := full[*ch.length:]
		*ch.length = len(full)
		if strings.TrimSpace(delta) != "" && s.adapter.captureArrivals {
			s.arrivalIndex++
			if err := SafeEmit(s.emit, "block_arrived", map[string]any{"index": s.arrivalIndex, "channel": ch.key}, now); err != nil {
				return err
			}
		}
		if safe := ch.stream.Feed(delta, final); safe != "" {
			*ch.target = append(*ch.target, safe)
			if err := SafeEmit(s.emit, ch.key, map[string]any{"text": safe}, now); err != nil {
				return err
			}
		}
		s.state.Redacted = s.state.Redacted || ch.stream.Changed()
	}
	if !s.state.HasFinishReason && val["finish_reason"] != nil {
		s.state.FinishReason = stringVal(val["finish_reason"])
		s.state.HasFinishReason = true
		if err := SafeEmit(s.emit, "finish", map[string]any{"raw_finish_reason": s.state.FinishReason}, now); err != nil {
			return err
		}
	}
	if calls := s.genDec.ToolCalls(); len(calls) > 0 {
		s.state.ToolCalls = calls
	}
	changed := !s.hasPrevUsage || !sameOptInt64(s.prevPrompt, s.state.PromptTokens) || !sameOptInt64(s.prevComp, s.state.CompletionTokens)
	if changed && (s.state.PromptTokens != nil || s.state.CompletionTokens != nil) {
		if err := SafeEmit(s.emit, "usage", UsagePayload(s.state.PromptTokens, s.state.CompletionTokens), now); err != nil {
			return err
		}
		s.prevPrompt, s.prevComp, s.hasPrevUsage = s.state.PromptTokens, s.state.CompletionTokens, true
	}
	return nil
}

func (s *labGenerationSyncer) emitWire(raw []byte, now int64, final bool) error {
	decoded, err := s.wireUTF8.Decode(raw, final)
	if err != nil {
		return err
	}
	if text := s.wireStream.Feed(decoded, final); text != "" {
		kind, payload := "lab_wire", map[string]any{
			"request_id":         s.requestID,
			"server_instance_id": s.instanceID,
			"text":               text,
		}
		if s.native {
			kind = "native_wire"
			payload = map[string]any{"client_request_id": s.requestID, "text": text}
		}
		if err := SafeEmit(s.emit, kind, payload, now); err != nil {
			return err
		}
	}
	s.state.Redacted = s.state.Redacted || s.wireStream.Changed()
	return nil
}

// Generate sends one lab or native /v1/chat/completions request and returns the terminal summary.
func (a *LabAdapter) Generate(
	ctx context.Context,
	body map[string]any,
	timeout time.Duration,
	emit EmitFunc,
	beforeSend BeforeSendFunc,
) (map[string]any, error) {
	a.lastState = nil
	native := a.observationMode == "native"
	if a.binding == nil && !native {
		return nil, &evidence.PreflightError{Code: "lab_identity_not_bound"}
	}
	if !native {
		if _, hasRID := body["lab_request_id"]; !hasRID {
			var err error
			body, err = a.PrepareRequest(body)
			if err != nil {
				return nil, err
			}
		}
	}
	requestID := stringVal(body["lab_request_id"])
	if native {
		if a.nextRequestID != "" {
			requestID = a.nextRequestID
		} else {
			requestID = newUUID4Hex()
		}
	}
	a.nextRequestID = ""
	instanceID := strings.Repeat("0", 32)
	if !native {
		instanceID = stringVal(a.binding["server_instance_id"])
		if body["lab_server_instance_id"] != instanceID {
			return nil, &evidence.PreflightError{Code: "lab_instance_mismatch"}
		}
	}
	sendNS := a.clock()
	stream, _ := body["stream"].(bool)
	var genDec *GenerationDecoder
	var openAIDec *OpenAIGenerationDecoder
	var err error
	if native {
		openAIDec, err = NewOpenAIGenerationDecoder(requestID, instanceID, stream, sendNS)
		if err != nil {
			return nil, err
		}
		genDec = openAIDec.GenerationDecoder
	} else {
		genDec, err = NewGenerationDecoder(requestID, instanceID, stream, sendNS)
		if err != nil {
			return nil, err
		}
	}
	allowTools := BodyHasTools(body)
	genDec.SetAllowTools(allowTools)
	if beforeSend != nil && !beforeSend(sendNS) {
		return nil, nil
	}
	state := &ResponseState{TSendNS: sendNS, RequestID: requestID, AllowToolCalls: allowTools}
	a.lastState = state
	a.pendingRequest = requestID
	if native {
		a.nativeUncertain = true
	}
	syncer := newLabGenerationSyncer(a, emit, native, requestID, instanceID, state, genDec)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	terminalNS, runErr := a.streamLabCompletion(reqCtx, body, emit, native, requestID, sendNS, state, syncer, openAIDec)
	if runErr == nil {
		return state.Terminal(terminalNS, "", ""), nil
	}
	errCategory, fatalErr := classifyLabError(ctx, reqCtx, runErr)
	if fatalErr != nil {
		_ = syncer.sync(a.clock(), true)
		_, _ = a.Cancel(context.Background(), requestID)
		return nil, fatalErr
	}
	if err := syncer.sync(a.clock(), true); err != nil {
		_, _ = a.Cancel(context.Background(), requestID)
		return nil, err
	}
	if _, cErr := a.Cancel(context.Background(), requestID); cErr != nil {
		var pf *evidence.PreflightError
		if errors.As(cErr, &pf) {
			errCategory += "_cancel_unconfirmed"
		}
	}
	return state.Terminal(a.clock(), errCategory, ""), nil
}

func (a *LabAdapter) streamLabCompletion(
	reqCtx context.Context,
	body map[string]any,
	emit EmitFunc,
	native bool,
	requestID string,
	sendNS int64,
	state *ResponseState,
	syncer *labGenerationSyncer,
	openAIDec *OpenAIGenerationDecoder,
) (int64, error) {
	if a.captureArrivals {
		stream, _ := body["stream"].(bool)
		if err := SafeEmit(emit, "arrival_capture", map[string]any{"streaming": stream, "source": "decoded_delta"}, sendNS); err != nil {
			return 0, err
		}
	}
	encoded, err := canonicaljson.Marshal(body, canonicaljson.Options{})
	if err != nil {
		return 0, err
	}
	req, err := a.client.NewRequest(reqCtx, http.MethodPost, "/v1/chat/completions", encoded, a.Headers(requestID))
	if err != nil {
		return 0, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := SafeEmit(emit, "http_response", map[string]any{"status_code": resp.StatusCode}, a.clock()); err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, &evidence.LabProtocolError{Reason: "http_error"}
	}
	wireBytes := 0
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			now := a.clock()
			wireBytes += n
			if wireBytes > MaxGenerationWireBytes {
				return 0, &evidence.LabProtocolError{Reason: LabGenSizeReason}
			}
			if err := syncer.emitWire(buf[:n], now, false); err != nil {
				return 0, err
			}
			feedErr := syncer.genDec.Feed(buf[:n], now)
			syncErr := syncer.sync(now, false)
			if feedErr != nil {
				return 0, feedErr
			}
			if syncErr != nil {
				return 0, syncErr
			}
			if reqCtx.Err() != nil {
				return 0, reqCtx.Err()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if reqCtx.Err() != nil {
				return 0, reqCtx.Err()
			}
			return 0, readErr
		}
	}
	now := a.clock()
	val, finErr := syncer.genDec.Finish(now)
	syncErr := syncer.sync(now, false)
	if finErr != nil {
		return 0, finErr
	}
	if syncErr != nil {
		return 0, syncErr
	}
	if err := syncer.emitWire(nil, now, true); err != nil {
		return 0, err
	}
	if err := syncer.sync(now, true); err != nil {
		return 0, err
	}
	if a.captureArrivals && a.timingDefinition != "" && openAIDec != nil && openAIDec.Timings != nil {
		captured := timing.CaptureTimings(openAIDec.Timings, state.HasFinishReason, a.timingDefinition)
		if err := SafeEmit(emit, "engine_timings", captured, now); err != nil {
			return 0, err
		}
	}
	if reqCtx.Err() != nil {
		return 0, reqCtx.Err()
	}
	if state.FinishReason == "tool_calls" && len(state.ToolCalls) == 0 {
		return 0, &evidence.LabProtocolError{Reason: "empty_tool_calls"}
	}
	state.Done = true
	if native {
		a.nativeUncertain = false
		a.pendingRequest = ""
	}
	if err := SafeEmit(emit, "usage", UsagePayload(state.PromptTokens, state.CompletionTokens), now); err != nil {
		return 0, err
	}
	labUsage := make(map[string]any, len(labUsageEmitKeys))
	for _, k := range labUsageEmitKeys {
		labUsage[k] = val[k]
	}
	if err := SafeEmit(emit, "lab_usage", labUsage, now); err != nil {
		return 0, err
	}
	if err := SafeEmit(emit, "protocol_end", map[string]any{}, now); err != nil {
		return 0, err
	}
	return now, nil
}

func classifyLabError(parentCtx, reqCtx context.Context, err error) (string, error) {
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
	var lpe *evidence.LabProtocolError
	if errors.As(err, &lpe) {
		return lpe.Reason, nil
	}
	if errors.Is(err, ErrInvalidUTF8) {
		return LabGenUTF8Reason, nil
	}
	return "transport_error", nil
}
