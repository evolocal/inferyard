package supervisor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/redaction"
)

// ExtractServedModel parses the first model ID from an OpenAI /v1/models JSON payload.
func ExtractServedModel(body []byte) string {
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Data) == 0 {
		return ""
	}
	return strings.TrimSpace(payload.Data[0].ID)
}

// InspectHealthPayload interprets MLX-VLM and Strata /health JSON bodies.
// When handled is false, callers should treat an HTTP 2xx /health response as ready.
func InspectHealthPayload(body []byte) (handled, ready bool, loadedModel, preloadErr string) {
	fields, ok := parseSpecializedHealthFields(body)
	if !ok {
		if len(body) >= maxProbeBodyBytes && isTruncatedSpecializedHealthBody(body) {
			return true, false, "", ""
		}
		return false, false, "", ""
	}
	if matched, ready := matchDriverRequiredHealthFields(fields); matched {
		return true, ready, "", ""
	}
	if raw, hasFailures := fields["preload_failures"]; hasFailures {
		if detail := FormatPreloadFailures(raw, defaultPreloadDetailMax); detail != "" {
			return true, false, "", detail
		}
	}
	if inProg, present, valid := jsonBoolField(fields, "preload_in_progress"); present && (!valid || inProg) {
		return true, false, "", ""
	}
	if mr, present, valid := jsonBoolField(fields, "model_ready"); present && (!valid || !mr) {
		return true, false, "", ""
	}
	return true, true, jsonStringField(fields, "loaded_model"), ""
}

func looksLikeJSONBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

func hasTruncatedHealthErrorIndicator(body []byte) bool {
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("preload_failures")) ||
		bytes.Contains(lower, []byte("preload_in_progress")) ||
		bytes.Contains(lower, []byte("model_ready")) ||
		bytes.Contains(lower, []byte("error"))
}

func isTruncatedSpecializedHealthBody(body []byte) bool {
	return looksLikeJSONBody(body) && (hasTruncatedHealthErrorIndicator(body) || bytes.Contains(bytes.ToLower(body), []byte(`"service"`)))
}

func parseSpecializedHealthFields(body []byte) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return nil, false
	}
	_, hasModelReady := fields["model_ready"]
	_, hasPreloadInProgress := fields["preload_in_progress"]
	_, hasPreloadFailures := fields["preload_failures"]
	if matched, _ := matchDriverRequiredHealthFields(fields); hasModelReady || hasPreloadInProgress || hasPreloadFailures || matched {
		return fields, true
	}
	return nil, false
}

func matchDriverRequiredHealthFields(fields map[string]json.RawMessage) (matched, ready bool) {
	svc := jsonStringField(fields, "service")
	if svc == "" {
		return false, false
	}
	for _, drv := range engine.All() {
		req := drv.Protocol().Health.RequireJSONFields
		if len(req) == 0 {
			continue
		}
		wantSvc, ok := req["service"].(string)
		if !ok || wantSvc != svc {
			continue
		}
		allOK := true
		for k, want := range req {
			if !jsonFieldMatches(fields, k, want) {
				allOK = false
				break
			}
		}
		return true, allOK
	}
	return false, false
}

func jsonFieldMatches(fields map[string]json.RawMessage, key string, want any) bool {
	switch w := want.(type) {
	case string:
		return jsonStringField(fields, key) == w
	case bool:
		val, present, valid := jsonBoolField(fields, key)
		return present && valid && val == w
	default:
		raw, ok := fields[key]
		if !ok {
			return false
		}
		var got any
		if json.Unmarshal(raw, &got) != nil {
			return false
		}
		return fmt.Sprint(got) == fmt.Sprint(w)
	}
}

func jsonBoolField(fields map[string]json.RawMessage, key string) (val, present, valid bool) {
	raw, ok := fields[key]
	if !ok {
		return false, false, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, true, false
	}
	if json.Unmarshal(trimmed, &val) != nil {
		return false, true, false
	}
	return val, true, true
}

func jsonStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// FormatPreloadFailures renders an MLX-VLM /health preload_failures value into
// a single sanitized diagnostic line, or "" when no failure is present.
func FormatPreloadFailures(raw json.RawMessage, maxLen int) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if maxLen <= 0 {
		maxLen = defaultPreloadDetailMax
	}
	var val any
	if json.Unmarshal(trimmed, &val) != nil {
		return redaction.SanitizeText(string(trimmed), maxLen, true)
	}
	switch v := val.(type) {
	case nil:
		return ""
	case bool:
		if v {
			return "preload failed"
		}
		return ""
	case float64:
		if v == 0 {
			return ""
		}
		return redaction.SanitizeText(fmt.Sprint(v), maxLen, true)
	case string:
		return redaction.SanitizeText(v, maxLen, true)
	case []any:
		return formatPreloadFailureSlice(v, maxLen)
	case map[string]any:
		return formatPreloadFailureMap(v, maxLen)
	default:
		return redaction.SanitizeText(fmt.Sprint(v), maxLen, true)
	}
}

func formatPreloadFailureItem(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
		for _, k := range []string{"error", "message", "detail", "reason"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				if m, _ := x["model"].(string); strings.TrimSpace(m) != "" {
					return strings.TrimSpace(m) + ": " + strings.TrimSpace(s)
				}
				return strings.TrimSpace(s)
			}
		}
		if raw, err := json.Marshal(x); err == nil {
			return string(raw)
		}
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func formatPreloadFailureSlice(items []any, maxLen int) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if s := formatPreloadFailureItem(item); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return redaction.SanitizeText(strings.Join(parts, "; "), maxLen, true)
}

func formatPreloadFailureMap(entries map[string]any, maxLen int) string {
	if len(entries) == 0 {
		return ""
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if s := formatPreloadFailureItem(entries[k]); s != "" {
			parts = append(parts, k+": "+s)
		} else {
			parts = append(parts, k)
		}
	}
	return redaction.SanitizeText(strings.Join(parts, "; "), maxLen, true)
}
