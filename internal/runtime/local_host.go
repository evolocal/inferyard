package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
)

const (
	llamaCppSlotsDebugAdapter = "llama_cpp_b11146_v1"
	labMaxDirectoryBytes      = 16 * 1024 * 1024
	pstateNoTurboRelPath      = "devices/system/cpu/intel_pstate/no_turbo"
)

var (
	labNInferMagic  = []byte("NINFER\x00\x03")
	labRequiredKeys = []string{"components", "objects", "bindings", "uses", "files"}
	labAllowedKeys  = map[string]bool{"components": true, "objects": true, "bindings": true, "uses": true, "files": true, "metadata": true, "provenance": true}
	labRoleOrder    = map[string]int{"model": 0, "engine": 1, "template": 2, "component_ledger": 3, "library": 4}
)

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

func gpuBackendResult(backend, defaultSrc string, gpu M, errCode string) (M, error) {
	if asString(gpu["status"]) != "observed" {
		return nil, preflightErr(errCode)
	}
	return M{"gpu": M{"backend": backend, "source": cmp.Or(asString(gpu["source"]), defaultSrc), "devices": gpu["devices"]}}, nil
}
func checkProcessGone(fn func(int) (int64, error), pid, ticks int64, aliveCode string) error {
	alive, err := isProcessAlive(fn, int(pid), ticks)
	return cmp.Or(err, pick(alive, preflightErr(aliveCode), error(nil)))
}
func RequireGone(svc hostlock.ServiceProcess, processStart func(int) (int64, error)) error {
	processStart = pick(processStart != nil, processStart, platforms.ProcessStartTicks)
	for _, p := range append([]hostlock.WorkerProcess{{PID: svc.PID, StartTicks: svc.StartTicks}}, svc.Workers...) {
		if err := checkProcessGone(processStart, p.PID, p.StartTicks, "previous_local_process_still_alive"); err != nil {
			return err
		}
	}
	return nil
}
func positivePIDTicks(m M) (int64, int64, bool) {
	pid, pOK := strictInt64(m["pid"])
	ticks, tOK := strictInt64(m["start_ticks"])
	return pid, ticks, m != nil && pOK && pid > 0 && tOK && ticks > 0
}

func admitLocalHostWithBundle(lock *hostlock.Lock, cfg, bundle M, preflight PreflightResult) error {
	switch {
	case lock == nil:
		return preflightErr(hostlock.ErrCodeLockNotHeld)
	case cfg == nil:
		return preflightErr("local_engine_binding_invalid")
	}
	bundle = firstMap(bundle, preflight.Bundle, asMap(cfg["bundle"]))
	scopeSHA, err := canonicaljson.Digest(M{"model": cfg["model"], "engine": cfg["engine"], "generation": cfg["generation"], "conditions": cfg["conditions"], "bundle": bundle}, true)
	svcMap := firstMap(asMap(asMap(preflight.LocalEngine["binding"])["service"]), asMap(asMap(asMap(preflight.Identity["local_engine"])["binding"])["service"]), preflight.Process)
	pid, ticks, ok := positivePIDTicks(svcMap)
	if err != nil || !ok {
		return preflightErr("local_engine_binding_invalid")
	}
	rawWorkers := asMapSlice(svcMap["workers"])
	workers := make([]hostlock.WorkerProcess, 0, len(rawWorkers))
	for _, rw := range rawWorkers {
		wpid, wticks, wok := positivePIDTicks(rw)
		if !wok {
			return preflightErr("local_engine_binding_invalid")
		}
		workers = append(workers, hostlock.WorkerProcess{PID: wpid, StartTicks: wticks})
	}
	return lock.AdmitLocalService(scopeSHA, hostlock.ServiceProcess{PID: pid, StartTicks: ticks, Workers: workers})
}

func localSafetyPolicy(plan, cfg M) (M, error) {
	exp := asMap(plan["experiment"])
	policy, required := asMap(exp["safety"]), asMap(cfg["safety"])
	polInt, polOK := asFloat64(policy["interval_seconds"])
	reqInt, reqOK := asFloat64(required["interval_seconds"])
	engCaps, hasEngCaps := engine.CapabilitiesOf(asString(asMap(cfg["engine"])["family"]))
	allowFixedOutput := asString(exp["profile"]) == config.ContextSpeedProfile && hasEngCaps && engCaps.UsesLocalContextSpeed
	switch {
	case policy == nil || required == nil || !polOK || !reqOK || polInt > reqInt || (asBool(required["check_environment"]) && !asBool(policy["check_environment"])):
		return nil, preflightErr("local_engine_safety_policy_required")
	case slices.ContainsFunc(asMapSlice(exp["workloads"]), func(w M) bool {
		return asString(asMap(w["protocol"])["kind"]) != "fixed" || w["input_target_tokens"] != nil || w["cache_protocol"] != nil || (!allowFixedOutput && asString(w["output_mode"]) == config.FixedOutputMode)
	}):
		return nil, preflightErr("local_engine_protocol_not_supported")
	}
	return policy, nil
}

