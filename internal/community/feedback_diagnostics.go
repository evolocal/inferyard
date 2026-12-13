package community

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/redaction"
)

const (
	maxFeedbackDetailDepth  = 6
	maxFeedbackDetailKeys   = 64
	maxFeedbackDetailItems  = 64
	maxFeedbackDetailString = 2000
)

// FeedbackHardwareSummary holds normalized hardware metadata extracted from a
// device snapshot map (used by both CLI HardwareSnapshot and Studio device.Snapshot).
type FeedbackHardwareSummary struct {
	OSVersion     string
	CPU           string
	MemoryGB      int
	GPUs          []string
	HardwareLabel string
	HardwareClass string
}

// BuildFeedbackDiagnostics redacts secrets and local home paths across all fields
// and bounds the resulting diagnostics object deterministically.
func BuildFeedbackDiagnostics(in FeedbackDiagnosticsInput) *FeedbackDiagnostics {
	client := strings.TrimSpace(in.Client)
	if !IsValidFeedbackSource(client) {
		client = FeedbackSourceCLI
	}
	osName := redaction.SanitizeFeedbackText(in.OS, 32, true)
	archName := redaction.SanitizeFeedbackText(in.Arch, 32, true)
	hwLabel := redaction.SanitizeFeedbackText(in.HardwareLabel, MaxFeedbackHardwareLabelRunes, true)
	hwClass := redaction.SanitizeFeedbackText(in.HardwareClass, MaxFeedbackHardwareClassRunes, true)
	if hwClass == "" && hwLabel != "" {
		hwClass = NormalizeHardwareClass(hwLabel)
	}
	memGB := max(in.MemoryGB, 0)
	diag := &FeedbackDiagnostics{
		SchemaVersion: FeedbackDiagnosticsSchemaVersion,
		Client:        client,
		StudioVersion: redaction.SanitizeFeedbackText(in.StudioVersion, MaxFeedbackAppVersionRunes, true),
		CLIVersion:    redaction.SanitizeFeedbackText(in.CLIVersion, MaxFeedbackAppVersionRunes, true),
		GitCommit:     redaction.SanitizeFeedbackText(in.GitCommit, 64, true),
		OS:            osName,
		Arch:          archName,
		OSVersion:     redaction.SanitizeFeedbackText(in.OSVersion, 96, true),
		HardwareLabel: hwLabel,
		HardwareClass: hwClass,
		CPU:           redaction.SanitizeFeedbackText(in.CPU, 160, true),
		MemoryGB:      memGB,
		GPUs:          sanitizeStringList(in.GPUs, 16, 160),
		ErrorCode:     redaction.SanitizeFeedbackText(in.ErrorCode, MaxFeedbackErrorCodeRunes, true),
		ErrorHeadline: redaction.SanitizeFeedbackText(in.ErrorHeadline, 300, true),
		Limitations:   sanitizeStringList(in.Limitations, 32, MaxFeedbackErrorCodeRunes),
		ErrorDetails:  sanitizeFeedbackMap(in.ErrorDetails, 0),
		LogTail:       redaction.SanitizeFeedbackText(in.LogTail, MaxFeedbackLogTailRunes, false),
	}
	boundDiagnosticsBytes(diag, maxFeedbackDiagnosticsBytes)
	return diag
}

// FitFeedbackPayload deterministically shrinks attached diagnostics (log_tail then
// error_details) when needed so the marshaled payload stays within MaxFeedbackBodyBytes.
func FitFeedbackPayload(p *FeedbackPayload) {
	if p == nil || p.Diagnostics == nil {
		return
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) <= MaxFeedbackBodyBytes {
		return
	}
	over := len(raw) - MaxFeedbackBodyBytes
	diagRaw, err := json.Marshal(p.Diagnostics)
	if err != nil {
		return
	}
	target := max(len(diagRaw)-over-64, 512)
	boundDiagnosticsBytes(p.Diagnostics, target)
	if after, err := json.Marshal(p); err == nil && len(after) > MaxFeedbackBodyBytes {
		p.Diagnostics.LogTail = ""
		p.Diagnostics.ErrorDetails = nil
	}
}

