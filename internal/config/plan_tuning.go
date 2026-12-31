package config

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
)

const (
	TuningComparisonPlanDefinition     = "tuning-comparison-plan.v1"
	TuningScheduleABBA                 = "abba"
	DefaultTuningWashoutMinSeconds     = 0.0
	DefaultTuningWashoutMaxTempDeltaC  = 3.0
	DefaultTuningWashoutMaxFreqDropPct = 5.0
)

var (
	tuningScheduleSides            = map[string][]string{TuningScheduleABBA: {"a", "b", "b", "a"}}
	defaultTuningPlanLimitations   = []any{"same_engine_interleaved_tuning_plan", "operator_service_handoff_required_between_blocks"}
	ignoredTuningStartupValueFlags = wordSet("--host -H --port -p -m --model --model-dir --model-path --hf-repo --served-model-name")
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

type TuningWashoutPolicy struct {
	MinSeconds     float64 `json:"min_seconds"`
	MaxTempDeltaC  float64 `json:"max_temp_delta_c"`
	MaxFreqDropPct float64 `json:"max_freq_drop_pct"`
}

func DefaultTuningWashoutPolicy() TuningWashoutPolicy {
	return TuningWashoutPolicy{
		MinSeconds:     DefaultTuningWashoutMinSeconds,
		MaxTempDeltaC:  DefaultTuningWashoutMaxTempDeltaC,
		MaxFreqDropPct: DefaultTuningWashoutMaxFreqDropPct,
	}
}

type TuningComparisonPlanOptions struct {
	LeftConfigs           []string
	RightConfigs          []string
	Bundles               []string
	Schedule              string
	ExperimentID          string
	HasExperimentID       bool
	Destination           string
	WashoutMinSeconds     *float64
	WashoutMaxTempDeltaC  *float64
	WashoutMaxFreqDropPct *float64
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
	Washout      TuningWashoutPolicy
}

func resolveTuningWashoutPolicy(opts TuningComparisonPlanOptions) (TuningWashoutPolicy, error) {
	pol := DefaultTuningWashoutPolicy()
	if opts.WashoutMinSeconds != nil {
		v := *opts.WashoutMinSeconds
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return TuningWashoutPolicy{}, planContractErr("compare_plan.washout.min_seconds", "must be a non-negative finite number")
		}
		pol.MinSeconds = v
	}
	if opts.WashoutMaxTempDeltaC != nil {
		v := *opts.WashoutMaxTempDeltaC
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return TuningWashoutPolicy{}, planContractErr("compare_plan.washout.max_temp_delta_c", "must be a positive finite number")
		}
		pol.MaxTempDeltaC = v
	}
	if opts.WashoutMaxFreqDropPct != nil {
		v := *opts.WashoutMaxFreqDropPct
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v >= 100 {
			return TuningWashoutPolicy{}, planContractErr("compare_plan.washout.max_freq_drop_pct", "must be a finite percentage in (0, 100)")
		}
		pol.MaxFreqDropPct = v
	}
	return pol, nil
}

func parseFrozenTuningWashout(raw any) (TuningWashoutPolicy, error) {
	pol := DefaultTuningWashoutPolicy()
	if raw == nil {
		return pol, nil
	}
	m, ok := asMap(raw)
	if !ok {
		return TuningWashoutPolicy{}, planContractErr("plan.washout", "washout policy must be an object")
	}
	if v, exists := m["min_seconds"]; exists && v != nil {
		f, okF := asFloat64(v)
		if !okF || f < 0 {
			return TuningWashoutPolicy{}, planContractErr("plan.washout.min_seconds", "must be a non-negative finite number")
		}
		pol.MinSeconds = f
	}
	if v, exists := m["max_temp_delta_c"]; exists && v != nil {
		f, okF := asFloat64(v)
		if !okF || f <= 0 {
			return TuningWashoutPolicy{}, planContractErr("plan.washout.max_temp_delta_c", "must be a positive finite number")
		}
		pol.MaxTempDeltaC = f
	}
	if v, exists := m["max_freq_drop_pct"]; exists && v != nil {
		f, okF := asFloat64(v)
		if !okF || f <= 0 || f >= 100 {
			return TuningWashoutPolicy{}, planContractErr("plan.washout.max_freq_drop_pct", "must be a finite percentage in (0, 100)")
		}
		pol.MaxFreqDropPct = f
	}
	return pol, nil
}

