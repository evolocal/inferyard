package preparation

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

type ServePlan struct {
	SchemaVersion    int               `json:"schema_version"`
	Argv             []string          `json:"argv" strict:"nonempty"`
	Environment      map[string]string `json:"environment" strict:"empty"`
	WorkingDirectory string            `json:"working_directory"`
	Endpoint         string            `json:"endpoint"`
	ModelPath        string            `json:"model_path"`
	ModelKind        string            `json:"model_kind"`
	ContextSize      int64             `json:"context_size" strict:"pos"`
	Family           string            `json:"family"`
	Adapter          string            `json:"adapter"`
	Local            bool              `json:"local"`
	PlanPath         string            `json:"-"`
}

var (
	servePlanModelKinds = []string{"gguf", "ninfer", "directory", "strata_pack"}
	servePlanAdapters   = []string{"local_openai_v1", "prism_llama_server_v1"}
	ninferLegacyBins    = map[string]bool{"ninfer-kvmem-server": true, "ninfer-kvmem-server.exe": true}
)

func isNInferBinary(exePath string) bool {
	if fam, ok := engine.InferFamilyFromBinary(exePath); ok && fam == "ninfer" {
		return true
	}
	return ninferLegacyBins[strings.ToLower(pathBaseRaw(exePath))]
}

func newServePlan(
	argv []string, env map[string]string, cwd string, port int,
	model, kind string, ctxSize int, family, adapter string, local bool,
) ServePlan {
	envCopy := make(map[string]string, len(env))
	maps.Copy(envCopy, env)
	return ServePlan{
		SchemaVersion: SchemaVersion, Argv: append([]string(nil), argv...), Environment: envCopy,
		WorkingDirectory: cwd, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port),
		ModelPath: model, ModelKind: kind, ContextSize: int64(ctxSize),
		Family: family, Adapter: adapter, Local: local,
	}
}

func (p ServePlan) Clone() ServePlan {
	out := p
	if p.Argv != nil {
		out.Argv = append([]string(nil), p.Argv...)
	}
	if p.Environment != nil {
		out.Environment = maps.Clone(p.Environment)
	}
	return out
}

func (p ServePlan) toMap() map[string]any {
	envCopy := make(map[string]any, len(p.Environment))
	for k, v := range p.Environment {
		envCopy[k] = v
	}
	doc := map[string]any{
		"schema_version": p.SchemaVersion, "argv": append([]string(nil), p.Argv...), "environment": envCopy,
		"working_directory": p.WorkingDirectory, "endpoint": p.Endpoint, "model_path": p.ModelPath,
		"model_kind": p.ModelKind, "context_size": int(p.ContextSize), "family": p.Family, "adapter": p.Adapter, "local": p.Local,
	}
	if p.PlanPath != "" {
		doc["plan_path"] = p.PlanPath
	}
	return doc
}

func isValidLoopbackEndpoint(raw string) bool {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || raw != "http://"+u.Host {
		return false
	}
	for _, pfx := range []string{"127.0.0.1:", "localhost:", "[::1]:"} {
		if portStr, ok := strings.CutPrefix(u.Host, pfx); ok {
			if portStr == "" || strings.HasPrefix(portStr, "0") {
				return false
			}
			port, err := strconv.Atoi(portStr)
			return err == nil && port >= 1 && port <= 65535 && strconv.Itoa(port) == portStr
		}
	}
	return false
}

func (p ServePlan) Validate() error {
	if p.SchemaVersion != SchemaVersion || len(p.Argv) == 0 || p.Environment == nil ||
		p.WorkingDirectory == "" || p.ModelPath == "" || p.ContextSize <= 0 ||
		!slices.Contains(servePlanModelKinds, p.ModelKind) || !engine.Has(p.Family) ||
		!slices.Contains(servePlanAdapters, p.Adapter) || !isValidLoopbackEndpoint(p.Endpoint) || slices.Contains(p.Argv, "") {
		return errors.New("invalid serve plan fields")
	}
	return nil
}

