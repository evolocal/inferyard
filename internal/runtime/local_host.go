package runtime

import (
	"cmp"
	"errors"
	"os"
	"slices"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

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
	switch {
	case policy == nil || required == nil || !polOK || !reqOK || polInt > reqInt || (asBool(required["check_environment"]) && !asBool(policy["check_environment"])):
		return nil, preflightErr("local_engine_safety_policy_required")
	case slices.ContainsFunc(asMapSlice(exp["workloads"]), func(w M) bool {
		return asString(asMap(w["protocol"])["kind"]) != "fixed" || w["input_target_tokens"] != nil || w["cache_protocol"] != nil || asString(w["output_mode"]) == config.FixedOutputMode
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
	if asString(parent.Run["execution_mode"]) != "single" || asString(parent.Run["kind"]) != "run" {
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
