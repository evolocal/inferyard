package preparation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

// BindLocalService persists a verified local-engine service identity into a new
// immutable output directory (binding.json, config.toml, preparation.json),
// matching cli/src/inferyard/config/local_engines/binding.py and platforms/local_engines/service.py.
func BindLocalService(ctx context.Context, opts BindServiceOptions) (map[string]any, error) {
	return bindLocalServiceLoaded(ctx, opts, nil)
}

func bindLocalServiceLoaded(
	ctx context.Context, opts BindServiceOptions, loaded *config.LoadedConfig,
) (map[string]any, error) {
	if err := bindCheckCtx(ctx); err != nil {
		return nil, err
	}
	if err := engines.ValidateOfflineEndpoint(opts.Endpoint); err != nil {
		return nil, err
	}
	outPath, err := bindValidateNewOutPath(opts.OutDir, opts.CandidatePath)
	if err != nil {
		return nil, err
	}
	if loaded == nil {
		loaded, err = bindLoadCandidate(opts.CandidatePath)
		if err != nil {
			return nil, err
		}
	}
	if !config.IsLocalConfig(loaded.Config) {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}
	if err := bindCheckCandidateNotInOut(loaded.Source, outPath); err != nil {
		return nil, err
	}
	if opts.PID <= 0 {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}

	cfg := bindDeepCopyMap(loaded.Config)
	engine, engOK := bindAsMap(cfg["engine"])
	endpoint, epOK := bindAsMap(cfg["endpoint"])
	if !engOK || !epOK {
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}

	startTicks, err := bindReadLocalStartTicks(opts.PID)
	if err != nil {
		return nil, err
	}
	endpoint["url"] = opts.Endpoint
	endpoint["server_pid"] = int64(opts.PID)
	endpoint["process_start_ticks"] = startTicks
	delete(endpoint, "binding_path")
	delete(endpoint, "binding_sha256")

	bindReconcilePolystrataSibling(engine, opts.PID, startTicks)

	bindingDoc, err := bindLocalServiceDoc(ctx, cfg, opts, startTicks)
	if err != nil {
		return nil, err
	}
	bindingRaw, err := canonicaljson.MarshalCompact(bindingDoc)
	if err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	bindingSHA := evidence.SHA256Bytes(bindingRaw)
	bindingPath := filepath.Join(outPath, "binding.json")
	endpoint["binding_path"] = bindingPath
	endpoint["binding_sha256"] = bindingSHA

	rendered, err := config.RenderTOMLWithComment(cfg, config.BoundTOMLComment)
	if err != nil {
		return nil, provisioning.NewPrepError("serialization_mismatch", 4, nil)
	}
	if err := bindVerifyRenderedTOML(rendered, outPath, cfg); err != nil {
		return nil, err
	}

	createdOut, err := provisioning.OpenOutputDirectory(opts.OutDir, false, nil)
	if err != nil {
		return nil, err
	}
	if createdOut != outPath {
		return nil, provisioning.NewPrepError("output_exists", 2, nil)
	}
	if _, err := bindWriteAtomicBytes(createdOut, "binding.json", bindingRaw); err != nil {
		return nil, err
	}
	configPath := filepath.Join(createdOut, "config.toml")
	if err := config.WriteVerifiedTOMLWithComment(configPath, cfg, config.BoundTOMLComment); err != nil {
		return nil, bindMapTOMLWriteErr(err)
	}
	if err := bindVerifyWrittenTOML(configPath, cfg); err != nil {
		return nil, err
	}
	if _, err := evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
		return nil, err
	}

	details := map[string]any{
		"out":                 createdOut,
		"model_requests_sent": int64(0),
		"ready_to_run":        false,
		"config":              configPath,
		"candidate":           loaded.Source,
		"pid":                 int64(opts.PID),
		"start_ticks":         startTicks,
		"endpoint":            opts.Endpoint,
		"binding":             filepath.Join(createdOut, "binding.json"),
	}
	return bindFinishOutput(createdOut, bindLocalOutputKind, details)
}

