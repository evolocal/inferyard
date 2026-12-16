package preparation

import (
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

var candGGUFPacking = map[int64]string{
	15: "Q4_K_M",
	7:  "Q8_0",
	0:  "F32",
	1:  "F16",
}

type candCommunityInputs struct {
	selected      map[string]any
	model         config.FileIdentity
	metadata      map[string]any
	templateRaw   []byte
	templatePath  string
	engine        config.FileIdentity
	bundlePath    string
	bundleVersion string
	results       string
	repo          string
	revision      string
	port          int
	maxTokens     int
	reasoningMode string
}

type candCommunitySpec struct {
	inputs              candCommunityInputs
	deviceID            string
	release             string
	manifestPath        string
	displayName         string
	packing             string
	generationOverrides map[string]any
	backgroundLoad      string
	ngl                 string
	middleArgs          []string
	trailingArgs        []string
	executionOverrides  map[string]any
	evidenceOverride    map[string]any
	serviceRSSRequired  bool
	environment         map[string]any
}

func candBuildMacOSConfig(inp candCommunityInputs, manifestPath, release string, env map[string]any) map[string]any {
	thinking := `{"enable_thinking":false}`
	if inp.reasoningMode == "on" {
		thinking = `{"enable_thinking":true}`
	}
	displayName := strVal(inp.metadata["general.name"])
	if displayName == "" {
		displayName = pathStem(inp.model.Path)
	}
	modelName := pathBaseRaw(inp.model.Path)
	packing := "GGUF"
	for _, marker := range []string{"PTQ1_0", "PQ2_0"} {
		if strings.Contains(modelName, marker) {
			packing = marker
			break
		}
	}
	ngl := "0"
	if strVal(inp.selected["mode"]) == "metal" {
		ngl = "99"
	}
	return candBuildCommunityConfig(candCommunitySpec{
		inputs:       inp,
		deviceID:     "LAB-MACOS-001",
		release:      release,
		manifestPath: manifestPath,
		displayName:  displayName,
		packing:      packing,
		generationOverrides: map[string]any{
			"temperature":      float64(0.7),
			"top_p":            float64(0.8),
			"top_k":            int64(20),
			"presence_penalty": float64(1.5),
		},
		backgroundLoad:     "macOS desktop; recheck actual load before freezing a trial",
		ngl:                ngl,
		middleArgs:         []string{"--chat-template-kwargs", thinking},
		serviceRSSRequired: true,
		environment:        env,
	})
}

func candBuildWindowsConfig(inp candCommunityInputs, release, manifestPath string) map[string]any {
	mode := strVal(inp.selected["mode"])
	packing := "GGUF"
	if ft, ok := strictInt(inp.metadata["general.file_type"]); ok {
		if mapped, hit := candGGUFPacking[ft]; hit {
			packing = mapped
		}
	}
	deviceID := "LAB-WINDOWS-001"
	ngl := "0"
	var trailing []string
	if mode == "cuda" {
		deviceID = "LAB-WINDOWS-GPU-001"
		ngl = "999"
		gpuIdx, _ := strictInt(inp.selected["gpu_index"])
		trailing = []string{"--device", "CUDA" + strconv.FormatInt(gpuIdx, 10)}
	}
	baseName := strVal(inp.metadata["general.name"])
	if baseName == "" {
		baseName = pathStem(inp.model.Path)
	}
	return candBuildCommunityConfig(candCommunitySpec{
		inputs:       inp,
		deviceID:     deviceID,
		release:      release,
		manifestPath: manifestPath,
		displayName:  baseName + " " + packing,
		packing:      packing,
		generationOverrides: map[string]any{
			"temperature":      float64(0.0),
			"top_p":            float64(1.0),
			"top_k":            int64(0),
			"presence_penalty": float64(0.0),
		},
		backgroundLoad: "Windows desktop, remote display and benchmark operator; existing OS background activity remains; GPU sampling every second",
		ngl:            ngl,
		middleArgs:     []string{"--log-verbosity", "4"},
		trailingArgs:   trailing,
		executionOverrides: map[string]any{
			"probe_prompt":  "请只用中文回答：中国的首都是哪里？只回答城市名。",
			"warmup_prompt": "请只回答：准备就绪",
		},
		evidenceOverride: map[string]any{
			"parameter_evidence": []any{},
			"service_evidence":   []any{},
		},
	})
}

func candCommunityStartupArgs(spec candCommunitySpec, port int, threads, ctxSize int64) []any {
	inp := spec.inputs
	raw := []string{"-m", inp.model.Path}
	for _, p := range config.ResolveModelCompanions(inp.model.Path).PLEPaths {
		raw = append(raw, "--ple", p)
	}
	raw = append(raw,
		"-ngl", spec.ngl,
		"-t", strconv.FormatInt(threads, 10), "-tb", strconv.FormatInt(threads, 10),
		"-c", strconv.FormatInt(ctxSize, 10), "-np", "1",
		"--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--reasoning", inp.reasoningMode, "--jinja",
	)
	raw = append(raw, spec.middleArgs...)
	raw = append(raw, "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0", "--slots")
	raw = append(raw, spec.trailingArgs...)
	out := make([]any, len(raw))
	for i, s := range raw {
		out[i] = s
	}
	return out
}

func candBuildCommunityConfig(spec candCommunitySpec) map[string]any {
	inp := spec.inputs
	threads, _ := strictInt(inp.selected["threads"])
	ctxSize, _ := strictInt(inp.selected["context_size"])
	minMem, _ := strictInt(inp.selected["min_available_memory_bytes"])
	minDisk, _ := strictInt(inp.selected["min_disk_bytes"])

	revision := inp.revision
	if revision == "" {
		revision = "local"
	}
	repo := inp.repo
	if repo == "" {
		repo = "local"
	}
	gen := map[string]any{
		"max_tokens":     int64(inp.maxTokens),
		"seed":           int64(42),
		"seed_support":   "supported",
		"reasoning_mode": inp.reasoningMode,
		"min_p":          float64(0.0),
		"repeat_penalty": float64(1.0),
		"stop":           []any{},
	}
	for k, v := range spec.generationOverrides {
		gen[k] = v
	}

	cond := map[string]any{
		"context_size":              ctxSize,
		"threads":                   threads,
		"threads_batch":             threads,
		"slots":                     int64(1),
		"cache_policy":              "disabled",
		"ac_online":                 true,
		"profile":                   "unknown",
		"governor":                  "unknown",
		"epp":                       "unknown",
		"allow_unknown_environment": true,
		"model_loaded":              true,
		"background_load":           spec.backgroundLoad,
	}
	if spec.environment != nil {
		for _, key := range []string{"profile", "macos_power_policy"} {
			if val, exists := spec.environment[key]; exists && val != nil {
				cond[key] = deepCopyAny(val)
			}
		}
	}

	defaults := config.ConfigDefaults()
	execSec := deepCopyMap(defaults["execution"])
	for k, v := range spec.executionOverrides {
		execSec[k] = v
	}
	telSec := deepCopyMap(defaults["telemetry"])
	if spec.serviceRSSRequired {
		telSec["service_rss_required"] = true
	}
	evSec := deepCopyMap(defaults["evidence"])
	if spec.evidenceOverride != nil {
		evSec = deepCopyMap(spec.evidenceOverride)
	}
	outSec := deepCopyMap(defaults["output"])
	outSec["root"] = inp.results
	outSec["min_available_memory_bytes"] = minMem
	outSec["min_disk_bytes"] = minDisk

	return map[string]any{
		"schema_version": int64(SchemaVersion),
		"bundle":         map[string]any{"path": inp.bundlePath, "version": inp.bundleVersion},
		"device":         map[string]any{"id": spec.deviceID, "client_position": "same_host_native"},
		"endpoint":       map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(inp.port), "server_pid": int64(1), "process_start_ticks": int64(1)},
		"engine": map[string]any{
			"adapter":                  PrismLlamaServerAdapter,
			"release":                  spec.release,
			"backend":                  strVal(inp.selected["mode"]),
			"binary_path":              inp.engine.Path,
			"binary_sha256":            inp.engine.SHA256,
			"runtime_library_manifest": spec.manifestPath,
			"startup_args":             candCommunityStartupArgs(spec, inp.port, threads, ctxSize),
		},
		"model": map[string]any{
			"display_name":    spec.displayName,
			"repo":            repo,
			"revision":        revision,
			"local_path":      inp.model.Path,
			"packing":         spec.packing,
			"template_path":   inp.templatePath,
			"template_sha256": evidence.SHA256Bytes(inp.templateRaw),
		},
		"generation": gen,
		"conditions": cond,
		"execution":  execSec,
		"telemetry":  telSec,
		"evidence":   evSec,
		"output":     outSec,
	}
}

