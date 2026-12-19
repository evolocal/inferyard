package preparation

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

type csConfigBuild struct {
	system       string
	backend      string
	release      string
	engineID     config.FileIdentity
	modelID      config.FileIdentity
	metadata     map[string]any
	templatePath string
	templateSHA  string
	manifestPath string
	bundlePath   string
	bundleVer    string
	resultsDir   string
	port         int
	contextSize  int
	threads      int64
	threadsBatch int64
	minMem       int64
	minDisk      int64
	envSnap      map[string]any
	startupArgs  []string
}

func resolveContextSpeedEngineRelease(
	ctx context.Context, engineBin string, versionProbe func(context.Context, string, time.Duration) (string, string, error),
) string {
	stdout, stderr, err := candQueryLlamaVersion(ctx, engineBin, candLlamaServerVerRe, CreateCandidateOptions{
		VersionProbe: versionProbe,
	})
	if err == nil {
		if rel, rErr := candResolveLlamaServerRelease(stdout, stderr); rErr == nil && rel != "" {
			return rel
		}
	}
	return engines.Release
}

func resolveContextSpeedPlatformDefaults(
	ctx context.Context, engineBin, modelPath, resultsDir, system string, opts ContextSpeedCandidateOptions,
) csPlatformDefaults {
	defs := csPlatformDefaults{
		threads: max(1, runtime.NumCPU()/2),
		minMem:  platforms.MinAvailableMemoryBytes,
		minDisk: 5 << 30,
	}
	candOpts := CreateCandidateOptions{
		HardwareProbe: opts.HardwareProbe,
		EnvSnapshot:   opts.EnvSnapshot,
	}
	if rec, err := candRecommendModel(ctx, modelPath, resultsDir, candOpts); err == nil {
		if sel, ok := rec["selected"].(map[string]any); ok && sel != nil {
			if t, okT := strictInt(sel["threads"]); okT && t > 0 {
				defs.threads = int(t)
			}
			if m, okM := strictInt(sel["min_available_memory_bytes"]); okM && m > 0 {
				defs.minMem = m
			}
			if d, okD := strictInt(sel["min_disk_bytes"]); okD && d > 0 {
				defs.minDisk = d
			}
			if g, okG := strictInt(sel["gpu_index"]); okG && g >= 0 {
				defs.gpuIndex = int(g)
			}
		}
	}
	defs.envSnap = candEnvironmentSnapshot(ctx, candOpts)

	bundled := llamaCppBundledBackends(engineBin, system)
	if system == "Darwin" {
		if (bundled != nil && !bundled["metal"]) || darwinConfirmedNoMetal(ctx, system, opts.DarwinNoMetal) {
			defs.backend, defs.ngl = "cpu", "0"
		} else {
			defs.backend, defs.ngl = "metal", "99"
		}
		return defs
	}
	nvProbe := opts.NVIDIAProbe
	if nvProbe == nil {
		nvProbe = platforms.NVIDIASnapshot
	}
	if (bundled == nil || bundled["cuda"]) && strVal(nvProbe(ctx)["status"]) == "observed" {
		defs.backend, defs.ngl = "cuda", "999"
	} else {
		defs.backend, defs.ngl = "cpu", "0"
	}
	return defs
}

func buildContextSpeedBaseStartupArgs(modelPath string, defs csPlatformDefaults, ctxSize, port int) []string {
	raw := []string{"-m", modelPath}
	for _, p := range config.ResolveModelCompanions(modelPath).PLEPaths {
		raw = append(raw, "--ple", p)
	}
	raw = append(raw,
		"-ngl", defs.ngl,
		"-t", strconv.Itoa(defs.threads),
		"-tb", strconv.Itoa(defs.threads),
		"-c", strconv.Itoa(ctxSize),
		"-np", "1",
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--reasoning", "off",
		"--jinja",
		"--chat-template-kwargs", `{"enable_thinking":false}`,
		"--no-cache-prompt",
		"--no-cache-idle-slots",
		"--cache-ram", "0",
		"--slots",
	)
	if defs.backend == "cuda" {
		raw = append(raw, "--device", "CUDA"+strconv.Itoa(defs.gpuIndex))
	}
	return raw
}

