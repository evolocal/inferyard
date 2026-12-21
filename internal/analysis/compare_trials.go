package analysis

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

const (
	cacheProtocolPrism               = "prism_prefix_reuse.v1"
	engineComparisonPending          = "engine_verdict_requires_block_comparison"
	ComparisonPlanDefinition         = config.ComparisonPlanDefinition
	ComparisonBlocks                 = config.ComparisonBlocks
	EngineComparisonV1Definition     = "engine-comparison.v1"
	EngineComparisonV2Definition     = "engine-comparison.v2"
	engineComparisonMinBlocks        = 3
	ComparisonPlanRequired           = "comparison_plan_required"
	ComparisonHistoryCancelled       = "comparison_history_cancelled"
	ComparisonHistoryFailed          = "comparison_history_failed"
	ComparisonHistoryIncomplete      = "comparison_history_incomplete"
	ComparisonPlanHashMismatch       = "comparison_plan_hash_mismatch"
	ComparisonPlannedRunMissing      = "planned_run_missing"
	ComparisonHandoffMissing         = "comparison_handoff_missing"
	ComparisonHandoffBroken          = "comparison_handoff_broken"
	ComparisonHandoffSlotMismatch    = "comparison_handoff_slot_mismatch"
	ComparisonServiceIdentityMissing = "comparison_service_identity_missing"
	ComparisonServiceIdentityInvalid = "comparison_service_identity_invalid"
	ComparisonServiceNotReplaced     = "comparison_service_not_replaced"
)

type ComparisonSlot = config.ComparisonSlot
type CompareTrialsOptions struct{ Mode string }
type factorSpec struct {
	allowedPath  string
	excludedArgs []string
}
type engineMetricSpec struct {
	name, metricID, crossDisplayMsg string
	higherIsBetter, crossJudged     bool
}
type trialStartupObs struct {
	observed                                       bool
	status                                         string
	verified, observedCnt, mismatchCnt, unverified int64
	mismatches                                     []string
	params                                         dict
}

var (
	locationFlags          = map[string]bool{"-m": true, "--model": true, "--host": true, "--port": true, "-a": true, "--alias": true}
	legacyEngineFields     = map[string]bool{"config.engine.release": true, "config.engine.binary_sha256": true, "identity.runtime_library_hashes": true, "config.conditions.cache_policy": true}
	engineDifferences      = []string{"config.engine.family", "config.engine.installation_sha256", "config.engine.startup_args", "identity.runtime_library_hashes"}
	modelFormatDifferences = []string{"config.model.kind", "config.model.local_path", "config.model.repo", "config.model.revision", "config.model.packing", "config.model.template_sha256"}
	engineTuningKeys       = []string{"flash_attention", "batch_size", "ubatch_size", "kv_cache_type_k", "kv_cache_type_v", "gpu_layers"}
	mlxTuningKeys          = []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"}
	llamaOptionKey         = map[string]string{
		"-fa": "flash_attention", "--flash-attn": "flash_attention", "-b": "batch_size", "--batch-size": "batch_size",
		"-ub": "ubatch_size", "--ubatch-size": "ubatch_size", "-ctk": "kv_cache_type_k", "--cache-type-k": "kv_cache_type_k",
		"-ctv": "kv_cache_type_v", "--cache-type-v": "kv_cache_type_v", "-ngl": "gpu_layers", "--gpu-layers": "gpu_layers", "--n-gpu-layers": "gpu_layers",
	}
	lineageBaseFields = []string{"base_repo", "base_revision", "base_artifacts", "tokenizer_sha256", "conversion_tool_sha256", "conversion_recipe_sha256", "quantization_tool_sha256"}
	compareFactors    = map[string]factorSpec{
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
	localIdentityPaths  = []string{"config.definition", "config.engine.family", "config.engine.installation_sha256", "config.model.kind", "config.model.local_path"}
	modelCheckKeys      = []string{"repo", "revision", "local_path", "packing", "template_sha256"}
	engineSideScopeKeys = []string{"model", "engine", "generation", "conditions", "execution", "safety"}
	structuralColdCache = map[string]string{"mlx-lm": "formal_server_no_prompt_cache_reuse", "omlx": "formal_server_no_prompt_cache_reuse"}
	engineBlockMetrics  = []engineMetricSpec{
		{"first_content_ms", "L01", "display_only_first_output_token_not_aligned", false, false},
		{"first_body_text_ms", "L09", "", false, true},
		{"e2e_ms", "L03", "display_only_output_length_unmatched", false, false},
		{"output_tokens_per_second", "L04", "display_only_output_length_unmatched", true, false},
		{"client_decode_interval_ms", "L08", "", false, true},
	}
)

func ComparisonInput(root string, bindUnsealed bool) (*TrialData, error) {
	td, err := ReadTrial(root, ReadTrialOptions{AllowUnsealed: true})
	if err == nil {
		err = VerifyMetricReferences(td.Root, td.Evidence, asMapSlice(td.Summary["metric_observations"]))
	}
	if err != nil {
		return nil, err
	}
	manifestSHA := pick[any](td.HasManifestSHA256, td.ManifestSHA256, nil)
	ref := dict{"run_id": td.Run["run_id"], "path": td.Root, "manifest_sha256": manifestSHA}
	if bindUnsealed && manifestSHA == nil {
		dig, err := canonicaljson.Digest(td.ComparisonMap(), true)
		if err != nil {
			return nil, err
		}
		ref["unsealed_content_sha256"] = dig
	}
	td.SourceRef = ref
	return td, nil
}

func VerifyMetricReferences(root string, trial *evidence.TrialEvidence, observations []map[string]any) error {
	checked, cached := map[string]bool{}, map[string]*evidence.TrialEvidence{}
	for _, metric := range observations {
		for _, ref := range asMapSlice(metric["evidence_refs"]) {
			raw, _ := canonicaljson.MarshalCompact(ref)
			if checked[string(raw)] {
				continue
			}
			active := trial
			if active == nil && ref["member"] != nil {
				if target, err := evidence.LocalFile(root, asString(ref["path"])); err == nil {
					parent := filepath.Dir(target)
					if active = cached[parent]; active == nil {
						if loaded, err := evidence.LoadTrialEvidence(parent, evidence.LoadOptions{AllowUnsealed: true}); err == nil {
							cached[parent], active = loaded, loaded
						}
					}
				}
			}
			if err := evidence.VerifyReference(root, ref, active); err != nil {
				return err
			}
			checked[string(raw)] = true
		}
	}
	return nil
}

func ComparableArguments(args []string, extraExcluded ...string) []string {
	drop := maps.Clone(locationFlags)
	for _, f := range extraExcluded {
		drop[f] = true
	}
	return stripFlags(args, drop)
}

func isKnownValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != "" && x != "unknown"
	case dict:
		if len(x) == 0 {
			return false
		}
		for _, val := range x {
			if !isKnownValue(val) {
				return false
			}
		}
		return true
	default:
		items, ok := toAnySlice(v)
		return !ok || !slices.ContainsFunc(items, func(it any) bool { return !isKnownValue(it) })
	}
}

func trialWorkload(td *TrialData) (dict, bool) {
	if td == nil || td.Plan == nil || td.Run == nil {
		return nil, false
	}
	trials := asMapSlice(td.Plan["trials"])
	if i := slices.IndexFunc(trials, func(t dict) bool { return deepEqualJSON(t["trial_id"], td.Run["trial_id"]) }); i >= 0 {
		ws := asMapSlice(asMap(td.Plan["experiment"])["workloads"])
		if j := slices.IndexFunc(ws, func(w dict) bool { return deepEqualJSON(w["workload_id"], trials[i]["workload_id"]) }); j >= 0 {
			return ws[j], true
		}
	}
	return nil, false
}

func isSameAssetPair(lf, rf string) bool {
	return (lf == "mlx-lm" && rf == "omlx") || (lf == "omlx" && rf == "mlx-lm")
}
func isCrossFormatPair(lf, rf string) bool {
	return (lf == "llama-cpp" && strIn(rf, "mlx-lm", "omlx")) || (rf == "llama-cpp" && strIn(lf, "mlx-lm", "omlx"))
}
func enginePairBlockers(leftCfg, rightCfg dict) []string {
	if !evidence.IsLocalConfig(leftCfg) || !evidence.IsLocalConfig(rightCfg) {
		return []string{"engine_mode_requires_local_profile"}
	}
	lf, rf := asMap(leftCfg["engine"])["family"], asMap(rightCfg["engine"])["family"]
	ls, rs, same := asString(lf), asString(rf), deepEqualJSON(lf, rf)
	return appendConds(nil,
		condTag{same, "engine_family_did_not_change"},
		condTag{!same && !isSameAssetPair(ls, rs) && !isCrossFormatPair(ls, rs), "unsupported_engine_pair"},
		condTag{isSameAssetPair(ls, rs) && (asString(asMap(leftCfg["model"])["kind"]) != "directory" || asString(asMap(rightCfg["model"])["kind"]) != "directory"), "engine_mode_requires_directory_model"},
		condTag{true, engineComparisonPending},
	)
}

