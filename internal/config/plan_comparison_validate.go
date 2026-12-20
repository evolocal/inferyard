package config

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

const (
	ComparisonPlanDefinition = "engine-comparison-plan.v1"
	ComparisonBlocks         = 6
)

var (
	comparisonBundleKeys = map[string]string{"zh-core": "core", "zh-core-v3": "core", "zh-svg-pelican": "pelican"}
	comparisonSlotRe     = regexp.MustCompile(`^block-(\d{2})-([ab])-(.+)$`)
)

type ComparisonSlot struct {
	Block      int
	Side       string
	BundleKey  string
	WorkloadID string
	TrialID    string
}

type comparisonProfileKey struct {
	kind    string
	hasName bool
	name    string
}

func ComparisonSlotSide(block int) string {
	if block%2 != 0 {
		return "a"
	}
	return "b"
}

func ComparisonSlotID(block int, side, bundleKey string) string {
	return fmt.Sprintf("block-%02d-%s-%s", block, side, bundleKey)
}

func ComparisonBundleKey(bundle map[string]any) (string, error) {
	id, isStr := asMapOrEmpty(bundle)["bundle_id"].(string)
	if bundle == nil || !isStr {
		return "", planContractErr("compare_plan.bundle", "bundle id is not a valid workload identifier")
	}
	if mapped, exists := comparisonBundleKeys[id]; exists {
		return mapped, nil
	}
	if !identifierRe.MatchString(id) {
		return "", planContractErr("compare_plan.bundle", "bundle id is not a valid workload identifier")
	}
	return id, nil
}

func toMapSliceStrict(v any) ([]map[string]any, bool) {
	raw, ok := asSlice(v)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, len(raw))
	for i, item := range raw {
		m, ok := asMap(item)
		if !ok {
			return nil, false
		}
		out[i] = m
	}
	return out, true
}

func ComparisonSlots(plan map[string]any) ([]ComparisonSlot, error) {
	exp, okExp := asMap(asMapOrEmpty(plan)["experiment"])
	comp, okComp := asMap(exp["comparison"])
	factorVal, hasFactor := comp["factor"]
	if plan == nil || !okExp || !okComp || len(comp) != 2 || comp["mode"] != "engine" || !hasFactor || factorVal != nil {
		return nil, planContractErr("plan.comparison", ComparisonPlanDefinition+" requires comparison.mode engine")
	}
	workloads, okW := toMapSliceStrict(exp["workloads"])
	trials, okT := toMapSliceStrict(plan["trials"])
	if !okW || len(workloads) == 0 || !okT {
		return nil, planContractErr("plan.workloads", ComparisonPlanDefinition+" requires workloads and trials")
	}
	type parsedWL struct {
		block int
		side  string
		key   string
		w     map[string]any
	}
	parsed, keys, seenKeys := make([]parsedWL, 0, len(workloads)), make([]string, 0, 2), map[string]bool{}
	for _, w := range workloads {
		wid, ok := w["workload_id"].(string)
		m := comparisonSlotRe.FindStringSubmatch(wid)
		if !ok || m == nil {
			return nil, planContractErr("plan.workloads.workload_id", "workload id must be block-NN-[ab]-<bundle>")
		}
		blk, _ := strconv.Atoi(m[1])
		parsed = append(parsed, parsedWL{blk, m[2], m[3], w})
		if blk == 1 {
			keys, seenKeys[m[3]] = append(keys, m[3]), true
		}
	}
	if (len(keys) != 1 && len(keys) != 2) || len(seenKeys) != len(keys) {
		return nil, planContractErr("plan.workloads", "one or two bundle workloads per block required")
	}
	if len(parsed) != ComparisonBlocks*len(keys) || len(trials) != len(parsed) {
		return nil, planContractErr("plan.workloads", fmt.Sprintf("exactly %d complete blocks required", ComparisonBlocks))
	}
	slots := make([]ComparisonSlot, len(parsed))
	for pos, item := range parsed {
		wid := stringVal(item.w["workload_id"])
		if item.block != pos/len(keys)+1 || item.key != keys[pos%len(keys)] || item.side != ComparisonSlotSide(item.block) || wid != ComparisonSlotID(item.block, item.side, item.key) {
			return nil, planContractErr("plan.comparison", "blocks, sides or bundle order are not frozen plan order")
		}
		if rep, ok := asInt64(item.w["repeats"]); stringVal(asMapOrEmpty(item.w["protocol"])["kind"]) != "fixed" || !isStrictInt(item.w["repeats"]) || !ok || rep != 1 {
			return nil, planContractErr("plan.comparison", "comparison slots require one fixed trial")
		}
		tr := trials[pos]
		if ri, ok := asInt64(tr["repeat_index"]); stringVal(tr["workload_id"]) != wid || !isStrictInt(tr["repeat_index"]) || !ok || ri != 0 || tr["requires_service_handoff"] != true {
			return nil, planContractErr("plan.comparison", "trial does not match its frozen slot")
		}
		slots[pos] = ComparisonSlot{item.block, item.side, item.key, wid, stringVal(tr["trial_id"])}
	}
	return slots, nil
}