func reconcileContextSpeedMergedArgs(
	backend string, defaultThreads int, mergedArgs, extraArgs []string,
) (string, []string, int64, int64, error) {
	effBackend := backend
	outArgs := append([]string(nil), mergedArgs...)
	if ngl, ok := startupOptionValue(outArgs, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}); ok && ngl == "0" {
		effBackend = "cpu"
		if _, explicitDev := startupOptionValue(extraArgs, []string{"--device"}); !explicitDev {
			outArgs = removeStartupOption(outArgs, []string{"--device"})
		}
	}
	threads := int64(defaultThreads)
	if rawT, ok := startupOptionValue(outArgs, []string{"-t", "--threads"}); ok {
		n, err := strconv.ParseInt(rawT, 10, 64)
		if err != nil || n <= 0 {
			return "", nil, 0, 0, errors.New("startup_recipe_mismatch")
		}
		threads = n
	}
	threadsBatch := threads
	if rawTB, ok := startupOptionValue(outArgs, []string{"-tb", "--threads-batch"}); ok {
		n, err := strconv.ParseInt(rawTB, 10, 64)
		if err != nil || n <= 0 {
			return "", nil, 0, 0, errors.New("startup_recipe_mismatch")
		}
		threadsBatch = n
	}
	return effBackend, outArgs, threads, threadsBatch, nil
}

func assembleContextSpeedConfig(b csConfigBuild) map[string]any {
	defaults := config.ConfigDefaults()
	execSec := deepCopyMap(defaults["execution"])
	execSec["repeats"] = int64(1)
	execSec["concurrency"] = int64(1)
	execSec["warmup_count"] = int64(0)
	execSec["order"] = "fixed"
	execSec["require_fresh_process"] = false
	telSec := deepCopyMap(defaults["telemetry"])
	evSec := deepCopyMap(defaults["evidence"])
	outSec := deepCopyMap(defaults["output"])
	outSec["root"] = b.resultsDir
	outSec["min_available_memory_bytes"] = b.minMem
	outSec["min_disk_bytes"] = b.minDisk

	deviceID := "LAB-MACOS-001"
	if b.system == "Linux" {
		deviceID = "LAB-LINUX-001"
	} else if b.system == "Windows" {
		deviceID = "LAB-WINDOWS-001"
		if b.backend == "cuda" {
			deviceID = "LAB-WINDOWS-GPU-001"
		}
	}
	displayName := strVal(b.metadata["general.name"])
	if displayName == "" {
		displayName = pathStem(b.modelID.Path)
	}
	packing := "GGUF"
	if ft, ok := strictInt(b.metadata["general.file_type"]); ok {
		if mapped, hit := candGGUFPacking[ft]; hit {
			packing = mapped
		}
	}
	argsAny := make([]any, len(b.startupArgs))
	for i, a := range b.startupArgs {
		argsAny[i] = a
	}

	return map[string]any{
		"schema_version": int64(SchemaVersion),
		"bundle":         map[string]any{"path": b.bundlePath, "version": b.bundleVer},
		"device":         map[string]any{"id": deviceID, "client_position": "same_host_native"},
		"endpoint": map[string]any{
			"url":                 "http://127.0.0.1:" + strconv.Itoa(b.port),
			"server_pid":          int64(1),
			"process_start_ticks": int64(1),
		},
		"engine": map[string]any{
			"adapter":                  PrismLlamaServerAdapter,
			"release":                  b.release,
			"backend":                  b.backend,
			"binary_path":              b.engineID.Path,
			"binary_sha256":            b.engineID.SHA256,
			"runtime_library_manifest": b.manifestPath,
			"startup_args":             argsAny,
		},
		"model": map[string]any{
			"display_name":    displayName,
			"repo":            "local",
			"revision":        "local",
			"local_path":      b.modelID.Path,
			"packing":         packing,
			"template_path":   b.templatePath,
			"template_sha256": b.templateSHA,
		},
		"generation": config.ContextSpeedGeneration(),
		"conditions": buildContextSpeedConditions(b),
		"execution":  execSec,
		"telemetry":  telSec,
		"evidence":   evSec,
		"output":     outSec,
	}
}

