package adapters

import (
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// Lab generation wire error reason codes matching adapters/lab_generation.py.
const (
	LabGenStateReason      = "lab_generation_state"
	LabGenTimeReason       = "lab_generation_time"
	LabGenSizeReason       = "lab_generation_size"
	LabGenUTF8Reason       = "lab_generation_utf8"
	LabGenFrameReason      = "lab_generation_frame"
	LabGenJSONReason       = "lab_generation_json"
	LabGenErrorFrameReason = "lab_generation_error_frame"
	LabGenIDReason         = "lab_generation_id"
	LabGenChoicesReason    = "lab_generation_choices"
	LabGenDeltaReason      = "lab_generation_delta"
	LabGenFinishReason     = "lab_generation_finish_reason"
	LabGenDoneReason       = "lab_generation_done"
	LabGenTruncatedReason  = "lab_generation_truncated"
	LabGenUsageReason      = "lab_generation_usage"
	LabUsageNotReported    = "not_reported"
)

var labUsageCounterKeys = []string{
	"prompt_tokens",
	"completion_tokens",
	"cached_tokens",
	"reasoning_tokens",
}

// GenerationDecoder strictly decodes lab-patched OpenAI-style generation wire bytes
// matching cli/src/inferyard/adapters/lab_generation.py:GenerationDecoder.
type GenerationDecoder struct {
	requestID          string
	instanceID         string
	streaming          bool
	tSendNS            int64
	lastNS             int64
	finished           bool
	complete           bool
	seenDone           bool
	rawTotal           int
	frameBytes         int
	buffer             []byte
	utf8Dec            IncrementalUTF8Decoder
	pending            string
	frameData          []string
	finishReason       string
	content            strings.Builder
	reasoning          strings.Builder
	allowTools         bool
	toolCalls          ToolCallAccumulator
	usage              map[string]int64
	tFirstContentNS    *int64
	tFirstAnswerNS     *int64
	tTerminalNS        *int64
	checkIDsFn         func(payload map[string]any) error
	normalizeDeltaFn   func(delta map[string]any) map[string]any
	normalizeMessageFn func(msg map[string]any) map[string]any
}

// NewGenerationDecoder creates a strict lab generation wire decoder.
func NewGenerationDecoder(requestID, instanceID string, streaming bool, tSendNS int64) (*GenerationDecoder, error) {
	if !isHex(requestID, 32) || !isHex(instanceID, 32) {
		return nil, &evidence.LabProtocolError{Reason: LabGenIDReason}
	}
	if tSendNS < 0 {
		return nil, &evidence.LabProtocolError{Reason: LabGenTimeReason}
	}
	d := &GenerationDecoder{
		requestID:  requestID,
		instanceID: instanceID,
		streaming:  streaming,
		tSendNS:    tSendNS,
		lastNS:     tSendNS,
		usage:      make(map[string]int64, 5),
	}
	d.checkIDsFn = d.defaultCheckIDs
	return d, nil
}

// SetAllowTools enables OpenAI tool_calls decoding and finish_reason="tool_calls".
func (d *GenerationDecoder) SetAllowTools(allow bool) {
	d.allowTools = allow
}

// ToolCalls returns the assembled OpenAI tool calls, if any.
func (d *GenerationDecoder) ToolCalls() []ToolCall {
	return d.toolCalls.Calls()
}

func (d *GenerationDecoder) defaultCheckIDs(payload map[string]any) error {
	if payload["lab_request_id"] != d.requestID || payload["lab_server_instance_id"] != d.instanceID {
		return &evidence.LabProtocolError{Reason: LabGenIDReason}
	}
	return nil
}

func (d *GenerationDecoder) checkTime(observedNS int64) error {
	if observedNS < 0 || observedNS < d.lastNS {
		return &evidence.LabProtocolError{Reason: LabGenTimeReason}
	}
	d.lastNS = observedNS
	return nil
}

// Feed ingests raw response wire bytes observed at monotonic timestamp observedNS.
func (d *GenerationDecoder) Feed(raw []byte, observedNS int64) error {
	if d.finished {
		return &evidence.LabProtocolError{Reason: LabGenStateReason}
	}
	if err := d.checkTime(observedNS); err != nil {
		return err
	}
	d.rawTotal += len(raw)
	if d.rawTotal > MaxGenerationWireBytes {
		return &evidence.LabProtocolError{Reason: LabGenSizeReason}
	}
	if !d.streaming {
		d.buffer = append(d.buffer, raw...)
		return nil
	}
	decoded, err := d.utf8Dec.Decode(raw, false)
	if err != nil {
		return &evidence.LabProtocolError{Reason: LabGenUTF8Reason}
	}
	d.pending += decoded
	for {
		idx := strings.IndexByte(d.pending, '\n')
		if idx < 0 {
			break
		}
		line := d.pending[:idx]
		d.pending = d.pending[idx+1:]
		d.frameBytes += len(line) + 1
		if d.frameBytes > MaxSSEFrameBytes {
			return &evidence.LabProtocolError{Reason: LabGenSizeReason}
		}
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if err := d.dispatchFrame(observedNS); err != nil {
				return err
			}
		} else if strings.HasPrefix(line, ":") {
			continue
		} else if strings.HasPrefix(line, "data:") {
			d.frameData = append(d.frameData, strings.TrimPrefix(line[5:], " "))
		} else {
			return &evidence.LabProtocolError{Reason: LabGenFrameReason}
		}
	}
	if d.frameBytes+len(d.pending)+d.utf8Dec.PendingLen() > MaxSSEFrameBytes {
		return &evidence.LabProtocolError{Reason: LabGenSizeReason}
	}
	return nil
}

