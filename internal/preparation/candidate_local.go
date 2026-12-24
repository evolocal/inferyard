package preparation

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/tuning"
)

var (
	candDeviceIDs              = map[string]string{"Darwin": "LAB-MACOS-001", "Linux": "LAB-LINUX-001", "Windows": "LAB-WINDOWS-001"}
	validAutoTuneSources       = map[string]bool{"strata_auto": true, "splash_auto": true, "llama_cpp_auto": true, "mlx_lm_auto": true, "vllm_auto": true, "inferyard_sweep": true, "manual": true}
	validAutoTuneAnswerClasses = map[string]bool{"exact": true, "placement": true, "nonrepeatable": true, "quality": true}
	validAutoTuneModes         = map[string]bool{"quick": true, "thorough": true}
)

// CreateCandidate routes `inferyard config create` between local-engine batch creation and community/context-speed creation.
func CreateCandidate(ctx context.Context, opts CreateCandidateOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if opts.Installation != "" || (opts.Model != "" && opts.Profile == "" && opts.Preflight == "" && opts.Workspace == "") {
		return CreateLocalCandidates(ctx, opts)
	}
	if opts.PromptCache != "" {
		return nil, provisioning.NewPrepError("local_engine_installation_required", 2, nil)
	}
	return CreateCommunityCandidate(ctx, opts)
}

func candRequirePlatform(system, arch string, allowed ...provisioning.PlatformPair) (provisioning.PlatformPair, error) {
	cur := provisioning.NativePlatform()
	if system != "" {
		cur.System = normalizeHostOS(system)
	}
	if arch != "" {
		a := strings.ToLower(strings.TrimSpace(arch))
		cur.Arch = firstNonEmpty(map[string]string{"amd64": "x64", "x86_64": "x64", "x64": "x64", "arm64": "arm64", "aarch64": "arm64"}[a], strings.TrimSpace(arch))
	}
	if slices.Contains(allowed, cur) {
		return cur, nil
	}
	return cur, provisioning.NewPrepError("unsupported_platform", 2, nil)
}