func IsComparisonPlan(plan map[string]any) bool {
	slots, err := ComparisonSlots(plan)
	return err == nil && len(slots) > 0
}

func comparisonProfileKeyOf(cfg map[string]any) comparisonProfileKey {
	eng, kind := asMapOrEmpty(cfg["engine"]), "external"
	if IsLocalConfig(cfg) {
		kind = "local"
	}
	nameVal := eng["family"]
	if nameVal == nil || nameVal == "" || nameVal == false || nameVal == 0 || nameVal == int64(0) || nameVal == 0.0 {
		nameVal = eng["adapter"]
	}
	if nameVal == nil {
		return comparisonProfileKey{kind: kind}
	}
	return comparisonProfileKey{kind: kind, hasName: true, name: fmt.Sprint(nameVal)}
}

func ConfigPairBlockers(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"engine_mode_requires_local_profile"}
	}
	lfVal, rfVal := asMapOrEmpty(leftCfg["engine"])["family"], asMapOrEmpty(rightCfg["engine"])["family"]
	lf, rf := stringVal(lfVal), stringVal(rfVal)
	sameAsset := (lf == "mlx-lm" && rf == "omlx") || (lf == "omlx" && rf == "mlx-lm")
	crossFmt := (lf == "llama-cpp" && (rf == "mlx-lm" || rf == "omlx")) || (rf == "llama-cpp" && (lf == "mlx-lm" || lf == "omlx"))
	blockers := []string{}
	if evidence.ValuesEqual(lfVal, rfVal) {
		blockers = append(blockers, "engine_family_did_not_change")
	} else if !sameAsset && !crossFmt {
		blockers = append(blockers, "unsupported_engine_pair")
	}
	if sameAsset {
		lm, rm := asMapOrEmpty(leftCfg["model"]), asMapOrEmpty(rightCfg["model"])
		if stringVal(lm["kind"]) != "directory" || stringVal(rm["kind"]) != "directory" {
			blockers = append(blockers, "engine_mode_requires_directory_model")
		}
		if !evidence.ValuesEqual(lm["local_path"], rm["local_path"]) {
			blockers = append(blockers, "config.model.local_path:different")
		}
	}
	return blockers
}

