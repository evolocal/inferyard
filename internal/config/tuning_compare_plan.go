package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	// TuningComparisonPlanDefinition identifies a frozen same-engine ABBA/ABABAB tuning plan.
	TuningComparisonPlanDefinition = "tuning-comparison-plan.v1"
	// TuningScheduleABBA schedules 4 interleaved blocks: a, b, b, a.
	TuningScheduleABBA = "abba"
	// TuningScheduleABAB schedules 6 interleaved blocks: a, b, a, b, a, b.
	TuningScheduleABAB = "abab"
)

var (
	tuningScheduleSides = map[string][]string{
		TuningScheduleABBA: {"a", "b", "b", "a"},
		TuningScheduleABAB: {"a", "b", "a", "b", "a", "b"},
	}
	defaultTuningPlanLimitations = []any{
		"same_engine_interleaved_tuning_plan",
		"operator_service_handoff_required_between_blocks",
	}
)

// TuningComparisonSlot describes one frozen block slot in a tuning-comparison-plan.v1 plan.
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

// TuningComparisonPlanOptions configures previewing or freezing a tuning-comparison-plan.v1 plan.
type TuningComparisonPlanOptions struct {
	LeftConfigs     []string
	RightConfigs    []string
	Bundles         []string
	Schedule        string
	ExperimentID    string
	HasExperimentID bool
	Destination     string
}

// FrozenTuningPlan holds a validated tuning-comparison-plan.v1 document and its frozen configs.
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
		return "", nil, &evidence.ContractError{
			Field:  "compare_plan.schedule",
			Reason: fmt.Sprintf("unsupported tuning schedule %q: expected abba or abab", raw),
		}
	}
	return norm, append([]string(nil), sides...), nil
}

