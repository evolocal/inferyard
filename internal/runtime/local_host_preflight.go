package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"inferyard/internal/adapters"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

const llamaCppSlotsDebugAdapter = "llama_cpp_b11146_v1"

// PreflightOptions configures StaticPreflight behavior and provides optional test seams.
type PreflightOptions struct {
	Diagnostic        bool
	EnvironmentPolicy map[string]any
	Bundle            map[string]any
	MaterializedMLX   *embedded.MLXMaterialized

	PlatformSystem     string
	ProcessStartTicks  func(pid int) (int64, error)
	InspectLiveProcess func(pid int) (platforms.LiveProcessSnapshot, error)
	VerifyListener     func(host string, port int, rootPID int, allowChildren bool) (int, string, error)
	ObserveWorkers     func(rootPID int) ([]map[string]any, error)
	ReadProcessEnvVar  func(pid int, key string) (string, bool, error)
	EnvironmentFn      func(ctx context.Context, constants map[string]any) (map[string]any, error)
	DiskFreeFn         func(path string) (int64, error)
	BackendGPUFn       func(ctx context.Context, system, backend string) (map[string]any, error)
	HasMappedInodeFn   func(pid int, device uint32, inode uint64) (bool, error)
}

// PreflightResult captures verified host, process, file, and environment identity produced by StaticPreflight.
type PreflightResult struct {
	Identity             map[string]any
	Files                []config.FileIdentity
	Origin               string
	Address              string
	Port                 int
	Process              map[string]any
	Environment          map[string]any
	EnvironmentAdmission map[string]any
	DiskFreeBytes        int64
	LocalEngine          map[string]any
	RuntimeLibraryHashes map[string]any
	Bundle               map[string]any
	ProcessStartTicksFn  func(pid int) (int64, error)
}

func ServiceOrigin(rawURL string) (string, string, int, error) {
	return adapters.ServiceOrigin(rawURL, nil)
}

func ResolveLoopbackOrigin(rawURL string) (string, string, int, error) {
	return adapters.ResolveLoopbackOrigin(rawURL, nil)
}

// VerifyBoundService delegates to the single authoritative adapters.VerifyBoundService implementation.
func VerifyBoundService(
	ctx context.Context,
	cfg, runtimeDoc, bindingDoc map[string]any,
	boundFiles []config.FileIdentity,
	system string,
	opts PreflightOptions,
) (map[string]any, error) {
	return adapters.VerifyBoundService(ctx, cfg, runtimeDoc, bindingDoc, boundFiles, adapters.BindVerifyOptions{
		PlatformSystem:     system,
		InspectLiveProcess: opts.InspectLiveProcess,
		VerifyListener:     opts.VerifyListener,
		ObserveWorkers:     opts.ObserveWorkers,
		MaterializedMLX:    opts.MaterializedMLX,
	})
}

func formatLocalListenerIdentity(system, family, address string, port, ownerPID int, rawListenerID string) (string, string) {
	return evidence.FormatLocalListenerIdentity(system, family, address, port, ownerPID, rawListenerID)
}

