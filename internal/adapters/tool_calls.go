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

type parsedToolCallDelta struct {
	idx  int
	id   string
	typ  string
	name string
	args string
}

func (a *ToolCallAccumulator) AcceptDelta(raw any) error {
	if raw == nil {
		return nil
	}
	items, ok := asSlice(raw)
	if !ok {
		return fmt.Errorf("tool_calls delta must be an array")
	}
	parsed := make([]parsedToolCallDelta, 0, len(items))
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
		d := parsedToolCallDelta{idx: idx}
		hasField := false
		if rawID, exists := m["id"]; exists && rawID != nil {
			id, ok := rawID.(string)
			if !ok {
				return fmt.Errorf("tool_calls delta[%d].id must be a string", pos)
			}
			d.id = id
			if id != "" {
				hasField = true
			}
		}
		if rawType, exists := m["type"]; exists && rawType != nil {
			typ, ok := rawType.(string)
			if !ok {
				return fmt.Errorf("tool_calls delta[%d].type must be a string", pos)
			}
			d.typ = typ
			if typ != "" {
				hasField = true
			}
		}
		if rawFn, exists := m["function"]; exists && rawFn != nil {
			fn, ok := asMap(rawFn)
			if !ok {
				return fmt.Errorf("tool_calls delta[%d].function must be an object", pos)
			}
			if rawName, exists := fn["name"]; exists && rawName != nil {
				name, ok := rawName.(string)
				if !ok {
					return fmt.Errorf("tool_calls delta[%d].function.name must be a string", pos)
				}
				d.name = name
				hasField = true
			}
			if rawArgs, exists := fn["arguments"]; exists && rawArgs != nil {
				args, ok := rawArgs.(string)
				if !ok {
					return fmt.Errorf("tool_calls delta[%d].function.arguments must be a string", pos)
				}
				d.args = args
				hasField = true
			}
		}
		if !hasField {
			return fmt.Errorf("tool_calls delta[%d] is empty", pos)
		}
		parsed = append(parsed, d)
	}
	if len(parsed) == 0 {
		return nil
	}
	if a.slots == nil {
		a.slots = map[int]*ToolCall{}
	}
	for _, d := range parsed {
		slot := a.slots[d.idx]
		if slot == nil {
			slot = &ToolCall{Type: "function"}
			a.slots[d.idx] = slot
		}
		if d.id != "" {
			slot.ID = d.id
		}
		if d.typ != "" {
			slot.Type = d.typ
		}
		if d.name != "" {
			slot.Name += d.name
		}
		if d.args != "" {
			slot.Arguments += d.args
		}
	}
	return nil
}

func (a *ToolCallAccumulator) CallsStrict() ([]ToolCall, error) {
	if a == nil || len(a.slots) == 0 {
		return nil, nil
	}
	indices := make([]int, 0, len(a.slots))
	for idx := range a.slots {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	out := make([]ToolCall, 0, len(indices))
	for i, idx := range indices {
		c := *a.slots[idx]
		if strings.TrimSpace(c.Name) == "" {
			return nil, fmt.Errorf("tool_calls[%d] missing function name", idx)
		}
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", i+1)
		}
		if c.Type == "" {
			c.Type = "function"
		}
		out = append(out, c)
	}
	return out, nil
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
	for _, idx := range indices {
		c := *a.slots[idx]
		if strings.TrimSpace(c.Name) == "" {
			continue
		}
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", len(out)+1)
		}
		if c.Type == "" {
			c.Type = "function"
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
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
