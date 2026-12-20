package config

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

type ComparisonPlanOptions struct {
	LeftConfigs     []string
	RightConfigs    []string
	Bundles         []string
	ExperimentID    string
	HasExperimentID bool
	Destination     string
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

func loadComparisonBundles(specs []string) (map[string]comparisonBundleDoc, []string, error) {
	knownList, err := bundles.BundleNames()
	if err != nil {
		return nil, nil, err
	}
	known := make(map[string]bool, len(knownList))
	for _, name := range knownList {
		known[name] = true
	}
	if len(specs) == 0 {
		if specs, err = bundles.DefaultBundles(); err != nil {
			return nil, nil, err
		}
	}
	docs, order := make(map[string]comparisonBundleDoc, len(specs)), make([]string, 0, len(specs))
	for _, spec := range specs {
		var raw []byte
		if known[spec] {
			raw, err = bundles.BundleBytes(spec)
		} else if expanded, eErr := expandHomePath(spec); eErr != nil {
			err = eErr
		} else if resolved, rErr := evidence.ResolvePath(expanded); rErr != nil {
			err = rErr
		} else {
			raw, err = ReadDocument(resolved)
		}
		if err != nil {
			return nil, nil, err
		}
		parsed, err := ParseJSONObject(raw, "document")
		if err != nil {
			return nil, nil, err
		}
		if err := requireInput(parsed, "bundle"); err != nil {
			return nil, nil, err
		}
		bdoc, err := bundles.ValidateBundleBytes(raw)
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
		rawBundle, err := ReadDocument(stringVal(asMapOrEmpty(loaded.Config["bundle"])["path"]))
		if err != nil {
			return nil, nil, err
		}
		result[key], order = comparisonSideConfig{loaded, rawBundle, loaded.Bundle}, append(order, key)
	}
	return result, order, nil
}

func requireComparisonCoverage(left, right map[string]comparisonSideConfig, expected map[string]comparisonBundleDoc) error {
	fmtList := func(items []string) string {
		sort.Strings(items)
		parts := make([]string, len(items))
		for i, s := range items {
			parts[i] = "'" + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `'`, `\'`) + "'"
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	for _, side := range []struct {
		label string
		cfgs  map[string]comparisonSideConfig
	}{{"left", left}, {"right", right}} {
		var missing, extra []string
		for k := range expected {
			if _, ok := side.cfgs[k]; !ok {
				missing = append(missing, k)
			}
		}
		for k := range side.cfgs {
			if _, ok := expected[k]; !ok {
				extra = append(extra, k)
			}
		}
		if len(missing) > 0 || len(extra) > 0 {
			msg := side.label + " configs do not cover the declared bundles"
			if len(missing) > 0 {
				msg += "; missing " + fmtList(missing)
			}
			if len(extra) > 0 {
				msg += "; extra " + fmtList(extra)
			}
			return planContractErr("compare_plan.bundle", msg)
		}
	}
	return nil
}

func requireComparisonBundleContent(left, right map[string]comparisonSideConfig, expected map[string]comparisonBundleDoc, order []string) error {
	for _, key := range order {
		want := evidence.SHA256Bytes(expected[key].raw)
		if evidence.SHA256Bytes(left[key].bundleRaw) != want {
			return planContractErr("compare_plan.bundle", "left config bundle content differs for "+key)
		}
		if evidence.SHA256Bytes(right[key].bundleRaw) != want {
			return planContractErr("compare_plan.bundle", "right config bundle content differs for "+key)
		}
	}
	return nil
}

func FreezeComparisonPlan(opts ComparisonPlanOptions) (map[string]any, error) {
	expected, expectedOrder, err := loadComparisonBundles(opts.Bundles)
	if err != nil {
		return nil, err
	}
	left, leftOrder, err := loadComparisonSideConfigs(opts.LeftConfigs)
	if err != nil {
		return nil, err
	}
	right, rightOrder, err := loadComparisonSideConfigs(opts.RightConfigs)
	if err != nil {
		return nil, err
	}
	if err := requireComparisonCoverage(left, right, expected); err != nil {
		return nil, err
	}
	if err := requireComparisonBundleContent(left, right, expected, expectedOrder); err != nil {
		return nil, err
	}
	leftCfg, rightCfg := map[string]map[string]any{}, map[string]map[string]any{}
	for k, v := range left {
		leftCfg[k] = v.loaded.Config
	}
	for k, v := range right {
		rightCfg[k] = v.loaded.Config
	}
	if err := validateComparisonConfigProfiles(leftCfg, rightCfg, "compare_plan"); err != nil {
		return nil, err
	}
	sanitize := func(s string) string {
		if c := strings.Trim(experimentIDSanitizeRe.ReplaceAllString(s, "-"), "-"); c != "" {
			return c
		}
		return "engine"
	}
	expID, err := deriveExperimentID(opts.ExperimentID, opts.HasExperimentID, "engine-compare-"+sanitize(comparisonProfileKeyOf(leftCfg[leftOrder[0]]).name)+"-vs-"+sanitize(comparisonProfileKeyOf(rightCfg[rightOrder[0]]).name))
	if err != nil {
		return nil, err
	}
	type wlItem struct {
		block int
		key   string
		def   map[string]any
		limit int64
		total pyNum
	}
	files, items, allConfigs := map[string][]byte{}, []wlItem{}, []map[string]any{}
	addSide := func(side string, cfgs map[string]comparisonSideConfig, order []string) error {
		for _, key := range order {
			entry := cfgs[key]
			allConfigs = append(allConfigs, entry.loaded.Config)
			bndPath, cfgPath := "bundle-"+key+".json", fmt.Sprintf("%s-%s-config.json", side, key)
			cfgCopy, payload, cfgSHA, err := freezeSideConfig(entry.loaded.Config, bndPath)
			if err != nil {
				return err
			}
			files[cfgPath], files[bndPath] = payload, entry.bundleRaw
			rawCases, _ := asSlice(entry.bundle["cases"])
			cases := make([]string, len(rawCases))
			for i, rc := range rawCases {
				cases[i] = stringVal(asMapOrEmpty(rc)["case_id"])
			}
			bndSHA := evidence.SHA256Bytes(entry.bundleRaw)
			for block := 1; block <= ComparisonBlocks; block++ {
				if ComparisonSlotSide(block) == side {
					def, lim, tot, err := buildFixedWorkloadDef(ComparisonSlotID(block, side, key), cfgPath, cfgSHA, bndPath, bndSHA, cfgCopy, entry.bundle, cases)
					if err != nil {
						return err
					}
					items = append(items, wlItem{block, key, def, lim, tot})
				}
			}
		}
		return nil
	}
	if err := addSide("a", left, leftOrder); err != nil {
		return nil, err
	}
	if err := addSide("b", right, rightOrder); err != nil {
		return nil, err
	}
	bundleRank := make(map[string]int, len(expectedOrder))
	for i, k := range expectedOrder {
		bundleRank[k] = i
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].block != items[j].block {
			return items[i].block < items[j].block
		}
		return bundleRank[items[i].key] < bundleRank[items[j].key]
	})
	definitions := make([]any, len(items))
	var maxRequests, minDisk, minMem int64
	var maxWall pyNum
	for i, it := range items {
		definitions[i], maxRequests, maxWall = it.def, maxRequests+it.limit, addPyNum(maxWall, it.total)
	}
	for i, c := range allConfigs {
		d, _ := asInt64(asMapOrEmpty(c["output"])["min_disk_bytes"])
		m, _ := asInt64(asMapOrEmpty(c["output"])["min_available_memory_bytes"])
		if i == 0 || d > minDisk {
			minDisk = d
		}
		if i == 0 || m > minMem {
			minMem = m
		}
	}
	safety, err := ComparisonSafety(allConfigs)
	if err != nil {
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
	destPath := ""
	if opts.Destination != "" {
		if _, err := os.Stat(opts.Destination); err == nil {
			return nil, planContractErr("compare_plan.out", "output directory must not exist")
		}
		if destPath, err = evidence.ResolvePath(opts.Destination); err != nil {
			return nil, err
		}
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