func sameProcess(oldEp, newEp M) bool {
	p1, ok1 := strictInt64(oldEp["server_pid"])
	p2, ok2 := strictInt64(newEp["server_pid"])
	t1, ok3 := strictInt64(oldEp["process_start_ticks"])
	t2, ok4 := strictInt64(newEp["process_start_ticks"])
	return oldEp != nil && newEp != nil && ok1 && ok2 && ok3 && ok4 && p1 == p2 && t1 == t2
}

func validateServiceTransition(previous *analysis.TrialData, newCfg M, processStart func(int) (int64, error), reason string, serialContinuation bool) (string, error) {
	if previous == nil || previous.Config == nil || newCfg == nil {
		return "", preflightErr(reason)
	}
	processStart = pick(processStart != nil, processStart, platforms.ProcessStartTicks)
	if sameProcess(asMap(previous.Config["endpoint"]), asMap(newCfg["endpoint"])) {
		oldCond, newCond := asMap(previous.Config["conditions"]), asMap(newCfg["conditions"])
		reusable := !asBool(asMap(newCfg["execution"])["require_fresh_process"]) && !asBool(asMap(previous.Config["execution"])["require_fresh_process"]) &&
			asString(asMap(previous.Config["endpoint"])["url"]) == asString(asMap(newCfg["endpoint"])["url"]) &&
			!slices.ContainsFunc([]string{"model", "engine", "generation"}, func(s string) bool { return !evidence.ValuesEqual(previous.Config[s], newCfg[s]) }) &&
			!slices.ContainsFunc([]string{"context_size", "threads", "threads_batch", "cache_policy"}, func(k string) bool { return !evidence.ValuesEqual(oldCond[k], newCond[k]) })
		switch {
		case !reusable:
			return "", preflightErr(reason)
		case !serialContinuation && len(previous.ServiceDrain) == 0:
			return "", preflightErr("service_reuse_drain_evidence_missing")
		}
		return "same_process", nil
	}
	_, oldPID, oldTicks := endpointProc(previous.Config)
	if err := checkProcessGone(processStart, oldPID, oldTicks, "previous_service_still_alive"); err != nil {
		return "", err
	}
	if evidence.IsLocalConfig(previous.Config) {
		svc := asMap(asMap(asMap(previous.Identity["local_engine"])["binding"])["service"])
		if svc == nil || svc["workers"] == nil {
			return "", preflightErr("previous_local_workers_unverified")
		}
		for _, w := range asMapSlice(svc["workers"]) {
			wpid, _ := strictInt64(w["pid"])
			wticks, _ := strictInt64(w["start_ticks"])
			if err := checkProcessGone(processStart, wpid, wticks, "previous_service_worker_still_alive"); err != nil {
				return "", err
			}
		}
	}
	return "replaced_process", nil
}

func validateRerunParent(parentRunDir string) (string, *analysis.TrialData, error) {
	resolvedRoot, err := evidence.ResolvePath(parentRunDir)
	if parentRunDir == "" || err != nil {
		return "", nil, preflightErr("rerun_requires_sealed_source")
	}
	reasons, err := evidence.VerifyManifest(resolvedRoot)
	switch {
	case err != nil:
		return "", nil, err
	case slices.ContainsFunc(reasons, func(r string) bool { return strings.Contains(r, "manifest_missing") }):
		return "", nil, preflightErr("rerun_requires_sealed_source")
	}
	parent, err := analysis.ReadTrial(resolvedRoot, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		return "", nil, err
	}
	cls, err := config.ClassifyVerifiedInputs(parent.Plan, parent.Config, parent.Bundle)
	switch {
	case err != nil:
		return "", nil, err
	case cls != "":
		return "", nil, preflightErr("context_speed_requires_new_plan_and_batch")
	case asString(parent.Run["execution_mode"]) != "single" || asString(parent.Run["kind"]) != "run":
		return "", nil, preflightErr("rerun_requires_single_run_source")
	}
	return resolvedRoot, parent, nil
}

func buildRerunParentObservation(resolvedRoot, parentRunDir string, parent *analysis.TrialData, newCfg M, ticksFn func(int) (int64, error)) (M, error) {
	if newCfg == nil || sameProcess(asMap(parent.Config["endpoint"]), asMap(newCfg["endpoint"])) {
		return nil, preflightErr("rerun_requires_new_service")
	}
	if _, err := validateServiceTransition(parent, newCfg, ticksFn, "rerun_requires_new_service", false); err != nil {
		return nil, err
	}
	manifestPath, err := evidence.LocalFile(resolvedRoot, "manifest.json")
	if err != nil {
		return nil, err
	}
	manifestSHA, _, err := evidence.SHA256File(manifestPath)
	if err != nil {
		return nil, err
	}
	return M{"run_id": parent.Run["run_id"], "path": parentRunDir, "manifest_sha256": manifestSHA, "events_sha256": parent.EventsSHA256}, nil
}