// Finish completes decoding at observedNS and returns the final decoded generation map.
func (d *GenerationDecoder) Finish(observedNS int64) (map[string]any, error) {
	if d.finished {
		return nil, &evidence.LabProtocolError{Reason: LabGenStateReason}
	}
	if err := d.checkTime(observedNS); err != nil {
		return nil, err
	}
	d.finished = true
	if d.streaming {
		tail, err := d.utf8Dec.Decode(nil, true)
		if err != nil {
			return nil, &evidence.LabProtocolError{Reason: LabGenUTF8Reason}
		}
		d.pending += tail
		if d.pending != "" || len(d.frameData) > 0 {
			return nil, &evidence.LabProtocolError{Reason: LabGenTruncatedReason}
		}
		if !d.seenDone {
			return nil, &evidence.LabProtocolError{Reason: LabGenDoneReason}
		}
		if d.finishReason == "" {
			return nil, &evidence.LabProtocolError{Reason: LabGenFinishReason}
		}
	} else {
		if err := d.finishNonStreaming(observedNS); err != nil {
			return nil, err
		}
	}
	d.complete = true
	return d.Snapshot(), nil
}

func (d *GenerationDecoder) finishNonStreaming(observedNS int64) error {
	if len(d.buffer) > MaxGenerationWireBytes || !utf8.Valid(d.buffer) {
		return &evidence.LabProtocolError{Reason: LabGenUTF8Reason}
	}
	parsed, err := canonicaljson.ParseStrict(d.buffer)
	if err != nil {
		return &evidence.LabProtocolError{Reason: LabGenJSONReason}
	}
	payload, ok := asMap(parsed)
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenJSONReason}
	}
	if payload["error"] != nil {
		return &evidence.LabProtocolError{Reason: LabGenErrorFrameReason}
	}
	if err := d.checkIDsFn(payload); err != nil {
		return err
	}
	choices, ok := asSlice(payload["choices"])
	if !ok || len(choices) != 1 {
		return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
	}
	choice, ok := asMap(choices[0])
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
	}
	if idx, idxOK := asStrictInt64(choice["index"]); !idxOK || idx != 0 {
		return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
	}
	msg, ok := asMap(choice["message"])
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
	}
	if err := d.acceptMessage(msg, observedNS); err != nil {
		return err
	}
	fr, _ := choice["finish_reason"].(string)
	if !AllowedFinishReason(fr, d.allowTools) {
		return &evidence.LabProtocolError{Reason: LabGenFinishReason}
	}
	d.finishReason = fr
	if rawUsage := payload["usage"]; rawUsage != nil {
		usage, ok := asMap(rawUsage)
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenUsageReason}
		}
		if err := d.mergeUsage(usage); err != nil {
			return err
		}
	}
	d.tTerminalNS = int64Ptr(observedNS)
	return nil
}

func (d *GenerationDecoder) dispatchFrame(observedNS int64) error {
	lines := d.frameData
	d.frameData = nil
	d.frameBytes = 0
	if len(lines) == 0 {
		return nil
	}
	payload := strings.Join(lines, "\n")
	if d.seenDone {
		return &evidence.LabProtocolError{Reason: LabGenDoneReason}
	}
	if payload == "[DONE]" {
		d.seenDone = true
		d.tTerminalNS = int64Ptr(observedNS)
		return nil
	}
	parsed, err := canonicaljson.ParseStrict([]byte(payload))
	if err != nil {
		return &evidence.LabProtocolError{Reason: LabGenJSONReason}
	}
	chunk, ok := asMap(parsed)
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenJSONReason}
	}
	if chunk["error"] != nil {
		return &evidence.LabProtocolError{Reason: LabGenErrorFrameReason}
	}
	if err := d.checkIDsFn(chunk); err != nil {
		return err
	}
	choices, ok := asSlice(chunk["choices"])
	if !ok || len(choices) > 1 {
		return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
	}
	if len(choices) == 1 {
		choice, ok := asMap(choices[0])
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
		}
		if err := d.acceptChunkChoice(choice, observedNS); err != nil {
			return err
		}
	}
	if rawUsage := chunk["usage"]; rawUsage != nil {
		usage, ok := asMap(rawUsage)
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenUsageReason}
		}
		if err := d.mergeUsage(usage); err != nil {
			return err
		}
	}
	return nil
}
