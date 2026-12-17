package preparation

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

// ContextSpeedCandidateOptions configures CreateContextSpeedCandidate for matrix
// and automated prism_llama_server_v1 context-speed trials on Darwin/arm64,
// Linux/x64, and Windows/x64.
type ContextSpeedCandidateOptions struct {
	EnginePath     string
	RuntimeReceipt string
	ModelPath      string
	ContextSize    int
	Port           int
	OutDir         string
	ResultsDir     string
	GPULayers      *int
	ExtraArgs      []string

	// Optional platform/test overrides (zero values use live host probes).
	System        string
	Arch          string
	DarwinNoMetal *bool
	EnvSnapshot   func(ctx context.Context) (map[string]any, error)
	HardwareProbe func(ctx context.Context, diskPath string) (map[string]any, error)
	NVIDIAProbe   func(ctx context.Context) map[string]any
	VersionProbe  func(ctx context.Context, exe string, timeout time.Duration) (string, string, error)
}

// ContextSpeedCandidateResult summarizes a newly created context-speed candidate.
type ContextSpeedCandidateResult struct {
	CandidatePath string
	OutDir        string
	EnginePath    string
	Backend       string
	StartupArgs   []string
	Details       map[string]any
}

type csPlatformDefaults struct {
	backend  string
	ngl      string
	gpuIndex int
	threads  int
	minMem   int64
	minDisk  int64
	envSnap  map[string]any
}

// CreateContextSpeedCandidate builds and atomically writes an unbound
// prism_llama_server_v1 candidate for zh-context-speed with group gpu_layers and
// variant extra_args deduplicated in place (and never injecting --alias).
func CreateContextSpeedCandidate(
	ctx context.Context,
	opts ContextSpeedCandidateOptions,
) (*ContextSpeedCandidateResult, error) {
	if err := candCheckCtx(ctx); err != nil {
		return nil, err
	}
	plat, err := candRequirePlatform(
		CreateCandidateOptions{System: opts.System, Arch: opts.Arch},
		provisioning.PlatformPair{System: "Darwin", Arch: "arm64"},
		provisioning.PlatformPair{System: "Linux", Arch: "x64"},
		provisioning.PlatformPair{System: "Windows", Arch: "x64"},
	)
	if err != nil {
		return nil, err
	}
	if _, supported := config.ContextSpeedCases()[opts.ContextSize]; !supported {
		return nil, provisioning.NewPrepError("context_unsupported", 2, nil)
	}
	port, err := validatePort(&opts.Port)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.ModelPath) == "" || strings.TrimSpace(opts.OutDir) == "" || strings.TrimSpace(opts.ResultsDir) == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}

	engineBin, err := resolveContextSpeedEngineBinary(opts.EnginePath, opts.RuntimeReceipt)
	if err != nil {
		return nil, err
	}
	engineID, err := config.HashFile(ctx, engineBin, "")
	if err != nil {
		return nil, wrapPrepError(err)
	}
	modelID, err := candStatIdentity(opts.ModelPath)
	if err != nil {
		return nil, wrapPrepError(err)
	}
	resultsDir, err := evidence.ResolvePath(opts.ResultsDir)
	if err != nil {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	inputs := []string{opts.EnginePath, opts.RuntimeReceipt, engineID.Path, modelID.Path}
	outPath, err := candValidateNewPath(opts.OutDir, inputs)
	if err != nil {
		return nil, err
	}
	if isRelativeTo(resultsDir, outPath) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}

	metadata, templateRaw, err := candReadGGUFTemplate(modelID.Path)
	if err != nil {
		return nil, err
	}
	if err := checkContextSpeedModelCapacity(metadata, opts.ContextSize); err != nil {
		return nil, err
	}
	_, bundleRaw, bundleDoc, err := candResolveRegisteredBundle(bundles.ContextSpeedBundleID)
	if err != nil {
		return nil, err
	}
	libMap, err := collectContextSpeedLibraries(ctx, engineID, plat.System)
	if err != nil {
		return nil, err
	}
	release := resolveContextSpeedEngineRelease(ctx, engineID.Path, opts.VersionProbe)
	defs := resolveContextSpeedPlatformDefaults(ctx, engineID.Path, modelID.Path, resultsDir, plat.System, opts)

	baseArgs := buildContextSpeedBaseStartupArgs(modelID.Path, defs, opts.ContextSize, port)
	mergedArgs, err := MergeContextSpeedStartupArgs(baseArgs, opts.GPULayers, opts.ExtraArgs)
	if err != nil {
		return nil, provisioning.NewPrepError(err.Error(), 2, nil)
	}
	backend, mergedArgs, threads, threadsBatch, err := reconcileContextSpeedMergedArgs(
		defs.backend, defs.threads, mergedArgs, opts.ExtraArgs,
	)
	if err != nil {
		return nil, err
	}

	bundlePath := filepath.Join(outPath, bundles.ContextSpeedBundleID+".json")
	templatePath := filepath.Join(outPath, "chat-template.jinja")
	manifestPath := filepath.Join(outPath, "engine-sha256.json")
	cfg := assembleContextSpeedConfig(csConfigBuild{
		system:       plat.System,
		backend:      backend,
		release:      release,
		engineID:     engineID,
		modelID:      modelID,
		metadata:     metadata,
		templatePath: templatePath,
		templateSHA:  evidence.SHA256Bytes(templateRaw),
		manifestPath: manifestPath,
		bundlePath:   bundlePath,
		bundleVer:    strVal(bundleDoc["version"]),
		resultsDir:   resultsDir,
		port:         port,
		contextSize:  opts.ContextSize,
		threads:      threads,
		threadsBatch: threadsBatch,
		minMem:       defs.minMem,
		minDisk:      defs.minDisk,
		envSnap:      defs.envSnap,
		startupArgs:  mergedArgs,
	})
	if err := ValidateContextSpeedStartupArgs(mergedArgs, opts.ContextSize, backend); err != nil {
		return nil, err
	}
	if err := candVerifyContextSpeedExperiment(cfg, bundleDoc); err != nil {
		return nil, err
	}
	return writeContextSpeedCandidateDir(
		ctx, opts.OutDir, inputs, cfg, bundleRaw, templateRaw, templatePath,
		manifestPath, bundlePath, resultsDir, libMap, engineID, modelID, backend, mergedArgs,
	)
}

