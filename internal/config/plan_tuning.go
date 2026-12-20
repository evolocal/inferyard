package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	TuningComparisonPlanDefinition = "tuning-comparison-plan.v1"
	TuningScheduleABBA             = "abba"
	TuningScheduleABAB             = "abab"
)

var (
	tuningScheduleSides            = map[string][]string{TuningScheduleABBA: {"a", "b", "b", "a"}, TuningScheduleABAB: {"a", "b", "a", "b", "a", "b"}}
	defaultTuningPlanLimitations   = []any{"same_engine_interleaved_tuning_plan", "operator_service_handoff_required_between_blocks"}
	ignoredTuningStartupValueFlags = map[string]bool{"--host": true, "-H": true, "--port": true, "-p": true, "-m": true, "--model": true, "--model-dir": true, "--model-path": true, "--hf-repo": true, "--served-model-name": true}
)

type TuningComparisonSlot struct {
	Block        int    `json:"block"`
	Side         string `json:"side"`
	BundleKey    string `json:"bundle_key"`
	WorkloadID   string `json:"workload_id"`
	ConfigPath   string `json:"config_path"`
	ConfigSHA256 string `json:"config_sha256"`
	BundlePath   string `json:"bundle_path"`
	BundleSHA256 string `json:"bundle_sha256"`
}

type TuningComparisonPlanOptions struct {
	LeftConfigs     []string
	RightConfigs    []string
	Bundles         []string
	Schedule        string
	ExperimentID    string
	HasExperimentID bool
	Destination     string
}

type FrozenTuningPlan struct {
	Root         string
	PlanPath     string
	Plan         map[string]any
	Schedule     string
	Slots        []TuningComparisonSlot
	ConfigA      map[string]any
	ConfigB      map[string]any
	ConfigASHA   string
	ConfigBSHA   string
	Bundle       map[string]any
	BundleKey    string
	BundleSHA256 string
}

// NormalizeTuningSchedule validates and normalizes schedule, defaulting empty to "abba".
func NormalizeTuningSchedule(raw string) (string, []string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		norm = TuningScheduleABBA
	}
	sides, ok := tuningScheduleSides[norm]
	if !ok {
		return "", nil, planContractErr("compare_plan.schedule", fmt.Sprintf("unsupported tuning schedule %q: expected abba or abab", raw))
	}
	return norm, slices.Clone(sides), nil
}

