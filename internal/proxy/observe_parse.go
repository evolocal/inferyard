package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
)

type sseEvent struct {
	Event string
	Data  string
}

// canonicalPromptPrefix encodes the prompt prefix in KV-cache order (tools before messages/input).
func canonicalPromptPrefix(isResponsesNative bool, payload map[string]any) ([]byte, string) {
	var seq []any
	if isResponsesNative {
		seq = []any{payload["tools"], payload["instructions"], payload["input"]}
	} else {
		seq = []any{payload["tools"], payload["messages"]}
	}
	raw, err := canonicaljson.Marshal(seq, canonicaljson.Options{})
	if err != nil {
		raw, _ = json.Marshal(seq)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func commonPrefixRatio(prev, cur []byte) *float64 {
	if len(prev) == 0 {
		return nil
	}
	limit := min(len(prev), len(cur))
	matched := 0
	for matched < limit && prev[matched] == cur[matched] {
		matched++
	}
	ratio := float64(matched) / float64(len(prev))
	return &ratio
}

// sseParser incrementally decodes Server-Sent Events across arbitrary byte chunks.
type sseParser struct {
	buf       []byte
	eventName string
	dataLines []string
}

func (p *sseParser) Feed(chunk []byte) []sseEvent {
	p.buf = append(p.buf, chunk...)
	var out []sseEvent
	for {
		idx := bytes.IndexByte(p.buf, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSuffix(string(p.buf[:idx]), "\r")
		p.buf = p.buf[idx+1:]
		if ev, ok := p.acceptLine(line); ok {
			out = append(out, ev)
		}
	}
	return out
}

func (p *sseParser) Finish() []sseEvent {
	var out []sseEvent
	if len(p.buf) > 0 {
		line := strings.TrimSuffix(string(p.buf), "\r")
		p.buf = nil
		if ev, ok := p.acceptLine(line); ok {
			out = append(out, ev)
		}
	}
	if ev, ok := p.flushEvent(); ok {
		out = append(out, ev)
	}
	return out
}

func (p *sseParser) acceptLine(line string) (sseEvent, bool) {
	if line == "" {
		return p.flushEvent()
	}
	if strings.HasPrefix(line, ":") {
		return sseEvent{}, false
	}
	field, value, hasColon := strings.Cut(line, ":")
	if hasColon && strings.HasPrefix(value, " ") {
		value = value[1:]
	}
	switch field {
	case "event":
		p.eventName = value
	case "data":
		p.dataLines = append(p.dataLines, value)
	}
	return sseEvent{}, false
}

func (p *sseParser) flushEvent() (sseEvent, bool) {
	if len(p.dataLines) == 0 && p.eventName == "" {
		return sseEvent{}, false
	}
	ev := sseEvent{
		Event: p.eventName,
		Data:  strings.Join(p.dataLines, "\n"),
	}
	p.eventName = ""
	p.dataLines = p.dataLines[:0]
	if ev.Data == "" {
		return sseEvent{}, false
	}
	return ev, true
}

func extractEngineTimings(obj map[string]any) *EngineTimings {
	if raw, ok := obj["timings"].(map[string]any); ok {
		return parseDirectTimings(raw)
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		return parseOMLXUsageTimings(usage)
	}
	return nil
}

func parseDirectTimings(raw map[string]any) *EngineTimings {
	et := &EngineTimings{Definition: timing.ServerDefinition}
	if def, ok := raw["definition"].(string); ok && def != "" {
		et.Definition = def
	}
	if spec, ok := raw["speculative"].(bool); ok && spec {
		et.Speculative = true
	}
	if _, hasDraft := raw["draft_n"]; hasDraft {
		et.Speculative = true
	}
	if _, hasAcc := raw["draft_n_accepted"]; hasAcc {
		et.Speculative = true
	}
	hasAny := false
	if v, ok := asNonNegInt(raw["cache_n"]); ok {
		et.CacheN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegInt(raw["prompt_n"]); ok {
		et.PromptN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegInt(raw["predicted_n"]); ok {
		et.PredictedN = int64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegFloat(raw["prompt_ms"]); ok {
		et.PromptMS = float64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegFloat(raw["predicted_ms"]); ok {
		et.PredictedMS = float64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegFloat(raw["prompt_per_second"]); ok {
		et.PromptPerSecond = float64Ptr(v)
		hasAny = true
	}
	if v, ok := asNonNegFloat(raw["predicted_per_second"]); ok {
		et.PredictedPerSecond = float64Ptr(v)
		hasAny = true
	}
	if !hasAny {
		return nil
	}
	return et
}

func parseOMLXUsageTimings(usage map[string]any) *EngineTimings {
	_, hasGenDur := usage["generation_duration"]
	_, hasGenTPS := usage["generation_tokens_per_second"]
	_, hasPromptTPS := usage["prompt_tokens_per_second"]
	if !hasGenDur && !hasGenTPS && !hasPromptTPS {
		return nil
	}
	et := &EngineTimings{Definition: timing.OMLXDefinition}
	if promptTokens, ok := asNonNegInt(usage["prompt_tokens"]); ok {
		if det, dOK := usage["prompt_tokens_details"].(map[string]any); dOK {
			if c, cOK := asNonNegInt(det["cached_tokens"]); cOK {
				et.CacheN = int64Ptr(c)
				et.PromptN = int64Ptr(max(promptTokens-c, 0))
			}
		}
	}
	if comp, ok := asNonNegInt(usage["completion_tokens"]); ok {
		et.PredictedN = int64Ptr(comp)
	}
	if v, ok := asNonNegFloat(usage["prompt_eval_duration"]); ok {
		et.PromptMS = float64Ptr(v * 1000.0)
	}
	if v, ok := asNonNegFloat(usage["generation_duration"]); ok {
		et.PredictedMS = float64Ptr(v * 1000.0)
	}
	if v, ok := asNonNegFloat(usage["prompt_tokens_per_second"]); ok {
		et.PromptPerSecond = float64Ptr(v)
	}
	if v, ok := asNonNegFloat(usage["generation_tokens_per_second"]); ok {
		et.PredictedPerSecond = float64Ptr(v)
	}
	return et
}

func isValidJSONObject(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return false
	}
	var trailing any
	return dec.Decode(&trailing) == io.EOF
}

func decodeJSONMap(raw []byte) (map[string]any, bool) {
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

func firstNonNegInt(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := asNonNegInt(m[k]); ok {
			return v, true
		}
	}
	return 0, false
}

func asNonNegInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), n >= 0
	case int64:
		return n, n >= 0
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return 0, false
		}
		iv, err := strconv.ParseInt(s, 10, 64)
		return iv, err == nil && iv >= 0
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || math.Trunc(n) != n {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func asNonNegFloat(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int64:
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

func appendTurnJSONL(path string, rec TurnRecord) error {
	if path == "" {
		return nil
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
