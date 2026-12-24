package config

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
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
	cudaDeviceRe = regexp.MustCompile(`^CUDA(0|[1-9][0-9]*)$`)
	csValuedOpts = wordSet("-m --model -ngl --gpu-layers --n-gpu-layers -t --threads -tb --threads-batch -c --ctx-size -np --parallel --host --port --reasoning --device --log-verbosity --chat-template-kwargs --cache-ram -cram -b --batch-size -ub --ubatch-size -fa --flash-attn -ctk --cache-type-k -ctv --cache-type-v --ple")
	csFlagOpts   = wordSet("--no-webui --jinja --no-cache-prompt --no-cache-idle-slots --slots --no-mmap --mlock --no-warmup --no-context-shift --metrics")
)

func ContextSpeedCases() map[int]string { return bundles.ContextSpeedCases() }
func ContextSpeedGeneration() map[string]any {
	return map[string]any{
		"temperature": int64(0), "top_p": int64(1), "top_k": int64(1), "min_p": int64(0),
		"presence_penalty": int64(0), "repeat_penalty": int64(1), "seed": int64(0),
		"seed_support": "supported", "reasoning_mode": "off", "max_tokens": int64(256), "stop": []any{},
	}
}
func profileErr(reason string) error { return planContractErr("context_speed.profile", reason) }

type profileCheck struct {
	ok     bool
	reason string
}

func runProfileChecks(checks []profileCheck) error {
	for _, c := range checks {
		if !c.ok {
			return profileErr(c.reason)
		}
	}
	return nil
}

func isContextSpeedCaseID(caseID string) bool {
	return slices.Contains(slices.Collect(maps.Values(ContextSpeedCases())), caseID)
}

func contextSpeedCaseFor(v any) (string, bool) {
	if iv, ok := asInt64(v); ok && iv >= 0 && iv <= 1<<30 {
		cid, supported := ContextSpeedCases()[int(iv)]
		return cid, supported
	}
	return "", false
}

func ValidateExperimentProfile(experiment map[string]any) error {
	if profRaw, exists := experiment["profile"]; !exists || profRaw == nil {
		return nil
	} else if profRaw != ContextSpeedProfile {
		return profileErr("unknown_profile")
	}
	workloads, _ := asSlice(experiment["workloads"])
	ex := mapAt(experiment, "execution")
	if err := runProfileChecks([]profileCheck{
		{len(workloads) == 1, "single_workload_required"},
		{ex["order"] == "fixed" && ex["seed"] == nil, "fixed_order_required"},
		{intAt(ex, "concurrency") == 1 && intAt(ex, "automatic_retries") == 0, "serial_without_retry_required"},
	}); err != nil {
		return err
	}
	return ValidateWorkloadProfile(asMapOrEmpty(workloads[0]))
}

func ValidateWorkloadProfile(workload map[string]any) error {
	proto := mapAt(workload, "protocol")
	caseIDs, _ := stringSlice(proto["case_ids"])
	_, hasCP := workload["cache_protocol"]
	_, hasRCO := workload["repeat_case_orders"]
	return runProfileChecks([]profileCheck{
		{workload["purpose"] == "performance" && intAt(workload, "repeats") == 5, "five_performance_repeats_required"},
		{proto["kind"] == "fixed" && len(caseIDs) == 1 && isContextSpeedCaseID(caseIDs[0]), "fixed_context_case_required"},
		{workload["input_target_tokens"] == nil && intAt(workload, "input_tolerance_tokens") == 0, "actual_input_required"},
		{workload["output_mode"] == FixedOutputMode && intAt(workload, "output_budget_tokens") == 256, "fixed_output_required"},
		{!hasCP && !hasRCO, "profile_protocol_conflict"},
	})
}

func ClassifyWorkloadInputs(workload, cfg, bundle map[string]any, expProfile string) (string, error) {
	caseIDs, _ := stringSlice(mapAt(workload, "protocol")["case_ids"])
	special := bundle["bundle_id"] == ContextSpeedBundleID || slices.ContainsFunc(extractCaseIDs(bundle), isContextSpeedCaseID) || slices.ContainsFunc(caseIDs, isContextSpeedCaseID)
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
	cond, ex, gen := mapAt(cfg, "conditions"), mapAt(cfg, "execution"), mapAt(cfg, "generation")
	contentHash, hashErr := bundles.ContentHash(bundle)
	expectedCase, supported := contextSpeedCaseFor(cond["context_size"])
	genMatch := true
	for k, want := range ContextSpeedGeneration() {
		if got, ok := gen[k]; !ok || !evidence.ValuesEqual(got, want) {
			genMatch = false
			break
		}
	}
	warmup := intAt(ex, "warmup_count")
	if err := runProfileChecks([]profileCheck{
		{bundle["bundle_id"] == ContextSpeedBundleID && bundle["version"] == ContextSpeedBundleVersion && mapAt(cfg, "bundle")["version"] == ContextSpeedBundleVersion && bundle["task_protocol"] == "performance", "bundle_identity_mismatch"},
		{hashErr == nil && contentHash == ContextSpeedContentSHA256, "bundle_content_mismatch"},
		{supported, "context_unsupported"},
		{len(caseIDs) == 1 && caseIDs[0] == expectedCase, "case_context_mismatch"},
		{isSupportedContextSpeedEngine(mapAt(cfg, "engine")), "engine_unsupported"},
		{genMatch, "generation_recipe_mismatch"},
		{intAt(ex, "repeats") == 1 && intAt(ex, "concurrency") == 1 && (warmup == 0 || warmup == 1) && ex["order"] == "fixed" && ex["require_fresh_process"] != true, "execution_recipe_mismatch"},
		{intAt(cond, "slots") == 1 && cond["cache_policy"] == "disabled", "cold_serial_required"},
	}); err != nil {
		return "", err
	}
	return ContextSpeedProfile, firstErr(validateContextSpeedStartup(cfg), validateFixedOutput(workload, cfg, bundle))
}