func candEffectivePort(opts CreateCandidateOptions) (int, error) {
	if opts.Endpoint != "" && config.ValidateEndpoint(opts.Endpoint) != nil {
		return 0, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if opts.Port != nil {
		return validatePort(opts.Port)
	}
	if u, err := url.Parse(opts.Endpoint); opts.Endpoint != "" && err == nil && u.Port() != "" {
		if p, err := strconv.Atoi(u.Port()); err == nil && p >= 1 && p <= 65535 {
			return p, nil
		}
	}
	return DefaultServePort, nil
}

func candEffectiveReasoningMode(opts CreateCandidateOptions) (string, error) {
	if opts.ReasoningMode != "" && opts.ReasoningEffort != "" && opts.ReasoningMode != opts.ReasoningEffort {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return firstNonEmpty(opts.ReasoningMode, opts.ReasoningEffort), nil
}

func candValidateResultsDir(raw, out string) (string, error) {
	results, err := evidence.ResolvePath(raw)
	if err != nil || (out != "" && fileio.IsWithinRoot(results, out)) || (fileio.ExistsLstat(results) && !fileio.IsDir(results)) {
		return "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return results, nil
}

func candBaseDetails(outPath string) map[string]any {
	return map[string]any{"out": outPath, "model_requests_sent": int64(0), "ready_to_run": false}
}

func candEnvironmentSnapshot(ctx context.Context, probe func(context.Context) (map[string]any, error)) map[string]any {
	if probe == nil {
		if ctx == nil {
			ctx = context.Background()
		}
		probe = func(c context.Context) (map[string]any, error) { return platforms.EnvironmentSnapshot(c, nil) }
	}
	if snap, err := probe(ctx); err == nil && snap != nil {
		return snap
	}
	return map[string]any{}
}

func candReadGGUFTemplate(modelPath string) (map[string]any, []byte, error) {
	md, err := config.ReadGGUFMetadata(modelPath)
	if err != nil {
		var pe *os.PathError
		var se *os.SyscallError
		if errors.As(err, &pe) || errors.As(err, &se) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil, nil, err
		}
		return nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	for _, key := range []string{"tokenizer.chat_template", "tokenizer.chat_template.default"} {
		if tpl, ok := md[key].(string); ok && strings.TrimSpace(tpl) != "" && utf8.ValidString(tpl) {
			return md, []byte(tpl), nil
		}
	}
	return nil, nil, provisioning.NewPrepError("model_chat_template_required", 2, nil)
}

func candIsRegisteredBundleRef(raw string) bool {
	_, err := os.Stat(raw)
	return !filepath.IsAbs(raw) && err != nil
}

func candResolveRegisteredBundle(spec string) (string, []byte, map[string]any, error) {
	if strings.TrimSpace(spec) == "" {
		return "", nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	known, err := bundles.BundleNames()
	if err != nil {
		return "", nil, nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	if !slices.Contains(known, spec) {
		return "", nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	raw, err := bundles.BundleBytes(spec)
	if err != nil {
		return "", nil, nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	doc, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		return "", nil, nil, provisioning.NewPrepError("package_resource_invalid", 4, nil)
	}
	return spec, raw, doc, nil
}

func candLoadLocalBundle(bundlePath string) (map[string]any, error) {
	raw, err := config.ReadDocument(bundlePath)
	if err != nil {
		return nil, err
	}
	return bundles.ValidateBundleBytes(raw)
}

func candRequestedTargetPairs(opts CreateCandidateOptions) ([][2]string, error) {
	bs, osList := opts.Bundles, opts.Outs
	if len(bs) == 0 && opts.Bundle != "" {
		bs = []string{opts.Bundle}
	}
	if len(osList) == 0 && opts.Out != "" {
		osList = []string{opts.Out}
	}
	if len(bs) == 0 || len(bs) != len(osList) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	pairs := make([][2]string, len(bs))
	for i := range bs {
		if bs[i] == "" || osList[i] == "" {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		pairs[i] = [2]string{bs[i], osList[i]}
	}
	return pairs, nil
}

func candBundleHasSVG(bundle map[string]any) bool {
	return slices.ContainsFunc(mapSliceFromAny(bundle["cases"]), func(cm map[string]any) bool { return strVal(cm["category"]) == "svg" })
}

func candBundleTargetMaxTokens(bundle map[string]any, mode string) int {
	hints, hasSVG := bundles.EffectiveExecutionHints(bundle, ""), candBundleHasSVG(bundle)
	key, svgDef, baseDef := "default_max_tokens", DefaultContextSize, 512
	if mode == "on" {
		key, svgDef, baseDef = "reasoning_max_tokens", MaxGenerationTokens, 4096
	}
	if v, ok := strictInt(hints[key]); ok && v > 0 {
		return int(v)
	}
	return map[bool]int{true: svgDef, false: baseDef}[hasSVG]
}

func candResolveBundleMaxTokens(bundle map[string]any, contextSize int, explicit *int, mode string) int {
	if explicit != nil {
		return *explicit
	}
	return min(candBundleTargetMaxTokens(bundle, mode), max(1, contextSize-min(256, contextSize/2)), MaxGenerationTokens)
}

func candDefaultBundleTimeoutSeconds(bundle map[string]any, mode string) int {
	return map[bool]int{true: 1200, false: 600}[mode == "on" && candBundleHasSVG(bundle)]
}

// --- Local Engine Batch Candidate Creation ---

type candBundleTarget struct {
	resolvedPath, out, rawOut string
	bundle                    map[string]any
	bundleRaw                 []byte
}

type candBatchContext struct {
	opts                                                                                       CreateCandidateOptions
	installation, runtime, environment                                                         map[string]any
	inferredMode, engineLocator, family, system, modelInput, results, resolvedMode, budgetMode string
	port, batchContext                                                                         int
	reusingManaged                                                                             bool
	polystrataMinCtx                                                                           *int
}

type candPreparedLaunch struct {
	model, cwd, served, backend, fallbackTokenizer, polystrataCfgPath, polystrataCfgSHA, polystrataLogPath, omlxBase string
	args                                                                                                             []string
	context                                                                                                          int
	derivedPolystrataCfg                                                                                             map[string]any
}

type candAdoptedService struct {
	args                                                                []string
	cwd, served, fallbackTokenizer, polystrataCfgPath, polystrataCfgSHA string
	context                                                             int
}

func candModelKind(modelPath string) (string, error) {
	info, err := os.Stat(modelPath)
	if err == nil && info.IsDir() {
		return "directory", nil
	}
	if err == nil && info.Mode().IsRegular() {
		if k := map[string]string{".gguf": "gguf", ".strata": "strata", ".ninfer": "ninfer"}[lowerSuffix(modelPath)]; k != "" {
			return k, nil
		}
		if config.HasGGUFMagic(modelPath) {
			return "gguf", nil
		}
	}
	return "", provisioning.NewPrepError("local_engine_model_unreadable", 2, nil)
}

func candBuildLlamaCppInstallation(exePath string) (map[string]any, error) {
	if exePath == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	if !filepath.IsAbs(exePath) {
		return nil, &evidence.PreflightError{Code: "local_engine_absolute_path_required"}
	}
	if info, err := os.Stat(exePath); err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	} else if !info.Mode().IsRegular() {
		return nil, &evidence.PreflightError{Code: "local_engine_executable_invalid"}
	}
	parentRaw, _ := splitRawParentBase(exePath)
	cwdResolved := resolveStrictOrEmpty(parentRaw)
	if cwdResolved == "" || !fileio.IsDir(cwdResolved) {
		return nil, &evidence.PreflightError{Code: "local_engine_cwd_invalid"}
	}
	resolvedExe := resolveStrictOrEmpty(exePath)
	if resolvedExe == "" {
		return nil, &evidence.PreflightError{Code: "local_engine_locator_missing"}
	}
	parent, _ := splitRawParentBase(resolvedExe)
	roots := []any{parent}
	if gp, baseName := splitRawParentBase(parent); fileio.IsLinkedPath(exePath) && baseName == "bin" {
		if sib := evidence.JoinRaw(gp, "lib"); isRealDir(sib) {
			if libRes := resolveStrictOrEmpty(sib); libRes != "" && libRes != parent {
				roots = append(roots, libRes)
			}
		}
	}
	family := "llama-cpp"
	if inferred, ok := engine.InferFamilyFromBinary(exePath); ok {
		family = inferred
	}
	return config.ValidateInstallationDeclaration(map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": family,
		"executable": filepath.Clean(exePath), "working_directory": cwdResolved, "runtime_roots": roots, "environment": map[string]any{},
	})
}

func candResolveEngineSource(ctx context.Context, opts CreateCandidateOptions) (map[string]any, map[string]any, string, string, error) {
	var inst map[string]any
	var inferredMode, locator string
	var err error
	switch {
	case opts.Installation != "":
		locator = opts.Installation
		if fileio.IsDir(locator) {
			locator = evidence.JoinRaw(locator, "installation.json")
		}
		inst, err = engines.ReadInstallation(locator)
	case opts.RuntimeReceipt != "":
		prof, exePath, _, vErr := verifyReceipt(opts.RuntimeReceipt, "", true)
		if vErr != nil {
			return nil, nil, "", "", wrapPrepError(vErr)
		}
		inferredMode, locator = prof.mode, opts.RuntimeReceipt
		inst, err = candBuildLlamaCppInstallation(exePath)
	case opts.Engine != "":
		if locator, err = evidence.ResolvePathStrict(opts.Engine); err != nil {
			return nil, nil, "", "", provisioning.NewPrepError("local_engine_locator_missing", 2, nil)
		}
		inst, err = candBuildLlamaCppInstallation(locator)
	default:
		return nil, nil, "", "", provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err != nil {
		return nil, nil, "", "", wrapPrepError(err)
	}
	rt, _, err := config.FreezeInstallation(ctx, inst)
	return inst, rt, inferredMode, locator, wrapPrepError(err)
}

func candExtractBundleTargets(opts CreateCandidateOptions, engineLocator, modelInput, results string) ([]candBundleTarget, error) {
	pairs, err := candRequestedTargetPairs(opts)
	if err != nil {
		return nil, err
	}
	resolvedOuts, seenBundles, targets := map[string]bool{}, map[string]bool{}, make([]candBundleTarget, 0, len(pairs))
	for _, pair := range pairs {
		rawBundle, rawOut := pair[0], pair[1]
		var bundleKey string
		var target candBundleTarget
		if candIsRegisteredBundleRef(rawBundle) {
			regName, rawBytes, doc, rErr := candResolveRegisteredBundle(rawBundle)
			if rErr != nil {
				return nil, rErr
			}
			out, vErr := validateNewOutPath(rawOut, []string{engineLocator, modelInput}, true)
			if vErr != nil {
				return nil, vErr
			}
			bundleKey, target = "registered:"+regName, candBundleTarget{
				resolvedPath: filepath.Join(out, strVal(doc["bundle_id"])+".json"), bundle: doc, out: out, rawOut: rawOut, bundleRaw: rawBytes,
			}
		} else {
			out, vErr := validateNewOutPath(rawOut, []string{engineLocator, modelInput, rawBundle}, true)
			if vErr != nil {
				return nil, vErr
			}
			provisioning.SyncWorkspaceBundlePath(rawBundle)
			resolvedBundle, rErr := evidence.ResolvePathStrict(rawBundle)
			if rErr != nil {
				return nil, provisioning.NewPrepError("invalid_input", 2, nil)
			}
			doc, lErr := candLoadLocalBundle(resolvedBundle)
			if lErr != nil {
				return nil, lErr
			}
			bundleKey, target = resolvedBundle, candBundleTarget{resolvedPath: resolvedBundle, bundle: doc, out: out, rawOut: rawOut}
		}
		if resolvedOuts[target.out] {
			return nil, provisioning.NewPrepError("output_exists", 2, nil)
		}
		if fileio.IsWithinRoot(results, target.out) || seenBundles[bundleKey] {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		resolvedOuts[target.out], seenBundles[bundleKey], targets = true, true, append(targets, target)
	}
	return targets, nil
}

func candQwen4PreparedReasoningMode(modelInput string) string {
	cfgFile := selectPolystrataConfig(modelInput)
	parsed, err := readStrictJSON(cfgFile, "polystrata_config_invalid")
	payload, ok := asMap(parsed)
	if cfgFile == "" || err != nil || !ok || !config.IsQwen4Payload(payload) {
		return ""
	}
	for _, key := range []string{"reasoning_effort", "effort", "thinking"} {
		if e := payload[key]; e != nil && e != false && e != "" && e != 0 && e != int64(0) && e != float64(0) {
			if low := strings.ToLower(strings.TrimSpace(anyToString(e))); low == "off" || low == "none" || low == "false" {
				return "off"
			}
			return "on"
		}
	}
	return "on"
}

func candReadModelTemplate(modelPath, fallbackTokenizer string) (string, []byte, error) {
	if fileio.IsRegularFile(modelPath) && config.IsGGUFPath(modelPath) {
		md, raw, err := candReadGGUFTemplate(modelPath)
		if err != nil {
			return "", nil, err
		}
		return firstNonEmpty(strVal(md["general.name"]), pathStem(modelPath)), raw, nil
	}
	if fileio.IsRegularFile(modelPath) && lowerSuffix(modelPath) == ".ninfer" {
		info := platforms.InspectNinferFile(modelPath, "")
		if strVal(info["status"]) != "available" {
			return "", nil, provisioning.NewPrepError("invalid_or_unreadable_ninfer", 2, nil)
		}
		raw, ok := platforms.ReadNinferChatTemplate(modelPath)
		if !ok {
			return "", nil, provisioning.NewPrepError("local_engine_chat_template_unavailable", 2, nil)
		}
		return firstNonEmpty(strVal(info["name"]), pathStem(modelPath)), raw, nil
	}
	tryDir := func(dir string, files ...string) ([]byte, error) {
		var tokObj map[string]any
		for _, p := range files {
			if !fileio.IsRegularFile(p) {
				continue
			}
			if lowerSuffix(p) == ".json" {
				parsed, err := readStrictJSON(p, "invalid_input")
				obj, ok := asMap(parsed)
				if err != nil || !ok {
					return nil, err
				}
				if val := strVal(obj["chat_template"]); strings.TrimSpace(val) != "" {
					return []byte(val), nil
				}
				tokObj = obj
			} else if raw, err := os.ReadFile(p); err != nil {
				return nil, err
			} else if strings.TrimSpace(string(raw)) != "" {
				return raw, nil
			}
		}
		if tokObj != nil {
			if custom, ok := platforms.ReadCustomTokenizerChatTemplate(dir, tokObj); ok {
				return custom, nil
			}
		}
		return nil, nil
	}
	if fallbackTokenizer != "" && fileio.IsRegularFile(fallbackTokenizer) {
		dir, _ := splitRawParentBase(fallbackTokenizer)
		if tpl, err := tryDir(dir, fallbackTokenizer); err != nil || tpl != nil {
			return pathBaseRaw(modelPath), tpl, err
		}
	}
	for _, dir := range []string{modelPath, evidence.JoinRaw(modelPath, "tokenizer"), fallbackTokenizer} {
		if dir != "" && fileio.IsDir(dir) {
			if tpl, err := tryDir(dir, evidence.JoinRaw(dir, "tokenizer_config.json"), evidence.JoinRaw(dir, "chat_template.jinja")); err != nil || tpl != nil {
				return pathBaseRaw(modelPath), tpl, err
			}
		}
	}
	return "", nil, provisioning.NewPrepError("local_engine_chat_template_unavailable", 2, nil)
}

func candAdoptRunningManagedService(bctx *candBatchContext, spec candPreparedLaunch) (*candAdoptedService, error) {
	probe := bctx.opts.ProcessProbe
	if probe == nil {
		probe = platforms.InspectLiveProcess
	}
	snap, err := probe(*bctx.opts.ServicePID)
	if err != nil || !snap.SameUser || len(snap.Argv) == 0 || snap.Executable == "" || snap.CWD == "" {
		return nil, provisioning.NewPrepError("local_engine_service_unavailable", 2, nil)
	}
	if !engines.ExecutableMatches(bctx.family, snap.Executable, strVal(bctx.installation["executable"])) {
		return nil, provisioning.NewPrepError("local_engine_executable_mismatch", 2, nil)
	}
	if bctx.family == "omlx" && engines.IsOMLXRewrittenArgv(snap.Argv) {
		return nil, provisioning.NewPrepError("local_engine_startup_mismatch", 2, nil)
	}
	args, cwd := append([]string(nil), snap.Argv[1:]...), snap.CWD
	if !isStrataFamily(bctx.family) {
		if rtInst, ok := asMap(bctx.runtime["installation"]); ok && cwd != strVal(rtInst["working_directory"]) {
			rtInst["working_directory"], bctx.installation["working_directory"] = cwd, cwd
		}
		if info, isBundled, err := engines.InspectBundledServeRuntimeExec(bctx.family, strVal(bctx.installation["executable"]), snap.Argv); err != nil {
			return nil, wrapPrepError(err)
		} else if isBundled {
			return candAdoptBundledServeRuntime(bctx, spec, snap, cwd, info)
		}
		drv, okDrv := engine.Lookup(bctx.family)
		lb, okLB := engine.As[engine.LaunchArgBuilder](drv)
		if !okDrv || !okLB {
			return nil, provisioning.NewPrepError("local_engine_family_unsupported", 2, nil)
		}
		ctxFlags := lb.ContextFlags()
		adoptedCtx := spec.context
		if len(ctxFlags) > 0 {
			if obsCtx, found, err := engines.OptionalStartupArgValue(args, ctxFlags); err != nil {
				return nil, wrapPrepError(err)
			} else if found {
				if parsed, pErr := strconv.Atoi(strings.TrimSpace(obsCtx)); pErr != nil || parsed <= 0 {
					return nil, provisioning.NewPrepError("invalid_input", 2, nil)
				} else {
					adoptedCtx = parsed
				}
			}
		}
		obsServed, found, err := engines.OptionalStartupArgValue(args, []string{"-a", "--alias", "--served-model-name"})
		if err != nil {
			return nil, wrapPrepError(err)
		}
		if !found && slices.Contains(lb.ModelOptionFlags(), "--model-dir") {
			obsServed, found, err = engines.OptionalStartupArgValue(args, []string{"--model"})
			if err != nil {
				return nil, wrapPrepError(err)
			}
		}
		return &candAdoptedService{
			args: args, cwd: cwd, context: adoptedCtx,
			served: firstNonEmpty(map[bool]string{true: strings.TrimSpace(obsServed)}[found], spec.served), fallbackTokenizer: spec.fallbackTokenizer,
		}, nil
	}
	var tail []string
	if len(args) > 1 {
		tail = args[1:]
	}
	rawCfg, found, err := engines.OptionalStartupArgValue(tail, []string{"--config"})
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if !found || rawCfg == "" {
		return nil, provisioning.NewPrepError("polystrata_config_required", 2, nil)
	}
	psCfgPath, err := evidence.ResolvePathStrict(rawCfg)
	rawBytes, rErr := os.ReadFile(psCfgPath)
	parsed, pErr := readStrictJSON(psCfgPath, "polystrata_config_invalid")
	payload, ok := asMap(parsed)
	if err != nil || rErr != nil || pErr != nil || !ok {
		return nil, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
	}
	runningAsset, existingCtx, _, runningTok, err := inspectStrataOrPoly(bctx.family == "strata", payload, polystrataBases(bctx.installation, psCfgPath), true)
	if err != nil {
		return nil, wrapPrepError(err)
	}
	if firstNonEmpty(runningAsset, fallbackConfigDirAsset(psCfgPath)) != spec.model {
		return nil, provisioning.NewPrepError("local_engine_model_argument_mismatch", 2, nil)
	}
	adoptedCtx := UpstreamDefaultContext
	if existingCtx != nil {
		adoptedCtx = int(*existingCtx)
	}
	return &candAdoptedService{
		args: args, cwd: cwd, context: adoptedCtx, served: firstNonEmpty(strings.TrimSpace(strVal(payload["model_name"])), spec.served),
		fallbackTokenizer: firstNonEmpty(spec.fallbackTokenizer, runningTok), polystrataCfgPath: psCfgPath, polystrataCfgSHA: evidence.SHA256Bytes(rawBytes),
	}, nil
}

func candAdoptBundledServeRuntime(
	bctx *candBatchContext, spec candPreparedLaunch, snap platforms.LiveProcessSnapshot, cwd string, info engines.BundledServeRuntimeInfo,
) (*candAdoptedService, error) {
	if info.Port > 0 && bctx.port > 0 && info.Port != bctx.port {
		return nil, provisioning.NewPrepError("local_engine_startup_mismatch", 2, nil)
	}
	if !engines.BundledServePreparedDirMatchesModel(info.PreparedDir, spec.model) {
		return nil, provisioning.NewPrepError("local_engine_model_argument_mismatch", 2, nil)
	}
	adoptedCtx := spec.context
	if info.HasMaxContext {
		parsed, pErr := strconv.Atoi(strings.TrimSpace(info.MaxContext))
		if pErr != nil || parsed <= 0 {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		adoptedCtx = parsed
	}
	liveModel := strings.TrimSpace(info.Model)
	if info.HasModel && liveModel == "" {
		return nil, provisioning.NewPrepError("local_engine_startup_mismatch", 2, nil)
	}
	adoptedServed := firstNonEmpty(strings.TrimSpace(info.ServedModelName), liveModel, spec.served)
	launch, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: bctx.installation,
		ModelPath:    spec.model,
		ServedModel:  adoptedServed,
		ContextSize:  adoptedCtx,
		Port:         cmp.Or(bctx.port, info.Port),
		Backend:      spec.backend,
		System:       bctx.system,
		Standalone:   true,
	})
	if err != nil {
		return nil, err
	}
	rebuiltArgs := append([]string(nil), launch.StartupArgs...)
	if liveModel != "" {
		builtModel, hasBuiltModel, mErr := engines.OptionalStartupArgValue(rebuiltArgs, []string{"--model"})
		if mErr != nil {
			return nil, wrapPrepError(mErr)
		}
		if !hasBuiltModel || builtModel != liveModel {
			rebuiltArgs = rewriteStartupOption(rebuiltArgs, []string{"--model"}, "--model", liveModel)
		}
		if adoptedServed != "" && adoptedServed != liveModel {
			rebuiltArgs = rewriteStartupOption(rebuiltArgs, []string{"--served-model-name"}, "--served-model-name", adoptedServed)
			if !slices.Contains(rebuiltArgs, "--announce-served-name") {
				rebuiltArgs = append(rebuiltArgs, "--announce-served-name")
			}
		}
	}
	if len(info.ExtraArgs) > 0 {
		rebuiltArgs = appendNonConflictingBundledExtraArgs(bctx.family, rebuiltArgs, info.ExtraArgs)
	}
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family:             bctx.family,
		ExpectedExecutable: strVal(bctx.installation["executable"]),
		ExpectedCWD:        cwd,
		DeclarationCWD:     strVal(bctx.installation["working_directory"]),
		StartupArgs:        rebuiltArgs,
		ModelPath:          spec.model,
		ContextSize:        adoptedCtx,
		Executable:         snap.Executable,
		Argv:               snap.Argv,
		CWD:                snap.CWD,
		PlatformSystem:     bctx.system,
	}); err != nil {
		return nil, wrapPrepError(err)
	}
	return &candAdoptedService{
		args:              rebuiltArgs,
		cwd:               cwd,
		context:           adoptedCtx,
		served:            adoptedServed,
		fallbackTokenizer: spec.fallbackTokenizer,
	}, nil
}

func appendNonConflictingBundledExtraArgs(family string, base, extra []string) []string {
	var modelFlags []string
	if drv, ok := engine.Lookup(family); ok {
		if lb, ok := engine.As[engine.LaunchArgBuilder](drv); ok {
			modelFlags = lb.ModelOptionFlags()
		}
	}
	existing := make(map[string]bool, len(base))
	for _, tok := range base {
		opt, _, _ := strings.Cut(tok, "=")
		if strings.HasPrefix(opt, "-") && !slices.Contains(modelFlags, opt) {
			existing[opt] = true
		}
	}
	out := append([]string(nil), base...)
	for i := 0; i < len(extra); {
		opt, _, hasEq := strings.Cut(extra[i], "=")
		if strings.HasPrefix(opt, "-") && existing[opt] {
			if hasEq {
				i++
			} else if i+1 < len(extra) && isValueToken(extra[i+1]) {
				i += 2
			} else {
				i++
			}
			continue
		}
		out = append(out, extra[i])
		i++
	}
	return out
}

func candInferLlamaCppBackend(ctx context.Context, args []string, system, exePath string, opts CreateCandidateOptions) string {
	ngl, hasNGL := startupOptionValue(args, []string{"-ngl", "--gpu-layers", "--n-gpu-layers"})
	if low := strings.ToLower(strings.TrimSpace(ngl)); (hasNGL && (low == "0" || low == "none")) || (system != "Darwin" && !hasNGL) {
		return "cpu"
	}
	backend := defaultLlamaCppBackend(ctx, exePath, system, ServePrepareOptions{System: opts.System, DarwinNoMetal: opts.DarwinNoMetal, NVIDIAProbe: opts.NVIDIAProbe, AMDProbe: opts.AMDProbe})
	if backend == "cpu" && system != "Darwin" && hasNGL {
		if bundled := LlamaCppBundledBackends(exePath, system); len(bundled) == 1 {
			for k := range bundled {
				return k
			}
		}
	}
	return backend
}

func candResolveTargetLaunch(ctx context.Context, bctx *candBatchContext, out string, cachedAdopted *candAdoptedService) (candPreparedLaunch, *candAdoptedService, error) {
	var spec candPreparedLaunch
	if isStrataFamily(bctx.family) {
		candParent, _ := splitRawParentBase(out)
		logRoot := candParent
		if gp, name := splitRawParentBase(candParent); name == "candidates" {
			logRoot = gp
		}
		psLogPath := filepath.Join(logRoot, "logs", "polystrata-engine.log")
		res, err := ResolvePolystrataModel(PolystrataResolveOptions{
			Ctx: ctx, Installation: bctx.installation, ModelInput: bctx.modelInput, OutDir: out,
			ContextSize: bctx.opts.ContextSize, System: bctx.system, ServedModel: bctx.opts.ServedModel,
			Port: bctx.port, IncludeVision: BoolPtr(false), ManagedLogPath: psLogPath, MinContext: bctx.polystrataMinCtx, GPUProbe: bctx.opts.GPUProbe,
		})
		if err != nil {
			return candPreparedLaunch{}, cachedAdopted, err
		}
		var cfgBytes []byte
		if res.DerivedConfig != nil {
			cfgBytes, err = canonicaljson.MarshalCompact(res.DerivedConfig)
		} else {
			cfgBytes, err = os.ReadFile(res.ConfigPath)
		}
		if err != nil {
			return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError("polystrata_config_invalid", 2, nil)
		}
		spec = candPreparedLaunch{
			model: res.ModelAsset, context: res.ContextSize, served: res.ServedModel, backend: res.Backend,
			fallbackTokenizer: res.FallbackTokenizer, polystrataCfgPath: res.ConfigPath,
			polystrataCfgSHA: evidence.SHA256Bytes(cfgBytes), derivedPolystrataCfg: res.DerivedConfig, polystrataLogPath: psLogPath,
		}
	} else {
		served := firstNonEmpty(bctx.opts.ServedModel, map[bool]string{true: pathBaseRaw(bctx.modelInput), false: "inferyard-local-model"}[bctx.family == "omlx"])
		backend := "cpu"
		if hw, ok := engine.HardwareOf(bctx.family); ok && hw.DefaultBackend != "" {
			backend = hw.DefaultBackend
		}
		switch {
		case bctx.family == "llama-cpp":
			if bctx.inferredMode != "" {
				backend = bctx.inferredMode
			} else if !bctx.reusingManaged {
				backend = defaultLlamaCppBackend(ctx, strVal(bctx.installation["executable"]), bctx.system, ServePrepareOptions{
					System: bctx.opts.System, DarwinNoMetal: bctx.opts.DarwinNoMetal, NVIDIAProbe: bctx.opts.NVIDIAProbe, AMDProbe: bctx.opts.AMDProbe,
				})
			}
		case bctx.system == "Darwin":
			backend = "metal"
		case bctx.family == "vllm" && bctx.system == "Linux":
			probeCtx, nvProbe := ctx, bctx.opts.NVIDIAProbe
			if probeCtx == nil {
				probeCtx = context.Background()
			}
			if nvProbe == nil {
				nvProbe = platforms.NVIDIASnapshot
			}
			if strVal(nvProbe(probeCtx)["status"]) == "observed" {
				backend = "cuda"
			}
		}
		spec = candPreparedLaunch{model: bctx.modelInput, context: bctx.batchContext, served: served, backend: backend}
	}

	if bctx.reusingManaged {
		if cachedAdopted == nil {
			var err error
			if cachedAdopted, err = candAdoptRunningManagedService(bctx, spec); err != nil {
				return candPreparedLaunch{}, nil, err
			}
		}
		spec.args, spec.cwd, spec.context, spec.served, spec.fallbackTokenizer =
			append([]string(nil), cachedAdopted.args...), cachedAdopted.cwd, cachedAdopted.context, cachedAdopted.served, cachedAdopted.fallbackTokenizer
		if isStrataFamily(bctx.family) {
			spec.polystrataCfgPath, spec.polystrataCfgSHA, spec.derivedPolystrataCfg = cachedAdopted.polystrataCfgPath, cachedAdopted.polystrataCfgSHA, nil
		} else if bctx.family == "llama-cpp" {
			spec.backend = candInferLlamaCppBackend(ctx, spec.args, bctx.system, strVal(bctx.installation["executable"]), bctx.opts)
		}
		return spec, cachedAdopted, nil
	}

	if bctx.family == "omlx" {
		spec.omlxBase = filepath.Join(out, "omlx-base")
	}
	var plePaths []string
	if bctx.family == "llama-cpp" {
		var err error
		if plePaths, err = resolveLlamaCppPLEPaths(spec.model); err != nil {
			return candPreparedLaunch{}, cachedAdopted, err
		}
	}
	launch, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: bctx.installation, ModelPath: spec.model, PLEPaths: plePaths, ServedModel: spec.served,
		ContextSize: spec.context, Port: bctx.port, PolystrataConfig: spec.polystrataCfgPath, OMLXBasePath: spec.omlxBase,
		Backend: spec.backend, System: bctx.system, StateDir: bctx.opts.MLXStateDir, DarwinNoMetal: bctx.opts.DarwinNoMetal,
	})
	if err != nil {
		return candPreparedLaunch{}, cachedAdopted, err
	}
	spec.args, spec.cwd = launch.StartupArgs, launch.WorkingDirectory
	csCaps, hasCSCaps := engine.CapabilitiesOf(bctx.family)
	isLocalCS := bctx.opts.Profile == "context-speed" && hasCSCaps && csCaps.UsesLocalContextSpeed
	if isLocalCS {
		spec.args = append(spec.args, "--max-cache-disk", "0")
	}
	if len(bctx.opts.ExtraArgs) > 0 {
		cleaned, cleanErr := SanitizeExtraArgsWithLAN(bctx.opts.ExtraArgs, false)
		if cleanErr != nil {
			return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError(cleanErr.Error(), 2, nil)
		}
		if isLocalCS {
			if vErr := ValidateSplashContextSpeedVariantArgs(cleaned); vErr != nil {
				return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError(vErr.Error(), 2, nil)
			}
		}
		if caps, ok := engine.CapabilitiesOf(bctx.family); ok && caps.SupportsFormalMode && !caps.SupportsFormalExtraArgs && evidence.ValidateFormalMLXExtraArgs(cleaned) != nil {
			return candPreparedLaunch{}, cachedAdopted, provisioning.NewPrepError("mlx_lm_extra_args_unsupported", 2, nil)
		}
		spec.args = MergeExtraServiceFlags(bctx.family, spec.args, cleaned)
	}
	return spec, cachedAdopted, nil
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
	engineSection := map[string]any{
		"adapter": LocalAdapter, "family": bctx.family, "backend": spec.backend,
		"installation_path": filepath.Join(target.out, "installation.json"), "installation_sha256": evidence.SHA256Bytes(runtimeBytes),
		"startup_args": stringsToAny(spec.args), "working_directory": spec.cwd,
		"environment": deepCopyAny(bctx.installation["environment"]), "served_model": spec.served,
	}
	if spec.polystrataCfgPath != "" {
		engineSection["polystrata_config_path"], engineSection["polystrata_config_sha256"] = spec.polystrataCfgPath, spec.polystrataCfgSHA
	}
	if bctx.opts.PromptCache != "" {
		engineSection["tuning"] = map[string]any{"prompt_cache": bctx.opts.PromptCache}
	}
	if spec, ok := engine.AutoTuneSpecOf(bctx.family); ok && spec.Supported && !spec.UsesOverlayConfig &&
		bctx.opts.AutoTune != nil && !bctx.opts.AutoTune.IsEmpty() {
		applyAutoTuneProvenance(engineSection, bctx.opts.AutoTune)
	}
	acOnline, hasAC := bctx.environment["ac_online"].(bool)
	if !hasAC {
		acOnline = true
	}
	conditions := map[string]any{
		"context_size": int64(spec.context), "cache_policy": "unknown", "ac_online": acOnline,
		"profile":                   firstNonEmpty(strVal(bctx.environment["profile"]), "unknown"),
		"governor":                  firstNonEmpty(strVal(bctx.environment["governor"]), "unknown"),
		"epp":                       firstNonEmpty(strVal(bctx.environment["epp"]), "unknown"),
		"allow_unknown_environment": true, "model_loaded": true, "background_load": "operator declaration; verified before execution",
	}
	if policy := bctx.environment["macos_power_policy"]; policy != nil {
		conditions["macos_power_policy"] = deepCopyAny(policy)
	}
	if bctx.system == "Linux" {
		obs := make([]any, 0, 4)
		if hasAC {
			obs = append(obs, "ac_online")
		}
		for _, k := range []string{"profile", "governor", "epp"} {
			if strVal(bctx.environment[k]) != "" {
				obs = append(obs, k)
			}
		}
		if len(obs) < 4 {
			conditions["environment_admission"] = map[string]any{"definition": "environment-admission.v2", "required_fields": obs}
		}
	}
	var tempVal any = int64(0)
	if bctx.opts.Temperature != nil {
		tempVal = *bctx.opts.Temperature
	}
	isCS := bctx.opts.Profile == "context-speed"
	generation := map[string]any{"temperature": tempVal, "max_tokens": int64(candResolveBundleMaxTokens(target.bundle, spec.context, bctx.opts.MaxTokens, bctx.budgetMode))}
	if bctx.resolvedMode != "" {
		generation["reasoning_mode"] = bctx.resolvedMode
	}
	defaults := config.ConfigDefaults()
	outputSec, execSec, telSec := deepCopyMap(defaults["output"]), deepCopyMap(defaults["execution"]), deepCopyMap(defaults["telemetry"])
	outputSec["root"], outputSec["min_available_memory_bytes"] = bctx.results, platforms.MinAvailableMemoryBytes
	execSec["timeout_seconds"], execSec["idle_wait_seconds"], telSec["service_rss_required"] = int64(candDefaultBundleTimeoutSeconds(target.bundle, bctx.budgetMode)), int64(30), true
	if isCS {
		conditions["slots"], conditions["cache_policy"] = int64(1), "disabled"
		generation = config.ContextSpeedGeneration()
		for k, v := range candContextSpeedExecOverrides() {
			execSec[k] = v
		}
	}
	if bctx.opts.TimeoutSeconds != nil {
		execSec["timeout_seconds"] = *bctx.opts.TimeoutSeconds
	}
	cfg := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-config.v1",
		"device": map[string]any{"id": firstNonEmpty(candDeviceIDs[bctx.system], "LAB-MACOS-001"), "client_position": "same_host_native"},
		"bundle": map[string]any{"path": target.resolvedPath, "version": strVal(target.bundle["version"])},
		"model": map[string]any{
			"display_name": displayName, "repo": firstNonEmpty(bctx.opts.ModelRepo, "local"),
			"revision": firstNonEmpty(bctx.opts.ModelRevision, "local"), "kind": resolvedKind,
			"local_path": spec.model, "packing": firstNonEmpty(map[string]string{"gguf": "GGUF", "strata": "Strata", "ninfer": "NInfer"}[resolvedKind], "directory"),
			"template_path": filepath.Join(target.out, "chat-template.jinja"), "template_sha256": templateSHA,
		},
		"engine": engineSection, "endpoint": map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(bctx.port), "server_pid": int64(1), "process_start_ticks": int64(1)},
		"generation": generation, "conditions": conditions, "safety": map[string]any{"interval_seconds": int64(1), "check_environment": false},
		"output": outputSec, "execution": execSec, "telemetry": telSec, "evidence": deepCopyMap(defaults["evidence"]),
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, "", err
	}
	if bctx.reusingManaged {
		if err := engines.ValidateLocalArguments(bctx.family, spec.args, spec.model, spec.context, spec.polystrataCfgPath); err != nil {
			return nil, nil, "", wrapPrepError(err)
		}
	}
	return cfg, runtimeBytes, evidence.SHA256Bytes(declBytes), nil
}