func observeEngineTuningForTrial(td *TrialData, keys []string) (map[string]dict, error) {
	eng := asMap(td.Config["engine"])
	family, observed := asString(eng["family"]), map[string]string{}
	if family == "llama-cpp" {
		args := stringSlice(eng["startup_args"])
		for idx, arg := range args {
			name, inline, hasEq := strings.Cut(arg, "=")
			if key, ok := llamaOptionKey[name]; ok {
				if hasEq && inline != "" {
					observed[key] = inline
				} else if !hasEq && idx+1 < len(args) {
					observed[key] = args[idx+1]
				} else {
					return nil, &ContractError{Field: "config.engine.startup_args", Reason: key + " without value"}
				}
			}
		}
	}
	var obsParams dict
	if td != nil && td.Evidence != nil {
		if obs, err := optionalObservation(td.Evidence, "startup_parameters", "pre_idle"); err == nil {
			obsParams = asMap(obs["parameters"])
		}
	}
	out := make(map[string]dict, len(keys))
	for _, k := range keys {
		entry := asMap(obsParams[k])
		if st := asString(entry["status"]); entry["observed"] != nil || entry["requested"] != nil {
			row := pick(entry["observed"] != nil,
				dict{"value": entry["observed"], "source": entry["source"], "missing_reason": nil},
				dict{"value": nil, "source": nil, "missing_reason": "startup_parameter_unverified", "requested": entry["requested"]},
			)
			setIf(row, entry["observed"] != nil && st == "mismatch" && entry["requested"] != nil, "requested", entry["requested"])
			setIf(row, st != "", "verification", st)
			out[k] = row
		} else if family == "llama-cpp" && slices.Contains(engineTuningKeys, k) {
			out[k] = dict{"value": firstStr(observed[k], "engine_default"), "source": "verified_startup_args", "missing_reason": nil}
		} else {
			out[k] = dict{"value": nil, "source": nil, "missing_reason": family + "_load_parameters_not_exposed"}
		}
	}
	return out, nil
}

func classifyStartupStatus(verified, observed, mismatch, unverified int64) string {
	return firstCond(
		condTag{mismatch > 0, "mismatch"}, condTag{verified > 0 && unverified == 0, "verified"},
		condTag{unverified > 0, "unverified"}, condTag{observed > 0, "observed"}, condTag{true, "not_observed"},
	)
}
func extractTrialStartupObs(td *TrialData) trialStartupObs {
	if td == nil || td.Evidence == nil {
		return trialStartupObs{status: "not_observed"}
	}
	obs, err := optionalObservation(td.Evidence, "startup_parameters", "pre_idle")
	if err != nil || len(obs) == 0 {
		return trialStartupObs{status: "not_observed"}
	}
	sum := asMap(obs["summary"])
	v, o, m, u := intOf(sum["verified_count"]), intOf(sum["observed_count"]), intOf(sum["mismatch_count"]), intOf(sum["unverified_count"])
	mis := stringSlice(sum["mismatches"])
	sort.Strings(mis)
	return trialStartupObs{true, classifyStartupStatus(v, o, m, u), v, o, m, u, mis, asMap(obs["parameters"])}
}
func aggregateStartupObs(obs []trialStartupObs) TuningStartupSummary {
	var sum TuningStartupSummary
	mis := strSet{}
	for _, st := range obs {
		if st.observed {
			sum.TrialsVerified++
		}
		sum.VerifiedCount, sum.ObservedCount = sum.VerifiedCount+st.verified, sum.ObservedCount+st.observedCnt
		sum.MismatchCount, sum.UnverifiedCount = sum.MismatchCount+st.mismatchCnt, sum.UnverifiedCount+st.unverified
		mis.add(st.mismatches...)
	}
	sum.Mismatches, sum.Status = mis.sorted(), classifyStartupStatus(sum.VerifiedCount, sum.ObservedCount, sum.MismatchCount, sum.UnverifiedCount)
	return sum
}
func summarizeStartupVerification(ordered []*TrialData) (dict, bool) {
	sum := aggregateStartupObs(mapSlice(ordered, extractTrialStartupObs))
	if sum.TrialsVerified == 0 {
		return nil, false
	}
	return dict{
		"trials_verified": sum.TrialsVerified, "verified_count": sum.VerifiedCount, "observed_count": sum.ObservedCount,
		"mismatch_count": sum.MismatchCount, "unverified_count": sum.UnverifiedCount, "mismatches": sum.Mismatches,
	}, sum.MismatchCount > 0
}

func cacheQualification(td *TrialData, workload dict) []string {
	obs, policy, warmRaw := asMap(td.Summary["cache_observations"]), asString(asMap(td.Config["conditions"])["cache_policy"]), asMap(td.Config["execution"])["warmup_count"]
	if early := firstCond(
		condTag{asString(workload["cache_protocol"]) != cacheProtocolPrism, "cache_protocol_not_frozen"},
		condTag{obs == nil || asString(obs["definition"]) != "observed_prefix_reuse_sequence.v1", "cache_observations_missing"},
		condTag{!strIn(policy, "enabled", "disabled"), "cache_policy_unknown"},
		condTag{!IsNonNegInt(warmRaw, 3), "cache_warmup_history_unknown"},
	); early != "" {
		return []string{early}
	}
	warmups, reqs, rows := int(intOf(warmRaw)), td.Requests, asMapSlice(obs["rows"])
	probes := pick(len(rows) > 0 && asString(rows[0]["phase"]) == "probe", 2, 0)
	if len(reqs) == 0 || len(rows) != probes+warmups+len(reqs) {
		return []string{"cache_history_incomplete"}
	}
	reasons, seenIDs := strSet{}, map[string]bool{}
	for i, row := range rows {
		phase, expected := pick(i < probes, "probe", pick(i < probes+warmups, "warmup", "formal")), policy == "enabled" && i != 0
		ord, okO := strictInt(row["ordinal"])
		reqReuse, okB := row["requested_reuse"].(bool)
		countsOK := IsNonNegInt(row["cached_prompt_tokens"], math.MaxInt64) && IsNonNegInt(row["processed_prompt_tokens"], math.MaxInt64)
		reasons.addConds(
			condTag{!okO || ord != int64(i+1) || asString(row["phase"]) != phase || asString(row["execution_state"]) != "completed" || !okB || reqReuse != expected || row["missing_reason"] != nil || asString(row["source"]) != timing.Definition, "cache_history_unknown_or_inconsistent"},
			condTag{!countsOK, "cache_counts_missing"},
			condTag{countsOK && !expected && intOf(row["cached_prompt_tokens"]) != 0, "cache_reuse_contradicts_request"},
		)
		if phase == "formal" {
			req := reqs[i-probes-warmups]
			reasons.addIf(asString(req["execution_state"]) != "completed" || !deepEqualJSON(row["request_id"], req["request_id"]) || !deepEqualJSON(row["case_id"], req["case_id"]), "cache_formal_history_mismatch")
		}
		if rid := asString(row["request_id"]); rid == "" || seenIDs[rid] {
			reasons.add("cache_request_identity_ambiguous")
		} else {
			seenIDs[rid] = true
		}
	}
	return reasons.sorted()
}

func quantizationQualification(left, right *TrialData) dict {
	reasons, lineages := strSet{}, make([]dict, 0, 2)
	checkSide := func(label string, td *TrialData) {
		workload, ok := trialWorkload(td)
		if !ok {
			reasons.add(label + ":lineage_invalid")
			return
		}
		decl := asMap(workload["model_lineage"])
		if len(decl) == 0 || !isTruthy(workload["model_lineage_records"]) {
			reasons.add(label + ":lineage_or_receipts_missing")
			return
		}
		model := asMap(td.Config["model"])
		sha, has := model["sha256"]
		reasons.addConds(
			condTag{(has && !deepEqualJSON(decl["output_sha256"], sha)) || !deepEqualJSON(decl["packing"], model["packing"]), label + ":output_binding_mismatch"},
			condTag{!hasExactMapKeys(asMap(td.Config["quantization_artifact_binding"]), "root", "files"), label + ":artifact_file_bindings_missing"},
		)
		lineages = append(lineages, decl)
	}
	checkSide("left", left)
	checkSide("right", right)
	if len(lineages) != 2 {
		reasons.add("two_complete_lineages_required")
	} else {
		for _, k := range lineageBaseFields {
			reasons.addIf(!deepEqualJSON(lineages[0][k], lineages[1][k]), "same_base_mismatch:"+k)
		}
		reasons.addIf(deepEqualJSON(lineages[0]["packing"], lineages[1]["packing"]) || deepEqualJSON(lineages[0]["output_sha256"], lineages[1]["output_sha256"]), "quantization_factor_not_different")
	}
	return dict{
		"definition": "same_base_quantization.v1", "eligible": len(reasons) == 0, "reasons": reasons.sorted(), "file_verification": []dict{},
		"limitations": []string{"local_file_and_receipt_identity_not_author_authentication", "performance_qualification_is_separate"},
	}
}

