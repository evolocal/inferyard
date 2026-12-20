package evidence

import (
	"regexp"
	"strings"

	"inferyard/internal/engine"
)

var (
	actualBuildRe     = regexp.MustCompile(`^b(\d+)-([0-9a-f]{7,40})$`)
	declaredReleaseRe = regexp.MustCompile(`^(?:prism-)?b(\d+)-([0-9a-f]{7,40})$`)
	batchAllowedKeys  = map[string]bool{
		"schema_version": true, "plan_sha256": true, "diagnostic": true,
		"tool_source_sha256": true, "implementation_identity": true,
	}
)

func isEvidenceLocalFamily(family string) bool {
	if engine.Has(family) {
		return true
	}
	switch family {
	case "llama-cpp", "mlx-lm", "vllm", "omlx", "polystrata", "strata", "ninfer":
		return true
	default:
		return false
	}
}

func isEvidenceDirectoryFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.DirectoryModel
	}
	return family == "mlx-lm" || family == "vllm" || family == "omlx"
}

func isEvidenceRuntimeConfigFamily(family string) bool {
	if caps, ok := engine.CapabilitiesOf(family); ok {
		return caps.RequiresRuntimeConfig
	}
	return family == "polystrata" || family == "strata"
}

func evidenceUsesReasoningEffort(family string) bool {
	if proto, ok := engine.ProtocolOf(family); ok {
		return proto.Reasoning == engine.ReasoningStyleReasoningEffort
	}
	return isEvidenceRuntimeConfigFamily(family)
}

// RequireVersion checks that value[key] matches the expected type and belongs to supported.
func RequireVersion(value any, key string, supported []any, artifact string) error {
	m, ok := asMap(value)
	if !ok || len(supported) == 0 {
		return NewEvidenceError("invalid_artifact_version")
	}
	saved, exists := m[key]
	if !exists || saved == nil {
		return NewEvidenceError("invalid_artifact_version")
	}
	switch supported[0].(type) {
	case int, int64:
		sv, ok := asInt64(saved)
		if !ok {
			return NewEvidenceError("invalid_artifact_version")
		}
		vers := make([]int, 0, len(supported))
		for _, item := range supported {
			iv, _ := asInt64(item)
			vers = append(vers, int(iv))
			if sv == iv {
				return nil
			}
		}
		return &UnsupportedFormatError{
			Artifact: artifact, SavedVersion: int(sv),
			SupportedVersions: vers, Message: "unsupported_format",
		}
	case string:
		sv, ok := saved.(string)
		if !ok {
			return NewEvidenceError("invalid_artifact_version")
		}
		labels := make([]string, 0, len(supported))
		for _, item := range supported {
			ls, _ := item.(string)
			labels = append(labels, ls)
			if sv == ls {
				return nil
			}
		}
		return &UnsupportedFormatError{
			Artifact: artifact, SavedVersion: sv,
			SupportedLabels: labels, Message: "unsupported_format",
		}
	default:
		return NewEvidenceError("invalid_artifact_version")
	}
}

// RequireCore enforces schema_version == 3 and rejects migrated origins.
func RequireCore(value any, artifact string) error {
	if err := RequireVersion(value, "schema_version", []any{SchemaVersion}, artifact); err != nil {
		return err
	}
	m, _ := asMap(value)
	if origin, ok := m["origin"].(string); ok && origin == "migrated" {
		return &UnsupportedFormatError{
			Artifact: artifact + ".origin", SavedVersion: "migrated",
			SupportedLabels: []string{"measured"}, Message: "unsupported_format",
		}
	}
	return nil
}