func applyAutoTuneProvenance(engineSection map[string]any, ov *tuning.AutoTuneOverlay) {
	if ov == nil || ov.IsEmpty() {
		return
	}
	tuningMap, _ := asMap(engineSection["tuning"])
	if tuningMap == nil {
		tuningMap = map[string]any{}
	}
	if src := strings.TrimSpace(ov.Source); validAutoTuneSources[src] {
		tuningMap["source"] = src
	}
	if cls := strings.ToLower(strings.TrimSpace(ov.AnswerClass)); validAutoTuneAnswerClasses[cls] {
		tuningMap["answer_class"] = cls
	}
	if mode := strings.ToLower(strings.TrimSpace(ov.Mode)); validAutoTuneModes[mode] {
		tuningMap["mode"] = mode
	}
	if ov.GainPct != nil && !math.IsNaN(*ov.GainPct) && !math.IsInf(*ov.GainPct, 0) && *ov.GainPct >= -100 && *ov.GainPct <= 10000 {
		v := *ov.GainPct
		if v == 0 {
			v = 0
		}
		tuningMap["gain_pct"] = v
	}
	if ov.BaseDecodeTokS != nil && config.IsValidTuningSpeedTPS(*ov.BaseDecodeTokS) {
		tuningMap["base_tps"] = *ov.BaseDecodeTokS
	}
	if ov.ChosenDecodeTokS != nil && config.IsValidTuningSpeedTPS(*ov.ChosenDecodeTokS) {
		tuningMap["tuned_tps"] = *ov.ChosenDecodeTokS
	}
	if changedArgs := config.SanitizeTuningChangedArgs(sortedAnyKeys(ov.Args)); len(changedArgs) > 0 {
		tuningMap["changed_args"] = stringsToAny(changedArgs)
	}
	if changedEnv := config.SanitizeTuningChangedEnv(sortedStrKeys(ov.Env)); len(changedEnv) > 0 {
		tuningMap["changed_env"] = stringsToAny(changedEnv)
	}
	if changedReq := config.SanitizeTuningChangedRequestParams(sortedAnyKeys(ov.PerRequest)); len(changedReq) > 0 {
		tuningMap["changed_request_params"] = stringsToAny(changedReq)
	}
	if len(tuningMap) > 0 {
		engineSection["tuning"] = tuningMap
	}
}

