package adapters

import (
	"fmt"
	"strings"

	"inferyard/internal/contracts/stream"
)

type ToolCall = stream.ToolCall

type ToolCallAccumulator = stream.ToolCallAccumulator

func ToolCallsToOpenAIMaps(calls []ToolCall) []map[string]any {
	if len(calls) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(calls))
	for i, c := range calls {
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i+1)
		}
		typ := c.Type
		if typ == "" {
			typ = "function"
		}
		out = append(out, map[string]any{
			"id": id, "type": typ,
			"function": map[string]any{"name": c.Name, "arguments": c.Arguments},
		})
	}
	return out
}

func BodyHasTools(body map[string]any) bool {
	if body == nil {
		return false
	}
	switch s := body["tools"].(type) {
	case []any:
		return len(s) > 0
	case []map[string]any:
		return len(s) > 0
	default:
		return false
	}
}

func AllowedFinishReason(finishReason string, allowTools bool) bool {
	return finishReason == "stop" || finishReason == "length" || (allowTools && finishReason == "tool_calls")
}

func BuildToolRequestBody(adapter Adapter, cfg map[string]any, messages []any, tools []map[string]any, stream bool) map[string]any {
	body := adapter.RequestBody(cfg, "", stream)
	body["messages"] = messages
	if len(tools) > 0 {
		anyTools := make([]any, len(tools))
		for i, t := range tools {
			anyTools[i] = t
		}
		body["tools"] = anyTools
		body["tool_choice"] = "auto"
	}
	return body
}

func ParseToolCallMapsStrict(raw any) ([]ToolCall, error) {
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.([]ToolCall); ok {
		out := make([]ToolCall, len(s))
		for i, c := range s {
			c.Name = strings.TrimSpace(c.Name)
			if c.Name == "" {
				return nil, fmt.Errorf("tool_calls[%d] missing function name", i)
			}
			if c.ID == "" {
				c.ID = fmt.Sprintf("call_%d", i+1)
			}
			if c.Type == "" {
				c.Type = "function"
			}
			out[i] = c
		}
		return out, nil
	}
	s, ok := asSlice(raw)
	if !ok {
		return nil, fmt.Errorf("tool_calls must be an array")
	}
	var acc ToolCallAccumulator
	if err := acc.AcceptDelta(s); err != nil {
		return nil, err
	}
	calls, err := acc.CallsStrict()
	if err != nil {
		return nil, err
	}
	for i := range calls {
		calls[i].Name = strings.TrimSpace(calls[i].Name)
	}
	return calls, nil
}

func ParseToolCallMaps(raw any) []ToolCall {
	calls, err := ParseToolCallMapsStrict(raw)
	if err != nil {
		return nil
	}
	return calls
}
