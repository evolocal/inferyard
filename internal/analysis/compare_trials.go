package analysis

import (
	"bytes"
	"cmp"
	"math"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

type CompareTrialsOptions struct{ Mode string }

type factorSpec struct {
	allowedPath  string
	excludedArgs []string
}

var (
	compareFactors = map[string]factorSpec{
		"cache_policy":  {allowedPath: "conditions.cache_policy"},
		"threads":       {allowedPath: "conditions.threads", excludedArgs: []string{"-t", "--threads"}},
		"threads_batch": {allowedPath: "conditions.threads_batch", excludedArgs: []string{"-tb", "--threads-batch"}},
		"context_size":  {allowedPath: "conditions.context_size", excludedArgs: []string{"-c", "--ctx-size"}},
		"quantization":  {allowedPath: "model.packing", excludedArgs: []string{"-m", "--model"}},
	}
	commonIdentityPaths = []string{
		"run.tool_version", "run.definition_versions.measurement", "run.definition_versions.scoring",
		"selection.bundle_sha256", "selection.case_ids", "config.device", "config.engine.adapter",
		"config.engine.release", "config.engine.binary_sha256", "config.engine.backend", "identity.runtime_library_hashes",
		"environment_start.platform", "environment_start.architecture", "environment_start.cpu_model", "environment_start.kernel",
	}
	localIdentityPaths     = []string{"config.definition", "config.engine.family", "config.engine.installation_sha256", "config.model.kind", "config.model.local_path"}
	modelCheckKeys         = []string{"repo", "revision", "local_path", "packing", "template_sha256"}
	comparisonWorkloadKeys = []string{"purpose", "protocol", "input_target_tokens", "output_budget_tokens", "timeout_seconds"}
)

func CompareTrials(left, right *TrialData, opts CompareTrialsOptions) (map[string]any, error) {
	leftMap, rightMap := left.ComparisonMap(), right.ComparisonMap()
	declaredL, declaredR := pathGet(left.Plan, "experiment.comparison"), pathGet(right.Plan, "experiment.comparison")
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
	conditions, localProfile, engineMode := []map[string]any{}, evidence.IsLocalConfig(left.Config) || evidence.IsLocalConfig(right.Config), chosen == "engine"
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
		conditions = append(conditions, map[string]any{"field": field, "left": a, "right": b, "status": state, "impact": impact})
	}

	frozen := deepEqualJSON(declaredL, declaredR) && asString(asMap(declaredL)["mode"]) == chosen
	if chosen != "side-by-side" && !frozen {
		check("frozen_comparison_mode", declaredL, declaredR, false, "common")
		check("requested_mode_matches_plan", chosen, nil, false, "common")
	}
	var factor any
	canonical := ""
	if chosen == "config" && frozen {
		factor = asMap(declaredL)["factor"]
		if fs, ok := factor.(string); ok {
			canonical = strings.TrimPrefix(fs, "conditions.")
		}
	}
	spec, hasFactor := compareFactors[canonical]
	if chosen == "config" && (canonical == "" || !hasFactor) {
		spec = factorSpec{}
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
	safetyVal := func(exp map[string]any) any {
		s := asMap(exp["safety"])
		if len(s) == 0 {
			return "disabled"
		}
		out := make(map[string]any, len(s))
		for k, v := range s {
			if v == nil {
				out[k] = "disabled"
			} else {
				out[k] = v
			}
		}
		return out
	}
	expL, expR := asMap(left.Plan["experiment"]), asMap(right.Plan["experiment"])
	check("safety_policy", safetyVal(expL), safetyVal(expR), false, "common")
	check("performance_environment_policy", mapGetDefault(expL, "performance_environment", "not_frozen"), mapGetDefault(expR, "performance_environment", "not_frozen"), false, "performance")
	check("capacity_stop_policy", mapGetDefault(expL, "capacity_stop", "disabled"), mapGetDefault(expR, "capacity_stop", "disabled"), false, "common")
	if expL["resource_comparison"] != nil || expR["resource_comparison"] != nil {
		check("resource_window_policy", expL["resource_comparison"], expR["resource_comparison"], false, "performance")
	}
	for _, p := range commonIdentityPaths {
		check(p, pathGet(leftMap, p), pathGet(rightMap, p), false, "common")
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
		check(p, pathGet(leftMap, p), pathGet(rightMap, p), chosen == "model" || (quantization && key != "template_sha256"), "common")
	}

	darwin := asString(left.EnvironmentStart["platform"]) == "Darwin" && asString(right.EnvironmentStart["platform"]) == "Darwin"
	normPower := func(v any) any {
		if !ValidPowerPolicy(v) || asBool(asMap(v)["power_mode_supported"]) {
			return v
		}
		cp := shallowCopyMap(asMap(v))
		cp["power_mode"] = "not_supported"
		return cp
	}
	for _, sec := range []string{"generation", "execution", "conditions", "telemetry"} {
		secA, secB, keySet := asMap(left.Config[sec]), asMap(right.Config[sec]), map[string]struct{}{}
		for k := range secA {
			keySet[k] = struct{}{}
		}
		for k := range secB {
			keySet[k] = struct{}{}
		}
		for _, k := range sortedKeys(keySet) {
			if sec == "conditions" && darwin && (k == "governor" || k == "epp" || k == "require_epp_match") {
				continue
			}
			p, impact := sec+"."+k, "common"
			if sec == "telemetry" || k == "ac_online" || k == "profile" || k == "governor" || k == "epp" || k == "background_load" {
				impact = "performance"
			}
			va, vb := secA[k], secB[k]
			if sec == "conditions" && k == "macos_power_policy" {
				va, vb = normPower(va), normPower(vb)
			}
			check("config."+p, va, vb, p == spec.allowedPath, impact)
		}
	}
	check("config.engine.startup_args",
		ComparableArguments(stringSlice(asMap(left.Config["engine"])["startup_args"]), spec.excludedArgs...),
		ComparableArguments(stringSlice(asMap(right.Config["engine"])["startup_args"]), spec.excludedArgs...), false, "common")

	sideWorkloads := make([]map[string]any, 0, 2)
	for _, it := range []struct {
		td   *TrialData
		raw  map[string]any
		side string
	}{{left, leftMap, "left"}, {right, rightMap, "right"}} {
		check(it.side+".identity_verified", pathGet(it.raw, "identity.verification"), "verified", false, "common")
		check(it.side+".complete", it.td.Summary["completeness"], "complete", false, "common")
		w, _ := trialWorkload(it.td)
		if canonical == "cache_policy" && chosen == "config" {
			var cv any = "verified"
			if cr := cacheQualification(it.td, w); len(cr) > 0 {
				cv = cr
			}
			check(it.side+".cache_sequence_evidence", cv, "verified", false, "common")
		}
		if w["input_target_tokens"] != nil {
			check(it.side+".input_target_match", pathGet(it.raw, "summary.input_target_check.status"), "matched", false, "common")
		}
		cw := map[string]any{
			"input_tolerance_tokens": mapGetDefault(w, "input_tolerance_tokens", 0),
			"position_cases":         mapGetDefault(w, "position_cases", []any{}),
			"repeat_case_orders":     mapGetDefault(w, "repeat_case_orders", []any{}),
		}
		for _, k := range comparisonWorkloadKeys {
			cw[k] = w[k]
		}
		if cw["input_target_tokens"] == nil {
			cw["input_target_tokens"] = "not_targeted"
		}
		for _, opt := range []string{"output_mode", "cache_protocol"} {
			if v, ok := w[opt]; ok {
				cw[opt] = v
			}
		}
		sideWorkloads = append(sideWorkloads, cw)
		if it.side == "right" {
			check("task_protocol", sideWorkloads[0], sideWorkloads[1], false, "common")
		}
		if eff := asMap(pathGet(it.raw, "identity.effective_parameters.parameters")); !(engineMode && localProfile) && len(eff) > 0 {
			gen := asMap(it.td.Config["generation"])
			for _, k := range csGenKeys {
				obs, req := asMap(eff[k]), gen[k]
				var actual any
				if asString(obs["verification"]) == "verified" {
					actual = obs["effective"]
					if rf, okR := strictFiniteFloat(req); okR {
						if af, okA := strictFiniteFloat(actual); okA && math.Abs(af-rf) <= math.Max(1e-6*math.Max(math.Abs(af), math.Abs(rf)), 1e-6) {
							actual = req
						}
					}
				}
				check(it.side+".effective."+k, actual, req, false, "common")
			}
		}
	}

	blockers := []string{}
	for _, c := range conditions {
		if st := asString(c["status"]); asString(c["impact"]) == "common" && st != "same" && st != "allowed_difference" {
			blockers = append(blockers, asString(c["field"])+":"+st)
		}
	}
	if chosen == "side-by-side" {
		blockers = append(blockers, "side_by_side_has_no_controlled_deltas")
	}
	if engineMode {
		blockers = append(blockers, enginePairBlockers(left.Config, right.Config)...)
	} else if localProfile {
		blockers = append(blockers, "local_engine_controlled_comparison_not_supported")
	}
	if chosen == "config" && spec.allowedPath != "" && deepEqualJSON(pathGet(left.Config, spec.allowedPath), pathGet(right.Config, spec.allowedPath)) {
		blockers = append(blockers, "declared_factor_did_not_change")
	}
	common := len(blockers) == 0
	qualReady := common && !slices.ContainsFunc(conditions, func(c map[string]any) bool {
		st := asString(c["status"])
		return asString(c["impact"]) == "quality" && st != "same" && st != "allowed_difference"
	})
	compReady := common && !slices.ContainsFunc(conditions, func(c map[string]any) bool {
		return asString(c["field"]) == "run.definition_versions.measurement" && asString(c["status"]) != "same"
	})
	compA, compB := asMap(left.Summary["completion_rate"])["value"], asMap(right.Summary["completion_rate"])["value"]
	var compDiff any
	if compReady && compA != nil && compB != nil {
		compDiff = subScalar(compB, compA)
	}
	lims := []string{"performance_environment_and_overhead_binding_pending", "no_automatic_winner_or_causal_attribution"}
	if chosen == "config" && canonical == "cache_policy" {
		lims = append(lims, "cache_policy_difference_does_not_require_cache_hits", "ordered_probe_warmup_and_request_sequence_scope_only")
	}
	obsDiff, err := observedDifferences(left, right, conditions)
	if err != nil {
		return nil, err
	}
	result := map[string]any{
		"definition": "phase2.v4", "mode": chosen, "factor": factor, "conditions": conditions,
		"quality_differences":        qualityDifferences(left, right, qualReady),
		"eligibility":                map[string]any{"completion": compReady, "quality": qualReady, "performance": false},
		"completion_rate_difference": compDiff, "blockers": blockers, "limitations": lims,
		"calibration_status": []map[string]any{
			{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
			{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
		},
		"observed_differences": obsDiff,
	}
	if quantGate != nil {
		result["quantization_qualification"] = quantGate
	}
	return result, nil
}

func unionKeys[K comparable, V any](a, b map[K]V, cmpFn func(K, K) int) []K {
	keys := make([]K, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, cmpFn)
	return keys
}

func qualityDifferences(left, right *TrialData, eligible bool) []map[string]any {
	type qKey struct {
		mid, stat, cat string
		hasCat         bool
	}
	index := func(td *TrialData) map[qKey]map[string]any {
		out := map[qKey]map[string]any{}
		for _, m := range asMapSlice(td.Summary["metric_observations"]) {
			if mid := asString(m["metric_id"]); strings.HasPrefix(mid, "Q") && m["request_id"] == nil {
				cat := asMap(m["group"])["category"]
				out[qKey{mid, asString(m["statistic"]), asString(cat), cat != nil}] = m
			}
		}
		return out
	}
	a, b := index(left), index(right)
	keys := unionKeys(a, b, func(x, y qKey) int {
		return cmp.Or(cmp.Compare(x.mid, y.mid), cmp.Compare(x.stat, y.stat), cmp.Compare(x.cat, y.cat))
	})
	rows := make([]map[string]any, len(keys))
	for i, k := range keys {
		fa, fb := a[k], b[k]
		same := fa != nil && fb != nil && deepEqualJSON(fa["definition_version"], fb["definition_version"]) &&
			deepEqualJSON(fa["unit"], fb["unit"]) && deepEqualJSON(fa["source"], fb["source"]) && deepEqualJSON(fa["layer"], fb["layer"])
		allowed := eligible && same && fa["value"] != nil && fb["value"] != nil && fa["comparison_eligible"] == true && fb["comparison_eligible"] == true
		var lv, rv, dv, unit, catVal any
		if k.hasCat {
			catVal = k.cat
		}
		if fa != nil {
			lv = fa["value"]
		}
		if fb != nil {
			rv = fb["value"]
		}
		if allowed {
			dv = subScalar(fb["value"], fa["value"])
		}
		if same {
			unit = fa["unit"]
		}
		rows[i] = map[string]any{"metric_id": k.mid, "statistic": k.stat, "category": catVal, "left": lv, "right": rv, "difference": dv, "eligible": allowed, "unit": unit}
	}
	return rows
}

func observedDifferences(left, right *TrialData, conditions []map[string]any) (map[string]any, error) {
	bundleTasks := func(td *TrialData) ([]byte, error) {
		byID, sels := indexCasesByID(td.Bundle), stringSlice(td.Selection["case_ids"])
		cases := make([]map[string]any, len(sels))
		for i, cid := range sels {
			cases[i] = byID[cid]
		}
		return canonicaljson.MarshalCompact(map[string]any{"cases": cases, "answer_policy": td.Bundle["answer_policy"], "task_protocol": td.Bundle["task_protocol"]})
	}
	tL, err1 := bundleTasks(left)
	tR, err2 := bundleTasks(right)
	if err1 != nil {
		return nil, err1
	}
	if err2 != nil {
		return nil, err2
	}
	taskMatch := bytes.Equal(tL, tR)
	cL, cR := asMap(left.Summary["counts"]), asMap(right.Summary["counts"])
	denomMatch := deepEqualJSON(cL["planned"], cR["planned"]) && deepEqualJSON(cL["valid_executed"], cR["valid_executed"])
	dL, dR := asMap(left.Run["definition_versions"]), asMap(right.Run["definition_versions"])
	toolMatch := isTruthy(left.Run["tool_version"]) && deepEqualJSON(left.Run["tool_version"], right.Run["tool_version"])
	measMatch, scoreMatch := deepEqualJSON(dL["measurement"], dR["measurement"]), deepEqualJSON(dL["scoring"], dR["scoring"])
	protoMatch, condDiffs := true, []map[string]any{}
	for _, c := range conditions {
		if asString(c["field"]) == "task_protocol" && asString(c["status"]) != "same" {
			protoMatch = false
		}
		if asString(c["status"]) != "same" {
			condDiffs = append(condDiffs, c)
		}
	}
	complete := asString(left.Summary["completeness"]) == "complete" && asString(right.Summary["completeness"]) == "complete"
	compL, compR := asMap(left.Summary["completion_rate"])["value"], asMap(right.Summary["completion_rate"])["value"]
	var compDiff any
	if taskMatch && protoMatch && toolMatch && measMatch && denomMatch && compL != nil && compR != nil {
		compDiff = subScalar(compR, compL)
	}
	reasons := []string{}
	for _, chk := range []struct {
		r  string
		ok bool
	}{
		{"task_content_mismatch", taskMatch}, {"task_protocol_mismatch", protoMatch}, {"denominator_mismatch", denomMatch},
		{"tool_version_mismatch", toolMatch}, {"measurement_definition_mismatch", measMatch},
		{"scoring_identity_mismatch", scoreMatch}, {"quality_incomplete", complete},
	} {
		if !chk.ok {
			reasons = append(reasons, chk.r)
		}
	}
	return map[string]any{
		"scope": "observed_samples_only_no_causal_attribution",
		"sample_scope": []map[string]any{
			{"run_id": left.Run["run_id"], "case_ids": left.Selection["case_ids"], "counts": left.Summary["counts"], "completeness": left.Summary["completeness"]},
			{"run_id": right.Run["run_id"], "case_ids": right.Selection["case_ids"], "counts": right.Summary["counts"], "completeness": right.Summary["completeness"]},
		},
		"condition_differences": condDiffs,
		"completion_rate":       map[string]any{"left": compL, "right": compR, "difference": compDiff},
		"quality":               qualityDifferences(left, right, taskMatch && protoMatch && toolMatch && scoreMatch && denomMatch && complete),
		"per_case":              pairedRequestScores(left, right),
		"performance":           observedPerfRows(left, right),
		"reasons":               reasons, "performance_requires_existing_metric_qualification": true,
	}, nil
}

func pairedRequestScores(left, right *TrialData) []map[string]any {
	type occ struct {
		cid string
		n   int
	}
	idx := func(td *TrialData) map[occ]map[string]any {
		cnt, out := map[string]int{}, map[occ]map[string]any{}
		for _, r := range td.Requests {
			cid := asString(r["case_id"])
			out[occ{cid, cnt[cid]}] = r
			cnt[cid]++
		}
		return out
	}
	a, b := idx(left), idx(right)
	keys := unionKeys(a, b, func(x, y occ) int { return cmp.Or(cmp.Compare(x.cid, y.cid), cmp.Compare(x.n, y.n)) })
	rows := make([]map[string]any, len(keys))
	for i, k := range keys {
		var sA, sB, stA, stB any
		if r := a[k]; r != nil {
			sA, stA = r["score"], r["execution_state"]
		}
		if r := b[k]; r != nil {
			sB, stB = r["score"], r["execution_state"]
		}
		rows[i] = map[string]any{"case_id": k.cid, "occurrence": k.n, "left": sA, "right": sB, "execution_states": []any{stA, stB}}
	}
	return rows
}

func observedPerfRows(left, right *TrialData) []map[string]any {
	type pKey struct {
		code, stat, cat, cid, src string
		hasCat, hasCID, hasSrc    bool
	}
	index := func(td *TrialData) map[pKey][]map[string]any {
		byID := map[string]map[string]any{}
		for _, r := range td.Requests {
			if rid, ok := r["request_id"].(string); ok {
				byID[rid] = r
			}
		}
		idx := map[pKey][]map[string]any{}
		for _, m := range asMapSlice(td.Summary["metric_observations"]) {
			code := asString(m["metric_id"])
			if !strings.HasPrefix(code, "L") && !strings.HasPrefix(code, "C") {
				continue
			}
			var cid any
			if isTruthy(m["request_id"]) {
				cid = asMap(byID[asString(m["request_id"])])["case_id"]
			}
			cat, src := asMap(m["group"])["category"], m["source"]
			k := pKey{code, asString(m["statistic"]), asString(cat), asString(cid), asString(src), cat != nil, cid != nil, src != nil}
			idx[k] = append(idx[k], m)
		}
		return idx
	}
	idxL, idxR := index(left), index(right)
	var keys []pKey
	for k := range idxL {
		if len(idxL[k]) == 1 && len(idxR[k]) == 1 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y pKey) int {
		return cmp.Or(cmp.Compare(x.code, y.code), cmp.Compare(x.stat, y.stat), cmp.Compare(x.cat, y.cat), cmp.Compare(x.cid, y.cid), cmp.Compare(x.src, y.src))
	})
	rows := []map[string]any{}
	for _, k := range keys {
		a, b := idxL[k][0], idxR[k][0]
		if !deepEqualJSON(a["definition_version"], b["definition_version"]) || !deepEqualJSON(a["source"], b["source"]) ||
			!deepEqualJSON(a["layer"], b["layer"]) || !deepEqualJSON(a["unit"], b["unit"]) {
			continue
		}
		var lv, rv, catVal, cidVal, srcVal any
		if _, ok := strictFiniteFloat(a["value"]); ok {
			lv = a["value"]
		}
		if _, ok := strictFiniteFloat(b["value"]); ok {
			rv = b["value"]
		}
		if k.hasCat {
			catVal = k.cat
		}
		if k.hasCID {
			cidVal = k.cid
		}
		if k.hasSrc {
			srcVal = k.src
		}
		lLim, _ := toAnySlice(a["limitations"])
		rLim, _ := toAnySlice(b["limitations"])
		if lLim == nil {
			lLim = []any{}
		}
		if rLim == nil {
			rLim = []any{}
		}
		rows = append(rows, map[string]any{
			"metric_id": k.code, "statistic": k.stat, "category": catVal, "case_id": cidVal, "source": srcVal,
			"unit": a["unit"], "left": lv, "right": rv, "difference": nil, "eligible": false,
			"reasons": []string{"performance_evidence_not_supplied"}, "left_limits": lLim, "right_limits": rLim,
			"sample_counts": []any{a["sample_count"], b["sample_count"]},
		})
	}
	return rows
}
