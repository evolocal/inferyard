package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

// Frozen context-speed.v1 identity constants mirroring contracts/context_speed_profile.py.
const (
	ContextSpeedProfile       = bundles.ContextSpeedProfile
	ContextSpeedBundleID      = bundles.ContextSpeedBundleID
	ContextSpeedBundleVersion = bundles.ContextSpeedBundleVersion
	ContextSpeedContentSHA256 = bundles.ContextSpeedContentSHA256
)

var (
	cudaDeviceRe = regexp.MustCompile(`^CUDA(0|[1-9][0-9]*)$`)

	contextSpeedValuedOptions = map[string]bool{
		"-m": true, "--model": true, "-ngl": true, "--gpu-layers": true, "--n-gpu-layers": true,
		"-t": true, "--threads": true, "-tb": true, "--threads-batch": true,
		"-c": true, "--ctx-size": true, "-np": true, "--parallel": true,
		"--host": true, "--port": true, "--reasoning": true, "--device": true,
		"--log-verbosity": true, "--chat-template-kwargs": true,
		"--cache-ram": true, "-cram": true, "-b": true, "--batch-size": true,
		"-ub": true, "--ubatch-size": true, "-fa": true, "--flash-attn": true,
		"-ctk": true, "--cache-type-k": true, "-ctv": true, "--cache-type-v": true,
		"--ple": true,
	}

	contextSpeedFlagOptions = map[string]bool{
		"--no-webui": true, "--jinja": true, "--no-cache-prompt": true,
		"--no-cache-idle-slots": true, "--slots": true, "--no-mmap": true,
		"--mlock": true, "--no-warmup": true, "--no-context-shift": true,
		"--metrics": true,
	}
)

// ContextSpeedCases returns a fresh copy of context_size -> frozen case_id.
func ContextSpeedCases() map[int]string {
	return bundles.ContextSpeedCases()
}