func NormalizeTuningSchedule(raw string) (string, []string, error) {
	norm := cmp.Or(strings.ToLower(strings.TrimSpace(raw)), TuningScheduleABBA)
	if sides, ok := tuningScheduleSides[norm]; ok {
		return norm, slices.Clone(sides), nil
	}
	return "", nil, planContractErr("compare_plan.schedule", fmt.Sprintf("unsupported tuning schedule %q: expected abba", raw))
}

func FreezeTuningComparisonPlan(opts TuningComparisonPlanOptions) (map[string]any, error) {
	schedule, sides, err := NormalizeTuningSchedule(opts.Schedule)
	if err != nil {
		return nil, err
	}
	washout, err := resolveTuningWashoutPolicy(opts)
	if err != nil {
		return nil, err
	}
	if len(opts.LeftConfigs) != 1 || len(opts.RightConfigs) != 1 {
		return nil, planContractErr("compare_plan.config", "tuning comparison requires exactly one --left-config and one --right-config")
	}
	leftSide, leftOrder, e1 := loadComparisonSideConfigs(opts.LeftConfigs)
	rightSide, rightOrder, e2 := loadComparisonSideConfigs(opts.RightConfigs)
	if err := firstErr(e1, e2); err != nil {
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
		if err := firstErr(requireComparisonCoverage(leftSide, rightSide, expected), requireComparisonBundleContent(leftSide, rightSide, expected, expectedOrder)); err != nil {
			return nil, err
		}
	} else if err := runChecks([]contractCheck{
		{leftKey == rightKey, "compare_plan.bundle", fmt.Sprintf("left and right configs use different bundles: %s vs %s", leftKey, rightKey)},
		{evidence.SHA256Bytes(leftEntry.bundleRaw) == evidence.SHA256Bytes(rightEntry.bundleRaw), "compare_plan.bundle", "left and right config bundle content differs"},
	}); err != nil {
		return nil, err
	}
	if blockers := ValidateTuningConfigPair(leftEntry.loaded.Config, rightEntry.loaded.Config); len(blockers) > 0 {
		return nil, planContractErr("compare_plan.tuning", strings.Join(blockers, "; "))
	}
	family := strTrim(mapAt(leftEntry.loaded.Config, "engine"), "family")
	expID, err := deriveExperimentID(opts.ExperimentID, opts.HasExperimentID, "tuning-compare-"+sanitizeExpIDPart(family)+"-"+schedule)
	if err != nil {
		return nil, err
	}
	bundlePath, bundleSHA := "bundle-"+leftKey+".json", evidence.SHA256Bytes(leftEntry.bundleRaw)
	cfgA, rawA, shaA, e1 := freezeSideConfig(leftEntry.loaded.Config, bundlePath)
	cfgB, rawB, shaB, e2 := freezeSideConfig(rightEntry.loaded.Config, bundlePath)
	if err := firstErr(e1, e2); err != nil {
		return nil, err
	}
	sideRef := map[string][2]string{"a": {"config-a.json", shaA}, "b": {"config-b.json", shaB}}
	slotList := make([]any, len(sides))
	for i, side := range sides {
		sr := sideRef[side]
		slotList[i] = map[string]any{
			"block": int64(i + 1), "side": side, "bundle_key": leftKey, "workload_id": ComparisonSlotID(i+1, side, leftKey),
			"config_path": sr[0], "config_sha256": sr[1], "bundle_path": bundlePath, "bundle_sha256": bundleSHA,
		}
	}
	sideDesc := func(role, cfgPath, cfgSHA string, cfg map[string]any) map[string]any {
		args, _ := stringSlice(mapAt(cfg, "engine")["startup_args"])
		var ctxVal any
		if n, ok := asInt64(mapAt(cfg, "conditions")["context_size"]); ok {
			ctxVal = n
		}
		return map[string]any{"role": role, "config_path": cfgPath, "config_sha256": cfgSHA, "context_size": ctxVal, "startup_args": stringSliceToAny(args)}
	}
	modelDoc := mapAt(cfgA, "model")
	plan := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": TuningComparisonPlanDefinition,
		"plan_sha256": strings.Repeat("0", 64), "experiment_id": expID, "mode": "tuning", "schedule": schedule, "engine_family": family,
		"model":  map[string]any{"display_name": strAt(modelDoc, "display_name"), "local_path": strAt(modelDoc, "local_path"), "repo": strAt(modelDoc, "repo")},
		"bundle": map[string]any{"key": leftKey, "bundle_id": strAt(leftEntry.bundle, "bundle_id"), "version": strAt(leftEntry.bundle, "version"), "path": bundlePath, "sha256": bundleSHA},
		"sides": map[string]any{"a": sideDesc("baseline", "config-a.json", shaA, cfgA), "b": sideDesc("candidate", "config-b.json", shaB, cfgB)},
		"slots": slotList,
		"washout": map[string]any{
			"min_seconds":       washout.MinSeconds,
			"max_temp_delta_c":  washout.MaxTempDeltaC,
			"max_freq_drop_pct": washout.MaxFreqDropPct,
		},
		"limitations": deepCopyValue(defaultTuningPlanLimitations),
	}
	if plan["plan_sha256"], err = PlanHash(plan); err != nil {
		return nil, err
	}
	destPath, err := resolveNewPlanDest(opts.Destination, "compare_plan.out")
	if err != nil || destPath == "" {
		return plan, err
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

func resolveTuningPlanFile(planPath string) string {
	if fileio.IsDir(planPath) {
		return evidence.JoinRaw(planPath, "plan.json")
	}
	return planPath
}

func IsTuningComparisonPlanFile(planPath string) bool {
	if strings.TrimSpace(planPath) == "" {
		return false
	}
	raw, err := os.ReadFile(resolveTuningPlanFile(planPath))
	if err != nil {
		return false
	}
	doc, err := ParseJSONObject(raw, "")
	return err == nil && strAt(doc, "definition") == TuningComparisonPlanDefinition
}

func ReadFrozenTuningPlan(planPath string) (*FrozenTuningPlan, error) {
	resolvedFile, root, plan, err := readVerifiedPlanHeader(resolveTuningPlanFile(planPath))
	if err != nil {
		return nil, err
	}
	if sv, ok := asInt64(plan["schema_version"]); !ok || sv != SchemaVersion {
		return nil, evidence.NewEvidenceError("invalid_artifact_version")
	}
	if strAt(plan, "definition") != TuningComparisonPlanDefinition {
		return nil, planContractErr("plan.definition", "expected "+TuningComparisonPlanDefinition)
	}
	if err := verifyPlanHash(plan); err != nil {
		return nil, err
	}
	schedule, expectedSides, err := NormalizeTuningSchedule(strAt(plan, "schedule"))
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
	cfgA, shaA, e1 := readRefJSON(sideA["config_path"], sideA["config_sha256"], "plan.sides.a")
	cfgB, shaB, e2 := readRefJSON(sideB["config_path"], sideB["config_sha256"], "plan.sides.b")
	if err := firstErr(e1, e2); err != nil {
		return nil, err
	}
	if blockers := ValidateTuningConfigPair(cfgA, cfgB); len(blockers) > 0 {
		return nil, planContractErr("plan.tuning", strings.Join(blockers, "; "))
	}
	bndDoc, bndSHA, err := readRefJSON(bundleMap["path"], bundleMap["sha256"], "plan.bundle")
	if err != nil {
		return nil, err
	}
	bndKey, bndPath := strAt(bundleMap, "key"), strAt(bundleMap, "path")
	rawSlots, okSlots := toMapSliceStrict(plan["slots"])
	if !okSlots || len(rawSlots) != len(expectedSides) {
		return nil, planContractErr("plan.slots", fmt.Sprintf("schedule %s requires %d slots", schedule, len(expectedSides)))
	}
	sideRef := map[string][2]string{"a": {strAt(sideA, "config_path"), shaA}, "b": {strAt(sideB, "config_path"), shaB}}
	slots := make([]TuningComparisonSlot, len(rawSlots))
	for i, rs := range rawSlots {
		blockNum, okBlk := asInt64(rs["block"])
		side, wantSide := strAt(rs, "side"), expectedSides[i]
		want := sideRef[wantSide]
		if !okBlk || int(blockNum) != i+1 || side != wantSide || strAt(rs, "config_path") != want[0] || strAt(rs, "config_sha256") != want[1] || strAt(rs, "bundle_path") != bndPath || strAt(rs, "bundle_sha256") != bndSHA {
			return nil, planContractErr(fmt.Sprintf("plan.slots[%d]", i), "slot does not match frozen schedule or artifact hashes")
		}
		slots[i] = TuningComparisonSlot{int(blockNum), side, strAt(rs, "bundle_key"), strAt(rs, "workload_id"), want[0], want[1], bndPath, bndSHA}
	}
	washout, err := parseFrozenTuningWashout(plan["washout"])
	if err != nil {
		return nil, err
	}
	return &FrozenTuningPlan{
		Root: root, PlanPath: resolvedFile, Plan: plan, Schedule: schedule, Slots: slots,
		ConfigA: cfgA, ConfigB: cfgB, ConfigASHA: shaA, ConfigBSHA: shaB,
		Bundle: bndDoc, BundleKey: bndKey, BundleSHA256: bndSHA, Washout: washout,
	}, nil
}

func ValidateTuningConfigPair(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"tuning_mode_requires_local_profile"}
	}
	le, re := mapAt(leftCfg, "engine"), mapAt(rightCfg, "engine")
	lm, rm := mapAt(leftCfg, "model"), mapAt(rightCfg, "model")
	lc, rc := mapAt(leftCfg, "conditions"), mapAt(rightCfg, "conditions")
	lg, rg := mapAt(leftCfg, "generation"), mapAt(rightCfg, "generation")
	lb, rb := mapAt(leftCfg, "bundle"), mapAt(rightCfg, "bundle")
	diffTrim := func(a, b map[string]any, k string) bool {
		sa, sb := strTrim(a, k), strTrim(b, k)
		return sa != "" && sb != "" && sa != sb
	}
	lf, rf, lt, rt := strTrim(le, "family"), strTrim(re, "family"), strTrim(lm, "template_sha256"), strTrim(rm, "template_sha256")
	lStop, _ := stringSlice(lg["stop"])
	rStop, _ := stringSlice(rg["stop"])
	lArgs, _ := stringSlice(le["startup_args"])
	rArgs, _ := stringSlice(re["startup_args"])
	blockers := []string{}
	for _, c := range []struct {
		fail bool
		code string
	}{
		{lf == "" || rf == "" || lf != rf, "tuning_mode_requires_same_engine_family"},
		{!sameTuningModelIdentity(lm, rm), "tuning_mode_requires_same_model"},
		{diffTrim(lb, rb, "version"), "config.bundle.version:different"},
		{diffTrim(lb, rb, "bundle_id"), "config.bundle.suite:different"},
		{diffTrim(lb, rb, "suite"), "config.bundle.suite:different"},
		{!strings.EqualFold(strTrim(lg, "reasoning_mode"), strTrim(rg, "reasoning_mode")), "config.generation.reasoning_mode:different"},
		{!evidence.ValuesEqual(lg["temperature"], rg["temperature"]), "config.generation.temperature:different"},
		{!evidence.ValuesEqual(lg["max_tokens"], rg["max_tokens"]), "config.generation.max_tokens:different"},
		{!slices.Equal(lStop, rStop), "config.generation.stop:different"},
		{(lt != "" || rt != "") && lt != rt, "config.model.template_sha256:different"},
		{slices.Equal(normalizedTuningStartupArgs(lArgs), normalizedTuningStartupArgs(rArgs)) && evidence.ValuesEqual(lc["context_size"], rc["context_size"]), "tuning_did_not_change"},
	} {
		if c.fail {
			blockers = append(blockers, c.code)
		}
	}
	return blockers
}

func sameTuningModelIdentity(lm, rm map[string]any) bool {
	if lp, rp := strTrim(lm, "local_path"), strTrim(rm, "local_path"); lp != "" || rp != "" {
		canon := func(raw string) string {
			c := filepath.Clean(raw)
			if abs, err := filepath.Abs(c); err == nil {
				c = filepath.Clean(abs)
			}
			if res, ok := safeResolveStrict(c); ok {
				return res
			}
			return c
		}
		return lp != "" && rp != "" && canon(lp) == canon(rp)
	}
	lr, rr := strTrim(lm, "repo"), strTrim(rm, "repo")
	return lr != "" && rr != "" && !strings.EqualFold(lr, "local") && lr == rr && strTrim(lm, "revision") == strTrim(rm, "revision") && strTrim(lm, "packing") == strTrim(rm, "packing")
}

func normalizedTuningStartupArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if ignoredTuningStartupValueFlags[args[i]] {
			i++
		} else if flagName, _, hasEq := strings.Cut(args[i], "="); !hasEq || !ignoredTuningStartupValueFlags[flagName] {
			out = append(out, args[i])
		}
	}
	return out
}
