package adapters

import (
	"strings"

	"inferyard/internal/evidence"
)

func (d *GenerationDecoder) acceptChunkChoice(choice map[string]any, observedNS int64) error {
	if idx, ok := asStrictInt64(choice["index"]); !ok || idx != 0 {
		return &evidence.LabProtocolError{Reason: LabGenChoicesReason}
	}
	if rawDelta := choice["delta"]; rawDelta != nil {
		delta, ok := asMap(rawDelta)
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
		}
		if d.normalizeDeltaFn != nil {
			delta = d.normalizeDeltaFn(delta)
		}
		if err := d.acceptText(delta["content"], observedNS, true); err != nil {
			return err
		}
		if err := d.acceptText(delta["reasoning"], observedNS, false); err != nil {
			return err
		}
		if d.allowTools && delta["tool_calls"] != nil {
			if d.finishReason != "" {
				return &evidence.LabProtocolError{Reason: LabGenFinishReason}
			}
			if err := d.toolCalls.AcceptDelta(delta["tool_calls"]); err != nil {
				return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
			}
			if d.tFirstContentNS == nil {
				d.tFirstContentNS = int64Ptr(observedNS)
			}
		}
	}
	if rawFinish := choice["finish_reason"]; rawFinish != nil {
		fr, _ := rawFinish.(string)
		if !AllowedFinishReason(fr, d.allowTools) || d.finishReason != "" {
			return &evidence.LabProtocolError{Reason: LabGenFinishReason}
		}
		d.finishReason = fr
	}
	return nil
}

func (d *GenerationDecoder) acceptText(val any, observedNS int64, isContent bool) error {
	if val == nil {
		return nil
	}
	s, ok := val.(string)
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
	}
	if s != "" && d.finishReason != "" {
		return &evidence.LabProtocolError{Reason: LabGenFinishReason}
	}
	if isContent {
		d.content.WriteString(s)
	} else {
		d.reasoning.WriteString(s)
	}
	// Lab/Local parity (lab_generation.py:184-188): first NON-WHITESPACE text triggers TTFT.
	if strings.TrimSpace(s) != "" {
		if d.tFirstContentNS == nil {
			d.tFirstContentNS = int64Ptr(observedNS)
		}
		if isContent && d.tFirstAnswerNS == nil {
			d.tFirstAnswerNS = int64Ptr(observedNS)
		}
	}
	return nil
}

func (d *GenerationDecoder) acceptMessage(msg map[string]any, observedNS int64) error {
	if d.normalizeMessageFn != nil {
		msg = d.normalizeMessageFn(msg)
	}
	var content, reasoning string
	if raw := msg["content"]; raw != nil {
		s, ok := raw.(string)
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
		}
		content = s
	}
	if raw := msg["reasoning"]; raw != nil {
		s, ok := raw.(string)
		if !ok {
			return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
		}
		reasoning = s
	}
	d.content.WriteString(content)
	d.reasoning.WriteString(reasoning)
	if d.allowTools && msg["tool_calls"] != nil {
		if err := d.toolCalls.AcceptMessage(msg["tool_calls"]); err != nil {
			return &evidence.LabProtocolError{Reason: LabGenDeltaReason}
		}
		if d.tFirstContentNS == nil {
			d.tFirstContentNS = int64Ptr(observedNS)
		}
	}
	if strings.TrimSpace(content) != "" || strings.TrimSpace(reasoning) != "" {
		d.tFirstContentNS = int64Ptr(observedNS)
	}
	if strings.TrimSpace(content) != "" {
		d.tFirstAnswerNS = int64Ptr(observedNS)
	}
	return nil
}

func (d *GenerationDecoder) mergeUsage(usage map[string]any) error {
	for _, k := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if err := d.mergeCounter(usage, k); err != nil {
			return err
		}
	}
	for _, pair := range [][2]string{
		{"prompt_tokens_details", "cached_tokens"},
		{"completion_tokens_details", "reasoning_tokens"},
	} {
		if sub := usage[pair[0]]; sub != nil {
			m, ok := asMap(sub)
			if !ok {
				return &evidence.LabProtocolError{Reason: LabGenUsageReason}
			}
			if err := d.mergeCounter(m, pair[1]); err != nil {
				return err
			}
		}
	}
	p, hasP := d.usage["prompt_tokens"]
	c, hasC := d.usage["completion_tokens"]
	ca, hasCa := d.usage["cached_tokens"]
	r, hasR := d.usage["reasoning_tokens"]
	tot, hasTot := d.usage["total_tokens"]
	if (hasCa && hasP && ca > p) || (hasR && hasC && r > c) || (hasTot && hasP && hasC && tot != p+c) {
		return &evidence.LabProtocolError{Reason: LabGenUsageReason}
	}
	return nil
}

func (d *GenerationDecoder) mergeCounter(src map[string]any, key string) error {
	raw, exists := src[key]
	if !exists || raw == nil {
		return nil
	}
	v, ok := asNonNegInt(raw)
	if !ok {
		return &evidence.LabProtocolError{Reason: LabGenUsageReason}
	}
	if prev, seen := d.usage[key]; seen && prev != v {
		return &evidence.LabProtocolError{Reason: LabGenUsageReason}
	}
	d.usage[key] = v
	return nil
}

// Snapshot returns the current accumulated generation state without finalizing the decoder.
func (d *GenerationDecoder) Snapshot() map[string]any {
	missing := make(map[string]any, len(labUsageCounterKeys))
	out := map[string]any{
		"request_id":         d.requestID,
		"server_instance_id": d.instanceID,
		"content":            d.content.String(),
		"reasoning":          d.reasoning.String(),
		"protocol_complete":  d.complete,
		"t_send_ns":          d.tSendNS,
		"t_first_content_ns": optInt64(d.tFirstContentNS),
		"t_first_answer_ns":  optInt64(d.tFirstAnswerNS),
		"t_terminal_ns":      optInt64(d.tTerminalNS),
	}
	if d.finishReason != "" {
		out["finish_reason"] = d.finishReason
	} else {
		out["finish_reason"] = nil
	}
	for _, k := range labUsageCounterKeys {
		if v, ok := d.usage[k]; ok {
			out[k] = v
			missing[k] = nil
		} else {
			out[k] = nil
			missing[k] = LabUsageNotReported
		}
	}
	out["usage_missing_reasons"] = missing
	return out
}