// StatFile captures regular-file metadata without hashing.
func StatFile(targetPath string) (config.FileIdentity, error) {
	if targetPath == "" {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	if !info.Mode().IsRegular() {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_not_regular_file"}
	}
	resolved, err := evidence.ResolvePath(targetPath)
	if err != nil {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	dev, ino, ok := platforms.FileDeviceInode(resolved)
	if !ok {
		return config.FileIdentity{}, &evidence.PreflightError{Code: "identity_file_unreadable"}
	}
	return config.FileIdentity{
		Path: resolved, Size: info.Size(), Device: dev, Inode: ino, MtimeNS: info.ModTime().UnixNano(),
	}, nil
}

// CheckResources validates available host memory and output disk space against cfg["output"].
func CheckResources(cfg map[string]any, available any, freeDisk int64) error {
	avail, ok := strictInt64(available)
	if !ok {
		return &evidence.PreflightError{Code: "system_memory_unavailable"}
	}
	out := asMap(cfg["output"])
	minMem, _ := strictInt64(out["min_available_memory_bytes"])
	minDisk, _ := strictInt64(out["min_disk_bytes"])
	if avail < minMem {
		return &evidence.PreflightError{Code: "insufficient_available_memory"}
	}
	if freeDisk < minDisk {
		return &evidence.PreflightError{Code: "insufficient_output_disk"}
	}
	return nil
}

// StaticPreflight runs read-only host, file, library manifest, live process, listener,
// local-engine binding, GPU, resource, and environment admission checks in parallel.
func StaticPreflight(ctx context.Context, cfg map[string]any, opts PreflightOptions) (PreflightResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PreflightResult{}, err
	}
	system := opts.PlatformSystem
	if system == "" {
		system = platforms.PlatformName()
	}
	eng := asMap(cfg["engine"])
	backend := asString(eng["backend"])
	if backend == "" {
		backend = "cpu"
	}
	if system != "Linux" && system != "Windows" && system != "Darwin" {
		return PreflightResult{}, &evidence.PreflightError{Code: "unsupported_platform"}
	}
	if (backend == "metal" && system != "Darwin") || ((backend == "cuda" || backend == "hip") && system == "Darwin") {
		return PreflightResult{}, &evidence.PreflightError{Code: "unsupported_backend_platform"}
	}
	origin, address, port, err := adapters.ServiceOrigin(asString(asMap(cfg["endpoint"])["url"]), nil)
	if err != nil {
		return PreflightResult{}, err
	}
	adapterName := asString(eng["adapter"])
	isLocalEngine := evidence.IsLocalConfig(cfg)
	if !isLocalEngine && (adapterName == adapters.KVMemAdapterID || adapterName == adapters.NInferAdapterID) && system != "Windows" {
		return PreflightResult{}, &evidence.PreflightError{Code: "lab_adapter_requires_windows"}
	}
	envFn := opts.EnvironmentFn
	if envFn == nil {
		envFn = platforms.EnvironmentSnapshot
	}
	diskFreeFn := opts.DiskFreeFn
	if diskFreeFn == nil {
		diskFreeFn = platforms.DiskFreeBytes
	}
	ancestor := platforms.ExistingAncestor(asString(asMap(cfg["output"])["root"]))

	var (
		localEngine, processInfo, libHashes, env, gpuExtra map[string]any
		identities                                         []config.FileIdentity
		procErr, envErr, gpuErr, diskErr                   error
		diskFree                                           int64
	)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		switch {
		case isLocalEngine:
			localEngine, identities, processInfo, procErr = verifyLocalEnginePreflight(ctx, cfg, system, opts)
		case adapterName == adapters.KVMemAdapterID || adapterName == adapters.NInferAdapterID:
			var modelID, engineID config.FileIdentity
			modelID, engineID, identities, libHashes, procErr = bindLabFiles(ctx, cfg)
			if procErr == nil {
				processInfo, procErr = verifyLabProcess(cfg, modelID, engineID, origin, address, port, opts)
			}
		default:
			identities, libHashes, procErr = bindNonLocalFiles(ctx, cfg)
			if procErr == nil {
				processInfo, procErr = verifyNonLocalProcess(cfg, identities[0], identities[1], address, port, system, identities, opts)
			}
		}
	}()
	go func() { defer wg.Done(); env, envErr = envFn(ctx, nil) }()
	go func() { defer wg.Done(); diskFree, diskErr = diskFreeFn(ancestor) }()
	if backend != "" && backend != "cpu" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn := opts.BackendGPUFn
			if fn == nil {
				fn = backendGPUPlatform
			}
			gpuExtra, gpuErr = fn(ctx, system, backend)
		}()
	}
	wg.Wait()

	for _, e := range []error{procErr, envErr, gpuErr, diskErr} {
		if e != nil {
			return PreflightResult{}, e
		}
	}
	for k, v := range gpuExtra {
		env[k] = v
	}
	if err := CheckResources(cfg, env["mem_available_bytes"], diskFree); err != nil {
		return PreflightResult{}, err
	}
	envAdm := EnvironmentAdmission(asMap(cfg["conditions"]), env, opts.Diagnostic, opts.EnvironmentPolicy)
	if blockers, _ := envAdm["blockers"].([]string); len(blockers) > 0 {
		return PreflightResult{}, &evidence.PreflightError{Code: "frozen_environment_mismatch"}
	}
	for _, item := range identities {
		if !item.Unchanged() {
			return PreflightResult{}, &evidence.PreflightError{Code: "identity_file_changed"}
		}
	}
	identityDoc := map[string]any{
		"origin": origin, "process": processInfo, "environment": env,
		"verification": "verified", "environment_admission": envAdm,
		"device_preflight": map[string]any{"hardware": map[string]any{"disk_free_bytes": diskFree}},
	}
	if localEngine != nil {
		identityDoc["local_engine"] = localEngine
	}
	return PreflightResult{
		Identity: identityDoc, Files: identities, Origin: origin, Address: address, Port: port,
		Process: processInfo, Environment: env, EnvironmentAdmission: envAdm, DiskFreeBytes: diskFree,
		LocalEngine: localEngine, RuntimeLibraryHashes: libHashes, Bundle: opts.Bundle,
		ProcessStartTicksFn: opts.ProcessStartTicks,
	}, nil
}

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
	return map[string]any{"runtime": runtimeDoc, "binding": bindingDoc}, files, svc, nil
}