func validatePort(port *int) (int, error) {
	resolved := DefaultServePort
	if port != nil {
		resolved = *port
	}
	if resolved < 1 || resolved > 65535 {
		return 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return resolved, nil
}

func resolveExistingFile(raw string) (string, error) {
	if resolved, err := evidence.ResolvePathStrict(raw); raw != "" && err == nil && fileio.IsRegularFile(resolved) {
		return resolved, nil
	}
	return "", provisioning.NewPrepError("invalid_input", 2, nil)
}

func openServeOutDir(rawOut string) (string, error) {
	absOut, err := evidence.AbsolutePreserveLinks(rawOut)
	if rawOut == "" || err != nil {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	target := ""
	if parent, base := splitRawParentBase(absOut); base == "" || base == "." || base == ".." {
		target, err = evidence.ResolvePath(absOut)
	} else if rp, rErr := evidence.ResolvePath(parent); rErr != nil {
		err = rErr
	} else {
		target = filepath.Join(rp, base)
	}
	if err != nil {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if info, lErr := os.Lstat(target); lErr == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if mkErr := os.MkdirAll(target, 0o755); mkErr != nil {
		if errors.Is(mkErr, syscall.ENOTDIR) || errors.Is(mkErr, os.ErrExist) {
			return "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		return "", provisioning.NewPrepError("io_error", 4, nil)
	}
	if info, lErr := os.Lstat(target); lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if resolved, rErr := evidence.ResolvePathStrict(target); rErr == nil {
		return resolved, nil
	}
	return "", provisioning.NewPrepError("io_error", 4, nil)
}

func PrepareServePlanTyped(ctx context.Context, opts ServePrepareOptions) (ServePlan, error) {
	if err := checkCtx(ctx); err != nil {
		return ServePlan{}, err
	}
	if opts.ContextSize <= 0 || opts.ModelPath == "" {
		return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	port, err := validatePort(opts.Port)
	if err != nil {
		return ServePlan{}, err
	}
	model, err := evidence.ResolvePathStrict(opts.ModelPath)
	if err != nil {
		return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	pre := preloadServeGGUF(ctx, model)
	if err := enforceServeModelSecurityWithPreloaded(ctx, model, opts, pre); err != nil {
		return ServePlan{}, err
	}
	var outDir string
	if opts.OutDir != "" && (!opts.SkipWritePlan || opts.InstallationPath != "") {
		if outDir, err = openServeOutDir(opts.OutDir); err != nil {
			return ServePlan{}, err
		}
	}
	system := normalizeHostOS(opts.System)
	var plan ServePlan
	if opts.InstallationPath != "" {
		plan, err = prepareInstallation(ctx, opts, model, outDir, port, system, pre)
	} else {
		plan, err = prepareCommunity(ctx, opts, model, port, system, pre)
	}
	if err != nil {
		return ServePlan{}, err
	}
	if err := checkCtx(ctx); err != nil {
		return ServePlan{}, err
	}
	if err := plan.Validate(); err != nil {
		return ServePlan{}, &evidence.ContractError{Field: "serve_plan", Reason: err.Error()}
	}
	return plan, finalizeServePlanOutput(ctx, opts, model, outDir, &plan)
}

func PrepareServePlan(ctx context.Context, opts ServePrepareOptions) (map[string]any, error) {
	plan, err := PrepareServePlanTyped(ctx, opts)
	if err != nil {
		return nil, err
	}
	return plan.toMap(), nil
}

func contextUnsupportedErr(requested int, maximum *int) error {
	if maximum != nil && *maximum > 0 {
		return provisioning.NewPrepError("model_context_unsupported", 2, map[string]any{
			"requested_context_size": requested, "max_context_size": *maximum,
		})
	}
	return provisioning.NewPrepError("model_context_unsupported", 2, nil)
}

func checkGGUFContext(ctx context.Context, model string, contextSize int, capLimit *int, pre *preloadedGGUF) (map[string]any, llamaCppCompanions, error) {
	var md map[string]any
	var tc int64
	var hasTC bool
	if pre.matches(model) {
		md, tc, hasTC = pre.meta, pre.tensorCount, pre.hasTensorCount
	} else {
		var err error
		if md, tc, hasTC, err = config.ReadGGUFMetadataWithTensorCount(ctx, model); err != nil {
			if cerr, ok := unwrapContextErr(ctx, err); ok {
				return nil, llamaCppCompanions{}, cerr
			}
			return nil, llamaCppCompanions{}, provisioning.NewPrepError("invalid_or_unreadable_gguf", 2, nil)
		}
	}
	var tcPtr *int64
	if hasTC {
		tcPtr = &tc
	}
	if config.IsAuxiliaryGGUF(model, md, tcPtr) {
		return nil, llamaCppCompanions{}, provisioning.NewPrepError("auxiliary_gguf_not_standalone", 2, nil)
	}
	if !platforms.HasCompleteGGUFShards(model, md) {
		return nil, llamaCppCompanions{}, provisioning.NewPrepError("split_gguf_incomplete", 2, nil)
	}
	comps, err := resolveLlamaCppCompanions(model)
	if err != nil {
		return nil, llamaCppCompanions{}, err
	}
	maxVal := ggufMaxContext(md)
	if maxVal <= 0 {
		return nil, llamaCppCompanions{}, provisioning.NewPrepError("model_context_unsupported", 2, nil)
	}
	eff := int(maxVal)
	if capLimit != nil && *capLimit > 0 && *capLimit < eff {
		eff = *capLimit
	}
	if contextSize > eff {
		return nil, llamaCppCompanions{}, contextUnsupportedErr(contextSize, &eff)
	}
	return md, comps, nil
}

func validateGGUFServeModel(ctx context.Context, rawPath, model string, contextSize int, pre *preloadedGGUF) (string, llamaCppCompanions, error) {
	if !fileio.IsRegularFile(model) || !config.IsGGUFPath(model) {
		return "", llamaCppCompanions{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if rawPath != "" {
		absRaw, err := evidence.AbsolutePreserveLinks(rawPath)
		if err != nil {
			absRaw = rawPath
		}
		logical := absRaw
		if parent, base := splitRawParentBase(absRaw); base != "" && base != "." && base != ".." {
			if rp, rErr := evidence.ResolvePathStrict(parent); rErr == nil {
				logical = filepath.Join(rp, base)
			}
		}
		if logical != model && config.IsAuxiliaryGGUF(logical, nil, nil) {
			return "", llamaCppCompanions{}, provisioning.NewPrepError("auxiliary_gguf_not_standalone", 2, nil)
		}
	}
	md, comps, err := checkGGUFContext(ctx, model, contextSize, nil, pre)
	if err != nil {
		return "", llamaCppCompanions{}, err
	}
	return firstNonEmpty(strVal(md["general.name"]), pathStem(model)), comps, nil
}

func validateNinferServeModel(model string, contextSize int) (string, error) {
	if !fileio.IsRegularFile(model) || lowerSuffix(model) != ".ninfer" {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	info := platforms.InspectNinferFile(model, "")
	if strVal(info["status"]) != "available" {
		return "", provisioning.NewPrepError("invalid_or_unreadable_ninfer", 2, nil)
	}
	if maxVal, ok := strictInt(info["context_length"]); ok && maxVal > 0 && contextSize > int(maxVal) {
		m := int(maxVal)
		return "", contextUnsupportedErr(contextSize, &m)
	}
	return firstNonEmpty(strVal(info["name"]), pathStem(model)), nil
}

func directoryContextLimit(modelDir string) *int {
	cfgPath := evidence.JoinRaw(modelDir, "config.json")
	parsed, err := readStrictJSON(cfgPath, "invalid_input")
	raw, ok := asMap(parsed)
	if err != nil || !ok {
		return nil
	}
	cands := []any{raw["max_position_embeddings"]}
	if tc, ok := asMap(raw["text_config"]); ok {
		cands = append(cands, tc["max_position_embeddings"], tc["model_max_length"])
	}
	for _, cand := range append(cands, raw["model_max_length"]) {
		if v, ok := strictInt(cand); ok && v > 0 {
			out := int(v)
			return &out
		}
	}
	return nil
}

func splashPreflightExtraArgs(opts ServePrepareOptions) []string {
	if len(opts.PreflightExtraArgs) == 0 {
		return opts.ExtraArgs
	}
	if len(opts.ExtraArgs) == 0 {
		return opts.PreflightExtraArgs
	}
	return append(append([]string(nil), opts.ExtraArgs...), opts.PreflightExtraArgs...)
}

func prepareCommunityDirectFamily(ctx context.Context, opts ServePrepareOptions, family, exe, model string, port int, system string, pre *preloadedGGUF) (ServePlan, error) {
	var served, modelKind string
	var err error
	if fileio.IsDir(model) {
		if !engine.SupportsFormat(family, engine.ModelFormatDirectory) {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		if err = CheckDirectoryEngineCompat(family, model, system, system == "Darwin"); err != nil {
			return ServePlan{}, err
		}
		if maximum := directoryContextLimit(model); maximum == nil || opts.ContextSize > *maximum {
			return ServePlan{}, contextUnsupportedErr(opts.ContextSize, maximum)
		}
		served, modelKind = pathBaseRaw(model), "directory"
	} else if fileio.IsRegularFile(model) && config.IsGGUFPath(model) {
		if !engine.SupportsFormat(family, engine.ModelFormatGGUF) {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		served, _, err = validateGGUFServeModel(ctx, opts.ModelPath, model, opts.ContextSize, pre)
		if err == nil && family == "splash" {
			err = preflightSplashModelWithPreloaded(ctx, model, splashPreflightExtraArgs(opts), nil, pre)
		}
		if err != nil {
			return ServePlan{}, err
		}
		modelKind = "gguf"
	} else {
		return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	backend := ""
	if hw, ok := engine.HardwareOf(family); ok && hw.DefaultBackend != "" {
		backend = hw.DefaultBackend
	}
	exeDir, _ := splitRawParentBase(exe)
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": family, "executable": exe, "working_directory": exeDir},
		ModelPath:    model, ServedModel: served, ContextSize: opts.ContextSize, Port: port,
		Standalone: !opts.Formal, Backend: backend, System: system,
	})
	if err != nil {
		return ServePlan{}, err
	}
	return newServePlan(spec.Argv, nil, spec.WorkingDirectory, port, model, modelKind, opts.ContextSize, family, LocalAdapter, false), nil
}

func prepareCommunity(ctx context.Context, opts ServePrepareOptions, model string, port int, system string, pre *preloadedGGUF) (ServePlan, error) {
	if opts.RuntimeReceiptPath == "" && fileio.IsRegularFile(model) && lowerSuffix(model) == ".ninfer" {
		exe, err := resolveExistingFile(opts.EnginePath)
		if err != nil || !isNInferBinary(exe) {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		served, err := validateNinferServeModel(model, opts.ContextSize)
		if err != nil {
			return ServePlan{}, err
		}
		exeDir, _ := splitRawParentBase(exe)
		spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
			Installation: map[string]any{"family": "ninfer", "executable": exe, "working_directory": exeDir},
			ModelPath:    model, ServedModel: served, ContextSize: opts.ContextSize, Port: port, Standalone: true, System: system,
		})
		if err != nil {
			return ServePlan{}, err
		}
		return newServePlan(spec.Argv, nil, spec.WorkingDirectory, port, model, "ninfer", opts.ContextSize, "ninfer", LocalAdapter, false), nil
	}
	if opts.RuntimeReceiptPath == "" && opts.EnginePath != "" {
		if exe, eErr := resolveExistingFile(opts.EnginePath); eErr == nil {
			if inferredFam, ok := engine.InferFamilyFromBinary(exe); ok && inferredFam != "llama-cpp" && inferredFam != "ninfer" {
				return prepareCommunityDirectFamily(ctx, opts, inferredFam, exe, model, port, system, pre)
			}
		}
	}
	alias, comps, err := validateGGUFServeModel(ctx, opts.ModelPath, model, opts.ContextSize, pre)
	if err != nil {
		return ServePlan{}, err
	}
	var exe, mode, ngl string
	if opts.RuntimeReceiptPath != "" {
		exe, mode, err = resolveReceiptEngine(opts.RuntimeReceiptPath)
		if err != nil {
			return ServePlan{}, err
		}
		ngl = "0"
		if mode == "cuda" {
			ngl = "auto"
		}
	} else {
		if exe, err = resolveExistingFile(opts.EnginePath); err != nil {
			return ServePlan{}, err
		}
		if backend := defaultLlamaCppBackend(ctx, exe, system, opts); backend == "cpu" {
			ngl = "0"
		} else if system == "Darwin" {
			ngl = "99"
		} else {
			ngl = "auto"
		}
	}
	argv := []string{exe, "-m", model}
	for _, p := range comps.plePaths {
		argv = append(argv, "--ple", p)
	}
	for _, p := range comps.mmprojPaths {
		argv = append(argv, "--mmproj", p)
	}
	argv = append(argv, "-ngl", ngl, "-c", strconv.Itoa(opts.ContextSize), "-np", "1", "-fa", "on", "--cache-reuse", "256", "--jinja", "--metrics", "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--alias", alias)
	exeDir, _ := splitRawParentBase(exe)
	return newServePlan(argv, nil, exeDir, port, model, "gguf", opts.ContextSize, "llama-cpp", PrismLlamaServerAdapter, false), nil
}

func prepareStrataModel(
	ctx context.Context, installation map[string]any, model, outDir string, contextSize, port int, system string, opts ServePrepareOptions, pre *preloadedGGUF,
) (asset, cfgPath, served, modelKind string, err error) {
	if err := checkCtx(ctx); err != nil {
		return "", "", "", "", err
	}
	resolved, err := ResolvePolystrataModel(PolystrataResolveOptions{
		Ctx: ctx, Installation: installation, ModelInput: model, OutDir: outDir, ContextSize: &contextSize,
		System: system, Port: port, IncludeVision: BoolPtr(true), Standalone: BoolPtr(!opts.Formal), ManagedLogPath: filepath.Join(outDir, "strata-engine.log"),
		StrataTune: opts.StrataTune, GPUProbe: opts.GPUProbe,
	})
	if err != nil {
		return "", "", "", "", err
	}
	declCtx, err := polystrataDeclaredContext(installation, model)
	if err != nil {
		return "", "", "", "", err
	}
	if fileio.IsRegularFile(resolved.ModelAsset) && config.IsGGUFPath(resolved.ModelAsset) {
		if _, _, err := checkGGUFContext(ctx, resolved.ModelAsset, contextSize, declCtx, pre); err != nil {
			return "", "", "", "", err
		}
		if declCtx != nil && contextSize > *declCtx {
			return "", "", "", "", contextUnsupportedErr(contextSize, declCtx)
		}
	} else {
		minCtx := 0
		if declCtx != nil {
			minCtx = *declCtx
		}
		if fileio.IsDir(resolved.ModelAsset) {
			if dirLimit := directoryContextLimit(resolved.ModelAsset); dirLimit != nil && (minCtx == 0 || *dirLimit < minCtx) {
				minCtx = *dirLimit
			}
		}
		if minCtx > 0 && contextSize > minCtx {
			return "", "", "", "", contextUnsupportedErr(contextSize, &minCtx)
		}
	}
	modelKind = "strata_pack"
	if fileio.IsRegularFile(model) && config.IsGGUFPath(model) {
		modelKind = "gguf"
	}
	cfgPath = resolved.ConfigPath
	if resolved.DerivedConfig != nil {
		if outDir == "" {
			return "", "", "", "", provisioning.NewPrepError("invalid_input", 2, nil)
		}
		digest, dErr := canonicaljson.Digest(resolved.DerivedConfig, true)
		if dErr != nil {
			return "", "", "", "", dErr
		}
		if cfgPath, err = writeAtomicJSON(ctx, outDir, fmt.Sprintf("strata-serve-%s.json", digest[:12]), resolved.DerivedConfig); err != nil {
			return "", "", "", "", err
		}
	}
	return resolved.ModelAsset, cfgPath, resolved.ServedModel, modelKind, nil
}

func applyMLXVLMStandaloneEnvDefaults(env map[string]string) map[string]string {
	defaults := [][2]string{
		{"APC_ENABLED", "1"},
		{"APC_DISK_ENABLED", "0"},
	}
	var out map[string]string
	for _, kv := range defaults {
		k, v := kv[0], kv[1]
		if strings.TrimSpace(env[k]) != "" {
			continue
		}
		if cur, ok := os.LookupEnv(k); ok && strings.TrimSpace(cur) != "" {
			continue
		}
		if out == nil {
			out = maps.Clone(env)
			if out == nil {
				out = make(map[string]string, len(defaults))
			}
		}
		out[k] = v
	}
	if out == nil {
		return env
	}
	return out
}

func ensureMLXHubCacheEnv(env map[string]string, outDir string) (map[string]string, error) {
	cands := []string{env["HF_HUB_CACHE"], os.Getenv("HF_HUB_CACHE")}
	for _, raw := range []string{env["HF_HOME"], os.Getenv("HF_HOME")} {
		if raw != "" {
			cands = append(cands, evidence.JoinRaw(raw, "hub"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cands = append(cands, filepath.Join(home, ".cache", "huggingface", "hub"))
	}
	for _, cand := range cands {
		if cand != "" && fileio.IsDir(cand) {
			return env, nil
		}
	}
	if outDir == "" {
		return env, nil
	}
	cacheDir := filepath.Join(outDir, "hf-hub-cache")
	if os.MkdirAll(cacheDir, 0o755) != nil {
		return nil, provisioning.NewPrepError("io_error", 4, nil)
	}
	out := maps.Clone(env)
	out["HF_HUB_CACHE"] = cacheDir
	return out, nil
}

func vllmVenvSupportsMetal(executable string) string {
	venvDir := engines.ResolveVenvDir(executable)
	if venvDir == "" {
		return ""
	}
	if engines.HasVenvPackage(venvDir, "vllm-metal") {
		return "metal"
	}
	for _, lib := range []string{"lib", "lib64"} {
		for _, ent := range readDirEntries(filepath.Join(venvDir, lib)) {
			if strings.HasPrefix(strings.ToLower(ent.Name()), "python") && fileio.IsDir(filepath.Join(venvDir, lib, ent.Name(), "site-packages", "vllm_metal")) {
				return "metal"
			}
		}
	}
	if engines.HasVenvPackage(venvDir, "vllm") {
		return "cpu"
	}
	return ""
}

func prepareInstallation(ctx context.Context, opts ServePrepareOptions, model, outDir string, port int, system string, pre *preloadedGGUF) (ServePlan, error) {
	instPath := opts.InstallationPath
	if fileio.IsDir(instPath) {
		instPath = evidence.JoinRaw(instPath, "installation.json")
	}
	installation, err := engines.ReadInstallation(instPath)
	if err != nil {
		return ServePlan{}, wrapPrepError(err)
	}
	family := strVal(installation["family"])
	caps, _ := engine.CapabilitiesOf(family)
	formalMLX := opts.Formal && caps.SupportsFormalMode
	if formalMLX && opts.ContextSize > MaxGenerationTokens {
		limit := MaxGenerationTokens
		return ServePlan{}, contextUnsupportedErr(opts.ContextSize, &limit)
	}
	var formalExtra []string
	if formalMLX && len(opts.ExtraArgs) > 0 {
		sanitized, sErr := SanitizeExtraArgs(opts.ExtraArgs)
		if sErr != nil {
			return ServePlan{}, provisioning.NewPrepError(sErr.Error(), 2, nil)
		}
		if formalExtra, err = PrepareFormalMLXExtraArgs(sanitized); err != nil {
			return ServePlan{}, err
		}
	}

	resolvedModel, comps, polystrataCfg, served, modelKind, backend := model, llamaCppCompanions{}, "", "", "", ""
	switch {
	case isStrataFamily(family):
		resolvedModel, polystrataCfg, served, modelKind, err = prepareStrataModel(ctx, installation, model, outDir, opts.ContextSize, port, system, opts, pre)
	case family == "llama-cpp":
		served, comps, err = validateGGUFServeModel(ctx, opts.ModelPath, model, opts.ContextSize, pre)
		modelKind = "gguf"
		if err == nil && system == "Darwin" {
			backend = defaultLlamaCppBackend(ctx, strVal(installation["executable"]), "Darwin", opts)
		}
	case family == "ninfer":
		served, err = validateNinferServeModel(model, opts.ContextSize)
		modelKind = "ninfer"
	case engine.SupportsFormat(family, engine.ModelFormatGGUF) && engine.SupportsFormat(family, engine.ModelFormatDirectory):
		if fileio.IsDir(model) {
			if err = CheckDirectoryEngineCompat(family, model, system, system == "Darwin"); err == nil {
				if maximum := directoryContextLimit(model); maximum == nil || opts.ContextSize > *maximum {
					err = contextUnsupportedErr(opts.ContextSize, maximum)
				} else {
					served, modelKind = pathBaseRaw(model), "directory"
				}
			}
		} else {
			served, _, err = validateGGUFServeModel(ctx, opts.ModelPath, model, opts.ContextSize, pre)
			modelKind = "gguf"
		}
		if err == nil {
			if hw, ok := engine.HardwareOf(family); ok && hw.DefaultBackend != "" {
				backend = hw.DefaultBackend
			}
		}
	case engine.SupportsFormat(family, engine.ModelFormatGGUF):
		served, _, err = validateGGUFServeModel(ctx, opts.ModelPath, model, opts.ContextSize, pre)
		modelKind = "gguf"
		if err == nil {
			if hw, ok := engine.HardwareOf(family); ok && hw.DefaultBackend != "" {
				backend = hw.DefaultBackend
			}
		}
	case isDirectoryFamily(family):
		if !fileio.IsDir(model) {
			err = provisioning.NewPrepError("invalid_input", 2, nil)
		} else {
			hasMetal := system == "Darwin" && (strVal(installation["executable"]) == "" || vllmVenvSupportsMetal(strVal(installation["executable"])) != "cpu")
			if err = CheckDirectoryEngineCompat(family, model, system, hasMetal); err == nil {
				if maximum := directoryContextLimit(model); maximum == nil || opts.ContextSize > *maximum {
					err = contextUnsupportedErr(opts.ContextSize, maximum)
				} else {
					served, modelKind = pathBaseRaw(model), "directory"
				}
			}
		}
	default:
		err = provisioning.NewPrepError("serve_family_unsupported", 2, nil)
	}
	if err == nil && family == "splash" && modelKind == "gguf" {
		err = preflightSplashModelWithPreloaded(ctx, model, splashPreflightExtraArgs(opts), envMapFromInstallation(installation), pre)
	}
	if err != nil {
		return ServePlan{}, err
	}

	var omlxBase string
	if family == "omlx" {
		if outDir == "" {
			return ServePlan{}, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		if omlxBase = filepath.Join(outDir, "omlx-base"); os.MkdirAll(omlxBase, 0o755) != nil {
			return ServePlan{}, provisioning.NewPrepError("io_error", 4, nil)
		}
	}
	launchInst := installation
	if family == "mlx-lm" {
		if instDir := filepath.Dir(instPath); instDir != "" {
			if roots, _ := stringSliceFromAny(installation["runtime_roots"]); !slices.Contains(roots, instDir) {
				launchInst = maps.Clone(installation)
				launchInst["runtime_roots"] = append(roots, instDir)
			}
		}
	}
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: launchInst, ModelPath: resolvedModel, PLEPaths: comps.plePaths, MMProjPaths: comps.mmprojPaths, ServedModel: served,
		ContextSize: opts.ContextSize, Port: port, PolystrataConfig: polystrataCfg, OMLXBasePath: omlxBase,
		Standalone: !formalMLX, Backend: backend, System: system, StateDir: opts.StateDir, DarwinNoMetal: opts.DarwinNoMetal,
	})
	if err != nil {
		return ServePlan{}, err
	}
	argv, envMap := spec.Argv, envMapFromInstallation(installation)
	if len(formalExtra) > 0 {
		argv = MergeExtraServiceFlags(family, argv, formalExtra)
	}
	if !formalMLX && family == "mlx-lm" && engines.MLXArgsUseVLMServer(argv) {
		envMap = applyMLXVLMStandaloneEnvDefaults(envMap)
	}
	if hw, ok := engine.HardwareOf(family); ok && hw.AppleSiliconOnly {
		if envMap, err = ensureMLXHubCacheEnv(envMap, outDir); err != nil {
			return ServePlan{}, err
		}
	}
	return newServePlan(argv, envMap, spec.WorkingDirectory, port, model, modelKind, opts.ContextSize, family, LocalAdapter, true), nil
}

func listMatchingDirNames(dir, pattern string, ci bool) []string {
	if ci {
		pattern = strings.ToLower(pattern)
	}
	var out []string
	for _, entry := range readDirEntries(dir) {
		cand := entry.Name()
		if ci {
			cand = strings.ToLower(cand)
		}
		if ok, mErr := filepath.Match(pattern, cand); mErr == nil && ok {
			out = append(out, entry.Name())
		}
	}
	return out
}

func LlamaCppBundledBackends(exePath, system string) map[string]bool {
	if exePath == "" {
		return nil
	}
	parent, _ := splitRawParentBase(exePath)
	var libs []string
	switch system {
	case "Darwin":
		libs = listMatchingDirNames(parent, "libggml*.dylib", false)
	case "Windows":
		libs = listMatchingDirNames(parent, "*ggml*.dll", true)
	default:
		dirs := []string{parent}
		if gp, name := splitRawParentBase(parent); name == "bin" {
			dirs = append(dirs, evidence.JoinRaw(gp, "lib"))
		}
		for _, d := range dirs {
			if fileio.IsDir(d) {
				libs = append(libs, listMatchingDirNames(d, "libggml*.so*", false)...)
			}
		}
	}
	if len(libs) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, name := range libs {
		low := strings.ToLower(name)
		if system == "Darwin" {
			if low == "libggml-metal.dylib" {
				out["metal"] = true
			}
			continue
		}
		if strings.Contains(low, "cuda") {
			out["cuda"] = true
		}
		if strings.Contains(low, "hip") || strings.Contains(low, "rocm") {
			out["hip"] = true
		}
	}
	return out
}

func defaultLlamaCppBackend(ctx context.Context, exePath, system string, opts ServePrepareOptions) string {
	bundled := LlamaCppBundledBackends(exePath, system)
	if system == "Darwin" {
		if (bundled != nil && !bundled["metal"]) || (exePath != "" && darwinConfirmedNoMetal(ctx, system, opts.DarwinNoMetal)) {
			return "cpu"
		}
		return "metal"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	nvProbe := opts.NVIDIAProbe
	if nvProbe == nil {
		nvProbe = platforms.NVIDIASnapshot
	}
	if (bundled == nil || bundled["cuda"]) && strVal(nvProbe(ctx)["status"]) == "observed" {
		return "cuda"
	}
	amdProbe := opts.AMDProbe
	if amdProbe == nil {
		amdProbe = amdSnapshotHost
	}
	if (bundled == nil || bundled["hip"]) && strVal(amdProbe(ctx, system)["status"]) == "observed" {
		return "hip"
	}
	return "cpu"
}
