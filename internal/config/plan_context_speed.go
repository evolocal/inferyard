package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	ContextSpeedProfile       = bundles.ContextSpeedProfile
	ContextSpeedBundleID      = bundles.ContextSpeedBundleID
	ContextSpeedBundleVersion = bundles.ContextSpeedBundleVersion
	ContextSpeedContentSHA256 = bundles.ContextSpeedContentSHA256
)

type ContextSpeedPlanOptions struct {
	ConfigPath   string
	OutDir       string
	Loaded       *LoadedConfig
	ExperimentID string
}

var (
	cudaDeviceRe              = regexp.MustCompile(`^CUDA(0|[1-9][0-9]*)$`)
	contextSpeedValuedOptions = map[string]bool{
		"-m": true, "--model": true, "-ngl": true, "--gpu-layers": true, "--n-gpu-layers": true,
		"-t": true, "--threads": true, "-tb": true, "--threads-batch": true,
		"-c": true, "--ctx-size": true, "-np": true, "--parallel": true,
		"--host": true, "--port": true, "--reasoning": true, "--device": true,
		"--log-verbosity": true, "--chat-template-kwargs": true,
		"--cache-ram": true, "-cram": true, "-b": true, "--batch-size": true,
		"-ub": true, "--ubatch-size": true, "-fa": true, "--flash-attn": true,
		"-ctk": true, "--cache-type-k": true, "-ctv": true, "--cache-type-v": true, "--ple": true,
	}
	contextSpeedFlagOptions = map[string]bool{
		"--no-webui": true, "--jinja": true, "--no-cache-prompt": true, "--no-cache-idle-slots": true,
		"--slots": true, "--no-mmap": true, "--mlock": true, "--no-warmup": true, "--no-context-shift": true, "--metrics": true,
	}
)

func ContextSpeedCases() map[int]string { return bundles.ContextSpeedCases() }

func ContextSpeedGeneration() map[string]any {
	return map[string]any{
		"temperature": int64(0), "top_p": int64(1), "top_k": int64(1), "min_p": int64(0),
		"presence_penalty": int64(0), "repeat_penalty": int64(1), "seed": int64(0),
		"seed_support": "supported", "reasoning_mode": "off", "max_tokens": int64(256), "stop": []any{},
	}
}

func profileErr(reason string) error {
	return &evidence.ContractError{Field: "context_speed.profile", Reason: reason}
}

func isContextSpeedCaseID(caseID string) bool {
	for _, v := range ContextSpeedCases() {
		if v == caseID {
			return true
		}
	}
	return false
}

func contextSpeedCaseFor(v any) (string, bool) {
	iv, ok := asInt64(v)
	if !isStrictInt(v) || !ok || iv < 0 || iv > 1<<30 {
		return "", false
	}
	cid, supported := ContextSpeedCases()[int(iv)]
	return cid, supported
}

// ValidateExperimentProfile validates experiment-level context-speed.v1 profile rules.
func ValidateExperimentProfile(experiment map[string]any) error {
	profRaw, exists := experiment["profile"]
	if !exists || profRaw == nil {
		return nil
	}
	if profRaw != ContextSpeedProfile {
		return profileErr("unknown_profile")
	}
	workloads, _ := asSlice(experiment["workloads"])
	if len(workloads) != 1 {
		return profileErr("single_workload_required")
	}
	ex := asMapOrEmpty(experiment["execution"])
	if ex["order"] != "fixed" || ex["seed"] != nil {
		return profileErr("fixed_order_required")
	}
	conc, _ := asInt64(ex["concurrency"])
	retries, _ := asInt64(ex["automatic_retries"])
	if conc != 1 || retries != 0 {
		return profileErr("serial_without_retry_required")
	}
	return ValidateWorkloadProfile(asMapOrEmpty(workloads[0]))
}

