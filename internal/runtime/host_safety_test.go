package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func TestBatchStateSelectionBindServiceAndResumeSource(t *testing.T) {
	planDir, outRoot, nonEmpty := writeTestPlan(t, nil, 1, true, false), filepath.Join(t.TempDir(), "batch-out"), t.TempDir()
	_ = os.WriteFile(filepath.Join(nonEmpty, "junk.txt"), []byte("x"), 0o644)
	state, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planDir, OutputRoot: outRoot})
	mustNoErr(t, err)
	r, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planDir, OutputRoot: outRoot})
	assertT(t, err == nil && r.PlanSHA256 == state.PlanSHA256, "reopen: %v", err)
	for _, tc := range []struct {
		opts BatchOpenOptions
		code string
	}{
		{BatchOpenOptions{OutputRoot: filepath.Join(t.TempDir(), "x")}, "batch_source_plan_required"},
		{BatchOpenOptions{PlanDir: planDir, OutputRoot: nonEmpty}, "new_batch_requires_empty_output_directory"},
		{BatchOpenOptions{PlanDir: planDir, OutputRoot: outRoot, Diagnostic: true}, "batch_identity_or_tool_changed"},
		{BatchOpenOptions{PlanDir: writeTestPlan(t, nil, 2, false, false), OutputRoot: outRoot}, "batch_plan_mismatch"},
	} {
		_, e := OpenOrCreateBatchStateWithOptions(tc.opts)
		assertT(t, evidence.IsEvidenceCode(e, tc.code), "want %s got %v", tc.code, e)
	}
	ts, pid := asMapSlice(state.Plan["trials"]), 4321
	sealBatchRunFixture(t, state, ts[0], "run-wla-1", 125.5, true)
	hist, err := LoadPlanHistory(state)
	rem, rErr := remainingBudget(state.Plan, hist)
	assertT(t, err == nil && rErr == nil && rem == 50000-125.5, "budget: %v %v/%v", rem, err, rErr)
	abba := M{"trials": []any{M{"trial_id": "a0", "workload_id": "A"}, M{"trial_id": "b0", "workload_id": "B"}, M{"trial_id": "b1", "workload_id": "B"}, M{"trial_id": "a1", "workload_id": "A"}}}
	at := asMapSlice(abba["trials"])
	assertT(t, len(selectWorkloadTrials(abba, at[0], "A", false, false)) == 1 && len(selectWorkloadTrials(abba, at[1], "B", false, false)) == 2 && len(selectWorkloadTrials(abba, at[1], "B", true, false)) == 1 && len(selectWorkloadTrials(abba, at[1], "B", false, true)) == 1, "ABBA mismatch")
	assertSel := func(plan M, h PlanHistory, ho HandoffOptions, wantState string, wantCode int) NextTrialDecision {
		t.Helper()
		d, e := NextTrialSelection(plan, h, ho)
		assertT(t, e == nil && d.State == wantState && (wantCode < 0 || d.ExitCode == wantCode), "NextTrialSelection want (%s,%d) got (%+v, err=%v)", wantState, wantCode, d, e)
		return d
	}
	assertSel(state.Plan, hist, HandoffOptions{Workloads: state.Workloads}, "awaiting_handoff", 3)
	assertT(t, assertSel(state.Plan, hist, HandoffOptions{WorkloadID: "wl-b", EndpointURL: "http://127.0.0.1:8080", ServerPID: &pid, HandoffNote: "switched", Workloads: state.Workloads}, "ready", -1).WorkloadID == "wl-b", "handoff wl")
	intDir := sealBatchRunFixture(t, state, ts[1], "run-wlb-part", 10, false)
	hist, _ = LoadPlanHistory(state)
	capPlan := compactCopyMap(state.Plan)
	asMap(capPlan["experiment"])["capacity_stop"] = "first_failed_request"
	assertSel(state.Plan, hist, HandoffOptions{Workloads: state.Workloads}, "resume_required", 3)
	assertSel(state.Plan, hist, HandoffOptions{Resume: true, FromRun: intDir, Workloads: state.Workloads}, "ready", -1)
	assertSel(state.Plan, PlanHistory{ComparisonStop: M{"reason": "stop"}}, HandoffOptions{}, "comparison_history_stopped", -1)
	assertSel(capPlan, hist, HandoffOptions{}, "capacity_scan_stopped", -1)
	assertSel(state.Plan, PlanHistory{Runs: []*analysis.BatchRun{{Path: intDir, Trial: &analysis.TrialData{Run: M{"trial_id": ts[0]["trial_id"], "run_id": "dur-1"}, Summary: M{"stop_reason": "duration_window_interrupted", "duration": M{"window_completed": false}}}}}}, HandoffOptions{}, "duration_requires_new_window", -1)

	stFresh, _ := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: writeTestPlan(t, nil, 2, false, true), OutputRoot: filepath.Join(t.TempDir(), "b-fresh")})
	tf := asMapSlice(stFresh.Plan["trials"])
	sealBatchRunFixture(t, stFresh, tf[0], "run-f1", 20, true)
	hFresh, _ := LoadPlanHistory(stFresh)
	assertT(t, assertSel(stFresh.Plan, hFresh, HandoffOptions{Workloads: stFresh.Workloads}, "awaiting_handoff", 3).FreshProcess, "fresh handoff")
	bound, b, err := bindService(context.Background(), stFresh.Workloads["wl-a"], serviceBindOptions{endpointURL: "http://127.0.0.1:9099", serverPID: &pid, processStartTicks: func(int) (int64, error) { return 77777, nil }})
	assertT(t, err == nil && b["source"] == "operator_binding" && asMap(bound.Config["endpoint"])["process_start_ticks"] == int64(77777), "bindService: %#v %v", b, err)
	_, _, err = bindService(context.Background(), stFresh.Workloads["wl-a"], serviceBindOptions{endpointURL: "http://127.0.0.1:9099"})
	assertT(t, err != nil, "expected pid required")
	sealBatchRunFixture(t, stFresh, tf[1], "run-last-int", -1, false, true)
	hInt, _ := LoadPlanHistory(stFresh)
	lastRun := hInt.Runs[len(hInt.Runs)-1]
	assertSel(stFresh.Plan, hInt, HandoffOptions{Workloads: stFresh.Workloads}, "interrupted", 3)
	assertT(t, lastRun.Trial.Requests[len(lastRun.Trial.Requests)-1]["execution_state"] == "invalid", "expected last request invalid")
	onePlan, tid := compactCopyMap(stFresh.Plan), asString(tf[0]["trial_id"])
	onePlan["trials"] = []any{tf[0]}
	for _, tc := range []struct {
		sr, want string
		code     int
		rows     []M
	}{
		{"plan_finished", "interrupted", 3, []M{{"execution_state": "completed"}, {"execution_state": "invalid"}}},
		{"user_cancelled", "interrupted", 3, []M{{"execution_state": "completed"}, {"execution_state": "cancelled"}}},
		{"user_cancelled", "resume_required", 3, []M{{"execution_state": "invalid"}, {"execution_state": "not_executed"}}},
		{"plan_finished", "finished", 0, []M{{"execution_state": "completed"}, {"execution_state": "failed"}}},
		{"user_cancelled", "interrupted", 3, []M{{"execution_state": "completed"}}},
	} {
		assertSel(onePlan, PlanHistory{Runs: []*analysis.BatchRun{{Path: lastRun.Path, Trial: &analysis.TrialData{Run: M{"trial_id": tid, "run_id": "syn"}, Summary: M{"stop_reason": tc.sr}, Requests: tc.rows}}}}, HandoffOptions{Workloads: stFresh.Workloads}, tc.want, tc.code)
	}

	base := t.TempDir()
	realUser := filepath.Join(base, "real", "runneradmin")
	batchRoot, runDir, aliasUser, shortRun, outside := filepath.Join(realUser, "batch-alias"), filepath.Join(realUser, "batch-alias", "runs", "run-01"), filepath.Join(base, "links", "alias"), filepath.Join(base, "short", "SHORT~1", "batch-alias", "runs", "run-01"), filepath.Join(base, "other", "runs", "run-01")
	for _, p := range []string{runDir, filepath.Dir(aliasUser), shortRun, outside} {
		_ = os.MkdirAll(p, 0o755)
	}
	cRoot, _ := filepath.EvalSymlinks(batchRoot)
	cRun, _ := filepath.EvalSymlinks(runDir)
	cReal, _ := filepath.EvalSymlinks(realUser)
	if err := os.Symlink(realUser, aliasUser); err != nil && stdruntime.GOOS == "windows" {
		_ = exec.Command("cmd", "/c", "mklink", "/J", aliasUser, realUser).Run()
	}
	wantRun := &analysis.BatchRun{Path: filepath.Clean(cRun), Trial: &analysis.TrialData{Run: M{"run_id": "run-01", "trial_id": "t1"}}}
	rHist := PlanHistory{Root: filepath.Clean(cRoot), Runs: []*analysis.BatchRun{wantRun}}
	got, err := resolveResumeSource(rHist, filepath.Join(aliasUser, "batch-alias", "runs", "run-01"))
	assertT(t, err == nil && got == wantRun, "alias: %+v %v", got, err)
	resShort, _ := evidence.ResolvePath(shortRun)
	resShortUser := filepath.Dir(filepath.Dir(filepath.Dir(resShort)))
	got, err = resolveResumeSourceWithEval(rHist, shortRun, func(p string) (string, error) {
		if p == resShortUser || strings.HasPrefix(p, resShortUser+string(os.PathSeparator)) {
			return filepath.Clean(cReal) + p[len(resShortUser):], nil
		}
		return filepath.EvalSymlinks(p)
	})
	assertT(t, err == nil && got == wantRun, "8.3 eval: %+v %v", got, err)
	for _, bad := range []string{"", filepath.Join(cRoot, "runs", "missing"), filepath.Join(cRun, "nested"), outside} {
		_, e := resolveResumeSource(rHist, bad)
		assertT(t, evidence.IsEvidenceCode(e, "resume_source_not_in_batch"), "bad=%q err=%v", bad, e)
	}
}

