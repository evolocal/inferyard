package reporting

import (
	"slices"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var (
	locationStartupFlags = map[string]bool{
		"-m": true, "--model": true, "--host": true, "--port": true, "-a": true, "--alias": true,
	}
	legacyIdentityRoles = []string{"measurement", "scoring", "presentation"}
)

// ClockSpan reads request-environment.jsonl and events.jsonl to establish the monotonic clock span
// and unique boot_id for a trial directory, matching reporting/total_applicability.py:clock_span.
func ClockSpan(root string) (map[string]any, error) {
	resolved, err := evidence.ResolvePath(root)
	if err != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	records, trunc1, err := evidence.ReadLogJSONL(resolved, "request-environment.jsonl", true)
	if err != nil {
		return nil, err
	}
	events, trunc2, err := evidence.ReadLogJSONL(resolved, "events.jsonl", true)
	if err != nil {
		return nil, err
	}
	if trunc1 || trunc2 {
		return nil, evidence.NewEvidenceError("performance_chronology_log_invalid")
	}
	bootSeen := map[string]bool{}
	hasNonStrBoot := false
	var singleBoot string
	for _, r := range records {
		rawBoot := asMap(r["cpu"])["boot_id"]
		if s, ok := rawBoot.(string); ok {
			bootSeen[s] = true
			singleBoot = s
		} else {
			hasNonStrBoot = true
		}
	}
	var bootOut any
	if !hasNonStrBoot && len(bootSeen) == 1 && singleBoot != "" && len(events) > 0 {
		bootOut = singleBoot
	}
	var startOut, endOut any
	if len(events) > 0 {
		var minNS, maxNS int64
		for i, e := range events {
			ts, _ := strictInt(e["monotonic_ns"])
			if i == 0 || ts < minNS {
				minNS = ts
			}
			if i == 0 || ts > maxNS {
				maxNS = ts
			}
		}
		startOut = minNS
		endOut = maxNS
	}
	return map[string]any{
		"boot_id":  bootOut,
		"start_ns": startOut,
		"end_ns":   endOut,
	}, nil
}

func comparableArguments(args []string) []string {
	out := make([]string, 0, len(args))
	skip := false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		if locationStartupFlags[arg] {
			skip = true
			continue
		}
		flag, _, _ := strings.Cut(arg, "=")
		if !locationStartupFlags[flag] {
			out = append(out, arg)
		}
	}
	return out
}

// ConfigDomain drops explicit path/location fields while keeping measured loading and generation bound,
// matching reporting/total_applicability.py:config_domain.
func ConfigDomain(cfg map[string]any) map[string]any {
	value := deepCopyMap(cfg)
	paths := map[string]bool{}
	sections := []struct {
		sec  string
		keys []string
	}{
		{"model", []string{"local_path", "template_path", "display_name"}},
		{"engine", []string{"binary_path", "runtime_library_manifest"}},
		{"bundle", []string{"path"}},
	}
	for _, item := range sections {
		secMap := asMap(value[item.sec])
		if secMap == nil {
			continue
		}
		for _, k := range item.keys {
			old, exists := secMap[k]
			delete(secMap, k)
			if exists && k != "display_name" {
				if s, ok := old.(string); ok {
					paths[s] = true
				}
			}
		}
	}
	for _, k := range []string{"output", "endpoint", "quantization_artifact_binding"} {
		delete(value, k)
	}
	if eng := asMap(value["engine"]); eng != nil {
		rawArgs := extractStrings(eng["startup_args"])
		comp := comparableArguments(rawArgs)
		norm := make([]string, len(comp))
		for i, a := range comp {
			if paths[a] {
				norm[i] = "<bound-asset>"
			} else if left, right, hasEq := strings.Cut(a, "="); hasEq && paths[right] {
				norm[i] = left + "=<bound-asset>"
			} else {
				norm[i] = a
			}
		}
		eng["startup_args"] = norm
	}
	return value
}

// WorkloadDomain strips explicit config/bundle locators and comparison version from WorkloadIdentity,
// matching reporting/total_applicability.py:workload_domain.
func WorkloadDomain(data *analysis.TrialData) map[string]any {
	value := deepCopyMap(WorkloadIdentity(data))
	if w := asMap(value["workload"]); w != nil {
		delete(w, "config")
		delete(w, "bundle")
	}
	if dv := asMap(value["definition_versions"]); dv != nil {
		delete(dv, "comparison")
	}
	return value
}