func bindNonLocalFiles(ctx context.Context, cfg map[string]any) ([]config.FileIdentity, map[string]any, error) {
	model, eng := asMap(cfg["model"]), asMap(cfg["engine"])
	modelID, err := StatFile(asString(model["local_path"]))
	if err != nil {
		return nil, nil, err
	}
	engineID, err := config.HashFileCached(ctx, asString(eng["binary_path"]), asString(eng["binary_sha256"]))
	if err != nil {
		return nil, nil, err
	}
	templateID, err := config.HashFileCached(ctx, asString(model["template_path"]), asString(model["template_sha256"]))
	if err != nil {
		return nil, nil, err
	}
	identities := []config.FileIdentity{modelID, engineID, templateID}
	libHashes, extra, err := loadLibraryManifest(cfg, engineID)
	if err != nil {
		return nil, nil, err
	}
	return append(identities, extra...), libHashes, nil
}

func parseLibraryManifest(cfg map[string]any) (map[string]any, error) {
	manifestRaw := asString(asMap(cfg["engine"])["runtime_library_manifest"])
	if manifestRaw == "" {
		return map[string]any{}, nil
	}
	raw, err := os.ReadFile(manifestRaw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "library_manifest_unreadable"}
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &evidence.PreflightError{Code: "library_manifest_unreadable"}
	}
	manifestObj, ok := parsed.(map[string]any)
	if !ok || len(manifestObj) == 0 {
		return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
	}
	libMap := manifestObj
	if libs := asMap(manifestObj["libraries"]); libs != nil {
		if _, hasBin := manifestObj["engine_binary"]; hasBin {
			libMap = libs
		}
	}
	if len(libMap) == 0 {
		return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
	}
	for filename, rawDigest := range libMap {
		digest, ok := rawDigest.(string)
		if filename == "" || filepath.Base(filename) != filename || strings.ContainsAny(filename, `/\`) || !isHex64String(digest) || !ok {
			return nil, &evidence.PreflightError{Code: "invalid_library_manifest"}
		}
	}
	return libMap, nil
}

func loadLibraryManifest(cfg map[string]any, engineID config.FileIdentity) (map[string]any, []config.FileIdentity, error) {
	libMap, err := parseLibraryManifest(cfg)
	if err != nil || len(libMap) == 0 {
		return libMap, nil, err
	}
	keys := make([]string, 0, len(libMap))
	for k := range libMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	engineDir := filepath.Dir(asString(asMap(cfg["engine"])["binary_path"]))
	extra := make([]config.FileIdentity, 0, len(keys))
	for _, filename := range keys {
		libPath := evidence.JoinRaw(engineDir, filename)
		if libRes, rErr := evidence.ResolvePath(libPath); rErr == nil && samePathForOS(libRes, engineID.Path) {
			if asString(libMap[filename]) != engineID.SHA256 {
				return nil, nil, &evidence.PreflightError{Code: "identity_hash_mismatch"}
			}
			continue
		}
		libID, sErr := StatFile(libPath)
		if sErr != nil {
			return nil, nil, sErr
		}
		extra = append(extra, libID)
	}
	return libMap, extra, nil
}

type verifiedProcessResult struct {
	pid           int
	pid64         int64
	expectedTicks int64
	snap          platforms.LiveProcessSnapshot
	args          []string
	sanitized     []string
	rawListenerID string
}

// verifyLiveServiceProcess runs the shared process-incarnation, binary, startup-args, listener,
// and post-check invariant sequence shared by non-local (Prism) and lab (NInfer/KVMem) services.
func verifyLiveServiceProcess(
	cfg map[string]any,
	modelID, engineID config.FileIdentity,
	address string,
	port int,
	opts PreflightOptions,
	checkExtra func(pid int, snap platforms.LiveProcessSnapshot, args []string) error,
) (verifiedProcessResult, error) {
	ep, eng := asMap(cfg["endpoint"]), asMap(cfg["engine"])
	pid64, _ := strictInt64(ep["server_pid"])
	expectedTicks, _ := strictInt64(ep["process_start_ticks"])
	pid := int(pid64)
	ticksFn := opts.ProcessStartTicks
	if ticksFn == nil {
		ticksFn = platforms.ProcessStartTicks
	}
	inspectFn := opts.InspectLiveProcess
	if inspectFn == nil {
		inspectFn = platforms.InspectLiveProcess
	}
	listenerFn := opts.VerifyListener
	if listenerFn == nil {
		listenerFn = platforms.VerifyTCPListenerOwner
	}
	if curTicks, err := mapProcessStartTicks(ticksFn, pid); err != nil {
		return verifiedProcessResult{}, err
	} else if curTicks != expectedTicks {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "service_process_identity_changed"}
	}
	snap, err := inspectFn(pid)
	if err != nil {
		return verifiedProcessResult{}, mapLiveIdentityErr(err)
	}
	if checkExtra != nil {
		if err := checkExtra(pid, snap, nil); err != nil {
			return verifiedProcessResult{}, err
		}
	}
	if !fileMatchesIdentity(snap.Executable, engineID) {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "service_binary_mismatch"}
	}
	if len(snap.Argv) == 0 {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "service_identity_unreadable"}
	}
	args := snap.Argv[1:]
	sanitized := engines.SanitizedStartupArguments(args)
	if !slices.Equal(sanitized, toStringSlice(eng["startup_args"])) {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "service_startup_arguments_mismatch"}
	}
	if checkExtra != nil {
		if err := checkExtra(pid, snap, args); err != nil {
			return verifiedProcessResult{}, err
		}
	}
	ownerPID, rawListenerID, lErr := listenerFn(address, port, pid, false)
	if lErr != nil {
		var pe *evidence.PreflightError
		if errors.As(lErr, &pe) && pe.Code == "local_engine_listener_mismatch" {
			return verifiedProcessResult{}, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
		}
		if errors.As(lErr, &pe) && pe.Code == "service_process_identity_changed" {
			return verifiedProcessResult{}, lErr
		}
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "listener_identity_unavailable", Message: lErr.Error()}
	}
	if ownerPID != pid {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "endpoint_pid_mismatch"}
	}
	if afterTicks, err := mapProcessStartTicks(ticksFn, pid); err != nil {
		return verifiedProcessResult{}, err
	} else if afterTicks != expectedTicks {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "service_process_identity_changed"}
	}
	if !engineID.Unchanged() || !modelID.Unchanged() {
		return verifiedProcessResult{}, &evidence.PreflightError{Code: "identity_file_changed"}
	}
	return verifiedProcessResult{
		pid: pid, pid64: pid64, expectedTicks: expectedTicks,
		snap: snap, args: args, sanitized: sanitized, rawListenerID: rawListenerID,
	}, nil
}

func verifyNonLocalProcess(
	cfg map[string]any,
	modelID, engineID config.FileIdentity,
	address string,
	port int,
	system string,
	boundFiles []config.FileIdentity,
	opts PreflightOptions,
) (map[string]any, error) {
	eng := asMap(cfg["engine"])
	envVarFn := opts.ReadProcessEnvVar
	if envVarFn == nil {
		envVarFn = platforms.ReadProcessEnvVar
	}
	requireSlotsDebug := asBool(eng["slots_debug"]) || asString(eng["adapter"]) == llamaCppSlotsDebugAdapter
	vp, err := verifyLiveServiceProcess(cfg, modelID, engineID, address, port, opts, func(pid int, snap platforms.LiveProcessSnapshot, args []string) error {
		if args == nil {
			return nil
		}
		if requireSlotsDebug {
			val, found, eErr := envVarFn(pid, "LLAMA_SERVER_SLOTS_DEBUG")
			if eErr != nil {
				return mapLiveIdentityErr(eErr)
			}
			if !found || val != "1" {
				return &evidence.PreflightError{Code: "service_slots_debug_environment_mismatch"}
			}
		}
		return verifyModelArgument(args, snap.CWD, modelID)
	})
	if err != nil {
		return nil, err
	}
	modelBinding := "verified_startup_file_inode"
	if system == "Windows" {
		modelBinding = "verified_startup_file_identity"
	}
	out := map[string]any{
		"pid": vp.pid64, "start_ticks": vp.expectedTicks, "binary": "verified",
		"model_mapping": "not_observed", "model_binding": modelBinding,
		"endpoint": "verified", "startup_args": vp.sanitized,
	}
	attachPlatformProcessFields(out, system, address, port, vp.pid, vp.rawListenerID)
	if requireSlotsDebug {
		out["slots_debug_environment_verified"] = true
	}
	if system == "Darwin" && asString(eng["backend"]) == "metal" {
		metal, mErr := verifyDarwinMetalBinding(cfg, engineID, vp.pid, boundFiles, opts.HasMappedInodeFn)
		if mErr != nil {
			return nil, mErr
		}
		out["gpu_backend"] = metal
	}
	return out, nil
}

func verifyModelArgument(args []string, cwd string, modelID config.FileIdentity) error {
	val, found, err := engines.OptionalStartupArgValue(args, []string{"-m", "--model"})
	if err != nil || !found || val == "" || strings.HasPrefix(val, "-") {
		return &evidence.PreflightError{Code: "service_model_mapping_unverified"}
	}
	if !filepath.IsAbs(val) {
		val = evidence.JoinRaw(cwd, val)
	}
	if !fileMatchesIdentity(val, modelID) {
		return &evidence.PreflightError{Code: "service_model_argument_mismatch"}
	}
	return nil
}

func fileMatchesIdentity(candidate string, expected config.FileIdentity) bool {
	if candidate == "" || expected.Path == "" {
		return false
	}
	if dev, ino, hasID := platforms.FileDeviceInode(candidate); hasID && expected.Inode != 0 {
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
	val, found, err := engines.OptionalStartupArgValue(toStringSlice(asMap(cfg["engine"])["startup_args"]), []string{"-ngl", "--gpu-layers", "--n-gpu-layers"})
	if err != nil || !found {
		return nil, &evidence.PreflightError{Code: "metal_offload_configuration_unverified"}
	}
	if n, pErr := strconv.Atoi(val); pErr != nil || n <= 0 || strings.Trim(val, "0123456789") != "" {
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
	var loadedPath, libSHA any
	source := "startup_offload_flags"
	if libID != nil && libID.Inode != 0 {
		if ok, mErr := mappedFn(pid, uint32(libID.Device), libID.Inode); mErr == nil && ok {
			if !libID.Unchanged() {
				return nil, &evidence.PreflightError{Code: "identity_file_changed"}
			}
			loadedPath = libID.Path
			if libID.SHA256 != "" {
				libSHA = libID.SHA256
			}
			source = "lsof:txt:file_identity"
		}
	}
	return map[string]any{
		"backend": "metal", "loaded_library": loadedPath, "library_sha256": libSHA,
		"source": source, "startup_offload_configuration_verified": true, "gpu_residency": "not_observed",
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