// CreateLocalCandidates creates one or more unbound local-engine candidate directories.
func CreateLocalCandidates(ctx context.Context, opts CreateCandidateOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	if opts.Model == "" || opts.Results == "" {
		return nil, provisioning.NewPrepError("local_engine_explicit_model_and_results_required", 2, nil)
	}
	rawMode, err := candEffectiveReasoningMode(opts)
	if err != nil {
		return nil, err
	}
	if (opts.Profile != "" && opts.Profile != "context-speed") || opts.Preflight != "" || opts.ModelSourceRecord != "" ||
		(opts.ModelRepo != "" && strings.TrimSpace(opts.ModelRepo) == "") || (opts.ModelRevision != "" && strings.TrimSpace(opts.ModelRevision) == "") ||
		(opts.ContextSize != nil && (*opts.ContextSize < 1 || *opts.ContextSize > 524288)) ||
		(opts.MaxTokens != nil && (*opts.MaxTokens < 1 || *opts.MaxTokens > 32768)) ||
		(opts.TimeoutSeconds != nil && (math.IsNaN(*opts.TimeoutSeconds) || math.IsInf(*opts.TimeoutSeconds, 0) || *opts.TimeoutSeconds <= 0)) ||
		(opts.Temperature != nil && (math.IsNaN(*opts.Temperature) || math.IsInf(*opts.Temperature, 0) || *opts.Temperature < 0)) ||
		(opts.ServicePID != nil && *opts.ServicePID <= 0) || (opts.PromptCache != "" && opts.PromptCache != "disabled") ||
		(rawMode != "" && rawMode != "off" && rawMode != "on") {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	isCS := opts.Profile == "context-speed"
	if isCS && (rawMode == "on" || opts.ContextSize == nil || config.ContextSpeedCases()[*opts.ContextSize] == "") {
		reason := "context_unsupported"
		if rawMode == "on" {
			reason = "invalid_input"
		}
		return nil, provisioning.NewPrepError(reason, 2, nil)
	}
	inst, rt, inferredMode, engineLocator, err := candResolveEngineSource(ctx, opts)
	if err != nil {
		return nil, err
	}
	family := strVal(inst["family"])
	if isCS {
		if caps, ok := engine.CapabilitiesOf(family); !ok || !caps.SupportsContextSpeed || !caps.UsesLocalContextSpeed {
			return nil, provisioning.NewPrepError("context_speed_engine_unsupported", 2, nil)
		}
	}
	allowed := allowedCandidatePlatforms(family)
	plat, err := candRequirePlatform(opts.System, opts.Arch, allowed...)
	if err != nil {
		return nil, err
	}
	modelInput, err := evidence.ResolvePathStrict(opts.Model)
	if err != nil {
		return nil, provisioning.NewPrepError("local_engine_model_unreadable", 2, nil)
	}
	results, err := candValidateResultsDir(opts.Results, "")
	if err != nil {
		return nil, err
	}
	targets, err := candExtractBundleTargets(opts, engineLocator, modelInput, results)
	if err != nil {
		return nil, err
	}
	port, err := candEffectivePort(opts)
	if err != nil {
		return nil, err
	}
	reusingManaged := opts.ServicePID != nil
	defaultMode := "on"
	if isCS {
		defaultMode = "off"
	}
	resolvedMode, budgetMode := firstNonEmpty(rawMode, defaultMode), firstNonEmpty(rawMode, defaultMode)
	if isStrataFamily(family) {
		resolvedMode = rawMode
		inherited := ""
		if rawMode == "" {
			inherited = candQwen4PreparedReasoningMode(modelInput)
		}
		if resolvedMode == "" && inherited == "" {
			resolvedMode = "on"
		}
		budgetMode = firstNonEmpty(rawMode, inherited, "on")
	}
	batchMaxTok, batchCtx := 0, DefaultContextSize
	for _, t := range targets {
		batchMaxTok = max(batchMaxTok, min(candBundleTargetMaxTokens(t.bundle, budgetMode), MaxGenerationTokens))
	}
	var psMinCtx *int
	if opts.ContextSize != nil {
		batchCtx = *opts.ContextSize
	} else if !reusingManaged {
		batchCtx, psMinCtx = raiseContextForTarget(DefaultContextSize, &batchMaxTok, modelInput), &batchMaxTok
	}
	bctx := &candBatchContext{
		opts: opts, installation: inst, runtime: rt, inferredMode: inferredMode, engineLocator: engineLocator,
		family: family, system: plat.System, modelInput: modelInput, results: results, port: port,
		reusingManaged: reusingManaged, environment: candEnvironmentSnapshot(ctx, opts.EnvSnapshot),
		resolvedMode: resolvedMode, budgetMode: budgetMode, batchContext: batchCtx, polystrataMinCtx: psMinCtx,
	}

	var (
		cachedDisplay, cachedTplSHA string
		cachedTplRaw                []byte
		cachedAdopted               *candAdoptedService
		firstDetails                map[string]any
		preparedList                = make([]any, 0, len(targets))
	)
	for _, target := range targets {
		if isCS && !bundles.IsContextSpeedBundle(target.bundle, "") {
			return nil, provisioning.NewPrepError("invalid_input", 2, nil)
		}
		if err := checkCtx(ctx); err != nil {
			return nil, err
		}
		spec, adopted, err := candResolveTargetLaunch(ctx, bctx, target.out, cachedAdopted)
		if err != nil {
			return nil, err
		}
		cachedAdopted = adopted
		if cachedTplRaw == nil {
			if cachedDisplay, cachedTplRaw, err = candReadModelTemplate(spec.model, spec.fallbackTokenizer); err != nil {
				return nil, err
			}
			cachedTplSHA = evidence.SHA256Bytes(cachedTplRaw)
		}
		cfg, runtimeBytes, declSHA, err := candBuildLocalConfig(bctx, target, spec, cachedDisplay, cachedTplSHA)
		if err != nil {
			return nil, err
		}
		roots := []string{bctx.engineLocator, bctx.modelInput}
		if target.bundleRaw == nil {
			roots = append(roots, target.resolvedPath)
		}
		saved, entry, err := candWriteLocalTarget(ctx, bctx, target, spec, cfg, runtimeBytes, cachedTplRaw, declSHA, roots)
		if err != nil {
			return nil, err
		}
		if firstDetails == nil {
			firstDetails = saved
		}
		preparedList = append(preparedList, entry)
	}
	firstDetails["candidates"] = preparedList
	return firstDetails, nil
}

func candWriteLocalTarget(
	ctx context.Context, bctx *candBatchContext, target candBundleTarget, spec candPreparedLaunch,
	cfg map[string]any, runtimeBytes, tplRaw []byte, declSHA string, roots []string,
) (map[string]any, map[string]any, error) {
	outDir, err := openNewOutputDir(target.rawOut, roots)
	if err != nil {
		return nil, nil, err
	}
	defer outDir.close()
	if target.bundleRaw != nil {
		if err := outDir.writeFile(pathBaseRaw(target.resolvedPath), target.bundleRaw); err != nil {
			return nil, nil, err
		}
	}
	if err := outDir.writeFile("installation.json", runtimeBytes); err != nil {
		return nil, nil, err
	}
	if err := outDir.writeFile("chat-template.jinja", tplRaw); err != nil {
		return nil, nil, err
	}
	if spec.omlxBase != "" {
		if err := outDir.root.Mkdir("omlx-base", 0o755); err != nil {
			return nil, nil, mapOutputPathErr(err)
		}
	}
	if spec.derivedPolystrataCfg != nil {
		if spec.polystrataLogPath != "" && os.MkdirAll(filepath.Dir(spec.polystrataLogPath), 0o700) != nil {
			return nil, nil, provisioning.NewPrepError("io_error", 4, nil)
		}
		if derivedBytes, err := canonicaljson.MarshalCompact(spec.derivedPolystrataCfg); err != nil {
			return nil, nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
		} else if err := outDir.writeFile("strata-candidate.json", derivedBytes); err != nil {
			return nil, nil, err
		}
	}
	candidatePath := filepath.Join(outDir.path, "candidate.toml")
	if err := config.WriteVerifiedTOML(candidatePath, cfg); err != nil {
		return nil, nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	details := candBaseDetails(outDir.path)
	details["candidate"], details["installation"], details["declaration_sha256"] = candidatePath, filepath.Join(target.out, "installation.json"), declSHA
	details["family"], details["model"], details["bundle"] = bctx.family, spec.model, target.resolvedPath
	if spec.polystrataCfgPath != "" {
		details["polystrata_config"] = spec.polystrataCfgPath
	}
	saved, err := outDir.finish("preparation.json", "local-engine-candidate.v1", details)
	if err != nil {
		return nil, nil, err
	}
	desc, err := config.DescribeCandidate(ctx, candidatePath, config.DescribeOptions{StateDir: bctx.opts.MLXStateDir})
	return deepCopyMap(saved), map[string]any{
		"bundle": target.resolvedPath, "bundle_id": firstNonEmpty(strVal(target.bundle["bundle_id"]), pathStem(target.resolvedPath)),
		"out": outDir.path, "candidate": candidatePath, "description": desc,
	}, wrapPrepError(err)
}
