package preparation

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/text/cases"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

type csOptGroup struct {
	canonical string
	names     []string
}

var (
	candGGUFPacking       = map[int64]string{15: "Q4_K_M", 7: "Q8_0", 0: "F32", 1: "F16"}
	candVersionPatternRe  = regexp.MustCompile(`\b10743\b.*\badfffbe(?:41)?\b`)
	candPrismReleaseRe    = regexp.MustCompile(`\b(prism-b\d+-[0-9a-f]{7,40})\b`)
	candUpstreamVersionRe = regexp.MustCompile(`\bversion:\s*(\d+)\s*\(([0-9a-f]{7,40})\)`)
	candBuildCommitRe     = regexp.MustCompile(`\(\s*build\s+(\d+)\s*,\s*commit\s+([0-9a-f]{7,40})\s*\)`)
	candBuildTagRe        = regexp.MustCompile(`\b(b\d+-[0-9a-f]{7,40})\b`)
	candLlamaServerVerRe  = regexp.MustCompile(`(?:\b10743\b.*\badfffbe(?:41)?\b|\bprism-b\d+-[0-9a-f]{7,40}\b|\bversion:\s*\d+\s*\([0-9a-f]{7,40}\)|\(\s*build\s+\d+\s*,\s*commit\s+[0-9a-f]{7,40}\s*\)|\bb\d+-[0-9a-f]{7,40}\b)`)
	candBudgetKeys        = []string{"total_seconds", "read_seconds", "cleanup_seconds", "max_bytes"}
	candCompanionKeys     = []string{"role", "path", "platform", "repository", "revision", "remote_path", "bytes", "sha256"}
	candShardEntryKeys    = []string{"path", "sha256", "size"}

	csFixedVariantOpts = map[string]bool{
		"-m": true, "--model": true, "-c": true, "--ctx-size": true, "-np": true, "--parallel": true,
		"--reasoning": true, "--host": true, "-H": true, "--port": true, "-p": true,
		"--cache-ram": true, "-cram": true, "--chat-template-kwargs": true, "--alias": true, "-a": true,
	}
	csTunableValuedGroups = []csOptGroup{
		{"-ngl", []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}},
		{"-t", []string{"-t", "--threads"}}, {"-tb", []string{"-tb", "--threads-batch"}},
		{"-b", []string{"-b", "--batch-size"}}, {"-ub", []string{"-ub", "--ubatch-size"}},
		{"-fa", []string{"-fa", "--flash-attn"}}, {"-ctk", []string{"-ctk", "--cache-type-k"}},
		{"-ctv", []string{"-ctv", "--cache-type-v"}}, {"--device", []string{"--device"}},
		{"--log-verbosity", []string{"--log-verbosity"}}, {"--ple", []string{"--ple"}},
	}
	csTunableBoolFlags = map[string]bool{
		"--no-webui": true, "--jinja": true, "--no-cache-prompt": true, "--no-cache-idle-slots": true,
		"--slots": true, "--no-mmap": true, "--mlock": true, "--no-warmup": true, "--no-context-shift": true, "--metrics": true,
	}
	csBundleOnce sync.Once
	csBundleDoc  map[string]any
	csBundleErr  error
)

func candStatIdentity(rawPath string) (config.FileIdentity, error) {
	info, err := os.Stat(rawPath)
	if err != nil {
		return config.FileIdentity{}, err
	}
	if !info.Mode().IsRegular() {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePathStrict(rawPath)
	if err != nil {
		return config.FileIdentity{}, err
	}
	dev, ino, _ := platforms.FileDeviceInode(resolved)
	return config.FileIdentity{Path: resolved, Size: info.Size(), Device: dev, Inode: ino, MtimeNS: info.ModTime().UnixNano()}, nil
}

func candModeAllowed(system, mode string) bool {
	return mode == "cpu" || (system == "Darwin" && mode == "metal") || (system != "Darwin" && mode == "cuda")
}

func candGGUFPackingLabel(md map[string]any, modelPath string, isDarwin bool) string {
	if isDarwin {
		for _, m := range []string{"PTQ1_0", "PQ2_0"} {
			if strings.Contains(pathBaseRaw(modelPath), m) {
				return m
			}
		}
		return "GGUF"
	}
	if ft, ok := strictInt(md["general.file_type"]); ok && candGGUFPacking[ft] != "" {
		return candGGUFPacking[ft]
	}
	return "GGUF"
}

func candExtractSelected(rec map[string]any, system string, checkMode bool) (map[string]any, error) {
	if rec == nil || strVal(rec["status"]) != "recommended" {
		return nil, provisioning.NewPrepError(firstNonEmpty(strVal(rec["reason"]), "device_preflight_blocked"), 2, nil)
	}
	sel, ok := asMap(rec["selected"])
	if !ok || (checkMode && !candModeAllowed(system, strVal(sel["mode"]))) {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	return deepCopyMap(sel), nil
}

func candPrismConditions(ctxSize, threads, threadsBatch int64, bgLoad string, env map[string]any, system string, linuxCS bool) map[string]any {
	cond := map[string]any{
		"context_size": ctxSize, "threads": threads, "threads_batch": threadsBatch, "slots": int64(1),
		"cache_policy": "disabled", "ac_online": true, "profile": "unknown", "governor": "unknown",
		"epp": "unknown", "allow_unknown_environment": true, "model_loaded": true, "background_load": bgLoad,
	}
	if linuxCS && system == "Linux" {
		acVal, hasAC := env["ac_online"].(bool)
		if !hasAC {
			acVal = true
		}
		cond["ac_online"], cond["require_epp_match"] = acVal, false
		obs := 0
		for _, k := range []string{"profile", "governor"} {
			if v := strings.TrimSpace(strVal(env[k])); v != "" {
				cond[k], obs = v, obs+1
			}
		}
		if !hasAC || obs != 2 {
			cond["environment_admission"] = map[string]any{"definition": "environment-admission.v2", "required_fields": []any{}}
		}
		if epp := strings.TrimSpace(strVal(env["epp"])); epp != "" {
			cond["epp"], cond["require_epp_match"] = epp, true
		}
	} else if env != nil {
		for _, k := range []string{"profile", "macos_power_policy"} {
			if val := env[k]; val != nil {
				cond[k] = deepCopyAny(val)
			}
		}
	}
	return cond
}

func candCollectSharedLibraries(ctx context.Context, engineID config.FileIdentity, system string, strictDarwin bool) (map[string]string, error) {
	engDir, engName := filepath.Dir(engineID.Path), filepath.Base(engineID.Path)
	out, pat := map[string]string{engName: engineID.SHA256}, firstNonEmpty(map[string]string{"Darwin": "*.dylib", "Windows": "*.dll"}[system], "*.so*")
	matched := listMatchingDirNames(engDir, pat, system == "Windows")
	sort.Strings(matched)
	folder, seen := cases.Fold(), map[string]bool{cases.Fold().String(engName): true}
	for _, name := range matched {
		if err := checkCtx(ctx); err != nil {
			return nil, err
		}
		full := filepath.Join(engDir, name)
		resolved, err := evidence.ResolvePathStrict(full)
		var info os.FileInfo
		if err == nil {
			info, err = os.Stat(resolved)
		}
		if err != nil {
			if !strictDarwin {
				continue
			}
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "too many levels of symbolic links") {
				return nil, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
			}
			return nil, err
		}
		folded := folder.String(name)
		if !info.Mode().IsRegular() || (strictDarwin && (!fileio.IsWithinRoot(resolved, engDir) || seen[folded])) {
			if strictDarwin {
				return nil, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
			}
			continue
		}
		if id, hErr := config.HashFile(ctx, full, ""); hErr == nil {
			seen[folded], out[name] = true, id.SHA256
		} else if strictDarwin {
			return nil, wrapPrepError(hErr)
		}
	}
	return out, nil
}

func candBuildLlamaCommunityArgs(modelPath, ngl string, threads, ctxSize int64, port int, reasoningMode string, middleArgs, trailingArgs []string) []string {
	raw := []string{"-m", modelPath}
	for _, p := range config.ResolveModelCompanions(modelPath).PLEPaths {
		raw = append(raw, "--ple", p)
	}
	raw = append(raw,
		"-ngl", ngl, "-t", strconv.FormatInt(threads, 10), "-tb", strconv.FormatInt(threads, 10),
		"-c", strconv.FormatInt(ctxSize, 10), "-np", "1",
		"--host", "127.0.0.1", "--port", strconv.Itoa(port), "--reasoning", reasoningMode, "--jinja",
	)
	return append(append(append(raw, middleArgs...), "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0", "--slots"), trailingArgs...)
}

type prismConfigParams struct {
	bundlePath, bundleVer, deviceID, release, backend, manifestPath, displayName, repo, revision, packing, templatePath, templateSHA, resultsDir string
	port                                                                                                                                         int
	minMem, minDisk                                                                                                                              int64
	engineID, modelID                                                                                                                            config.FileIdentity
	startupArgs                                                                                                                                  []string
	generation, conditions, execOverrides, evOverride                                                                                            map[string]any
	serviceRSSRequired                                                                                                                           bool
}

func buildPrismCandidateConfig(p prismConfigParams) map[string]any {
	defaults := config.ConfigDefaults()
	execSec, telSec, evSec, outSec := deepCopyMap(defaults["execution"]), deepCopyMap(defaults["telemetry"]), deepCopyMap(defaults["evidence"]), deepCopyMap(defaults["output"])
	for k, v := range p.execOverrides {
		execSec[k] = v
	}
	if p.serviceRSSRequired {
		telSec["service_rss_required"] = true
	}
	if p.evOverride != nil {
		evSec = p.evOverride
	}
	outSec["root"], outSec["min_available_memory_bytes"], outSec["min_disk_bytes"] = p.resultsDir, p.minMem, p.minDisk
	return map[string]any{
		"schema_version": int64(SchemaVersion),
		"bundle":         map[string]any{"path": p.bundlePath, "version": p.bundleVer},
		"device":         map[string]any{"id": p.deviceID, "client_position": "same_host_native"},
		"endpoint":       map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(p.port), "server_pid": int64(1), "process_start_ticks": int64(1)},
		"engine": map[string]any{
			"adapter": PrismLlamaServerAdapter, "release": p.release, "backend": p.backend,
			"binary_path": p.engineID.Path, "binary_sha256": p.engineID.SHA256,
			"runtime_library_manifest": p.manifestPath, "startup_args": stringsToAny(p.startupArgs),
		},
		"model": map[string]any{
			"display_name": p.displayName, "repo": firstNonEmpty(p.repo, "local"), "revision": firstNonEmpty(p.revision, "local"),
			"local_path": p.modelID.Path, "packing": p.packing, "template_path": p.templatePath, "template_sha256": p.templateSHA,
		},
		"generation": p.generation, "conditions": p.conditions,
		"execution": execSec, "telemetry": telSec, "evidence": evSec, "output": outSec,
	}
}