func bindReadLocalStartTicks(pid int) (int64, error) {
	ticks, err := bindStartTicksFn(pid)
	if err == nil {
		return ticks, nil
	}
	var pfe *evidence.PreflightError
	if errors.As(err, &pfe) {
		return 0, pfe
	}
	if errors.Is(err, os.ErrNotExist) {
		return 0, &evidence.PreflightError{Code: "service_process_unavailable"}
	}
	return 0, &evidence.PreflightError{Code: "service_identity_unreadable"}
}

func bindMapLocalServiceErr(err error) error {
	if err == nil {
		return nil
	}
	var pfe *evidence.PreflightError
	if errors.As(err, &pfe) {
		return pfe
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return ce
	}
	var pe *provisioning.PreparationError
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &evidence.PreflightError{Code: "local_engine_service_unavailable"}
}

func bindMapTOMLWriteErr(err error) error {
	if errors.Is(err, os.ErrExist) {
		return provisioning.NewPrepError("output_exists", 2, nil)
	}
	return provisioning.NewPrepError("serialization_mismatch", 4, nil)
}

func bindReconcilePolystrataSibling(engine map[string]any, pid int, expectedStart int64) {
	family := bindStrVal(engine["family"])
	if !bindIsStrataFamily(family) {
		return
	}
	snap, err := bindInspectLiveFn(pid)
	if err != nil || snap.StartTicks != expectedStart || len(snap.Argv) < 2 {
		return
	}
	startupArgs, ok := bindMapToStrings(engine["startup_args"])
	if !ok {
		return
	}
	rewritten, newCfgPath, changed := engines.ReconcilePolystrataSiblingConfig(
		family,
		startupArgs,
		bindStrVal(engine["polystrata_config_path"]),
		bindStrVal(engine["polystrata_config_sha256"]),
		snap.Argv,
	)
	if !changed {
		return
	}
	engine["startup_args"] = bindStringsToAny(rewritten)
	engine["polystrata_config_path"] = newCfgPath
}