func recordServiceReuse(journal *evidence.TrialJournal, previous *analysis.TrialData, cfg M, lock *hostlock.Lock, serialContinuation bool) error {
	if previous == nil || journal == nil {
		return nil
	}
	reused := sameProcess(asMap(previous.Config["endpoint"]), asMap(cfg["endpoint"]))
	switch {
	case reused && !serialContinuation && lock != nil && lock.State().Dirty:
		return preflightErr("dirty_service_requires_bound_recovery")
	case reused && !serialContinuation && len(previous.ServiceDrain) == 0:
		return preflightErr("service_reuse_drain_evidence_missing")
	}
	warmup, _ := strictInt64(asMap(cfg["execution"])["warmup_count"])
	return journal.Observe("service_reuse", "prepare", "", M{
		"definition": "service-reuse.v1", "previous_run_id": previous.Run["run_id"],
		"transition": pick(reused, "same_process", "replaced_process"), "serial_continuation": serialContinuation,
		"cache_state": "unknown", "warmup_count": warmup, "fresh_probe_required": true,
		"previous_drain": pick[any](reused && len(previous.ServiceDrain) > 0, previous.ServiceDrain, nil),
	})
}

func isProcessAlive(processStart func(int) (int64, error), pid int, expectedTicks int64) (bool, error) {
	ticks, err := processStart(pid)
	if err != nil {
		if pe, ok := errors.AsType[*evidence.PreflightError](err); errors.Is(err, os.ErrNotExist) || (ok && pe.Code == "service_process_unavailable") {
			return false, nil
		}
		return false, err
	}
	return ticks == expectedTicks, nil
}

func statFile(targetPath string) (config.FileIdentity, error) {
	info, err := os.Stat(targetPath)
	switch {
	case targetPath == "" || err != nil:
		return config.FileIdentity{}, preflightErr("identity_file_unreadable")
	case !info.Mode().IsRegular():
		return config.FileIdentity{}, preflightErr("identity_not_regular_file")
	}
	resolved, err := evidence.ResolvePath(targetPath)
	dev, ino, ok := platforms.FileDeviceInode(resolved)
	if err != nil || !ok {
		return config.FileIdentity{}, preflightErr("identity_file_unreadable")
	}
	return config.FileIdentity{Path: resolved, Size: info.Size(), Device: dev, Inode: ino, MtimeNS: info.ModTime().UnixNano()}, nil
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

// Lab (NInfer / KVMem) asset & process preflight verification.

func inspectLabAsset(ctx context.Context, cfg M) (M, error) {
	model := asMap(cfg["model"])
	localPath := asString(model["local_path"])
	if asString(model["kind"]) == "gguf" {
		md, err := config.ReadGGUFMetadataContext(ctx, localPath, "split.count")
		if err != nil {
			return nil, pick(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded), err, preflightErr("lab_asset_invalid"))
		}
		if rawSplit, exists := md["split.count"]; exists {
			if v, ok := strictInt64(rawSplit); !ok || v != 1 {
				return nil, preflightErr("lab_split_model_unsupported")
			}
		}
		return M{"kind": "gguf", "source": "GGUF:metadata", "metadata": md}, nil
	}
	f, err := os.Open(localPath)
	if err != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	defer f.Close()
	header := make([]byte, 32)
	_, hErr := io.ReadFull(f, header)
	dirLen := binary.LittleEndian.Uint64(header[8:16])
	switch {
	case hErr != nil || !bytes.Equal(header[:8], labNInferMagic):
		return nil, preflightErr("lab_native_container_header_invalid")
	case dirLen == 0 || dirLen > labMaxDirectoryBytes:
		return nil, preflightErr("lab_native_directory_bounds")
	}
	dirRaw := make([]byte, dirLen)
	_, dErr := io.ReadFull(f, dirRaw)
	parsed, pErr := canonicaljson.ParseStrict(dirRaw)
	info, sErr := f.Stat()
	if dErr != nil || !utf8.Valid(dirRaw) || pErr != nil || sErr != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	dir, artifactID := asMap(parsed), hex.EncodeToString(header[16:32])
	components := asMap(dir["components"])
	files, fOK := dir["files"].([]any)
	_, hasText := components["text"]
	switch {
	case dir == nil || slices.ContainsFunc(labRequiredKeys, func(req string) bool { _, ok := dir[req]; return !ok }) || slices.ContainsFunc(slices.Collect(maps.Keys(dir)), func(k string) bool { return !labAllowedKeys[k] }):
		return nil, preflightErr("lab_native_directory_invalid")
	case components == nil || !hasText || slices.ContainsFunc(slices.Collect(maps.Values(components)), func(v any) bool { return asMap(asMap(v)["config"]) == nil }):
		return nil, preflightErr("lab_native_components_invalid")
	case !fOK || len(files) != 1:
		return nil, preflightErr("lab_split_model_unsupported")
	}
	entry := asMap(files[0])
	pathVal, hasPath := entry["path"]
	payloadBytes, payloadOK := strictInt64(entry["payload_bytes"])
	modelBytes, mOK := strictInt64(model["bytes"])
	objects, oOK := dir["objects"].([]any)
	switch {
	case entry == nil || len(entry) != 2 || !hasPath || pathVal != nil || !payloadOK || payloadBytes <= 0:
		return nil, preflightErr("lab_native_directory_invalid")
	case info.Size() != ((32+int64(dirLen)+4095)/4096*4096)+payloadBytes || !mOK || info.Size() != modelBytes:
		return nil, preflightErr("lab_native_directory_bounds")
	case !oOK || len(objects) == 0 || len(objects) > 100_000:
		return nil, preflightErr("lab_native_objects_invalid")
	}
	var prevEnd int64
	seen := make(map[string]bool, len(objects))
	for _, rawObj := range objects {
		obj := asMap(rawObj)
		offset, offOK := strictInt64(obj["offset"])
		count, cntOK := strictInt64(obj["bytes"])
		id, idOK := obj["id"].(string)
		if obj == nil || !offOK || !cntOK || count <= 0 || offset < prevEnd || offset > payloadBytes-count || !idOK || id == "" || seen[id] {
			return nil, preflightErr("lab_native_objects_invalid")
		}
		prevEnd, seen[id] = offset+count, true
	}
	if _, uOK := dir["uses"].([]any); asMap(dir["bindings"]) == nil || !uOK {
		return nil, preflightErr("lab_native_directory_invalid")
	}
	lf, lErr := os.Open(asString(model["component_ledger_path"]))
	if asString(model["component_ledger_path"]) == "" || lErr != nil {
		return nil, preflightErr("lab_asset_invalid")
	}
	defer lf.Close()
	lRaw, lErr := io.ReadAll(io.LimitReader(lf, labMaxDirectoryBytes+1))
	if lErr != nil || !utf8.Valid(lRaw) {
		return nil, preflightErr("lab_asset_invalid")
	}
	if len(lRaw) > labMaxDirectoryBytes {
		return nil, preflightErr("lab_component_ledger_invalid")
	}
	lParsed, e1 := canonicaljson.ParseStrict(lRaw)
	compBytes, e2 := canonicaljson.MarshalCompact(components)
	ledger := asMap(lParsed)
	switch {
	case e1 != nil || e2 != nil:
		return nil, preflightErr("lab_asset_invalid")
	case ledger == nil || !evidence.ValuesEqual(ledger, M{"artifact_id": artifactID, "model_sha256": asString(model["sha256"]), "components_sha256": evidence.SHA256Bytes(compBytes)}):
		return nil, preflightErr("lab_component_ledger_mismatch")
	}
	return M{"kind": "ninfer", "version": int64(3), "artifact_id": artifactID, "components": slices.Sorted(maps.Keys(components)), "component_ledger": ledger, "source": "NINFER:v3:single_file"}, nil
}

