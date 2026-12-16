package analysis

import (
	"slices"
	"strings"

	"inferyard/internal/evidence"
)

var (
	legacyEngineFields = map[string]bool{
		"config.engine.release":          true,
		"config.engine.binary_sha256":    true,
		"identity.runtime_library_hashes": true,
		"config.conditions.cache_policy": true,
	}
	engineDifferences = []string{
		"config.engine.family",
		"config.engine.installation_sha256",
		"config.engine.startup_args",
		"identity.runtime_library_hashes",
	}
	modelFormatDifferences = []string{
		"config.model.kind",
		"config.model.local_path",
		"config.model.repo",
		"config.model.revision",
		"config.model.packing",
		"config.model.template_sha256",
	}
	engineTuningKeys = []string{
		"flash_attention", "batch_size", "ubatch_size",
		"kv_cache_type_k", "kv_cache_type_v", "gpu_layers",
	}
	mlxTuningKeys = []string{
		"kv_bits", "kv_group_size", "quantized_kv_start",
		"prefill_step_size", "max_kv_size",
	}
	llamaTuningOptions = map[string][]string{
		"flash_attention": {"-fa", "--flash-attn"},
		"batch_size":      {"-b", "--batch-size"},
		"ubatch_size":     {"-ub", "--ubatch-size"},
		"kv_cache_type_k": {"-ctk", "--cache-type-k"},
		"kv_cache_type_v": {"-ctv", "--cache-type-v"},
		"gpu_layers":      {"-ngl", "--gpu-layers", "--n-gpu-layers"},
	}
)

func engineFamilyPair(leftCfg, rightCfg map[string]any) (string, string, bool) {
	lf := asString(asMap(leftCfg["engine"])["family"])
	rf := asString(asMap(rightCfg["engine"])["family"])
	return lf, rf, lf != "" && rf != ""
}

func isSameAssetPair(lf, rf string) bool {
	return (lf == "mlx-lm" && rf == "omlx") || (lf == "omlx" && rf == "mlx-lm")
}

func isCrossFormatPair(lf, rf string) bool {
	return (lf == "llama-cpp" && (rf == "mlx-lm" || rf == "omlx")) ||
		(rf == "llama-cpp" && (lf == "mlx-lm" || lf == "omlx"))
}

func isSupportedEnginePair(lf, rf string) bool {
	return isSameAssetPair(lf, rf) || isCrossFormatPair(lf, rf)
}

func allowedEngineDifferences(leftCfg, rightCfg map[string]any) map[string]bool {
	out := make(map[string]bool, len(engineDifferences)+len(modelFormatDifferences))
	for _, f := range engineDifferences {
		out[f] = true
	}
	lf, rf, _ := engineFamilyPair(leftCfg, rightCfg)
	if isCrossFormatPair(lf, rf) {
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
	blockers := []string{}
	if deepEqualJSON(lf, rf) {
		blockers = append(blockers, "engine_family_did_not_change")
	} else if !isSupportedEnginePair(asString(lf), asString(rf)) {
		blockers = append(blockers, "unsupported_engine_pair")
	}
	if isSameAssetPair(asString(lf), asString(rf)) &&
		(asString(asMap(leftCfg["model"])["kind"]) != "directory" ||
			asString(asMap(rightCfg["model"])["kind"]) != "directory") {
		blockers = append(blockers, "engine_mode_requires_directory_model")
	}
	return append(blockers, engineComparisonPending)
}

// ConfigPairBlockers checks supported engine pairs for plan freezing and reading,
// matching contracts/engine_profiles.py:config_pair_blockers.
func ConfigPairBlockers(leftCfg, rightCfg map[string]any) []string {
	raw := enginePairBlockers(leftCfg, rightCfg)
	blockers := make([]string, 0, len(raw)+1)
	for _, b := range raw {
		if b != engineComparisonPending {
			blockers = append(blockers, b)
		}
	}
	lf, rf, _ := engineFamilyPair(leftCfg, rightCfg)
	if isSameAssetPair(lf, rf) &&
		!deepEqualJSON(asMap(leftCfg["model"])["local_path"], asMap(rightCfg["model"])["local_path"]) {
		blockers = append(blockers, "config.model.local_path:different")
	}
	return blockers
}

func llamaTuningArguments(args []string) (map[string]string, error) {
	observed := map[string]string{}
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
	return observed, nil
}

func observeEngineTuning(cfg map[string]any) (map[string]map[string]any, error) {
	eng := asMap(cfg["engine"])
	family := asString(eng["family"])
	observed := map[string]string{}
	if family == "llama-cpp" {
		var err error
		observed, err = llamaTuningArguments(stringSlice(eng["startup_args"]))
		if err != nil {
			return nil, err
		}
	}
	out := make(map[string]map[string]any, len(engineTuningKeys))
	for _, key := range engineTuningKeys {
		if family == "llama-cpp" {
			val := "engine_default"
			if v, ok := observed[key]; ok {
				val = v
			}
			out[key] = map[string]any{
				"value": val, "source": "verified_startup_args", "missing_reason": nil,
			}
		} else {
			out[key] = map[string]any{
				"value": nil, "source": nil, "missing_reason": family + "_load_parameters_not_exposed",
			}
		}
	}
	return out, nil
}

func comparisonTuningKeys(leftCfg, rightCfg map[string]any) []string {
	keys := append([]string(nil), engineTuningKeys...)
	lf, rf, _ := engineFamilyPair(leftCfg, rightCfg)
	if lf == "mlx-lm" || rf == "mlx-lm" {
		keys = append(keys, mlxTuningKeys...)
	}
	return keys
}

func observeEngineTuningForTrial(td *TrialData, keys []string) (map[string]map[string]any, error) {
	out, err := observeEngineTuning(td.Config)
	if err != nil {
		return out, err
	}
	family := asString(asMap(td.Config["engine"])["family"])
	for _, key := range keys {
		if _, exists := out[key]; !exists {
			out[key] = map[string]any{
				"value": nil, "source": nil, "missing_reason": family + "_load_parameters_not_exposed",
			}
		}
	}
	if td == nil || td.Evidence == nil {
		return out, nil
	}
	obs, oErr := optionalObservation(td.Evidence, "startup_parameters", "pre_idle")
	if oErr != nil || len(obs) == 0 {
		return out, nil
	}
	params := asMap(obs["parameters"])
	if len(params) == 0 {
		return out, nil
	}
	for _, key := range keys {
		entry := asMap(params[key])
		if len(entry) == 0 {
			continue
		}
		status := asString(entry["status"])
		if entry["observed"] != nil {
			row := map[string]any{
				"value":          entry["observed"],
				"source":         entry["source"],
				"missing_reason": nil,
			}
			if status != "" {
				row["verification"] = status
				if status == "mismatch" && entry["requested"] != nil {
					row["requested"] = entry["requested"]
				}
			}
			out[key] = row
			continue
		}
		if entry["requested"] != nil {
			row := map[string]any{
				"value":          nil,
				"source":         nil,
				"missing_reason": "startup_parameter_unverified",
				"requested":      entry["requested"],
			}
			if status != "" {
				row["verification"] = status
			}
			out[key] = row
		}
	}
	return out, nil
}
