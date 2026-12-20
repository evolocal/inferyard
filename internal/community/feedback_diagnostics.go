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
		Context:       sanitizeFeedbackMap(in.Context, 0),
		RecentEvents:  sanitizeOrderedStringList(in.RecentEvents, 40, 220),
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
	clearFeedbackOverflow(p, MaxFeedbackBodyBytes, p.Diagnostics)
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
	gpus := extractFeedbackGPUs(hw["gpu"])
	label := buildFeedbackHardwareLabel(gpus, cpu, memGB)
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

func extractFeedbackGPUs(raw any) []string {
	gpuMap, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	var gpus []string
	seen := map[string]struct{}{}
	for _, dev := range mapSliceValue(gpuMap["devices"]) {
		name := mapStringValue(dev["name"])
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		gpus = append(gpus, name)
	}
	return gpus
}

func buildFeedbackHardwareLabel(gpus []string, cpu string, memGB int) string {
	var parts []string
	if len(gpus) > 0 {
		parts = append(parts, gpus[0])
	}
	if cpu != "" && shouldIncludeCPUInLabel(parts, cpu) {
		parts = append(parts, cpu)
	}
	if memGB > 0 {
		parts = append(parts, fmt.Sprintf("%dGB", memGB))
	}
	return truncateRunes(strings.Join(parts, " · "), MaxFeedbackHardwareLabelRunes)
}

func shouldIncludeCPUInLabel(parts []string, cpu string) bool {
	if len(parts) == 0 {
		return true
	}
	firstLower := strings.ToLower(parts[0])
	cpuLower := strings.ToLower(cpu)
	return !strings.Contains(firstLower, cpuLower) && !strings.Contains(cpuLower, firstLower)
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
	case bool, int, int32, int64, uint, uint32, uint64, json.Number:
		return x, true
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, false
		}
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		return x, true
	case map[string]any:
		m := sanitizeFeedbackMap(x, depth)
		return m, len(m) > 0
	case map[string]string:
		return sanitizeFeedbackStringMap(x, depth)
	case []string:
		return sanitizeFeedbackStringSlice(x)
	case []any:
		return sanitizeFeedbackAnySlice(x, depth)
	default:
		return redaction.SanitizeFeedbackText(fmt.Sprint(v), maxFeedbackDetailString, true), true
	}
}

func sanitizeFeedbackStringMap(in map[string]string, depth int) (map[string]any, bool) {
	conv := make(map[string]any, len(in))
	for k, val := range in {
		conv[k] = val
	}
	m := sanitizeFeedbackMap(conv, depth)
	return m, len(m) > 0
}

func sanitizeFeedbackStringSlice(in []string) ([]string, bool) {
	limit := min(len(in), maxFeedbackDetailItems)
	out := make([]string, 0, limit)
	for i := range limit {
		out = append(out, redaction.SanitizeFeedbackText(in[i], maxFeedbackDetailString, !strings.Contains(in[i], "\n")))
	}
	return out, len(out) > 0
}

func sanitizeFeedbackAnySlice(in []any, depth int) ([]any, bool) {
	limit := min(len(in), maxFeedbackDetailItems)
	out := make([]any, 0, limit)
	for i := range limit {
		if item, ok := sanitizeFeedbackValue(in[i], depth+1); ok {
			out = append(out, item)
		}
	}
	return out, len(out) > 0
}