// ContextSpeedGeneration returns a fresh copy of the frozen generation recipe for context-speed.v1.
func ContextSpeedGeneration() map[string]any {
	return map[string]any{
		"temperature":      int64(0),
		"top_p":            int64(1),
		"top_k":            int64(1),
		"min_p":            int64(0),
		"presence_penalty": int64(0),
		"repeat_penalty":   int64(1),
		"seed":             int64(0),
		"seed_support":     "supported",
		"reasoning_mode":   "off",
		"max_tokens":       int64(256),
		"stop":             []any{},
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

// ValidateExperimentProfile mirrors contracts/context_speed_profile.py:validate_experiment_profile.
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
	ex, _ := asMap(experiment["execution"])
	if ex["order"] != "fixed" || ex["seed"] != nil {
		return profileErr("fixed_order_required")
	}
	conc, _ := asInt64(ex["concurrency"])
	retries, _ := asInt64(ex["automatic_retries"])
	if conc != 1 || retries != 0 {
		return profileErr("serial_without_retry_required")
	}
	w, _ := asMap(workloads[0])
	return ValidateWorkloadProfile(w)
}

// ValidateWorkloadProfile mirrors contracts/context_speed_profile.py:workload_profile.
func ValidateWorkloadProfile(workload map[string]any) error {
	proto, _ := asMap(workload["protocol"])
	repeats, _ := asInt64(workload["repeats"])
	if workload["purpose"] != "performance" || repeats != 5 {
		return profileErr("five_performance_repeats_required")
	}
	caseIDs, _ := stringSlice(proto["case_ids"])
	if proto["kind"] != "fixed" || len(caseIDs) != 1 || !isContextSpeedCaseID(caseIDs[0]) {
		return profileErr("fixed_context_case_required")
	}
	tol := int64(0)
	if tRaw, exists := workload["input_tolerance_tokens"]; exists && tRaw != nil {
		tol, _ = asInt64(tRaw)
	}
	if workload["input_target_tokens"] != nil || tol != 0 {
		return profileErr("actual_input_required")
	}
	outBudget, _ := asInt64(workload["output_budget_tokens"])
	if workload["output_mode"] != FixedOutputMode || outBudget != 256 {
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

// ClassifyWorkloadInputs mirrors config/context_speed_profile.py:classify_workload_inputs.
// Returns "" for non-profile workloads, ContextSpeedProfile for valid context-speed workloads,
// or *evidence.ContractError for contradictory inputs.
func ClassifyWorkloadInputs(workload, cfg, bundle map[string]any, expProfile string) (string, error) {
	proto, _ := asMap(workload["protocol"])
	caseIDs, _ := stringSlice(proto["case_ids"])

	special := bundle["bundle_id"] == ContextSpeedBundleID
	if !special {
		rawCases, _ := asSlice(bundle["cases"])
		for _, rc := range rawCases {
			if cm, ok := asMap(rc); ok && isContextSpeedCaseID(stringVal(cm["case_id"])) {
				special = true
				break
			}
		}
	}
	if !special {
		for _, cid := range caseIDs {
			if isContextSpeedCaseID(cid) {
				special = true
				break
			}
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
	cfgBundle, _ := asMap(cfg["bundle"])
	if bundle["bundle_id"] != ContextSpeedBundleID ||
		bundle["version"] != ContextSpeedBundleVersion ||
		cfgBundle["version"] != ContextSpeedBundleVersion ||
		bundle["task_protocol"] != "performance" {
		return "", profileErr("bundle_identity_mismatch")
	}
	contentHash, err := bundles.ContentHash(bundle)
	if err != nil || contentHash != ContextSpeedContentSHA256 {
		return "", profileErr("bundle_content_mismatch")
	}
	cond, _ := asMap(cfg["conditions"])
	ctxRaw := cond["context_size"]
	ctxVal, ctxOk := asInt64(ctxRaw)
	cases := ContextSpeedCases()
	expectedCase, supported := cases[int(ctxVal)]
	if !ctxOk || !isStrictInt(ctxRaw) || !supported {
		return "", profileErr("context_unsupported")
	}
	if len(caseIDs) != 1 || caseIDs[0] != expectedCase {
		return "", profileErr("case_context_mismatch")
	}
	eng, _ := asMap(cfg["engine"])
	if eng["adapter"] != "prism_llama_server_v1" {
		return "", profileErr("engine_unsupported")
	}
	gen, _ := asMap(cfg["generation"])
	for k, want := range ContextSpeedGeneration() {
		got, exists := gen[k]
		if !exists || !evidence.ValuesEqual(got, want) {
			return "", profileErr("generation_recipe_mismatch")
		}
	}
	ex, _ := asMap(cfg["execution"])
	exRep, _ := asInt64(ex["repeats"])
	exConc, _ := asInt64(ex["concurrency"])
	warmup, _ := asInt64(ex["warmup_count"])
	fresh, _ := ex["require_fresh_process"].(bool)
	if exRep != 1 || exConc != 1 || (warmup != 0 && warmup != 1) || ex["order"] != "fixed" || fresh {
		return "", profileErr("execution_recipe_mismatch")
	}
	slots, _ := asInt64(cond["slots"])
	if slots != 1 || cond["cache_policy"] != "disabled" {
		return "", profileErr("cold_serial_required")
	}
	if err := validateContextSpeedStartup(cfg); err != nil {
		return "", err
	}
	if err := validateFixedOutput(workload, cfg, bundle); err != nil {
		return "", err
	}
	return ContextSpeedProfile, nil
}

// ClassifyVerifiedInputs mirrors config/context_speed_profile.py:classify_verified_inputs.
func ClassifyVerifiedInputs(plan, cfg, bundle map[string]any) (string, error) {
	exp, _ := asMap(plan["experiment"])
	if err := ValidateExperimentProfile(exp); err != nil {
		return "", err
	}
	expProfile := stringVal(exp["profile"])
	workloads, _ := asSlice(exp["workloads"])
	results := map[string]bool{}
	var result string
	for _, rw := range workloads {
		w, _ := asMap(rw)
		cls, err := ClassifyWorkloadInputs(w, cfg, bundle, expProfile)
		if err != nil {
			return "", err
		}
		results[cls] = true
		result = cls
	}
	if len(results) != 1 {
		return "", profileErr("mixed_profile_sources")
	}
	return result, nil
}

type argMatch struct {
	index    int
	option   string
	value    string
	hasValue bool
}

func scanArgValues(args []string, options map[string]bool) []argMatch {
	var out []argMatch
	for idx, arg := range args {
		opt, inline, hasEq := strings.Cut(arg, "=")
		if !options[opt] {
			continue
		}
		if hasEq {
			out = append(out, argMatch{index: idx, option: opt, value: inline, hasValue: true})
		} else if idx+1 < len(args) {
			out = append(out, argMatch{index: idx, option: opt, value: args[idx+1], hasValue: true})
		} else {
			out = append(out, argMatch{index: idx, option: opt, hasValue: false})
		}
	}
	return out
}

func modelArgValue(args []string) (string, bool) {
	matches := scanArgValues(args, map[string]bool{"-m": true, "--model": true})
	if len(matches) != 1 || !matches[0].hasValue || matches[0].value == "" || strings.HasPrefix(matches[0].value, "-") {
		return "", false
	}
	return matches[0].value, true
}

func validateContextSpeedStartup(cfg map[string]any) error {
	eng, _ := asMap(cfg["engine"])
	cond, _ := asMap(cfg["conditions"])
	args, _ := stringSlice(eng["startup_args"])
	if !evidence.DisabledStartup(args) {
		return profileErr("cold_cache_startup_required")
	}
	modelPath, ok := modelArgValue(args)
	if !ok {
		return profileErr("startup_model_ambiguous")
	}
	ctxVal, _ := asInt64(cond["context_size"])
	required := []struct {
		opts map[string]bool
		want string
	}{
		{map[string]bool{"-c": true, "--ctx-size": true}, strconv.FormatInt(ctxVal, 10)},
		{map[string]bool{"-np": true, "--parallel": true}, "1"},
		{map[string]bool{"--reasoning": true}, "off"},
	}
	for _, r := range required {
		m := scanArgValues(args, r.opts)
		if len(m) != 1 || !m[0].hasValue || m[0].value != r.want {
			return profileErr("startup_recipe_mismatch")
		}
	}
	occupied := map[int]bool{}
	seen := map[string]bool{}
	for _, m := range scanArgValues(args, contextSpeedValuedOptions) {
		if !m.hasValue || strings.HasPrefix(m.value, "--") {
			return profileErr("startup_value_missing")
		}
		if occupied[m.index] || seen[m.option] {
			return profileErr("startup_option_ambiguous")
		}
		if (m.option == "--device" || m.option == "--log-verbosity") && m.value == "" {
			return profileErr("startup_value_missing")
		}
		seen[m.option] = true
		occupied[m.index] = true
		if !strings.Contains(args[m.index], "=") {
			occupied[m.index+1] = true
		}
	}
	for idx, arg := range args {
		if occupied[idx] {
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
	for _, m := range scanArgValues(args, map[string]bool{"--device": true, "--log-verbosity": true}) {
		if m.option == "--device" {
			if eng["backend"] != "cuda" || !cudaDeviceRe.MatchString(m.value) {
				return profileErr("startup_recipe_mismatch")
			}
		} else if m.value != "4" {
			return profileErr("startup_recipe_mismatch")
		}
	}
	return validateContextSpeedPLE(args, modelPath)
}

func validateContextSpeedPLE(args []string, modelPath string) error {
	matches := scanArgValues(args, map[string]bool{"--ple": true})
	if len(matches) == 0 {
		return nil
	}
	var allowed []string
	checkLocal := false
	if _, err := os.Stat(modelPath); err == nil {
		checkLocal = true
		allowed = ResolveModelCompanions(modelPath).PLEPaths
	}
	for _, m := range matches {
		val := strings.TrimSpace(m.value)
		if val == "" || strings.HasPrefix(val, "-") || !strings.HasSuffix(strings.ToLower(val), ".gguf") {
			return profileErr("startup_recipe_mismatch")
		}
		if !checkLocal {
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