func TestStaticPreflightNonLocalParallelLabMetalAndLocalBinding(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	modelPath, _ := writeTempRegularFile(t, dir, "model.gguf", "gguf-fixture")
	binPath, binSHA := writeTempRegularFile(t, dir, "bin/llama-server", "#!/bin/sh\necho hi\n")
	_, libSHA := writeTempRegularFile(t, dir, "bin/libggml.so", "lib-bytes")
	tmplPath, tmplSHA := writeTempRegularFile(t, dir, "template.jinja", "{{ prompt }}")
	manPath := filepath.Join(dir, "engine-sha256.json")
	writeJSONFile(t, manPath, M{"llama-server": binSHA, "libggml.so": libSHA})
	cfg := M{"schema_version": int64(3), "endpoint": M{"url": "http://127.0.0.1:8080", "server_pid": int64(4242), "process_start_ticks": int64(123456)}, "model": M{"local_path": modelPath, "template_path": tmplPath, "template_sha256": tmplSHA}, "engine": M{"adapter": llamaCppSlotsDebugAdapter, "backend": "cpu", "binary_path": binPath, "binary_sha256": binSHA, "runtime_library_manifest": manPath, "slots_debug": true, "startup_args": []any{"-m", modelPath, "--host", "127.0.0.1", "--port", "8080"}}, "conditions": M{"ac_online": true, "governor": "powersave", "profile": "balanced", "epp": "balance_performance"}, "output": M{"root": filepath.Join(dir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)}}
	opts := PreflightOptions{
		PlatformSystem: "Linux", ProcessStartTicks: func(int) (int64, error) { return 123456, nil },
		InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{PID: 4242, StartTicks: 123456, Executable: binPath, CWD: dir, SameUser: true, Argv: []string{binPath, "-m", modelPath, "--api-key", "secret123", "--host", "127.0.0.1", "--port", "8080"}}, nil
		},
		VerifyListener:    tcpListenerStub,
		ReadProcessEnvVar: func(_ int, k string) (string, bool, error) { return "1", k == "LLAMA_SERVER_SLOTS_DEBUG", nil },
		EnvironmentFn:     func(ctx context.Context, _ M) (M, error) { return mockEnvSnapshot(ctx) },
		DiskFreeFn:        func(string) (int64, error) { return 4 << 20, nil },
	}
	res, err := StaticPreflight(ctx, cfg, opts)
	assertT(t, err == nil && res.Process["slots_debug_environment_verified"] == true && len(res.RuntimeLibraryHashes) == 2, "happy preflight: %v %#v", err, res.Identity)
	recPath := filepath.Join(dir, "runtime-receipt.json")
	writeJSONFile(t, recPath, M{"engine_binary": "bin/llama-server", "runtime_library_manifest": "bin/engine-sha256.json", "libraries": res.RuntimeLibraryHashes})
	cfgWin, optsWin := compactCopyMap(cfg), opts
	asMap(cfgWin["engine"])["runtime_library_manifest"], optsWin.PlatformSystem = recPath, "Windows"
	_, err = StaticPreflight(ctx, cfgWin, optsWin)
	mustNoErr(t, err)
	for _, mut := range []struct {
		code string
		fn   func(*PreflightOptions)
	}{
		{"service_slots_debug_environment_mismatch", func(o *PreflightOptions) {
			o.ReadProcessEnvVar = func(int, string) (string, bool, error) { return "0", true, nil }
		}},
		{"service_process_identity_changed", func(o *PreflightOptions) { o.ProcessStartTicks = func(int) (int64, error) { return 999, nil } }},
		{"service_startup_arguments_mismatch", func(o *PreflightOptions) {
			o.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
				s, _ := opts.InspectLiveProcess(4242)
				s.Argv = append(s.Argv, "--extra")
				return s, nil
			}
		}},
		{"endpoint_pid_mismatch", func(o *PreflightOptions) {
			o.VerifyListener = func(string, int, int, bool) (int, string, error) {
				return 0, "", preflightErr("local_engine_listener_mismatch")
			}
		}},
		{"insufficient_output_disk", func(o *PreflightOptions) { o.DiskFreeFn = func(string) (int64, error) { return 512, nil } }},
		{"frozen_environment_mismatch", func(o *PreflightOptions) {
			o.EnvironmentFn = func(context.Context, M) (M, error) {
				return M{"platform": "Linux", "ac_online": false, "governor": "powersave", "profile": "balanced", "epp": "balance_performance", "mem_available_bytes": int64(4 << 20)}, nil
			}
		}},
	} {
		o := opts
		mut.fn(&o)
		_, e := StaticPreflight(ctx, cfg, o)
		assertPreflightCode(t, e, mut.code)
	}
	var arrived atomic.Int32
	allArrived := make(chan struct{})
	bar := func() error {
		if arrived.Add(1) == 4 {
			close(allArrived)
		}
		select {
		case <-allArrived:
			return nil
		case <-time.After(3 * time.Second):
			return errors.New("parallel barrier timeout")
		}
	}
	cfgPar, oPar := compactCopyMap(cfg), opts
	asMap(cfgPar["engine"])["backend"] = "cuda"
	oPar.InspectLiveProcess = func(p int) (platforms.LiveProcessSnapshot, error) {
		s, e := opts.InspectLiveProcess(p)
		return s, cmp.Or(bar(), e)
	}
	oPar.EnvironmentFn = func(c context.Context, m M) (M, error) { v, e := opts.EnvironmentFn(c, m); return v, cmp.Or(bar(), e) }
	oPar.DiskFreeFn = func(p string) (int64, error) { v, e := opts.DiskFreeFn(p); return v, cmp.Or(bar(), e) }
	oPar.BackendGPUFn = func(context.Context, string, string) (M, error) { return M{"gpu_probe": "ok"}, bar() }
	rPar, err := StaticPreflight(ctx, cfgPar, oPar)
	assertT(t, err == nil && rPar.Environment["gpu_probe"] == "ok", "parallel preflight: %v", err)
	oPrec := oPar
	oPrec.InspectLiveProcess = func(int) (platforms.LiveProcessSnapshot, error) {
		return platforms.LiveProcessSnapshot{}, preflightErr("proc_first")
	}
	oPrec.EnvironmentFn = func(context.Context, M) (M, error) { return nil, preflightErr("env_second") }
	oPrec.BackendGPUFn = func(context.Context, string, string) (M, error) { return nil, preflightErr("gpu_third") }
	oPrec.DiskFreeFn = func(string) (int64, error) { return 0, preflightErr("disk_fourth") }
	_, err = StaticPreflight(ctx, cfgPar, oPrec)
	assertPreflightCode(t, err, "proc_first")

	ldir, artID, comps, payload := t.TempDir(), bytes.Repeat([]byte{0xab}, 16), M{"text": M{"config": M{"max_context": int64(4096)}}}, bytes.Repeat([]byte("N"), 4096)
	dRaw, _ := canonicaljson.MarshalCompact(M{"components": comps, "objects": []any{M{"id": "w0", "offset": int64(0), "bytes": int64(len(payload))}}, "bindings": M{"text": "w0"}, "uses": []any{"w0"}, "files": []any{M{"path": nil, "payload_bytes": int64(len(payload))}}})
	buf := bytes.NewBufferString("NINFER\x00\x03")
	_ = binary.Write(buf, binary.LittleEndian, uint64(len(dRaw)))
	buf.Write(slices.Concat(artID, dRaw, make([]byte, ((32+len(dRaw)+4095)/4096)*4096-(32+len(dRaw))), payload))
	mPath := filepath.Join(ldir, "m.ninfer")
	_ = os.WriteFile(mPath, buf.Bytes(), 0o600)
	sum := sha256.Sum256(buf.Bytes())
	mSHA, mBytes := hex.EncodeToString(sum[:]), int64(buf.Len())
	cRaw, _ := canonicaljson.MarshalCompact(comps)
	lPath, lmPath := filepath.Join(ldir, "ledger.json"), filepath.Join(ldir, "libs.json")
	lSHA, lRaw := writeJSONFile(t, lPath, M{"artifact_id": hex.EncodeToString(artID), "model_sha256": mSHA, "components_sha256": evidence.SHA256Bytes(cRaw)})
	ePath, eSHA := writeTempRegularFile(t, ldir, "ninfer.exe", "bin")
	tPath, tSHA := writeTempRegularFile(t, ldir, "chat.jinja", "{{ m }}")
	libP, libS := writeTempRegularFile(t, ldir, "cudart.dll", "dll")
	writeJSONFile(t, lmPath, M{"cudart.dll": libS})
	mkLab := func(args []string) (M, PreflightOptions) {
		lo := opts
		lo.PlatformSystem, lo.ProcessStartTicks = "Windows", func(int) (int64, error) { return 990001, nil }
		lo.InspectLiveProcess = func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{PID: pid, StartTicks: 990001, Executable: ePath, Argv: append([]string{ePath}, args...), CWD: ldir, SameUser: true}, nil
		}
		lo.EnvironmentFn = func(context.Context, M) (M, error) {
			return M{"platform": "Windows", "ac_online": true, "mem_available_bytes": int64(4 << 20)}, nil
		}
		return M{"schema_version": int64(3), "endpoint": M{"url": "http://127.0.0.1:48991", "server_pid": int64(7100), "process_start_ticks": int64(990001)}, "engine": M{"adapter": "ninfer", "backend": "cpu", "binary_path": ePath, "binary_sha256": eSHA, "working_directory": ldir, "runtime_library_manifest": lmPath, "startup_args": stringSliceToAny(args), "asset_manifest": []any{M{"role": "model", "path": mPath, "sha256": mSHA, "bytes": mBytes}, M{"role": "engine", "path": ePath, "sha256": eSHA, "bytes": int64(3)}, M{"role": "template", "path": tPath, "sha256": tSHA, "bytes": int64(7)}, M{"role": "component_ledger", "path": lPath, "sha256": lSHA, "bytes": int64(len(lRaw))}, M{"role": "library", "path": libP, "sha256": libS, "bytes": int64(3)}}}, "model": M{"kind": "ninfer", "local_path": mPath, "sha256": mSHA, "bytes": mBytes, "component_ledger_path": lPath, "template_path": tPath, "template_sha256": tSHA}, "conditions": M{"context_size": int64(4096), "allow_unknown_environment": true, "ac_online": true}, "output": M{"root": filepath.Join(ldir, "out"), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)}}, lo
	}
	for _, a := range [][]string{{mPath, "--host", "127.0.0.1", "--port", "48991"}, {"--model", mPath, "--host", "127.0.0.1", "--port", "48991"}} {
		lc, lo := mkLab(a)
		_, e := StaticPreflight(ctx, lc, lo)
		mustNoErr(t, e)
	}
	lcDual, loDual := mkLab([]string{mPath, "--model", mPath, "--port", "48991"})
	_, err = StaticPreflight(ctx, lcDual, loDual)
	assertPreflightCode(t, err, "service_model_mapping_unverified")

	mdir := t.TempDir()
	realLib, cloneLib := filepath.Join(mdir, "libggml-metal.0.dylib"), filepath.Join(mdir, "clone.dylib")
	_ = os.WriteFile(realLib, []byte("metal"), 0o644)
	_ = os.WriteFile(cloneLib, []byte("metal"), 0o644)
	_ = os.Symlink("libggml-metal.0.dylib", filepath.Join(mdir, "libggml-metal.dylib"))
	dev, ino, _ := platforms.FileDeviceInode(realLib)
	st, _ := os.Stat(realLib)
	expID := config.FileIdentity{Path: realLib, SHA256: evidence.SHA256Bytes([]byte("metal")), Size: st.Size(), MtimeNS: st.ModTime().UnixNano(), Device: dev, Inode: ino}
	assertT(t, fileMatchesIdentity(filepath.Join(mdir, "libggml-metal.dylib"), expID) && !fileMatchesIdentity(cloneLib, expID), "metal identity mismatch")
	rM, err := verifyDarwinMetalBinding(M{"engine": M{"startup_args": []any{"-ngl", "32"}}}, config.FileIdentity{Path: filepath.Join(mdir, "llama-server")}, 4242, []config.FileIdentity{expID}, func(_ int, d uint32, i uint64) (bool, error) { return d == uint32(dev) && i == ino, nil })
	assertT(t, err == nil && (ino == 0 || rM["source"] == "lsof:txt:file_identity"), "metal bind: %v %+v", err, rM)
	loc := setupLocalLlamaTestEnv(t, localLlamaOpts{})
	lk, _ := hostlock.Acquire(filepath.Join(t.TempDir(), hostlock.LockFileName), filepath.Join(t.TempDir(), hostlock.StateFileName))
	defer lk.Release()
	locRes, err := loc.runOpts().PreflightFn(ctx, loc.cfgDoc, PreflightOptions{})
	assertT(t, err == nil && admitLocalHostWithBundle(lk, loc.cfgDoc, nil, locRes) == nil, "local preflight/admit: %v", err)
	svc := hostlock.ServiceProcess{PID: 5050, StartTicks: 888000, Workers: []hostlock.WorkerProcess{{PID: 5051, StartTicks: 888001}}}
	assertPreflightCode(t, RequireGone(svc, ticksFor(5051, 888001)), "previous_local_process_still_alive")
	mustNoErr(t, RequireGone(svc, func(int) (int64, error) { return 0, os.ErrNotExist }))
	vDir, _ := evidence.ResolvePath(t.TempDir())
	pyP, pyS := writeTempRegularFile(t, vDir, "python3", "#!/bin/sh\n")
	mDir := filepath.Join(vDir, "qwen3")
	_ = os.MkdirAll(mDir, 0o755)
	mDir, _ = evidence.ResolvePath(mDir)
	vd, vi, _ := platforms.FileDeviceInode(mDir)
	vArgs := []string{"-m", "vllm.entrypoints.openai.api_server", "--model", mDir, "--max-model-len", "4096", "--host", "127.0.0.1", "--port", "8000"}
	bSrc, bID := evidence.FormatLocalListenerIdentity("linux", "vllm", "127.0.0.1", 8000, 4242, "linux:tcp:127.0.0.1:8000:pid:4242")
	hA := strings.Repeat("a", 64)
	vSvc, err := adapters.VerifyBoundService(ctx,
		M{"endpoint": M{"url": "http://127.0.0.1:8000", "server_pid": int64(4242), "process_start_ticks": int64(999000)}, "engine": M{"family": "vllm", "installation_sha256": hA, "working_directory": vDir, "startup_args": stringSliceToAny(vArgs)}, "model": M{"local_path": mDir}, "conditions": M{"context_size": int64(4096)}},
		M{"installation": M{"family": "vllm", "executable": pyP, "working_directory": vDir}},
		M{"schema_version": int64(evidence.SchemaVersion), "definition": "local-engine-binding.v1", "installation_sha256": hA, "service": M{"pid": int64(4242), "start_ticks": int64(999000), "origin": "http://127.0.0.1:8000", "address": "127.0.0.1", "port": int64(8000), "executable_sha256": pyS, "argv_sha256": engines.CanonicalArgvSHA256(append([]string{pyP}, vArgs...)), "cwd_sha256": engines.CanonicalPathSHA256(vDir), "listener_inode": nil, "listener_identity": bID, "listener_source": bSrc, "model_binding": M{"engine": "vllm", "path": mDir, "device": int64(vd), "inode": int64(vi), "source": "verified_startup_directory_identity"}, "workers": []any{}}},
		nil, adapters.BindVerifyOptions{PlatformSystem: "Linux", ObserveWorkers: func(int) ([]M, error) { return nil, nil }, InspectLiveProcess: func(int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{PID: 4242, StartTicks: 999000, Executable: pyP, Argv: append([]string{pyP}, vArgs...), CWD: vDir, SameUser: true}, nil
		}, VerifyListener: func(h string, p, rp int, _ bool) (int, string, error) {
			return rp, fmt.Sprintf("linux:tcp:%s:%d:pid:%d", h, p, rp), nil
		}})
	ds, di := evidence.FormatLocalListenerIdentity("Darwin", "vllm", "127.0.0.1", 8000, 4242, bID)
	assertT(t, err == nil && vSvc["listener_source"] == "psutil:TCP:LISTEN:pid" && ds == "lsof:TCP:LISTEN:pid" && di == "macos:tcp:127.0.0.1:8000:pid:4242", "vllm: err=%v svc=%+v darwin=(%q,%q)", err, vSvc, ds, di)
}