func checkGGUFContextCapacity(metadata map[string]any, reqCtx int) error {
	if maximum := ggufMaxContext(metadata); maximum <= 0 {
		return provisioning.NewPrepError("model_context_unsupported", 2, nil)
	} else if maximum < int64(reqCtx) {
		return provisioning.NewPrepError("model_context_unsupported", 2, map[string]any{"requested_context_size": int64(reqCtx), "max_context_size": maximum})
	}
	return nil
}

func classifyContextSpeed(cfg, bundle map[string]any, caseID string) error {
	gen, _ := asMap(cfg["generation"])
	_, err := config.ClassifyWorkloadInputs(map[string]any{
		"workload_id": "context-speed", "purpose": "performance", "repeats": int64(5),
		"output_mode": config.FixedOutputMode, "protocol": map[string]any{"kind": "fixed", "case_ids": []any{caseID}},
		"input_target_tokens": nil, "output_budget_tokens": gen["max_tokens"],
	}, cfg, bundle, config.ContextSpeedProfile)
	return err
}

func candVerifyContextSpeedExperiment(cfg, bundle map[string]any) error {
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return err
	}
	cond, _ := asMap(cfg["conditions"])
	ctxVal, ok := strictInt(cond["context_size"])
	caseID, supported := config.ContextSpeedCases()[int(ctxVal)]
	if !ok || !supported {
		return &evidence.ContractError{Field: "context_speed.profile", Reason: "context_unsupported"}
	}
	return classifyContextSpeed(cfg, bundle, caseID)
}

func candQueryLlamaRelease(ctx context.Context, enginePath string, pattern *regexp.Regexp, probe func(context.Context, string, time.Duration) (string, string, error)) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	const timeout = 30 * time.Second
	var stdout, stderr string
	var err error
	if probe != nil {
		stdout, stderr, err = probe(ctx, enginePath, timeout)
	} else {
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(runCtx, enginePath, "--version")
		cmd.Dir, cmd.WaitDelay = filepath.Dir(enginePath), 200*time.Millisecond
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
		err = cmd.Run()
		stdout, stderr = strings.ToValidUTF8(outBuf.String(), "\ufffd"), strings.ToValidUTF8(errBuf.String(), "\ufffd")
		if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return "", provisioning.NewPrepError("engine_version_query_failed", 4, map[string]any{"exit_code": nil, "timed_out": true})
			}
			if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
				return "", provisioning.NewPrepError("engine_version_query_failed", 4, map[string]any{"exit_code": exitErr.ExitCode()})
			}
		}
	}
	if err != nil {
		return "", err
	}
	if !pattern.MatchString(stdout + stderr) {
		return "", provisioning.NewPrepError("unsupported_engine_build_requires_adapter_validation", 2, nil)
	}
	if candVersionPatternRe.MatchString(stdout + stderr) {
		return engines.Release, nil
	}
	text := stdout + "\n" + stderr
	for _, re := range []*regexp.Regexp{candPrismReleaseRe, candUpstreamVersionRe, candBuildCommitRe, candBuildTagRe} {
		if m := re.FindStringSubmatch(text); m != nil {
			if len(m) == 3 {
				return "b" + m[1] + "-" + m[2], nil
			}
			return m[1], nil
		}
	}
	return "", provisioning.NewPrepError("unsupported_engine_build_requires_adapter_validation", 2, nil)
}

