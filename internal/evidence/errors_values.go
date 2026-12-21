package evidence

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
)

const (
	SchemaVersion              = 3
	LayoutVersionV2            = 2
	PrismBuild                 = "b10743-adfffbe41"
	LocalAdapter               = "local_openai_v1"
	LocalConfigDefinition      = "local-engine-config.v1"
	LocalObservationDefinition = "local-engine-observation.v1"
)

type ContractError = bundles.ContractError

type EvidenceError struct{ Code, Message string }

func (e *EvidenceError) Error() string            { return codedErr(e == nil, e.Code, e.Message) }
func NewEvidenceError(code string) *EvidenceError { return &EvidenceError{Code: code} }
func IsEvidenceCode(err error, code string) bool {
	var ev *EvidenceError
	return errors.As(err, &ev) && ev.Code == code
}

type PreflightError struct{ Code, Message string }

func (e *PreflightError) Error() string { return codedErr(e == nil, e.Code, e.Message) }

func codedErr(isNil bool, code, msg string) string {
	if isNil {
		return ""
	}
	if msg != "" && code != "" && msg != code {
		return code + ": " + msg
	}
	return strOrDefault(code, msg)
}

func strOrDefault(v, fallback string) string {
	return map[bool]string{false: fallback, true: v}[v != ""]
}
func nilIfEmpty(s string) any { return map[bool]any{true: s}[s != ""] }
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

type UnsupportedFormatError struct {
	Artifact          string
	SavedVersion      any
	SupportedVersions []int
	SupportedLabels   []string
	Message           string
}

func (e *UnsupportedFormatError) Error() string {
	if e == nil {
		return ""
	}
	return strOrDefault(e.Message, fmt.Sprintf("unsupported_format: %s (%v)", e.Artifact, e.SavedVersion))
}

var (
	identifierRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	actualBuildRe     = regexp.MustCompile(`^b(\d+)-([0-9a-f]{7,40})$`)
	declaredReleaseRe = regexp.MustCompile(`^(?:prism-)?b(\d+)-([0-9a-f]{7,40})$`)
	batchAllowedKeys  = map[string]bool{"schema_version": true, "plan_sha256": true, "diagnostic": true, "tool_source_sha256": true, "implementation_identity": true}
	formalMLXFlags    = map[string][2]int{"--kv-bits": {4, 8}, "--kv-group-size": {1, 0}, "--quantized-kv-start": {0, 0}, "--prefill-step-size": {1, 0}, "--max-kv-size": {1, 0}}
)

func isStrictInt(v any) bool {
	if _, ok := asInt64(v); ok {
		return true
	}
	if n, ok := v.(*big.Int); ok {
		return n != nil
	}
	n, ok := v.(json.Number)
	_, parsed := new(big.Int).SetString(string(n), 10)
	return ok && !strings.ContainsAny(string(n), ".eE") && parsed
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int16:
		return int64(n), true
	case int8:
		return int64(n), true
	case uint:
		return int64(n), uint64(n) <= math.MaxInt64
	case uint64:
		return int64(n), n <= math.MaxInt64
	case uint32:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint8:
		return int64(n), true
	case *big.Int:
		return n.Int64(), n != nil && n.IsInt64()
	case json.Number:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, !strings.ContainsAny(string(n), ".eE") && err == nil
	}
	return 0, false
}

func asNonNegInt(v any) (int64, bool)                 { n, ok := asInt64(v); return n, ok && n >= 0 }
func asPosInt(v any) (int64, bool)                    { n, ok := asInt64(v); return n, ok && n >= 1 }
func isNonNeg(v any) bool                             { _, ok := asNonNegInt(v); return ok }
func isPos(v any) bool                                { _, ok := asPosInt(v); return ok }
func isFiniteNumber(v any) bool                       { _, ok := asFloat64(v); return ok }
func isStr(v any) bool                                { _, ok := v.(string); return ok }
func isBool(v any) bool                               { _, ok := v.(bool); return ok }
func isIdentifier(v any) bool                         { s, ok := v.(string); return ok && identifierRe.MatchString(s) }
func isLabel(v any) bool                              { s, ok := v.(string); return ok && len(s) > 0 }
func asMap(v any) (map[string]any, bool)              { m, ok := v.(map[string]any); return m, ok && m != nil }
func mapAt(m map[string]any, k string) map[string]any { r, _ := asMap(m[k]); return r }
func strAt(m map[string]any, k string) string         { s, _ := m[k].(string); return s }