func bindLabFiles(ctx context.Context, cfg M) (modelID, engineID config.FileIdentity, identities []config.FileIdentity, libHashes M, err error) {
	entries := asMapSlice(asMap(cfg["engine"])["asset_manifest"])
	if len(entries) == 0 {
		return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
	}
	type boundFile struct {
		role string
		id   config.FileIdentity
	}
	bound, manifestLibs := make([]boundFile, 0, len(entries)), M{}
	for _, row := range entries {
		role, pathStr, sha := asString(row["role"]), asString(row["path"]), asString(row["sha256"])
		wantBytes, bytesOK := strictInt64(row["bytes"])
		if _, roleOK := labRoleOrder[role]; !roleOK || pathStr == "" || !store.IsValidHexSHA256(sha) || !bytesOK || wantBytes <= 0 {
			return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
		}
		fid, hErr := config.HashFileCached(ctx, pathStr, sha)
		switch {
		case hErr != nil:
			return modelID, engineID, nil, nil, hErr
		case fid.Size != wantBytes:
			return modelID, engineID, nil, nil, preflightErr("identity_file_changed")
		}
		bound = append(bound, boundFile{role, fid})
		switch {
		case role == "model" && modelID.Path == "":
			modelID = fid
		case role == "engine" && engineID.Path == "":
			engineID = fid
		case role == "model" || role == "engine":
			return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
		case role == "library":
			manifestLibs[filepath.Base(pathStr)] = sha
		}
	}
	if modelID.Path == "" || engineID.Path == "" {
		return modelID, engineID, nil, nil, preflightErr("lab_asset_invalid")
	}
	slices.SortStableFunc(bound, func(a, b boundFile) int { return cmp.Compare(labRoleOrder[a.role], labRoleOrder[b.role]) })
	if libHashes, err = parseLibraryManifest(cfg); err != nil {
		return modelID, engineID, nil, nil, err
	}
	if !evidence.ValuesEqual(libHashes, manifestLibs) {
		return modelID, engineID, nil, nil, preflightErr("lab_library_manifest_mismatch")
	}
	if _, err = inspectLabAsset(ctx, cfg); err != nil {
		return modelID, engineID, nil, nil, err
	}
	identities = make([]config.FileIdentity, len(bound))
	for i, b := range bound {
		if !b.id.Unchanged() {
			return modelID, engineID, nil, nil, preflightErr("identity_file_changed")
		}
		identities[i] = b.id
	}
	return modelID, engineID, identities, libHashes, nil
}