func bindLocalServiceDoc(
	ctx context.Context, cfg map[string]any, opts BindServiceOptions, startTicks int64,
) (map[string]any, error) {
	engine, _ := bindAsMap(cfg["engine"])
	model, _ := bindAsMap(cfg["model"])
	conditions, _ := bindAsMap(cfg["conditions"])
	family := bindStrVal(engine["family"])

	if _, _, err := config.CheckFamilyPlatform(family); err != nil {
		return nil, err
	}
	runtimeDoc, _, _, err := config.InspectLocalAssetsCached(ctx, cfg)
	if err != nil {
		return nil, err
	}
	declaration, ok := bindAsMap(runtimeDoc["installation"])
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

	startupArgs, ok := bindMapToStrings(engine["startup_args"])
	if !ok {
		return nil, &evidence.PreflightError{Code: "local_engine_startup_mismatch"}
	}
	contextSize, _ := bindInt64Val(conditions["context_size"])

	var matMLX *embedded.MLXMaterialized
	if family == "mlx-lm" {
		mat, mErr := MaterializeFormalMLXScript(opts.MLXStateDir)
		if mErr != nil {
			return nil, bindMapLocalServiceErr(mErr)
		}
		matMLX = &mat
	}
	declExe := bindStrVal(declaration["executable"])
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family:                  family,
		ExpectedExecutable:      declExe,
		ExpectedCWD:             bindStrVal(engine["working_directory"]),
		DeclarationCWD:          bindStrVal(declaration["working_directory"]),
		StartupArgs:             startupArgs,
		ModelPath:               bindStrVal(model["local_path"]),
		ContextSize:             int(contextSize),
		PolystrataConfigPath:    bindStrVal(engine["polystrata_config_path"]),
		Executable:              snapBefore.Executable,
		Argv:                    snapBefore.Argv,
		CWD:                     snapBefore.CWD,
		MaterializedMLX:         matMLX,
		RejectOMLXRewrittenArgv: false,
	}); err != nil {
		return nil, err
	}

	exeSHA, err := platforms.HashFileCached(ctx, snapBefore.Executable)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	canonicalArgv := make([]string, 0, 1+len(startupArgs))
	canonicalArgv = append(canonicalArgv, declExe)
	canonicalArgv = append(canonicalArgv, startupArgs...)
	argvSHA := engines.CanonicalArgvSHA256(canonicalArgv)
	cwdSHA := engines.CanonicalPathSHA256(snapBefore.CWD)

	origin, address, port, err := bindServiceOrigin(opts.Endpoint)
	if err != nil {
		return nil, err
	}
	allowChildren := runtime.GOOS == "windows"
	ownerPID, rawListenerID, err := bindVerifyListenerFn(address, port, opts.PID, allowChildren)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	listenerSource, listenerIdentity := bindFormatListenerIdentity(family, address, port, ownerPID, rawListenerID)

	modelBinding, err := bindBuildModelBinding(family, bindStrVal(model["local_path"]))
	if err != nil {
		return nil, err
	}

	snapAfter, err := bindInspectLiveFn(opts.PID)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	if snapAfter.StartTicks != snapBefore.StartTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	if !bindSameLiveSnapshot(snapBefore, snapAfter) {
		return nil, &evidence.PreflightError{Code: "local_engine_service_changed"}
	}

	workerRows, err := bindObserveWorkersFn(opts.PID)
	if err != nil {
		return nil, bindMapLocalServiceErr(err)
	}
	workersAny := make([]any, len(workerRows))
	for i, row := range workerRows {
		workersAny[i] = row
	}

	serviceDoc := map[string]any{
		"pid":               int64(opts.PID),
		"start_ticks":       startTicks,
		"origin":            origin,
		"address":           address,
		"port":              int64(port),
		"executable_sha256": exeSHA,
		"argv_sha256":       argvSHA,
		"cwd_sha256":        cwdSHA,
		"listener_inode":    nil,
		"listener_identity": listenerIdentity,
		"listener_source":   listenerSource,
		"model_binding":     modelBinding,
		"workers":           workersAny,
	}
	bindingDoc := map[string]any{
		"schema_version":      int64(config.SchemaVersion),
		"definition":          bindLocalBindingDef,
		"installation_sha256": bindStrVal(engine["installation_sha256"]),
		"service":             serviceDoc,
	}
	if _, err := evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
		return nil, err
	}
	return bindingDoc, nil
}

func bindFormatListenerIdentity(family, address string, port, ownerPID int, rawListenerID string) (string, string) {
	return bindFormatListenerIdentityForOS(runtime.GOOS, family, address, port, ownerPID, rawListenerID)
}

func bindFormatListenerIdentityForOS(goos, family, address string, port, ownerPID int, rawListenerID string) (string, string) {
	useDarwin := goos == "darwin" || (!bindIsStrataFamily(family) && family != "llama-cpp" && family != "vllm")
	if useDarwin {
		return "lsof:TCP:LISTEN:pid", fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, ownerPID)
	}
	return "psutil:TCP:LISTEN:pid", rawListenerID
}

func bindBuildModelBinding(family, rawModelPath string) (map[string]any, error) {
	modelResolved, err := evidence.ResolvePathStrict(rawModelPath)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	info, err := os.Stat(modelResolved)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	dev, ino, ok := platforms.FileDeviceInode(modelResolved)
	if !ok || ino == 0 {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	source := "verified_startup_file_identity"
	if info.IsDir() {
		source = "verified_startup_directory_identity"
	}
	return map[string]any{
		"engine": family,
		"path":   modelResolved,
		"device": dev,
		"inode":  ino,
		"source": source,
	}, nil
}

func bindSameLiveSnapshot(a, b platforms.LiveProcessSnapshot) bool {
	return a.PID == b.PID &&
		a.StartTicks == b.StartTicks &&
		a.SameUser == b.SameUser &&
		a.Executable == b.Executable &&
		a.CWD == b.CWD &&
		slices.Equal(a.Argv, b.Argv)
}