func asFloat64(v any) (float64, bool) {
	if i, ok := asInt64(v); ok {
		return float64(i), true
	}
	var f float64
	switch n := v.(type) {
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

func isHex(v any, length int) bool {
	s, ok := v.(string)
	if !ok || len(s) != length {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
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

func typedSliceToAny[T any](s []T) ([]any, bool) {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out, true
}

func asSlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, s != nil
	case []string:
		return typedSliceToAny(s)
	case []map[string]any:
		return typedSliceToAny(s)
	case []int:
		return typedSliceToAny(s)
	case []int64:
		return typedSliceToAny(s)
	case []float64:
		return typedSliceToAny(s)
	}
	return nil, false
}

func stringSliceField(m map[string]any, key string) ([]string, bool) {
	if ss, ok := m[key].([]string); ok {
		return append([]string(nil), ss...), true
	}
	sl, ok := m[key].([]any)
	if !ok {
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

func ValuesEqual(actual, expected any) bool {
	if actual == nil || expected == nil {
		return actual == nil && expected == nil
	}
	if isFiniteNumber(actual) && isFiniteNumber(expected) {
		if ai, aOk := asInt64(actual); aOk {
			if bi, bOk := asInt64(expected); bOk {
				return ai == bi
			}
		}
		af, aOk := asFloat64(actual)
		bf, bOk := asFloat64(expected)
		return aOk && bOk && af == bf
	}
	switch e := expected.(type) {
	case bool:
		a, ok := actual.(bool)
		return ok && a == e
	case string:
		a, ok := actual.(string)
		return ok && a == e
	case map[string]any:
		a, ok := actual.(map[string]any)
		if !ok || len(a) != len(e) {
			return false
		}
		for k, ev := range e {
			if av, exists := a[k]; !exists || !ValuesEqual(av, ev) {
				return false
			}
		}
		return true
	default:
		as, aOk := asSlice(actual)
		es, eOk := asSlice(expected)
		if !aOk || !eOk || len(as) != len(es) {
			return false
		}
		for i := range as {
			if !ValuesEqual(as[i], es[i]) {
				return false
			}
		}
		return true
	}
}

func deepCopyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return deepCopyMap(val)
	case []any:
		if val == nil {
			return []any(nil)
		}
		out := make([]any, len(val))
		for i, x := range val {
			out[i] = deepCopyValue(x)
		}
		return out
	case []string:
		return append([]string(nil), val...)
	case []map[string]any:
		if val == nil {
			return []map[string]any(nil)
		}
		out := make([]map[string]any, len(val))
		for i, x := range val {
			out[i] = deepCopyMap(x)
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

func isEvidenceLocalFamily(f string) bool {
	return engine.Has(f) || f == "llama-cpp" || f == "mlx-lm" || f == "vllm" || f == "omlx" || f == "polystrata" || f == "strata" || f == "ninfer"
}
func isEvidenceRuntimeConfigFamily(f string) bool {
	if caps, ok := engine.CapabilitiesOf(f); ok {
		return caps.RequiresRuntimeConfig
	}
	return f == "polystrata" || f == "strata"
}
func evidenceUsesReasoningEffort(f string) bool {
	if proto, ok := engine.ProtocolOf(f); ok {
		return proto.Reasoning == engine.ReasoningStyleReasoningEffort
	}
	return isEvidenceRuntimeConfigFamily(f)
}

func RequireVersion(value any, key string, supported []any, artifact string) error {
	m, ok := asMap(value)
	if !ok || len(supported) == 0 || m[key] == nil {
		return NewEvidenceError("invalid_artifact_version")
	}
	switch supported[0].(type) {
	case int, int64:
		sv, ok := asInt64(m[key])
		if !ok {
			return NewEvidenceError("invalid_artifact_version")
		}
		vers := make([]int, len(supported))
		for i, item := range supported {
			iv, _ := asInt64(item)
			if vers[i] = int(iv); sv == iv {
				return nil
			}
		}
		return &UnsupportedFormatError{Artifact: artifact, SavedVersion: int(sv), SupportedVersions: vers, Message: "unsupported_format"}
	case string:
		sv, ok := m[key].(string)
		if !ok {
			return NewEvidenceError("invalid_artifact_version")
		}
		labels := make([]string, len(supported))
		for i, item := range supported {
			if labels[i], _ = item.(string); sv == labels[i] {
				return nil
			}
		}
		return &UnsupportedFormatError{Artifact: artifact, SavedVersion: sv, SupportedLabels: labels, Message: "unsupported_format"}
	}
	return NewEvidenceError("invalid_artifact_version")
}

func RequireCore(value any, artifact string) error {
	if err := RequireVersion(value, "schema_version", []any{SchemaVersion}, artifact); err != nil {
		return err
	}
	if m, _ := asMap(value); m["origin"] == "migrated" {
		return &UnsupportedFormatError{Artifact: artifact + ".origin", SavedVersion: "migrated", SupportedLabels: []string{"measured"}, Message: "unsupported_format"}
	}
	return nil
}

func ValidateArtifactReference(ref map[string]any, fieldPath string) error {
	name, ok := ref["path"].(string)
	if !ok || strings.HasPrefix(name, "/") || strings.ContainsAny(name, `\:`) {
		return &ContractError{Field: fieldPath, Reason: "requires a relative contained artifact path"}
	}
	n := 0
	for _, p := range strings.Split(name, "/") {
		if p == ".." {
			return &ContractError{Field: fieldPath, Reason: "requires a relative contained artifact path"}
		}
		if p != "" && p != "." {
			if p[0] == '.' {
				return &ContractError{Field: fieldPath, Reason: "invalid artifact path"}
			}
			n++
		}
	}
	if n == 0 {
		return &ContractError{Field: fieldPath, Reason: "invalid artifact path"}
	}
	return nil
}

func ValidateBatchEnvelope(metadata map[string]any, expectedPlanSHA256 string) error {
	if err := RequireCore(metadata, "batch"); err != nil {
		return err
	}
	srcVal, hasSrc := metadata["tool_source_sha256"]
	legVal, hasLeg := metadata["implementation_identity"]
	_, legOK := asMap(legVal)
	if !isBool(metadata["diagnostic"]) || !isHex(metadata["plan_sha256"], 64) || (!hasSrc && !hasLeg) ||
		(hasSrc && !isHex(srcVal, 64)) || (hasLeg && !legOK) || (expectedPlanSHA256 != "" && metadata["plan_sha256"] != expectedPlanSHA256) {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	for k := range metadata {
		if !batchAllowedKeys[k] {
			return NewEvidenceError("batch_plan_identity_mismatch")
		}
	}
	return nil
}

func ObservesBeforeIdle(adapter string) bool {
	return adapter == "kvmem" || adapter == "ninfer" || adapter == LocalAdapter
}
func IsLocalConfig(cfg map[string]any) bool { return cfg["definition"] == LocalConfigDefinition }

func MatchesPrismBuild(declaredRelease string, actualBuildInfo any) bool {
	actualStr, ok := actualBuildInfo.(string)
	actual := actualBuildRe.FindStringSubmatch(actualStr)
	if !ok || actual == nil || strings.TrimSpace(declaredRelease) == "" {
		return false
	}
	if declared := declaredReleaseRe.FindStringSubmatch(declaredRelease); declared != nil {
		return declared[1] == actual[1] && (strings.HasPrefix(actual[2], declared[2]) || strings.HasPrefix(declared[2], actual[2]))
	}
	return actualStr == PrismBuild
}

func DisabledStartup(args []string) bool {
	noPrompt, noIdle, cram := 0, 0, []string(nil)
	for i, arg := range args {
		name, val, hasSep := strings.Cut(arg, "=")
		switch name {
		case "--cache-prompt", "--cache-idle-slots":
			return false
		case "--no-cache-prompt":
			if hasSep {
				return false
			}
			noPrompt++
		case "--no-cache-idle-slots":
			if hasSep {
				return false
			}
			noIdle++
		case "--cache-ram", "-cram":
			if !hasSep && i+1 < len(args) {
				val = args[i+1]
			}
			cram = append(cram, val)
		}
	}
	return noPrompt == 1 && noIdle == 1 && len(cram) == 1 && cram[0] == "0"
}

func ValidateCacheInputs(workload, config map[string]any) error {
	if _, ok := workload["cache_protocol"]; !ok {
		return nil
	}
	eng := mapAt(config, "engine")
	if eng["adapter"] == "kvmem" || eng["adapter"] == "ninfer" {
		return &ContractError{Field: "cache_protocol", Reason: "Prism prefix reuse requires a Prism adapter"}
	}
	args, argsOk := stringSliceField(eng, "startup_args")
	hasReuse := false
	for _, a := range args {
		if opt, _, _ := strings.Cut(a, "="); opt == "--cache-reuse" || opt == "-cr" {
			hasReuse = true
		}
	}
	pol := mapAt(config, "conditions")["cache_policy"]
	if !argsOk || mapAt(workload, "protocol")["kind"] != "fixed" || (pol != "disabled" && pol != "enabled") || !DisabledStartup(args) || hasReuse {
		return &ContractError{Field: "cache_protocol", Reason: "requires fixed known policy and isolated prefix reuse"}
	}
	return nil
}

func CacheRequestValue(config map[string]any, _ string, ordinal int) bool {
	return mapAt(config, "conditions")["cache_policy"] == "enabled" && ordinal != 1
}
func PromptCacheDisabled(config map[string]any) bool {
	eng := mapAt(config, "engine")
	return eng["family"] == "llama-cpp" && mapAt(eng, "tuning")["prompt_cache"] == "disabled"
}

func FormatLocalListenerIdentity(system, family, address string, port, ownerPID int, rawListenerID string) (string, string) {
	if strings.EqualFold(system, "darwin") || (!isEvidenceRuntimeConfigFamily(family) && family != "llama-cpp" && family != "vllm") {
		return "lsof:TCP:LISTEN:pid", fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, ownerPID)
	}
	return "psutil:TCP:LISTEN:pid", rawListenerID
}

func ValidateFormalMLXExtraArgs(args []string) error    { return validateFormalMLXArgs(args, false) }
func ValidateFormalMLXStartupFlags(args []string) error { return validateFormalMLXArgs(args, true) }

func validateFormalMLXArgs(args []string, allowOther bool) error {
	inv := &PreflightError{Code: "mlx_lm_extra_args_unsupported"}
	seen := make(map[string]bool, len(formalMLXFlags))
	for i := 0; i < len(args); i++ {
		flag, val, hasEq := strings.Cut(strings.TrimSpace(args[i]), "=")
		rule, ok := formalMLXFlags[flag]
		if !ok {
			if allowOther {
				continue
			}
			return inv
		}
		if seen[flag] {
			return inv
		}
		seen[flag] = true
		if !hasEq {
			if i++; i >= len(args) {
				return inv
			}
			val = strings.TrimSpace(args[i])
		}
		if n, err := strconv.Atoi(val); err != nil || (rule[1] != 0 && n != rule[0] && n != rule[1]) || (rule[1] == 0 && n < rule[0]) {
			return inv
		}
	}
	if (!seen["--kv-bits"] && (seen["--kv-group-size"] || seen["--quantized-kv-start"])) || (seen["--kv-bits"] && seen["--max-kv-size"]) {
		return inv
	}
	return nil
}
