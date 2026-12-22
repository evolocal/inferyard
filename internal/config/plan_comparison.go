package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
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

type ComparisonPlanOptions struct {
	LeftConfigs     []string
	RightConfigs    []string
	Bundles         []string
	ExperimentID    string
	HasExperimentID bool
	Destination     string
}

type ComparisonSlot struct {
	Block      int
	Side       string
	BundleKey  string
	WorkloadID string
	TrialID    string
}

type comparisonBundleDoc struct {
	raw    []byte
	bundle map[string]any
}

type comparisonSideConfig struct {
	loaded    *LoadedConfig
	bundleRaw []byte
	bundle    map[string]any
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
	if id, ok := asMapOrEmpty(bundle)["bundle_id"].(string); bundle != nil && ok {
		if mapped, exists := comparisonBundleKeys[id]; exists {
			return mapped, nil
		}
		if identifierRe.MatchString(id) {
			return id, nil
		}
	}
	return "", planContractErr("compare_plan.bundle", "bundle id is not a valid workload identifier")
}

func toMapSliceStrict(v any) ([]map[string]any, bool) {
	raw, ok := asSlice(v)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, len(raw))
	for i, item := range raw {
		if out[i], ok = asMap(item); !ok {
			return nil, false
		}
	}
	return out, true
}

func loadComparisonBundles(specs []string) (map[string]comparisonBundleDoc, []string, error) {
	known, err := bundles.BundleNames()
	if err == nil && len(specs) == 0 {
		specs, err = bundles.DefaultBundles()
	}
	if err != nil {
		return nil, nil, err
	}
	docs, order := make(map[string]comparisonBundleDoc, len(specs)), make([]string, 0, len(specs))
	for _, spec := range specs {
		var raw []byte
		if slices.Contains(known, spec) {
			raw, err = bundles.BundleBytes(spec)
		} else if p, e := expandHomePath(spec); e != nil {
			err = e
		} else if res, e := evidence.ResolvePath(p); e != nil {
			err = e
		} else {
			raw, err = ReadDocument(res)
		}
		if err != nil {
			return nil, nil, err
		}
		bdoc, err := parseAndValidateBundle(raw, "document", false)
		if err != nil {
			return nil, nil, err
		}
		key, err := ComparisonBundleKey(bdoc)
		if err != nil {
			return nil, nil, err
		}
		if _, dup := docs[key]; dup {
			return nil, nil, planContractErr("compare_plan.bundle", "duplicate bundle supplied")
		}
		docs[key], order = comparisonBundleDoc{raw, bdoc}, append(order, key)
	}
	if len(docs) != 1 && len(docs) != 2 {
		return nil, nil, planContractErr("compare_plan.bundle", "one or two bundles required")
	}
	return docs, order, nil
}

func loadComparisonSideConfigs(paths []string) (map[string]comparisonSideConfig, []string, error) {
	if len(paths) == 0 {
		return nil, nil, planContractErr("compare_plan.config", "at least one config per side required")
	}
	result, order := make(map[string]comparisonSideConfig, len(paths)), make([]string, 0, len(paths))
	for _, p := range paths {
		loaded, err := LoadConfigWithBundle(p)
		if err != nil {
			return nil, nil, err
		}
		key, err := ComparisonBundleKey(loaded.Bundle)
		if err != nil {
			return nil, nil, err
		}
		if _, dup := result[key]; dup {
			return nil, nil, planContractErr("compare_plan.config", "duplicate config for one bundle")
		}
		rawBundle, err := ReadDocument(strAt(mapAt(loaded.Config, "bundle"), "path"))
		if err != nil {
			return nil, nil, err
		}
		result[key], order = comparisonSideConfig{loaded, rawBundle, loaded.Bundle}, append(order, key)
	}
	return result, order, nil
}

