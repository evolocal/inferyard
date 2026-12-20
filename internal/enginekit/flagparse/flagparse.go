// Package flagparse provides engine-agnostic CLI flag extraction, bounded JSON
// config loading, byte-size formatting, and startup log regex helpers shared by
// isolated engine drivers.
package flagparse

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// StartupLogTruncatedSep separates head and tail slices in truncated startup logs.
const StartupLogTruncatedSep = "\n...\n"

// ExtractFlagTable extracts requested flag values from args into out according
// to flagMap (canonical key -> CLI flag aliases), matching InferYard evidence
// extraction semantics (bareBoolFlags and pureBoolFlags normalize to "on", and
// negative numeric values such as -1 are accepted as flag arguments).
func ExtractFlagTable(
	args []string,
	table map[string][]string,
	bareBoolFlags map[string]bool,
	pureBoolFlags map[string]bool,
	out map[string]string,
) {
	flagToKey := make(map[string]string, len(table)*2)
	for key, flags := range table {
		for _, fl := range flags {
			flagToKey[fl] = key
		}
	}
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		flag, inline, hasEq := strings.Cut(raw, "=")
		key, ok := flagToKey[flag]
		if !ok {
			continue
		}
		if hasEq {
			if inline != "" {
				out[key] = inline
			}
			continue
		}
		if pureBoolFlags[flag] {
			out[key] = "on"
			continue
		}
		if i+1 < len(args) && (!strings.HasPrefix(args[i+1], "-") || isNumericFlagVal(args[i+1])) {
			i++
			out[key] = strings.TrimSpace(args[i])
			continue
		}
		if bareBoolFlags[flag] {
			out[key] = "on"
		}
	}
}

func isNumericFlagVal(s string) bool {
	return len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9'
}

// PathBasename returns the final cross-platform path segment of raw.
func PathBasename(raw string) string {
	return filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
}

// ParsePositiveIntString validates s as a strictly positive decimal integer.
func ParsePositiveIntString(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n <= 0 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

// NormalizeBoolToggle normalizes boolean toggle strings to on/off/auto.
func NormalizeBoolToggle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "enabled", "yes":
		return "on"
	case "0", "false", "off", "disabled", "no":
		return "off"
	case "auto":
		return "auto"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// NormalizeSpecTypeList normalizes a comma-separated speculative type list.
func NormalizeSpecTypeList(raw string) string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

// ParseByteSize parses human-readable byte sizes (e.g. "16GB", "10 GiB").
func ParseByteSize(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	units := []struct {
		suffix string
		mult   float64
	}{
		{"TIB", 1024 * 1024 * 1024 * 1024},
		{"GIB", 1024 * 1024 * 1024},
		{"MIB", 1024 * 1024},
		{"KIB", 1024},
		{"TB", 1024 * 1024 * 1024 * 1024},
		{"GB", 1024 * 1024 * 1024},
		{"MB", 1024 * 1024},
		{"KB", 1024},
		{"B", 1},
	}
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			numStr := strings.TrimSpace(s[:len(s)-len(u.suffix)])
			v, err := strconv.ParseFloat(numStr, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				return 0, false
			}
			return v * u.mult, true
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// ParseGigabytes parses gigabyte strings (e.g. "24", "24GB", "24 GiB", "24G").
func ParseGigabytes(raw string) (float64, bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(raw), " ", ""))
	if s == "" {
		return 0, false
	}
	for _, suf := range []string{"GIB", "GB", "G"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(s[:len(s)-len(suf)])
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

// FormatGiBFromBytes formats bytes as GiB rounded to 2 decimal places.
func FormatGiBFromBytes(b int64) string {
	gb := float64(b) / (1024 * 1024 * 1024)
	rounded := math.Round(gb*100) / 100
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

// AsInt64 converts common JSON-decoded integer values to int64.
func AsInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		i := int64(x)
		if float64(i) == x {
			return i, true
		}
		return 0, false
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		return 0, false
	default:
		return 0, false
	}
}

// AsPosInt converts v to a strictly positive int64.
func AsPosInt(v any) (int64, bool) {
	n, ok := AsInt64(v)
	return n, ok && n > 0
}

// AsMap unwraps a non-nil map[string]any.
func AsMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok && m != nil
}

// AsSlice unwraps a []any slice.
func AsSlice(v any) ([]any, bool) {
	s, ok := v.([]any)
	return s, ok
}

// DecodeEndpointJSON extracts and decodes the JSON object body of an endpoint
// observation record (with json.Number preserved). Records not marked
// available=true are ignored.
func DecodeEndpointJSON(endpoint any) map[string]any {
	rec, ok := AsMap(endpoint)
	if !ok || rec["available"] != true {
		return nil
	}
	if bodyMap, ok := AsMap(rec["body"]); ok {
		return bodyMap
	}
	raw, ok := rec["body"].(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil
	}
	return parsed
}

// ReadBoundedJSONObject reads a regular non-symlink JSON object file up to maxBytes.
func ReadBoundedJSONObject(filePath string, maxBytes int64) map[string]any {
	if strings.TrimSpace(filePath) == "" || maxBytes <= 0 {
		return nil
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > maxBytes {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil
	}
	return parsed
}

// LastSubmatch returns capture group 1 of the final match of re in text.
func LastSubmatch(re *regexp.Regexp, text string) string {
	matches := re.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return ""
	}
	last := matches[len(matches)-1]
	if len(last) < 2 {
		return ""
	}
	return strings.TrimSpace(last[1])
}
