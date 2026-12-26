package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sort"
	"strings"
)

type bridgeToolSlot struct {
	idx         int
	outputIndex int
	itemID      string
	callID      string
	name        string
	arguments   strings.Builder
	added       bool
	closed      bool
}

type responsesSSEBridge struct {
	w          http.ResponseWriter
	flusher    http.Flusher
	respID     string
	model      string
	createdAt  int64
	seq        int
	nextOutIdx int
	writeErr   error

	reasoningOpen   bool
	reasoningClosed bool
	reasoningOutIdx int
	reasoningItemID string
	reasoningText   strings.Builder

	messageOpen   bool
	messageClosed bool
	messageOutIdx int
	messageItemID string
	messageText   strings.Builder

	toolSlots    map[int]*bridgeToolSlot
	outputs      map[int]map[string]any
	finishReason string
	sawDone      bool
	upstreamErr  map[string]any
}

func newResponsesSSEBridge(w http.ResponseWriter, respID, model string, createdAt int64) *responsesSSEBridge {
	flusher, _ := w.(http.Flusher)
	return &responsesSSEBridge{
		w:         w,
		flusher:   flusher,
		respID:    respID,
		model:     model,
		createdAt: createdAt,
		toolSlots: make(map[int]*bridgeToolSlot),
		outputs:   make(map[int]map[string]any),
	}
}

func (b *responsesSSEBridge) emit(eventType string, payload map[string]any) {
	if b.writeErr != nil {
		return
	}
	payload["type"] = eventType
	payload["sequence_number"] = b.seq
	b.seq++
	raw, err := json.Marshal(payload)
	if err != nil {
		b.writeErr = err
		return
	}
	if _, err := fmt.Fprintf(b.w, "event: %s\ndata: %s\n\n", eventType, raw); err != nil {
		b.writeErr = err
		return
	}
	if b.flusher != nil {
		b.flusher.Flush()
	}
}

func (b *responsesSSEBridge) start() {
	inProgress := map[string]any{
		"id":         b.respID,
		"object":     "response",
		"created_at": b.createdAt,
		"status":     "in_progress",
		"model":      b.model,
		"output":     []any{},
	}
	b.emit("response.created", map[string]any{"response": inProgress})
	b.emit("response.in_progress", map[string]any{"response": inProgress})
}

func normalizeBridgeError(raw any) map[string]any {
	if v, ok := raw.(map[string]any); ok {
		out := maps.Clone(v)
		if _, has := out["message"]; !has || out["message"] == nil || out["message"] == "" {
			out["message"] = "upstream error"
		}
		if typ, _ := out["type"].(string); typ == "" {
			out["type"] = "server_error"
		}
		if _, has := out["code"]; !has || out["code"] == nil || out["code"] == "" {
			out["code"] = out["type"]
		}
		return out
	}
	msg := strings.TrimSpace(fmt.Sprint(raw))
	if msg == "" {
		msg = "upstream error"
	}
	return map[string]any{"code": "server_error", "type": "server_error", "message": msg}
}

func (b *responsesSSEBridge) handleChatSSEData(data string) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || b.upstreamErr != nil {
		return
	}
	if trimmed == "[DONE]" {
		b.sawDone = true
		return
	}
	obj, ok := decodeJSONMap([]byte(trimmed))
	if !ok {
		b.upstreamErr = map[string]any{
			"code":    "invalid_upstream_response",
			"type":    "server_error",
			"message": "upstream SSE chunk is not valid JSON",
		}
		return
	}
	if rawErr, exists := obj["error"]; exists && rawErr != nil {
		b.upstreamErr = normalizeBridgeError(rawErr)
		return
	}
	choices, ok := obj["choices"].([]any)
	if !ok || len(choices) == 0 {
		return
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return
	}
	if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
		b.finishReason = fr
	}
	delta, ok := choice["delta"].(map[string]any)
	if !ok {
		return
	}

	reasoning, _ := delta["reasoning_content"].(string)
	if reasoning == "" {
		reasoning, _ = delta["reasoning"].(string)
	}
	if reasoning != "" {
		b.onReasoningDelta(reasoning)
	}
	if c, ok := delta["content"].(string); ok && c != "" {
		b.onContentDelta(c)
	}
	if tcs, ok := delta["tool_calls"].([]any); ok && len(tcs) > 0 {
		b.onToolCallDeltas(tcs)
	}
}

func (b *responsesSSEBridge) onReasoningDelta(delta string) {
	if !b.reasoningOpen {
		b.reasoningOpen = true
		b.reasoningOutIdx = b.nextOutIdx
		b.nextOutIdx++
		b.reasoningItemID = newPrefixedID("rs_")
		b.emit("response.output_item.added", map[string]any{
			"output_index": b.reasoningOutIdx,
			"item": map[string]any{
				"id":      b.reasoningItemID,
				"type":    "reasoning",
				"summary": []any{},
			},
		})
	}
	b.reasoningText.WriteString(delta)
	b.emit("response.reasoning_summary_text.delta", map[string]any{
		"item_id":       b.reasoningItemID,
		"output_index":  b.reasoningOutIdx,
		"summary_index": 0,
		"delta":         delta,
	})
}

