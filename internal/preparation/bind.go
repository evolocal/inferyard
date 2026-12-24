package preparation

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

const (
	bindLocalBindingDef     = "local-engine-binding.v1"
	bindLocalOutputKind     = "local-engine-binding-output.v1"
	bindCommunityOutputKind = "config_binding.v1"
)

var (
	bindStartTicksFn      = platforms.ProcessStartTicks
	bindInspectLiveFn     = platforms.InspectLiveProcess
	bindVerifyListenerFn  = platforms.VerifyTCPListenerOwner
	bindObserveWorkersFn  = platforms.ObserveWorkerTree
	bindRequirePlatformFn = provisioning.RequirePlatform
)

// BindService loads the candidate config and dispatches to BindLocalService or BindCommunityService.
func BindService(ctx context.Context, opts BindServiceOptions) (map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, err
	}
	loaded, err := bindLoadCandidate(opts.CandidatePath)
	if err != nil {
		return nil, err
	}
	if config.IsLocalConfig(loaded.Config) {
		return bindLocalServiceLoaded(ctx, opts, loaded)
	}
	return bindCommunityServiceLoaded(ctx, opts, loaded)
}

// BindLocalService persists a verified local-engine service identity into a new immutable output directory.
func BindLocalService(ctx context.Context, opts BindServiceOptions) (map[string]any, error) {
	return bindLocalServiceLoaded(ctx, opts, nil)
}

// BindCommunityService binds an existing legacy community service's observed process identity into a new output directory.
func BindCommunityService(ctx context.Context, opts BindServiceOptions) (map[string]any, error) {
	return bindCommunityServiceLoaded(ctx, opts, nil)
}

func bindLoadCandidate(candidatePath string) (*config.LoadedConfig, error) {
	if candidatePath == "" {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	loaded, err := config.LoadConfigWithBundle(candidatePath)
	if err != nil {
		var cPrep *config.PreparationError
		if errors.As(err, &cPrep) {
			return nil, provisioning.NewPrepError(cPrep.Reason, cPrep.Code, nil)
		}
		return nil, err
	}
	return loaded, nil
}

func bindParseEndpointHostPort(rawURL string) (string, int, error) {
	bad := &evidence.ContractError{Field: "config.endpoint.url", Reason: "requires a loopback origin without credentials"}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", 0, bad
	}
	host, port := strings.ToLower(parsed.Hostname()), 80
	if strings.EqualFold(parsed.Scheme, "https") {
		port = 443
	}
	if ps := parsed.Port(); ps != "" {
		if p, pErr := strconv.Atoi(ps); pErr != nil || p < 1 || p > 65535 {
			return "", 0, bad
		} else {
			port = p
		}
	}
	return host, port, nil
}

func bindServiceOrigin(rawURL string) (string, string, int, error) {
	host, port, err := bindParseEndpointHostPort(rawURL)
	if err != nil || host != "localhost" {
		return rawURL, host, port, err
	}
	addrs, lErr := net.LookupHost("localhost")
	if lErr != nil || len(addrs) == 0 {
		return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
	}
	sort.Strings(addrs)
	selected := ""
	for _, raw := range addrs {
		if ip, pErr := netip.ParseAddr(raw); pErr == nil && ip.Zone() == "" && ip.IsLoopback() {
			if ip.String() == "127.0.0.1" {
				return rawURL, "127.0.0.1", port, nil
			}
			if selected == "" {
				selected = ip.String()
			}
		}
	}
	if selected == "" {
		return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
	}
	return rawURL, selected, port, nil
}

func bindVerifyTOMLBytes(raw []byte, outDir string, expected map[string]any) error {
	if parsed, err := config.ParseTOML(raw, "config", "invalid UTF-8 TOML syntax"); err == nil {
		if normalized, err := config.NormalizeConfig(parsed, outDir); err == nil && evidence.ValuesEqual(normalized, expected) {
			return nil
		}
	}
	return provisioning.NewPrepError("serialization_mismatch", 4, nil)
}