// ValidateWorkloadProfile validates workload-level context-speed.v1 profile rules.
func ValidateWorkloadProfile(workload map[string]any) error {
	proto := asMapOrEmpty(workload["protocol"])
	repeats, _ := asInt64(workload["repeats"])
	if workload["purpose"] != "performance" || repeats != 5 {
		return profileErr("five_performance_repeats_required")
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	if proto["kind"] != "fixed" || len(caseIDs) != 1 || !isContextSpeedCaseID(caseIDs[0]) {
		return profileErr("fixed_context_case_required")
	}
	inTol, _ := asInt64(workload["input_tolerance_tokens"])
	if workload["input_target_tokens"] != nil || inTol != 0 {
		return profileErr("actual_input_required")
	}
	if outBudget, _ := asInt64(workload["output_budget_tokens"]); workload["output_mode"] != FixedOutputMode || outBudget != 256 {
		return profileErr("fixed_output_required")
	}
	if _, hasCP := workload["cache_protocol"]; hasCP {
		return profileErr("profile_protocol_conflict")
	}
	if _, hasRCO := workload["repeat_case_orders"]; hasRCO {
		return profileErr("profile_protocol_conflict")
	}
	return nil
}

// ClassifyWorkloadInputs classifies a workload as "" or ContextSpeedProfile.
func ClassifyWorkloadInputs(workload, cfg, bundle map[string]any, expProfile string) (string, error) {
	caseIDs, _ := stringSlice(asMapOrEmpty(workload["protocol"])["case_ids"])
	special := bundle["bundle_id"] == ContextSpeedBundleID
	if !special {
		rawCases, _ := asSlice(bundle["cases"])
		for _, rc := range rawCases {
			if isContextSpeedCaseID(stringVal(asMapOrEmpty(rc)["case_id"])) {
				special = true
				break
			}
		}
	}
	for _, cid := range caseIDs {
		if isContextSpeedCaseID(cid) {
			special = true
			break
		}
	}
	if expProfile != "" && expProfile != ContextSpeedProfile {
		return "", profileErr("unknown_profile")
	}
	if expProfile == "" {
		if special {
			return "", profileErr("profile_missing")
		}
		return "", nil
	}
	if err := ValidateWorkloadProfile(workload); err != nil {
		return "", err
	}
	if bundle["bundle_id"] != ContextSpeedBundleID || bundle["version"] != ContextSpeedBundleVersion ||
		asMapOrEmpty(cfg["bundle"])["version"] != ContextSpeedBundleVersion || bundle["task_protocol"] != "performance" {
		return "", profileErr("bundle_identity_mismatch")
	}
	if contentHash, err := bundles.ContentHash(bundle); err != nil || contentHash != ContextSpeedContentSHA256 {
		return "", profileErr("bundle_content_mismatch")
	}
	cond := asMapOrEmpty(cfg["conditions"])
	expectedCase, supported := contextSpeedCaseFor(cond["context_size"])
	if !supported {
		return "", profileErr("context_unsupported")
	}
	if len(caseIDs) != 1 || caseIDs[0] != expectedCase {
		return "", profileErr("case_context_mismatch")
	}
	if asMapOrEmpty(cfg["engine"])["adapter"] != "prism_llama_server_v1" {
		return "", profileErr("engine_unsupported")
	}
	gen := asMapOrEmpty(cfg["generation"])
	for k, want := range ContextSpeedGeneration() {
		if got, ok := gen[k]; !ok || !evidence.ValuesEqual(got, want) {
			return "", profileErr("generation_recipe_mismatch")
		}
	}
	ex := asMapOrEmpty(cfg["execution"])
	exRep, _ := asInt64(ex["repeats"])
	exConc, _ := asInt64(ex["concurrency"])
	warmup, _ := asInt64(ex["warmup_count"])
	fresh, _ := ex["require_fresh_process"].(bool)
	if exRep != 1 || exConc != 1 || (warmup != 0 && warmup != 1) || ex["order"] != "fixed" || fresh {
		return "", profileErr("execution_recipe_mismatch")
	}
	if slots, _ := asInt64(cond["slots"]); slots != 1 || cond["cache_policy"] != "disabled" {
		return "", profileErr("cold_serial_required")
	}
	if err := validateContextSpeedStartup(cfg); err != nil {
		return "", err
	}
	return ContextSpeedProfile, validateFixedOutput(workload, cfg, bundle)
}

// ClassifyVerifiedInputs verifies all workloads in plan agree on profile classification.
func ClassifyVerifiedInputs(plan, cfg, bundle map[string]any) (string, error) {
	exp := asMapOrEmpty(plan["experiment"])
	if err := ValidateExperimentProfile(exp); err != nil {
		return "", err
	}
	expProfile := stringVal(exp["profile"])
	workloads, _ := asSlice(exp["workloads"])
	results, result := map[string]bool{}, ""
	for _, rw := range workloads {
		cls, err := ClassifyWorkloadInputs(asMapOrEmpty(rw), cfg, bundle, expProfile)
		if err != nil {
			return "", err
		}
		results[cls], result = true, cls
	}
	if len(results) != 1 {
		return "", profileErr("mixed_profile_sources")
	}
	return result, nil
}

func validateContextSpeedStartup(cfg map[string]any) error {
	eng, cond := asMapOrEmpty(cfg["engine"]), asMapOrEmpty(cfg["conditions"])
	args, _ := stringSlice(eng["startup_args"])
	if !evidence.DisabledStartup(args) {
		return profileErr("cold_cache_startup_required")
	}
	type match struct{ opt, val string; hasVal bool }
	byOpt := map[string][]match{}
	occupied, seen := map[int]bool{}, map[string]bool{}
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		if !contextSpeedValuedOptions[opt] {
			continue
		}
		m := match{opt: opt}
		if hasEq {
			m.val, m.hasVal = inline, true
		} else if i+1 < len(args) {
			m.val, m.hasVal = args[i+1], true
		}
		byOpt[opt] = append(byOpt[opt], m)
	}
	group := func(opts ...string) []match {
		var out []match
		for _, o := range opts {
			out = append(out, byOpt[o]...)
		}
		return out
	}
	modelMatches := group("-m", "--model")
	if len(modelMatches) != 1 || !modelMatches[0].hasVal || modelMatches[0].val == "" || strings.HasPrefix(modelMatches[0].val, "-") {
		return profileErr("startup_model_ambiguous")
	}
	modelPath := modelMatches[0].val
	ctxVal, _ := asInt64(cond["context_size"])
	for _, req := range []struct {
		opts []string
		want string
	}{
		{[]string{"-c", "--ctx-size"}, strconv.FormatInt(ctxVal, 10)},
		{[]string{"-np", "--parallel"}, "1"},
		{[]string{"--reasoning"}, "off"},
	} {
		if m := group(req.opts...); len(m) != 1 || !m[0].hasVal || m[0].val != req.want {
			return profileErr("startup_recipe_mismatch")
		}
	}
	for i, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		if !contextSpeedValuedOptions[opt] {
			continue
		}
		val, hasVal := inline, hasEq
		if !hasEq && i+1 < len(args) {
			val, hasVal = args[i+1], true
		}
		if !hasVal || strings.HasPrefix(val, "--") {
			return profileErr("startup_value_missing")
		}
		if occupied[i] || seen[opt] {
			return profileErr("startup_option_ambiguous")
		}
		if (opt == "--device" || opt == "--log-verbosity") && val == "" {
			return profileErr("startup_value_missing")
		}
		seen[opt], occupied[i] = true, true
		if !hasEq {
			occupied[i+1] = true
		}
	}
	for i, arg := range args {
		if occupied[i] {
			continue
		}
		if !contextSpeedFlagOptions[arg] {
			return profileErr("startup_option_unsupported")
		}
		if seen[arg] {
			return profileErr("startup_option_ambiguous")
		}
		seen[arg] = true
	}
	for _, m := range byOpt["--device"] {
		if eng["backend"] != "cuda" || !cudaDeviceRe.MatchString(m.val) {
			return profileErr("startup_recipe_mismatch")
		}
	}
	for _, m := range byOpt["--log-verbosity"] {
		if m.val != "4" {
			return profileErr("startup_recipe_mismatch")
		}
	}
	pleMatches := byOpt["--ple"]
	if len(pleMatches) == 0 {
		return nil
	}
	var allowed []string
	_, statErr := os.Stat(modelPath)
	if statErr == nil {
		allowed = ResolveModelCompanions(modelPath).PLEPaths
	}
	for _, m := range pleMatches {
		val := strings.TrimSpace(m.val)
		if val == "" || strings.HasPrefix(val, "-") || !strings.HasSuffix(strings.ToLower(val), ".gguf") {
			return profileErr("startup_recipe_mismatch")
		}
		if statErr != nil {
			continue
		}
		resolved, ok := resolveCompanionFilePath(val)
		if !ok {
			return profileErr("startup_recipe_mismatch")
		}
		matched := false
		for _, want := range allowed {
			if resolved == want || filepath.Clean(val) == filepath.Clean(want) {
				matched = true
				break
			}
		}
		if !matched {
			return profileErr("startup_recipe_mismatch")
		}
	}
	return nil
}