func verifyLabProcess(cfg M, modelID, engineID config.FileIdentity, origin, address string, port int, opts PreflightOptions) (M, error) {
	eng := asMap(cfg["engine"])
	workDir := asString(eng["working_directory"])
	vp, err := verifyLiveServiceProcess(cfg, modelID, engineID, address, port, opts, func(_ int, snap platforms.LiveProcessSnapshot, args []string) error {
		if args == nil {
			return pick(!snap.SameUser, preflightErr("lab_windows_account_mismatch"), error(nil))
		}
		if workDir != "" && snap.CWD != "" && !strings.EqualFold(strings.ReplaceAll(workDir, "/", "\\"), strings.ReplaceAll(snap.CWD, "/", "\\")) {
			li, lErr := os.Stat(workDir)
			ri, rErr := os.Stat(snap.CWD)
			if lErr != nil || rErr != nil || !os.SameFile(li, ri) {
				return preflightErr("lab_windows_hash_mismatch")
			}
		}
		workDir = cmp.Or(workDir, snap.CWD)
		var models []string
		if det, ok := engine.DetectionOf(asString(eng["adapter"])); ok && det.AllowsPositionalModel && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			models = append(models, args[0])
		}
		for i := 0; i < len(args); i++ {
			if (args[i] == "-m" || args[i] == "--model") && i+1 < len(args) {
				models, i = append(models, args[i+1]), i+1
			} else if v, ok := strings.CutPrefix(args[i], "--model="); ok {
				models = append(models, v)
			} else if v, ok := strings.CutPrefix(args[i], "-m="); ok {
				models = append(models, v)
			}
		}
		if len(models) != 1 {
			return preflightErr("service_model_mapping_unverified")
		}
		candID, err := statFile(pick(!filepath.IsAbs(models[0]) && workDir != "", evidence.JoinRaw(workDir, models[0]), models[0]))
		switch {
		case err != nil:
			return preflightErr("lab_windows_identity_incomplete")
		case candID.Device != modelID.Device || candID.Inode != modelID.Inode || !modelID.Unchanged():
			return preflightErr("service_model_argument_mismatch")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := M{
		"pid": vp.pid64, "start_ticks": vp.expectedTicks, "creation_filetime": vp.expectedTicks,
		"origin": origin, "executable_path": engineID.Path, "executable_sha256": engineID.SHA256,
		"binary": "verified", "model_mapping": "not_observed", "model_binding": "verified_startup_native_file_identity",
		"endpoint": "verified", "startup_args": vp.sanitized, "engine_environment": "verified_cuda_device_cache_overrides",
		"argv_sha256": engines.CanonicalArgvSHA256(append([]string{engineID.Path}, toStringSlice(eng["startup_args"])...)),
		"cwd_sha256":  engines.CanonicalPathSHA256(workDir),
	}
	attachPlatformProcessFields(out, "Windows", address, port, vp.pid, vp.rawListenerID)
	return out, nil
}

// Runtime safety guard and environment admission.

type SafetySensorSource interface {
	Metadata() M
	Collect(phase string, key any) []M
	Close()
}

type filteredTempSensors struct {
	meta    func() M
	collect func(any, any) []M
	closeFn func()
}

func (s *filteredTempSensors) Metadata() M {
	meta := s.meta()
	if meta == nil {
		return M{"sources": []M{}}
	}
	cp, out := compactCopyMap(meta), []M{}
	for _, src := range asMapSlice(cp["sources"]) {
		if asString(src["metric_name"]) == "temperature" {
			out = append(out, src)
		}
	}
	cp["sources"] = out
	return cp
}
func (s *filteredTempSensors) Collect(phase string, key any) []M {
	out := []M{}
	for _, r := range s.collect(phase, key) {
		if m, ok := r["metric_name"]; !ok || asString(m) == "temperature" {
			out = append(out, r)
		}
	}
	return out
}
func (s *filteredTempSensors) Close() {
	if s.closeFn != nil {
		s.closeFn()
	}
}

type SafetyOptions struct {
	Policy, Budget, EnvironmentAdmission, StartEnvironment, EnvConstants M
	DiskPath, SysRoot, ProcRoot                                          string
	Sensors                                                              SafetySensorSource
	EnvironmentFn                                                        func(ctx context.Context) (M, error)
	EnvironmentWithConst                                                 func(ctx context.Context, constants M) (M, error)
	DiskFreeFn                                                           func(path string) (int64, error)
	MemAvailableFn                                                       func(ctx context.Context) (int64, error)
	ExternalCPUFn                                                        func() (float64, bool, error)
	GuardFn                                                              func(ctx context.Context, periodic bool) error
	ClockNS                                                              func() int64
	NowUTC                                                               func() time.Time
}
type SafetyGuard struct {
	intervalS                                                                      float64
	checkEnv, ownsSensors, skipBoundarySMC, extInitialized, monRunning, hasPrevPer bool
	maxExtCPU                                                                      *float64
	intelPstateNoTurbo                                                             *int
	minDiskBytes, minAvailMemBytes, intervalNS, sequence, prevPeriodicNS           int64
	envAdmission, rawPolicy, cfg, last                                             M
	journal                                                                        *evidence.TrialJournal
	diskPath, sysRoot                                                              string
	sensors                                                                        SafetySensorSource
	envFn                                                                          func(ctx context.Context) (M, error)
	diskFreeFn                                                                     func(path string) (int64, error)
	memAvailFn                                                                     func(ctx context.Context) (int64, error)
	extCPUFn                                                                       func() (float64, bool, error)
	guardFn                                                                        func(ctx context.Context, periodic bool) error
	clockNS                                                                        func() int64
	nowUTC                                                                         func() time.Time
	collectMu, stateMu                                                             sync.Mutex
	monCancel                                                                      context.CancelFunc
	monStopCh, monDoneCh                                                           chan struct{}
}

func NewSafetyGuard(cfg M, journal *evidence.TrialJournal, opts SafetyOptions) *SafetyGuard {
	raw, budget := firstMap(opts.Policy, asMap(cfg["safety"])), firstMap(opts.Budget, asMap(cfg["output"]))
	g := &SafetyGuard{
		intervalS: 5.0, envAdmission: opts.EnvironmentAdmission, cfg: cfg, journal: journal,
		sysRoot: cmp.Or(opts.SysRoot, "/sys"), diskPath: opts.DiskPath, sensors: opts.Sensors,
		diskFreeFn: pick(opts.DiskFreeFn != nil, opts.DiskFreeFn, platforms.DiskFreeBytes),
		memAvailFn: pick(opts.MemAvailableFn != nil, opts.MemAvailableFn, defaultMemAvailableBytes),
		extCPUFn:   opts.ExternalCPUFn, guardFn: opts.GuardFn,
		clockNS: pick(opts.ClockNS != nil, opts.ClockNS, evidence.MonotonicNS),
		nowUTC:  pick(opts.NowUTC != nil, opts.NowUTC, func() time.Time { return time.Now().UTC() }),
	}
	if raw != nil {
		g.rawPolicy, g.checkEnv = compactCopyMap(raw), asBool(raw["check_environment"])
		if f, ok := asFloat64(raw["interval_seconds"]); ok && f > 0 {
			g.intervalS = f
		}
		if f, ok := asFloat64(raw["max_external_cpu_percent"]); ok {
			g.maxExtCPU = &f
		}
		if v, ok := strictInt64(raw["intel_pstate_no_turbo"]); ok {
			iv := int(v)
			g.intelPstateNoTurbo = &iv
		}
	}
	posInt64 := func(k string) int64 { v, _ := strictInt64(budget[k]); return max(v, 0) }
	g.minDiskBytes, g.minAvailMemBytes = posInt64("min_disk_bytes"), posInt64("min_available_memory_bytes")
	if g.diskPath == "" && journal != nil {
		g.diskPath = journal.Dir()
	}
	g.diskPath = cmp.Or(g.diskPath, asString(asMap(cfg["output"])["root"]))
	if g.sensors == nil {
		g.sensors, g.skipBoundarySMC = newDefaultTempSensors(g.sysRoot)
		g.ownsSensors = true
	}
	if g.envFn = opts.EnvironmentFn; g.envFn == nil {
		baseEnv := pick(opts.EnvironmentWithConst != nil, opts.EnvironmentWithConst, platforms.EnvironmentSnapshot)
		var cMu sync.Mutex
		var consts M
		if opts.EnvConstants != nil {
			consts = compactCopyMap(opts.EnvConstants)
		} else if opts.StartEnvironment != nil {
			consts = platforms.CaptureEnvConstants(opts.StartEnvironment)
		}
		g.envFn = func(ctx context.Context) (M, error) {
			cMu.Lock()
			c := consts
			cMu.Unlock()
			snap, err := baseEnv(ctx, c)
			if err == nil && c == nil && len(snap) > 0 {
				captured := platforms.CaptureEnvConstants(snap)
				cMu.Lock()
				consts = firstMap(consts, captured)
				cMu.Unlock()
			}
			return snap, err
		}
	}
	if g.extCPUFn == nil && g.maxExtCPU != nil {
		_, pid, ticks := endpointProc(cfg)
		g.extCPUFn = platforms.NewExternalCPUSampler(platforms.ExternalCPUSamplerOptions{ServerPID: int(pid), ProcessStartTicks: ticks, ProcRoot: opts.ProcRoot, ClockNS: g.clockNS}).SamplePercent
	}
	g.intervalNS = int64(math.Round(g.intervalS * 1e9))
	return g
}

func (g *SafetyGuard) Metadata() M {
	pol := compactCopyMap(g.rawPolicy)
	if g.rawPolicy == nil {
		pol = M{"interval_seconds": g.intervalS, "check_environment": g.checkEnv, "max_external_cpu_percent": nil}
		if g.maxExtCPU != nil {
			pol["max_external_cpu_percent"] = *g.maxExtCPU
		}
		if g.intelPstateNoTurbo != nil {
			pol["intel_pstate_no_turbo"] = int64(*g.intelPstateNoTurbo)
		}
	}
	return M{"policy": pol, "sensors": g.sensors.Metadata(), "scope": "temperature_environment_and_host_busy_cpu_minus_service_cpu"}
}
func (g *SafetyGuard) Last() M {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return pick(g.last != nil, compactCopyMap(g.last), M(nil))
}
func (g *SafetyGuard) Close() {
	if g != nil {
		g.Stop()
		if g.ownsSensors && g.sensors != nil {
			g.sensors.Close()
		}
	}
}

func (g *SafetyGuard) StartMonitor(ctx context.Context, onTrip func(error)) {
	if g == nil {
		return
	}
	g.Stop()
	runCtx, cancel := context.WithCancel(pick(ctx != nil, ctx, context.Background()))
	stopCh, doneCh, interval := make(chan struct{}), make(chan struct{}), durationFromSeconds(g.intervalS)
	g.stateMu.Lock()
	g.monCancel, g.monStopCh, g.monDoneCh, g.monRunning = cancel, stopCh, doneCh, true
	g.stateMu.Unlock()
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-runCtx.Done():
				return
			case <-timer.C:
			}
			if err := g.Check(runCtx, "periodic"); err != nil {
				g.stateMu.Lock()
				stopping := !g.monRunning || runCtx.Err() != nil
				g.stateMu.Unlock()
				if !(stopping && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))) && onTrip != nil {
					onTrip(wrapPreflight(err, "runtime_safety_check_failed"))
				}
				return
			}
			timer.Reset(interval)
		}
	}()
}