func legacyRoleIdentities(value any) (map[string]any, error) {
	if value == nil {
		return map[string]any{"measurement": nil, "scoring": nil, "presentation": nil}, nil
	}
	m, ok := value.(map[string]any)
	if !ok || len(m) != 4 || m["definition"] != "implementation-identity.v1" {
		return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid identity structure"}
	}
	for _, role := range legacyIdentityRoles {
		if _, exists := m[role]; !exists {
			return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid identity structure"}
		}
	}
	out := make(map[string]any, len(legacyIdentityRoles))
	for _, role := range legacyIdentityRoles {
		entry, eOk := m[role].(map[string]any)
		if !eOk || len(entry) != 3 || !isExtHex64(entry["sha256"]) {
			return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid role entry"}
		}
		files, fOk := strictMapSlice(entry["files"])
		deps, dOk := strictMapSlice(entry["dependencies"])
		if !fOk || len(files) == 0 || !dOk || len(deps) == 0 {
			return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid role entry"}
		}
		names := make([]string, len(files))
		for i, row := range files {
			if len(row) != 2 || !isExtLabel(row["path"]) || !isExtHex64(row["sha256"]) {
				return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid file entry"}
			}
			names[i] = asString(row["path"])
		}
		depNames := make([]string, len(deps))
		missingVersion := false
		for i, dep := range deps {
			if len(dep) != 3 || !isExtLabel(dep["name"]) {
				return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid dependency entry"}
			}
			ver, hasV := dep["version"]
			reason, hasR := dep["reason"]
			if !hasV || !hasR ||
				(ver != nil && !isExtLabel(ver)) ||
				(reason != nil && !isExtLabel(reason)) ||
				(ver == nil) != (reason != nil) {
				return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid dependency entry"}
			}
			depNames[i] = asString(dep["name"])
			if ver == nil {
				missingVersion = true
			}
		}
		if !isStrictlySortedUnique(names) || !isStrictlySortedUnique(depNames) {
			return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "duplicate or unordered entries"}
		}
		for _, n := range names {
			if strings.HasPrefix(n, "/") || strings.Contains(n, `\`) || slices.Contains(strings.Split(n, "/"), "..") {
				return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "invalid relative path"}
			}
		}
		withoutSHA := map[string]any{"files": entry["files"], "dependencies": entry["dependencies"]}
		dig, dErr := canonicaljson.Digest(withoutSHA, false)
		if dErr != nil || entry["sha256"] != dig {
			return nil, &evidence.ContractError{Field: "implementation_identity", Reason: "content digest mismatch"}
		}
		if missingVersion {
			out[role] = nil
		} else {
			out[role] = entry["sha256"]
		}
	}
	return out, nil
}

func isStrictlySortedUnique(items []string) bool {
	for i := 1; i < len(items); i++ {
		if items[i] <= items[i-1] {
			return false
		}
	}
	return true
}

func domainReasons(control, data *analysis.TrialData, legacySourceBinding bool) ([]string, error) {
	reasons := []string{}
	if legacySourceBinding {
		cRoles, err := legacyRoleIdentities(control.Run["implementation_identity"])
		if err != nil {
			return nil, err
		}
		dRoles, err := legacyRoleIdentities(data.Run["implementation_identity"])
		if err != nil {
			return nil, err
		}
		if cRoles["measurement"] == nil || !evidence.ValuesEqual(cRoles["measurement"], dRoles["measurement"]) {
			reasons = append(reasons, "total_control_measurement_identity_unknown_or_different")
		}
	} else {
		cVer, dVer := asString(control.Run["tool_version"]), asString(data.Run["tool_version"])
		if cVer == "" || cVer != dVer {
			reasons = append(reasons, "total_control_tool_version_unknown_or_different")
		}
		cMeas := asMap(control.Run["definition_versions"])["measurement"]
		dMeas := asMap(data.Run["definition_versions"])["measurement"]
		if cMeas == nil || !evidence.ValuesEqual(cMeas, dMeas) {
			reasons = append(reasons, "total_control_measurement_identity_unknown_or_different")
		}
	}
	cID := nonNilMap(control.Identity)
	dID := nonNilMap(data.Identity)
	if !evidence.ValuesEqual(ConfigDomain(control.Config), ConfigDomain(data.Config)) {
		reasons = append(reasons, "total_control_target_loading_or_request_config_mismatch")
	}
	if !evidence.ValuesEqual(control.Bundle, data.Bundle) || !evidence.ValuesEqual(WorkloadDomain(control), WorkloadDomain(data)) {
		reasons = append(reasons, "total_control_target_workload_mismatch")
	}
	if cID["verification"] != "verified" || dID["verification"] != "verified" {
		reasons = append(reasons, "total_control_execution_identity_unverified")
	}
	if !evidence.ValuesEqual(cID["runtime_library_hashes"], dID["runtime_library_hashes"]) {
		reasons = append(reasons, "total_control_runtime_libraries_differ")
	}
	envs := []map[string]any{nonNilMap(control.EnvironmentStart), nonNilMap(data.EnvironmentStart)}
	for _, f := range analysis.EnvironmentFields(envs, true) {
		if envs[0][f] == nil || !evidence.ValuesEqual(envs[0][f], envs[1][f]) {
			reasons = append(reasons, "total_control_environment_unknown_or_different:"+f)
		}
	}
	for _, item := range []*analysis.TrialData{control, data} {
		if asMap(asMap(item.Summary["measurement_context"])["environment_qualification"])["eligible"] != true {
			reasons = append(reasons, "total_control_environment_not_qualified")
		}
	}
	return reasons, nil
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