func (b *responsesSSEBridge) closeReasoning() {
	if !b.reasoningOpen || b.reasoningClosed {
		return
	}
	b.reasoningClosed = true
	text := b.reasoningText.String()
	b.emit("response.reasoning_summary_text.done", map[string]any{
		"item_id":       b.reasoningItemID,
		"output_index":  b.reasoningOutIdx,
		"summary_index": 0,
		"text":          text,
	})
	item := map[string]any{
		"id":     b.reasoningItemID,
		"type":   "reasoning",
		"status": "completed",
		"summary": []any{
			map[string]any{"type": "summary_text", "text": text},
		},
	}
	b.outputs[b.reasoningOutIdx] = item
	b.emit("response.output_item.done", map[string]any{
		"output_index": b.reasoningOutIdx,
		"item":         item,
	})
}

func (b *responsesSSEBridge) onContentDelta(delta string) {
	b.closeReasoning()
	if !b.messageOpen {
		b.messageOpen = true
		b.messageOutIdx = b.nextOutIdx
		b.nextOutIdx++
		b.messageItemID = newPrefixedID("msg_")
		b.emit("response.output_item.added", map[string]any{
			"output_index": b.messageOutIdx,
			"item": map[string]any{
				"id":      b.messageItemID,
				"type":    "message",
				"status":  "in_progress",
				"role":    "assistant",
				"content": []any{},
			},
		})
		b.emit("response.content_part.added", map[string]any{
			"item_id":       b.messageItemID,
			"output_index":  b.messageOutIdx,
			"content_index": 0,
			"part": map[string]any{
				"type":        "output_text",
				"text":        "",
				"annotations": []any{},
			},
		})
	}
	b.messageText.WriteString(delta)
	b.emit("response.output_text.delta", map[string]any{
		"item_id":       b.messageItemID,
		"output_index":  b.messageOutIdx,
		"content_index": 0,
		"delta":         delta,
	})
}

func (b *responsesSSEBridge) closeMessage() {
	if !b.messageOpen || b.messageClosed {
		return
	}
	b.messageClosed = true
	text := b.messageText.String()
	b.emit("response.output_text.done", map[string]any{
		"item_id":       b.messageItemID,
		"output_index":  b.messageOutIdx,
		"content_index": 0,
		"text":          text,
	})
	part := map[string]any{
		"type":        "output_text",
		"text":        text,
		"annotations": []any{},
	}
	b.emit("response.content_part.done", map[string]any{
		"item_id":       b.messageItemID,
		"output_index":  b.messageOutIdx,
		"content_index": 0,
		"part":          part,
	})
	item := map[string]any{
		"id":      b.messageItemID,
		"type":    "message",
		"status":  "completed",
		"role":    "assistant",
		"content": []any{part},
	}
	b.outputs[b.messageOutIdx] = item
	b.emit("response.output_item.done", map[string]any{
		"output_index": b.messageOutIdx,
		"item":         item,
	})
}

func (b *responsesSSEBridge) onToolCallDeltas(items []any) {
	b.closeReasoning()
	b.closeMessage()
	for pos, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		idx := pos
		if n, nOK := asNonNegInt(m["index"]); nOK {
			idx = int(n)
		}
		slot := b.toolSlots[idx]
		if slot == nil {
			slot = &bridgeToolSlot{
				idx:         idx,
				outputIndex: b.nextOutIdx,
				itemID:      newPrefixedID("fc_"),
			}
			b.nextOutIdx++
			b.toolSlots[idx] = slot
		}
		if id, ok := m["id"].(string); ok && id != "" {
			slot.callID = id
		}
		var argsDelta string
		if fn, ok := m["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok && name != "" {
				slot.name += name
			}
			if args, ok := fn["arguments"].(string); ok && args != "" {
				argsDelta = args
			}
		}
		if !slot.added && (slot.name != "" || argsDelta != "") {
			b.emitToolSlotAdded(slot)
		}
		if argsDelta != "" {
			slot.arguments.WriteString(argsDelta)
			b.emit("response.function_call_arguments.delta", map[string]any{
				"item_id":      slot.itemID,
				"output_index": slot.outputIndex,
				"delta":        argsDelta,
			})
		}
	}
}

func (b *responsesSSEBridge) emitToolSlotAdded(slot *bridgeToolSlot) {
	slot.added = true
	if slot.callID == "" {
		slot.callID = fmt.Sprintf("call_%s_%d", b.respID[max(len(b.respID)-6, 0):], slot.idx)
	}
	b.emit("response.output_item.added", map[string]any{
		"output_index": slot.outputIndex,
		"item": map[string]any{
			"id":        slot.itemID,
			"type":      "function_call",
			"status":    "in_progress",
			"call_id":   slot.callID,
			"name":      slot.name,
			"arguments": "",
		},
	})
}

