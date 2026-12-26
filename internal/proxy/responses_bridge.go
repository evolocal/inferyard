package proxy

import (
	"fmt"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

// translateResponsesToChat converts an OpenAI Responses API request into a canonically
// serialized Chat Completions request so multi-turn prefixes remain byte-identical.
func translateResponsesToChat(
	reqMap map[string]any,
	servedModel string,
	prevMessages []any,
) (chatReq map[string]any, canonicalBody []byte, messages []any, err error) {
	messages = cloneMessages(prevMessages)
	historyPrefixLen := len(messages)

	if instr, ok := reqMap["instructions"].(string); ok && instr != "" {
		sysMsg := map[string]any{"role": "system", "content": instr}
		if len(messages) == 0 {
			messages = append(messages, sysMsg)
		} else if first, ok := messages[0].(map[string]any); ok && first["role"] == "system" {
			if first["content"] != instr {
				messages[0] = sysMsg
			}
		} else {
			messages = append([]any{sysMsg}, messages...)
			historyPrefixLen++
		}
	}

	switch inp := reqMap["input"].(type) {
	case string:
		if inp != "" {
			messages = append(messages, map[string]any{"role": "user", "content": inp})
		}
	case []any:
		messages = appendResponsesInputItems(messages, historyPrefixLen, inp)
	}

	model := servedModel
	if model == "" {
		if m, ok := reqMap["model"].(string); ok {
			model = m
		}
	}

	chatReq = map[string]any{
		"model":    model,
		"messages": messages,
	}

	if chatTools := translateResponsesTools(reqMap["tools"]); len(chatTools) > 0 {
		chatReq["tools"] = chatTools
	}
	if tc, ok := translateResponsesToolChoice(reqMap["tool_choice"]); ok {
		chatReq["tool_choice"] = tc
	}
	if v, exists := reqMap["parallel_tool_calls"]; exists && v != nil {
		chatReq["parallel_tool_calls"] = v
	}
	if v, exists := reqMap["max_output_tokens"]; exists && v != nil {
		chatReq["max_tokens"] = v
	}
	for _, key := range []string{"temperature", "top_p", "seed", "stop"} {
		if v, exists := reqMap[key]; exists && v != nil {
			chatReq[key] = v
		}
	}

	streaming, _ := reqMap["stream"].(bool)
	if streaming {
		chatReq["stream"] = true
		chatReq["stream_options"] = map[string]any{"include_usage": true}
	} else {
		chatReq["stream"] = false
	}

	canonicalBody, err = canonicaljson.Marshal(chatReq, canonicaljson.Options{})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode bridged chat request: %w", err)
	}
	return chatReq, canonicalBody, messages, nil
}

func appendResponsesInputItems(messages []any, historyPrefixLen int, items []any) []any {
	for _, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		itemType, _ := m["type"].(string)
		role, _ := m["role"].(string)

		switch {
		case itemType == "reasoning":
			// Skip reasoning history items without disturbing the message prefix.
			continue

		case itemType == "function_call":
			tc := buildChatToolCallFromResponses(m)
			if len(messages) > historyPrefixLen {
				if prev, ok := messages[len(messages)-1].(map[string]any); ok && prev["role"] == "assistant" {
					if existing, hasTC := prev["tool_calls"].([]any); hasTC {
						prev["tool_calls"] = append(existing, tc)
						continue
					}
					prev["tool_calls"] = []any{tc}
					continue
				}
			}
			messages = append(messages, map[string]any{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": []any{tc},
			})

		case itemType == "function_call_output":
			callID, _ := m["call_id"].(string)
			if callID == "" {
				callID, _ = m["id"].(string)
			}
			messages = append(messages, map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      stringifyResponsesValue(m["output"]),
			})

		case itemType == "message" || role != "":
			// dima omits "type": "message" and sends {role, content}; codex sends role: "developer".
			mappedRole := role
			if mappedRole == "developer" {
				mappedRole = "system"
			}
			if mappedRole == "" {
				mappedRole = "user"
			}
			messages = append(messages, map[string]any{
				"role":    mappedRole,
				"content": convertResponsesContent(m["content"]),
			})
		}
	}
	return messages
}

func buildChatToolCallFromResponses(m map[string]any) map[string]any {
	callID, _ := m["call_id"].(string)
	if callID == "" {
		callID, _ = m["id"].(string)
	}
	name, _ := m["name"].(string)
	args := stringifyResponsesValue(m["arguments"])
	return map[string]any{
		"id":   callID,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
}

func stringifyResponsesValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		b, err := canonicaljson.Marshal(x, canonicaljson.Options{})
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(b)
	}
}

