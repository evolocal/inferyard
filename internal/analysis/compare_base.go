package analysis

import (
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

const (
	cacheProtocolPrism      = "prism_prefix_reuse.v1"
	engineComparisonPending = "engine_verdict_requires_block_comparison"
)

var (
	locationFlags          = map[string]bool{"-m": true, "--model": true, "--host": true, "--port": true, "-a": true, "--alias": true}
	legacyEngineFields     = map[string]bool{"config.engine.release": true, "config.engine.binary_sha256": true, "identity.runtime_library_hashes": true, "config.conditions.cache_policy": true}
	engineDifferences      = []string{"config.engine.family", "config.engine.installation_sha256", "config.engine.startup_args", "identity.runtime_library_hashes"}
	modelFormatDifferences = []string{"config.model.kind", "config.model.local_path", "config.model.repo", "config.model.revision", "config.model.packing", "config.model.template_sha256"}
	engineTuningKeys       = []string{"flash_attention", "batch_size", "ubatch_size", "kv_cache_type_k", "kv_cache_type_v", "gpu_layers"}
	mlxTuningKeys          = []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"}
	llamaTuningOptions     = map[string][]string{
		"flash_attention": {"-fa", "--flash-attn"}, "batch_size": {"-b", "--batch-size"}, "ubatch_size": {"-ub", "--ubatch-size"},
		"kv_cache_type_k": {"-ctk", "--cache-type-k"}, "kv_cache_type_v": {"-ctv", "--cache-type-v"}, "gpu_layers": {"-ngl", "--gpu-layers", "--n-gpu-layers"},
	}
	lineageBaseFields = []string{"base_repo", "base_revision", "base_artifacts", "tokenizer_sha256", "conversion_tool_sha256", "conversion_recipe_sha256", "quantization_tool_sha256"}
)

func ComparisonInput(root string, bindUnsealed bool) (*TrialData, error) {
	td, err := ReadTrial(root, ReadTrialOptions{AllowUnsealed: true})
	if err != nil {
		return nil, err
	}
	if err := VerifyMetricReferences(td.Root, td.Evidence, asMapSlice(td.Summary["metric_observations"])); err != nil {
		return nil, err
	}
	var manifestSHA any
	if td.HasManifestSHA256 {
		manifestSHA = td.ManifestSHA256
	}
	ref := map[string]any{"run_id": td.Run["run_id"], "path": td.Root, "manifest_sha256": manifestSHA}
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
				if p, ok := ref["path"].(string); ok {
					if target, err := evidence.LocalFile(root, p); err == nil {
						parent := filepath.Dir(target)
						if hit, ok := cached[parent]; ok {
							active = hit
						} else if loaded, err := evidence.LoadTrialEvidence(parent, evidence.LoadOptions{AllowUnsealed: true}); err == nil {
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
	drop := make(map[string]bool, len(locationFlags)+len(extraExcluded))
	for k := range locationFlags {
		drop[k] = true
	}
	for _, f := range extraExcluded {
		drop[f] = true
	}
	out, skip := make([]string, 0, len(args)), false
	for _, arg := range args {
		if skip {
			skip = false
			continue
		}
		if drop[arg] {
			skip = true
			continue
		}
		if name, _, _ := strings.Cut(arg, "="); !drop[name] {
			out = append(out, arg)
		}
	}
	return out
}

func isKnownValue(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case string:
		return x != "" && x != "unknown"
	case map[string]any:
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
		if items, ok := toAnySlice(v); ok {
			return !slices.ContainsFunc(items, func(it any) bool { return !isKnownValue(it) })
		}
		return true
	}
}

func trialWorkload(td *TrialData) (map[string]any, bool) {
	if td == nil || td.Plan == nil || td.Run == nil {
		return nil, false
	}
	for _, t := range asMapSlice(td.Plan["trials"]) {
		if deepEqualJSON(t["trial_id"], td.Run["trial_id"]) {
			for _, w := range asMapSlice(asMap(td.Plan["experiment"])["workloads"]) {
				if deepEqualJSON(w["workload_id"], t["workload_id"]) {
					return w, true
				}
			}
			return nil, false
		}
	}
	return nil, false
}

func engineFamilyPair(leftCfg, rightCfg map[string]any) (string, string) {
	return asString(asMap(leftCfg["engine"])["family"]), asString(asMap(rightCfg["engine"])["family"])
}
func isSameAssetPair(lf, rf string) bool {
	return (lf == "mlx-lm" && rf == "omlx") || (lf == "omlx" && rf == "mlx-lm")
}
func isCrossFormatPair(lf, rf string) bool {
	return (lf == "llama-cpp" && (rf == "mlx-lm" || rf == "omlx")) || (rf == "llama-cpp" && (lf == "mlx-lm" || lf == "omlx"))
}

func allowedEngineDifferences(leftCfg, rightCfg map[string]any) map[string]bool {
	out := make(map[string]bool, len(engineDifferences)+len(modelFormatDifferences))
	for _, f := range engineDifferences {
		out[f] = true
	}
	if lf, rf := engineFamilyPair(leftCfg, rightCfg); isCrossFormatPair(lf, rf) {
		for _, f := range modelFormatDifferences {
			out[f] = true
		}
	}
	return out
}

func enginePairBlockers(leftCfg, rightCfg map[string]any) []string {
	if !evidence.IsLocalConfig(leftCfg) || !evidence.IsLocalConfig(rightCfg) {
		return []string{"engine_mode_requires_local_profile"}
	}
	lf, rf := asMap(leftCfg["engine"])["family"], asMap(rightCfg["engine"])["family"]
	ls, rs := asString(lf), asString(rf)
	blockers := []string{}
	if deepEqualJSON(lf, rf) {
		blockers = append(blockers, "engine_family_did_not_change")
	} else if !isSameAssetPair(ls, rs) && !isCrossFormatPair(ls, rs) {
		blockers = append(blockers, "unsupported_engine_pair")
	}
	if isSameAssetPair(ls, rs) && (asString(asMap(leftCfg["model"])["kind"]) != "directory" || asString(asMap(rightCfg["model"])["kind"]) != "directory") {
		blockers = append(blockers, "engine_mode_requires_directory_model")
	}
	return append(blockers, engineComparisonPending)
}

func observeEngineTuningForTrial(td *TrialData, keys []string) (map[string]map[string]any, error) {
	eng := asMap(td.Config["engine"])
	family, observed := asString(eng["family"]), map[string]string{}
	if family == "llama-cpp" {
		args := stringSlice(eng["startup_args"])
		for idx, arg := range args {
			name, inline, hasEq := strings.Cut(arg, "=")
			for key, spellings := range llamaTuningOptions {
				if !slices.Contains(spellings, name) {
					continue
				}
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
	out := make(map[string]map[string]any, len(keys))
	for _, k := range keys {
		if family == "llama-cpp" && slices.Contains(engineTuningKeys, k) {
			val := "engine_default"
			if v, ok := observed[k]; ok {
				val = v
			}
			out[k] = map[string]any{"value": val, "source": "verified_startup_args", "missing_reason": nil}
		} else {
			out[k] = map[string]any{"value": nil, "source": nil, "missing_reason": family + "_load_parameters_not_exposed"}
		}
	}
	if td == nil || td.Evidence == nil {
		return out, nil
	}
	obs, err := optionalObservation(td.Evidence, "startup_parameters", "pre_idle")
	if err != nil || len(obs) == 0 {
		return out, nil
	}
	for _, k := range keys {
		entry := asMap(asMap(obs["parameters"])[k])
		if len(entry) == 0 {
			continue
		}
		st := asString(entry["status"])
		if entry["observed"] != nil {
			row := map[string]any{"value": entry["observed"], "source": entry["source"], "missing_reason": nil}
			if st != "" {
				row["verification"] = st
				if st == "mismatch" && entry["requested"] != nil {
					row["requested"] = entry["requested"]
				}
			}
			out[k] = row
		} else if entry["requested"] != nil {
			row := map[string]any{"value": nil, "source": nil, "missing_reason": "startup_parameter_unverified", "requested": entry["requested"]}
			if st != "" {
				row["verification"] = st
			}
			out[k] = row
		}
	}
	return out, nil
}

type trialStartupObs struct {
	observed                                       bool
	status                                         string
	verified, observedCnt, mismatchCnt, unverified int64
	mismatches                                     []string
	params                                         map[string]any
}

func classifyStartupStatus(verified, observed, mismatch, unverified int64) string {
	switch {
	case mismatch > 0:
		return "mismatch"
	case verified > 0 && unverified == 0:
		return "verified"
	case unverified > 0:
		return "unverified"
	case observed > 0:
		return "observed"
	default:
		return "not_observed"
	}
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
	v, _ := strictInt(sum["verified_count"])
	o, _ := strictInt(sum["observed_count"])
	m, _ := strictInt(sum["mismatch_count"])
	u, _ := strictInt(sum["unverified_count"])
	mis := stringSlice(sum["mismatches"])
	sort.Strings(mis)
	return trialStartupObs{true, classifyStartupStatus(v, o, m, u), v, o, m, u, mis, asMap(obs["parameters"])}
}

func summarizeStartupVerification(ordered []*TrialData) (map[string]any, bool) {
	trialsVer, vSum, oSum, mSum, uSum, misSet := 0, int64(0), int64(0), int64(0), int64(0), map[string]struct{}{}
	for _, td := range ordered {
		if st := extractTrialStartupObs(td); st.observed {
			trialsVer++
			vSum, oSum, mSum, uSum = vSum+st.verified, oSum+st.observedCnt, mSum+st.mismatchCnt, uSum+st.unverified
			for _, k := range st.mismatches {
				misSet[k] = struct{}{}
			}
		}
	}
	if trialsVer == 0 {
		return nil, false
	}
	return map[string]any{
		"trials_verified": trialsVer, "verified_count": vSum, "observed_count": oSum,
		"mismatch_count": mSum, "unverified_count": uSum, "mismatches": sortedKeys(misSet),
	}, mSum > 0
}

func cacheQualification(td *TrialData, workload map[string]any) []string {
	if asString(workload["cache_protocol"]) != cacheProtocolPrism {
		return []string{"cache_protocol_not_frozen"}
	}
	obs := asMap(td.Summary["cache_observations"])
	if obs == nil || asString(obs["definition"]) != "observed_prefix_reuse_sequence.v1" {
		return []string{"cache_observations_missing"}
	}
	policy := asString(asMap(td.Config["conditions"])["cache_policy"])
	if policy != "enabled" && policy != "disabled" {
		return []string{"cache_policy_unknown"}
	}
	warmRaw := asMap(td.Config["execution"])["warmup_count"]
	if !IsNonNegInt(warmRaw, 3) {
		return []string{"cache_warmup_history_unknown"}
	}
	warmups, _ := strictInt(warmRaw)
	reqs, rows, probes := td.Requests, asMapSlice(obs["rows"]), 0
	if len(rows) > 0 && asString(rows[0]["phase"]) == "probe" {
		probes = 2
	}
	if len(reqs) == 0 || len(rows) != probes+int(warmups)+len(reqs) {
		return []string{"cache_history_incomplete"}
	}
	reasons, seenIDs, ambig := map[string]struct{}{}, map[string]bool{}, false
	for i, row := range rows {
		phase := "formal"
		if i < probes {
			phase = "probe"
		} else if i < probes+int(warmups) {
			phase = "warmup"
		}
		expected := policy == "enabled" && i != 0
		ord, okO := strictInt(row["ordinal"])
		reqReuse, okB := row["requested_reuse"].(bool)
		if !okO || ord != int64(i+1) || asString(row["phase"]) != phase || asString(row["execution_state"]) != "completed" ||
			!okB || reqReuse != expected || row["missing_reason"] != nil || asString(row["source"]) != timing.Definition {
			reasons["cache_history_unknown_or_inconsistent"] = struct{}{}
		}
		if !IsNonNegInt(row["cached_prompt_tokens"], math.MaxInt64) || !IsNonNegInt(row["processed_prompt_tokens"], math.MaxInt64) {
			reasons["cache_counts_missing"] = struct{}{}
		} else if !expected {
			if n0, _ := strictInt(row["cached_prompt_tokens"]); n0 != 0 {
				reasons["cache_reuse_contradicts_request"] = struct{}{}
			}
		}
		if phase == "formal" {
			req := reqs[i-probes-int(warmups)]
			if asString(req["execution_state"]) != "completed" || !deepEqualJSON(row["request_id"], req["request_id"]) || !deepEqualJSON(row["case_id"], req["case_id"]) {
				reasons["cache_formal_history_mismatch"] = struct{}{}
			}
		}
		if rid, ok := row["request_id"].(string); !ok || rid == "" || seenIDs[rid] {
			ambig = true
		} else {
			seenIDs[rid] = true
		}
	}
	if ambig {
		reasons["cache_request_identity_ambiguous"] = struct{}{}
	}
	return sortedKeys(reasons)
}

func quantizationQualification(left, right *TrialData) map[string]any {
	reasons, lineages := map[string]struct{}{}, make([]map[string]any, 0, 2)
	for _, pair := range []struct {
		label string
		td    *TrialData
	}{{"left", left}, {"right", right}} {
		workload, ok := trialWorkload(pair.td)
		if !ok {
			reasons[pair.label+":lineage_invalid"] = struct{}{}
			continue
		}
		decl := asMap(workload["model_lineage"])
		if len(decl) == 0 || !isTruthy(workload["model_lineage_records"]) {
			reasons[pair.label+":lineage_or_receipts_missing"] = struct{}{}
			continue
		}
		model := asMap(pair.td.Config["model"])
		if sha, has := model["sha256"]; (has && !deepEqualJSON(decl["output_sha256"], sha)) || !deepEqualJSON(decl["packing"], model["packing"]) {
			reasons[pair.label+":output_binding_mismatch"] = struct{}{}
		}
		if binding := asMap(pair.td.Config["quantization_artifact_binding"]); !hasExactMapKeys(binding, "root", "files") {
			reasons[pair.label+":artifact_file_bindings_missing"] = struct{}{}
		}
		lineages = append(lineages, decl)
	}
	if len(lineages) != 2 {
		reasons["two_complete_lineages_required"] = struct{}{}
	} else {
		for _, k := range lineageBaseFields {
			if !deepEqualJSON(lineages[0][k], lineages[1][k]) {
				reasons["same_base_mismatch:"+k] = struct{}{}
			}
		}
		if deepEqualJSON(lineages[0]["packing"], lineages[1]["packing"]) || deepEqualJSON(lineages[0]["output_sha256"], lineages[1]["output_sha256"]) {
			reasons["quantization_factor_not_different"] = struct{}{}
		}
	}
	return map[string]any{
		"definition": "same_base_quantization.v1", "eligible": len(reasons) == 0,
		"reasons": sortedKeys(reasons), "file_verification": []map[string]any{},
		"limitations": []string{"local_file_and_receipt_identity_not_author_authentication", "performance_qualification_is_separate"},
	}
}
