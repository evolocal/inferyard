package analysis

import (
	"slices"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

func formalBenchmarkDriver(family string) (engine.Driver, bool) {
	d, ok := engine.Lookup(family)
	if !ok || !d.Capabilities().SupportsFormalBenchmark {
		return nil, false
	}
	return d, true
}

func isSameAssetPair(lf, rf string) bool {
	da, okA := formalBenchmarkDriver(lf)
	db, okB := formalBenchmarkDriver(rf)
	return okA && okB && da.ID() != db.ID() && engine.SamePrimaryFormat(da.ID(), db.ID())
}

func isCrossFormatPair(lf, rf string) bool {
	da, okA := formalBenchmarkDriver(lf)
	db, okB := formalBenchmarkDriver(rf)
	return okA && okB && da.ID() != db.ID() && !engine.SamePrimaryFormat(da.ID(), db.ID())
}

func enginePairBlockers(leftCfg, rightCfg dict) []string {
	if !evidence.IsLocalConfig(leftCfg) || !evidence.IsLocalConfig(rightCfg) {
		return []string{"engine_mode_requires_local_profile"}
	}
	lf, rf := asMap(leftCfg["engine"])["family"], asMap(rightCfg["engine"])["family"]
	ls, rs, same := asString(lf), asString(rf), deepEqualJSON(lf, rf)
	capsL, _ := engine.CapabilitiesOf(ls)
	capsR, _ := engine.CapabilitiesOf(rs)
	return appendConds(nil,
		condTag{same, "engine_family_did_not_change"},
		condTag{!same && !isSameAssetPair(ls, rs) && !isCrossFormatPair(ls, rs), "unsupported_engine_pair"},
		condTag{isSameAssetPair(ls, rs) && capsL.DirectoryModel && capsR.DirectoryModel && (asString(asMap(leftCfg["model"])["kind"]) != "directory" || asString(asMap(rightCfg["model"])["kind"]) != "directory"), "engine_mode_requires_directory_model"},
		condTag{true, engineComparisonPending},
	)
}

func compareTuningKeys(families [2]string) []string {
	keys := slices.Clone(engineTuningKeys)
	for _, fam := range families {
		if spec, ok := engine.TuningSpecOf(fam); ok {
			for _, k := range spec.ExtraCompareKeys {
				if !slices.Contains(keys, k) {
					keys = append(keys, k)
				}
			}
		}
	}
	return keys
}

func observeEngineTuningForTrial(td *TrialData, keys []string) (map[string]dict, error) {
	eng := asMap(td.Config["engine"])
	family, observed := asString(eng["family"]), map[string]string{}
	tuningSpec, _ := engine.TuningSpecOf(family)
	if tuningSpec.SupportsStartupArgsFallback {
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
		} else if tuningSpec.SupportsStartupArgsFallback && slices.Contains(engineTuningKeys, k) {
			out[k] = dict{"value": firstStr(observed[k], "engine_default"), "source": "verified_startup_args", "missing_reason": nil}
		} else {
			out[k] = dict{"value": nil, "source": nil, "missing_reason": family + "_load_parameters_not_exposed"}
		}
	}
	return out, nil
}
