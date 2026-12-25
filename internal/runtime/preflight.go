package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"slices"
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
	"inferyard/internal/store"
)

const llamaCppSlotsDebugAdapter = "llama_cpp_b11146_v1"

type PreflightOptions struct {
	Diagnostic                bool
	EnvironmentPolicy, Bundle M
	MaterializedMLX           *embedded.MLXMaterialized
	PlatformSystem            string
	ProcessStartTicks         func(pid int) (int64, error)
	InspectLiveProcess        func(pid int) (platforms.LiveProcessSnapshot, error)
	VerifyListener            func(host string, port int, rootPID int, allowChildren bool) (int, string, error)
	ObserveWorkers            func(rootPID int) ([]M, error)
	ReadProcessEnvVar         func(pid int, key string) (string, bool, error)
	EnvironmentFn             func(ctx context.Context, constants M) (M, error)
	DiskFreeFn                func(path string) (int64, error)
	BackendGPUFn              func(ctx context.Context, system, backend string) (M, error)
	HasMappedInodeFn          func(pid int, device uint32, inode uint64) (bool, error)
}

type PreflightResult struct {
	Identity, Process, Environment, EnvironmentAdmission, LocalEngine, RuntimeLibraryHashes, Bundle M
	Files                                                                                           []config.FileIdentity
	Origin, Address                                                                                 string
	Port                                                                                            int
	DiskFreeBytes                                                                                   int64
	ProcessStartTicksFn                                                                             func(pid int) (int64, error)
}

func StaticPreflight(ctx context.Context, cfg M, opts PreflightOptions) (PreflightResult, error) {
	ctx = pick(ctx != nil, ctx, context.Background())
	system, eng := cmp.Or(opts.PlatformSystem, platforms.PlatformName()), asMap(cfg["engine"])
	backend, adapterName, isLocalEngine := cmp.Or(asString(eng["backend"]), "cpu"), asString(eng["adapter"]), evidence.IsLocalConfig(cfg)
	switch {
	case ctx.Err() != nil:
		return PreflightResult{}, ctx.Err()
	case system != "Linux" && system != "Windows" && system != "Darwin":
		return PreflightResult{}, preflightErr("unsupported_platform")
	case (backend == "metal" && system != "Darwin") || ((backend == "cuda" || backend == "hip") && system == "Darwin"):
		return PreflightResult{}, preflightErr("unsupported_backend_platform")
	case !isLocalEngine && (adapterName == adapters.KVMemAdapterID || adapterName == adapters.NInferAdapterID) && system != "Windows":
		return PreflightResult{}, preflightErr("lab_adapter_requires_windows")
	}
	origin, address, port, err := adapters.ServiceOrigin(asString(asMap(cfg["endpoint"])["url"]), nil)
	if err != nil {
		return PreflightResult{}, err
	}
	envFn, diskFreeFn := pick(opts.EnvironmentFn != nil, opts.EnvironmentFn, platforms.EnvironmentSnapshot), pick(opts.DiskFreeFn != nil, opts.DiskFreeFn, platforms.DiskFreeBytes)
	ancestor := platforms.ExistingAncestor(asString(asMap(cfg["output"])["root"]))
	var localEngine, processInfo, libHashes, env, gpuExtra M
	var identities []config.FileIdentity
	var procErr, envErr, gpuErr, diskErr error
	var diskFree int64
	var wg sync.WaitGroup
	goDo := func(fn func()) { wg.Add(1); go func() { defer wg.Done(); fn() }() }
	goDo(func() {
		switch {
		case isLocalEngine:
			localEngine, identities, processInfo, procErr = verifyLocalEnginePreflight(ctx, cfg, system, opts)
		case adapterName == adapters.KVMemAdapterID || adapterName == adapters.NInferAdapterID:
			var modelID, engineID config.FileIdentity
			if modelID, engineID, identities, libHashes, procErr = bindLabFiles(ctx, cfg); procErr == nil {
				processInfo, procErr = verifyLabProcess(cfg, modelID, engineID, origin, address, port, opts)
			}
		default:
			if identities, libHashes, procErr = bindNonLocalFiles(ctx, cfg); procErr == nil {
				processInfo, procErr = verifyNonLocalProcess(cfg, identities[0], identities[1], address, port, system, identities, opts)
			}
		}
	})
	goDo(func() { env, envErr = envFn(ctx, nil) })
	goDo(func() { diskFree, diskErr = diskFreeFn(ancestor) })
	if backend != "" && backend != "cpu" {
		goDo(func() {
			gpuExtra, gpuErr = pick(opts.BackendGPUFn != nil, opts.BackendGPUFn, backendGPUPlatform)(ctx, system, backend)
		})
	}
	wg.Wait()
	if err = cmp.Or(procErr, envErr, gpuErr, diskErr); err != nil {
		return PreflightResult{}, err
	}
	maps.Copy(env, gpuExtra)
	outCfg := asMap(cfg["output"])
	avail, ok := strictInt64(env["mem_available_bytes"])
	minMem, _ := strictInt64(outCfg["min_available_memory_bytes"])
	minDisk, _ := strictInt64(outCfg["min_disk_bytes"])
	envAdm := EnvironmentAdmission(asMap(cfg["conditions"]), env, opts.Diagnostic, opts.EnvironmentPolicy)
	blockers, _ := envAdm["blockers"].([]string)
	switch {
	case !ok:
		return PreflightResult{}, preflightErr("system_memory_unavailable")
	case avail < minMem:
		return PreflightResult{}, preflightErr("insufficient_available_memory")
	case diskFree < minDisk:
		return PreflightResult{}, preflightErr("insufficient_output_disk")
	case len(blockers) > 0:
		return PreflightResult{}, preflightErr("frozen_environment_mismatch")
	case slices.ContainsFunc(identities, func(item config.FileIdentity) bool { return !item.Unchanged() }):
		return PreflightResult{}, preflightErr("identity_file_changed")
	}
	identityDoc := M{
		"origin": origin, "process": processInfo, "environment": env, "verification": "verified",
		"environment_admission": envAdm, "device_preflight": M{"hardware": M{"disk_free_bytes": diskFree}},
	}
	if localEngine != nil {
		identityDoc["local_engine"] = localEngine
	}
	return PreflightResult{identityDoc, processInfo, env, envAdm, localEngine, libHashes, opts.Bundle, identities, origin, address, port, diskFree, opts.ProcessStartTicks}, nil
}