// ValidateTuningConfigPair validates comparability for a same-engine tuning comparison pair.
// Returns an empty slice when valid, or deterministic blocker codes otherwise.
func ValidateTuningConfigPair(leftCfg, rightCfg map[string]any) []string {
	if !IsLocalConfig(leftCfg) || !IsLocalConfig(rightCfg) {
		return []string{"tuning_mode_requires_local_profile"}
	}
	leftEng := asMapOrEmpty(leftCfg["engine"])
	rightEng := asMapOrEmpty(rightCfg["engine"])
	leftModel := asMapOrEmpty(leftCfg["model"])
	rightModel := asMapOrEmpty(rightCfg["model"])
	leftCond := asMapOrEmpty(leftCfg["conditions"])
	rightCond := asMapOrEmpty(rightCfg["conditions"])
	leftGen := asMapOrEmpty(leftCfg["generation"])
	rightGen := asMapOrEmpty(rightCfg["generation"])
	leftBnd := asMapOrEmpty(leftCfg["bundle"])
	rightBnd := asMapOrEmpty(rightCfg["bundle"])

	blockers := []string{}

	lf := strings.TrimSpace(stringVal(leftEng["family"]))
	rf := strings.TrimSpace(stringVal(rightEng["family"]))
	if lf == "" || rf == "" || lf != rf {
		blockers = append(blockers, "tuning_mode_requires_same_engine_family")
	}

	lPath := strings.TrimSpace(stringVal(leftModel["local_path"]))
	rPath := strings.TrimSpace(stringVal(rightModel["local_path"]))
	lRepo := strings.TrimSpace(stringVal(leftModel["repo"]))
	rRepo := strings.TrimSpace(stringVal(rightModel["repo"]))
	samePath := lPath != "" && lPath == rPath
	sameRepo := lRepo != "" && lRepo == rRepo
	if !samePath && !sameRepo {
		blockers = append(blockers, "tuning_mode_requires_same_model")
	}

	if lVer, rVer := strings.TrimSpace(stringVal(leftBnd["version"])), strings.TrimSpace(stringVal(rightBnd["version"])); lVer != "" && rVer != "" && lVer != rVer {
		blockers = append(blockers, "config.bundle.version:different")
	}
	if lSuite, rSuite := strings.TrimSpace(stringVal(leftBnd["bundle_id"])), strings.TrimSpace(stringVal(rightBnd["bundle_id"])); lSuite != "" && rSuite != "" && lSuite != rSuite {
		blockers = append(blockers, "config.bundle.suite:different")
	}
	if lSuite, rSuite := strings.TrimSpace(stringVal(leftBnd["suite"])), strings.TrimSpace(stringVal(rightBnd["suite"])); lSuite != "" && rSuite != "" && lSuite != rSuite {
		blockers = append(blockers, "config.bundle.suite:different")
	}

	lRM := strings.ToLower(strings.TrimSpace(stringVal(leftGen["reasoning_mode"])))
	rRM := strings.ToLower(strings.TrimSpace(stringVal(rightGen["reasoning_mode"])))
	if lRM != rRM {
		blockers = append(blockers, "config.generation.reasoning_mode:different")
	}
	if !evidence.ValuesEqual(leftGen["temperature"], rightGen["temperature"]) {
		blockers = append(blockers, "config.generation.temperature:different")
	}
	if !evidence.ValuesEqual(leftGen["max_tokens"], rightGen["max_tokens"]) {
		blockers = append(blockers, "config.generation.max_tokens:different")
	}
	lStop, _ := stringSlice(leftGen["stop"])
	rStop, _ := stringSlice(rightGen["stop"])
	if !sameStringSlice(lStop, rStop) {
		blockers = append(blockers, "config.generation.stop:different")
	}
	lTpl := strings.TrimSpace(stringVal(leftModel["template_sha256"]))
	rTpl := strings.TrimSpace(stringVal(rightModel["template_sha256"]))
	if (lTpl != "" || rTpl != "") && lTpl != rTpl {
		blockers = append(blockers, "config.model.template_sha256:different")
	}

	lArgs, _ := stringSlice(leftEng["startup_args"])
	rArgs, _ := stringSlice(rightEng["startup_args"])
	sameArgs := sameStringSlice(stripEndpointStartupArgs(lArgs), stripEndpointStartupArgs(rArgs))
	sameCtx := evidence.ValuesEqual(leftCond["context_size"], rightCond["context_size"])
	if sameArgs && sameCtx {
		blockers = append(blockers, "tuning_did_not_change")
	}
	return blockers
}

