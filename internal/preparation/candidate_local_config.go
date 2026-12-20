package preparation

import (
	"context"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

var candDeviceIDs = map[string]string{
	"Darwin":  "LAB-MACOS-001",
	"Linux":   "LAB-LINUX-001",
	"Windows": "LAB-WINDOWS-001",
}

func candDefaultLinuxVLLMBackend(ctx context.Context, opts CreateCandidateOptions) string {
	if ctx == nil {
		ctx = context.Background()
	}
	nvProbe := opts.NVIDIAProbe
	if nvProbe == nil {
		nvProbe = platforms.NVIDIASnapshot
	}
	if strVal(nvProbe(ctx)["status"]) == "observed" {
		return "cuda"
	}
	return "cpu"
}

func candDefaultNonStrataBackend(ctx context.Context, bctx *candBatchContext) string {
	if bctx.family == "llama-cpp" {
		if bctx.reusingManaged && bctx.inferredMode == "" {
			return "cpu"
		}
		if bctx.inferredMode != "" {
			return bctx.inferredMode
		}
		return candDefaultLlamaCppBackend(ctx, strVal(bctx.installation["executable"]), bctx.system, bctx.opts)
	}
	if bctx.system == "Darwin" {
		return "metal"
	}
	if bctx.family == "vllm" && bctx.system == "Linux" {
		return candDefaultLinuxVLLMBackend(ctx, bctx.opts)
	}
	return "cpu"
}

func candBuildEngineAndConditions(
	bctx *candBatchContext, out string, spec candPreparedLaunch, runtimeSHA string,
) (map[string]any, map[string]any) {
	argsAny := make([]any, len(spec.args))
	for i, a := range spec.args {
		argsAny[i] = a
	}
	engineSection := map[string]any{
		"adapter":             LocalAdapter,
		"family":              bctx.family,
		"backend":             spec.backend,
		"installation_path":   filepath.Join(out, "installation.json"),
		"installation_sha256": runtimeSHA,
		"startup_args":        argsAny,
		"working_directory":   spec.cwd,
		"environment":         deepCopyAny(bctx.installation["environment"]),
		"served_model":        spec.served,
	}
	if spec.polystrataCfgPath != "" {
		engineSection["polystrata_config_path"] = spec.polystrataCfgPath
		engineSection["polystrata_config_sha256"] = spec.polystrataCfgSHA
	}
	if bctx.opts.PromptCache != "" {
		engineSection["tuning"] = map[string]any{"prompt_cache": bctx.opts.PromptCache}
	}

	acOnline := true
	if rawAC, exists := bctx.environment["ac_online"]; exists && rawAC != nil {
		if b, ok := rawAC.(bool); ok {
			acOnline = b
		}
	}
	envOrUnknown := func(key string) string {
		if s := strVal(bctx.environment[key]); s != "" {
			return s
		}
		return "unknown"
	}
	conditions := map[string]any{
		"context_size":              int64(spec.context),
		"cache_policy":              "unknown",
		"ac_online":                 acOnline,
		"profile":                   envOrUnknown("profile"),
		"governor":                  envOrUnknown("governor"),
		"epp":                       envOrUnknown("epp"),
		"allow_unknown_environment": true,
		"model_loaded":              true,
		"background_load":           "operator declaration; verified before execution",
	}
	if policy, exists := bctx.environment["macos_power_policy"]; exists && policy != nil {
		conditions["macos_power_policy"] = deepCopyAny(policy)
	}
	if adm := candLinuxEnvironmentAdmission(bctx.system, bctx.environment); adm != nil {
		conditions["environment_admission"] = adm
	}
	return engineSection, conditions
}

func candLinuxEnvironmentAdmission(system string, env map[string]any) map[string]any {
	if system != "Linux" {
		return nil
	}
	observedRequired := make([]any, 0, 4)
	if _, ok := env["ac_online"].(bool); ok {
		observedRequired = append(observedRequired, "ac_online")
	}
	for _, k := range []string{"profile", "governor", "epp"} {
		if strVal(env[k]) != "" {
			observedRequired = append(observedRequired, k)
		}
	}
	if len(observedRequired) == 4 {
		return nil
	}
	return map[string]any{
		"definition":      "environment-admission.v2",
		"required_fields": observedRequired,
	}
}

func candBuildLocalConfig(
	bctx *candBatchContext, target candBundleTarget, spec candPreparedLaunch, displayName, templateSHA string,
) (map[string]any, []byte, string, error) {
	resolvedKind, err := candModelKind(spec.model)
	if err != nil {
		return nil, nil, "", err
	}
	runtimeBytes, err := canonicaljson.MarshalCompact(bctx.runtime)
	if err != nil {
		return nil, nil, "", err
	}
	declBytes, err := canonicaljson.MarshalCompact(bctx.runtime["installation"])
	if err != nil {
		return nil, nil, "", err
	}
	declSHA := evidence.SHA256Bytes(declBytes)
	engineSection, conditions := candBuildEngineAndConditions(bctx, target.out, spec, evidence.SHA256Bytes(runtimeBytes))

	var tempVal any = int64(0)
	if bctx.opts.Temperature != nil {
		tempVal = *bctx.opts.Temperature
	}
	generation := map[string]any{
		"temperature": tempVal,
		"max_tokens": int64(candResolveBundleMaxTokens(
			target.bundle, spec.context, bctx.opts.MaxTokens, bctx.budgetMode,
		)),
	}
	if bctx.resolvedMode != "" {
		generation["reasoning_mode"] = bctx.resolvedMode
	}

	deviceID := candDeviceIDs[bctx.system]
	if deviceID == "" {
		deviceID = "LAB-MACOS-001"
	}
	packing := "directory"
	switch resolvedKind {
	case "gguf":
		packing = "GGUF"
	case "strata":
		packing = "Strata"
	case "ninfer":
		packing = "NInfer"
	}
	repo := bctx.opts.ModelRepo
	if repo == "" {
		repo = "local"
	}
	revision := bctx.opts.ModelRevision
	if revision == "" {
		revision = "local"
	}

	defaults := config.ConfigDefaults()
	outputSec := deepCopyMap(defaults["output"])
	outputSec["root"] = bctx.results
	outputSec["min_available_memory_bytes"] = platforms.MinAvailableMemoryBytes

	execSec := deepCopyMap(defaults["execution"])
	if bctx.opts.TimeoutSeconds != nil {
		execSec["timeout_seconds"] = *bctx.opts.TimeoutSeconds
	} else {
		execSec["timeout_seconds"] = int64(candDefaultBundleTimeoutSeconds(target.bundle, bctx.budgetMode))
	}
	execSec["idle_wait_seconds"] = int64(30)

	telSec := deepCopyMap(defaults["telemetry"])
	telSec["service_rss_required"] = true

	cfg := map[string]any{
		"schema_version": int64(SchemaVersion),
		"definition":     "local-engine-config.v1",
		"device":         map[string]any{"id": deviceID, "client_position": "same_host_native"},
		"bundle":         map[string]any{"path": target.resolvedPath, "version": strVal(target.bundle["version"])},
		"model": map[string]any{
			"display_name":    displayName,
			"repo":            repo,
			"revision":        revision,
			"kind":            resolvedKind,
			"local_path":      spec.model,
			"packing":         packing,
			"template_path":   filepath.Join(target.out, "chat-template.jinja"),
			"template_sha256": templateSHA,
		},
		"engine":     engineSection,
		"endpoint":   map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(bctx.port), "server_pid": int64(1), "process_start_ticks": int64(1)},
		"generation": generation,
		"conditions": conditions,
		"safety":     map[string]any{"interval_seconds": int64(1), "check_environment": false},
		"output":     outputSec,
		"execution":  execSec,
		"telemetry":  telSec,
		"evidence":   deepCopyMap(defaults["evidence"]),
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, "", err
	}
	if bctx.reusingManaged {
		if err := engines.ValidateLocalArguments(bctx.family, spec.args, spec.model, spec.context, spec.polystrataCfgPath); err != nil {
			return nil, nil, "", wrapPrepError(err)
		}
	}
	return cfg, runtimeBytes, declSHA, nil
}