func (g *SafetyGuard) Stop() {
	if g == nil {
		return
	}
	g.stateMu.Lock()
	if !g.monRunning {
		g.stateMu.Unlock()
		return
	}
	close(g.monStopCh)
	cancel, doneCh := g.monCancel, g.monDoneCh
	g.monRunning, g.monCancel, g.monStopCh, g.monDoneCh = false, nil, nil, nil
	g.stateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (g *SafetyGuard) Check(ctx context.Context, stage string) error {
	ctx = pick(ctx != nil, ctx, context.Background())
	if err := ctx.Err(); err != nil {
		return err
	}
	periodic, includeThermal := stage == "periodic", stage == "thermal" || stage == "end" || stage == "boundary_thermal"
	started, utc := g.clockNS(), g.nowUTC().UTC().Format("2006-01-02T15:04:05.000000Z")
	var gapVal any
	if periodic {
		g.stateMu.Lock()
		if g.hasPrevPer {
			gapVal = started - g.prevPeriodicNS
		}
		g.prevPeriodicNS, g.hasPrevPer = started, true
		g.stateMu.Unlock()
	}
	var obs M
	checkErr := g.runCheck(ctx, periodic, includeThermal, &obs)
	if (errors.Is(checkErr, context.Canceled) || errors.Is(checkErr, context.DeadlineExceeded)) && ctx.Err() != nil {
		return checkErr
	}
	g.stateMu.Lock()
	g.last = obs
	var seq int64
	if g.journal != nil {
		g.sequence++
		seq = g.sequence
	}
	g.stateMu.Unlock()
	if g.journal == nil {
		return checkErr
	}
	var errMap any
	if checkErr != nil {
		if pe, ok := errors.AsType[*evidence.PreflightError](checkErr); ok {
			errMap = M{"type": "PreflightError", "reason": pe.Code}
		} else {
			errMap = M{"type": "RuntimeError", "reason": nil}
		}
	}
	appendErr := g.journal.AppendSafetyCheck(M{
		"definition": "safety_check_trace.v1", "run_id": g.journal.RunID(), "clock_id": g.journal.ClockID(),
		"sequence": seq, "utc": utc, "check_started_ns": started, "check_finished_ns": g.clockNS(),
		"trigger": pick(periodic, "periodic", "boundary"), "configured_interval_ns": g.intervalNS, "periodic_start_gap_ns": gapVal,
		"outcome": pick(checkErr != nil, "error", "passed"), "error": errMap, "observation": pick[any](obs != nil, obs, nil),
	})
	return cmp.Or(checkErr, appendErr)
}

func checkDiskMemBudget(ctx context.Context, path string, minDisk, minMem int64, diskFn func(string) (int64, error), memFn func(context.Context) (int64, error)) error {
	if minDisk > 0 && path != "" {
		if free, err := diskFn(platforms.ExistingAncestor(path)); err != nil {
			return err
		} else if free < minDisk {
			return preflightErr("disk_safety_budget_reached")
		}
	}
	if minMem > 0 {
		if avail, err := memFn(ctx); err != nil {
			return wrapPreflight(err, "system_memory_unavailable")
		} else if avail < minMem {
			return preflightErr("memory_safety_budget_reached")
		}
	}
	return nil
}

func (g *SafetyGuard) runCheck(ctx context.Context, periodic, includeThermal bool, obsOut *M) error {
	if err := checkDiskMemBudget(ctx, g.diskPath, g.minDiskBytes, g.minAvailMemBytes, g.diskFreeFn, g.memAvailFn); err != nil {
		return err
	}
	if g.guardFn != nil {
		if err := g.guardFn(ctx, periodic); err != nil {
			return err
		}
	}
	g.collectMu.Lock()
	rows, env := []M{}, M{}
	if !g.skipBoundarySMC || periodic || includeThermal {
		if r := g.sensors.Collect("safety", nil); r != nil {
			rows = r
		}
	}
	if g.checkEnv {
		var err error
		if env, err = g.envFn(ctx); err != nil {
			g.collectMu.Unlock()
			return err
		}
		env = firstMap(env, M{})
	}
	hasExt, extPct, extErr, pstateObs := false, 0.0, error(nil), (*int)(nil)
	if g.extCPUFn != nil && (periodic || !g.extInitialized) {
		g.extInitialized = true
		extPct, hasExt, extErr = g.extCPUFn()
	}
	if g.intelPstateNoTurbo != nil {
		if f, err := os.Open(evidence.JoinRaw(g.sysRoot, pstateNoTurboRelPath)); err == nil {
			buf := make([]byte, 16)
			n, _ := io.ReadFull(f, buf)
			_ = f.Close()
			if raw := strings.TrimSpace(string(buf[:n])); raw == "0" || raw == "1" {
				v, _ := strconv.Atoi(raw)
				pstateObs = &v
			}
		}
	}
	g.collectMu.Unlock()
	obs := M{"temperature_samples": rows, "environment": env, "external_cpu_percent": pick[any](hasExt, extPct, nil)}
	*obsOut = obs
	if extErr != nil {
		return wrapPreflight(extErr, "external_cpu_source_unavailable")
	}
	if g.intelPstateNoTurbo != nil {
		var val any
		if pstateObs != nil {
			val = int64(*pstateObs)
		}
		obs["intel_pstate_no_turbo"] = M{"source": pstateNoTurboRelPath, "value": val}
	}
	switch {
	case g.intelPstateNoTurbo != nil && pstateObs == nil:
		return preflightErr("intel_pstate_safety_source_unavailable")
	case g.intelPstateNoTurbo != nil && *pstateObs != *g.intelPstateNoTurbo:
		return preflightErr("intel_pstate_safety_condition_changed")
	case hasExt && g.maxExtCPU != nil && extPct > *g.maxExtCPU:
		return preflightErr("external_cpu_safety_threshold_reached")
	case g.checkEnv && len(EnvironmentAdmission(asMap(g.cfg["conditions"]), env, false, g.envAdmission)["blockers"].([]string)) > 0:
		return preflightErr("environment_safety_condition_changed")
	}
	return nil
}

func EnvironmentAdmission(conditions, environment M, diagnostic bool, policy M) M {
	plat, allowUnk, legacy, diffs := asString(environment["platform"]), asBool(conditions["allow_unknown_environment"]), []string{}, []string{}
	for _, f := range []string{"ac_online", "profile", "governor", "epp"} {
		ev := environment[f]
		if analysis.RequiresEnvMatch(conditions, f) && !(allowUnk && ev == nil && (plat == "Windows" || (plat == "Darwin" && f != "ac_online"))) && (ev == nil || !evidence.ValuesEqual(ev, conditions[f])) {
			legacy = append(legacy, f)
		}
		if condVal, exists := conditions[f]; exists && (ev == nil || !evidence.ValuesEqual(ev, condVal)) {
			diffs = append(diffs, f)
		}
	}
	if condPP, exists := conditions["macos_power_policy"]; exists {
		obs := environment["macos_power_policy"]
		if plat != "Darwin" || !analysis.ValidPowerPolicy(obs) || !evidence.ValuesEqual(obs, condPP) {
			legacy = append(legacy, "macos_power_policy")
		}
		if obs == nil || !evidence.ValuesEqual(obs, condPP) {
			diffs = append(diffs, "macos_power_policy")
		}
	}
	source := pick(policy != nil, "plan", "config")
	policy = firstMap(policy, asMap(conditions["environment_admission"]))
	required, blockers, policySource := slices.Clone(legacy), slices.Clone(legacy), "legacy"
	if policy != nil {
		policySource, required, blockers = source, toStringSlice(policy["required_fields"]), []string{}
		for _, f := range required {
			if environment[f] == nil || !evidence.ValuesEqual(environment[f], conditions[f]) {
				blockers = append(blockers, f)
			}
		}
	}
	return M{
		"definition": "environment-admission.v2", "diagnostic": diagnostic, "policy_source": policySource,
		"policy": pick[any](policy != nil, policy, nil), "differences": diffs,
		"required_fields": required, "blockers": pick(diagnostic, []string{}, blockers),
	}
}
