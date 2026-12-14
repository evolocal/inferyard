package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func verifyLocalEnginePreflight(
	ctx context.Context,
	cfg map[string]any,
	system string,
	opts PreflightOptions,
) (map[string]any, []config.FileIdentity, map[string]any, error) {
	runtimeDoc, runtimeFiles, assetFiles, err := config.InspectLocalAssetsCached(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	ep := asMap(cfg["endpoint"])
	bindingDoc, bindingFile, err := config.ReadBoundJSON(ctx, asString(ep["binding_path"]), asString(ep["binding_sha256"]))
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err := evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
		return nil, nil, nil, err
	}
	files := append(append([]config.FileIdentity(nil), assetFiles...), bindingFile)
	for _, rf := range runtimeFiles {
		if !rf.Unchanged() {
			return nil, nil, nil, &evidence.PreflightError{Code: "local_engine_bound_file_changed"}
		}
	}
	svc, err := VerifyBoundService(ctx, cfg, runtimeDoc, bindingDoc, files, system, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	localIdentity := map[string]any{
		"runtime": runtimeDoc,
		"binding": bindingDoc,
	}
	return localIdentity, files, svc, nil
}

// VerifyBoundService re-verifies a local-engine-binding.v1 against the live local process, startup args,
// TCP listener ownership, model path identity, and worker tree, matching local_engines/service.py:verify_bound_service.
func VerifyBoundService(
	ctx context.Context,
	cfg, runtimeDoc, bindingDoc map[string]any,
	boundFiles []config.FileIdentity,
	system string,
	opts PreflightOptions,
) (map[string]any, error) {
	for _, f := range boundFiles {
		if !f.Unchanged() {
			return nil, &evidence.PreflightError{Code: "local_engine_bound_file_changed"}
		}
	}
	eng := asMap(cfg["engine"])
	ep := asMap(cfg["endpoint"])
	model := asMap(cfg["model"])
	family := asString(eng["family"])
	if opts.PlatformSystem == "" {
		if _, _, err := config.CheckFamilyPlatform(family); err != nil {
			return nil, err
		}
	}
	declaration := asMap(runtimeDoc["installation"])
	pid64, _ := strictInt64(ep["server_pid"])
	expectedTicks, _ := strictInt64(ep["process_start_ticks"])
	pid := int(pid64)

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

	snapBefore, err := inspectFn(pid)
	if err != nil {
		return nil, mapLocalServiceErr(err)
	}
	if !snapBefore.SameUser {
		return nil, &evidence.PreflightError{Code: "local_engine_service_user_mismatch"}
	}
	if snapBefore.StartTicks != expectedTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	startupArgs := toStringSlice(eng["startup_args"])
	expectedCWD := asString(eng["working_directory"])
	declCWD := asString(declaration["working_directory"])
	if expectedCWD == "" {
		expectedCWD = declCWD
	}
	ctxSize, _ := strictInt64(asMap(cfg["conditions"])["context_size"])
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family:                  family,
		ExpectedExecutable:      asString(declaration["executable"]),
		ExpectedCWD:             expectedCWD,
		DeclarationCWD:          declCWD,
		StartupArgs:             startupArgs,
		ModelPath:               asString(model["local_path"]),
		ContextSize:             int(ctxSize),
		PolystrataConfigPath:    asString(eng["polystrata_config_path"]),
		Executable:              snapBefore.Executable,
		Argv:                    snapBefore.Argv,
		CWD:                     snapBefore.CWD,
		MaterializedMLX:         opts.MaterializedMLX,
		RejectOMLXRewrittenArgv: false,
		PlatformSystem:          system,
	}); err != nil {
		return nil, err
	}

	exeSHA, err := platforms.HashFileCached(ctx, snapBefore.Executable)
	if err != nil {
		return nil, mapLocalServiceErr(err)
	}
	canonicalArgv := append([]string{asString(declaration["executable"])}, startupArgs...)
	origin, address, port, err := ServiceOrigin(asString(ep["url"]))
	if err != nil {
		return nil, err
	}
	ownerPID, rawListenerID, err := listenerFn(address, port, pid, system == "Windows")
	if err != nil {
		return nil, mapLocalServiceErr(err)
	}
	listenerSource, listenerIdentity := formatLocalListenerIdentity(system, family, address, port, ownerPID, rawListenerID)
	modelBinding, err := buildLocalModelBinding(family, asString(model["local_path"]))
	if err != nil {
		return nil, err
	}
	snapAfter, err := inspectFn(pid)
	if err != nil {
		return nil, mapLocalServiceErr(err)
	}
	if snapAfter.StartTicks != snapBefore.StartTicks {
		return nil, &evidence.PreflightError{Code: "local_engine_pid_reused"}
	}
	if !sameLiveProcessSnapshot(snapBefore, snapAfter) {
		return nil, &evidence.PreflightError{Code: "local_engine_service_changed"}
	}
	workerRows, err := workersFn(pid)
	if err != nil {
		return nil, mapLocalServiceErr(err)
	}
	workersAny := make([]any, len(workerRows))
	for i, w := range workerRows {
		workersAny[i] = w
	}
	serviceDoc := map[string]any{
		"pid":               pid64,
		"start_ticks":       expectedTicks,
		"origin":            origin,
		"address":           address,
		"port":              int64(port),
		"executable_sha256": exeSHA,
		"argv_sha256":       engines.CanonicalArgvSHA256(canonicalArgv),
		"cwd_sha256":        engines.CanonicalPathSHA256(snapBefore.CWD),
		"listener_inode":    nil,
		"listener_identity": listenerIdentity,
		"listener_source":   listenerSource,
		"model_binding":     modelBinding,
		"workers":           workersAny,
	}
	currentBinding := map[string]any{
		"schema_version":      int64(evidence.SchemaVersion),
		"definition":          "local-engine-binding.v1",
		"installation_sha256": asString(eng["installation_sha256"]),
		"service":             serviceDoc,
	}
	if _, err := evidence.ValidateLocalBinding(currentBinding, cfg); err != nil {
		return nil, err
	}
	if !evidence.ValuesEqual(currentBinding, bindingDoc) {
		return nil, &evidence.PreflightError{Code: "local_engine_bound_service_changed"}
	}
	return serviceDoc, nil
}

