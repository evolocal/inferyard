package proxy

import (
	"strconv"
	"strings"

	"inferyard/internal/contracts/stream"
)

type observedToolCall struct {
	ID        string
	Name      string
	Arguments string
}

func classifyTurnRole(
	expectTools bool,
	targetFloor int64,
	toolsCount int,
	promptTokens *int64,
	reqBytes int64,
	hasPrevPrimary bool,
	prevPrimaryPromptTokens int64,
	prevPrimaryReqBytes int64,
	awaitingPostCompactionPrimary bool,
) TurnRole {
	auxThreshold := max(int64(4096), targetFloor*35/100)
	if expectTools && toolsCount == 0 {
		if (promptTokens == nil && reqBytes < 8192) || (promptTokens != nil && *promptTokens < auxThreshold) {
			return TurnRoleAuxiliary
		}
		if hasPrevPrimary {
			return TurnRoleCompaction
		}
	}
	if !hasPrevPrimary {
		return TurnRolePrimary
	}
	if awaitingPostCompactionPrimary && (!expectTools || toolsCount > 0) {
		return TurnRolePrimary
	}
	if promptTokens != nil && prevPrimaryPromptTokens > 0 {
		if *promptTokens < auxThreshold && *promptTokens < prevPrimaryPromptTokens*50/100 && toolsCount == 0 {
			return TurnRoleAuxiliary
		}
		if *promptTokens <= prevPrimaryPromptTokens*75/100 {
			return TurnRoleCompaction
		}
		return TurnRolePrimary
	}
	if prevPrimaryReqBytes > 0 {
		if toolsCount == 0 && reqBytes < 8192 && reqBytes < prevPrimaryReqBytes*50/100 {
			return TurnRoleAuxiliary
		}
		if reqBytes <= prevPrimaryReqBytes*75/100 {
			return TurnRoleCompaction
		}
	}
	return TurnRolePrimary
}

type turnObserver struct {
	clock *stream.TimingTracker

	promptTokens     *int64
	cachedTokens     *int64
	completionTokens *int64
	reasoningTokens  *int64
	timings          *EngineTimings
	finishReason     *string

	chatToolCalls stream.ToolCallAccumulator
	respToolCalls map[string]*observedToolCall
	respToolOrder []string
	respFinalized bool
}

func newTurnObserver(tSendNS int64, streaming bool) *turnObserver {
	return &turnObserver{
		clock: stream.NewTimingTracker(tSendNS, stream.TimingPolicy{
			Streaming:            streaming,
			MarkNonStreaming:     false,
			RequireNonWhitespace: false,
			ToolCallMarksAnswer:  true,
		}),
	}
}

func (o *turnObserver) setStreaming(streaming bool) {
	o.clock.SetStreaming(streaming)
}

func (o *turnObserver) observeChatEvent(data string, nowNS int64) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return
	}
	if trimmed == "[DONE]" {
		o.clock.MarkEnd(nowNS)
		return
	}
	obj, ok := stream.DecodeJSONObject([]byte(trimmed))
	if !ok {
		return
	}
	o.observeChatMap(obj, nowNS, true)
}

func (o *turnObserver) observeChatResponse(raw []byte, nowNS int64) {
	o.clock.SetEnd(nowNS)
	obj, ok := stream.DecodeJSONObject(raw)
	if !ok {
		return
	}
	o.observeChatMap(obj, nowNS, false)
}

