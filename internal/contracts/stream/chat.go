package stream

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

var ErrInvalidReasoningType = errors.New("reasoning must be a string")

func DecodeJSONObject(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil || out == nil {
		return nil, false
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		return nil, false
	}
	return out, true
}

func IsValidJSONObject(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	_, ok := DecodeJSONObject([]byte(trimmed))
	return ok
}

func AsNonNegIntStrict(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n >= 0
	case int32:
		return int64(n), n >= 0
	case int64:
		return n, n >= 0
	case uint64:
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		iv, err := strconv.ParseInt(s, 10, 64)
		return iv, err == nil && iv >= 0
	default:
		return 0, false
	}
}

func AsNonNegInt(v any) (int64, bool) {
	if n, ok := AsNonNegIntStrict(v); ok {
		return n, true
	}
	if f, ok := v.(float64); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || math.Trunc(f) != f || f >= math.Ldexp(1, 63) {
			return 0, false
		}
		return int64(f), true
	}
	return 0, false
}

func AsNonNegFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int32:
		f = float64(n)
	case int64:
		f = float64(n)
	case float32:
		f = float64(n)
	case float64:
		f = n
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(string(n), 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0
}

func FirstNonNegInt(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := AsNonNegInt(m[k]); ok {
			return v, true
		}
	}
	return 0, false
}

type ReasoningOptions struct {
	IncludeReasoningContent bool
	StrictTypes             bool
}

func ExtractReasoning(container map[string]any, opts ReasoningOptions) (string, bool, error) {
	if container == nil {
		return "", false, nil
	}
	if !opts.IncludeReasoningContent {
		rawR := container["reasoning"]
		if rawR == nil {
			return "", false, nil
		}
		r, ok := rawR.(string)
		if !ok {
			if opts.StrictTypes {
				return "", false, ErrInvalidReasoningType
			}
			return "", false, nil
		}
		return r, true, nil
	}
	rawRC := container["reasoning_content"]
	rawR := container["reasoning"]
	var rc string
	hasRC := false
	if rawRC != nil {
		s, ok := rawRC.(string)
		if !ok {
			if opts.StrictTypes {
				return "", false, ErrInvalidReasoningType
			}
		} else {
			rc = s
			hasRC = true
		}
	}
	var r string
	hasR := false
	if rawR != nil {
		s, ok := rawR.(string)
		if !ok {
			if opts.StrictTypes {
				return "", false, ErrInvalidReasoningType
			}
		} else {
			r = s
			hasR = true
		}
	}
	if hasRC && rc != "" {
		return rc, true, nil
	}
	if hasR {
		return r, true, nil
	}
	if hasRC {
		return "", true, nil
	}
	return "", false, nil
}

type UsageDelta struct {
	PromptTokens     *int64
	CachedTokens     *int64
	CompletionTokens *int64
	ReasoningTokens  *int64
}

func ExtractUsageLenient(usage map[string]any) UsageDelta {
	var out UsageDelta
	if usage == nil {
		return out
	}
	if v, ok := FirstNonNegInt(usage, "prompt_tokens", "input_tokens"); ok {
		out.PromptTokens = int64Ptr(v)
	}
	if v, ok := FirstNonNegInt(usage, "completion_tokens", "output_tokens"); ok {
		out.CompletionTokens = int64Ptr(v)
	}
	for _, detailKey := range []string{"prompt_tokens_details", "input_tokens_details"} {
		if m, ok := asMap(usage[detailKey]); ok {
			if v, ok := AsNonNegInt(m["cached_tokens"]); ok {
				out.CachedTokens = int64Ptr(v)
			}
		}
	}
	for _, detailKey := range []string{"completion_tokens_details", "output_tokens_details"} {
		if m, ok := asMap(usage[detailKey]); ok {
			if v, ok := AsNonNegInt(m["reasoning_tokens"]); ok {
				out.ReasoningTokens = int64Ptr(v)
			}
		}
	}
	return out
}

type ToolCall struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCallAccumulator struct {
	slots map[int]*ToolCall
}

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
	items, ok := asAnySlice(raw)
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
			n, nOK := AsNonNegIntStrict(rawIdx)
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
		a.slots = make(map[int]*ToolCall, len(parsed))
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

func (a *ToolCallAccumulator) AcceptDeltaLenient(items []any) {
	if len(items) == 0 {
		return
	}
	if a.slots == nil {
		a.slots = make(map[int]*ToolCall, len(items))
	}
	for pos, raw := range items {
		m, ok := asMap(raw)
		if !ok {
			continue
		}
		idx := pos
		if n, nOK := AsNonNegInt(m["index"]); nOK {
			idx = int(n)
		}
		slot := a.slots[idx]
		if slot == nil {
			slot = &ToolCall{}
			a.slots[idx] = slot
		}
		if id, ok := m["id"].(string); ok && id != "" {
			slot.ID = id
		}
		if typ, ok := m["type"].(string); ok && typ != "" {
			slot.Type = typ
		}
		if fn, ok := asMap(m["function"]); ok {
			if name, ok := fn["name"].(string); ok && name != "" {
				slot.Name += name
			}
			if args, ok := fn["arguments"].(string); ok && args != "" {
				slot.Arguments += args
			}
		}
	}
}

func (a *ToolCallAccumulator) sortedIndices() []int {
	indices := make([]int, 0, len(a.slots))
	for idx := range a.slots {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	return indices
}

func (a *ToolCallAccumulator) CallsStrict() ([]ToolCall, error) {
	if a == nil || len(a.slots) == 0 {
		return nil, nil
	}
	indices := a.sortedIndices()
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
	indices := a.sortedIndices()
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

func (a *ToolCallAccumulator) RawCalls() []ToolCall {
	if a == nil || len(a.slots) == 0 {
		return nil
	}
	indices := a.sortedIndices()
	out := make([]ToolCall, 0, len(indices))
	for _, idx := range indices {
		out = append(out, *a.slots[idx])
	}
	return out
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && m != nil
}

func asAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, s != nil
	case []string:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	case []map[string]any:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
	default:
		return nil, false
	}
}