// FreezeTuningComparisonPlan validates and freezes one same-engine tuning comparison plan
// (tuning-comparison-plan.v1). When opts.Destination is empty it previews without writing files.
func FreezeTuningComparisonPlan(opts TuningComparisonPlanOptions) (map[string]any, error) {
	schedule, sides, err := NormalizeTuningSchedule(opts.Schedule)
	if err != nil {
		return nil, err
	}
	if len(opts.LeftConfigs) != 1 || len(opts.RightConfigs) != 1 {
		return nil, &evidence.ContractError{
			Field:  "compare_plan.config",
			Reason: "tuning comparison requires exactly one --left-config and one --right-config",
		}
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

	if err := validateTuningBundles(opts.Bundles, leftSide, rightSide, leftKey, rightKey, leftEntry, rightEntry); err != nil {
		return nil, err
	}
	if blockers := ValidateTuningConfigPair(leftEntry.loaded.Config, rightEntry.loaded.Config); len(blockers) > 0 {
		return nil, &evidence.ContractError{
			Field:  "compare_plan.tuning",
			Reason: strings.Join(blockers, "; "),
		}
	}

	family := strings.TrimSpace(stringVal(asMapOrEmpty(leftEntry.loaded.Config["engine"])["family"]))
	expID, err := tuningExperimentID(family, schedule, opts.ExperimentID, opts.HasExperimentID)
	if err != nil {
		return nil, err
	}

	bundlePath := fmt.Sprintf("bundle-%s.json", leftKey)
	bundleSHA := evidence.SHA256Bytes(leftEntry.bundleRaw)
	cfgA, rawA, shaA, err := freezeTuningSideConfig(leftEntry.loaded.Config, bundlePath)
	if err != nil {
		return nil, err
	}
	cfgB, rawB, shaB, err := freezeTuningSideConfig(rightEntry.loaded.Config, bundlePath)
	if err != nil {
		return nil, err
	}

	plan, err := buildTuningPlanDoc(expID, family, schedule, sides, leftKey, bundlePath, bundleSHA, leftEntry.bundle, cfgA, shaA, cfgB, shaB)
	if err != nil {
		return nil, err
	}
	if opts.Destination == "" {
		return plan, nil
	}
	if err := writeFrozenTuningPlanDir(opts.Destination, plan, map[string][]byte{
		"config-a.json": rawA,
		"config-b.json": rawB,
		bundlePath:      leftEntry.bundleRaw,
	}); err != nil {
		return nil, err
	}
	return plan, nil
}

func validateTuningBundles(
	specs []string,
	leftSide, rightSide map[string]comparisonSideConfig,
	leftKey, rightKey string,
	leftEntry, rightEntry comparisonSideConfig,
) error {
	if len(specs) > 0 {
		expected, expectedOrder, err := loadComparisonBundles(specs)
		if err != nil {
			return err
		}
		if len(expectedOrder) != 1 {
			return &evidence.ContractError{
				Field:  "compare_plan.bundle",
				Reason: "tuning comparison supports exactly one bundle",
			}
		}
		if err := requireComparisonCoverage(leftSide, rightSide, expected); err != nil {
			return err
		}
		return requireComparisonBundleContent(leftSide, rightSide, expected, expectedOrder)
	}
	if leftKey != rightKey {
		return &evidence.ContractError{
			Field:  "compare_plan.bundle",
			Reason: fmt.Sprintf("left and right configs use different bundles: %s vs %s", leftKey, rightKey),
		}
	}
	if evidence.SHA256Bytes(leftEntry.bundleRaw) != evidence.SHA256Bytes(rightEntry.bundleRaw) {
		return &evidence.ContractError{
			Field:  "compare_plan.bundle",
			Reason: "left and right config bundle content differs",
		}
	}
	return nil
}

func buildTuningPlanDoc(
	expID, family, schedule string,
	sides []string,
	bundleKey, bundlePath, bundleSHA string,
	bundleDoc, cfgA map[string]any,
	shaA string,
	cfgB map[string]any,
	shaB string,
) (map[string]any, error) {
	slotList := make([]any, 0, len(sides))
	for i, side := range sides {
		blockNum := i + 1
		cfgPath, cfgSHA := "config-a.json", shaA
		if side == "b" {
			cfgPath, cfgSHA = "config-b.json", shaB
		}
		slotList = append(slotList, map[string]any{
			"block":         int64(blockNum),
			"side":          side,
			"bundle_key":    bundleKey,
			"workload_id":   ComparisonSlotID(blockNum, side, bundleKey),
			"config_path":   cfgPath,
			"config_sha256": cfgSHA,
			"bundle_path":   bundlePath,
			"bundle_sha256": bundleSHA,
		})
	}
	modelDoc := asMapOrEmpty(cfgA["model"])
	plan := map[string]any{
		"schema_version": int64(SchemaVersion),
		"definition":     TuningComparisonPlanDefinition,
		"plan_sha256":    strings.Repeat("0", 64),
		"experiment_id":  expID,
		"mode":           "tuning",
		"schedule":       schedule,
		"engine_family":  family,
		"model": map[string]any{
			"display_name": stringVal(modelDoc["display_name"]),
			"local_path":   stringVal(modelDoc["local_path"]),
			"repo":         stringVal(modelDoc["repo"]),
		},
		"bundle": map[string]any{
			"key":       bundleKey,
			"bundle_id": stringVal(bundleDoc["bundle_id"]),
			"version":   stringVal(bundleDoc["version"]),
			"path":      bundlePath,
			"sha256":    bundleSHA,
		},
		"sides": map[string]any{
			"a": tuningSideDescriptor("baseline", "config-a.json", shaA, cfgA),
			"b": tuningSideDescriptor("candidate", "config-b.json", shaB, cfgB),
		},
		"slots":       slotList,
		"limitations": deepCopyValue(defaultTuningPlanLimitations),
	}
	digest, err := PlanHash(plan)
	if err != nil {
		return nil, err
	}
	plan["plan_sha256"] = digest
	return plan, nil
}

func writeFrozenTuningPlanDir(destination string, plan map[string]any, artifacts map[string][]byte) error {
	if _, statErr := os.Stat(destination); statErr == nil {
		return &evidence.ContractError{
			Field:  "compare_plan.out",
			Reason: "output directory must not exist",
		}
	}
	destPath, err := evidence.ResolvePath(destination)
	if err != nil {
		return err
	}
	planBytes, err := canonicaljson.MarshalCompact(plan)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(destPath, 0o755); err != nil {
		return err
	}
	for name, content := range artifacts {
		if err := evidence.AtomicBytesWithOverwrite(filepath.Join(destPath, name), content, false); err != nil {
			return err
		}
	}
	if err := evidence.AtomicBytesWithOverwrite(filepath.Join(destPath, "plan.json"), planBytes, false); err != nil {
		return err
	}
	_, err = ReadFrozenTuningPlan(filepath.Join(destPath, "plan.json"))
	return err
}

func freezeTuningSideConfig(orig map[string]any, bundleRel string) (map[string]any, []byte, string, error) {
	cfgCopy := deepCopyMap(orig)
	if cfgBundle, ok := asMap(cfgCopy["bundle"]); ok {
		cfgBundle["path"] = bundleRel
	}
	if cfgExec, ok := asMap(cfgCopy["execution"]); ok {
		cfgExec["require_fresh_process"] = true
	}
	payload, err := canonicaljson.MarshalCompact(cfgCopy)
	if err != nil {
		return nil, nil, "", err
	}
	return cfgCopy, payload, evidence.SHA256Bytes(payload), nil
}

func tuningSideDescriptor(role, cfgPath, cfgSHA string, cfg map[string]any) map[string]any {
	eng := asMapOrEmpty(cfg["engine"])
	cond := asMapOrEmpty(cfg["conditions"])
	args, _ := stringSlice(eng["startup_args"])
	var ctxVal any
	if n, ok := asInt64(cond["context_size"]); ok {
		ctxVal = n
	}
	return map[string]any{
		"role":          role,
		"config_path":   cfgPath,
		"config_sha256": cfgSHA,
		"context_size":  ctxVal,
		"startup_args":  stringSliceToAny(args),
	}
}

func tuningExperimentID(family, schedule, override string, hasOverride bool) (string, error) {
	if hasOverride || override != "" {
		if !identifierRe.MatchString(override) {
			return "", &evidence.ContractError{
				Field:  "compare_plan.experiment_id",
				Reason: "invalid experiment id",
			}
		}
		return override, nil
	}
	cleaned := strings.Trim(experimentIDSanitizeRe.ReplaceAllString(family, "-"), "-")
	if cleaned == "" {
		cleaned = "engine"
	}
	id := "tuning-compare-" + cleaned + "-" + schedule
	if len(id) > 128 {
		id = id[:128]
	}
	return id, nil
}

func stripEndpointStartupArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		a := args[i]
		if a == "--host" || a == "--port" || a == "-p" {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--host=") || strings.HasPrefix(a, "--port=") || strings.HasPrefix(a, "-p=") {
			i++
			continue
		}
		out = append(out, a)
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