func candWritePrismCandidateDir(
	ctx context.Context, rawOut, preflight, bundleFileName, templatePath, manifestPath, bundlePath, results, mode string,
	inputs []string, cfg map[string]any, bundleRaw, templateRaw []byte, writeManifest bool, libraryMap map[string]string, engineID, modelID config.FileIdentity,
) (string, string, map[string]any, error) {
	outDir, err := openNewOutputDir(rawOut, inputs)
	if err != nil {
		return "", "", nil, err
	}
	defer outDir.close()
	if bundleRaw != nil {
		if err := outDir.writeFile(bundleFileName, bundleRaw); err != nil {
			return "", "", nil, err
		}
	}
	if err := outDir.writeFile("chat-template.jinja", templateRaw); err != nil {
		return "", "", nil, err
	}
	if tplRec, err := config.HashFile(ctx, templatePath, ""); err != nil || tplRec.SHA256 != evidence.SHA256Bytes(templateRaw) {
		return "", "", nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if writeManifest {
		if err := outDir.writeJSON("engine-sha256.json", libraryMap); err != nil {
			return "", "", nil, err
		}
	}
	candidatePath := filepath.Join(outDir.path, "candidate.toml")
	if err := config.WriteVerifiedTOML(candidatePath, cfg); err != nil {
		return "", "", nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	details := candBaseDetails(outDir.path)
	details["candidate"], details["template"], details["runtime_library_manifest"] = candidatePath, templatePath, manifestPath
	details["bundle"], details["results"], details["model"] = bundlePath, results, modelID.Path
	details["engine_sha256"], details["mode"] = engineID.SHA256, mode
	details["preparation"], details["description"] = filepath.Join(outDir.path, "preparation.json"), config.DescribeLegacyConfig(cfg)
	if resolvedPF, rErr := evidence.ResolvePath(preflight); preflight != "" && rErr == nil {
		details["device_preflight"] = resolvedPF
	}
	finished, err := outDir.finish("preparation.json", "config_candidate.v1", details)
	return candidatePath, outDir.path, finished, err
}

func candPreparePrismAssets(modelPath, rawOut, resultsRaw string, inputs []string) (config.FileIdentity, string, string, map[string]any, []byte, error) {
	modelID, err := candStatIdentity(modelPath)
	if err != nil {
		return config.FileIdentity{}, "", "", nil, nil, wrapPrepError(err)
	}
	outPath, err := validateNewOutPath(rawOut, append(append([]string(nil), inputs...), modelID.Path), true)
	if err != nil {
		return config.FileIdentity{}, "", "", nil, nil, err
	}
	resultsDir, err := candValidateResultsDir(resultsRaw, outPath)
	if err != nil {
		return config.FileIdentity{}, "", "", nil, nil, err
	}
	metadata, templateRaw, err := candReadGGUFTemplate(modelID.Path)
	return modelID, outPath, resultsDir, metadata, templateRaw, err
}

func candContextSpeedExecOverrides() map[string]any {
	return map[string]any{"repeats": int64(1), "concurrency": int64(1), "warmup_count": int64(0), "order": "fixed", "require_fresh_process": false}
}
func candTargetContextSize(opts CreateCandidateOptions) (int64, error) {
	if opts.ContextSize == nil {
		return 0, nil
	}
	if opts.Profile == "context-speed" && config.ContextSpeedCases()[*opts.ContextSize] == "" {
		return 0, provisioning.NewPrepError("context_unsupported", 2, nil)
	}
	return max(int64(0), int64(*opts.ContextSize)), nil
}

func candCheckModelsContextCapacity(models []map[string]any, preferredPath string, targetContext int64) error {
	if targetContext <= 0 {
		return nil
	}
	var available []map[string]any
	for _, m := range models {
		if strVal(m["status"]) != "available" || m["chat_template_available"] == false {
			continue
		}
		if preferredPath != "" && strVal(m["path"]) == preferredPath {
			available = []map[string]any{m}
			break
		}
		available = append(available, m)
	}
	if len(available) == 0 {
		return nil
	}
	bestMax := int64(0)
	for _, m := range available {
		maxCtx, ok := strictInt(m["context_length"])
		known := ok && maxCtx > 0
		if !known {
			if meta, _, err := candReadGGUFTemplate(strVal(m["path"])); err == nil {
				known, maxCtx = true, ggufMaxContext(meta)
			}
		}
		if !known || maxCtx >= targetContext {
			return nil
		}
		bestMax = max(bestMax, maxCtx)
	}
	var details map[string]any
	if bestMax > 0 {
		details = map[string]any{"requested_context_size": targetContext, "max_context_size": bestMax}
	}
	return provisioning.NewPrepError("model_context_unsupported", 2, details)
}

func candRecommendModel(ctx context.Context, modelPath, results string, opts CreateCandidateOptions) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hwProbe := opts.HardwareProbe
	if hwProbe == nil {
		hwProbe = platforms.HardwareSnapshot
	}
	hw, err := hwProbe(ctx, platforms.ExistingAncestor(results))
	if err != nil {
		return nil, err
	}
	models, err := platforms.DiscoverModels(ctx, []string{}, modelPath)
	if err != nil {
		return nil, err
	}
	targetCtx, err := candTargetContextSize(opts)
	if err != nil {
		return nil, err
	}
	if err := candCheckModelsContextCapacity(models, "", targetCtx); err != nil {
		return nil, err
	}
	return platforms.RecommendWithContext(hw, models, false, targetCtx), nil
}

func candSelectedPreflight(path, system string, targetContext int64) (map[string]any, error) {
	parsed, err := readStrictJSON(path, "invalid_input")
	report, ok := asMap(parsed)
	if err != nil || !ok {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if details, exists := report["details"]; exists {
		if report, ok = asMap(details); !ok {
			return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
		}
	}
	hw, ok := asMap(report["hardware"])
	if !ok || strVal(hw["platform"]) != system {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	rec, _ := asMap(report["recommendation"])
	if models := mapSliceFromAny(report["models"]); targetContext > 0 && len(models) > 0 {
		sel, _ := asMap(rec["selected"])
		pref := strVal(sel["model_path"])
		if err := candCheckModelsContextCapacity(models, pref, targetContext); err != nil {
			return nil, err
		}
		evalModels := models
		if idx := slices.IndexFunc(models, func(m map[string]any) bool { return pref != "" && strVal(m["path"]) == pref }); idx >= 0 {
			evalModels = []map[string]any{models[idx]}
		}
		rec = platforms.RecommendWithContext(hw, evalModels, false, targetContext)
	}
	sel, err := candExtractSelected(rec, system, false)
	if err != nil {
		return nil, err
	}
	if strVal(sel["model_path"]) == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	for _, k := range []string{"threads", "context_size", "min_available_memory_bytes", "min_disk_bytes"} {
		if v, okV := strictInt(sel[k]); !okV || v <= 0 {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	mode := strVal(sel["mode"])
	if !candModeAllowed(system, mode) {
		return nil, provisioning.NewPrepError("device_preflight_blocked", 2, nil)
	}
	if idx, okIdx := strictInt(sel["gpu_index"]); mode == "cuda" && (!okIdx || idx < 0) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return sel, nil
}

func candResolveCommunityInputs(opts CreateCandidateOptions, bundle string) (preflight, bundleOut, results string, err error) {
	if opts.Workspace == "" {
		if opts.Preflight == "" || opts.Results == "" || bundle == "" {
			return "", "", "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		return opts.Preflight, bundle, opts.Results, nil
	}
	ws, rErr := evidence.ResolvePathStrict(opts.Workspace)
	if rErr != nil {
		return "", "", "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
	}
	if !fileio.IsDir(ws) {
		return "", "", "", provisioning.NewPrepError("invalid_workspace", 2, nil)
	}
	provisioning.SyncWorkspaceBundles(ws)
	if parent, base := splitRawParentBase(bundle); bundle != "" && !filepath.IsAbs(bundle) && parent == "." && lowerSuffix(base) == "" {
		bundle = filepath.Join(ws, "bundles", base+".json")
	}
	if preflight = opts.Preflight; preflight == "" {
		root := filepath.Join(ws, "preflight")
		if info, sErr := os.Stat(root); errors.Is(sErr, os.ErrNotExist) {
			return "", "", "", provisioning.NewPrepError("device_preflight_missing", 2, nil)
		} else if sErr != nil || !info.IsDir() {
			return "", "", "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
		}
		bestMtime := int64(-1)
		checkPF := func(p string) {
			if st, sErr := os.Stat(p); sErr == nil {
				if mt := st.ModTime().UnixNano(); preflight == "" || mt > bestMtime || (mt == bestMtime && p > preflight) {
					preflight, bestMtime = p, mt
				}
			}
		}
		checkPF(filepath.Join(root, "device-preflight.json"))
		for _, ent := range readDirEntries(root) {
			checkPF(filepath.Join(root, ent.Name(), "device-preflight.json"))
		}
		if preflight == "" {
			return "", "", "", provisioning.NewPrepError("device_preflight_missing", 2, nil)
		}
	}
	for _, p := range []string{preflight, bundle} {
		if _, stErr := os.Stat(p); stErr != nil {
			return "", "", "", provisioning.NewPrepError("workspace_artifact_unreadable", 2, nil)
		}
		if _, jErr := readStrictJSON(p, "invalid_input"); jErr != nil {
			return "", "", "", jErr
		}
	}
	return preflight, bundle, firstNonEmpty(opts.Results, filepath.Join(ws, "results")), nil
}

// --- Model Source Record Verification ---

func candParsePinnedSource(platform, repo, rev, relPath string) (provisioning.ModelSource, bool) {
	host := map[string]string{"huggingface": "huggingface.co", "modelscope": "modelscope.cn"}[platform]
	if host == "" {
		return provisioning.ModelSource{}, false
	}
	parts := strings.Split(relPath, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	source, err := provisioning.ParseSource("https://" + host + "/" + repo + "/blob/" + rev + "/" + strings.Join(parts, "/"))
	return source, err == nil && source.Revision == rev
}

func candValidateManifestFiles(raw any, modelDir, primaryBase string, primarySize int64, isCompanion bool) ([]map[string]any, int64, string, bool) {
	list, ok := raw.([]any)
	minLen, keys, sizeKey, seen := 2, candShardEntryKeys, "size", map[string]bool{}
	if isCompanion {
		minLen, keys, sizeKey, seen[strings.ToLower(primaryBase)] = 1, candCompanionKeys, "bytes", true
	}
	if !ok || len(list) < minLen {
		return nil, 0, "", false
	}
	entries, sum, pSHA := make([]map[string]any, 0, len(list)), int64(0), ""
	for _, item := range list {
		m, okM := asMap(item)
		rel, sha := strVal(m["path"]), strVal(m["sha256"])
		sz, okSz := strictInt(m[sizeKey])
		info, sErr := os.Stat(filepath.Join(modelDir, rel))
		if !okM || !hasExactKeys(m, keys) || !config.IsSafeCompanionFilename(rel) || seen[strings.ToLower(rel)] ||
			!okSz || sz <= 0 || !sha256HexRe.MatchString(sha) || sErr != nil || !info.Mode().IsRegular() || info.Size() != sz {
			return nil, 0, "", false
		}
		if isCompanion {
			if strVal(m["role"]) != "ple" || !strings.HasSuffix(strings.ToLower(rel), ".gguf") {
				return nil, 0, "", false
			}
			if _, okS := candParsePinnedSource(strVal(m["platform"]), strVal(m["repository"]), strVal(m["revision"]), strVal(m["remote_path"])); !okS {
				return nil, 0, "", false
			}
		} else if rel == primaryBase {
			if sz != primarySize {
				return nil, 0, "", false
			}
			pSHA = sha
		}
		seen[strings.ToLower(rel)], sum = true, sum+sz
		entries = append(entries, map[string]any{"path": rel, "sha256": sha, "size": sz})
	}
	return entries, sum, pSHA, true
}

func candSourceDeclaration(recordPath string, model config.FileIdentity, repo, revision string) (string, string, error) {
	if recordPath == "" {
		return firstNonEmpty(repo, "local"), revision, nil
	}
	fail := func() (string, string, error) {
		return "", "", provisioning.NewPrepError("model_source_metadata_mismatch", 2, nil)
	}
	parsed, err := readStrictJSON(recordPath, "model_source_metadata_mismatch")
	rec, ok := asMap(parsed)
	if err != nil || !ok {
		return fail()
	}
	expected := []string{"definition", "parser", "platform", "repository", "revision", "path", "bytes", "sha256", "retrieved_at"}
	def, v3Kind := strVal(rec["definition"]), ""
	switch def {
	case provisioning.ModelSourceDefinitionV1:
		expected = append(expected, "metadata_sha256")
	case provisioning.ModelSourceDefinitionV2:
		expected = append(expected, "metadata_sha256", "acquisition_budget")
		bm, okB := asMap(rec["acquisition_budget"])
		maxBytes, okMB := strictInt(bm["max_bytes"])
		sz, okSz := strictInt(rec["bytes"])
		if !okB || !hasExactKeys(bm, candBudgetKeys) || !strictPositiveFloat(bm["total_seconds"]) ||
			!strictPositiveFloat(bm["read_seconds"]) || !strictPositiveFloat(bm["cleanup_seconds"]) ||
			!okMB || maxBytes <= 0 || maxBytes > 20*(1<<30) || !okSz || sz > maxBytes {
			return fail()
		}
	case provisioning.ModelSourceDefinitionV3:
		switch v3Kind = strVal(rec["kind"]); v3Kind {
		case "":
		case "gguf_bundle":
			expected = append(expected, "kind", "primary_sha256", "companions")
		case "gguf_sharded":
			expected = append(expected, "kind", "shards")
			for _, k := range []string{"companions", "primary_sha256"} {
				if _, has := rec[k]; has {
					expected = append(expected, k)
				}
			}
		default:
			return fail()
		}
	default:
		return fail()
	}
	source, okSrc := candParsePinnedSource(strVal(rec["platform"]), strVal(rec["repository"]), strVal(rec["revision"]), strVal(rec["path"]))
	recBytes, okBytes := strictInt(rec["bytes"])
	recSHA := strVal(rec["sha256"])
	if !hasExactKeys(rec, expected) || strVal(rec["parser"]) != provisioning.ModelSourceParser ||
		!okSrc || !okBytes || !model.Unchanged() || !sha256HexRe.MatchString(recSHA) ||
		(def != provisioning.ModelSourceDefinitionV3 && !sha256HexRe.MatchString(strVal(rec["metadata_sha256"]))) {
		return fail()
	}
	primaryBase, modelDir := source.Path[strings.LastIndexByte(source.Path, '/')+1:], filepath.Dir(model.Path)
	verifyManifest := func(entries []map[string]any) bool {
		sort.Slice(entries, func(i, j int) bool { return entries[i]["path"].(string) < entries[j]["path"].(string) })
		digest, dErr := canonicaljson.Digest(entries, true)
		return dErr == nil && digest == recSHA
	}
	switch v3Kind {
	case "gguf_bundle":
		pSHA := strVal(rec["primary_sha256"])
		compEntries, compSum, _, okC := candValidateManifestFiles(rec["companions"], modelDir, primaryBase, model.Size, true)
		if filepath.Base(model.Path) != primaryBase || !sha256HexRe.MatchString(pSHA) || (model.SHA256 != "" && pSHA != model.SHA256) ||
			!okC || recBytes != model.Size+compSum || !verifyManifest(append(compEntries, map[string]any{"path": primaryBase, "sha256": pSHA, "size": model.Size})) {
			return fail()
		}
	case "gguf_sharded":
		entries, sum, pSHA, okS := candValidateManifestFiles(rec["shards"], modelDir, primaryBase, model.Size, false)
		if filepath.Base(model.Path) != primaryBase || !okS || pSHA == "" || sum != recBytes || (model.SHA256 != "" && pSHA != model.SHA256) || !verifyManifest(entries) {
			return fail()
		}
		if dp, hasP := rec["primary_sha256"]; hasP && strVal(dp) != pSHA {
			return fail()
		}
		if rc, hasC := rec["companions"]; hasC {
			if _, _, _, okC := candValidateManifestFiles(rc, modelDir, primaryBase, model.Size, true); !okC {
				return fail()
			}
		}
	default:
		if recBytes != model.Size || (model.SHA256 != "" && recSHA != model.SHA256) {
			return fail()
		}
	}
	if _, err := time.Parse("2006-01-02T15:04:05Z", strVal(rec["retrieved_at"])); err != nil ||
		(repo != "" && repo != source.Repository) || (revision != "" && revision != source.Revision) {
		return fail()
	}
	return source.Repository, source.Revision, nil
}

// CreateCommunityCandidate creates an unbound community / context-speed candidate directory on Darwin arm64 and Windows x64.
func CreateCommunityCandidate(ctx context.Context, opts CreateCandidateOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	plat, err := candRequirePlatform(opts.System, opts.Arch,
		provisioning.PlatformPair{System: "Darwin", Arch: "arm64"},
		provisioning.PlatformPair{System: "Windows", Arch: "x64"},
	)
	if err != nil {
		return nil, err
	}
	if opts.PromptCache != "" {
		return nil, provisioning.NewPrepError("local_engine_installation_required", 2, nil)
	}
	pairs, pairErr := candRequestedTargetPairs(opts)
	if pairErr != nil || len(pairs) != 1 || opts.ServedModel != "" || opts.MaxTokens != nil || opts.TimeoutSeconds != nil || opts.ServicePID != nil ||
		(opts.Profile != "" && opts.Profile != "context-speed") || ((opts.Profile != "") != (opts.ContextSize != nil)) ||
		(opts.ModelRepo != "" && strings.TrimSpace(opts.ModelRepo) == "") || (opts.ModelRevision != "" && strings.TrimSpace(opts.ModelRevision) == "") ||
		(plat.System == "Darwin" && (opts.Engine == "" || opts.RuntimeReceipt != "")) ||
		(plat.System == "Windows" && (opts.RuntimeReceipt == "" || opts.Engine != "")) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	bundleArg, rawOut := pairs[0][0], pairs[0][1]
	directMode := opts.Workspace == "" && opts.Preflight == "" && opts.Model != "" && opts.Results != ""
	preflight, bundleFile, resultsRaw := opts.Preflight, bundleArg, opts.Results
	if !directMode {
		if preflight, bundleFile, resultsRaw, err = candResolveCommunityInputs(opts, bundleArg); err != nil {
			return nil, err
		}
	}
	var bundleRaw []byte
	var bundleDoc map[string]any
	localBundleInput := bundleFile
	if candIsRegisteredBundleRef(bundleFile) {
		if _, bundleRaw, bundleDoc, err = candResolveRegisteredBundle(bundleFile); err != nil {
			return nil, err
		}
		localBundleInput = ""
	}
	inputs := []string{preflight, localBundleInput, opts.Engine, opts.RuntimeReceipt, opts.ModelSourceRecord}
	out, err := validateNewOutPath(rawOut, inputs, true)
	if err != nil {
		return nil, err
	}
	results, err := candValidateResultsDir(resultsRaw, out)
	if err != nil {
		return nil, err
	}
	var selected map[string]any
	if directMode {
		resolvedModel, rErr := evidence.ResolvePathStrict(opts.Model)
		if rErr != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		if rec, rErr := candRecommendModel(ctx, resolvedModel, results, opts); rErr != nil {
			return nil, rErr
		} else if selected, err = candExtractSelected(rec, plat.System, true); err != nil {
			return nil, err
		}
	} else if targetCtx, cErr := candTargetContextSize(opts); cErr != nil {
		return nil, cErr
	} else if selected, err = candSelectedPreflight(preflight, plat.System, targetCtx); err != nil {
		return nil, err
	}
	if bundleRaw == nil {
		provisioning.SyncWorkspaceBundlePath(bundleFile)
		if resolvedBF, rErr := evidence.ResolvePathStrict(bundleFile); rErr != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		} else if bundleDoc, err = candLoadLocalBundle(resolvedBF); err != nil {
			return nil, err
		}
	}

	var engineID config.FileIdentity
	var manifestPath, engineRelease string
	var libraryMap map[string]string
	if plat.System == "Darwin" {
		if !directMode {
			fresh, rErr := candRecommendModel(ctx, strVal(selected["model_path"]), results, opts)
			if rErr != nil {
				return nil, rErr
			}
			cur, sErr := candExtractSelected(fresh, plat.System, false)
			if sErr != nil {
				return nil, sErr
			}
			if strVal(cur["mode"]) != strVal(selected["mode"]) {
				return nil, provisioning.NewPrepError("device_selection_changed_repeat_device_check", 2, nil)
			}
			selected = cur
		}
		enginePath, rErr := evidence.ResolvePathStrict(opts.Engine)
		if rErr != nil {
			return nil, rErr
		}
		if engineID, err = config.HashFile(ctx, enginePath, ""); err != nil {
			return nil, wrapPrepError(err)
		}
		if libraryMap, err = candCollectSharedLibraries(ctx, engineID, "Darwin", true); err != nil {
			return nil, err
		}
		if len(libraryMap) <= 1 || (strVal(selected["mode"]) == "metal" && libraryMap["libggml-metal.dylib"] == "") {
			return nil, provisioning.NewPrepError("invalid_library_manifest", 2, nil)
		}
		if engineRelease, err = candQueryLlamaRelease(ctx, enginePath, candLlamaServerVerRe, opts.VersionProbe); err != nil {
			return nil, err
		}
		manifestPath = filepath.Join(out, "engine-sha256.json")
	} else {
		prof, enginePath, mPath, vErr := verifyReceipt(opts.RuntimeReceipt, strVal(selected["mode"]), true)
		if vErr != nil {
			return nil, vErr
		}
		if _, vErr = candQueryLlamaRelease(ctx, enginePath, candVersionPatternRe, opts.VersionProbe); vErr != nil {
			return nil, vErr
		}
		if engineID, err = config.HashFile(ctx, enginePath, ""); err != nil {
			return nil, wrapPrepError(err)
		}
		manifestPath, libraryMap, engineRelease = mPath, prof.libraries, engines.Release
	}

	modelID, _, _, metadata, templateRaw, err := candPreparePrismAssets(strVal(selected["model_path"]), rawOut, resultsRaw, inputs)
	if err != nil {
		return nil, err
	}
	inputsWithModel := append(append([]string(nil), inputs...), modelID.Path)
	repo, revision, err := candSourceDeclaration(opts.ModelSourceRecord, modelID, opts.ModelRepo, opts.ModelRevision)
	if err != nil {
		return nil, err
	}
	reasoningMode, err := candEffectiveReasoningMode(opts)
	if err != nil {
		return nil, err
	}
	if reasoningMode == "" {
		reasoningMode = map[bool]string{true: "off", false: "on"}[opts.Profile == "context-speed"]
	}
	if (reasoningMode != "off" && reasoningMode != "on") || (opts.Profile == "context-speed" && reasoningMode == "on") {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.Profile != "context-speed" {
		targetTok := int64(min(candBundleTargetMaxTokens(bundleDoc, reasoningMode), MaxGenerationTokens))
		if curCtx, _ := strictInt(selected["context_size"]); targetTok > curCtx {
			raised := targetTok
			if modelCtx := ggufMaxContext(metadata); modelCtx > 0 {
				raised = max(curCtx, min(targetTok, modelCtx))
			}
			selected = deepCopyMap(selected)
			selected["context_size"] = raised
		}
	}
	port, err := candEffectivePort(opts)
	if err != nil {
		return nil, err
	}
	threads, _ := strictInt(selected["threads"])
	ctxSize, _ := strictInt(selected["context_size"])
	minMem, _ := strictInt(selected["min_available_memory_bytes"])
	minDisk, _ := strictInt(selected["min_disk_bytes"])
	resolvedBundlePath := filepath.Join(out, strVal(bundleDoc["bundle_id"])+".json")
	if bundleRaw == nil {
		if resolvedBundlePath, err = evidence.ResolvePathStrict(bundleFile); err != nil {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
	}
	templatePath, mode := filepath.Join(out, "chat-template.jinja"), strVal(selected["mode"])
	baseName := firstNonEmpty(strVal(metadata["general.name"]), pathStem(modelID.Path))
	packing := candGGUFPackingLabel(metadata, modelID.Path, plat.System == "Darwin")
	gen := map[string]any{
		"max_tokens": int64(candResolveBundleMaxTokens(bundleDoc, int(ctxSize), nil, reasoningMode)),
		"seed":       int64(42), "seed_support": "supported", "reasoning_mode": reasoningMode,
		"min_p": float64(0.0), "repeat_penalty": float64(1.0), "stop": []any{},
	}
	var deviceID, displayName, ngl string
	var middleArgs, trailingArgs []string
	var cond, execOverrides, evOverride map[string]any
	if plat.System == "Darwin" {
		deviceID, displayName, ngl = "LAB-MACOS-001", baseName, map[bool]string{true: "99", false: "0"}[mode == "metal"]
		middleArgs = []string{"--chat-template-kwargs", map[bool]string{true: `{"enable_thinking":true}`, false: `{"enable_thinking":false}`}[reasoningMode == "on"]}
		gen["temperature"], gen["top_p"], gen["top_k"], gen["presence_penalty"] = float64(0.7), float64(0.8), int64(20), float64(1.5)
		cond = candPrismConditions(ctxSize, threads, threads, "macOS desktop; recheck actual load before freezing a trial", candEnvironmentSnapshot(ctx, opts.EnvSnapshot), "Darwin", false)
	} else {
		deviceID, displayName, ngl = "LAB-WINDOWS-001", baseName+" "+packing, "0"
		if mode == "cuda" {
			gpuIdx, _ := strictInt(selected["gpu_index"])
			deviceID, ngl, trailingArgs = "LAB-WINDOWS-GPU-001", "999", []string{"--device", "CUDA" + strconv.FormatInt(gpuIdx, 10)}
		}
		middleArgs = []string{"--log-verbosity", "4"}
		gen["temperature"], gen["top_p"], gen["top_k"], gen["presence_penalty"] = float64(0.0), float64(1.0), int64(0), float64(0.0)
		cond = candPrismConditions(ctxSize, threads, threads, "Windows desktop, remote display and benchmark operator; existing OS background activity remains; GPU sampling every second", nil, "Windows", false)
		execOverrides = map[string]any{"probe_prompt": "请只用中文回答：中国的首都是哪里？只回答城市名。", "warmup_prompt": "请只回答：准备就绪"}
		evOverride = map[string]any{"parameter_evidence": []any{}, "service_evidence": []any{}}
	}
	startupArgs := candBuildLlamaCommunityArgs(modelID.Path, ngl, threads, ctxSize, port, reasoningMode, middleArgs, trailingArgs)
	cfg := buildPrismCandidateConfig(prismConfigParams{
		bundlePath: resolvedBundlePath, bundleVer: strVal(bundleDoc["version"]), deviceID: deviceID, release: engineRelease,
		backend: mode, manifestPath: manifestPath, displayName: displayName, repo: repo, revision: revision, packing: packing,
		templatePath: templatePath, templateSHA: evidence.SHA256Bytes(templateRaw), resultsDir: results, port: port,
		minMem: minMem, minDisk: minDisk, engineID: engineID, modelID: modelID, startupArgs: startupArgs,
		generation: gen, conditions: cond, execOverrides: execOverrides, evOverride: evOverride, serviceRSSRequired: plat.System == "Darwin",
	})
	execSec := cfg["execution"].(map[string]any)
	if opts.Profile == "context-speed" {
		if opts.ContextSize == nil || config.ContextSpeedCases()[*opts.ContextSize] == "" {
			return nil, provisioning.NewPrepError("context_unsupported", 2, nil)
		}
		if err := checkGGUFContextCapacity(metadata, *opts.ContextSize); err != nil {
			return nil, err
		}
		reqCtx := *opts.ContextSize
		cond["context_size"], cond["slots"], cond["cache_policy"] = int64(reqCtx), int64(1), "disabled"
		cfg["generation"] = config.ContextSpeedGeneration()
		for k, v := range candContextSpeedExecOverrides() {
			execSec[k] = v
		}
		ctxStr := strconv.Itoa(reqCtx)
		cfg["engine"].(map[string]any)["startup_args"] = stringsToAny(engines.ReplaceStartupArguments(startupArgs, map[string]string{"-c": ctxStr, "--ctx-size": ctxStr}))
		if err := candVerifyContextSpeedExperiment(cfg, bundleDoc); err != nil {
			return nil, err
		}
	} else {
		execSec["timeout_seconds"] = int64(candDefaultBundleTimeoutSeconds(bundleDoc, reasoningMode))
		if err := config.ValidateRuntimeConfig(cfg); err != nil {
			return nil, err
		}
	}
	_, _, details, err := candWritePrismCandidateDir(
		ctx, rawOut, preflight, strVal(bundleDoc["bundle_id"])+".json", templatePath, manifestPath, resolvedBundlePath, results, mode,
		inputsWithModel, cfg, bundleRaw, templateRaw, plat.System == "Darwin", libraryMap, engineID, modelID,
	)
	return details, err
}

// --- Context-Speed Candidate Builder & Startup Arg Validation ---

func lookupCSValuedGroup(opt string) *csOptGroup {
	for i := range csTunableValuedGroups {
		if slices.Contains(csTunableValuedGroups[i].names, opt) {
			return &csTunableValuedGroups[i]
		}
	}
	return nil
}

// MergeContextSpeedStartupArgs merges group gpuLayers and variant extraArgs into baseArgs in place.
func MergeContextSpeedStartupArgs(baseArgs []string, gpuLayers *int, extraArgs []string) ([]string, error) {
	updated := append([]string(nil), baseArgs...)
	if gpuLayers != nil {
		if *gpuLayers < -1 {
			return nil, errors.New("invalid_gpu_layers")
		}
		nglVal := map[bool]string{true: "999", false: strconv.Itoa(*gpuLayers)}[*gpuLayers == -1]
		updated = rewriteStartupOption(updated, lookupCSValuedGroup("-ngl").names, "-ngl", nglVal)
	}
	cleaned, err := SanitizeExtraArgsWithLAN(extraArgs, false)
	if err != nil {
		return nil, err
	}
	seenValued, seenBool := map[string]bool{}, map[string]bool{}
	for i := 0; i < len(cleaned); i++ {
		opt, val, hasEq := strings.Cut(cleaned[i], "=")
		if csFixedVariantOpts[opt] {
			return nil, errors.New("context_speed_startup_option_forbidden: " + opt)
		}
		if group := lookupCSValuedGroup(opt); group != nil {
			if !hasEq {
				if i+1 >= len(cleaned) {
					return nil, errors.New("startup_value_missing: " + opt)
				}
				i++
				val = cleaned[i]
			}
			valOpt, _, _ := strings.Cut(val, "=")
			if val == "" || strings.HasPrefix(val, "--") || csFixedVariantOpts[valOpt] || lookupCSValuedGroup(valOpt) != nil || csTunableBoolFlags[valOpt] || !isValueToken(val) {
				return nil, errors.New("startup_value_missing: " + opt)
			}
			if seenValued[group.canonical] {
				return nil, errors.New("startup_option_ambiguous: " + group.canonical)
			}
			if group.canonical == "--log-verbosity" && val != "4" {
				return nil, errors.New("startup_recipe_mismatch")
			}
			if (group.canonical == "-t" || group.canonical == "-tb") && func() bool { n, e := strconv.Atoi(val); return e != nil || n <= 0 }() {
				return nil, errors.New("startup_recipe_mismatch: " + group.canonical)
			}
			if group.canonical == "-ngl" && val != "auto" && val != "all" && func() bool { n, e := strconv.Atoi(val); return e != nil || n < 0 }() {
				return nil, errors.New("startup_recipe_mismatch: " + group.canonical)
			}
			seenValued[group.canonical] = true
			updated = rewriteStartupOption(updated, group.names, group.canonical, val)
		} else if csTunableBoolFlags[opt] {
			if hasEq {
				return nil, errors.New("startup_option_unsupported: " + cleaned[i])
			}
			if seenBool[opt] {
				return nil, errors.New("startup_option_ambiguous: " + opt)
			}
			seenBool[opt] = true
			if !slices.Contains(updated, opt) {
				updated = append(updated, opt)
			}
		} else {
			return nil, errors.New("startup_option_unsupported: " + cleaned[i])
		}
	}
	return updated, nil
}

// ValidateContextSpeedStartupArgs validates startup_args against the config context-speed.v1 contract.
func ValidateContextSpeedStartupArgs(args []string, contextSize int, backend string) error {
	caseID, supported := config.ContextSpeedCases()[contextSize]
	if !supported {
		return &evidence.ContractError{Field: "context_speed.profile", Reason: "context_unsupported"}
	}
	if slices.ContainsFunc(args, func(tok string) bool { opt, _, _ := strings.Cut(tok, "="); return opt == "--alias" || opt == "-a" }) {
		return &evidence.ContractError{Field: "context_speed.profile", Reason: "startup_option_unsupported"}
	}
	csBundleOnce.Do(func() { _, _, csBundleDoc, csBundleErr = candResolveRegisteredBundle(bundles.ContextSpeedBundleID) })
	if csBundleErr != nil {
		return csBundleErr
	}
	effBackend := strings.TrimSpace(backend)
	if effBackend == "" {
		_, hasDev := startupOptionValue(args, []string{"--device"})
		effBackend = map[bool]string{true: "cuda", false: "cpu"}[hasDev]
	}
	return classifyContextSpeed(map[string]any{
		"bundle":     map[string]any{"version": config.ContextSpeedBundleVersion},
		"engine":     map[string]any{"adapter": PrismLlamaServerAdapter, "backend": effBackend, "startup_args": stringsToAny(args)},
		"conditions": map[string]any{"context_size": int64(contextSize), "slots": int64(1), "cache_policy": "disabled"},
		"generation": config.ContextSpeedGeneration(),
		"execution":  map[string]any{"repeats": int64(1), "concurrency": int64(1), "warmup_count": int64(0), "order": "fixed", "require_fresh_process": false},
	}, csBundleDoc, caseID)
}

// ValidateContextSpeedVariantArgs verifies that matrix variant args fit the context-speed.v1 contract.
func ValidateContextSpeedVariantArgs(args []string) error {
	merged, err := MergeContextSpeedStartupArgs([]string{
		"-m", "/synthetic/model.gguf", "-ngl", "99", "-t", "4", "-tb", "4", "-c", "65536", "-np", "1",
		"--host", "127.0.0.1", "--port", "8080", "--reasoning", "off", "--jinja",
		"--chat-template-kwargs", `{"enable_thinking":false}`, "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0", "--slots",
	}, nil, args)
	if err != nil {
		return err
	}
	backend := "metal"
	if ngl, ok := startupOptionValue(merged, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}); ok && ngl == "0" {
		backend = "cpu"
	} else if _, hasDev := startupOptionValue(merged, []string{"--device"}); hasDev {
		backend = "cuda"
	}
	return ValidateContextSpeedStartupArgs(merged, 65536, backend)
}

var splashCSFixedVariantOpts = map[string]bool{
	"--model": true, "--model-dir": true, "--served-model-name": true, "--announce-served-name": true,
	"--max-context": true, "--host": true, "--port": true, "--no-webui": true,
	"--max-concurrent-requests": true, "--max-cache-disk": true, "--persistent-cache": true, "--cache-dir": true,
	"--reasoning-effort": true, "--default-reasoning-effort": true,
	"--api-key": true, "--allowed-host": true, "--allowed-origin": true,
}

var splashCSTunableBoolOpts = map[string]bool{
	"--disable-ane": true, "--recalibrate-ane": true, "--language-only": true, "--offline": true, "--allow-idle-sleep": true,
}

// ValidateSplashContextSpeedVariantArgs verifies that Splash matrix variant args do not override fixed context-speed invariants.
func ValidateSplashContextSpeedVariantArgs(args []string) error {
	cleaned, err := SanitizeExtraArgsWithLAN(args, false)
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(cleaned))
	for i := 0; i < len(cleaned); i++ {
		opt, _, hasEq := strings.Cut(cleaned[i], "=")
		if !strings.HasPrefix(opt, "--") {
			return errors.New("startup_option_unsupported: " + cleaned[i])
		}
		if splashCSFixedVariantOpts[opt] {
			return errors.New("context_speed_startup_option_forbidden: " + opt)
		}
		if seen[opt] {
			return errors.New("startup_option_ambiguous: " + opt)
		}
		seen[opt] = true
		if splashCSTunableBoolOpts[opt] {
			if hasEq {
				return errors.New("startup_option_unsupported: " + cleaned[i])
			}
			continue
		}
		if !hasEq {
			if i+1 >= len(cleaned) || !isValueToken(cleaned[i+1]) {
				return errors.New("startup_value_missing: " + opt)
			}
			i++
		}
	}
	return nil
}

func resolveContextSpeedEngineBinary(enginePath, runtimeReceipt string) (string, error) {
	fromJSON := func(p, errReason, key string, checkFamily bool) (string, error) {
		parsed, err := readStrictJSON(p, errReason)
		doc, ok := asMap(parsed)
		if err != nil || !ok {
			return "", provisioning.NewPrepError(errReason, 2, nil)
		}
		if fam := strings.ToLower(strings.TrimSpace(strVal(doc["family"]))); checkFamily && fam != "" && fam != "llama-cpp" {
			return "", provisioning.NewPrepError("context_speed_requires_llama_cpp", 2, nil)
		}
		val := strings.TrimSpace(strVal(doc[key]))
		if val == "" {
			return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
		}
		if key == "engine_binary" {
			val = filepath.Join(filepath.Dir(p), filepath.FromSlash(val))
		}
		return evidence.ResolvePathStrict(val)
	}
	raw := firstNonEmpty(strings.TrimSpace(runtimeReceipt), strings.TrimSpace(enginePath))
	if strings.TrimSpace(runtimeReceipt) != "" || (filepath.Base(raw) == "runtime-receipt.json" && fileio.IsRegularFile(raw)) {
		return fromJSON(raw, "runtime_receipt_invalid", "engine_binary", false)
	}
	if filepath.Base(raw) == "installation.json" && fileio.IsRegularFile(raw) {
		return fromJSON(raw, "invalid_input", "executable", true)
	}
	if fileio.IsDir(raw) {
		if p := filepath.Join(raw, "installation.json"); fileio.IsRegularFile(p) {
			return fromJSON(p, "invalid_input", "executable", true)
		}
		if p := filepath.Join(raw, "runtime-receipt.json"); fileio.IsRegularFile(p) {
			return fromJSON(p, "runtime_receipt_invalid", "engine_binary", false)
		}
		if bin := ResolveEngineDirBinary(raw); bin != "" {
			return evidence.ResolvePathStrict(bin)
		}
	} else if raw != "" && fileio.IsRegularFile(raw) {
		return evidence.ResolvePathStrict(raw)
	}
	return "", provisioning.NewPrepError("engine_binary_not_found", 2, nil)
}

// CreateContextSpeedCandidate builds and atomically writes an unbound prism_llama_server_v1 candidate for zh-context-speed.
func CreateContextSpeedCandidate(ctx context.Context, opts ContextSpeedCandidateOptions) (*ContextSpeedCandidateResult, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	plat, err := candRequirePlatform(opts.System, opts.Arch,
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
	modelID, outPath, resultsDir, metadata, templateRaw, err := candPreparePrismAssets(opts.ModelPath, opts.OutDir, opts.ResultsDir, []string{opts.EnginePath, opts.RuntimeReceipt, engineID.Path})
	if err != nil {
		return nil, err
	}
	inputs := []string{opts.EnginePath, opts.RuntimeReceipt, engineID.Path, modelID.Path}
	if err := checkGGUFContextCapacity(metadata, opts.ContextSize); err != nil {
		return nil, err
	}
	_, bundleRaw, bundleDoc, err := candResolveRegisteredBundle(bundles.ContextSpeedBundleID)
	if err != nil {
		return nil, err
	}
	libMap, err := candCollectSharedLibraries(ctx, engineID, plat.System, false)
	if err != nil {
		return nil, err
	}
	release := engines.Release
	if rel, rErr := candQueryLlamaRelease(ctx, engineID.Path, candLlamaServerVerRe, opts.VersionProbe); rErr == nil && rel != "" {
		release = rel
	}

	threads, minMem, minDisk, gpuIdx := int64(max(1, runtime.NumCPU()/2)), int64(platforms.MinAvailableMemoryBytes), int64(5<<30), 0
	if rec, rErr := candRecommendModel(ctx, modelID.Path, resultsDir, CreateCandidateOptions{HardwareProbe: opts.HardwareProbe}); rErr == nil {
		if sel, ok := asMap(rec["selected"]); ok {
			setPos := func(k string, dst *int64) {
				if v, okV := strictInt(sel[k]); okV && v > 0 {
					*dst = v
				}
			}
			setPos("threads", &threads)
			setPos("min_available_memory_bytes", &minMem)
			setPos("min_disk_bytes", &minDisk)
			if g, okG := strictInt(sel["gpu_index"]); okG && g >= 0 {
				gpuIdx = int(g)
			}
		}
	}
	bundled, backend, ngl := LlamaCppBundledBackends(engineID.Path, plat.System), "cpu", "0"
	if plat.System == "Darwin" {
		if (bundled == nil || bundled["metal"]) && !darwinConfirmedNoMetal(ctx, plat.System, opts.DarwinNoMetal) {
			backend, ngl = "metal", "99"
		}
	} else {
		nvProbe := opts.NVIDIAProbe
		if nvProbe == nil {
			nvProbe = platforms.NVIDIASnapshot
		}
		if (bundled == nil || bundled["cuda"]) && strVal(nvProbe(ctx)["status"]) == "observed" {
			backend, ngl = "cuda", "999"
		}
	}
	var trailing []string
	if backend == "cuda" {
		trailing = []string{"--device", "CUDA" + strconv.Itoa(gpuIdx)}
	}
	mergedArgs, err := MergeContextSpeedStartupArgs(
		candBuildLlamaCommunityArgs(modelID.Path, ngl, threads, int64(opts.ContextSize), port, "off", []string{"--chat-template-kwargs", `{"enable_thinking":false}`}, trailing),
		opts.GPULayers, opts.ExtraArgs,
	)
	if err != nil {
		return nil, provisioning.NewPrepError(err.Error(), 2, nil)
	}
	if nglVal, ok := startupOptionValue(mergedArgs, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"}); ok && nglVal == "0" {
		backend = "cpu"
		if _, explicitDev := startupOptionValue(opts.ExtraArgs, []string{"--device"}); !explicitDev {
			mergedArgs = rewriteStartupOption(mergedArgs, []string{"--device"})
		}
	}
	threadsBatch := threads
	for _, spec := range []struct {
		names []string
		dst   *int64
	}{{[]string{"-t", "--threads"}, &threads}, {[]string{"-tb", "--threads-batch"}, &threadsBatch}} {
		if raw, ok := startupOptionValue(mergedArgs, spec.names); ok {
			if n, pErr := strconv.ParseInt(raw, 10, 64); pErr != nil || n <= 0 {
				return nil, errors.New("startup_recipe_mismatch")
			} else {
				*spec.dst = n
				if spec.dst == &threads {
					threadsBatch = n
				}
			}
		}
	}

	deviceID := candDeviceIDs[plat.System]
	if plat.System == "Windows" && backend == "cuda" {
		deviceID = "LAB-WINDOWS-GPU-001"
	}
	cond := candPrismConditions(int64(opts.ContextSize), threads, threadsBatch, plat.System+" matrix context-speed run",
		candEnvironmentSnapshot(ctx, opts.EnvSnapshot), plat.System, true)
	bundlePath, templatePath, manifestPath := filepath.Join(outPath, bundles.ContextSpeedBundleID+".json"), filepath.Join(outPath, "chat-template.jinja"), filepath.Join(outPath, "engine-sha256.json")
	cfg := buildPrismCandidateConfig(prismConfigParams{
		bundlePath: bundlePath, bundleVer: strVal(bundleDoc["version"]), deviceID: deviceID, release: release,
		backend: backend, manifestPath: manifestPath, displayName: firstNonEmpty(strVal(metadata["general.name"]), pathStem(modelID.Path)),
		packing: candGGUFPackingLabel(metadata, modelID.Path, false), templatePath: templatePath, templateSHA: evidence.SHA256Bytes(templateRaw),
		resultsDir: resultsDir, port: port, minMem: minMem, minDisk: minDisk, engineID: engineID, modelID: modelID, startupArgs: mergedArgs,
		generation: config.ContextSpeedGeneration(), conditions: cond, execOverrides: candContextSpeedExecOverrides(),
	})
	if err := ValidateContextSpeedStartupArgs(mergedArgs, opts.ContextSize, backend); err != nil {
		return nil, err
	}
	if err := candVerifyContextSpeedExperiment(cfg, bundleDoc); err != nil {
		return nil, err
	}
	candPath, outDir, details, err := candWritePrismCandidateDir(
		ctx, opts.OutDir, "", bundles.ContextSpeedBundleID+".json", templatePath, manifestPath, bundlePath, resultsDir, backend,
		inputs, cfg, bundleRaw, templateRaw, true, libMap, engineID, modelID,
	)
	if err != nil {
		return nil, err
	}
	return &ContextSpeedCandidateResult{
		CandidatePath: candPath, OutDir: outDir, EnginePath: engineID.Path,
		Backend: backend, StartupArgs: append([]string(nil), mergedArgs...), Details: details,
	}, nil
}