// ValidateArtifactReference checks that ref["path"] is a clean contained relative POSIX path.
func ValidateArtifactReference(ref map[string]any, fieldPath string) error {
	name, ok := ref["path"].(string)
	if !ok {
		return &ContractError{Field: fieldPath, Reason: "requires a relative contained artifact path"}
	}
	rawParts := strings.Split(name, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p != "" && p != "." {
			parts = append(parts, p)
		}
	}
	hasParent := false
	hasDot := false
	for _, p := range parts {
		if p == ".." {
			hasParent = true
		}
		if strings.HasPrefix(p, ".") {
			hasDot = true
		}
	}
	if strings.HasPrefix(name, "/") || hasParent || strings.Contains(name, `\`) || strings.Contains(name, ":") {
		return &ContractError{Field: fieldPath, Reason: "requires a relative contained artifact path"}
	}
	if len(parts) == 0 || hasDot {
		return &ContractError{Field: fieldPath, Reason: "invalid artifact path"}
	}
	return nil
}

// ValidateBatchEnvelope validates batch.json metadata before trusting runs.
func ValidateBatchEnvelope(metadata map[string]any, expectedPlanSHA256 string) error {
	if err := RequireCore(metadata, "batch"); err != nil {
		return err
	}
	if metadata == nil {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	if _, ok := metadata["diagnostic"].(bool); !ok {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	if !isHex(metadata["plan_sha256"], 64) {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	srcVal, hasSource := metadata["tool_source_sha256"]
	legVal, hasLegacy := metadata["implementation_identity"]
	if !hasSource && !hasLegacy {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	if hasSource && !isHex(srcVal, 64) {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	if hasLegacy {
		if _, ok := asMap(legVal); !ok {
			return NewEvidenceError("batch_plan_identity_mismatch")
		}
	}
	for k := range metadata {
		if !batchAllowedKeys[k] {
			return NewEvidenceError("batch_plan_identity_mismatch")
		}
	}
	if expectedPlanSHA256 != "" && metadata["plan_sha256"] != expectedPlanSHA256 {
		return NewEvidenceError("batch_plan_identity_mismatch")
	}
	return nil
}

// ObservesBeforeIdle reports whether an adapter observes service_properties in pre_idle stage.
func ObservesBeforeIdle(adapter string) bool {
	return adapter == "kvmem" || adapter == "ninfer" || adapter == LocalAdapter
}

// IsLocalConfig reports whether config declares local-engine-config.v1.
func IsLocalConfig(config map[string]any) bool {
	if config == nil {
		return false
	}
	def, _ := config["definition"].(string)
	return def == LocalConfigDefinition
}

// MatchesPrismBuild matches a declared release string against an observed Prism build_info.
func MatchesPrismBuild(declaredRelease string, actualBuildInfo any) bool {
	actualStr, ok := actualBuildInfo.(string)
	if !ok {
		return false
	}
	actual := actualBuildRe.FindStringSubmatch(actualStr)
	if actual == nil || strings.TrimSpace(declaredRelease) == "" {
		return false
	}
	declared := declaredReleaseRe.FindStringSubmatch(declaredRelease)
	if declared == nil {
		return actualStr == PrismBuild
	}
	if declared[1] != actual[1] {
		return false
	}
	return strings.HasPrefix(actual[2], declared[2]) || strings.HasPrefix(declared[2], actual[2])
}

// DisabledStartup checks that Prism startup_args disable implicit prompt/slot/RAM caching.
func DisabledStartup(args []string) bool {
	switches := map[string]int{"--no-cache-prompt": 0, "--no-cache-idle-slots": 0}
	var values []string
	for i, arg := range args {
		name, val, hasSep := strings.Cut(arg, "=")
		if name == "--cache-prompt" || name == "--cache-idle-slots" {
			return false
		}
		if _, ok := switches[name]; ok {
			if hasSep {
				return false
			}
			switches[name]++
		}
		if name == "--cache-ram" || name == "-cram" {
			if hasSep {
				values = append(values, val)
			} else if i+1 < len(args) {
				values = append(values, args[i+1])
			} else {
				values = append(values, "")
			}
		}
	}
	return switches["--no-cache-prompt"] == 1 && switches["--no-cache-idle-slots"] == 1 &&
		len(values) == 1 && values[0] == "0"
}

// ValidateCacheInputs checks cache_protocol workload and config compatibility.
func ValidateCacheInputs(workload, config map[string]any) error {
	if _, ok := workload["cache_protocol"]; !ok {
		return nil
	}
	eng, _ := asMap(config["engine"])
	adapter, _ := eng["adapter"].(string)
	if adapter == "kvmem" || adapter == "ninfer" {
		return &ContractError{Field: "cache_protocol", Reason: "Prism prefix reuse requires a Prism adapter"}
	}
	args, argsOk := stringSliceField(eng, "startup_args")
	proto, _ := asMap(workload["protocol"])
	cond, _ := asMap(config["conditions"])
	cachePolicy, _ := cond["cache_policy"].(string)
	hasReuseFlag := false
	for _, a := range args {
		opt, _, _ := strings.Cut(a, "=")
		if opt == "--cache-reuse" || opt == "-cr" {
			hasReuseFlag = true
			break
		}
	}
	if !argsOk || proto["kind"] != "fixed" || (cachePolicy != "disabled" && cachePolicy != "enabled") ||
		!DisabledStartup(args) || hasReuseFlag {
		return &ContractError{Field: "cache_protocol", Reason: "requires fixed known policy and isolated prefix reuse"}
	}
	return nil
}

// CacheRequestValue computes the frozen cache_prompt boolean for a request ordinal.
func CacheRequestValue(config map[string]any, phase string, ordinal int) bool {
	_ = phase
	cond, _ := asMap(config["conditions"])
	return cond["cache_policy"] == "enabled" && ordinal != 1
}

// PromptCacheDisabled reports whether local llama-cpp tuning explicitly disables prompt_cache.
func PromptCacheDisabled(config map[string]any) bool {
	eng, _ := asMap(config["engine"])
	if eng["family"] != "llama-cpp" {
		return false
	}
	tuning, _ := asMap(eng["tuning"])
	return tuning["prompt_cache"] == "disabled"
}