func resolveContextSpeedEngineBinary(enginePath, runtimeReceipt string) (string, error) {
	rec := strings.TrimSpace(runtimeReceipt)
	if rec != "" {
		return engineBinaryFromReceiptFile(rec)
	}
	raw := strings.TrimSpace(enginePath)
	if raw == "" {
		return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
	}
	if filepath.Base(raw) == "runtime-receipt.json" && isRegularFile(raw) {
		return engineBinaryFromReceiptFile(raw)
	}
	if filepath.Base(raw) == "installation.json" && isRegularFile(raw) {
		return engineBinaryFromInstallationFile(raw)
	}
	if isDir(raw) {
		if inst := filepath.Join(raw, "installation.json"); isRegularFile(inst) {
			return engineBinaryFromInstallationFile(inst)
		}
		if r := filepath.Join(raw, "runtime-receipt.json"); isRegularFile(r) {
			return engineBinaryFromReceiptFile(r)
		}
		if bin := ResolveEngineDirBinary(raw); bin != "" {
			return evidence.ResolvePathStrict(bin)
		}
		return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
	}
	if isRegularFile(raw) {
		return evidence.ResolvePathStrict(raw)
	}
	return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
}

func engineBinaryFromInstallationFile(instPath string) (string, error) {
	parsed, err := readStrictJSON(instPath, "invalid_input")
	if err != nil {
		return "", err
	}
	doc, ok := parsed.(map[string]any)
	if !ok || doc == nil {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if fam := strings.ToLower(strings.TrimSpace(strVal(doc["family"]))); fam != "" && fam != "llama-cpp" {
		return "", provisioning.NewPrepError("context_speed_requires_llama_cpp", 2, nil)
	}
	exe := strings.TrimSpace(strVal(doc["executable"]))
	if exe == "" {
		return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
	}
	return evidence.ResolvePathStrict(exe)
}

func engineBinaryFromReceiptFile(receiptPath string) (string, error) {
	parsed, err := readStrictJSON(receiptPath, "runtime_receipt_invalid")
	if err != nil {
		return "", err
	}
	doc, ok := parsed.(map[string]any)
	if !ok || doc == nil {
		return "", provisioning.NewPrepError("runtime_receipt_invalid", 2, nil)
	}
	rel := strings.TrimSpace(strVal(doc["engine_binary"]))
	if rel == "" {
		return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
	}
	return evidence.ResolvePathStrict(filepath.Join(filepath.Dir(receiptPath), filepath.FromSlash(rel)))
}

func checkContextSpeedModelCapacity(metadata map[string]any, reqCtx int) error {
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
	return nil
}

func collectContextSpeedLibraries(
	ctx context.Context, engineID config.FileIdentity, system string,
) (map[string]string, error) {
	dir := filepath.Dir(engineID.Path)
	out := map[string]string{filepath.Base(engineID.Path): engineID.SHA256}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	pattern, caseInsensitive := "*.so*", false
	if system == "Darwin" {
		pattern = "*.dylib"
	} else if system == "Windows" {
		pattern, caseInsensitive = "*.dll", true
	}
	var names []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		candidate := ent.Name()
		pat := pattern
		if caseInsensitive {
			candidate, pat = strings.ToLower(candidate), strings.ToLower(pat)
		}
		if ok, _ := filepath.Match(pat, candidate); ok {
			names = append(names, ent.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := candCheckCtx(ctx); err != nil {
			return nil, err
		}
		full := filepath.Join(dir, name)
		resolved, rErr := evidence.ResolvePathStrict(full)
		if rErr != nil {
			continue
		}
		if info, sErr := os.Stat(resolved); sErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if id, hErr := config.HashFile(ctx, full, ""); hErr == nil {
			out[name] = id.SHA256
		}
	}
	return out, nil
}