type stubTempSensors struct{ val atomic.Int64 }

func (s *stubTempSensors) Metadata() M {
	return M{"sources": []M{{"metric_name": "temperature", "source": "stub:temp"}}}
}
func (s *stubTempSensors) Collect(string, any) []M {
	return []M{{"value": pick[any](s.val.Load() > 0, s.val.Load(), nil), "metric_name": "temperature"}}
}
func (s *stubTempSensors) Close() {}
func newStubSensors(v int64) *stubTempSensors {
	s := &stubTempSensors{}
	s.val.Store(v)
	return s
}

func TestSafetyGuardAdmissionEnvConstsTraceAndMonitorRace(t *testing.T) {
	ctx := context.Background()
	cond := M{"ac_online": true, "governor": "powersave", "profile": "balanced", "epp": "balance_performance"}
	env := M{"platform": "Linux", "ac_online": true, "governor": "powersave", "profile": "balanced", "epp": "balance_performance", "mem_available_bytes": int64(32 << 30)}
	sensors := newStubSensors(115)
	g1 := NewSafetyGuard(M{"conditions": cond}, nil, SafetyOptions{Policy: M{"interval_seconds": 1.0, "check_environment": true}, Sensors: sensors, EnvironmentFn: func(context.Context) (M, error) { return compactCopyMap(env), nil }})
	assertT(t, g1.Check(ctx, "boundary") == nil && asMapSlice(g1.Last()["temperature_samples"])[0]["value"] == int64(115), "high thermal")
	sensors.val.Store(0)
	mustNoErr(t, g1.Check(ctx, "boundary"))
	env["ac_online"] = false
	assertPreflightCode(t, g1.Check(ctx, "boundary"), "environment_safety_condition_changed")
	adm, diag := EnvironmentAdmission(cond, env, false, M{"required_fields": []string{"governor"}}), EnvironmentAdmission(cond, env, true, nil)
	assertT(t, len(adm["blockers"].([]string)) == 0 && adm["policy_source"] == "plan" && len(diag["blockers"].([]string)) == 0, "admission: %#v / %#v", adm, diag)
	env["ac_online"] = true
	startEnv := compactCopyMap(env)
	startEnv["cpu_model"], startEnv["mem_total_bytes"] = "synthetic-cpu", int64(64<<30)
	var receivedConsts []M
	sg := NewSafetyGuard(M{"conditions": cond, "output": M{"min_disk_bytes": int64(1), "min_available_memory_bytes": int64(1)}}, openMinimalTestJournal(t, "", "safety-envconsts", "", nil), SafetyOptions{
		Policy: M{"check_environment": true}, StartEnvironment: startEnv, DiskPath: t.TempDir(), DiskFreeFn: func(string) (int64, error) { return 10 << 30, nil },
		EnvironmentWithConst: func(_ context.Context, c M) (M, error) {
			receivedConsts = append(receivedConsts, c)
			return compactCopyMap(env), nil
		},
	})
	for range 3 {
		mustNoErr(t, sg.Check(ctx, "boundary"))
	}
	assertT(t, len(receivedConsts) == 3 && receivedConsts[2]["cpu_model"] == "synthetic-cpu", "envConsts: %#v", receivedConsts)

	journal, sysRoot := openMinimalTestJournal(t, "", "run-safety-trace", "", nil), t.TempDir()
	pstateFile := filepath.Join(sysRoot, "devices", "system", "cpu", "intel_pstate", "no_turbo")
	_ = os.MkdirAll(filepath.Dir(pstateFile), 0o755)
	_ = os.WriteFile(pstateFile, []byte("1\n"), 0o644)
	var tick atomic.Int64
	tick.Store(1_000_000_000)
	diskFree, memAvail, extCalls, extVal := int64(10_000), int64(20_000), 0, 12.0
	g2 := NewSafetyGuard(M{"conditions": M{}}, journal, SafetyOptions{
		Policy: M{"interval_seconds": 0.25, "check_environment": false, "max_external_cpu_percent": 50.0, "intel_pstate_no_turbo": int64(1)},
		Budget: M{"min_disk_bytes": int64(5_000), "min_available_memory_bytes": int64(10_000)}, SysRoot: sysRoot, Sensors: newStubSensors(42),
		DiskFreeFn: func(string) (int64, error) { return diskFree, nil }, MemAvailableFn: func(context.Context) (int64, error) { return memAvail, nil },
		ExternalCPUFn: func() (float64, bool, error) { extCalls++; return extVal, extCalls > 1, nil }, ClockNS: func() int64 { return tick.Add(50_000_000) },
	})
	assertT(t, g2.Check(ctx, "boundary") == nil && extCalls == 1 && g2.Last()["external_cpu_percent"] == nil && g2.Check(ctx, "boundary") == nil && extCalls == 1 && g2.Check(ctx, "periodic") == nil && extCalls == 2 && g2.Last()["external_cpu_percent"] == 12.0, "boundary/periodic")
	extVal = 75.5
	assertPreflightCode(t, g2.Check(ctx, "periodic"), "external_cpu_safety_threshold_reached")
	extVal = 10.0
	_ = os.WriteFile(pstateFile, []byte("0\n"), 0o644)
	assertPreflightCode(t, g2.Check(ctx, "periodic"), "intel_pstate_safety_condition_changed")
	_ = os.WriteFile(pstateFile, []byte("1\n"), 0o644)
	diskFree = 100
	assertPreflightCode(t, g2.Check(ctx, "periodic"), "disk_safety_budget_reached")
	assertT(t, g2.Last() == nil, "expected nil Last()")
	diskFree, memAvail = 10_000, 100
	assertPreflightCode(t, g2.Check(ctx, "periodic"), "memory_safety_budget_reached")
	_ = journal.Flush(true)
	rows, trunc, err := evidence.ReadJSONL(filepath.Join(journal.Dir(), "safety-checks.jsonl"), false)
	assertT(t, err == nil && !trunc && len(rows) == 7 && rows[0]["definition"] == "safety_check_trace.v1" && rows[2]["periodic_start_gap_ns"] == nil && rows[3]["periodic_start_gap_ns"] != nil && asMap(rows[5]["error"])["reason"] == "disk_safety_budget_reached", "safety-checks.jsonl: len=%d trunc=%v err=%v", len(rows), trunc, err)

	var checks, trips, cancelTrips atomic.Int32
	tripCh, tripCh2 := make(chan error, 4), make(chan error, 1)
	newMon := func(j *evidence.TrialJournal, iv float64, fn func(context.Context, bool) error) *SafetyGuard {
		return NewSafetyGuard(M{"conditions": M{}}, j, SafetyOptions{Policy: M{"interval_seconds": iv}, Sensors: newStubSensors(50), GuardFn: fn})
	}
	gMon := newMon(openMinimalTestJournal(t, "", "run-safety-mon", "", nil), 0.005, func(context.Context, bool) error {
		return pick(checks.Add(1) >= 3, preflightErr("disk_safety_budget_reached"), error(nil))
	})
	gMon.StartMonitor(ctx, func(err error) { trips.Add(1); tripCh <- err })
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 5 {
			_ = gMon.Last()
			time.Sleep(time.Millisecond)
		}
	})
	assertPreflightCode(t, <-tripCh, "disk_safety_budget_reached")
	gMon.Stop()
	gMon.Stop()
	wg.Wait()
	gWrap := newMon(nil, 0.005, func(context.Context, bool) error { return errors.New("boom") })
	gWrap.StartMonitor(ctx, func(err error) { tripCh2 <- err })
	assertPreflightCode(t, <-tripCh2, "runtime_safety_check_failed")
	gWrap.Stop()
	cCtx, cCancel := context.WithCancel(ctx)
	gCancel := newMon(nil, 0.05, nil)
	gCancel.StartMonitor(cCtx, func(error) { cancelTrips.Add(1) })
	cCancel()
	gCancel.Stop()
	assertT(t, trips.Load() == 1 && cancelTrips.Load() == 0, "trips=%d cancelTrips=%d", trips.Load(), cancelTrips.Load())
}