func ClassifyVerifiedInputs(plan, cfg, bundle map[string]any) (string, error) {
	exp := mapAt(plan, "experiment")
	if err := ValidateExperimentProfile(exp); err != nil {
		return "", err
	}
	expProfile, results, result := strAt(exp, "profile"), map[string]bool{}, ""
	workloads, _ := asSlice(exp["workloads"])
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

func isSplashContextSpeedEngine(eng map[string]any) bool {
	if eng["adapter"] != LocalAdapter {
		return false
	}
	caps, ok := engine.CapabilitiesOf(strAt(eng, "family"))
	return ok && caps.SupportsContextSpeed && caps.UsesLocalContextSpeed
}

func isSupportedContextSpeedEngine(eng map[string]any) bool {
	return eng["adapter"] == "prism_llama_server_v1" || isSplashContextSpeedEngine(eng)
}

func validateSplashContextSpeedStartup(cfg map[string]any) error {
	eng, cond := mapAt(cfg, "engine"), mapAt(cfg, "conditions")
	args, _ := stringSlice(eng["startup_args"])
	if len(args) == 0 || args[0] != "serve" {
		return profileErr("startup_recipe_mismatch")
	}
	type match struct {
		val    string
		hasVal bool
	}
	counts := map[string][]match{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		opt, inline, hasEq := strings.Cut(arg, "=")
		switch opt {
		case "--persistent-cache", "--cache-dir":
			return profileErr("cold_cache_startup_required")
		case "--api-key":
			return profileErr("startup_option_unsupported")
		case "--model", "--model-dir", "--max-context", "--max-concurrent-requests", "--max-cache-disk", "--reasoning-effort", "--default-reasoning-effort", "--host":
			m := match{val: inline, hasVal: hasEq}
			if !hasEq && i+1 < len(args) {
				i++
				m.val, m.hasVal = args[i], true
			}
			if !m.hasVal || m.val == "" || strings.HasPrefix(m.val, "-") {
				return profileErr("startup_value_missing")
			}
			counts[opt] = append(counts[opt], m)
		}
	}
	if m := counts["--model-dir"]; len(m) != 1 || m[0].val == "" {
		return profileErr("startup_model_ambiguous")
	}
	if m := counts["--model"]; len(m) != 1 || m[0].val == "" {
		return profileErr("startup_model_ambiguous")
	}
	if m := counts["--max-cache-disk"]; len(m) != 1 || m[0].val != "0" {
		return profileErr("cold_cache_startup_required")
	}
	for _, req := range []struct{ opt, want string }{
		{"--max-context", strconv.FormatInt(intAt(cond, "context_size"), 10)},
		{"--max-concurrent-requests", "1"},
	} {
		if m := counts[req.opt]; len(m) != 1 || m[0].val != req.want {
			return profileErr("startup_recipe_mismatch")
		}
	}
	for _, opt := range []string{"--reasoning-effort", "--default-reasoning-effort"} {
		for _, m := range counts[opt] {
			if low := strings.ToLower(strings.TrimSpace(m.val)); low != "none" && low != "off" {
				return profileErr("startup_recipe_mismatch")
			}
		}
	}
	for _, m := range counts["--host"] {
		if h := strings.Trim(strings.ToLower(strings.TrimSpace(m.val)), "[]"); h != "127.0.0.1" && h != "localhost" && h != "::1" {
			return profileErr("startup_recipe_mismatch")
		}
	}
	return nil
}

func validateContextSpeedStartup(cfg map[string]any) error {
	eng, cond := mapAt(cfg, "engine"), mapAt(cfg, "conditions")
	if isSplashContextSpeedEngine(eng) {
		return validateSplashContextSpeedStartup(cfg)
	}
	args, _ := stringSlice(eng["startup_args"])
	if !evidence.DisabledStartup(args) {
		return profileErr("cold_cache_startup_required")
	}
	type match struct {
		idx           int
		opt, val      string
		hasEq, hasVal bool
	}
	byOpt, valued := map[string][]match{}, []match{}
	for i, arg := range args {
		if opt, inline, hasEq := strings.Cut(arg, "="); csValuedOpts[opt] {
			m := match{i, opt, inline, hasEq, hasEq}
			if !hasEq && i+1 < len(args) {
				m.val, m.hasVal = args[i+1], true
			}
			byOpt[opt], valued = append(byOpt[opt], m), append(valued, m)
		}
	}
	group := func(opts ...string) (out []match) {
		for _, o := range opts {
			out = append(out, byOpt[o]...)
		}
		return out
	}
	modelMatches := group("-m", "--model")
	if len(modelMatches) != 1 || !modelMatches[0].hasVal || modelMatches[0].val == "" || strings.HasPrefix(modelMatches[0].val, "-") {
		return profileErr("startup_model_ambiguous")
	}
	for _, req := range []struct {
		opts []string
		want string
	}{
		{[]string{"-c", "--ctx-size"}, strconv.FormatInt(intAt(cond, "context_size"), 10)},
		{[]string{"-np", "--parallel"}, "1"}, {[]string{"--reasoning"}, "off"},
	} {
		if m := group(req.opts...); len(m) != 1 || !m[0].hasVal || m[0].val != req.want {
			return profileErr("startup_recipe_mismatch")
		}
	}
	occupied, seen := map[int]bool{}, map[string]bool{}
	for _, m := range valued {
		switch {
		case !m.hasVal || strings.HasPrefix(m.val, "--"):
			return profileErr("startup_value_missing")
		case occupied[m.idx] || seen[m.opt]:
			return profileErr("startup_option_ambiguous")
		case (m.opt == "--device" || m.opt == "--log-verbosity") && m.val == "":
			return profileErr("startup_value_missing")
		}
		seen[m.opt], occupied[m.idx] = true, true
		if !m.hasEq {
			occupied[m.idx+1] = true
		}
	}
	for i, arg := range args {
		if !occupied[i] {
			if !csFlagOpts[arg] {
				return profileErr("startup_option_unsupported")
			}
			if seen[arg] {
				return profileErr("startup_option_ambiguous")
			}
			seen[arg] = true
		}
	}
	if slices.ContainsFunc(byOpt["--device"], func(m match) bool { return eng["backend"] != "cuda" || !cudaDeviceRe.MatchString(m.val) }) ||
		slices.ContainsFunc(byOpt["--log-verbosity"], func(m match) bool { return m.val != "4" }) {
		return profileErr("startup_recipe_mismatch")
	}
	if pleMatches := byOpt["--ple"]; len(pleMatches) > 0 {
		_, statErr := os.Stat(modelMatches[0].val)
		var allowed []string
		if statErr == nil {
			allowed = ResolveModelCompanions(modelMatches[0].val).PLEPaths
		}
		for _, m := range pleMatches {
			val := strings.TrimSpace(m.val)
			bad := val == "" || strings.HasPrefix(val, "-") || !strings.HasSuffix(strings.ToLower(val), ".gguf")
			if !bad && statErr == nil {
				resolved, ok := resolveCompanionFilePath(val)
				bad = !ok || !slices.ContainsFunc(allowed, func(w string) bool { return resolved == w || filepath.Clean(val) == filepath.Clean(w) })
			}
			if bad {
				return profileErr("startup_recipe_mismatch")
			}
		}
	}
	return nil
}

func ContextSpeedExperiment(cfg, bundle map[string]any, experimentID string) (map[string]any, error) {
	ctxRaw, hasCtx := mapAt(cfg, "conditions")["context_size"]
	caseID, supported := contextSpeedCaseFor(ctxRaw)
	if hasCtx && isStrictInt(ctxRaw) && !supported {
		return nil, profileErr("context_unsupported")
	}
	singlePlan, err := CompileSinglePlan(cfg, bundle, experimentID)
	if err != nil {
		return nil, err
	}
	if !supported {
		return nil, profileErr("context_unsupported")
	}
	experiment := deepCopyMap(singlePlan["experiment"].(map[string]any))
	experiment["profile"], experiment["name"] = ContextSpeedProfile, "Context speed measurement"
	workload := experiment["workloads"].([]any)[0].(map[string]any)
	workload["workload_id"], workload["repeats"], workload["output_mode"] = "context-speed", int64(5), FixedOutputMode
	workload["protocol"] = map[string]any{"kind": "fixed", "case_ids": []any{caseID}}
	timeout, overhead, err := trialOverheadNums(cfg, 3, 5)
	if err != nil {
		return nil, err
	}
	workload["overhead_budget_seconds"] = overhead.toAny()
	budget := experiment["budget"].(map[string]any)
	budget["max_requests"], budget["max_wall_seconds"] = int64(5), pyInt(5).mul(timeout.add(overhead)).toAny()
	_, err = ClassifyWorkloadInputs(workload, cfg, bundle, ContextSpeedProfile)
	return experiment, err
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
	cfgRaw, e1 := canonicaljson.MarshalCompact(cfg)
	bundleRaw, e2 := canonicaljson.MarshalCompact(loaded.Bundle)
	if err := firstErr(e1, e2); err != nil {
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