func verifyLocalEnginePreflight(ctx context.Context, cfg M, system string, opts PreflightOptions) (M, []config.FileIdentity, M, error) {
	runtimeDoc, runtimeFiles, assetFiles, err := config.InspectLocalAssetsCached(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	ep := asMap(cfg["endpoint"])
	bindingDoc, bindingFile, err := config.ReadBoundJSON(ctx, asString(ep["binding_path"]), asString(ep["binding_sha256"]))
	if err != nil {
		return nil, nil, nil, err
	}
	if _, err = evidence.ValidateLocalBinding(bindingDoc, cfg); err != nil {
		return nil, nil, nil, err
	}
	if slices.ContainsFunc(runtimeFiles, func(rf config.FileIdentity) bool { return !rf.Unchanged() }) {
		return nil, nil, nil, preflightErr("local_engine_bound_file_changed")
	}
	files := append(append([]config.FileIdentity(nil), assetFiles...), bindingFile)
	svc, err := adapters.VerifyBoundService(ctx, cfg, runtimeDoc, bindingDoc, files, adapters.BindVerifyOptions{
		PlatformSystem: system, InspectLiveProcess: opts.InspectLiveProcess,
		VerifyListener: opts.VerifyListener, ObserveWorkers: opts.ObserveWorkers, MaterializedMLX: opts.MaterializedMLX,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return M{"runtime": runtimeDoc, "binding": bindingDoc}, files, svc, nil
}

func bindNonLocalFiles(ctx context.Context, cfg M) ([]config.FileIdentity, M, error) {
	model, eng := asMap(cfg["model"]), asMap(cfg["engine"])
	modelID, err := statFile(asString(model["local_path"]))
	if err != nil {
		return nil, nil, err
	}
	ids := []config.FileIdentity{modelID}
	for _, spec := range [][2]string{{asString(eng["binary_path"]), asString(eng["binary_sha256"])}, {asString(model["template_path"]), asString(model["template_sha256"])}} {
		fid, hErr := config.HashFileCached(ctx, spec[0], spec[1])
		if hErr != nil {
			return nil, nil, hErr
		}
		ids = append(ids, fid)
	}
	libHashes, extra, err := loadLibraryManifest(cfg, ids[1])
	if err != nil {
		return nil, nil, err
	}
	return append(ids, extra...), libHashes, nil
}

func parseLibraryManifest(cfg M) (M, error) {
	manifestRaw := asString(asMap(cfg["engine"])["runtime_library_manifest"])
	if manifestRaw == "" {
		return M{}, nil
	}
	raw, rErr := os.ReadFile(manifestRaw)
	parsed, pErr := canonicaljson.ParseStrict(raw)
	if rErr != nil || pErr != nil {
		return nil, preflightErr("library_manifest_unreadable")
	}
	libMap := asMap(parsed)
	if libs := asMap(libMap["libraries"]); libs != nil {
		if _, hasBin := libMap["engine_binary"]; hasBin {
			libMap = libs
		}
	}
	if len(libMap) == 0 {
		return nil, preflightErr("invalid_library_manifest")
	}
	for filename, rawDigest := range libMap {
		if digest, ok := rawDigest.(string); filename == "" || filepath.Base(filename) != filename || strings.ContainsAny(filename, `/\`) || !ok || !store.IsValidHexSHA256(digest) {
			return nil, preflightErr("invalid_library_manifest")
		}
	}
	return libMap, nil
}

func loadLibraryManifest(cfg M, engineID config.FileIdentity) (M, []config.FileIdentity, error) {
	libMap, err := parseLibraryManifest(cfg)
	if err != nil || len(libMap) == 0 {
		return libMap, nil, err
	}
	engineDir, extra := filepath.Dir(asString(asMap(cfg["engine"])["binary_path"])), make([]config.FileIdentity, 0, len(libMap))
	for _, filename := range slices.Sorted(maps.Keys(libMap)) {
		libPath := evidence.JoinRaw(engineDir, filename)
		if libRes, rErr := evidence.ResolvePath(libPath); rErr == nil && pick(stdruntime.GOOS == "windows", strings.EqualFold(libRes, engineID.Path), libRes == engineID.Path) {
			if asString(libMap[filename]) != engineID.SHA256 {
				return nil, nil, preflightErr("identity_hash_mismatch")
			}
			continue
		}
		libID, sErr := statFile(libPath)
		if sErr != nil {
			return nil, nil, sErr
		}
		extra = append(extra, libID)
	}
	return libMap, extra, nil
}

type verifiedProcessResult struct {
	pid                  int
	pid64, expectedTicks int64
	snap                 platforms.LiveProcessSnapshot
	sanitized            []string
	rawListenerID        string
}

func verifyLiveServiceProcess(cfg M, modelID, engineID config.FileIdentity, address string, port int, opts PreflightOptions, checkExtra func(int, platforms.LiveProcessSnapshot, []string) error) (vp verifiedProcessResult, err error) {
	_, pid64, expectedTicks := endpointProc(cfg)
	eng, pid := asMap(cfg["engine"]), int(pid64)
	ticksFn := pick(opts.ProcessStartTicks != nil, opts.ProcessStartTicks, platforms.ProcessStartTicks)
	inspectFn := pick(opts.InspectLiveProcess != nil, opts.InspectLiveProcess, platforms.InspectLiveProcess)
	listenerFn := pick(opts.VerifyListener != nil, opts.VerifyListener, platforms.VerifyTCPListenerOwner)
	checkTicks := func() error {
		t, e := mapProcessStartTicks(ticksFn, pid)
		return cmp.Or(e, pick(t != expectedTicks, preflightErr("service_process_identity_changed"), error(nil)))
	}
	if err = checkTicks(); err != nil {
		return vp, err
	}
	snap, e := inspectFn(pid)
	if e != nil {
		return vp, mapLiveIdentityErr(e)
	}
	if checkExtra != nil {
		if e = checkExtra(pid, snap, nil); e != nil {
			return vp, e
		}
	}
	switch {
	case !fileMatchesIdentity(snap.Executable, engineID):
		return vp, preflightErr("service_binary_mismatch")
	case len(snap.Argv) == 0:
		return vp, preflightErr("service_identity_unreadable")
	}
	args, sanitized := snap.Argv[1:], engines.SanitizedStartupArguments(snap.Argv[1:])
	if !slices.Equal(sanitized, toStringSlice(eng["startup_args"])) {
		return vp, preflightErr("service_startup_arguments_mismatch")
	}
	if checkExtra != nil {
		if e = checkExtra(pid, snap, args); e != nil {
			return vp, e
		}
	}
	ownerPID, rawListenerID, lErr := listenerFn(address, port, pid, false)
	if lErr != nil {
		if pe, ok := errors.AsType[*evidence.PreflightError](lErr); ok && pe.Code == "local_engine_listener_mismatch" {
			return vp, preflightErr("endpoint_pid_mismatch")
		} else if ok && pe.Code == "service_process_identity_changed" {
			return vp, lErr
		}
		return vp, &evidence.PreflightError{Code: "listener_identity_unavailable", Message: lErr.Error()}
	}
	if ownerPID != pid {
		return vp, preflightErr("endpoint_pid_mismatch")
	}
	if err = checkTicks(); err != nil {
		return vp, err
	}
	if !engineID.Unchanged() || !modelID.Unchanged() {
		return vp, preflightErr("identity_file_changed")
	}
	return verifiedProcessResult{pid, pid64, expectedTicks, snap, sanitized, rawListenerID}, nil
}

func verifyNonLocalProcess(cfg M, modelID, engineID config.FileIdentity, address string, port int, system string, boundFiles []config.FileIdentity, opts PreflightOptions) (M, error) {
	eng, envVarFn := asMap(cfg["engine"]), pick(opts.ReadProcessEnvVar != nil, opts.ReadProcessEnvVar, platforms.ReadProcessEnvVar)
	requireSlotsDebug := asBool(eng["slots_debug"]) || asString(eng["adapter"]) == llamaCppSlotsDebugAdapter
	vp, err := verifyLiveServiceProcess(cfg, modelID, engineID, address, port, opts, func(pid int, snap platforms.LiveProcessSnapshot, args []string) error {
		if args == nil {
			return nil
		}
		if requireSlotsDebug {
			if val, found, eErr := envVarFn(pid, "LLAMA_SERVER_SLOTS_DEBUG"); eErr != nil {
				return mapLiveIdentityErr(eErr)
			} else if !found || val != "1" {
				return preflightErr("service_slots_debug_environment_mismatch")
			}
		}
		val, found, aErr := engines.OptionalStartupArgValue(args, []string{"-m", "--model"})
		if aErr != nil || !found || val == "" || strings.HasPrefix(val, "-") {
			return preflightErr("service_model_mapping_unverified")
		}
		val = pick(!filepath.IsAbs(val), evidence.JoinRaw(snap.CWD, val), val)
		return pick(!fileMatchesIdentity(val, modelID), preflightErr("service_model_argument_mismatch"), error(nil))
	})
	if err != nil {
		return nil, err
	}
	out := M{
		"pid": vp.pid64, "start_ticks": vp.expectedTicks, "binary": "verified", "model_mapping": "not_observed",
		"model_binding": pick(system == "Windows", "verified_startup_file_identity", "verified_startup_file_inode"),
		"endpoint":      "verified", "startup_args": vp.sanitized,
	}
	attachPlatformProcessFields(out, system, address, port, vp.pid, vp.rawListenerID)
	if requireSlotsDebug {
		out["slots_debug_environment_verified"] = true
	}
	if system == "Darwin" && asString(eng["backend"]) == "metal" {
		if out["gpu_backend"], err = verifyDarwinMetalBinding(cfg, engineID, vp.pid, boundFiles, opts.HasMappedInodeFn); err != nil {
			return nil, err
		}
	}
	return out, nil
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

func verifyDarwinMetalBinding(cfg M, engineID config.FileIdentity, pid int, boundFiles []config.FileIdentity, mappedFn func(int, uint32, uint64) (bool, error)) (M, error) {
	val, found, err := engines.OptionalStartupArgValue(toStringSlice(asMap(cfg["engine"])["startup_args"]), []string{"-ngl", "--gpu-layers", "--n-gpu-layers"})
	if n, pErr := strconv.Atoi(val); err != nil || !found || pErr != nil || n <= 0 || strings.Trim(val, "0123456789") != "" {
		return nil, preflightErr("metal_offload_configuration_unverified")
	}
	libPath, source := evidence.JoinRaw(filepath.Dir(engineID.Path), "libggml-metal.dylib"), "startup_offload_flags"
	var loadedPath, libSHA any
	if idx := slices.IndexFunc(boundFiles, func(f config.FileIdentity) bool { return fileMatchesIdentity(libPath, f) }); idx >= 0 && boundFiles[idx].Inode != 0 {
		libID := boundFiles[idx]
		if ok, mErr := pick(mappedFn != nil, mappedFn, hasMappedInodePlatform)(pid, uint32(libID.Device), libID.Inode); mErr == nil && ok {
			if !libID.Unchanged() {
				return nil, preflightErr("identity_file_changed")
			}
			loadedPath, libSHA, source = libID.Path, pick[any](libID.SHA256 != "", libID.SHA256, nil), "lsof:txt:file_identity"
		}
	}
	return M{"backend": "metal", "loaded_library": loadedPath, "library_sha256": libSHA, "source": source, "startup_offload_configuration_verified": true, "gpu_residency": "not_observed"}, nil
}

func attachPlatformProcessFields(out M, system, address string, port, pid int, rawListenerID string) {
	switch system {
	case "Darwin":
		out["process_start_source"], out["listener_inode"] = "psutil:macos:raw_kernel_starttime:microseconds", nil
		out["listener_identity"], out["listener_source"] = fmt.Sprintf("macos:tcp:%s:%d:pid:%d", address, port, pid), "lsof:TCP:LISTEN:pid"
	case "Windows":
		out["process_start_source"], out["listener_inode"] = "GetProcessTimes:creation_FILETIME_100ns_since_1601", nil
		out["listener_identity"], out["listener_source"] = fmt.Sprintf("windows:tcp:%s:%d:pid:%d", address, port, pid), "GetExtendedTcpTable:owner_pid"
	default:
		out["listener_inode"] = rawListenerID
	}
}

func mapLiveIdentityErr(err error) error {
	return pick(errors.Is(err, os.ErrNotExist), preflightErr("service_process_unavailable"), wrapPreflight(err, "service_identity_unreadable"))
}