func bindWriteBoundDir(opts BindServiceOptions, outPath string, cfg map[string]any, bindingRaw []byte, bindingDoc map[string]any, outputKind, loadedSource string, startTicks int64) (map[string]any, error) {
	if rendered, err := config.RenderTOMLWithComment(cfg, config.BoundTOMLComment); err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	} else if err := bindVerifyTOMLBytes([]byte(rendered), outPath, cfg); err != nil {
		return nil, err
	}
	createdOut, err := createFreshOutDir(opts.OutDir, nil, false)
	if err != nil {
		return nil, err
	}
	if createdOut != outPath {
		return nil, provisioning.NewPrepError("output_exists", 2, nil)
	}
	if bindingRaw != nil {
		if _, err := writeAtomicFile(context.Background(), createdOut, "binding.json", bindingRaw, true); err != nil {
			return nil, err
		}
	}
	configPath := filepath.Join(createdOut, "config.toml")
	if err := config.WriteVerifiedTOMLWithComment(configPath, cfg, config.BoundTOMLComment); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, provisioning.NewPrepError("output_exists", 2, nil)
		}
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if rawWritten, err := os.ReadFile(configPath); err != nil || bindVerifyTOMLBytes(rawWritten, filepath.Dir(configPath), cfg) != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if bindingDoc != nil {
		if _, err := evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
			return nil, err
		}
	}
	details := map[string]any{
		"out": createdOut, "model_requests_sent": int64(0), "ready_to_run": false,
		"config": configPath, "candidate": loadedSource,
		"pid": int64(opts.PID), "start_ticks": startTicks, "endpoint": opts.Endpoint,
	}
	if bindingDoc != nil {
		details["binding"] = filepath.Join(createdOut, "binding.json")
	} else {
		details["preparation"] = filepath.Join(createdOut, "preparation.json")
	}
	doc := map[string]any{"kind": outputKind, "schema_version": int64(config.SchemaVersion)}
	maps.Copy(doc, details)
	rawPrep, err := marshalPrettyJSON(doc, false)
	if err != nil {
		return nil, err
	}
	_, err = writeAtomicFile(context.Background(), createdOut, "preparation.json", rawPrep, true)
	return details, err
}