func formatLocalListenerIdentity(system, family, address string, port, ownerPID int, rawListenerID string) (string, string) {
	isStrata := family == "polystrata" || family == "strata"
	if system == "Darwin" || (!isStrata && family != "llama-cpp") {
		return "lsof:TCP:LISTEN:pid", fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, ownerPID)
	}
	return "psutil:TCP:LISTEN:pid", rawListenerID
}

func buildLocalModelBinding(family, rawModelPath string) (map[string]any, error) {
	resolved, err := evidence.ResolvePathStrict(rawModelPath)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "local_engine_service_unavailable"}
	}
	dev, ino, _ := platforms.FileDeviceInode(resolved)
	src := "verified_startup_file_identity"
	if info.IsDir() {
		src = "verified_startup_directory_identity"
	}
	return map[string]any{
		"engine": family,
		"path":   resolved,
		"device": int64(dev),
		"inode":  int64(ino),
		"source": src,
	}, nil
}

func sameLiveProcessSnapshot(a, b platforms.LiveProcessSnapshot) bool {
	return a.PID == b.PID && a.StartTicks == b.StartTicks && a.Executable == b.Executable &&
		a.CWD == b.CWD && a.SameUser == b.SameUser && slices.Equal(a.Argv, b.Argv)
}

func verifyModelArgument(args []string, cwd string, modelID config.FileIdentity) error {
	val, found, err := engines.OptionalStartupArgValue(args, []string{"-m", "--model"})
	if err != nil || !found || val == "" || strings.HasPrefix(val, "-") {
		return &evidence.PreflightError{Code: "service_model_mapping_unverified"}
	}
	candidate := val
	if !filepath.IsAbs(candidate) {
		candidate = evidence.JoinRaw(cwd, candidate)
	}
	if !fileMatchesIdentity(candidate, modelID) {
		return &evidence.PreflightError{Code: "service_model_argument_mismatch"}
	}
	return nil
}

func executableMatchesIdentity(exePath string, engineID config.FileIdentity) bool {
	return fileMatchesIdentity(exePath, engineID)
}

