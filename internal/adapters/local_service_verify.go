package adapters

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const localBindingDefinition = "local-engine-binding.v1"

// BindVerifyOptions provides optional platform/test hooks for VerifyBoundService.
type BindVerifyOptions struct {
	PlatformSystem     string
	InspectLiveProcess func(pid int) (platforms.LiveProcessSnapshot, error)
	VerifyListener     func(host string, port int, rootPID int, allowChildren bool) (int, string, error)
	ObserveWorkers     func(rootPID int) ([]map[string]any, error)
	MaterializedMLX    *embedded.MLXMaterialized
}

// VerifyBoundLocalService reads binding_path and local assets from cfg and verifies the live service.
func VerifyBoundLocalService(ctx context.Context, cfg map[string]any, boundFiles []config.FileIdentity) (map[string]any, error) {
	ep, _ := asMap(cfg["endpoint"])
	bindingDoc, _, err := config.ReadBoundJSON(ctx, stringVal(ep["binding_path"]), stringVal(ep["binding_sha256"]))
	if err != nil {
		return nil, err
	}
	if _, err := evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
		return nil, err
	}
	runtimeDoc, _, _, err := config.InspectLocalAssetsCached(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return VerifyBoundService(ctx, cfg, runtimeDoc, bindingDoc, boundFiles, BindVerifyOptions{})
}

// VerifyBoundService is the single authoritative implementation verifying a local-engine-binding.v1
// against the live local process, startup args, TCP listener ownership, model identity, and worker tree.
func VerifyBoundService(
	ctx context.Context,
	cfg, runtimeDoc, bindingDoc map[string]any,
	boundFiles []config.FileIdentity,
	opts BindVerifyOptions,
) (map[string]any, error) {
	for _, f := range boundFiles {
		if !f.Unchanged() {
			return nil, &evidence.PreflightError{Code: "local_engine_bound_file_changed"}
		}
	}
	eng, _ := asMap(cfg["engine"])
	ep, _ := asMap(cfg["endpoint"])
	modelCfg, _ := asMap(cfg["model"])
	cond, _ := asMap(cfg["conditions"])
	decl, _ := asMap(runtimeDoc["installation"])
	family := stringVal(eng["family"])
	if opts.PlatformSystem == "" {
		if _, _, err := config.CheckFamilyPlatform(family); err != nil {
			return nil, err
		}
	}
	system := opts.PlatformSystem
	if system == "" {
		system = runtime.GOOS
	}

	inspectFn := opts.InspectLiveProcess
	if inspectFn == nil {
		inspectFn = platforms.InspectLiveProcess
	}
	listenerFn := opts.VerifyListener
	if listenerFn == nil {
		listenerFn = platforms.VerifyTCPListenerOwner
	}
	workersFn := opts.ObserveWorkers
	if workersFn == nil {
		workersFn = platforms.ObserveWorkerTree
	}

	pid64, _ := asStrictInt64(ep["server_pid"])
	expTicks, _ := asStrictInt64(ep["process_start_ticks"])
	pid := int(pid64)
	ctxSize, _ := asStrictInt64(cond["context_size"])
	startupArgs, _ := stringSliceField(eng, "startup_args")

	snapBefore, err := inspectFn(pid)
	if err != nil {
		return nil, mapBindErr(err)
	}
	if !snapBefore.SameUser {
		return nil, &evidence.PreflightError{Code: "local_engine_service_user_mismatch"}
	}
	if snapBefore.StartTicks != expTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	declExe, declCWD := stringVal(decl["executable"]), stringVal(decl["working_directory"])
	expectedCWD := stringVal(eng["working_directory"])
	if expectedCWD == "" {
		expectedCWD = declCWD
	}
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family: family, ExpectedExecutable: declExe, ExpectedCWD: expectedCWD, DeclarationCWD: declCWD,
		StartupArgs: startupArgs, ModelPath: stringVal(modelCfg["local_path"]), ContextSize: int(ctxSize),
		PolystrataConfigPath: stringVal(eng["polystrata_config_path"]),
		Executable:           snapBefore.Executable, Argv: snapBefore.Argv, CWD: snapBefore.CWD,
		MaterializedMLX: opts.MaterializedMLX, PlatformSystem: opts.PlatformSystem,
	}); err != nil {
		return nil, err
	}
	exeSHA, err := platforms.HashFileCached(ctx, snapBefore.Executable)
	if err != nil {
		return nil, mapBindErr(err)
	}
	origin, address, port, err := ServiceOrigin(stringVal(ep["url"]), nil)
	if err != nil {
		return nil, mapBindErr(err)
	}
	isWin := system == "Windows" || system == "windows"
	ownerPID, rawListenerID, err := listenerFn(address, port, pid, isWin)
	if err != nil {
		return nil, mapBindErr(err)
	}
	modelRes, err := evidence.ResolvePathStrict(stringVal(modelCfg["local_path"]))
	if err != nil {
		return nil, mapBindErr(err)
	}
	modelInfo, err := os.Stat(modelRes)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	modelDev, modelIno, _ := platforms.FileDeviceInode(modelRes)
	workers, err := workersFn(pid)
	if err != nil {
		return nil, mapBindErr(err)
	}
	snapAfter, err := inspectFn(pid)
	if err != nil {
		return nil, mapBindErr(err)
	}
	if snapAfter.StartTicks != snapBefore.StartTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	if snapAfter.PID != snapBefore.PID || snapAfter.Executable != snapBefore.Executable ||
		snapAfter.CWD != snapBefore.CWD || snapAfter.SameUser != snapBefore.SameUser ||
		!slices.Equal(snapAfter.Argv, snapBefore.Argv) {
		return nil, &evidence.PreflightError{Code: "local_engine_service_changed"}
	}
	workersAny := make([]any, len(workers))
	for i, w := range workers {
		workersAny[i] = w
	}
	listenerSource, listenerID := evidence.FormatLocalListenerIdentity(system, family, address, port, ownerPID, rawListenerID)
	modelSource := "verified_startup_file_identity"
	if modelInfo.IsDir() {
		modelSource = "verified_startup_directory_identity"
	}
	svc := map[string]any{
		"pid": pid64, "start_ticks": snapBefore.StartTicks,
		"origin": origin, "address": address, "port": int64(port),
		"executable_sha256": exeSHA,
		"argv_sha256":       engines.CanonicalArgvSHA256(append([]string{declExe}, startupArgs...)),
		"cwd_sha256":        engines.CanonicalPathSHA256(snapBefore.CWD),
		"listener_inode":    nil, "listener_identity": listenerID, "listener_source": listenerSource,
		"model_binding": map[string]any{
			"engine": family, "path": modelRes, "device": int64(modelDev), "inode": int64(modelIno), "source": modelSource,
		},
		"workers": workersAny,
	}
	current := map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "definition": localBindingDefinition,
		"installation_sha256": eng["installation_sha256"], "service": svc,
	}
	if _, err := evidence.ValidateLocalBinding(current, cfg); err != nil {
		return nil, err
	}
	if !evidence.ValuesEqual(current, bindingDoc) {
		return nil, &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
	}
	return svc, nil
}

func mapBindErr(err error) error {
	var pf *evidence.PreflightError
	if errors.As(err, &pf) {
		return err
	}
	return &evidence.PreflightError{Code: "local_engine_service_unavailable", Message: err.Error()}
}