func candApplyContextSpeedRecipe(cfg, metadata map[string]any, contextPtr *int) error {
	cases := config.ContextSpeedCases()
	if contextPtr == nil || cases[*contextPtr] == "" {
		return provisioning.NewPrepError("context_unsupported", 2, nil)
	}
	reqCtx := *contextPtr
	arch := strVal(metadata["general.architecture"])
	maximum, ok := strictInt(metadata[arch+".context_length"])
	if !ok || maximum <= 0 {
		return provisioning.NewPrepError("model_context_unsupported", 2, nil)
	}
	if maximum < int64(reqCtx) {
		return provisioning.NewPrepError("model_context_unsupported", 2, map[string]any{
			"requested_context_size": int64(reqCtx),
			"max_context_size":       maximum,
		})
	}
	cond := cfg["conditions"].(map[string]any)
	cond["context_size"] = int64(reqCtx)
	cond["slots"] = int64(1)
	cond["cache_policy"] = "disabled"
	cfg["generation"] = config.ContextSpeedGeneration()

	execSec := cfg["execution"].(map[string]any)
	execSec["repeats"] = int64(1)
	execSec["concurrency"] = int64(1)
	execSec["warmup_count"] = int64(0)
	execSec["order"] = "fixed"
	execSec["require_fresh_process"] = false

	eng := cfg["engine"].(map[string]any)
	args, _ := stringSliceFromAny(eng["startup_args"])
	ctxStr := strconv.Itoa(reqCtx)
	replaced := engines.ReplaceStartupArguments(args, map[string]string{"-c": ctxStr, "--ctx-size": ctxStr})
	argsAny := make([]any, len(replaced))
	for i, a := range replaced {
		argsAny[i] = a
	}
	eng["startup_args"] = argsAny
	return nil
}

func candVerifyContextSpeedExperiment(cfg, bundle map[string]any) error {
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return err
	}
	cond := cfg["conditions"].(map[string]any)
	ctxVal, ok := strictInt(cond["context_size"])
	caseID, supported := config.ContextSpeedCases()[int(ctxVal)]
	if !ok || !supported {
		return &evidence.ContractError{Field: "context_speed.profile", Reason: "context_unsupported"}
	}
	gen := cfg["generation"].(map[string]any)
	workload := map[string]any{
		"workload_id":          "context-speed",
		"purpose":              "performance",
		"repeats":              int64(5),
		"output_mode":          "strict_fixed_length",
		"protocol":             map[string]any{"kind": "fixed", "case_ids": []any{caseID}},
		"input_target_tokens":  nil,
		"output_budget_tokens": gen["max_tokens"],
	}
	_, err := config.ClassifyWorkloadInputs(workload, cfg, bundle, config.ContextSpeedProfile)
	return err
}
