package analysis

import (
	"strings"

	"inferyard/internal/evidence"
)

// CompareTrialsOptions configures offline pair comparison in CompareTrials.
type CompareTrialsOptions struct {
	Mode string
}

type factorSpec struct {
	allowedPath  string
	excludedArgs []string
}

type conditionChecker func(field string, a, b any, allowed bool, impact string)

var (
	compareFactors = map[string]factorSpec{
		"cache_policy":  {allowedPath: "conditions.cache_policy"},
		"threads":       {allowedPath: "conditions.threads", excludedArgs: []string{"-t", "--threads"}},
		"threads_batch": {allowedPath: "conditions.threads_batch", excludedArgs: []string{"-tb", "--threads-batch"}},
		"context_size":  {allowedPath: "conditions.context_size", excludedArgs: []string{"-c", "--ctx-size"}},
		"quantization":  {allowedPath: "model.packing", excludedArgs: []string{"-m", "--model"}},
	}
	commonIdentityPaths = []string{
		"config.device", "config.engine.adapter", "config.engine.release",
		"config.engine.binary_sha256", "config.engine.backend", "identity.runtime_library_hashes",
		"environment_start.platform", "environment_start.architecture",
		"environment_start.cpu_model", "environment_start.kernel",
	}
	localIdentityPaths = []string{
		"config.definition", "config.engine.family", "config.engine.installation_sha256",
		"config.model.kind", "config.model.local_path",
	}
	modelCheckKeys = []string{"repo", "revision", "local_path", "packing", "template_sha256"}
)

func safetyPolicyValue(exp map[string]any) any {
	safety := asMap(exp["safety"])
	if len(safety) == 0 {
		return "disabled"
	}
	out := make(map[string]any, len(safety))
	for k, v := range safety {
		if v == nil {
			out[k] = "disabled"
		} else {
			out[k] = v
		}
	}
	return out
}

func normalizeMacOSPowerPolicy(v any) any {
	if !ValidPowerPolicy(v) {
		return v
	}
	m := asMap(v)
	if asBool(m["power_mode_supported"]) {
		return v
	}
	cp := shallowCopyMap(m)
	cp["power_mode"] = "not_supported"
	return cp
}

// CompareTrials evaluates explicit frozen comparison conditions, quality/performance deltas,
// and observed differences, matching cli/src/inferyard/analysis/comparison.py:compare_trials.
func CompareTrials(left, right *TrialData, opts CompareTrialsOptions) (map[string]any, error) {
	const definition = "phase2.v4"
	leftMap, rightMap := left.ComparisonMap(), right.ComparisonMap()
	declaredL := pathGet(left.Plan, "experiment.comparison")
	declaredR := pathGet(right.Plan, "experiment.comparison")
	chosen := opts.Mode
	if chosen == "" {
		if deepEqualJSON(declaredL, declaredR) {
			chosen = asString(asMap(declaredL)["mode"])
		} else {
			chosen = "side-by-side"
		}
	}
	if chosen != "model" && chosen != "config" && chosen != "side-by-side" && chosen != "engine" {
		return nil, &EvidenceError{Code: "unsupported_comparison_mode"}
	}

	conditions := []map[string]any{}
	localProfile := evidence.IsLocalConfig(left.Config) || evidence.IsLocalConfig(right.Config)
	engineMode := chosen == "engine"
	engineAllowed := map[string]bool{}
	if engineMode {
		engineAllowed = allowedEngineDifferences(left.Config, right.Config)
	}

	check := func(field string, a, b any, allowed bool, impact string) {
		if engineMode && localProfile && legacyEngineFields[field] {
			return
		}
		allowed = allowed || engineAllowed[field]
		switch field {
		case "run.definition_versions.scoring":
			impact = "quality"
		case "run.definition_versions.measurement":
			impact = "performance"
		}
		state := "different"
		switch {
		case !(isKnownValue(a) && isKnownValue(b)):
			state = "unknown"
		case deepEqualJSON(a, b):
			state = "same"
		case allowed:
			state = "allowed_difference"
		}
		conditions = append(conditions, map[string]any{
			"field": field, "left": a, "right": b, "status": state, "impact": impact,
		})
	}

	frozen := deepEqualJSON(declaredL, declaredR) && asString(asMap(declaredL)["mode"]) == chosen
	if chosen != "side-by-side" && !frozen {
		check("frozen_comparison_mode", declaredL, declaredR, false, "common")
		check("requested_mode_matches_plan", chosen, nil, false, "common")
	}
	var factor any
	if chosen == "config" && frozen {
		factor = asMap(declaredL)["factor"]
	}
	canonical := ""
	if fs, ok := factor.(string); ok {
		canonical = strings.TrimPrefix(fs, "conditions.")
	}
	var spec factorSpec
	hasFactor := false
	if chosen == "config" && canonical != "" {
		spec, hasFactor = compareFactors[canonical]
	}
	if chosen == "config" && !hasFactor {
		check("supported_config_factor", factor, nil, false, "common")
	}
	quantization := chosen == "config" && canonical == "quantization"
	var quantGate map[string]any
	if quantization {
		quantGate = quantizationQualification(left, right)
		var verified any
		if asBool(quantGate["eligible"]) {
			verified = "verified"
		}
		check("same_base_quantization", verified, "verified", false, "common")
	}

	expL, expR := asMap(left.Plan["experiment"]), asMap(right.Plan["experiment"])
	check("safety_policy", safetyPolicyValue(expL), safetyPolicyValue(expR), false, "common")
	check(
		"performance_environment_policy",
		mapGetDefault(expL, "performance_environment", "not_frozen"),
		mapGetDefault(expR, "performance_environment", "not_frozen"),
		false, "performance",
	)
	check(
		"capacity_stop_policy",
		mapGetDefault(expL, "capacity_stop", "disabled"),
		mapGetDefault(expR, "capacity_stop", "disabled"),
		false, "common",
	)
	if resL, resR := expL["resource_comparison"], expR["resource_comparison"]; resL != nil || resR != nil {
		check("resource_window_policy", resL, resR, false, "performance")
	}

	checkIdentityConditions(left, right, leftMap, rightMap, localProfile, chosen, quantization, check)
	checkConfigSections(left, right, spec, check)
	checkTrialSides(left, right, leftMap, rightMap, chosen, canonical, engineMode, localProfile, check)

	return assembleComparisonResult(compareAssemblyParams{
		left: left, right: right, chosen: chosen, canonical: canonical, factor: factor,
		spec: spec, conditions: conditions, engineMode: engineMode, localProfile: localProfile,
		definition: definition, quantGate: quantGate,
	})
}

