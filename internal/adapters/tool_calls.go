package adapters

import (
	"fmt"
	"sort"
	"strings"
)

// ToolCall represents one OpenAI-compatible assistant function call assembled from
// either streaming delta.tool_calls chunks or a non-streaming message.tool_calls list.
type ToolCall struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCallAccumulator incrementally assembles OpenAI tool_calls by index.
type ToolCallAccumulator struct{ slots map[int]*ToolCall }

func (a *ToolCallAccumulator) AcceptDelta(raw any) error {
	if raw == nil {
		return nil
	}
	items, ok := asSlice(raw)
	if !ok {
		return fmt.Errorf("tool_calls delta must be an array")
	}
	if a.slots == nil {
		a.slots = map[int]*ToolCall{}
	}
	for pos, item := range items {
		m, mOK := asMap(item)
		if !mOK {
			return fmt.Errorf("tool_calls delta[%d] must be an object", pos)
		}
		idx := pos
		if rawIdx, exists := m["index"]; exists && rawIdx != nil {
			n, nOK := asNonNegInt(rawIdx)
			if !nOK {
				return fmt.Errorf("tool_calls delta[%d].index invalid", pos)
			}
			idx = int(n)
		}
		slot := a.slots[idx]
		if slot == nil {
			slot = &ToolCall{Type: "function"}
			a.slots[idx] = slot
		}
		if id, ok := m["id"].(string); ok && id != "" {
			slot.ID = id
		}
		if typ, ok := m["type"].(string); ok && typ != "" {
			slot.Type = typ
		}
		if rawFn, exists := m["function"]; exists && rawFn != nil {
			fn, ok := asMap(rawFn)
			if !ok {
				return fmt.Errorf("tool_call function field must be an object")
			}
			if name, ok := fn["name"].(string); ok && name != "" {
				slot.Name += name
			}
			if args, ok := fn["arguments"].(string); ok && args != "" {
				slot.Arguments += args
			}
		}
	}
	return nil
}

func (a *ToolCallAccumulator) Calls() []ToolCall {
	if a == nil || len(a.slots) == 0 {
		return nil
	}
	indices := make([]int, 0, len(a.slots))
	for idx := range a.slots {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	out := make([]ToolCall, 0, len(indices))
	for i, idx := range indices {
		c := *a.slots[idx]
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", i+1)
		}
		if c.Type == "" {
			c.Type = "function"
		}
		out = append(out, c)
	}
	return out
}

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

func ParseToolCallMaps(raw any) []ToolCall {
	if raw == nil {
		return nil
	}
	if s, ok := raw.([]ToolCall); ok {
		return append([]ToolCall(nil), s...)
	}
	var acc ToolCallAccumulator
	if s, ok := asSlice(raw); ok {
		_ = acc.AcceptDelta(s)
	}
	calls := acc.Calls()
	for i := range calls {
		calls[i].Name = strings.TrimSpace(calls[i].Name)
	}
	return calls
}