func (b *responsesSSEBridge) finish(obs *turnObserver) (string, []*observedToolCall, error) {
	b.closeReasoning()
	b.closeMessage()

	indices := make([]int, 0, len(b.toolSlots))
	for idx := range b.toolSlots {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	calls := make([]*observedToolCall, 0, len(indices))
	for _, idx := range indices {
		slot := b.toolSlots[idx]
		if !slot.added {
			b.emitToolSlotAdded(slot)
		}
		if !slot.closed {
			slot.closed = true
			args := slot.arguments.String()
			b.emit("response.function_call_arguments.done", map[string]any{
				"item_id":      slot.itemID,
				"output_index": slot.outputIndex,
				"name":         slot.name,
				"arguments":    args,
			})
			item := map[string]any{
				"id":        slot.itemID,
				"type":      "function_call",
				"status":    "completed",
				"call_id":   slot.callID,
				"name":      slot.name,
				"arguments": args,
			}
			b.outputs[slot.outputIndex] = item
			b.emit("response.output_item.done", map[string]any{
				"output_index": slot.outputIndex,
				"item":         item,
			})
			calls = append(calls, &observedToolCall{
				ID:        slot.callID,
				Name:      slot.name,
				Arguments: args,
			})
		}
	}

	outIndices := make([]int, 0, len(b.outputs))
	for outIdx := range b.outputs {
		outIndices = append(outIndices, outIdx)
	}
	sort.Ints(outIndices)
	orderedOutputs := make([]any, 0, len(outIndices))
	for _, outIdx := range outIndices {
		orderedOutputs = append(orderedOutputs, b.outputs[outIdx])
	}

	respObj := buildResponsesObject(b.respID, b.model, b.createdAt, orderedOutputs, obs)
	finishReason := b.finishReason
	if finishReason == "" && obs != nil && obs.finishReason != nil {
		finishReason = *obs.finishReason
	}
	truncated := false
	if b.upstreamErr == nil && !b.sawDone && finishReason == "" {
		b.upstreamErr = map[string]any{
			"code":    "stream_truncated",
			"type":    "server_error",
			"message": "upstream stream ended before completion",
		}
		truncated = true
	}
	switch {
	case b.upstreamErr != nil:
		respObj["status"] = "failed"
		delete(respObj, "incomplete_details")
		respObj["error"] = b.upstreamErr
		if obs != nil {
			obs.finishReason = stringPtr("failed")
		}
		b.emit("response.failed", map[string]any{"response": respObj})
		if b.writeErr != nil {
			return "", nil, b.writeErr
		}
		if truncated {
			return "", nil, fmt.Errorf("upstream stream truncated: %w", io.ErrUnexpectedEOF)
		}
		msg, _ := b.upstreamErr["message"].(string)
		return "", nil, fmt.Errorf("upstream stream error: %s", msg)
	case finishReason == "length":
		respObj["status"] = "incomplete"
		respObj["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
		b.emit("response.incomplete", map[string]any{"response": respObj})
	default:
		b.emit("response.completed", map[string]any{"response": respObj})
	}
	return b.messageText.String(), calls, b.writeErr
}

// bridgeChatStreamToResponsesSSE reads an upstream Chat Completions SSE stream, observes it,
// and emits compliant OpenAI Responses API SSE events to w.
func bridgeChatStreamToResponsesSSE(
	w http.ResponseWriter,
	body io.Reader,
	respID, model string,
	createdAt int64,
	obs *turnObserver,
	nowMono func() int64,
) (string, []*observedToolCall, error) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	bridge := newResponsesSSEBridge(w, respID, model, createdAt)
	bridge.start()

	var parser sseParser
	buf := make([]byte, 32*1024)
	for {
		n, readErr := body.Read(buf)
		if n > 0 {
			now := nowMono()
			for _, ev := range parser.Feed(buf[:n]) {
				obs.observeChatEvent(ev.Data, now)
				bridge.handleChatSSEData(ev.Data)
				if bridge.writeErr != nil {
					return "", nil, bridge.writeErr
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if bridge.upstreamErr == nil {
				bridge.upstreamErr = map[string]any{
					"code":    "stream_error",
					"type":    "server_error",
					"message": readErr.Error(),
				}
			}
			_, _, _ = bridge.finish(obs)
			return "", nil, readErr
		}
	}
	now := nowMono()
	for _, ev := range parser.Finish() {
		obs.observeChatEvent(ev.Data, now)
		bridge.handleChatSSEData(ev.Data)
		if bridge.writeErr != nil {
			return "", nil, bridge.writeErr
		}
	}
	return bridge.finish(obs)
}