// FreezeTuningComparisonPlan validates and freezes one same-engine tuning comparison plan.
func FreezeTuningComparisonPlan(opts TuningComparisonPlanOptions) (map[string]any, error) {
	schedule, sides, err := NormalizeTuningSchedule(opts.Schedule)
	if err != nil {
		return nil, err
	}
	if len(opts.LeftConfigs) != 1 || len(opts.RightConfigs) != 1 {
		return nil, planContractErr("compare_plan.config", "tuning comparison requires exactly one --left-config and one --right-config")
	}
	leftSide, leftOrder, err := loadComparisonSideConfigs(opts.LeftConfigs)
	if err != nil {
		return nil, err
	}
	rightSide, rightOrder, err := loadComparisonSideConfigs(opts.RightConfigs)
	if err != nil {
		return nil, err
	}
	leftKey, rightKey := leftOrder[0], rightOrder[0]
	leftEntry, rightEntry := leftSide[leftKey], rightSide[rightKey]

	if len(opts.Bundles) > 0 {
		expected, expectedOrder, err := loadComparisonBundles(opts.Bundles)
		if err != nil {
			return nil, err
		}
		if len(expectedOrder) != 1 {
			return nil, planContractErr("compare_plan.bundle", "tuning comparison supports exactly one bundle")
		}
		if err := requireComparisonCoverage(leftSide, rightSide, expected); err != nil {
			return nil, err
		}
		if err := requireComparisonBundleContent(leftSide, rightSide, expected, expectedOrder); err != nil {
			return nil, err
		}
	} else if leftKey != rightKey {
		return nil, planContractErr("compare_plan.bundle", fmt.Sprintf("left and right configs use different bundles: %s vs %s", leftKey, rightKey))
	} else if evidence.SHA256Bytes(leftEntry.bundleRaw) != evidence.SHA256Bytes(rightEntry.bundleRaw) {
		return nil, planContractErr("compare_plan.bundle", "left and right config bundle content differs")
	}
	if blockers := ValidateTuningConfigPair(leftEntry.loaded.Config, rightEntry.loaded.Config); len(blockers) > 0 {
		return nil, planContractErr("compare_plan.tuning", strings.Join(blockers, "; "))
	}

	family := strings.TrimSpace(stringVal(asMapOrEmpty(leftEntry.loaded.Config["engine"])["family"]))
	cleanedFam := strings.Trim(experimentIDSanitizeRe.ReplaceAllString(family, "-"), "-")
	if cleanedFam == "" {
		cleanedFam = "engine"
	}
	expID, err := deriveExperimentID(opts.ExperimentID, opts.HasExperimentID, "tuning-compare-"+cleanedFam+"-"+schedule)
	if err != nil {
		return nil, err
	}
	bundlePath, bundleSHA := "bundle-"+leftKey+".json", evidence.SHA256Bytes(leftEntry.bundleRaw)
	cfgA, rawA, shaA, err := freezeSideConfig(leftEntry.loaded.Config, bundlePath)
	if err != nil {
		return nil, err
	}
	cfgB, rawB, shaB, err := freezeSideConfig(rightEntry.loaded.Config, bundlePath)
	if err != nil {
		return nil, err
	}
	slotList := make([]any, len(sides))
	for i, side := range sides {
		cfgPath, cfgSHA := "config-a.json", shaA
		if side == "b" {
			cfgPath, cfgSHA = "config-b.json", shaB
		}
		slotList[i] = map[string]any{
			"block": int64(i + 1), "side": side, "bundle_key": leftKey, "workload_id": ComparisonSlotID(i+1, side, leftKey),
			"config_path": cfgPath, "config_sha256": cfgSHA, "bundle_path": bundlePath, "bundle_sha256": bundleSHA,
		}
	}
	sideDesc := func(role, cfgPath, cfgSHA string, cfg map[string]any) map[string]any {
		args, _ := stringSlice(asMapOrEmpty(cfg["engine"])["startup_args"])
		var ctxVal any
		if n, ok := asInt64(asMapOrEmpty(cfg["conditions"])["context_size"]); ok {
			ctxVal = n
		}
		return map[string]any{"role": role, "config_path": cfgPath, "config_sha256": cfgSHA, "context_size": ctxVal, "startup_args": stringSliceToAny(args)}
	}
	modelDoc := asMapOrEmpty(cfgA["model"])
	plan := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": TuningComparisonPlanDefinition,
		"plan_sha256": strings.Repeat("0", 64), "experiment_id": expID, "mode": "tuning", "schedule": schedule, "engine_family": family,
		"model":       map[string]any{"display_name": stringVal(modelDoc["display_name"]), "local_path": stringVal(modelDoc["local_path"]), "repo": stringVal(modelDoc["repo"])},
		"bundle":      map[string]any{"key": leftKey, "bundle_id": stringVal(leftEntry.bundle["bundle_id"]), "version": stringVal(leftEntry.bundle["version"]), "path": bundlePath, "sha256": bundleSHA},
		"sides":       map[string]any{"a": sideDesc("baseline", "config-a.json", shaA, cfgA), "b": sideDesc("candidate", "config-b.json", shaB, cfgB)},
		"slots":       slotList, "limitations": deepCopyValue(defaultTuningPlanLimitations),
	}
	if plan["plan_sha256"], err = PlanHash(plan); err != nil {
		return nil, err
	}
	if opts.Destination == "" {
		return plan, nil
	}
	if _, statErr := os.Stat(opts.Destination); statErr == nil {
		return nil, planContractErr("compare_plan.out", "output directory must not exist")
	}
	destPath, err := evidence.ResolvePath(opts.Destination)
	if err != nil {
		return nil, err
	}
	planBytes, err := canonicaljson.MarshalCompact(plan)
	if err != nil {
		return nil, err
	}
	if err := writePlanDir(destPath, map[string][]byte{"config-a.json": rawA, "config-b.json": rawB, bundlePath: leftEntry.bundleRaw, "plan.json": planBytes}); err != nil {
		return nil, err
	}
	_, err = ReadFrozenTuningPlan(filepath.Join(destPath, "plan.json"))
	return plan, err
}

// IsTuningComparisonPlanFile reports whether planPath (or <planPath>/plan.json) is tuning-comparison-plan.v1.
func IsTuningComparisonPlanFile(planPath string) bool {
	if strings.TrimSpace(planPath) == "" {
		return false
	}
	file := planPath
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = filepath.Join(file, "plan.json")
	}
	raw, err := os.ReadFile(file)
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	return err == nil && stringVal(asMapOrEmpty(parsed)["definition"]) == TuningComparisonPlanDefinition
}

