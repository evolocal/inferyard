package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"os"
	"path"
	"path/filepath"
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
	if e.Reason != "" {
		return e.Reason
	}
	return fmt.Sprintf("preparation_error (code %d)", e.Code)
}

func newPreparationError(reason string) *PreparationError { return &PreparationError{Code: 2, Reason: reason} }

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

func requireInput(value any, artifact string) error {
	err := evidence.RequireCore(value, artifact)
	var ev *evidence.EvidenceError
	if errors.As(err, &ev) {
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

func isDirectoryFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.DirectoryModel
	}
	return family == "mlx-lm" || family == "vllm" || family == "omlx"
}

func isLabAdapter(adapter string) bool     { return adapter == "kvmem" || adapter == "ninfer" }
func IsLocalConfig(cfg map[string]any) bool { return evidence.IsLocalConfig(cfg) }

var (
	hex64Re        = regexp.MustCompile(`^[a-f0-9]{64}$`)
	identifierRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	fieldNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	arrayIndexRe   = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)
	winDriveAbsRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	winUNCAbsRe    = regexp.MustCompile(`^(?:\\\\|//)[^\\/]+[\\/][^\\/]+`)
	stateDirEnvVar = "INFERYARD_NODE_STATE_DIR"
)

func stringVal(v any) string             { s, _ := v.(string); return s }
func isHex64(v any) bool                 { s, ok := v.(string); return ok && hex64Re.MatchString(s) }
func asMap(v any) (map[string]any, bool) { m, ok := v.(map[string]any); return m, ok && m != nil }

func isStrictInt(v any) bool {
	switch n := v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case *big.Int:
		return n != nil
	case json.Number:
		if s := string(n); !strings.ContainsAny(s, ".eE") {
			_, ok := new(big.Int).SetString(s, 10)
			return ok
		}
	}
	return false
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), uint64(n) <= math.MaxInt64
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), n <= math.MaxInt64
	case *big.Int:
		if n != nil && n.IsInt64() {
			return n.Int64(), true
		}
	case json.Number:
		if !strings.ContainsAny(string(n), ".eE") {
			i, err := strconv.ParseInt(string(n), 10, 64)
			return i, err == nil
		}
	}
	return 0, false
}

func asFloat64(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case int32:
		f = float64(n)
	case uint64:
		f = float64(n)
	case float64:
		f = n
	case float32:
		f = float64(n)
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(string(n), 64); err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func asSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, s != nil
	case []string:
		return stringSliceToAny(s), true
	case []map[string]any:
		out := make([]any, len(s))
		for i, item := range s {
			out[i] = item
		}
		return out, true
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
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func hasExactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func deepCopyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCopyMap(val)
	case []any:
		if val == nil {
			return nil
		}
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = deepCopyValue(item)
		}
		return out
	case []string:
		return slices.Clone(val)
	case []map[string]any:
		if val == nil {
			return nil
		}
		out := make([]map[string]any, len(val))
		for i, item := range val {
			out[i] = deepCopyMap(item)
		}
		return out
	}
	return v
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

type pyNum struct {
	isFloat bool
	i       int64
	f       float64
}

func toPyNum(v any) (pyNum, bool) {
	if iv, ok := asInt64(v); ok {
		return pyNum{i: iv, f: float64(iv)}, true
	}
	if fv, ok := asFloat64(v); ok {
		return pyNum{isFloat: true, f: fv}, true
	}
	return pyNum{}, false
}

func (n pyNum) toAny() any {
	if n.isFloat {
		return n.f
	}
	return n.i
}

func addPyNum(a, b pyNum) pyNum {
	if !a.isFloat && !b.isFloat {
		return pyNum{i: a.i + b.i, f: float64(a.i + b.i)}
	}
	return pyNum{isFloat: true, f: a.f + b.f}
}

func mulPyNum(a, b pyNum) pyNum {
	if !a.isFloat && !b.isFloat {
		return pyNum{i: a.i * b.i, f: float64(a.i * b.i)}
	}
	return pyNum{isFloat: true, f: a.f * b.f}
}

func mathIsClose(a, b float64) bool {
	return a == b || (!math.IsNaN(a) && !math.IsNaN(b) && !math.IsInf(a, 0) && !math.IsInf(b, 0) && math.Abs(a-b) <= 1e-9*max(math.Abs(a), math.Abs(b)))
}

func isWindowsAbsPath(raw string) bool {
	return raw != "" && (winDriveAbsRe.MatchString(raw) || winUNCAbsRe.MatchString(raw))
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
	var segs []string
	for _, seg := range strings.Split(rest, `\`) {
		if seg != "" && seg != "." {
			segs = append(segs, seg)
		}
	}
	return prefix + strings.Join(segs, `\`)
}

func isAbsolutePath(raw string) bool {
	if strings.HasPrefix(raw, "/") {
		return path.Clean(raw) == raw && !slices.Contains(strings.Split(raw, "/"), "..")
	}
	return isWindowsAbsPath(raw) && !slices.Contains(strings.Split(strings.ReplaceAll(raw, "/", `\`), `\`), "..")
}

func pathSuffixLower(raw string, windows bool) string {
	s := raw
	if windows {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	base := path.Base(strings.TrimRight(s, "/"))
	if idx := strings.LastIndexByte(base, '.'); idx > 0 && base != ".." && strings.Trim(base[:idx], ".") != "" {
		return strings.ToLower(base[idx:])
	}
	return ""
}

func resolvePath(p string) (string, error)            { return evidence.ResolvePath(p) }
func resolveFrom(baseDir, raw string) (string, error) { return evidence.ResolvePath(evidence.JoinRaw(baseDir, raw)) }

func isWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func expandHomePath(raw string) (string, error) {
	if raw != "~" && !strings.HasPrefix(raw, "~/") && !strings.HasPrefix(raw, `~\`) {
		return raw, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if raw == "~" {
		return home, nil
	}
	return evidence.JoinRaw(home, raw[2:]), nil
}

func resolveDefaultStateDir() (string, error) {
	raw := strings.TrimSpace(os.Getenv(stateDirEnvVar))
	if raw == "" {
		raw = "~/.inferyard/node"
	}
	expanded, err := expandHomePath(raw)
	if err != nil {
		return "", fmt.Errorf("resolve user home dir: %w", err)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve absolute state dir: %w", err)
	}
	return filepath.Clean(abs), nil
}