func fileMatchesIdentity(candidate string, expected config.FileIdentity) bool {
	if candidate == "" || expected.Path == "" {
		return false
	}
	dev, ino, hasID := platforms.FileDeviceInode(candidate)
	if hasID && expected.Inode != 0 {
		return dev == expected.Device && ino == expected.Inode
	}
	stA, errA := os.Stat(candidate)
	stB, errB := os.Stat(expected.Path)
	return errA == nil && errB == nil && os.SameFile(stA, stB)
}

func verifyDarwinMetalBinding(
	cfg map[string]any,
	engineID config.FileIdentity,
	pid int,
	boundFiles []config.FileIdentity,
	mappedFn func(pid int, device uint32, inode uint64) (bool, error),
) (map[string]any, error) {
	eng := asMap(cfg["engine"])
	val, found, err := engines.OptionalStartupArgValue(toStringSlice(eng["startup_args"]), []string{"-ngl", "--gpu-layers", "--n-gpu-layers"})
	if err != nil || !found {
		return nil, &evidence.PreflightError{Code: "metal_offload_configuration_unverified"}
	}
	n, pErr := strconv.Atoi(val)
	if pErr != nil || n <= 0 || !isAllASCII(val) {
		return nil, &evidence.PreflightError{Code: "metal_offload_configuration_unverified"}
	}
	libPath := evidence.JoinRaw(filepath.Dir(engineID.Path), "libggml-metal.dylib")
	var libID *config.FileIdentity
	for i := range boundFiles {
		if fileMatchesIdentity(libPath, boundFiles[i]) {
			cp := boundFiles[i]
			libID = &cp
			break
		}
	}
	if mappedFn == nil {
		mappedFn = hasMappedInodePlatform
	}
	loaded := false
	if libID != nil && libID.Inode != 0 {
		if ok, mErr := mappedFn(pid, uint32(libID.Device), libID.Inode); mErr == nil && ok {
			loaded = true
			if !libID.Unchanged() {
				return nil, &evidence.PreflightError{Code: "identity_file_changed"}
			}
		}
	}
	var loadedPath, libSHA any
	source := "startup_offload_flags"
	if loaded && libID != nil {
		loadedPath = libID.Path
		if libID.SHA256 != "" {
			libSHA = libID.SHA256
		}
		source = "lsof:txt:file_identity"
	}
	return map[string]any{
		"backend":                                "metal",
		"loaded_library":                         loadedPath,
		"library_sha256":                         libSHA,
		"source":                                 source,
		"startup_offload_configuration_verified": true,
		"gpu_residency":                          "not_observed",
	}, nil
}

func attachPlatformProcessFields(out map[string]any, system, address string, port, pid int, rawListenerID string) {
	switch system {
	case "Darwin":
		out["process_start_source"] = "psutil:macos:raw_kernel_starttime:microseconds"
		out["listener_inode"] = nil
		out["listener_identity"] = fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, pid)
		out["listener_source"] = "lsof:TCP:LISTEN:pid"
	case "Windows":
		out["process_start_source"] = "GetProcessTimes:creation_FILETIME_100ns_since_1601"
		out["listener_inode"] = nil
		out["listener_identity"] = fmt.Sprintf("windows:tcp:%s:%d:pid:%d", address, port, pid)
		out["listener_source"] = "GetExtendedTcpTable:owner_pid"
	default:
		out["listener_inode"] = rawListenerID
	}
}

func attachBackendGPU(
	ctx context.Context,
	env map[string]any,
	system, backend string,
	customFn func(ctx context.Context, system, backend string) (map[string]any, error),
) error {
	if backend == "" || backend == "cpu" {
		return nil
	}
	fn := customFn
	if fn == nil {
		fn = backendGPUPlatform
	}
	extra, err := fn(ctx, system, backend)
	if err != nil {
		return err
	}
	for k, v := range extra {
		env[k] = v
	}
	return nil
}

func mapLiveIdentityErr(err error) error {
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return err
	}
	if errors.Is(err, os.ErrNotExist) {
		return &evidence.PreflightError{Code: "service_process_unavailable"}
	}
	return &evidence.PreflightError{Code: "service_identity_unreadable", Message: err.Error()}
}

func mapLocalServiceErr(err error) error {
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return err
	}
	return &evidence.PreflightError{Code: "local_engine_service_unavailable", Message: err.Error()}
}

func samePathForOS(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func isHex64String(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isAllASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}