func candValidateLocalOpts(opts CreateCandidateOptions) (string, error) {
	if opts.Model == "" || opts.Results == "" {
		return "", provisioning.NewPrepError("local_engine_explicit_model_and_results_required", 2, nil)
	}
	if opts.Profile != "" || opts.Preflight != "" || opts.ModelSourceRecord != "" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if (opts.ModelRepo != "" && strings.TrimSpace(opts.ModelRepo) == "") ||
		(opts.ModelRevision != "" && strings.TrimSpace(opts.ModelRevision) == "") {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.ContextSize != nil && (*opts.ContextSize < 1 || *opts.ContextSize > 524288) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.MaxTokens != nil && (*opts.MaxTokens < 1 || *opts.MaxTokens > 32768) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.TimeoutSeconds != nil && (math.IsNaN(*opts.TimeoutSeconds) || math.IsInf(*opts.TimeoutSeconds, 0) || *opts.TimeoutSeconds <= 0) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.Temperature != nil && (math.IsNaN(*opts.Temperature) || math.IsInf(*opts.Temperature, 0) || *opts.Temperature < 0) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.ServicePID != nil && *opts.ServicePID <= 0 {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.PromptCache != "" && opts.PromptCache != "disabled" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	rawMode, err := candEffectiveReasoningMode(opts)
	if err != nil {
		return "", err
	}
	if rawMode != "" && rawMode != "off" && rawMode != "on" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return rawMode, nil
}