func bindPrepareInputs(ctx context.Context, opts BindServiceOptions, loaded *config.LoadedConfig, wantLocal bool) (*config.LoadedConfig, string, map[string]any, map[string]any, map[string]any, error) {
	if err := checkCtx(ctx); err != nil {
		return nil, "", nil, nil, nil, err
	}
	if wantLocal {
		if err := engines.ValidateOfflineEndpoint(opts.Endpoint); err != nil {
			return nil, "", nil, nil, nil, err
		}
	}
	var err error
	if loaded == nil {
		if loaded, err = bindLoadCandidate(opts.CandidatePath); err != nil {
			return nil, "", nil, nil, nil, err
		}
	}
	if config.IsLocalConfig(loaded.Config) != wantLocal {
		return nil, "", nil, nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if !wantLocal {
		if _, err := bindRequirePlatformFn(
			provisioning.PlatformPair{System: "Linux", Arch: "x64"},
			provisioning.PlatformPair{System: "Windows", Arch: "x64"},
			provisioning.PlatformPair{System: "Darwin", Arch: "arm64"},
		); err != nil {
			return nil, "", nil, nil, nil, err
		}
	}
	outPath, err := validateNewOutPath(opts.OutDir, []string{opts.CandidatePath}, false)
	if err != nil {
		return nil, "", nil, nil, nil, err
	}
	if !wantLocal {
		if err := engines.ValidateOfflineEndpoint(opts.Endpoint); err != nil {
			return nil, "", nil, nil, nil, err
		}
	}
	if opts.PID <= 0 || (loaded.Source != "" && fileio.IsWithinRoot(loaded.Source, outPath)) {
		return nil, "", nil, nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	cfg := deepCopyMap(loaded.Config)
	eng, engOK := asMap(cfg["engine"])
	ep, epOK := asMap(cfg["endpoint"])
	if !engOK || !epOK {
		return nil, "", nil, nil, nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	return loaded, outPath, cfg, eng, ep, nil
}

func bindMapLocalServiceErr(err error) error {
	var pfe *evidence.PreflightError
	var ce *evidence.ContractError
	var pe *provisioning.PreparationError
	if err == nil || errors.As(err, &pfe) || errors.As(err, &ce) || errors.As(err, &pe) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &evidence.PreflightError{Code: "local_engine_service_unavailable"}
}

func bindMapProcErr(e error, asPrep bool) error {
	var pfe *evidence.PreflightError
	if errors.As(e, &pfe) {
		if asPrep && (pfe.Code == "service_process_unavailable" || pfe.Code == "service_identity_unreadable") {
			return provisioning.NewPrepError(pfe.Code, 2, nil)
		}
		return pfe
	}
	code := "service_identity_unreadable"
	if errors.Is(e, os.ErrNotExist) {
		code = "service_process_unavailable"
	}
	if asPrep {
		return provisioning.NewPrepError(code, 2, nil)
	}
	return &evidence.PreflightError{Code: code}
}

func bindLocalServiceLoaded(ctx context.Context, opts BindServiceOptions, loaded *config.LoadedConfig) (map[string]any, error) {
	loaded, outPath, cfg, eng, ep, err := bindPrepareInputs(ctx, opts, loaded, true)
	if err != nil {
		return nil, err
	}
	startTicks, err := bindStartTicksFn(opts.PID)
	if err != nil {
		return nil, bindMapProcErr(err, false)
	}
	ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.Endpoint, int64(opts.PID), startTicks
	delete(ep, "binding_path")
	delete(ep, "binding_sha256")
	if family := strVal(eng["family"]); isStrataFamily(family) {
		if snap, sErr := bindInspectLiveFn(opts.PID); sErr == nil && snap.StartTicks == startTicks && len(snap.Argv) >= 2 {
			if args, ok := stringSliceFromAny(eng["startup_args"]); ok {
				if rewritten, newCfgPath, changed := engines.ReconcilePolystrataSiblingConfig(
					family, args, strVal(eng["polystrata_config_path"]), strVal(eng["polystrata_config_sha256"]), snap.Argv,
				); changed {
					eng["startup_args"], eng["polystrata_config_path"] = stringsToAny(rewritten), newCfgPath
				}
			}
		}
	}
	bindingDoc, err := bindLocalServiceDoc(ctx, cfg, opts, startTicks)
	if err != nil {
		return nil, err
	}
	bindingRaw, err := canonicaljson.MarshalCompact(bindingDoc)
	if err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	ep["binding_path"], ep["binding_sha256"] = filepath.Join(outPath, "binding.json"), evidence.SHA256Bytes(bindingRaw)
	return bindWriteBoundDir(opts, outPath, cfg, bindingRaw, bindingDoc, bindLocalOutputKind, loaded.Source, startTicks)
}

func bindLocalServiceDoc(ctx context.Context, cfg map[string]any, opts BindServiceOptions, startTicks int64) (map[string]any, error) {
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	conditions, _ := asMap(cfg["conditions"])
	family := strVal(eng["family"])
	if _, _, err := config.CheckFamilyPlatform(family); err != nil {
		return nil, err
	}
	runtimeDoc, _, _, err := config.InspectLocalAssetsCached(ctx, cfg)
	if err != nil {
		return nil, err
	}
	declaration, ok := asMap(runtimeDoc["installation"])
	if !ok {
		return nil, &evidence.PreflightError{Code: "local_engine_runtime_invalid"}
	}
	snapBefore, err := bindInspectLiveFn(opts.PID)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	if !snapBefore.SameUser {
		return nil, &evidence.PreflightError{Code: "local_engine_service_user_mismatch"}
	}
	if snapBefore.StartTicks != startTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	startupArgs, ok := stringSliceFromAny(eng["startup_args"])
	if !ok {
		return nil, &evidence.PreflightError{Code: "local_engine_startup_mismatch"}
	}
	contextSize, _ := strictInt(conditions["context_size"])
	var matMLX *embedded.MLXMaterialized
	if caps, ok := engine.CapabilitiesOf(family); ok && caps.SupportsFormalMode {
		mat, mErr := MaterializeFormalMLXScript(opts.MLXStateDir)
		if mErr != nil {
			return nil, bindMapLocalServiceErr(mErr)
		}
		matMLX = &mat
	}
	declExe := strVal(declaration["executable"])
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family: family, ExpectedExecutable: declExe, ExpectedCWD: strVal(eng["working_directory"]),
		DeclarationCWD: strVal(declaration["working_directory"]), StartupArgs: startupArgs,
		ModelPath: strVal(model["local_path"]), ContextSize: int(contextSize), PolystrataConfigPath: strVal(eng["polystrata_config_path"]),
		Executable: snapBefore.Executable, Argv: snapBefore.Argv, CWD: snapBefore.CWD, MaterializedMLX: matMLX,
	}); err != nil {
		return nil, err
	}
	exeSHA, err := platforms.HashFileCached(ctx, snapBefore.Executable)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	origin, address, port, err := bindServiceOrigin(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	ownerPID, rawListenerID, err := bindVerifyListenerFn(address, port, opts.PID, runtime.GOOS == "windows")
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	listenerSource, listenerIdentity := evidence.FormatLocalListenerIdentity(runtime.GOOS, family, address, port, ownerPID, rawListenerID)
	modelResolved, err := evidence.ResolvePathStrict(strVal(model["local_path"]))
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	info, sErr := os.Stat(modelResolved)
	dev, ino, okIno := platforms.FileDeviceInode(modelResolved)
	if sErr != nil || !okIno || ino == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	mbSource := "verified_startup_file_identity"
	if info.IsDir() {
		mbSource = "verified_startup_directory_identity"
	}
	workerRows, err := bindObserveWorkersFn(opts.PID)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	snapAfter, err := bindInspectLiveFn(opts.PID)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	if snapAfter.StartTicks != snapBefore.StartTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	if snapAfter.PID != snapBefore.PID || snapAfter.SameUser != snapBefore.SameUser ||
		snapAfter.Executable != snapBefore.Executable || snapAfter.CWD != snapBefore.CWD || !slices.Equal(snapAfter.Argv, snapBefore.Argv) {
		return nil, &evidence.PreflightError{Code: "local_engine_service_changed"}
	}
	workersAny := make([]any, len(workerRows))
	for i, row := range workerRows {
		workersAny[i] = row
	}
	bindingDoc := map[string]any{
		"schema_version": int64(config.SchemaVersion), "definition": bindLocalBindingDef,
		"installation_sha256": strVal(eng["installation_sha256"]),
		"service": map[string]any{
			"pid": int64(opts.PID), "start_ticks": startTicks, "origin": origin, "address": address, "port": int64(port),
			"executable_sha256": exeSHA, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{declExe}, startupArgs...)),
			"cwd_sha256": engines.CanonicalPathSHA256(snapBefore.CWD), "listener_inode": nil,
			"listener_identity": listenerIdentity, "listener_source": listenerSource,
			"model_binding": map[string]any{"engine": family, "path": modelResolved, "device": dev, "inode": ino, "source": mbSource},
			"workers":       workersAny,
		},
	}
	_, err = evidence.ValidateLocalBinding(bindingDoc, cfg)
	return bindingDoc, err
}