func convertResponsesContent(raw any) any {
	switch c := raw.(type) {
	case nil:
		return ""
	case string:
		return c
	case []any:
		var textParts []string
		allText := true
		for _, elem := range c {
			switch p := elem.(type) {
			case string:
				textParts = append(textParts, p)
			case map[string]any:
				typ, _ := p["type"].(string)
				if typ == "input_text" || typ == "output_text" || typ == "text" || typ == "" {
					if txt, ok := p["text"].(string); ok {
						textParts = append(textParts, txt)
						continue
					}
				}
				allText = false
			default:
				allText = false
			}
		}
		if allText {
			return joinTextSegments(textParts)
		}
		parts := make([]any, 0, len(c))
		for _, elem := range c {
			switch p := elem.(type) {
			case string:
				parts = append(parts, map[string]any{"type": "text", "text": p})
			case map[string]any:
				typ, _ := p["type"].(string)
				switch typ {
				case "input_text", "output_text", "text":
					txt, _ := p["text"].(string)
					parts = append(parts, map[string]any{"type": "text", "text": txt})
				case "input_image":
					if imgURL, ok := p["image_url"].(string); ok {
						imgObj := map[string]any{"url": imgURL}
						if detail, dOK := p["detail"].(string); dOK && detail != "" {
							imgObj["detail"] = detail
						}
						parts = append(parts, map[string]any{"type": "image_url", "image_url": imgObj})
					} else if imgMap, ok := p["image_url"].(map[string]any); ok {
						parts = append(parts, map[string]any{"type": "image_url", "image_url": imgMap})
					}
				default:
					parts = append(parts, p)
				}
			}
		}
		return parts
	default:
		return stringifyResponsesValue(c)
	}
}

func joinTextSegments(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return parts[0]
	}
	var b strings.Builder
	for i, part := range parts {
		if i > 0 && !strings.HasSuffix(parts[i-1], "\n") && !strings.HasPrefix(part, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(part)
	}
	return b.String()
}

func translateResponsesTools(raw any) []any {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]any, 0, len(items))
	for _, elem := range items {
		m, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		if typ != "function" {
			// Gracefully ignore non-function built-in tools (e.g. web_search).
			continue
		}
		src := m
		if nested, ok := m["function"].(map[string]any); ok {
			src = nested
		}
		name, _ := src["name"].(string)
		if name == "" {
			continue
		}
		fn := map[string]any{"name": name}
		if desc, exists := src["description"]; exists && desc != nil {
			fn["description"] = desc
		}
		if params, exists := src["parameters"]; exists && params != nil {
			fn["parameters"] = params
		}
		if strict, exists := src["strict"]; exists && strict != nil {
			fn["strict"] = strict
		}
		out = append(out, map[string]any{
			"type":     "function",
			"function": fn,
		})
	}
	return out
}

func translateResponsesToolChoice(raw any) (any, bool) {
	switch tc := raw.(type) {
	case nil:
		return nil, false
	case string:
		if tc == "" {
			return nil, false
		}
		return tc, true
	case map[string]any:
		typ, _ := tc["type"].(string)
		if typ == "function" {
			if fn, ok := tc["function"].(map[string]any); ok {
				return map[string]any{"type": "function", "function": fn}, true
			}
			if name, ok := tc["name"].(string); ok && name != "" {
				return map[string]any{
					"type":     "function",
					"function": map[string]any{"name": name},
				}, true
			}
		}
		if typ == "auto" || typ == "none" || typ == "required" {
			return typ, true
		}
		return tc, true
	default:
		return nil, false
	}
}

func buildResponsesUsage(obs *turnObserver) map[string]any {
	var inTok, outTok, cachedTok, reasoningTok int64
	if obs != nil {
		if obs.promptTokens != nil {
			inTok = *obs.promptTokens
		}
		if obs.completionTokens != nil {
			outTok = *obs.completionTokens
		}
		if obs.cachedTokens != nil {
			cachedTok = *obs.cachedTokens
		} else if obs.timings != nil && obs.timings.CacheN != nil {
			cachedTok = *obs.timings.CacheN
		}
		if obs.reasoningTokens != nil {
			reasoningTok = *obs.reasoningTokens
		}
	}
	return map[string]any{
		"input_tokens": inTok,
		"input_tokens_details": map[string]any{
			"cached_tokens": cachedTok,
		},
		"output_tokens": outTok,
		"output_tokens_details": map[string]any{
			"reasoning_tokens": reasoningTok,
		},
		"total_tokens": inTok + outTok,
	}
}

