package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/big"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const (
	MaxDocumentBytes            = 16 * 1024 * 1024
	SchemaVersion               = evidence.SchemaVersion
	LocalAdapter                = evidence.LocalAdapter
	LocalConfigDefinition       = evidence.LocalConfigDefinition
	LocalObservationDefinition  = evidence.LocalObservationDefinition
	LocalRuntimeDefinition      = "local-engine-runtime.v1"
	LocalInstallationDefinition = "local-engine-installation.v1"
	LocalDescriptionDefinition  = "local-engine-description.v2"
	LegacyDescriptionDefinition = "engine-description.v1"
	FixedOutputMode             = "strict_fixed_length"
	UpstreamDefaultContext      = 4096
)

type PreparationError struct {
	Code   int
	Reason string
}

func (e *PreparationError) Error() string {
	if e == nil {
		return ""
	}
	return cmp.Or(e.Reason, fmt.Sprintf("preparation_error (code %d)", e.Code))
}

type LoadedConfig struct {
	Source              string
	Config              map[string]any
	Bundle              map[string]any
	SourceData          []byte
	SourceMediaType     string
	SourceMissingReason string
}

type FrozenPlan struct {
	Plan      map[string]any
	Workloads map[string]*LoadedConfig
	Artifacts map[string][]byte
}

var (
	hex64Re        = regexp.MustCompile(`^[a-f0-9]{64}$`)
	identifierRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	fieldNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	arrayIndexRe   = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)
	winDriveAbsRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	winUNCAbsRe    = regexp.MustCompile(`^(?:\\\\|//)[^\\/]+[\\/][^\\/]+`)
	stateDirEnvVar = "INFERYARD_NODE_STATE_DIR"
)