// ContextSpeedExperiment builds and validates the 5-repeat strict_fixed_length experiment.
func ContextSpeedExperiment(cfg, bundle map[string]any, experimentID string) (map[string]any, error) {
	if ctxRaw, hasCtx := asMapOrEmpty(cfg["conditions"])["context_size"]; hasCtx && isStrictInt(ctxRaw) {
		if _, supported := contextSpeedCaseFor(ctxRaw); !supported {
			return nil, profileErr("context_unsupported")
		}
	}
	singlePlan, err := CompileSinglePlan(cfg, bundle, experimentID)
	if err != nil {
		return nil, err
	}
	caseID, supported := contextSpeedCaseFor(asMapOrEmpty(cfg["conditions"])["context_size"])
	if !supported {
		return nil, profileErr("context_unsupported")
	}
	experiment := deepCopyMap(singlePlan["experiment"].(map[string]any))
	experiment["profile"], experiment["name"] = ContextSpeedProfile, "Context speed measurement"
	workload := experiment["workloads"].([]any)[0].(map[string]any)
	workload["workload_id"], workload["repeats"], workload["output_mode"] = "context-speed", int64(5), FixedOutputMode
	workload["protocol"] = map[string]any{"kind": "fixed", "case_ids": []any{caseID}}

	ex, tel := asMapOrEmpty(cfg["execution"]), asMapOrEmpty(cfg["telemetry"])
	timeout, okT := toPyNum(ex["timeout_seconds"])
	idleWait, okI := toPyNum(ex["idle_wait_seconds"])
	baseline, okB := toPyNum(tel["baseline_seconds"])
	if !okT {
		return nil, planContractErr("config.execution.timeout_seconds", "invalid type or non-finite number")
	}
	if !okI {
		return nil, planContractErr("config.execution.idle_wait_seconds", "invalid type or non-finite number")
	}
	if !okB {
		return nil, planContractErr("config.telemetry.baseline_seconds", "invalid type or non-finite number")
	}
	overhead := addPyNum(addPyNum(mulPyNum(pyNum{i: 3, f: 3}, timeout), mulPyNum(pyNum{i: 5, f: 5}, idleWait)), baseline)
	maxWall := mulPyNum(pyNum{i: 5, f: 5}, addPyNum(timeout, overhead))
	workload["overhead_budget_seconds"] = overhead.toAny()
	budget := experiment["budget"].(map[string]any)
	budget["max_requests"], budget["max_wall_seconds"] = int64(5), maxWall.toAny()
	if _, err := ClassifyWorkloadInputs(workload, cfg, bundle, ContextSpeedProfile); err != nil {
		return nil, err
	}
	return experiment, nil
}