func validateComparisonConfigProfiles(left, right map[string]map[string]any, prefix string) error {
	for _, side := range []map[string]map[string]any{left, right} {
		if len(side) == 0 {
			return planContractErr(prefix+".config", "at least one config per side required")
		}
		values := map[comparisonProfileKey]bool{}
		for _, cfg := range side {
			if !IsLocalConfig(cfg) {
				return planContractErr(prefix+".profile", "engine comparison requires local engine profiles")
			}
			values[comparisonProfileKeyOf(cfg)] = true
		}
		if len(values) != 1 {
			return planContractErr(prefix+".config", "one engine profile per side required")
		}
		for pk := range values {
			if !pk.hasName {
				return planContractErr(prefix+".engines", "local profile requires a family")
			}
		}
	}
	keys := make([]string, 0, len(left))
	for k := range left {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if blockers := ConfigPairBlockers(left[k], right[k]); len(blockers) > 0 {
			return planContractErr(prefix+".engines", strings.Join(blockers, "; "))
		}
	}
	return nil
}

func ValidateComparisonPlan(plan map[string]any, loaded map[string]*LoadedConfig) ([]ComparisonSlot, error) {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return nil, err
	}
	rawWorkloads, _ := toMapSliceStrict(asMapOrEmpty(plan["experiment"])["workloads"])
	workloads := make(map[string]map[string]any, len(rawWorkloads))
	for _, w := range rawWorkloads {
		workloads[stringVal(w["workload_id"])] = w
	}
	type sideKey struct{ side, bundleKey string }
	configsSHA, bundlesSHA := map[sideKey]any{}, map[string]any{}
	sideConfigs := map[string]map[string]map[string]any{"a": {}, "b": {}}
	for _, slot := range slots {
		lc := loaded[slot.WorkloadID]
		if lc == nil || lc.Config == nil {
			return nil, planContractErr("plan.comparison.config", "missing loaded workload config")
		}
		if asMapOrEmpty(lc.Config["execution"])["require_fresh_process"] != true {
			return nil, planContractErr("plan.comparison.fresh_process", "every comparison slot requires execution.require_fresh_process = true")
		}
		ref := workloads[slot.WorkloadID]
		cfgSHA, bndSHA := asMapOrEmpty(ref["config"])["sha256"], asMapOrEmpty(ref["bundle"])["sha256"]
		sk := sideKey{slot.Side, slot.BundleKey}
		if prev, ok := configsSHA[sk]; !ok {
			configsSHA[sk] = cfgSHA
		} else if !evidence.ValuesEqual(prev, cfgSHA) {
			return nil, planContractErr("plan.comparison.config", "one frozen config per side and bundle required")
		}
		if prev, ok := bundlesSHA[slot.BundleKey]; !ok {
			bundlesSHA[slot.BundleKey] = bndSHA
		} else if !evidence.ValuesEqual(prev, bndSHA) {
			return nil, planContractErr("plan.comparison.bundle", "one frozen bundle per comparison slot required")
		}
		if _, exists := sideConfigs[slot.Side][slot.BundleKey]; !exists {
			sideConfigs[slot.Side][slot.BundleKey] = lc.Config
		}
	}
	return slots, validateComparisonConfigProfiles(sideConfigs["a"], sideConfigs["b"], "plan.comparison")
}

func ComparisonSafety(configs []map[string]any) (map[string]any, error) {
	allHave, anyHas := true, false
	for _, c := range configs {
		if _, ok := c["safety"]; ok {
			anyHas = true
		} else {
			allHave = false
		}
	}
	if !allHave {
		if anyHas {
			return nil, planContractErr("compare_plan.profile", "mixed local and external engine profiles are not comparable")
		}
		return nil, nil
	}
	if len(configs) == 0 {
		return nil, nil
	}
	var minInterval pyNum
	haveInterval, checkEnv := false, false
	for _, c := range configs {
		policy := asMapOrEmpty(c["safety"])
		interval, ok := toPyNum(policy["interval_seconds"])
		if !ok {
			return nil, planContractErr("config.safety.interval_seconds", "invalid type or non-finite number")
		}
		if !haveInterval || interval.f < minInterval.f {
			minInterval, haveInterval = interval, true
		}
		if policy["check_environment"] == true {
			checkEnv = true
		}
	}
	return map[string]any{"interval_seconds": minInterval.toAny(), "check_environment": checkEnv, "max_external_cpu_percent": nil}, nil
}