// ExtractFeedbackHardware normalizes hardware fields from either a top-level
// hardware snapshot map or a device snapshot wrapper with a nested "hardware" object.
func ExtractFeedbackHardware(raw map[string]any) FeedbackHardwareSummary {
	if len(raw) == 0 {
		return FeedbackHardwareSummary{}
	}
	hw := raw
	if nested, ok := raw["hardware"].(map[string]any); ok && len(nested) > 0 {
		hw = nested
	}
	osVer := mapStringValue(hw["os_version"])
	cpu := mapStringValue(hw["cpu_model"])
	memGB := 0
	if bytes, ok := mapInt64Value(hw["memory_total_bytes"]); ok && bytes > 0 {
		memGB = int(math.Round(float64(bytes) / float64(1<<30)))
	}
	var gpus []string
	seenGPU := map[string]struct{}{}
	if gpuMap, ok := hw["gpu"].(map[string]any); ok {
		for _, dev := range mapSliceValue(gpuMap["devices"]) {
			name := mapStringValue(dev["name"])
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, dup := seenGPU[key]; dup {
				continue
			}
			seenGPU[key] = struct{}{}
			gpus = append(gpus, name)
		}
	}
	var labelParts []string
	if len(gpus) > 0 {
		labelParts = append(labelParts, gpus[0])
	}
	if cpu != "" && (len(labelParts) == 0 ||
		(!strings.Contains(strings.ToLower(labelParts[0]), strings.ToLower(cpu)) &&
			!strings.Contains(strings.ToLower(cpu), strings.ToLower(labelParts[0])))) {
		labelParts = append(labelParts, cpu)
	}
	if memGB > 0 {
		labelParts = append(labelParts, fmt.Sprintf("%dGB", memGB))
	}
	label := truncateRunes(strings.Join(labelParts, " · "), MaxFeedbackHardwareLabelRunes)
	hwClass := ""
	if label != "" {
		hwClass = NormalizeHardwareClass(label)
	}
	return FeedbackHardwareSummary{
		OSVersion:     osVer,
		CPU:           cpu,
		MemoryGB:      memGB,
		GPUs:          gpus,
		HardwareLabel: label,
		HardwareClass: hwClass,
	}
}

func sanitizeStringList(items []string, maxItems, maxRunes int) []string {
	if len(items) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, min(len(items), maxItems))
	for _, raw := range items {
		clean := redaction.SanitizeFeedbackText(raw, maxRunes, true)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
		if len(out) >= maxItems {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeFeedbackMap(in map[string]any, depth int) map[string]any {
	if len(in) == 0 || depth > maxFeedbackDetailDepth {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		if k == "ui_error_scope" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]any, min(len(keys), maxFeedbackDetailKeys))
	for _, k := range keys {
		if len(out) >= maxFeedbackDetailKeys {
			break
		}
		cleanKey := redaction.SanitizeFeedbackText(k, 120, true)
		if cleanKey == "" {
			continue
		}
		if val, ok := sanitizeFeedbackValue(in[k], depth+1); ok {
			out[cleanKey] = val
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeFeedbackValue(v any, depth int) (any, bool) {
	if v == nil || depth > maxFeedbackDetailDepth {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		return redaction.SanitizeFeedbackText(x, maxFeedbackDetailString, !strings.Contains(x, "\n")), true
	case bool, int, int32, int64, uint, uint32, uint64, float32, float64, json.Number:
		return x, true
	case map[string]any:
		m := sanitizeFeedbackMap(x, depth)
		return m, len(m) > 0
	case map[string]string:
		conv := make(map[string]any, len(x))
		for k, val := range x {
			conv[k] = val
		}
		m := sanitizeFeedbackMap(conv, depth)
		return m, len(m) > 0
	case []string:
		limit := min(len(x), maxFeedbackDetailItems)
		out := make([]string, 0, limit)
		for i := range limit {
			out = append(out, redaction.SanitizeFeedbackText(x[i], maxFeedbackDetailString, !strings.Contains(x[i], "\n")))
		}
		return out, len(out) > 0
	case []any:
		limit := min(len(x), maxFeedbackDetailItems)
		out := make([]any, 0, limit)
		for i := range limit {
			if item, ok := sanitizeFeedbackValue(x[i], depth+1); ok {
				out = append(out, item)
			}
		}
		return out, len(out) > 0
	default:
		return redaction.SanitizeFeedbackText(fmt.Sprint(v), maxFeedbackDetailString, true), true
	}
}

func boundDiagnosticsBytes(diag *FeedbackDiagnostics, maxBytes int) {
	if diag == nil || maxBytes <= 0 {
		return
	}
	raw, err := json.Marshal(diag)
	if err != nil || len(raw) <= maxBytes {
		return
	}
	for diag.LogTail != "" && len(raw) > maxBytes {
		over := len(raw) - maxBytes
		runes := []rune(diag.LogTail)
		drop := max(over, len(runes)/4)
		if drop >= len(runes) {
			diag.LogTail = ""
		} else {
			diag.LogTail = string(runes[drop:])
		}
		raw, err = json.Marshal(diag)
		if err != nil {
			return
		}
	}
	for len(diag.ErrorDetails) > 0 && len(raw) > maxBytes {
		type kvSize struct {
			key  string
			size int
		}
		sized := make([]kvSize, 0, len(diag.ErrorDetails))
		for k, v := range diag.ErrorDetails {
			b, _ := json.Marshal(v)
			sized = append(sized, kvSize{key: k, size: len(k) + len(b)})
		}
		sort.Slice(sized, func(i, j int) bool {
			if sized[i].size != sized[j].size {
				return sized[i].size > sized[j].size
			}
			return sized[i].key < sized[j].key
		})
		delete(diag.ErrorDetails, sized[0].key)
		if len(diag.ErrorDetails) == 0 {
			diag.ErrorDetails = nil
		}
		raw, err = json.Marshal(diag)
		if err != nil {
			return
		}
	}
}

func mapStringValue(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func mapSliceValue(v any) []map[string]any {
	switch x := v.(type) {
	case []map[string]any:
		return x
	case []any:
		out := make([]map[string]any, 0, len(x))
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func mapInt64Value(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int64(x), true
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}
