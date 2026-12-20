package platforms

import (
	"encoding/json"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	GIB                     int64 = 1024 * 1024 * 1024
	MIB                     int64 = 1024 * 1024
	GPUReserve              int64 = GIB
	MinAvailableMemoryBytes int64 = 256 * MIB

	StarterDefinition = "starter-recommendation.v1"
	PreflightKind     = "device_preflight.v1"
	PowerPolicySource = "macos.iokit.power-policy.v1"
)

type (
	// InspectDeviceOptions configures InspectDevice.
	InspectDeviceOptions struct {
		ModelsRoots                 []string
		NoModelsRoots               bool
		DiskPath, ModelPath, OutDir string
		OnPreliminary               func(details map[string]any)
		PreScannedModels            []map[string]any
		ModelCache                  GGUFMetaStore
	}
	// DeviceCheckExecution holds the structured command result for device-check.
	DeviceCheckExecution struct {
		ExitCode                          int
		Status, Completeness, EvidenceDir string
		Limitations                       []string
		Details                           map[string]any
	}
)

var versionPartRE = regexp.MustCompile(`\d+`)

// PlatformName returns "Darwin", "Linux", or "Windows".
func PlatformName() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	case "":
		return ""
	default:
		return strings.ToUpper(runtime.GOOS[:1]) + runtime.GOOS[1:]
	}
}

// PlatformCapabilities reports high-level host platform support flags.
func PlatformCapabilities(system string) map[string]any {
	return map[string]any{
		"device_inspection":      system == "Darwin" || system == "Linux" || system == "Windows",
		"live_single_run":        system == "Linux" || system == "Windows" || system == "Darwin",
		"live_experiments":       system == "Linux" || system == "Darwin",
		"metal_backend_verified": false,
	}
}

func nowISO() string      { return time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00") }
func ptrOf[T any](v T) *T { return &v }
func ptrVal[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
func asString(v any) string      { s, _ := v.(string); return s }
func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asBoolPtr(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func stringSet(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func parseVersion(raw any, limit int) []int {
	s, ok := raw.(string)
	if !ok {
		return nil
	}
	parts := versionPartRE.FindAllString(strings.TrimSpace(s), limit)
	if len(parts) == 0 {
		return nil
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func strictInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
	case json.Number:
		if !strings.ContainsAny(string(x), ".eE") {
			n, err := strconv.ParseInt(string(x), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func validBytes(v any) (int64, bool) { n, ok := strictInt(v); return n, ok && n >= 0 }

func asInt64Default(v any, def int64) int64 {
	if n, ok := strictInt(v); ok {
		return n
	}
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return int64(x)
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
	}
	return def
}

func asFloat64Default(v any, def float64) float64 {
	switch x := v.(type) {
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return x
		}
	case float32:
		if f := float64(x); !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		if f, err := strconv.ParseFloat(string(x), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	}
	return def
}

func asMapSlice(v any) []map[string]any {
	if xs, ok := v.([]map[string]any); ok {
		return xs
	}
	if xs, ok := v.([]any); ok {
		out := make([]map[string]any, 0, len(xs))
		for _, item := range xs {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func asStringSlice(v any) []string {
	if xs, ok := v.([]string); ok {
		return xs
	}
	if xs, ok := v.([]any); ok {
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func dedupeStrings(items []string) []string {
	seen, out := make(map[string]bool, len(items)), make([]string, 0, len(items))
	for _, s := range items {
		if !seen[s] {
			seen[s], out = true, append(out, s)
		}
	}
	return out
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, m := range x {
			out[i] = cloneMap(m)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneAny(item)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	case map[string][]string:
		out := make(map[string][]string, len(x))
		for k, s := range x {
			out[k] = append([]string(nil), s...)
		}
		return out
	default:
		return v
	}
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}