func sameMetricCompat(a, b dict) bool {
	return a != nil && b != nil && deepEqualJSON(a["definition_version"], b["definition_version"]) &&
		deepEqualJSON(a["unit"], b["unit"]) && deepEqualJSON(a["source"], b["source"]) && deepEqualJSON(a["layer"], b["layer"])
}

func CompareTrials(left, right *TrialData, opts CompareTrialsOptions) (map[string]any, error) {
	leftMap, rightMap := left.ComparisonMap(), right.ComparisonMap()
	declaredL, declaredR := pathGet(left.Plan, "experiment.comparison"), pathGet(right.Plan, "experiment.comparison")
	chosen := firstStr(opts.Mode, pick(deepEqualJSON(declaredL, declaredR), asString(asMap(declaredL)["mode"]), "side-by-side"))
	if !strIn(chosen, "model", "config", "side-by-side", "engine") {
		return nil, &EvidenceError{Code: "unsupported_comparison_mode"}
	}
	conditions, localProfile, engineMode := []dict{}, evidence.IsLocalConfig(left.Config) || evidence.IsLocalConfig(right.Config), chosen == "engine"
	engineAllowed := strSet{}
	if engineMode {
		engineAllowed.add(engineDifferences...)
		if isCrossFormatPair(asString(asMap(left.Config["engine"])["family"]), asString(asMap(right.Config["engine"])["family"])) {
			engineAllowed.add(modelFormatDifferences...)
		}
	}
	check := func(field string, a, b any, allowed bool, impact string) {
		if engineMode && localProfile && legacyEngineFields[field] {
			return
		}
		impact = pick(field == "run.definition_versions.scoring", "quality", pick(field == "run.definition_versions.measurement", "performance", impact))
		state := pick(!(isKnownValue(a) && isKnownValue(b)), "unknown", pick(deepEqualJSON(a, b), "same", pick(allowed || engineAllowed.has(field), "allowed_difference", "different")))
		conditions = append(conditions, dict{"field": field, "left": a, "right": b, "status": state, "impact": impact})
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
		canonical = strings.TrimPrefix(asString(factor), "conditions.")
	}
	spec, hasFactor := compareFactors[canonical]
	if chosen == "config" && (canonical == "" || !hasFactor) {
		spec = factorSpec{}
		check("supported_config_factor", factor, nil, false, "common")
	}
	quantization := chosen == "config" && canonical == "quantization"
	var quantGate dict
	if quantization {
		quantGate = quantizationQualification(left, right)
		check("same_base_quantization", pick[any](asBool(quantGate["eligible"]), "verified", nil), "verified", false, "common")
	}
	safetyVal := func(exp dict) any {
		s := asMap(exp["safety"])
		if len(s) == 0 {
			return "disabled"
		}
		out := make(dict, len(s))
		for k, v := range s {
			out[k] = firstNonNil(v, "disabled")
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
	for _, p := range pick(localProfile, append(slices.Clone(commonIdentityPaths), localIdentityPaths...), commonIdentityPaths) {
		check(p, pathGet(leftMap, p), pathGet(rightMap, p), false, "common")
	}
	for _, key := range modelCheckKeys {
		if !(localProfile && key == "local_path") {
			p := "config.model." + key
			check(p, pathGet(leftMap, p), pathGet(rightMap, p), chosen == "model" || (quantization && key != "template_sha256"), "common")
		}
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
	for _, sec := range [4]string{"generation", "execution", "conditions", "telemetry"} {
		secA, secB := asMap(left.Config[sec]), asMap(right.Config[sec])
		for _, k := range unionKeys(secA, secB, cmp.Compare) {
			if sec == "conditions" && darwin && strIn(k, "governor", "epp", "require_epp_match") {
				continue
			}
			impact := pick(sec == "telemetry" || strIn(k, "ac_online", "profile", "governor", "epp", "background_load"), "performance", "common")
			va, vb := secA[k], secB[k]
			if sec == "conditions" && k == "macos_power_policy" {
				va, vb = normPower(va), normPower(vb)
			}
			check("config."+sec+"."+k, va, vb, sec+"."+k == spec.allowedPath, impact)
		}
	}
	check("config.engine.startup_args",
		ComparableArguments(stringSlice(asMap(left.Config["engine"])["startup_args"]), spec.excludedArgs...),
		ComparableArguments(stringSlice(asMap(right.Config["engine"])["startup_args"]), spec.excludedArgs...), false, "common")
	var sideWorkloads [2]dict
	inspectSide := func(idx int, side string, td *TrialData, raw dict) {
		check(side+".identity_verified", pathGet(raw, "identity.verification"), "verified", false, "common")
		check(side+".complete", td.Summary["completeness"], "complete", false, "common")
		w, _ := trialWorkload(td)
		if canonical == "cache_policy" && chosen == "config" {
			cr := cacheQualification(td, w)
			check(side+".cache_sequence_evidence", pick[any](len(cr) == 0, "verified", cr), "verified", false, "common")
		}
		if w["input_target_tokens"] != nil {
			check(side+".input_target_match", pathGet(raw, "summary.input_target_check.status"), "matched", false, "common")
		}
		cw := dict{
			"input_tolerance_tokens": mapGetDefault(w, "input_tolerance_tokens", 0), "position_cases": mapGetDefault(w, "position_cases", []any{}),
			"repeat_case_orders": mapGetDefault(w, "repeat_case_orders", []any{}), "purpose": w["purpose"], "protocol": w["protocol"],
			"input_target_tokens": firstNonNil(w["input_target_tokens"], "not_targeted"), "output_budget_tokens": w["output_budget_tokens"], "timeout_seconds": w["timeout_seconds"],
		}
		for _, opt := range [2]string{"output_mode", "cache_protocol"} {
			if v, ok := w[opt]; ok {
				cw[opt] = v
			}
		}
		sideWorkloads[idx] = cw
		if idx == 1 {
			check("task_protocol", sideWorkloads[0], sideWorkloads[1], false, "common")
		}
		if eff := asMap(pathGet(raw, "identity.effective_parameters.parameters")); !(engineMode && localProfile) && len(eff) > 0 {
			gen := asMap(td.Config["generation"])
			for _, k := range csGenKeys {
				obs, req := asMap(eff[k]), gen[k]
				var actual any
				if asString(obs["verification"]) == "verified" {
					actual = obs["effective"]
					rf, okR := strictFiniteFloat(req)
					af, okA := strictFiniteFloat(actual)
					if okR && okA && math.Abs(af-rf) <= max(1e-6*max(math.Abs(af), math.Abs(rf)), 1e-6) {
						actual = req
					}
				}
				check(side+".effective."+k, actual, req, false, "common")
			}
		}
	}
	inspectSide(0, "left", left, leftMap)
	inspectSide(1, "right", right, rightMap)
	blockers := []string{}
	for _, c := range conditions {
		if st := asString(c["status"]); asString(c["impact"]) == "common" && !strIn(st, "same", "allowed_difference") {
			blockers = append(blockers, asString(c["field"])+":"+st)
		}
	}
	blockers = appendConds(blockers,
		condTag{chosen == "side-by-side", "side_by_side_has_no_controlled_deltas"},
		condTag{!engineMode && localProfile, "local_engine_controlled_comparison_not_supported"},
	)
	if engineMode {
		blockers = append(blockers, enginePairBlockers(left.Config, right.Config)...)
	}
	if chosen == "config" && spec.allowedPath != "" && deepEqualJSON(pathGet(left.Config, spec.allowedPath), pathGet(right.Config, spec.allowedPath)) {
		blockers = append(blockers, "declared_factor_did_not_change")
	}
	common := len(blockers) == 0
	qualReady := common && !slices.ContainsFunc(conditions, func(c dict) bool {
		return asString(c["impact"]) == "quality" && !strIn(asString(c["status"]), "same", "allowed_difference")
	})
	compReady := common && !slices.ContainsFunc(conditions, func(c dict) bool {
		return asString(c["field"]) == "run.definition_versions.measurement" && asString(c["status"]) != "same"
	})
	compA, compB := asMap(left.Summary["completion_rate"])["value"], asMap(right.Summary["completion_rate"])["value"]
	lims := appendConds([]string{"performance_environment_and_overhead_binding_pending", "no_automatic_winner_or_causal_attribution"},
		condTag{chosen == "config" && canonical == "cache_policy", "cache_policy_difference_does_not_require_cache_hits"},
		condTag{chosen == "config" && canonical == "cache_policy", "ordered_probe_warmup_and_request_sequence_scope_only"},
	)
	obsDiff, err := observedDifferences(left, right, conditions)
	if err != nil {
		return nil, err
	}
	result := dict{
		"definition": "phase2.v4", "mode": chosen, "factor": factor, "conditions": conditions,
		"quality_differences":        qualityDifferences(left, right, qualReady),
		"eligibility":                dict{"completion": compReady, "quality": qualReady, "performance": false},
		"completion_rate_difference": pick[any](compReady && compA != nil && compB != nil, subScalar(compB, compA), nil),
		"blockers":                   blockers, "limitations": lims,
		"calibration_status": []dict{
			{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
			{"status": "not_supplied", "reasons": []string{"performance_evidence_not_supplied"}},
		},
		"observed_differences": obsDiff,
	}
	setIf(result, quantGate != nil, "quantization_qualification", quantGate)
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

func qualityDifferences(left, right *TrialData, eligible bool) []dict {
	type qKey struct {
		mid, stat, cat string
		hasCat         bool
	}
	index := func(td *TrialData) map[qKey]dict {
		out := map[qKey]dict{}
		for _, m := range asMapSlice(td.Summary["metric_observations"]) {
			if mid := asString(m["metric_id"]); strings.HasPrefix(mid, "Q") && m["request_id"] == nil {
				cat := asMap(m["group"])["category"]
				out[qKey{mid, asString(m["statistic"]), asString(cat), cat != nil}] = m
			}
		}
		return out
	}
	a, b := index(left), index(right)
	return mapSlice(unionKeys(a, b, func(x, y qKey) int {
		return cmp.Or(cmp.Compare(x.mid, y.mid), cmp.Compare(x.stat, y.stat), cmp.Compare(x.cat, y.cat))
	}), func(k qKey) dict {
		fa, fb := a[k], b[k]
		same := sameMetricCompat(fa, fb)
		allowed := eligible && same && fa["value"] != nil && fb["value"] != nil && fa["comparison_eligible"] == true && fb["comparison_eligible"] == true
		return dict{
			"metric_id": k.mid, "statistic": k.stat, "category": pick[any](k.hasCat, k.cat, nil),
			"left": asMap(fa)["value"], "right": asMap(fb)["value"],
			"difference": pick[any](allowed, subScalar(asMap(fb)["value"], asMap(fa)["value"]), nil),
			"eligible":   allowed, "unit": pick[any](same, asMap(fa)["unit"], nil),
		}
	})
}

func observedDifferences(left, right *TrialData, conditions []dict) (dict, error) {
	bundleTasks := func(td *TrialData) ([]byte, error) {
		byID := indexCasesByID(td.Bundle)
		return canonicaljson.MarshalCompact(dict{"cases": mapSlice(stringSlice(td.Selection["case_ids"]), func(cid string) dict { return byID[cid] }), "answer_policy": td.Bundle["answer_policy"], "task_protocol": td.Bundle["task_protocol"]})
	}
	tL, err1 := bundleTasks(left)
	tR, err2 := bundleTasks(right)
	if err := firstErr(err1, err2); err != nil {
		return nil, err
	}
	taskMatch, cL, cR := bytes.Equal(tL, tR), asMap(left.Summary["counts"]), asMap(right.Summary["counts"])
	denomMatch := deepEqualJSON(cL["planned"], cR["planned"]) && deepEqualJSON(cL["valid_executed"], cR["valid_executed"])
	dL, dR := asMap(left.Run["definition_versions"]), asMap(right.Run["definition_versions"])
	toolMatch := isTruthy(left.Run["tool_version"]) && deepEqualJSON(left.Run["tool_version"], right.Run["tool_version"])
	measMatch, scoreMatch := deepEqualJSON(dL["measurement"], dR["measurement"]), deepEqualJSON(dL["scoring"], dR["scoring"])
	condDiffs := filterSlice(conditions, func(c dict) bool { return asString(c["status"]) != "same" })
	protoMatch := !slices.ContainsFunc(condDiffs, func(c dict) bool { return asString(c["field"]) == "task_protocol" })
	complete := asString(left.Summary["completeness"]) == "complete" && asString(right.Summary["completeness"]) == "complete"
	compL, compR := asMap(left.Summary["completion_rate"])["value"], asMap(right.Summary["completion_rate"])["value"]
	reasons := appendConds([]string{},
		condTag{!taskMatch, "task_content_mismatch"}, condTag{!protoMatch, "task_protocol_mismatch"},
		condTag{!denomMatch, "denominator_mismatch"}, condTag{!toolMatch, "tool_version_mismatch"},
		condTag{!measMatch, "measurement_definition_mismatch"}, condTag{!scoreMatch, "scoring_identity_mismatch"},
		condTag{!complete, "quality_incomplete"},
	)
	scopeRow := func(td *TrialData) dict {
		return dict{"run_id": td.Run["run_id"], "case_ids": td.Selection["case_ids"], "counts": td.Summary["counts"], "completeness": td.Summary["completeness"]}
	}
	return dict{
		"scope": "observed_samples_only_no_causal_attribution", "sample_scope": []dict{scopeRow(left), scopeRow(right)},
		"condition_differences": condDiffs,
		"completion_rate":       dict{"left": compL, "right": compR, "difference": pick[any](taskMatch && protoMatch && toolMatch && measMatch && denomMatch && compL != nil && compR != nil, subScalar(compR, compL), nil)},
		"quality":               qualityDifferences(left, right, taskMatch && protoMatch && toolMatch && scoreMatch && denomMatch && complete),
		"per_case":              pairedRequestScores(left, right), "performance": observedPerfRows(left, right),
		"reasons": reasons, "performance_requires_existing_metric_qualification": true,
	}, nil
}

func pairedRequestScores(left, right *TrialData) []dict {
	type occ struct {
		cid string
		n   int
	}
	idx := func(td *TrialData) map[occ]dict {
		cnt, out := map[string]int{}, map[occ]dict{}
		for _, r := range td.Requests {
			cid := asString(r["case_id"])
			out[occ{cid, cnt[cid]}] = r
			cnt[cid]++
		}
		return out
	}
	a, b := idx(left), idx(right)
	return mapSlice(unionKeys(a, b, func(x, y occ) int { return cmp.Or(cmp.Compare(x.cid, y.cid), cmp.Compare(x.n, y.n)) }), func(k occ) dict {
		ra, rb := asMap(a[k]), asMap(b[k])
		return dict{"case_id": k.cid, "occurrence": k.n, "left": ra["score"], "right": rb["score"], "execution_states": []any{ra["execution_state"], rb["execution_state"]}}
	})
}

func observedPerfRows(left, right *TrialData) []dict {
	type pKey struct {
		code, stat, cat, cid, src string
		hasCat, hasCID, hasSrc    bool
	}
	index := func(td *TrialData) map[pKey][]dict {
		byID, idx := indexMapsBy(td.Requests, "request_id"), map[pKey][]dict{}
		for _, m := range asMapSlice(td.Summary["metric_observations"]) {
			if code := asString(m["metric_id"]); strings.HasPrefix(code, "L") || strings.HasPrefix(code, "C") {
				cid := pick[any](isTruthy(m["request_id"]), asMap(byID[asString(m["request_id"])])["case_id"], nil)
				cat, src := asMap(m["group"])["category"], m["source"]
				k := pKey{code, asString(m["statistic"]), asString(cat), asString(cid), asString(src), cat != nil, cid != nil, src != nil}
				idx[k] = append(idx[k], m)
			}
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
	finOrNil := func(v any) any { _, ok := strictFiniteFloat(v); return pick(ok, v, nil) }
	limSlice := func(v any) []any { s, _ := toAnySlice(v); return nonNilSlice(s) }
	rows := []dict{}
	for _, k := range keys {
		if a, b := idxL[k][0], idxR[k][0]; sameMetricCompat(a, b) {
			rows = append(rows, dict{
				"metric_id": k.code, "statistic": k.stat,
				"category": pick[any](k.hasCat, k.cat, nil), "case_id": pick[any](k.hasCID, k.cid, nil), "source": pick[any](k.hasSrc, k.src, nil),
				"unit": a["unit"], "left": finOrNil(a["value"]), "right": finOrNil(b["value"]), "difference": nil, "eligible": false,
				"reasons": []string{"performance_evidence_not_supplied"}, "left_limits": limSlice(a["limitations"]), "right_limits": limSlice(b["limitations"]),
				"sample_counts": []any{a["sample_count"], b["sample_count"]},
			})
		}
	}
	return rows
}

func ComparisonSlots(plan map[string]any) ([]ComparisonSlot, error) {
	return config.ComparisonSlots(plan)
}
func IsComparisonPlan(plan map[string]any) bool { return config.IsComparisonPlan(plan) }
func SlotLabel(s ComparisonSlot) map[string]any {
	return dict{"trial_id": s.TrialID, "workload_id": s.WorkloadID, "block": s.Block, "side": s.Side, "bundle_key": s.BundleKey}
}

func appendCompDiag(diags *[]dict, reason string, fields dict) {
	row := dict{"reason": reason}
	for k, v := range fields {
		if v != nil {
			row[k] = v
		}
	}
	if !slices.ContainsFunc(*diags, func(e dict) bool { return deepEqualJSON(e, row) }) {
		*diags = append(*diags, row)
	}
}
func makeCompStop(slot ComparisonSlot, entry dict, reason, detail string, subs []string, runID, errObj any) dict {
	out := SlotLabel(slot)
	out["reason"], out["detail"], out["subsequent_run_ids"] = reason, detail, nonNilSlice(subs)
	rid := firstNonNil(runID, asMap(entry["run"])["run_id"])
	setIf(out, rid != nil, "run_id", rid)
	setIf(out, errObj != nil, "error", errObj)
	return out
}

func ComparisonHistoryStop(plan map[string]any, runs, rejections []map[string]any) (map[string]any, error) {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return nil, err
	}
	planned := toStrSet(mapSlice(slots, func(s ComparisonSlot) string { return s.TrialID })...)
	byTrial := groupMapsBy(runs, func(e dict) string { return fmtScalarStr(asMap(e["run"])["trial_id"]) })
	rejByTrial := groupMapsBy(filterSlice(rejections, func(r dict) bool { return r["trial_id"] != nil }), func(r dict) string { return fmtScalarStr(r["trial_id"]) })
	laterIDs := func(pos int) []string {
		out := []string{}
		for _, s := range slots[pos+1:] {
			for _, e := range byTrial[s.TrialID] {
				out = append(out, fmtScalarStr(asMap(e["run"])["run_id"]))
			}
		}
		return out
	}
	tStr := func(v any) string { return pick(isTruthy(v), fmtScalarStr(v), "") }
	rejKey := func(r dict) string {
		return pick(asString(r["reason"]) == ComparisonDuplicateAttempt, "2", "1") + "\x00" + tStr(r["detail"]) + "\x00" + tStr(r["run_id"]) + "\x00" + tStr(r["path"])
	}
	for pos, slot := range slots {
		if rejs := rejByTrial[slot.TrialID]; len(rejs) > 0 {
			chosen := slices.MinFunc(rejs, func(a, b dict) int { return cmp.Compare(rejKey(a), rejKey(b)) })
			det := firstStr(asString(chosen["detail"]), asString(asMap(chosen["error"])["reason"]), asString(chosen["reason"]))
			return makeCompStop(slot, nil, ComparisonHistoryIdentityError, det, laterIDs(pos), chosen["run_id"], firstNonNil(chosen["error"], dict{"reason": det})), nil
		}
		if attempts := byTrial[slot.TrialID]; len(attempts) > 0 {
			later := laterIDs(pos)
			if len(attempts) != 1 {
				return makeCompStop(slot, attempts[0], ComparisonHistoryIdentityError, "duplicate_trial_attempt", later, nil, nil), nil
			}
			sum, reqs := asMap(attempts[0]["summary"]), asMapSlice(attempts[0]["requests"])
			stopR := asString(sum["stop_reason"])
			hasState := func(states ...string) bool {
				return slices.ContainsFunc(reqs, func(r dict) bool { return slices.Contains(states, asString(r["execution_state"])) })
			}
			switch {
			case stopR == "user_cancelled" || hasState("cancelled"):
				return makeCompStop(slot, attempts[0], ComparisonHistoryCancelled, "user_cancelled", later, nil, nil), nil
			case stopR != "plan_finished" || hasState("failed", "invalid", "not_executed"):
				return makeCompStop(slot, attempts[0], ComparisonHistoryFailed, pick(stopR == "plan_finished", "failed_request", stopR), later, nil, nil), nil
			case slices.ContainsFunc(reqs, func(r dict) bool { return asString(r["execution_state"]) != "completed" }) || !isTruthy(sum["scope_complete"]) || !isTruthy(sum["evidence_complete"]):
				return makeCompStop(slot, attempts[0], ComparisonHistoryIncomplete, "incomplete_success", later, nil, nil), nil
			}
		} else if later := laterIDs(pos); len(later) > 0 {
			return makeCompStop(slot, nil, ComparisonHistoryIdentityError, "subsequent_run_present", later, nil, nil), nil
		}
	}
	for _, rej := range rejections {
		if tid, ok := rej["trial_id"].(string); ok && planned.has(tid) && asString(rej["reason"]) != ComparisonUnplannedTrial {
			continue
		}
		r := pick(isTruthy(rej["detail"]), rej["detail"], pick(isTruthy(rej["reason"]), rej["reason"], any("rejection_outside_planned_slots")))
		out := dict{"reason": ComparisonHistoryIdentityError, "detail": "rejection_outside_planned_slots", "subsequent_run_ids": []string{}, "error": firstNonNil(rej["error"], dict{"reason": r})}
		setIf(out, rej["trial_id"] != nil, "trial_id", rej["trial_id"])
		setIf(out, rej["run_id"] != nil, "run_id", rej["run_id"])
		return out, nil
	}
	return nil, nil
}

func BuildEngineComparisonRunSet(plan map[string]any, slots []ComparisonSlot, runs, rejections []map[string]any, planHashOK bool) map[string]any {
	diags, exp := []dict{}, asMap(plan["experiment"])
	diag := func(reason string, fields dict) { appendCompDiag(&diags, reason, fields) }
	if !planHashOK {
		diag(ComparisonPlanHashMismatch, dict{"detail": "batch_plan_mismatch"})
	}
	expectedTrials, bySlot, posByTrial := make([]string, len(slots)), make(map[string]ComparisonSlot, len(slots)), make(map[string]int, len(slots))
	for i, s := range slots {
		expectedTrials[i], bySlot[s.TrialID], posByTrial[s.TrialID] = s.TrialID, s, i
	}
	observed, missing, unplanned, mismatched, duplicates := []dict{}, []dict{}, []dict{}, []dict{}, []dict{}
	type dupKey struct {
		hasID     bool
		rid, path string
	}
	seen, rejected, dupPaths, byTrial := map[string]dict{}, map[string]bool{}, map[dupKey]bool{}, map[string][]dict{}
	idRow := func(tid, rid, p any) dict { return dict{"trial_id": tid, "run_id": rid, "path": p} }
	recDup := func(tid, rid, p any, det string) {
		rsStr, ok := rid.(string)
		if k := (dupKey{ok, rsStr, fmtScalarStr(p)}); !dupPaths[k] {
			dupPaths[k], duplicates = true, append(duplicates, dict{"trial_id": tid, "run_id": rid, "path": k.path, "detail": det})
		}
	}
	regID := func(entry dict) {
		rid, ok := asMap(entry["run"])["run_id"].(string)
		if !ok {
			return
		}
		if prev, exists := seen[rid]; exists {
			for _, it := range [2]dict{prev, entry} {
				ir := asMap(it["run"])
				recDup(ir["trial_id"], rid, it["path"], "duplicate_run_id")
				rejected[fmtScalarStr(ir["trial_id"])] = true
			}
			return
		}
		seen[rid] = entry
	}
	for _, entry := range runs {
		run, tid, pathStr := asMap(entry["run"]), fmtScalarStr(asMap(entry["run"])["trial_id"]), fmtScalarStr(entry["path"])
		slot, hasSlot := bySlot[tid]
		lbl := idRow(run["trial_id"], run["run_id"], pathStr)
		lbl["workload_id"], lbl["block"], lbl["side"], lbl["bundle_key"] = pick[any](hasSlot, slot.WorkloadID, nil), pick[any](hasSlot, slot.Block, nil), pick[any](hasSlot, slot.Side, nil), pick[any](hasSlot, slot.BundleKey, nil)
		observed = append(observed, lbl)
		ridStr, okRID := run["run_id"].(string)
		dup := okRID && seen[ridStr] != nil
		regID(entry)
		switch {
		case isTruthy(entry["identity_error"]):
			m := shallowCopyMap(lbl)
			m["detail"], m["error"] = entry["identity_error"], entry["identity_error_detail"]
			mismatched, rejected[tid] = append(mismatched, m), true
		case !hasSlot:
			unplanned = append(unplanned, idRow(run["trial_id"], run["run_id"], pathStr))
		case !samePlanIdentity(run, plan):
			mismatched, rejected[tid] = append(mismatched, dict{"trial_id": run["trial_id"], "run_id": run["run_id"], "path": pathStr, "detail": ComparisonRunPlanMismatch}), true
		case !dup:
			byTrial[tid] = append(byTrial[tid], entry)
		}
	}
	for _, rej := range rejections {
		tid, reason := rej["trial_id"], asString(rej["reason"])
		tidStr, okT := tid.(string)
		slot, hasSlot := bySlot[tidStr]
		regID(dict{"run": dict{"trial_id": tid, "run_id": rej["run_id"]}, "path": rej["path"]})
		if reason == ComparisonUnplannedTrial {
			unplanned = append(unplanned, dict{"trial_id": tid, "run_id": rej["run_id"], "path": rej["path"], "detail": "unplanned_run_present", "error": rej["error"]})
			continue
		}
		if !okT || !hasSlot {
			diag(pick(rejectionClassifications[reason], reason, ComparisonHistoryIdentityError), dict{"trial_id": tid, "run_id": rej["run_id"], "path": rej["path"], "detail": rej["detail"], "error": rej["error"]})
			continue
		}
		rejected[slot.TrialID] = true
		obsRow := SlotLabel(slot)
		obsRow["run_id"], obsRow["path"] = rej["run_id"], rej["path"]
		observed = append(observed, obsRow)
		if reason == ComparisonDuplicateAttempt {
			recDup(slot.TrialID, rej["run_id"], rej["path"], firstStr(asString(rej["detail"]), "duplicate_trial_attempt"))
		} else {
			det := pick(reason == ComparisonRunPlanMismatch, any(ComparisonRunPlanMismatch), pick(isTruthy(rej["detail"]), rej["detail"], any("run_unreadable")))
			mismatched = append(mismatched, dict{"trial_id": slot.TrialID, "run_id": rej["run_id"], "path": rej["path"], "detail": det, "error": rej["error"]})
		}
	}
	allRej := slices.Clone(rejections)
	addDiagRows := func(rows []dict, reasonFn func(dict) string, defaultDet string, onlyDupID bool) {
		for _, r := range rows {
			reason, det := reasonFn(r), pick(isTruthy(r["detail"]) || defaultDet == "", r["detail"], any(defaultDet))
			diag(reason, dict{"trial_id": r["trial_id"], "run_id": r["run_id"], "detail": det, "error": r["error"]})
			if !onlyDupID || asString(r["detail"]) == "duplicate_run_id" {
				cp := shallowCopyMap(r)
				cp["reason"] = reason
				allRej = append(allRej, cp)
			}
		}
	}
	addDiagRows(unplanned, func(dict) string { return ComparisonUnplannedTrial }, "unplanned_run_present", false)
	addDiagRows(mismatched, func(r dict) string {
		return pick(asString(r["detail"]) == ComparisonRunPlanMismatch, ComparisonRunPlanMismatch, ComparisonHistoryIdentityError)
	}, "", false)
	addDiagRows(duplicates, func(dict) string { return ComparisonDuplicateAttempt }, "", true)
	histStop, _ := ComparisonHistoryStop(plan, runs, allRej)
	stopIdx, hasStop := -1, false
	if histStop != nil && histStop["trial_id"] != nil {
		stopIdx, hasStop = posByTrial[asString(histStop["trial_id"])]
	}
	selected := map[string]dict{}
	for i, slot := range slots {
		if rejected[slot.TrialID] {
			continue
		}
		if attempts := byTrial[slot.TrialID]; len(attempts) == 0 && (!hasStop || i <= stopIdx) {
			missing = append(missing, SlotLabel(slot))
			diag(ComparisonPlannedRunMissing, dict{"trial_id": slot.TrialID, "workload_id": slot.WorkloadID})
		} else if len(attempts) > 1 {
			duplicates = append(duplicates, dict{"trial_id": slot.TrialID, "run_ids": mapSlice(attempts, func(e dict) any { return asMap(e["run"])["run_id"] }), "detail": "multiple_attempts"})
			diag(ComparisonDuplicateAttempt, dict{"trial_id": slot.TrialID, "detail": "multiple_attempts"})
		} else if len(attempts) == 1 {
			selected[slot.TrialID] = attempts[0]
		}
	}
	type svcKey struct{ pid, ticks int64 }
	seenSvc, handoff, handoffBlockers := map[svcKey]string{}, make([]dict, 0, len(slots)), []dict{}
	for pos, slot := range slots {
		entry, status := selected[slot.TrialID], "not_selected"
		var reason, prevVal, runID any
		if entry != nil {
			runID = asMap(entry["run"])["run_id"]
			svc := asMap(pathGet(entry, "identity.local_engine.binding.service"))
			pid, ticks, okSvc := intPair(svc, "pid", "start_ticks")
			if svc == nil || !okSvc {
				diag(pick(entry["identity"] == nil, ComparisonServiceIdentityMissing, ComparisonServiceIdentityInvalid), dict{"trial_id": slot.TrialID, "run_id": runID, "workload_id": slot.WorkloadID})
			} else if prev, ok := seenSvc[svcKey{pid, ticks}]; ok {
				diag(ComparisonServiceNotReplaced, dict{"trial_id": slot.TrialID, "run_id": runID, "detail": "same_process_as:" + prev})
			} else {
				seenSvc[svcKey{pid, ticks}] = slot.TrialID
			}
			binding := asMap(entry["service_binding"])
			prevVal, hasPrev := binding["previous_run_id"]
			switch {
			case binding == nil || !hasPrev:
				status, reason = ComparisonHandoffMissing, pick(binding == nil, "sealed_service_binding_absent", "previous_run_id_absent")
			case pos == 0:
				status, reason = pick(prevVal != nil, ComparisonHandoffSlotMismatch, "ok"), pick[any](prevVal != nil, "first_slot_has_predecessor", nil)
			case selected[slots[pos-1].TrialID] == nil:
				status = "not_checked"
			case prevVal == nil:
				status, reason = ComparisonHandoffMissing, "expected_predecessor_absent"
			case !deepEqualJSON(prevVal, asMap(selected[slots[pos-1].TrialID]["run"])["run_id"]):
				status, reason = ComparisonHandoffBroken, "predecessor_is_not_previous_slot"
			default:
				status = "ok"
			}
		}
		if reason != nil {
			diag(status, dict{"trial_id": slot.TrialID, "run_id": runID, "detail": reason})
		}
		hRow := SlotLabel(slot)
		hRow["run_id"], hRow["previous_run_id"], hRow["status"] = runID, prevVal, status
		handoff = append(handoff, hRow)
		if !strIn(status, "ok", "not_checked", "not_selected") {
			handoffBlockers = append(handoffBlockers, hRow)
		}
	}
	if histStop != nil {
		diag(fmt.Sprint(histStop["reason"]), dict{"trial_id": histStop["trial_id"], "run_id": histStop["run_id"], "detail": histStop["detail"], "error": histStop["error"]})
	}
	workloads := indexMapsBy(asMapSlice(exp["workloads"]), "workload_id")
	type kb struct {
		k   string
		blk int
	}
	groups, byKB, blkCnt := dict{}, map[kb]any{}, 0
	for _, s := range slots {
		blkCnt = max(blkCnt, s.Block)
		if _, ok := groups[s.BundleKey]; !ok {
			groups[s.BundleKey] = dict{"bundle_sha256": asMap(workloads[s.WorkloadID]["bundle"])["sha256"], "left": []any{}, "right": []any{}, "blocks": []dict{}}
		}
		if entry := selected[s.TrialID]; entry != nil {
			rid, grp, sk := asMap(entry["run"])["run_id"], asMap(groups[s.BundleKey]), pick(s.Side == "a", "left", "right")
			grp[sk] = append(grp[sk].([]any), rid)
			if _, ok := byKB[kb{s.BundleKey, s.Block}]; !ok {
				byKB[kb{s.BundleKey, s.Block}] = fmtScalarStr(rid)
			}
		}
	}
	for k, rawG := range groups {
		blks := make([]dict, blkCnt/2)
		for p := 1; p <= blkCnt/2; p++ {
			lb, rb := p*2-1, p*2
			blks[p-1] = dict{"pair": p, "left_block": lb, "right_block": rb, "left_run_id": byKB[kb{k, lb}], "right_run_id": byKB[kb{k, rb}]}
		}
		asMap(rawG)["blocks"] = blks
	}
	return dict{
		"run_set": dict{"expected_trials": expectedTrials, "observed_runs": observed, "missing": missing, "unplanned": unplanned, "mismatched": mismatched, "duplicates": duplicates},
		"handoff": dict{"slots": handoff, "blockers": handoffBlockers}, "history_stop": histStop, "bundles": groups, "diagnostics": diags,
	}
}

type blockReqMetricSet [5]any

func extractBlockReqMetrics(row dict) blockReqMetricSet {
	tokens, sendNS, termNS := intOf(row["completion_tokens"]), intOf(row["t_send_ns"]), intOf(row["t_terminal_ns"])
	e2e := float64(termNS-sendNS) / 1e6
	out := blockReqMetricSet{2: e2e, 3: pick[any](e2e > 0, float64(tokens)/(e2e/1e3), nil)}
	if firstNS, ok := strictInt(row["t_first_content_ns"]); row["t_first_content_ns"] != nil && ok {
		ttft := float64(firstNS-sendNS) / 1e6
		out[0], out[4] = ttft, pick[any](tokens > 1, (e2e-ttft)/float64(max(int64(1), tokens-1)), nil)
	}
	if bodyNS, ok := strictInt(row["t_first_body_ns"]); row["t_first_body_ns"] != nil && ok {
		out[1] = float64(bodyNS-sendNS) / 1e6
	}
	return out
}

func ComparePairedBlocks(blocks []*TrialData) (map[string]any, error) {
	if len(blocks) == 0 {
		return nil, &EvidenceError{Code: "engine_comparison_requires_two_families"}
	}
	ordered, blockers := slices.Clone(blocks), []string{}
	var left, right []*TrialData
	f0 := asMap(ordered[0].Config["engine"])["family"]
	for i, d := range ordered {
		fi := asMap(d.Config["engine"])["family"]
		if i > 0 && deepEqualJSON(fi, asMap(ordered[i-1].Config["engine"])["family"]) {
			blockers = append(blockers, "blocks_not_interleaved")
		}
		dst := pick(deepEqualJSON(fi, f0), &left, &right)
		*dst = append(*dst, d)
	}
	if len(left) == 0 || len(right) == 0 {
		return nil, &EvidenceError{Code: "engine_comparison_requires_two_families"}
	}
	sideScope := func(td *TrialData) dict {
		cfgPart := make(dict, len(engineSideScopeKeys))
		for _, k := range engineSideScopeKeys {
			cfgPart[k] = td.Config[k]
		}
		return dict{"config": cfgPart, "bundle_sha256": td.Selection["bundle_sha256"], "case_ids": td.Selection["case_ids"]}
	}
	sideChanged := func(side []*TrialData) bool {
		return len(side) > 1 && slices.ContainsFunc(side[1:], func(d *TrialData) bool { return !deepEqualJSON(sideScope(d), sideScope(side[0])) })
	}
	seenSvc, anyUnk, anyDup := map[string]bool{}, false, false
	for _, d := range ordered {
		svc := asMap(pathGet(d.ComparisonMap(), "identity.local_engine.binding.service"))
		pid, okP := strictInt(svc["pid"])
		if raw, err := canonicaljson.MarshalCompact([]any{pid, svc["start_ticks"]}); svc == nil || !okP || svc["start_ticks"] == nil || err != nil {
			anyUnk = true
		} else {
			anyDup, seenSvc[string(raw)] = anyDup || seenSvc[string(raw)], true
		}
	}
	blockers = appendConds(blockers,
		condTag{len(left) != len(right) || len(left) < engineComparisonMinBlocks, "insufficient_blocks"},
		condTag{sideChanged(left) || sideChanged(right), "side_configuration_changed"},
		condTag{anyUnk, "block_service_unknown"}, condTag{!anyUnk && anyDup, "block_service_not_replaced"},
	)
	famL, famR := asString(asMap(left[0].Config["engine"])["family"]), asString(asMap(right[0].Config["engine"])["family"])
	families, crossFormat, pairCnt := [2]string{famL, famR}, isCrossFormatPair(famL, famR), min(len(left), len(right))
	var conditions any
	blockRows, mismatches := make([]dict, 0, pairCnt), []dict{}
	cacheEv := map[string]strSet{"left": {}, "right": {}}
	for i := range pairCnt {
		a, b := left[i], right[i]
		ident, err := CompareTrials(a, b, CompareTrialsOptions{Mode: "engine"})
		if err != nil {
			return nil, err
		}
		conditions = firstNonNil(conditions, ident["conditions"])
		blockers = append(blockers, filterSlice(stringSlice(ident["blockers"]), func(s string) bool { return s != engineComparisonPending })...)
		rightByIdx := map[int64]dict{}
		for _, r := range b.Requests {
			if idx, ok := strictInt(r["plan_index"]); ok {
				rightByIdx[idx] = r
			}
		}
		pairs, excluded, unmatched := [][2]blockReqMetricSet{}, dict{}, 0
		for _, ra := range a.Requests {
			idx, okI := strictInt(ra["plan_index"])
			rb := rightByIdx[idx]
			if !okI || rb == nil || !deepEqualJSON(rb["case_id"], ra["case_id"]) {
				blockers = append(blockers, "request_order_differs")
				continue
			}
			if asString(ra["execution_state"]) != "completed" || asString(rb["execution_state"]) != "completed" {
				incMap(excluded, "not_completed")
				continue
			}
			pA, okPA := strictInt(asMap(ra["usage_detail"])["prompt_tokens"])
			pB, okPB := strictInt(asMap(rb["usage_detail"])["prompt_tokens"])
			if !okPA || !okPB {
				blockers = append(blockers, "prompt_tokens_unobserved")
			} else if pA != pB {
				blockers, mismatches = append(blockers, "prompt_tokens_differ"), append(mismatches, dict{"case_id": ra["case_id"], "prompt_tokens": []any{pA, pB}})
			}
			checkCache := func(name string, td *TrialData, row dict) {
				cached, hasC := strictInt(asMap(row["usage_detail"])["cached_tokens"])
				structural := structuralColdCache[asString(asMap(td.Config["engine"])["family"])]
				if !hasC && structural != "" {
					cacheEv[name].add(structural)
				} else if !hasC || cached > 0 {
					blockers = append(blockers, name+pick(!hasC, ".cold_cache_unverified", ".cache_hit_observed"))
				} else {
					cacheEv[name].add("observed_zero_cached_tokens")
				}
			}
			checkCache("left", a, ra)
			checkCache("right", b, rb)
			if ra["completion_tokens"] == nil || rb["completion_tokens"] == nil {
				incMap(excluded, "output_tokens_unobserved")
				continue
			}
			if !deepEqualJSON(ra["completion_tokens"], rb["completion_tokens"]) {
				if !crossFormat {
					incMap(excluded, "output_tokens_differ")
					continue
				}
				unmatched++
			}
			pairs = append(pairs, [2]blockReqMetricSet{extractBlockReqMetrics(ra), extractBlockReqMetrics(rb)})
		}
		medians := make(dict, len(engineBlockMetrics))
		for mi, sp := range engineBlockMetrics {
			var ls, rs []any
			for _, p := range pairs {
				if p[0][mi] != nil && p[1][mi] != nil {
					ls, rs = append(ls, p[0][mi]), append(rs, p[1][mi])
				}
			}
			lm, rm := pythonMedian(ls), pythonMedian(rs)
			medians[sp.name] = dict{"left": lm, "right": rm, "difference": pick[any](len(ls) > 0, subScalar(rm, lm), nil)}
		}
		row := dict{"block": i + 1, "run_ids": []any{a.Run["run_id"], b.Run["run_id"]}, "paired_requests": len(pairs), "excluded": excluded, "medians": medians}
		setIf(row, crossFormat, "output_length_unmatched", unmatched)
		blockRows = append(blockRows, row)
		if len(pairs) == 0 {
			blockers = append(blockers, "block_without_paired_requests")
		}
	}
	blockers = dedupeStrings(blockers)
	keys := pick(famL == "mlx-lm" || famR == "mlx-lm", append(slices.Clone(engineTuningKeys), mlxTuningKeys...), engineTuningKeys)
	tL, err1 := observeEngineTuningForTrial(left[0], keys)
	tR, err2 := observeEngineTuningForTrial(right[0], keys)
	if err := firstErr(err1, err2); err != nil {
		return nil, err
	}
	allSame := true
	tuningRows := mapSlice(keys, func(k string) dict {
		st := pick(tL[k]["value"] == nil || tR[k]["value"] == nil, "unknown",
			pick(asString(tL[k]["verification"]) != "mismatch" && asString(tR[k]["verification"]) != "mismatch" && deepEqualJSON(tL[k]["value"], tR[k]["value"]), "same", "different"))
		allSame = allSame && st == "same"
		return dict{"key": k, "left": tL[k], "right": tR[k], "status": st}
	})
	scope, eligible := pick(crossFormat, "engine_and_model_format", pick(allSame, "engine_implementation", "product_configuration")), len(blockers) == 0
	verdicts := make(dict, len(engineBlockMetrics))
	for _, sp := range engineBlockMetrics {
		v := sp.crossDisplayMsg
		if !crossFormat || sp.crossJudged {
			v = pick(eligible, "no_clear_difference", "not_eligible")
			if eligible && len(blockRows) > 0 {
				var diffs []float64
				for _, r := range blockRows {
					if f, ok := strictFiniteFloat(asMap(asMap(r["medians"])[sp.name])["difference"]); ok && f != 0 {
						diffs = append(diffs, f)
					}
				}
				if len(diffs) == len(blockRows) && (slices.Min(diffs) > 0 || slices.Max(diffs) < 0) {
					v = pick((diffs[0] > 0) == sp.higherIsBetter, families[1], families[0])
				}
			}
		}
		verdicts[sp.name] = dict{"metric_id": sp.metricID, "higher_is_better": sp.higherIsBetter, "verdict": v}
	}
	startupVerif, hasMismatch := summarizeStartupVerification(ordered)
	lims := appendConds([]string{"client_timings_include_measurement_overhead", "effective_parameters_not_verified_native", "engine_reported_timings_not_used_for_verdict"},
		condTag{hasMismatch, "startup_parameters_mismatch"}, condTag{scope != "engine_implementation", "engine_defaults_not_controlled"},
		condTag{crossFormat, "model_format_differs_not_attributable_to_engine"}, condTag{crossFormat, "decode_interval_not_matched_by_output_length"},
		condTag{crossFormat, "first_content_token_not_aligned_across_formats"},
	)
	res := dict{
		"definition": EngineComparisonV1Definition, "families": []string{famL, famR}, "difference_direction": "right_minus_left",
		"block_order": mapSlice(ordered, func(d *TrialData) any { return d.Run["run_id"] }),
		"conditions":  firstNonNil(conditions, []dict{}), "tuning": tuningRows, "scope": scope,
		"cache_evidence": dict{"left": cacheEv["left"].sorted(), "right": cacheEv["right"].sorted()},
		"blocks":         blockRows, "prompt_token_mismatches": mismatches, "verdicts": verdicts, "eligible": eligible, "blockers": blockers, "limitations": lims,
	}
	setIf(res, startupVerif != nil, "startup_parameters_verification", startupVerif)
	return res, nil
}

func compV2Doc(plan dict, planPath string, parts dict, diags []dict, eligible bool) dict {
	if parts == nil {
		parts = dict{
			"run_set": dict{"expected_trials": []string{}, "observed_runs": []dict{}, "missing": []dict{}, "unplanned": []dict{}, "mismatched": []dict{}, "duplicates": []dict{}},
			"handoff": dict{"slots": []dict{}, "blockers": []dict{}}, "history_stop": nil, "bundles": dict{},
		}
	}
	return dict{
		"definition": EngineComparisonV2Definition, "plan": dict{"path": planPath, "sha256": asMap(plan)["plan_sha256"]},
		"run_set": parts["run_set"], "handoff": parts["handoff"], "history_stop": parts["history_stop"],
		"bundles": parts["bundles"], "diagnostics": diags, "eligible": eligible,
	}
}
func emptyCompDoc(plan dict, planPath string, issue dict, planHashOK bool) dict {
	diags := []dict{}
	appendCompDiag(&diags, asString(issue["reason"]), dict{"detail": issue["detail"], "error": issue["error"]})
	if !planHashOK {
		appendCompDiag(&diags, ComparisonPlanHashMismatch, dict{"detail": "batch_plan_mismatch"})
	}
	return compV2Doc(plan, planPath, nil, diags, false)
}
func EvaluateEngineComparison(plan map[string]any, runs []map[string]any, planPath string, planHashOK bool, evidenceErrors []map[string]any) map[string]any {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return emptyCompDoc(plan, planPath, dict{"reason": ComparisonPlanRequired, "detail": err.Error()}, planHashOK)
	}
	parts := BuildEngineComparisonRunSet(plan, slots, runs, evidenceErrors, planHashOK)
	diags := asMapSlice(parts["diagnostics"])
	return compV2Doc(plan, planPath, parts, diags, len(diags) == 0)
}

func BundleComparisons(document map[string]any, dataByRunID map[string]*TrialData) (map[string]any, error) {
	bundles := asMap(document["bundles"])
	if !asBool(document["eligible"]) {
		bSet, diags := strSet{"comparison_overall_blocked": {}}, asMapSlice(document["diagnostics"])
		for _, r := range diags {
			bSet.add(asString(r["reason"]))
		}
		blockers, verdicts := bSet.sorted(), make(dict, len(engineBlockMetrics))
		for _, sp := range engineBlockMetrics {
			verdicts[sp.name] = dict{"metric_id": sp.metricID, "higher_is_better": sp.higherIsBetter, "verdict": "not_eligible"}
		}
		out := make(dict, len(bundles))
		for k := range bundles {
			out[k] = dict{"definition": EngineComparisonV1Definition, "eligible": false, "blockers": slices.Clone(blockers), "overall_diagnostics": diags, "blocks": []dict{}, "verdicts": deepCopyAny(verdicts)}
		}
		return out, nil
	}
	res := make(dict, len(bundles))
	for k, rawG := range bundles {
		var ordered []*TrialData
		for _, blk := range asMapSlice(asMap(rawG)["blocks"]) {
			for _, idKey := range []string{"left_run_id", "right_run_id"} {
				rid := asString(blk[idKey])
				if rid == "" || dataByRunID[rid] == nil {
					return nil, &EvidenceError{Code: "comparison_bundle_run_missing"}
				}
				ordered = append(ordered, dataByRunID[rid])
			}
		}
		var err error
		if res[k], err = ComparePairedBlocks(ordered); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func DeriveComparisonV2WithRuns(ctx context.Context, planPath, batchRoot string) (map[string]any, []*BatchRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	planFile := planPath
	if info, err := os.Stat(planFile); err == nil && info.IsDir() {
		planFile = evidence.JoinRaw(planFile, "plan.json")
	}
	planDisplay := filepath.Clean(planFile)
	failDoc := func(plan dict, reason, detail string, err error, hashOK bool) (dict, []*BatchRun, error) {
		issue := dict{"reason": reason, "detail": detail}
		setIf(issue, err != nil, "error", errReasonMap(err))
		return emptyCompDoc(plan, planDisplay, issue, hashOK), nil, nil
	}
	root, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		return failDoc(nil, ComparisonHistoryIdentityError, "batch_envelope_invalid", err, true)
	}
	frozen, err := config.ReadFrozenPlan(planFile)
	if err != nil {
		return failDoc(nil, ComparisonPlanRequired, "plan_unreadable", err, true)
	}
	if _, err := config.ValidateComparisonPlan(frozen.Plan, frozen.Workloads); err != nil {
		return failDoc(frozen.Plan, ComparisonPlanRequired, err.Error(), err, true)
	}
	meta, err := evidence.ReadJSONObject(evidence.JoinRaw(root, "batch.json"))
	if err == nil {
		err = evidence.ValidateBatchEnvelope(meta, "")
	}
	if err != nil {
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_envelope_invalid", err, true)
	}
	planHashOK := deepEqualJSON(meta["plan_sha256"], frozen.Plan["plan_sha256"])
	if !isRegularDirNoSymlink(evidence.JoinRaw(root, "runs")) {
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_runs_invalid", nil, planHashOK)
	}
	hist, err := HistoryDiagnostics(ctx, root, frozen)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_history_unreadable", err, planHashOK)
	}
	entries := mapSlice(hist.Runs, func(br *BatchRun) dict {
		m := br.Trial.RawMap()
		m["path"], m["manifest_sealed"], m["service_drain"] = br.Path, br.Trial.ManifestSealed, br.Trial.ServiceDrain
		m["service_binding"], m["service_binding_sealed"] = br.ServiceBinding, br.ServiceBindingSealed
		setIf(m, evidence.IsLocalConfig(br.Trial.Config), "identity", nonNilMap(br.Trial.Identity))
		return m
	})
	return EvaluateEngineComparison(frozen.Plan, entries, planDisplay, planHashOK, hist.Diagnostics), hist.Runs, nil
}