func buildContextSpeedConditions(b csConfigBuild) map[string]any {
	cond := map[string]any{
		"context_size":              int64(b.contextSize),
		"threads":                   b.threads,
		"threads_batch":             b.threadsBatch,
		"slots":                     int64(1),
		"cache_policy":              "disabled",
		"ac_online":                 true,
		"profile":                   "unknown",
		"governor":                  "unknown",
		"epp":                       "unknown",
		"allow_unknown_environment": true,
		"model_loaded":              true,
		"background_load":           b.system + " matrix context-speed run",
	}
	if b.system == "Linux" {
		hasAC, acVal := false, true
		if b.envSnap != nil {
			if ac, ok := b.envSnap["ac_online"].(bool); ok {
				hasAC, acVal = true, ac
			}
		}
		cond["ac_online"] = acVal
		obsCount := 0
		for _, k := range []string{"profile", "governor"} {
			if v := strings.TrimSpace(strVal(b.envSnap[k])); v != "" {
				cond[k] = v
				obsCount++
			}
		}
		if !hasAC || obsCount != 2 {
			cond["environment_admission"] = map[string]any{
				"definition":      "environment-admission.v2",
				"required_fields": []any{},
			}
		}
		if epp := strings.TrimSpace(strVal(b.envSnap["epp"])); epp != "" {
			cond["epp"] = epp
			cond["require_epp_match"] = true
		} else {
			cond["epp"] = "unknown"
			cond["require_epp_match"] = false
		}
		return cond
	}
	if b.envSnap != nil {
		for _, key := range []string{"profile", "macos_power_policy"} {
			if val, exists := b.envSnap[key]; exists && val != nil {
				cond[key] = deepCopyAny(val)
			}
		}
	}
	return cond
}

func writeContextSpeedCandidateDir(
	ctx context.Context, rawOut string, inputs []string, cfg map[string]any,
	bundleRaw, templateRaw []byte, templatePath, manifestPath, bundlePath, resultsDir string,
	libMap map[string]string, engineID, modelID config.FileIdentity, backend string, mergedArgs []string,
) (*ContextSpeedCandidateResult, error) {
	outDir, err := candOpenNewDir(rawOut, inputs)
	if err != nil {
		return nil, err
	}
	defer outDir.close()

	if _, err := outDir.writeFile(bundles.ContextSpeedBundleID+".json", bundleRaw); err != nil {
		return nil, err
	}
	if _, err := outDir.writeFile("chat-template.jinja", templateRaw); err != nil {
		return nil, err
	}
	tplRec, err := config.HashFile(ctx, templatePath, "")
	if err != nil || tplRec.SHA256 != evidence.SHA256Bytes(templateRaw) {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if _, err := outDir.writeJSON("engine-sha256.json", libMap); err != nil {
		return nil, err
	}
	candidatePath := filepath.Join(outDir.path, "candidate.toml")
	if err := config.WriteVerifiedTOML(candidatePath, cfg); err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if err := outDir.verifyIdentity(); err != nil {
		return nil, err
	}
	details := candBaseDetails(outDir.path)
	details["candidate"] = candidatePath
	details["template"] = templatePath
	details["runtime_library_manifest"] = manifestPath
	details["bundle"] = bundlePath
	details["results"] = resultsDir
	details["model"] = modelID.Path
	details["engine_sha256"] = engineID.SHA256
	details["mode"] = backend
	details["preparation"] = filepath.Join(outDir.path, "preparation.json")
	details["description"] = config.DescribeLegacyConfig(cfg)
	finished, err := outDir.finish("preparation.json", "config_candidate.v1", details)
	if err != nil {
		return nil, err
	}
	return &ContextSpeedCandidateResult{
		CandidatePath: candidatePath,
		OutDir:        outDir.path,
		EnginePath:    engineID.Path,
		Backend:       backend,
		StartupArgs:   append([]string(nil), mergedArgs...),
		Details:       finished,
	}, nil
}