func bindCommunityServiceLoaded(ctx context.Context, opts BindServiceOptions, loaded *config.LoadedConfig) (map[string]any, error) {
	loaded, outPath, cfg, eng, ep, err := bindPrepareInputs(ctx, opts, loaded, false)
	if err != nil {
		return nil, err
	}
	startupArgs, argsOK := stringSliceFromAny(eng["startup_args"])
	if !argsOK {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	startBefore, err := bindStartTicksFn(opts.PID)
	if err != nil {
		return nil, bindMapProcErr(err, true)
	}
	snap, err := bindInspectLiveFn(opts.PID)
	if err != nil {
		return nil, bindMapProcErr(err, true)
	}
	startAfter, err := bindStartTicksFn(opts.PID)
	if err != nil {
		return nil, bindMapProcErr(err, true)
	}
	if snap.StartTicks != startBefore || startAfter != startBefore {
		return nil, provisioning.NewPrepError("service_identity_changed", 2, nil)
	}
	host, port, err := bindParseEndpointHostPort(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	if err := engines.MatchLegacyStartupArgs(startupArgs, snap.Argv, host, port); err != nil {
		var cPrep *config.PreparationError
		if errors.As(err, &cPrep) {
			return nil, provisioning.NewPrepError(cPrep.Reason, cPrep.Code, nil)
		}
		return nil, err
	}
	eng["startup_args"] = stringsToAny(engines.ReplaceStartupArguments(startupArgs, map[string]string{"--host": host, "--port": strconv.Itoa(port)}))
	ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.Endpoint, int64(opts.PID), startBefore
	return bindWriteBoundDir(opts, outPath, cfg, nil, nil, bindCommunityOutputKind, loaded.Source, startBefore)
}
