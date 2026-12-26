package reporting

import (
	"encoding/json"
	"io"
	"math"
	"math/big"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

var defaultToolVersion = embedded.ToolVersion()

func ToolSourceSHA256(toolVersion string) string {
	return evidence.SHA256Bytes([]byte("inferyard:" + toolVersion))
}

func WriteFiles(outDir string, inputRoots []string, files map[string][]byte) error {
	if err := evidence.NewOutput(outDir, inputRoots); err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target, err := evidence.LocalFile(outDir, name)
		if err != nil {
			return err
		}
		if err := evidence.AtomicBytes(target, files[name]); err != nil {
			return err
		}
	}
	return nil
}

func requireOnlyFiles(root string, expected []string, reason string) error {
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != len(expected) || slices.ContainsFunc(entries, func(e os.DirEntry) bool { return !slices.Contains(expected, e.Name()) }) {
		return evidence.NewEvidenceError(reason)
	}
	return nil
}

func defaultProducer(producer map[string]any) map[string]any {
	if len(producer) > 0 {
		return producer
	}
	return map[string]any{"tool_source_sha256": ToolSourceSHA256(defaultToolVersion)}
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asString(v any) string      { s, _ := v.(string); return s }
func asBool(v any) bool          { b, _ := v.(bool); return b }
func ptr[T any](v T) *T          { return &v }

func asMapSlice(v any) []map[string]any {
	if s, ok := v.([]map[string]any); ok {
		return s
	}
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func strictInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n && n >= -math.Ldexp(1, 63) && n < math.Ldexp(1, 63) {
			return int64(n), true
		}
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			if bi, ok := new(big.Int).SetString(s, 10); ok && bi.IsInt64() {
				return bi.Int64(), true
			}
		}
	}
	return 0, false
}

func strictFiniteFloat(v any) (float64, bool) {
	if n, ok := strictInt(v); ok {
		return float64(n), true
	}
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) {
			return n, true
		}
	case float32:
		f := float64(n)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return 0, false
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, err := canonicaljson.MarshalCompact(m)
	if err != nil {
		return nil
	}
	parsed, _ := canonicaljson.ParseStrict(raw)
	out, _ := parsed.(map[string]any)
	return out
}

func toStringSlice(v any) ([]string, bool) {
	if s, ok := v.([]string); ok {
		return s, true
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(raw))
	for i, item := range raw {
		str, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = str
	}
	return out, true
}

func sortedStringSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func parseStrictJSONMap(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	if parsed, err := canonicaljson.ParseStrict([]byte(trimmed)); err == nil {
		if m, ok := parsed.(map[string]any); ok {
			return m
		}
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var fallback map[string]any
	if err := dec.Decode(&fallback); err == nil && fallback != nil {
		var trailing any
		if err := dec.Decode(&trailing); err == io.EOF {
			return fallback
		}
	}
	return nil
}

func optStrPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}
func nonEmptyStrPtr(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}
func nonNegInt64Ptr(v any) *int64 {
	if n, ok := strictInt(v); ok && n >= 0 {
		return &n
	}
	return nil
}
func reqInt64Ptr(v any) *int64 {
	if n, ok := strictInt(v); ok && n >= 0 {
		return &n
	}
	return nil
}
func optFloat64Ptr(v any) *float64 {
	if f, ok := strictFiniteFloat(v); ok {
		return &f
	}
	return nil
}