func newPreparationError(reason string) *PreparationError { return &PreparationError{2, reason} }
func pfErr(code string) error                             { return &evidence.PreflightError{Code: code} }
func planContractErr(field, reason string) error {
	return &evidence.ContractError{Field: field, Reason: reason}
}
func isLabAdapter(adapter string) bool                { return adapter == "kvmem" || adapter == "ninfer" }
func IsLocalConfig(cfg map[string]any) bool           { return evidence.IsLocalConfig(cfg) }
func stringVal(v any) string                          { s, _ := v.(string); return s }
func strAt(m map[string]any, k string) string         { s, _ := m[k].(string); return s }
func strTrim(m map[string]any, k string) string       { return strings.TrimSpace(strAt(m, k)) }
func intAt(m map[string]any, k string) int64          { n, _ := asInt64(m[k]); return n }
func floatAt(m map[string]any, k string) float64      { f, _ := asFloat64(m[k]); return f }
func isBoolVal(v any) bool                            { _, ok := v.(bool); return ok }
func isNonEmpty(v any) bool                           { s, ok := v.(string); return ok && s != "" }
func isIdent(v any) bool                              { s, ok := v.(string); return ok && identifierRe.MatchString(s) }
func isHex64(v any) bool                              { s, ok := v.(string); return ok && hex64Re.MatchString(s) }
func asMap(v any) (map[string]any, bool)              { m, ok := v.(map[string]any); return m, ok && m != nil }
func mapAt(m map[string]any, k string) map[string]any { return asMapOrEmpty(m[k]) }
func resolvePath(p string) (string, error)            { return evidence.ResolvePath(p) }
func resolveFrom(baseDir, raw string) (string, error) {
	return evidence.ResolvePath(evidence.JoinRaw(baseDir, raw))
}
func isWindowsAbsPath(raw string) bool {
	return raw != "" && (winDriveAbsRe.MatchString(raw) || winUNCAbsRe.MatchString(raw))
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func asMapOrEmpty(v any) map[string]any {
	if m, ok := asMap(v); ok {
		return m
	}
	return map[string]any{}
}

func requireInput(value any, artifact string) error {
	err := evidence.RequireCore(value, artifact)
	if _, ok := errors.AsType[*evidence.EvidenceError](err); ok {
		return planContractErr(artifact, "invalid schema version")
	}
	return err
}

func isStrataFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func wordSet(s string) map[string]bool {
	words := strings.Fields(s)
	out := make(map[string]bool, len(words))
	for _, w := range words {
		out[w] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func mapSlice[T, U any](in []T, fn func(T) U) []U {
	if in == nil {
		return nil
	}
	out := make([]U, len(in))
	for i, x := range in {
		out[i] = fn(x)
	}
	return out
}

func isStrictInt(v any) bool {
	if _, ok := asInt64(v); ok {
		return true
	}
	if bi, ok := v.(*big.Int); ok {
		return bi != nil
	}
	if n, ok := v.(json.Number); ok {
		_, parsed := new(big.Int).SetString(string(n), 10)
		return !strings.ContainsAny(string(n), ".eE") && parsed
	}
	rv := reflect.ValueOf(v)
	return rv.IsValid() && rv.CanUint()
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case *big.Int:
		if n != nil && n.IsInt64() {
			return n.Int64(), true
		}
		return 0, false
	case json.Number:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, !strings.ContainsAny(string(n), ".eE") && err == nil
	}
	if rv := reflect.ValueOf(v); rv.IsValid() {
		if rv.CanInt() {
			return rv.Int(), true
		}
		if rv.CanUint() {
			return int64(rv.Uint()), rv.Uint() <= math.MaxInt64
		}
	}
	return 0, false
}

func asFloat64(v any) (float64, bool) {
	if i, ok := asInt64(v); ok {
		return float64(i), true
	}
	var f float64
	if n, ok := v.(json.Number); ok {
		var err error
		if f, err = strconv.ParseFloat(string(n), 64); err != nil {
			return 0, false
		}
	} else if rv := reflect.ValueOf(v); rv.IsValid() && rv.CanFloat() {
		f = rv.Float()
	} else {
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func toAnySlice[T any](ss []T) []any     { return mapSlice(ss, func(x T) any { return x }) }
func stringSliceToAny(ss []string) []any { return toAnySlice(ss) }

func asSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, s != nil
	case []string:
		return toAnySlice(s), s != nil
	case []map[string]any:
		return toAnySlice(s), s != nil
	}
	return nil, false
}

func stringSlice(v any) ([]string, bool) {
	if ss, ok := v.([]string); ok && ss != nil {
		return slices.Clone(ss), true
	}
	sl, ok := v.([]any)
	if !ok || sl == nil {
		return nil, false
	}
	out := make([]string, len(sl))
	for i, item := range sl {
		if out[i], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

func asStringMap(v any) (map[string]string, bool) {
	if sm, ok := v.(map[string]string); ok {
		return sm, sm != nil
	}
	m, ok := asMap(v)
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(m))
	for k, item := range m {
		if out[k], ok = item.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

func extractCaseIDs(bundle map[string]any) []string {
	raw, _ := asSlice(bundle["cases"])
	return mapSlice(raw, func(rc any) string { return strAt(asMapOrEmpty(rc), "case_id") })
}

func copyValue(v any, flattenMaps bool) any {
	switch val := v.(type) {
	case map[string]any:
		if val == nil {
			return nil
		}
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = copyValue(item, flattenMaps)
		}
		return out
	case []any:
		return mapSlice(val, func(x any) any { return copyValue(x, flattenMaps) })
	case []string:
		return slices.Clone(val)
	case []map[string]any:
		if flattenMaps {
			return mapSlice(val, func(x map[string]any) any { return copyValue(x, true) })
		}
		return mapSlice(val, deepCopyMap)
	}
	return v
}

func deepCopyValue(v any) any { return copyValue(v, false) }
func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return copyValue(m, false).(map[string]any)
}

type pyNum struct {
	isFloat bool
	i       int64
	f       float64
}

func pyInt(n int64) pyNum { return pyNum{i: n, f: float64(n)} }
func reqPyNum(m map[string]any, key, field string) (pyNum, error) {
	if iv, ok := asInt64(m[key]); ok {
		return pyInt(iv), nil
	}
	if fv, ok := asFloat64(m[key]); ok {
		return pyNum{isFloat: true, f: fv}, nil
	}
	return pyNum{}, planContractErr(field, "invalid type or non-finite number")
}
func (n pyNum) toAny() any {
	if n.isFloat {
		return n.f
	}
	return n.i
}
func (a pyNum) add(b pyNum) pyNum {
	if !a.isFloat && !b.isFloat {
		return pyInt(a.i + b.i)
	}
	return pyNum{isFloat: true, f: a.f + b.f}
}
func (a pyNum) mul(b pyNum) pyNum {
	if !a.isFloat && !b.isFloat {
		return pyInt(a.i * b.i)
	}
	return pyNum{isFloat: true, f: a.f * b.f}
}

func mathIsClose(a, b float64) bool {
	return a == b || (!math.IsNaN(a) && !math.IsNaN(b) && !math.IsInf(a, 0) && !math.IsInf(b, 0) && math.Abs(a-b) <= 1e-9*max(math.Abs(a), math.Abs(b)))
}

func normalizeWindowsPath(raw string) string {
	s := strings.ReplaceAll(raw, "/", `\`)
	prefix, rest := "", s
	if strings.HasPrefix(s, `\\`) {
		if parts := strings.Split(strings.TrimLeft(s, `\`), `\`); len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			prefix, rest = `\\`+parts[0]+`\`+parts[1]+`\`, strings.Join(parts[2:], `\`)
		}
	} else if len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && s[2] == '\\' {
		prefix, rest = s[:3], s[3:]
	}
	segs := slices.DeleteFunc(strings.Split(rest, `\`), func(seg string) bool { return seg == "" || seg == "." })
	return prefix + strings.Join(segs, `\`)
}

func isAbsolutePath(raw string) bool {
	if strings.HasPrefix(raw, "/") {
		return path.Clean(raw) == raw && !slices.Contains(strings.Split(raw, "/"), "..")
	}
	return isWindowsAbsPath(raw) && !slices.Contains(strings.Split(strings.ReplaceAll(raw, "/", `\`), `\`), "..")
}

func pathSuffixLower(raw string, windows bool) string {
	if windows {
		raw = strings.ReplaceAll(raw, `\`, "/")
	}
	base := path.Base(strings.TrimRight(raw, "/"))
	if idx := strings.LastIndexByte(base, '.'); idx > 0 && base != ".." && strings.Trim(base[:idx], ".") != "" {
		return strings.ToLower(base[idx:])
	}
	return ""
}

func expandHomePath(raw string) (string, error) {
	if raw != "~" && !strings.HasPrefix(raw, "~/") && !strings.HasPrefix(raw, `~\`) {
		return raw, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || raw == "~" {
		return home, err
	}
	return evidence.JoinRaw(home, raw[2:]), nil
}