func PrepareContextSpeedPlan(opts ContextSpeedPlanOptions) (map[string]any, error) {
	return freezeContextSpeedPlan(opts, "")
}

func WriteContextSpeedPlan(opts ContextSpeedPlanOptions) (map[string]any, error) {
	if opts.OutDir == "" {
		return nil, planContractErr("out", "output directory required")
	}
	return freezeContextSpeedPlan(opts, opts.OutDir)
}

func freezeContextSpeedPlan(opts ContextSpeedPlanOptions, destination string) (map[string]any, error) {
	loaded := opts.Loaded
	if loaded == nil {
		if opts.ConfigPath == "" {
			return nil, planContractErr("config", "config path required")
		}
		var err error
		if loaded, err = LoadConfigWithBundle(opts.ConfigPath); err != nil {
			return nil, err
		}
	}
	if err := RequireBundleReview(loaded.Bundle); err != nil {
		return nil, err
	}
	cfg := deepCopyMap(loaded.Config)
	experiment, err := ContextSpeedExperiment(cfg, loaded.Bundle, opts.ExperimentID)
	if err != nil {
		return nil, err
	}
	cfg["bundle"].(map[string]any)["path"] = "bundle.json"
	cfgRaw, err := canonicaljson.MarshalCompact(cfg)
	if err != nil {
		return nil, err
	}
	bundleRaw, err := canonicaljson.MarshalCompact(loaded.Bundle)
	if err != nil {
		return nil, err
	}
	workload := experiment["workloads"].([]any)[0].(map[string]any)
	workload["config"] = map[string]any{"path": "config.json", "sha256": evidence.SHA256Bytes(cfgRaw)}
	workload["bundle"] = map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bundleRaw)}
	origin := ""
	if loaded.Source != "" {
		if origin, err = resolvePath(filepath.Dir(loaded.Source)); err != nil {
			return nil, err
		}
	}
	return stageExperimentAndWrite("inferyard-context-speed-*", "preset.json", map[string][]byte{"config.json": cfgRaw, "bundle.json": bundleRaw}, experiment, origin, destination, nil)
}