// ReadFrozenTuningPlan loads, hash-verifies, and validates a frozen tuning-comparison-plan.v1.
func ReadFrozenTuningPlan(planPath string) (*FrozenTuningPlan, error) {
	file := planPath
	if info, err := os.Stat(file); err == nil && info.IsDir() {
		file = evidence.JoinRaw(file, "plan.json")
	}
	resolvedFile, root, plan, err := readVerifiedPlanHeader(file)
	if err != nil {
		return nil, err
	}
	if sv, ok := asInt64(plan["schema_version"]); !ok || sv != SchemaVersion {
		return nil, evidence.NewEvidenceError("invalid_artifact_version")
	}
	if stringVal(plan["definition"]) != TuningComparisonPlanDefinition {
		return nil, planContractErr("plan.definition", "expected "+TuningComparisonPlanDefinition)
	}
	if wantHash, err := PlanHash(plan); err != nil || !isHex64(plan["plan_sha256"]) || plan["plan_sha256"] != wantHash {
		return nil, evidence.NewEvidenceError("plan_content_hash_mismatch")
	}
	schedule, expectedSides, err := NormalizeTuningSchedule(stringVal(plan["schedule"]))
	if err != nil {
		return nil, err
	}
	sidesMap, okSides := asMap(plan["sides"])
	bundleMap, okBundle := asMap(plan["bundle"])
	sideA, okA := asMap(sidesMap["a"])
	sideB, okB := asMap(sidesMap["b"])
	if !okSides || !okBundle || !okA || !okB {
		return nil, planContractErr("plan.sides", "both sides a and b are required")
	}
	readRefJSON := func(pathVal, shaVal any, field string) (map[string]any, string, error) {
		ref := map[string]any{"path": pathVal, "sha256": shaVal}
		if err := evidence.ValidateArtifactReference(ref, field); err != nil {
			return nil, "", err
		}
		_, raw, err := SourceBytes(root, ref)
		if err != nil {
			return nil, "", err
		}
		doc, err := ParseJSONObject(raw, field)
		return doc, stringVal(shaVal), err
	}
	cfgA, shaA, err := readRefJSON(sideA["config_path"], sideA["config_sha256"], "plan.sides.a")
	if err != nil {
		return nil, err
	}
	cfgB, shaB, err := readRefJSON(sideB["config_path"], sideB["config_sha256"], "plan.sides.b")
	if err != nil {
		return nil, err
	}
	if blockers := ValidateTuningConfigPair(cfgA, cfgB); len(blockers) > 0 {
		return nil, planContractErr("plan.tuning", strings.Join(blockers, "; "))
	}
	bndDoc, bndSHA, err := readRefJSON(bundleMap["path"], bundleMap["sha256"], "plan.bundle")
	if err != nil {
		return nil, err
	}
	bndKey, bndPath := stringVal(bundleMap["key"]), stringVal(bundleMap["path"])
	rawSlots, okSlots := toMapSliceStrict(plan["slots"])
	if !okSlots || len(rawSlots) != len(expectedSides) {
		return nil, planContractErr("plan.slots", fmt.Sprintf("schedule %s requires %d slots", schedule, len(expectedSides)))
	}
	slots := make([]TuningComparisonSlot, len(rawSlots))
	for i, rs := range rawSlots {
		blockNum, okBlk := asInt64(rs["block"])
		side, wantSide := stringVal(rs["side"]), expectedSides[i]
		wantCfgPath, wantCfgSHA := stringVal(sideA["config_path"]), shaA
		if wantSide == "b" {
			wantCfgPath, wantCfgSHA = stringVal(sideB["config_path"]), shaB
		}
		if !okBlk || int(blockNum) != i+1 || side != wantSide || stringVal(rs["config_path"]) != wantCfgPath || stringVal(rs["config_sha256"]) != wantCfgSHA || stringVal(rs["bundle_path"]) != bndPath || stringVal(rs["bundle_sha256"]) != bndSHA {
			return nil, planContractErr(fmt.Sprintf("plan.slots[%d]", i), "slot does not match frozen schedule or artifact hashes")
		}
		slots[i] = TuningComparisonSlot{Block: int(blockNum), Side: side, BundleKey: stringVal(rs["bundle_key"]), WorkloadID: stringVal(rs["workload_id"]), ConfigPath: wantCfgPath, ConfigSHA256: wantCfgSHA, BundlePath: bndPath, BundleSHA256: bndSHA}
	}
	return &FrozenTuningPlan{Root: root, PlanPath: resolvedFile, Plan: plan, Schedule: schedule, Slots: slots, ConfigA: cfgA, ConfigB: cfgB, ConfigASHA: shaA, ConfigBSHA: shaB, Bundle: bndDoc, BundleKey: bndKey, BundleSHA256: bndSHA}, nil
}