func TestSafetyGuardRejectsNonFiniteExternalCPU(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		val  float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := openMinimalTestJournal(t, "", "safety-nonfinite-"+strings.ToLower(strings.ReplaceAll(tc.name, "+", "pos")), "", nil)
			g := NewSafetyGuard(
				M{"safety": M{"interval_seconds": 0.1, "max_external_cpu_percent": 50.0}},
				journal,
				SafetyOptions{
					Sensors: newStubSensors(42),
					ExternalCPUFn: func() (float64, bool, error) {
						return tc.val, true, nil
					},
				},
			)
			defer g.Close()

			err := g.Check(ctx, "periodic")
			assertPreflightCode(t, err, "external_cpu_source_unavailable")
			if last := g.Last(); last == nil || last["external_cpu_percent"] != nil {
				t.Fatalf("Last()[external_cpu_percent] = %v, want nil (last=%+v)", last["external_cpu_percent"], last)
			}
			_ = journal.Flush(true)
			rows, trunc, rErr := evidence.ReadJSONL(filepath.Join(journal.Dir(), "safety-checks.jsonl"), false)
			assertT(t, rErr == nil && !trunc && len(rows) == 1 && rows[0]["outcome"] == "error" && asMap(rows[0]["error"])["reason"] == "external_cpu_source_unavailable",
				"safety-checks.jsonl: len=%d trunc=%v err=%v rows=%+v", len(rows), trunc, rErr, rows)
		})
	}
}