func requireComparisonCoverage(left, right map[string]comparisonSideConfig, expected map[string]comparisonBundleDoc) error {
	diff := func(a, b []string, label string) string {
		var out []string
		for _, k := range a {
			if !slices.Contains(b, k) {
				out = append(out, "'"+strings.ReplaceAll(strings.ReplaceAll(k, `\`, `\\`), `'`, `\'`)+"'")
			}
		}
		if len(out) == 0 {
			return ""
		}
		return "; " + label + " [" + strings.Join(out, ", ") + "]"
	}
	expKeys := sortedKeys(expected)
	for _, side := range []struct {
		label string
		cfgs  map[string]comparisonSideConfig
	}{{"left", left}, {"right", right}} {
		sKeys := sortedKeys(side.cfgs)
		if tail := diff(expKeys, sKeys, "missing") + diff(sKeys, expKeys, "extra"); tail != "" {
			return planContractErr("compare_plan.bundle", side.label+" configs do not cover the declared bundles"+tail)
		}
	}
	return nil
}

func requireComparisonBundleContent(left, right map[string]comparisonSideConfig, expected map[string]comparisonBundleDoc, order []string) error {
	for _, key := range order {
		want := evidence.SHA256Bytes(expected[key].raw)
		if err := runChecks([]contractCheck{
			{evidence.SHA256Bytes(left[key].bundleRaw) == want, "compare_plan.bundle", "left config bundle content differs for " + key},
			{evidence.SHA256Bytes(right[key].bundleRaw) == want, "compare_plan.bundle", "right config bundle content differs for " + key},
		}); err != nil {
			return err
		}
	}
	return nil
}

func ComparisonSlots(plan map[string]any) ([]ComparisonSlot, error) {
	exp, okExp := asMap(asMapOrEmpty(plan)["experiment"])
	comp, okComp := asMap(exp["comparison"])
	if factor, hasF := comp["factor"]; plan == nil || !okExp || !okComp || len(comp) != 2 || comp["mode"] != "engine" || !hasF || factor != nil {
		return nil, planContractErr("plan.comparison", ComparisonPlanDefinition+" requires comparison.mode engine")
	}
	workloads, okW := toMapSliceStrict(exp["workloads"])
	trials, okT := toMapSliceStrict(plan["trials"])
	if !okW || len(workloads) == 0 || !okT {
		return nil, planContractErr("plan.workloads", ComparisonPlanDefinition+" requires workloads and trials")
	}
	slots, keys, seenKeys := make([]ComparisonSlot, len(workloads)), make([]string, 0, 2), map[string]bool{}
	for i, w := range workloads {
		wid, ok := w["workload_id"].(string)
		m := comparisonSlotRe.FindStringSubmatch(wid)
		if !ok || m == nil {
			return nil, planContractErr("plan.workloads.workload_id", "workload id must be block-NN-[ab]-<bundle>")
		}
		blk, _ := strconv.Atoi(m[1])
		slots[i] = ComparisonSlot{Block: blk, Side: m[2], BundleKey: m[3], WorkloadID: wid}
		if blk == 1 {
			keys, seenKeys[m[3]] = append(keys, m[3]), true
		}
	}
	if err := runChecks([]contractCheck{
		{(len(keys) == 1 || len(keys) == 2) && len(seenKeys) == len(keys), "plan.workloads", "one or two bundle workloads per block required"},
		{len(slots) == ComparisonBlocks*len(keys) && len(trials) == len(slots), "plan.workloads", fmt.Sprintf("exactly %d complete blocks required", ComparisonBlocks)},
	}); err != nil {
		return nil, err
	}
	for pos, s := range slots {
		w, tr := workloads[pos], trials[pos]
		rep, okRep := asInt64(w["repeats"])
		ri, okRI := asInt64(tr["repeat_index"])
		if err := runChecks([]contractCheck{
			{s.Block == pos/len(keys)+1 && s.BundleKey == keys[pos%len(keys)] && s.Side == ComparisonSlotSide(s.Block) && s.WorkloadID == ComparisonSlotID(s.Block, s.Side, s.BundleKey), "plan.comparison", "blocks, sides or bundle order are not frozen plan order"},
			{strAt(mapAt(w, "protocol"), "kind") == "fixed" && okRep && rep == 1, "plan.comparison", "comparison slots require one fixed trial"},
			{strAt(tr, "workload_id") == s.WorkloadID && okRI && ri == 0 && tr["requires_service_handoff"] == true, "plan.comparison", "trial does not match its frozen slot"},
		}); err != nil {
			return nil, err
		}
		slots[pos].TrialID = strAt(tr, "trial_id")
	}
	return slots, nil
}

func IsComparisonPlan(plan map[string]any) bool {
	slots, err := ComparisonSlots(plan)
	return err == nil && len(slots) > 0
}

func comparisonProfileKeyOf(cfg map[string]any) comparisonProfileKey {
	eng, kind := mapAt(cfg, "engine"), "external"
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
	return comparisonProfileKey{kind, true, fmt.Sprint(nameVal)}
}

func ConfigPairBlockers(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"engine_mode_requires_local_profile"}
	}
	lfVal, rfVal := mapAt(leftCfg, "engine")["family"], mapAt(rightCfg, "engine")["family"]
	lf, rf := stringVal(lfVal), stringVal(rfVal)
	lCaps, lOK := engine.CapabilitiesOf(lf)
	rCaps, rOK := engine.CapabilitiesOf(rf)
	sameAsset := lOK && rOK && lf != rf && engine.SamePrimaryFormat(lf, rf) && lCaps.DirectoryModel && rCaps.DirectoryModel
	crossFmt := lOK && rOK && lf != rf && !engine.SamePrimaryFormat(lf, rf) &&
		lCaps.SupportsFormalBenchmark && rCaps.SupportsFormalBenchmark &&
		!lCaps.RequiresRuntimeConfig && !rCaps.RequiresRuntimeConfig &&
		(lCaps.DirectoryModel != rCaps.DirectoryModel)
	blockers := []string{}
	if evidence.ValuesEqual(lfVal, rfVal) {
		blockers = append(blockers, "engine_family_did_not_change")
	} else if !sameAsset && !crossFmt {
		blockers = append(blockers, "unsupported_engine_pair")
	}
	if sameAsset {
		lm, rm := mapAt(leftCfg, "model"), mapAt(rightCfg, "model")
		if strAt(lm, "kind") != "directory" || strAt(rm, "kind") != "directory" {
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
			pk := comparisonProfileKeyOf(cfg)
			if !pk.hasName {
				return planContractErr(prefix+".engines", "local profile requires a family")
			}
			values[pk] = true
		}
		if len(values) != 1 {
			return planContractErr(prefix+".config", "one engine profile per side required")
		}
	}
	for _, k := range sortedKeys(left) {
		if blockers := ConfigPairBlockers(left[k], right[k]); len(blockers) > 0 {
			return planContractErr(prefix+".engines", strings.Join(blockers, "; "))
		}
	}
	return nil
}

func pinConsistent[K comparable](m map[K]any, key K, val any, field, reason string) error {
	if prev, ok := m[key]; !ok {
		m[key] = val
	} else if !evidence.ValuesEqual(prev, val) {
		return planContractErr(field, reason)
	}
	return nil
}

func ValidateComparisonPlan(plan map[string]any, loaded map[string]*LoadedConfig) ([]ComparisonSlot, error) {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return nil, err
	}
	rawWLs, _ := toMapSliceStrict(mapAt(plan, "experiment")["workloads"])
	configsSHA, bundlesSHA := map[[2]string]any{}, map[string]any{}
	sideConfigs := map[string]map[string]map[string]any{"a": {}, "b": {}}
	for i, slot := range slots {
		lc, ref := loaded[slot.WorkloadID], rawWLs[i]
		if err := firstErr(
			runChecks([]contractCheck{
				{lc != nil && lc.Config != nil, "plan.comparison.config", "missing loaded workload config"},
				{lc != nil && mapAt(lc.Config, "execution")["require_fresh_process"] == true, "plan.comparison.fresh_process", "every comparison slot requires execution.require_fresh_process = true"},
			}),
			pinConsistent(configsSHA, [2]string{slot.Side, slot.BundleKey}, mapAt(ref, "config")["sha256"], "plan.comparison.config", "one frozen config per side and bundle required"),
			pinConsistent(bundlesSHA, slot.BundleKey, mapAt(ref, "bundle")["sha256"], "plan.comparison.bundle", "one frozen bundle per comparison slot required"),
		); err != nil {
			return nil, err
		}
		sideConfigs[slot.Side][slot.BundleKey] = lc.Config
	}
	return slots, validateComparisonConfigProfiles(sideConfigs["a"], sideConfigs["b"], "plan.comparison")
}