func buildResponsesObject(
	respID, model string,
	createdAt int64,
	outputs []any,
	obs *turnObserver,
) map[string]any {
	if outputs == nil {
		outputs = []any{}
	}
	status := "completed"
	resp := map[string]any{
		"id":         respID,
		"object":     "response",
		"created_at": createdAt,
		"status":     status,
		"model":      model,
		"output":     outputs,
		"usage":      buildResponsesUsage(obs),
	}
	if obs != nil && obs.finishReason != nil {
		switch *obs.finishReason {
		case "length":
			resp["status"] = "incomplete"
			resp["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
		case "failed":
			resp["status"] = "failed"
		}
	}
	return resp
}

type nonStreamingBridgeError struct {
	category string
	errObj   map[string]any
}

func invalidUpstreamResponseError(msg string) *nonStreamingBridgeError {
	return &nonStreamingBridgeError{
		category: "invalid_upstream_response",
		errObj: map[string]any{
			"type":    "server_error",
			"code":    "invalid_upstream_response",
			"message": msg,
		},
	}
}

func buildNonStreamingResponsesOutputs(rawChatBody []byte) ([]any, string, []*observedToolCall, *nonStreamingBridgeError) {
	obj, ok := decodeJSONMap(rawChatBody)
	if !ok {
		return nil, "", nil, invalidUpstreamResponseError("upstream returned invalid chat completion JSON")
	}
	if rawErr, exists := obj["error"]; exists && rawErr != nil {
		return nil, "", nil, &nonStreamingBridgeError{
			category: "upstream_error",
			errObj:   normalizeBridgeError(rawErr),
		}
	}
	choices, ok := obj["choices"].([]any)
	if !ok || len(choices) == 0 {
		return nil, "", nil, invalidUpstreamResponseError("upstream chat completion response missing choices")
	}
	choice, ok := choices[0].(map[string]any)
	if !ok {
		return nil, "", nil, invalidUpstreamResponseError("upstream chat completion response has invalid choice")
	}
	msg, ok := choice["message"].(map[string]any)
	if !ok {
		return nil, "", nil, invalidUpstreamResponseError("upstream chat completion response missing assistant message")
	}

	var outputs []any
	reasoning, _ := msg["reasoning_content"].(string)
	if reasoning == "" {
		reasoning, _ = msg["reasoning"].(string)
	}
	if reasoning != "" {
		outputs = append(outputs, map[string]any{
			"id":     newPrefixedID("rs_"),
			"type":   "reasoning",
			"status": "completed",
			"summary": []any{
				map[string]any{"type": "summary_text", "text": reasoning},
			},
		})
	}

	content, _ := msg["content"].(string)
	if content != "" {
		outputs = append(outputs, map[string]any{
			"id":     newPrefixedID("msg_"),
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []any{
				map[string]any{
					"type":        "output_text",
					"text":        content,
					"annotations": []any{},
				},
			},
		})
	}

	var calls []*observedToolCall
	if rawCalls, ok := msg["tool_calls"].([]any); ok {
		for i, rc := range rawCalls {
			m, ok := rc.(map[string]any)
			if !ok {
				continue
			}
			callID, _ := m["id"].(string)
			if callID == "" {
				callID = fmt.Sprintf("call_%s_%d", randHex(4), i)
			}
			var name, args string
			if fn, ok := m["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
				args, _ = fn["arguments"].(string)
			}
			calls = append(calls, &observedToolCall{ID: callID, Name: name, Arguments: args})
			outputs = append(outputs, map[string]any{
				"id":        newPrefixedID("fc_"),
				"type":      "function_call",
				"status":    "completed",
				"call_id":   callID,
				"name":      name,
				"arguments": args,
			})
		}
	}
	return outputs, content, calls, nil
}

func buildAssistantHistoryMessage(content string, calls []*observedToolCall) map[string]any {
	if content == "" && len(calls) == 0 {
		return nil
	}
	msg := map[string]any{"role": "assistant"}
	if content != "" {
		msg["content"] = content
	} else {
		msg["content"] = nil
	}
	if len(calls) > 0 {
		tcs := make([]any, 0, len(calls))
		for _, c := range calls {
			tcs = append(tcs, map[string]any{
				"id":   c.ID,
				"type": "function",
				"function": map[string]any{
					"name":      c.Name,
					"arguments": c.Arguments,
				},
			})
		}
		msg["tool_calls"] = tcs
	}
	return msg
}