func (o *turnObserver) observeChatMap(obj map[string]any, nowNS int64, streaming bool) {
	if t := stream.ExtractEngineTimings(obj); t != nil {
		o.timings = t
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		o.observeUsage(usage)
	}
	if rawErr, exists := obj["error"]; exists && rawErr != nil {
		o.finishReason = stringPtr("failed")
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
	containerKey := "message"
	if streaming {
		containerKey = "delta"
	}
	if container, ok := choice[containerKey].(map[string]any); ok {
		if r, ok, _ := stream.ExtractReasoning(container, stream.ReasoningOptions{IncludeReasoningContent: true}); ok {
			o.clock.ObserveText(stream.ChannelReasoning, r, nowNS)
		}
		if c, ok := container["content"].(string); ok {
			o.clock.ObserveText(stream.ChannelContent, c, nowNS)
		}
		if tcs, ok := container["tool_calls"].([]any); ok && len(tcs) > 0 {
			o.clock.ObserveToolCall(nowNS)
			o.chatToolCalls.AcceptDeltaLenient(tcs)
		}
	}
	if fr, ok := choice["finish_reason"].(string); ok && fr != "" {
		o.finishReason = stringPtr(fr)
	}
}

func (o *turnObserver) observeResponsesSSE(ev stream.SSEEvent, nowNS int64) {
	trimmed := strings.TrimSpace(ev.Data)
	if trimmed == "" || trimmed == "[DONE]" {
		if trimmed == "[DONE]" {
			o.clock.MarkEnd(nowNS)
		}
		return
	}
	obj, ok := stream.DecodeJSONObject([]byte(trimmed))
	if !ok {
		return
	}
	if t := stream.ExtractEngineTimings(obj); t != nil {
		o.timings = t
	}
	evType, _ := obj["type"].(string)
	if evType == "" {
		evType = ev.Event
	}
	switch evType {
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.reasoning.delta":
		if d, ok := obj["delta"].(string); ok {
			o.clock.ObserveText(stream.ChannelReasoning, d, nowNS)
		}
	case "response.output_text.delta":
		if d, ok := obj["delta"].(string); ok {
			o.clock.ObserveText(stream.ChannelContent, d, nowNS)
		}
	case "response.function_call_arguments.delta":
		if d, ok := obj["delta"].(string); ok && d != "" {
			o.clock.ObserveToolCall(nowNS)
			if key := responsesToolKey(obj); key != "" {
				o.ensureRespToolSlot(key).Arguments += d
			}
		}
	case "response.function_call_arguments.done":
		if key := responsesToolKey(obj); key != "" {
			slot := o.ensureRespToolSlot(key)
			if args, ok := obj["arguments"].(string); ok {
				slot.Arguments = args
			}
			if name, ok := obj["name"].(string); ok && name != "" {
				slot.Name = name
			}
		}
	case "response.output_item.added", "response.output_item.done":
		if item, ok := obj["item"].(map[string]any); ok {
			if itemType, _ := item["type"].(string); itemType == "function_call" {
				o.clock.ObserveToolCall(nowNS)
				o.recordRespToolItem(item, evType == "response.output_item.done")
			}
		}
	case "response.completed", "response.incomplete", "response.failed":
		o.clock.MarkEnd(nowNS)
		if respObj, ok := obj["response"].(map[string]any); ok {
			o.observeResponsesObject(respObj)
		}
	}
}

func (o *turnObserver) observeResponsesBody(raw []byte, nowNS int64) {
	o.clock.SetEnd(nowNS)
	if obj, ok := stream.DecodeJSONObject(raw); ok {
		o.observeResponsesObject(obj)
	}
}

func (o *turnObserver) observeResponsesObject(respObj map[string]any) {
	if t := stream.ExtractEngineTimings(respObj); t != nil {
		o.timings = t
	}
	if usage, ok := respObj["usage"].(map[string]any); ok {
		o.observeUsage(usage)
	}
	if outputs, ok := respObj["output"].([]any); ok {
		var finalCalls []*observedToolCall
		for _, raw := range outputs {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, _ := item["type"].(string); typ == "function_call" {
				id, _ := item["call_id"].(string)
				if id == "" {
					id, _ = item["id"].(string)
				}
				name, _ := item["name"].(string)
				args, _ := item["arguments"].(string)
				finalCalls = append(finalCalls, &observedToolCall{ID: id, Name: name, Arguments: args})
			}
		}
		if len(finalCalls) > 0 {
			o.respToolCalls = make(map[string]*observedToolCall, len(finalCalls))
			o.respToolOrder = o.respToolOrder[:0]
			for i, c := range finalCalls {
				k := c.ID
				if k == "" {
					k = strconv.Itoa(i)
				}
				o.respToolCalls[k] = c
				o.respToolOrder = append(o.respToolOrder, k)
			}
			o.respFinalized = true
		}
	}
	status, _ := respObj["status"].(string)
	switch status {
	case "incomplete":
		if inc, ok := respObj["incomplete_details"].(map[string]any); ok {
			if reason, _ := inc["reason"].(string); reason == "max_output_tokens" {
				o.finishReason = stringPtr("length")
				return
			}
		}
		o.finishReason = stringPtr("incomplete")
	case "failed":
		o.finishReason = stringPtr("failed")
	case "completed":
		if len(o.respToolOrder) > 0 {
			o.finishReason = stringPtr("tool_calls")
		} else {
			o.finishReason = stringPtr("stop")
		}
	}
}

func responsesToolKey(obj map[string]any) string {
	if id, ok := obj["item_id"].(string); ok && id != "" {
		return id
	}
	if id, ok := obj["call_id"].(string); ok && id != "" {
		return id
	}
	if idx, ok := stream.AsNonNegInt(obj["output_index"]); ok {
		return "idx_" + strconv.FormatInt(idx, 10)
	}
	return ""
}

func (o *turnObserver) ensureRespToolSlot(key string) *observedToolCall {
	if o.respToolCalls == nil {
		o.respToolCalls = make(map[string]*observedToolCall)
	}
	slot := o.respToolCalls[key]
	if slot == nil {
		slot = &observedToolCall{}
		o.respToolCalls[key] = slot
		o.respToolOrder = append(o.respToolOrder, key)
	}
	return slot
}

func (o *turnObserver) recordRespToolItem(item map[string]any, overwriteArgs bool) {
	if o.respFinalized {
		return
	}
	key, _ := item["id"].(string)
	if key == "" {
		key, _ = item["call_id"].(string)
	}
	if key == "" {
		key = "fc_" + strconv.Itoa(len(o.respToolOrder))
	}
	slot := o.ensureRespToolSlot(key)
	if id, ok := item["call_id"].(string); ok && id != "" {
		slot.ID = id
	}
	if name, ok := item["name"].(string); ok && name != "" {
		slot.Name = name
	}
	if args, ok := item["arguments"].(string); ok && (overwriteArgs || args != "") {
		slot.Arguments = args
	}
}

func setOptInt64(dst **int64, src *int64) {
	if src != nil {
		*dst = src
	}
}

func (o *turnObserver) observeUsage(usage map[string]any) {
	delta := stream.ExtractUsageLenient(usage)
	setOptInt64(&o.promptTokens, delta.PromptTokens)
	setOptInt64(&o.completionTokens, delta.CompletionTokens)
	setOptInt64(&o.cachedTokens, delta.CachedTokens)
	setOptInt64(&o.reasoningTokens, delta.ReasoningTokens)
}

func (o *turnObserver) finalize(base TurnRecord, fallbackEndNS int64) TurnRecord {
	summary := o.clock.Finalize(fallbackEndNS, o.completionTokens)
	base.MonotonicStartNS = summary.StartNS
	base.MonotonicEndNS = summary.EndNS
	base.TotalMS = summary.TotalMS
	base.TTFTMS = summary.TTFTMS
	base.FirstAnswerMS = summary.FirstAnswerMS
	base.GenerationMS = summary.GenerationMS
	base.ClientDecodeTPS = summary.ClientDecodeTPS

	base.PromptTokens = cloneInt64Ptr(o.promptTokens)
	base.CompletionTokens = cloneInt64Ptr(o.completionTokens)
	base.ReasoningTokens = cloneInt64Ptr(o.reasoningTokens)
	base.EngineTimings = o.timings

	cached := cloneInt64Ptr(o.cachedTokens)
	if cached == nil && o.timings != nil && o.timings.CacheN != nil {
		cached = cloneInt64Ptr(o.timings.CacheN)
	}
	base.CachedTokens = cached

	if base.PromptTokens != nil && base.CachedTokens != nil {
		base.NewPromptTokens = int64Ptr(max(*base.PromptTokens-*base.CachedTokens, 0))
	} else if o.timings != nil && o.timings.PromptN != nil {
		base.NewPromptTokens = cloneInt64Ptr(o.timings.PromptN)
	}

	calls := o.orderedToolCalls()
	base.ToolCallsCount = len(calls)
	if len(calls) > 0 {
		base.ToolNames = make([]string, 0, len(calls))
		for _, tc := range calls {
			base.ToolNames = append(base.ToolNames, tc.Name)
			if stream.IsValidJSONObject(tc.Arguments) {
				base.ToolCallsValidJSON++
			}
		}
	}
	base.FinishReason = cloneStringPtr(o.finishReason)
	return base
}

func (o *turnObserver) orderedToolCalls() []stream.ToolCall {
	if calls := o.chatToolCalls.RawCalls(); len(calls) > 0 {
		return calls
	}
	if len(o.respToolOrder) > 0 {
		out := make([]stream.ToolCall, 0, len(o.respToolOrder))
		for _, k := range o.respToolOrder {
			if slot := o.respToolCalls[k]; slot != nil {
				out = append(out, stream.ToolCall{
					ID:        slot.ID,
					Name:      slot.Name,
					Arguments: slot.Arguments,
				})
			}
		}
		return out
	}
	return nil
}