func ComparisonSafety(configs []map[string]any) (map[string]any, error) {
	if !slices.ContainsFunc(configs, func(c map[string]any) bool { _, ok := c["safety"]; return ok }) {
		return nil, nil
	}
	if slices.ContainsFunc(configs, func(c map[string]any) bool { _, ok := c["safety"]; return !ok }) {
		return nil, planContractErr("compare_plan.profile", "mixed local and external engine profiles are not comparable")
	}
	var minInterval pyNum
	checkEnv := false
	for i, c := range configs {
		policy := mapAt(c, "safety")
		interval, err := reqPyNum(policy, "interval_seconds", "config.safety.interval_seconds")
		if err != nil {
			return nil, err
		}
		if i == 0 || interval.f < minInterval.f {
			minInterval = interval
		}
		checkEnv = checkEnv || policy["check_environment"] == true
	}
	return map[string]any{"interval_seconds": minInterval.toAny(), "check_environment": checkEnv, "max_external_cpu_percent": nil}, nil
}

func sideConfigDocs(m map[string]comparisonSideConfig) map[string]map[string]any {
	out := make(map[string]map[string]any, len(m))
	for k, v := range m {
		out[k] = v.loaded.Config
	}
	return out
}

func FreezeComparisonPlan(opts ComparisonPlanOptions) (map[string]any, error) {
	expected, expectedOrder, e1 := loadComparisonBundles(opts.Bundles)
	left, leftOrder, e2 := loadComparisonSideConfigs(opts.LeftConfigs)
	right, rightOrder, e3 := loadComparisonSideConfigs(opts.RightConfigs)
	if err := firstErr(e1, e2, e3); err != nil {
		return nil, err
	}
	leftDocs, rightDocs := sideConfigDocs(left), sideConfigDocs(right)
	if err := firstErr(
		requireComparisonCoverage(left, right, expected),
		requireComparisonBundleContent(left, right, expected, expectedOrder),
		validateComparisonConfigProfiles(leftDocs, rightDocs, "compare_plan"),
	); err != nil {
		return nil, err
	}
	expID, err := deriveExperimentID(opts.ExperimentID, opts.HasExperimentID, "engine-compare-"+sanitizeExpIDPart(comparisonProfileKeyOf(leftDocs[leftOrder[0]]).name)+"-vs-"+sanitizeExpIDPart(comparisonProfileKeyOf(rightDocs[rightOrder[0]]).name))
	if err != nil {
		return nil, err
	}
	type wlTmpl struct {
		def map[string]any
		lim int64
		tot pyNum
	}
	files, tmpls, allConfigs := map[string][]byte{}, map[[2]string]wlTmpl{}, []map[string]any{}
	var minDisk, minMem int64
	for _, side := range []struct {
		id string
		m  map[string]comparisonSideConfig
	}{{"a", left}, {"b", right}} {
		for _, key := range expectedOrder {
			entry := side.m[key]
			allConfigs = append(allConfigs, entry.loaded.Config)
			out := mapAt(entry.loaded.Config, "output")
			minDisk, minMem = max(minDisk, intAt(out, "min_disk_bytes")), max(minMem, intAt(out, "min_available_memory_bytes"))
			bndPath, cfgPath := "bundle-"+key+".json", fmt.Sprintf("%s-%s-config.json", side.id, key)
			cfgCopy, payload, cfgSHA, err := freezeSideConfig(entry.loaded.Config, bndPath)
			if err != nil {
				return nil, err
			}
			def, lim, tot, err := buildFixedWorkloadDef("", cfgPath, cfgSHA, bndPath, evidence.SHA256Bytes(entry.bundleRaw), cfgCopy, entry.bundle, extractCaseIDs(entry.bundle))
			if err != nil {
				return nil, err
			}
			files[cfgPath], files[bndPath], tmpls[[2]string{side.id, key}] = payload, entry.bundleRaw, wlTmpl{def, lim, tot}
		}
	}
	definitions := make([]any, 0, ComparisonBlocks*len(expectedOrder))
	var maxRequests int64
	var maxWall pyNum
	for block := 1; block <= ComparisonBlocks; block++ {
		side := ComparisonSlotSide(block)
		for _, key := range expectedOrder {
			t := tmpls[[2]string{side, key}]
			def := maps.Clone(t.def)
			def["workload_id"] = ComparisonSlotID(block, side, key)
			definitions, maxRequests, maxWall = append(definitions, def), maxRequests+t.lim, maxWall.add(t.tot)
		}
	}
	safety, e1 := ComparisonSafety(allConfigs)
	destPath, e2 := resolveNewPlanDest(opts.Destination, "compare_plan.out")
	if err := firstErr(e1, e2); err != nil {
		return nil, err
	}
	experiment := map[string]any{
		"schema_version": int64(SchemaVersion), "experiment_id": expID, "name": "Engine comparison: " + expID,
		"definition_versions": DefaultDefinitionVersions(), "execution": FixedSerialExecution(),
		"comparison": map[string]any{"mode": "engine", "factor": nil},
		"budget":     map[string]any{"max_requests": maxRequests, "max_wall_seconds": maxWall.toAny(), "min_disk_bytes": minDisk, "min_available_memory_bytes": minMem},
		"workloads":  definitions,
	}
	if safety != nil {
		experiment["safety"] = safety
	}
	return stageExperimentAndWrite("inferyard-compare-plan-*", "experiment.json", files, experiment, "", destPath, func(fp *FrozenPlan) error {
		slots, err := ValidateComparisonPlan(fp.Plan, fp.Workloads)
		if err == nil && len(slots) == 0 {
			return planContractErr("compare_plan.workloads", "comparison plan has no slots")
		}
		return err
	})
}

func PrepareComparisonPlan(opts ComparisonPlanOptions) (map[string]any, error) {
	opts.Destination = ""
	return FreezeComparisonPlan(opts)
}

func WriteComparisonPlan(opts ComparisonPlanOptions) (map[string]any, error) {
	if opts.Destination == "" {
		return nil, planContractErr("compare_plan.out", "output directory required")
	}
	return FreezeComparisonPlan(opts)
}