func TestSafetyGuardThrottlesPeriodicMacOSThermalPolls(t *testing.T) {
	ctx := context.Background()
	var clockNS int64 = 10_000_000_000
	var calls int
	sensors := &filteredTempSensors{
		meta: func() M { return M{"sources": []M{{"metric_name": "temperature", "source": "AppleSMC:Tg0a"}}} },
		collect: func(any, any) []M {
			calls++
			return []M{{"metric_name": "temperature", "value": 48.0}}
		},
	}
	g := NewSafetyGuard(M{"conditions": M{}}, nil, SafetyOptions{
		Policy:  M{"interval_seconds": 1.0, "check_environment": false},
		Sensors: sensors,
		ClockNS: func() int64 { return clockNS },
	})
	g.skipBoundarySMC = true
	for i := range 6 {
		clockNS = int64(10+i) * int64(time.Second)
		mustNoErr(t, g.Check(ctx, "periodic"))
	}
	assertT(t, calls == 3, "expected 3 periodic SMC polls over 6s (t=0s, 2s, 4s), got %d", calls)
	clockNS += 500 * int64(time.Millisecond)
	mustNoErr(t, g.Check(ctx, "end"))
	assertT(t, calls == 4, "expected explicit end thermal check to collect immediately, got %d", calls)
}