// ValidateTuningConfigPair validates comparability for a same-engine tuning comparison pair.
func ValidateTuningConfigPair(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"tuning_mode_requires_local_profile"}
	}
	le, re := asMapOrEmpty(leftCfg["engine"]), asMapOrEmpty(rightCfg["engine"])
	lm, rm := asMapOrEmpty(leftCfg["model"]), asMapOrEmpty(rightCfg["model"])
	lc, rc := asMapOrEmpty(leftCfg["conditions"]), asMapOrEmpty(rightCfg["conditions"])
	lg, rg := asMapOrEmpty(leftCfg["generation"]), asMapOrEmpty(rightCfg["generation"])
	lb, rb := asMapOrEmpty(leftCfg["bundle"]), asMapOrEmpty(rightCfg["bundle"])

	blockers := []string{}
	if lf, rf := strings.TrimSpace(stringVal(le["family"])), strings.TrimSpace(stringVal(re["family"])); lf == "" || rf == "" || lf != rf {
		blockers = append(blockers, "tuning_mode_requires_same_engine_family")
	}
	if !sameTuningModelIdentity(lm, rm) {
		blockers = append(blockers, "tuning_mode_requires_same_model")
	}
	diffTrim := func(a, b any) bool {
		sa, sb := strings.TrimSpace(stringVal(a)), strings.TrimSpace(stringVal(b))
		return sa != "" && sb != "" && sa != sb
	}
	for _, check := range []struct {
		fail bool
		code string
	}{
		{diffTrim(lb["version"], rb["version"]), "config.bundle.version:different"},
		{diffTrim(lb["bundle_id"], rb["bundle_id"]), "config.bundle.suite:different"},
		{diffTrim(lb["suite"], rb["suite"]), "config.bundle.suite:different"},
		{strings.ToLower(strings.TrimSpace(stringVal(lg["reasoning_mode"]))) != strings.ToLower(strings.TrimSpace(stringVal(rg["reasoning_mode"]))), "config.generation.reasoning_mode:different"},
		{!evidence.ValuesEqual(lg["temperature"], rg["temperature"]), "config.generation.temperature:different"},
		{!evidence.ValuesEqual(lg["max_tokens"], rg["max_tokens"]), "config.generation.max_tokens:different"},
	} {
		if check.fail {
			blockers = append(blockers, check.code)
		}
	}
	lStop, _ := stringSlice(lg["stop"])
	rStop, _ := stringSlice(rg["stop"])
	if !slices.Equal(lStop, rStop) {
		blockers = append(blockers, "config.generation.stop:different")
	}
	if lt, rt := strings.TrimSpace(stringVal(lm["template_sha256"])), strings.TrimSpace(stringVal(rm["template_sha256"])); (lt != "" || rt != "") && lt != rt {
		blockers = append(blockers, "config.model.template_sha256:different")
	}
	lArgs, _ := stringSlice(le["startup_args"])
	rArgs, _ := stringSlice(re["startup_args"])
	if slices.Equal(normalizedTuningStartupArgs(lArgs), normalizedTuningStartupArgs(rArgs)) && evidence.ValuesEqual(lc["context_size"], rc["context_size"]) {
		blockers = append(blockers, "tuning_did_not_change")
	}
	return blockers
}

func sameTuningModelIdentity(lm, rm map[string]any) bool {
	lp, rp := strings.TrimSpace(stringVal(lm["local_path"])), strings.TrimSpace(stringVal(rm["local_path"]))
	if lp != "" || rp != "" {
		if lp == "" || rp == "" {
			return false
		}
		canon := func(raw string) string {
			c := filepath.Clean(raw)
			if abs, err := filepath.Abs(c); err == nil {
				c = filepath.Clean(abs)
			}
			if res, err := filepath.EvalSymlinks(c); err == nil {
				return filepath.Clean(res)
			}
			return c
		}
		return canon(lp) == canon(rp)
	}
	lr, rr := strings.TrimSpace(stringVal(lm["repo"])), strings.TrimSpace(stringVal(rm["repo"]))
	return lr != "" && rr != "" && !strings.EqualFold(lr, "local") && lr == rr &&
		strings.TrimSpace(stringVal(lm["revision"])) == strings.TrimSpace(stringVal(rm["revision"])) &&
		strings.TrimSpace(stringVal(lm["packing"])) == strings.TrimSpace(stringVal(rm["packing"]))
}

func normalizedTuningStartupArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		if ignoredTuningStartupValueFlags[args[i]] {
			i += 2
			continue
		}
		if flagName, _, hasEq := strings.Cut(args[i], "="); hasEq && ignoredTuningStartupValueFlags[flagName] {
			i++
			continue
		}
		out = append(out, args[i])
		i++
	}
	return out
}

func asMapOrEmpty(v any) map[string]any {
	if m, ok := asMap(v); ok {
		return m
	}
	return map[string]any{}
}
