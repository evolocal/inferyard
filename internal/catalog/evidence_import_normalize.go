package catalog

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/bundles"
)

var (
	validEvidenceBackends = map[string]bool{
		"metal": true, "cuda": true, "hip": true, "cpu": true,
	}
	evidenceBackendAliases = map[string]string{
		"rocm": "hip",
	}
	validEvidenceEngines = map[string]bool{
		"llama-cpp": true, "mlx-lm": true, "vllm": true, "omlx": true,
		"ninfer": true, "strata": true, "strata-poly": true,
	}
	evidenceEngineAliases = map[string]string{
		"llama-cpp":             "llama-cpp",
		"llama.cpp":             "llama-cpp",
		"llama_cpp":             "llama-cpp",
		"llama_server_v1":       "llama-cpp",
		"prism_llama_server_v1": "llama-cpp",
		"llama_cpp_b11146_v1":   "llama-cpp",
		"ik-llama":              "llama-cpp",
		"mlx-lm":                "mlx-lm",
		"mlx_lm":                "mlx-lm",
		"mlx_lm_v1":             "mlx-lm",
		"vllm":                  "vllm",
		"vllm-metal":            "vllm",
		"vllm_v1":               "vllm",
		"omlx":                  "omlx",
		"omlx_v1":               "omlx",
		"ninfer":                "ninfer",
		"strata":                "strata",
		"polystrata":            "strata-poly",
		"strata-poly":           "strata-poly",
	}
)

func optInt64(v any) *int64 {
	switch x := v.(type) {
	case bool:
		return nil
	case int:
		n := int64(x)
		return &n
	case int64:
		n := x
		return &n
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		n := int64(x)
		return &n
	case json.Number:
		if n, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return &n
		}
		if f, err := strconv.ParseFloat(string(x), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			n := int64(f)
			return &n
		}
		return nil
	default:
		return nil
	}
}

func optPosFloat64(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case bool:
		return nil
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case float64:
		f = x
	case json.Number:
		parsed, err := strconv.ParseFloat(string(x), 64)
		if err != nil {
			return nil
		}
		f = parsed
	default:
		return nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return nil
	}
	return &f
}

func firstTrimmedStr(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func firstTrimmedStrDefault(defaultVal string, values ...any) string {
	if s := firstTrimmedStr(values...); s != "" {
		return s
	}
	return defaultVal
}

// EvidenceSuiteVersion resolves the bundle name or ID in a Studio report label.
func EvidenceSuiteVersion(label string) (string, string) {
	base, version, _ := strings.Cut(label, "·")
	entry := bundles.CatalogEntry(strings.TrimSpace(base))
	name, _ := entry["name"].(string)
	return strings.TrimSpace(name), strings.TrimSpace(version)
}

func defaultBundleVersion(suite string) string {
	_, _, doc, err := bundles.ResolveSpec(suite)
	if err != nil || doc == nil {
		return ""
	}
	return firstTrimmedStr(doc["version"])
}

func normalizeEvidenceEngine(candidates ...any) string {
	for _, raw := range candidates {
		if raw == nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
		if key == "" {
			continue
		}
		if mapped, ok := evidenceEngineAliases[key]; ok {
			return mapped
		}
		if validEvidenceEngines[key] {
			return key
		}
	}
	return ""
}

func resolveEvidenceBackend(raw any, engine string) string {
	text := ""
	if raw != nil {
		text = strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
	}
	if alias, ok := evidenceBackendAliases[text]; ok {
		text = alias
	}
	if validEvidenceBackends[text] {
		return text
	}
	if engine == "mlx-lm" || engine == "omlx" {
		return "metal"
	}
	return ""
}

func normalizeReasoningMode(candidates ...any) string {
	for _, raw := range candidates {
		if raw == nil {
			continue
		}
		t := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
		if t == "off" || t == "on" {
			return t
		}
	}
	return ""
}

func extractEvidenceSpeed(record map[string]any) (*float64, string) {
	customMetric := firstTrimmedStrDefault("output_tps", record["speed_metric"])
	candidates := []struct {
		key    string
		metric string
	}{
		{"decode_tokens_per_second", "decode_tps"},
		{"decode_tps", "decode_tps"},
		{"output_tokens_per_second", "output_tps"},
		{"output_tps", "output_tps"},
		{"speed_tps", customMetric},
		{"tokens_per_second", "output_tps"},
	}
	for _, c := range candidates {
		if val := optPosFloat64(record[c.key]); val != nil {
			norm := "output_tps"
			if c.metric == "decode_tps" || c.metric == "output_tps" {
				norm = c.metric
			}
			return val, norm
		}
	}
	return nil, "output_tps"
}

func validEvidenceMetrics(passed, total any, speed *float64) (int64, int64, float64, bool) {
	p := optInt64(passed)
	t := optInt64(total)
	if p == nil || t == nil || *t <= 0 || speed == nil {
		return 0, 0, 0, false
	}
	return *p, *t, *speed, true
}

func buildEvidenceRecord(
	artifactID string,
	passed, total int64,
	speed float64,
	fields map[string]any,
	now time.Time,
) extractedEvidenceRecord {
	entry := make(map[string]any, len(fields)+5)
	for k, v := range fields {
		entry[k] = v
	}
	entry["passed"] = passed
	entry["total"] = total
	entry["pass_rate"] = math.RoundToEven((float64(passed)/float64(total))*10000) / 10000
	entry["speed_tps"] = math.RoundToEven(speed*100) / 100
	entry["measured_at"] = now.UTC().Format("2006-01-02T15:04:05.999999+00:00")
	return extractedEvidenceRecord{artifactID: artifactID, entry: entry}
}

func isTruthyAny(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	default:
		return true
	}
}

func pyOrOptInt64(a, b *int64) any {
	if a != nil && *a != 0 {
		return *a
	}
	if b != nil {
		return *b
	}
	return nil
}