func checkIdentityConditions(
	left, right *TrialData,
	leftMap, rightMap map[string]any,
	localProfile bool,
	chosen string,
	quantization bool,
	check conditionChecker,
) {
	idPaths := []string{
		"run.tool_version", "run.definition_versions", "selection.bundle_sha256", "selection.case_ids",
	}
	for _, p := range append(idPaths, commonIdentityPaths...) {
		if p == "run.definition_versions" {
			for _, comp := range []string{"measurement", "scoring"} {
				check(p+"."+comp, pathGet(leftMap, p+"."+comp), pathGet(rightMap, p+"."+comp), false, "common")
			}
		} else {
			check(p, pathGet(leftMap, p), pathGet(rightMap, p), false, "common")
		}
	}
	if localProfile {
		for _, p := range localIdentityPaths {
			check(p, pathGet(leftMap, p), pathGet(rightMap, p), false, "common")
		}
	}
	for _, key := range modelCheckKeys {
		if localProfile && key == "local_path" {
			continue
		}
		p := "config.model." + key
		allowed := chosen == "model" || (quantization && (key == "repo" || key == "revision" || key == "local_path" || key == "packing"))
		check(p, pathGet(leftMap, p), pathGet(rightMap, p), allowed, "common")
	}
}

func checkConfigSections(left, right *TrialData, spec factorSpec, check conditionChecker) {
	darwin := asString(left.EnvironmentStart["platform"]) == "Darwin" &&
		asString(right.EnvironmentStart["platform"]) == "Darwin"
	for _, section := range []string{"generation", "execution", "conditions", "telemetry"} {
		secA, secB := asMap(left.Config[section]), asMap(right.Config[section])
		keySet := map[string]struct{}{}
		for k := range secA {
			keySet[k] = struct{}{}
		}
		for k := range secB {
			keySet[k] = struct{}{}
		}
		for _, key := range sortedKeys(keySet) {
			if section == "conditions" && darwin &&
				(key == "governor" || key == "epp" || key == "require_epp_match") {
				continue
			}
			p := section + "." + key
			impact := "common"
			if section == "telemetry" || key == "ac_online" || key == "profile" ||
				key == "governor" || key == "epp" || key == "background_load" {
				impact = "performance"
			}
			valA, valB := secA[key], secB[key]
			if section == "conditions" && key == "macos_power_policy" {
				valA = normalizeMacOSPowerPolicy(valA)
				valB = normalizeMacOSPowerPolicy(valB)
			}
			check("config."+p, valA, valB, p == spec.allowedPath, impact)
		}
	}
	check(
		"config.engine.startup_args",
		ComparableArguments(stringSlice(asMap(left.Config["engine"])["startup_args"]), spec.excludedArgs...),
		ComparableArguments(stringSlice(asMap(right.Config["engine"])["startup_args"]), spec.excludedArgs...),
		false, "common",
	)
}
