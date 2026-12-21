package platforms

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
)

const (
	GIB, MIB, GPUReserve, MinAvailableMemoryBytes       int64 = 1024 * 1024 * 1024, 1024 * 1024, 1024 * 1024 * 1024, 256 * 1024 * 1024
	StarterDefinition, PreflightKind, PowerPolicySource       = "starter-recommendation.v1", "device_preflight.v1", "macos.iokit.power-policy.v1"
)

type (
	InspectDeviceOptions struct {
		ModelsRoots                 []string
		NoModelsRoots               bool
		DiskPath, ModelPath, OutDir string
		OnPreliminary               func(details map[string]any)
		PreScannedModels            []map[string]any
		ModelCache                  GGUFMetaStore
	}
	DeviceCheckExecution struct {
		ExitCode                          int
		Status, Completeness, EvidenceDir string
		Limitations                       []string
		Details                           map[string]any
	}
)

var versionPartRE = regexp.MustCompile(`\d+`)

func PlatformName() string {
	return pick(runtime.GOOS == "", "", strings.ToUpper(runtime.GOOS[:min(1, len(runtime.GOOS))])+runtime.GOOS[min(1, len(runtime.GOOS)):])
}
func PlatformCapabilities(system string) map[string]any {
	return map[string]any{"device_inspection": system == "Darwin" || system == "Linux" || system == "Windows", "live_single_run": system == "Linux" || system == "Windows" || system == "Darwin", "live_experiments": system == "Linux" || system == "Darwin", "metal_backend_verified": false}
}
func nowISO() string      { return time.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00") }
func ptrOf[T any](v T) *T { return &v }
func ptrVal[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func posOr[T ~int | ~int64](v, def T) T           { return pick(v > 0, v, def) }
func withMu[T any](mu *sync.Mutex, fn func() T) T { mu.Lock(); defer mu.Unlock(); return fn() }
func ctxOrBg(ctx context.Context) context.Context { return cmp.Or(ctx, context.Background()) }
func nonEmptyAny(s string) any                    { return pick[any](s != "", s, nil) }
func posAny(n int64) any                          { return pick[any](n > 0, n, nil) }
func boolDesc(a, b bool) int                      { return pick(a == b, 0, pick(a, -1, 1)) }
func asString(v any) string                       { s, _ := v.(string); return s }
func asMap(v any) map[string]any                  { m, _ := v.(map[string]any); return m }
func asBoolPtr(v any) *bool                       { b, ok := v.(bool); return pick(ok, &b, nil) }
func validBytes(v any) (int64, bool)              { n, ok := strictInt(v); return n, ok && n >= 0 }
func asMapSlice(v any) []map[string]any           { return asTypedSlice[map[string]any](v) }
func asStringSlice(v any) []string                { return asTypedSlice[string](v) }
func readTrimmedFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	return strings.TrimSpace(string(raw)), err == nil
}
func resolveOrRaw(path string) string {
	r, err := evidence.ResolvePath(path)
	return pick(err == nil && r != "", r, path)
}
func isRegFile(path string) (os.FileInfo, bool) {
	st, err := os.Stat(path)
	return st, err == nil && st.Mode().IsRegular()
}
func tryDo(err *error, fn func() error) {
	if *err == nil {
		*err = fn()
	}
}
func tryGet[T any](err *error, fn func() (T, error)) (v T) {
	if *err == nil {
		v, *err = fn()
	}
	return
}
func mapSlice[A, B any](xs []A, fn func(A) B) []B {
	out := make([]B, len(xs))
	for i, x := range xs {
		out[i] = fn(x)
	}
	return out
}
func setIf(m map[string]any, cond bool, k string, v any) {
	if cond {
		m[k] = v
	}
}
func setPtr[T any](m map[string]any, k string, p *T) {
	if p != nil {
		m[k] = *p
	}
}
func appendIf[T any](dst []T, cond bool, v T) []T {
	if cond {
		return append(dst, v)
	}
	return dst
}
func markNotReported(missing, fields map[string]any) {
	for k, v := range fields {
		setIf(missing, v == nil, k, "not_reported")
	}
}
func ensureMap(parent map[string]any, key string) map[string]any {
	if m := asMap(parent[key]); m != nil {
		return m
	}
	m := map[string]any{}
	parent[key] = m
	return m
}
func stringSet(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}
func isAllASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
func parseVersion(raw any, limit int) []int {
	s, ok := raw.(string)
	if !ok {
		return nil
	}
	parts := versionPartRE.FindAllString(strings.TrimSpace(s), limit)
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		if n, err := strconv.Atoi(p); err != nil {
			return nil
		} else {
			out = append(out, n)
		}
	}
	return pick(len(out) > 0, out, nil)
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
		return int64(x), x <= math.MaxInt64
	case json.Number:
		if !strings.ContainsAny(string(x), ".eE") {
			n, err := strconv.ParseInt(string(x), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
func asInt64Default(v any, def int64) int64 {
	if n, ok := strictInt(v); ok {
		return n
	}
	switch x := v.(type) {
	case float64:
		return pick(!math.IsNaN(x) && !math.IsInf(x, 0), int64(x), def)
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
		return pick(!math.IsNaN(x) && !math.IsInf(x, 0), x, def)
	case float32:
		f := float64(x)
		return pick(!math.IsNaN(f) && !math.IsInf(f, 0), f, def)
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
func asTypedSlice[T any](v any) []T {
	if xs, ok := v.([]T); ok {
		return xs
	}
	xs, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]T, 0, len(xs))
	for _, item := range xs {
		if x, ok := item.(T); ok {
			out = append(out, x)
		}
	}
	return out
}
func dedupeStrings(items []string) []string {
	seen, out := make(map[string]bool, len(items)), make([]string, 0, len(items))
	for _, s := range items {
		out, seen[s] = appendIf(out, !seen[s], s), true
	}
	return out
}
func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []map[string]any:
		return mapSlice(x, cloneMap)
	case []any:
		return mapSlice(x, cloneAny)
	case []string:
		return slices.Clone(x)
	case map[string][]string:
		out := maps.Clone(x)
		for k, s := range out {
			out[k] = slices.Clone(s)
		}
		return out
	}
	return v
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