func sanitizeOrderedStringList(items []string, maxItems, maxRunes int) []string {
	if len(items) == 0 || maxItems <= 0 {
		return nil
	}
	start := 0
	if len(items) > maxItems {
		start = len(items) - maxItems
	}
	out := make([]string, 0, len(items)-start)
	for _, raw := range items[start:] {
		clean := redaction.SanitizeFeedbackText(raw, maxRunes, true)
		if clean == "" {
			continue
		}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func boundDiagnosticsBytes(diag *FeedbackDiagnostics, maxBytes int) {
	if diag == nil || maxBytes <= 0 {
		return
	}
	raw, err := json.Marshal(diag)
	if err != nil || len(raw) <= maxBytes {
		return
	}
	raw, ok := trimDiagnosticsLogTail(diag, raw, maxBytes)
	if !ok || len(raw) <= maxBytes {
		return
	}
	raw, ok = trimDiagnosticsRecentEvents(diag, raw, maxBytes)
	if !ok || len(raw) <= maxBytes {
		return
	}
	trimDiagnosticsErrorDetails(diag, raw, maxBytes)
	clearFeedbackOverflow(diag, maxBytes, diag)
}

func clearFeedbackOverflow(root any, maxBytes int, diag *FeedbackDiagnostics) {
	if diag == nil {
		return
	}
	for _, clear := range []func(){
		func() { diag.LogTail = "" },
		func() { diag.RecentEvents = nil },
		func() { diag.ErrorDetails = nil },
		func() { diag.Context = nil },
		func() { diag.Limitations = nil },
		func() { diag.GPUs = nil },
		func() { diag.ErrorHeadline = "" },
	} {
		after, err := json.Marshal(root)
		if err != nil || len(after) <= maxBytes {
			return
		}
		clear()
	}
}

func trimDiagnosticsRecentEvents(diag *FeedbackDiagnostics, raw []byte, maxBytes int) ([]byte, bool) {
	for len(diag.RecentEvents) > 0 && len(raw) > maxBytes {
		drop := max(1, len(diag.RecentEvents)/4)
		if drop >= len(diag.RecentEvents) {
			diag.RecentEvents = nil
		} else {
			diag.RecentEvents = diag.RecentEvents[drop:]
		}
		var err error
		raw, err = json.Marshal(diag)
		if err != nil {
			return nil, false
		}
	}
	return raw, true
}

func trimDiagnosticsLogTail(diag *FeedbackDiagnostics, raw []byte, maxBytes int) ([]byte, bool) {
	for diag.LogTail != "" && len(raw) > maxBytes {
		over := len(raw) - maxBytes
		runes := []rune(diag.LogTail)
		drop := max(over, len(runes)/4)
		if drop >= len(runes) {
			diag.LogTail = ""
		} else {
			diag.LogTail = string(runes[drop:])
		}
		var err error
		raw, err = json.Marshal(diag)
		if err != nil {
			return nil, false
		}
	}
	return raw, true
}

func trimDiagnosticsErrorDetails(diag *FeedbackDiagnostics, raw []byte, maxBytes int) {
	for len(diag.ErrorDetails) > 0 && len(raw) > maxBytes {
		delete(diag.ErrorDetails, largestErrorDetailKey(diag.ErrorDetails))
		if len(diag.ErrorDetails) == 0 {
			diag.ErrorDetails = nil
		}
		var err error
		raw, err = json.Marshal(diag)
		if err != nil {
			return
		}
	}
}

func largestErrorDetailKey(details map[string]any) string {
	type kvSize struct {
		key  string
		size int
	}
	sized := make([]kvSize, 0, len(details))
	for k, v := range details {
		b, _ := json.Marshal(v)
		sized = append(sized, kvSize{key: k, size: len(k) + len(b)})
	}
	sort.Slice(sized, func(i, j int) bool {
		if sized[i].size != sized[j].size {
			return sized[i].size > sized[j].size
		}
		return sized[i].key < sized[j].key
	})
	return sized[0].key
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
		return finiteFloatToInt64(x)
	case json.Number:
		return parseJSONNumberInt64(x)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

func finiteFloatToInt64(f float64) (int64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return int64(f), true
}

func parseJSONNumberInt64(x json.Number) (int64, bool) {
	if n, err := x.Int64(); err == nil {
		return n, true
	}
	f, err := x.Float64()
	if err != nil {
		return 0, false
	}
	return finiteFloatToInt64(f)
}
