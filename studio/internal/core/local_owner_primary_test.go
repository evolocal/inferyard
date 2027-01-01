package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/localnode"
)

func TestCoreLocalOwnerPrimaryHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_CORE_PRIMARY_HELPER") != "1" {
		return
	}
	if addr := os.Getenv("INFERYARD_CORE_PRIMARY_HTTP_ADDR"); addr != "" {
		preloadErr := os.Getenv("INFERYARD_CORE_PRIMARY_PRELOAD_ERR")
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if preloadErr != "" {
				body, _ := json.Marshal(map[string]any{
					"model_ready":         false,
					"preload_in_progress": false,
					"preload_failures":    map[string]string{"qwen": preloadErr},
				})
				_, _ = w.Write(body)
				return
			}
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
		srv := &http.Server{Addr: addr, Handler: mux}
		go func() { _ = srv.ListenAndServe() }()
	}
	if gate := os.Getenv("INFERYARD_CORE_PRIMARY_EXIT_GATE"); gate != "" {
		for dl := time.Now().Add(15 * time.Second); time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(gate); err == nil {
				if msg := os.Getenv("INFERYARD_CORE_PRIMARY_STDERR"); msg != "" {
					_, _ = fmt.Fprintln(os.Stderr, msg)
				}
				code, _ := strconv.Atoi(os.Getenv("INFERYARD_CORE_PRIMARY_EXIT_CODE"))
				os.Exit(code)
			}
		}
		os.Exit(0)
	}
	time.Sleep(30 * time.Second)
}

func primaryHelperStartup(ws string, port int, modelName, sweepID string, estGB float64, envExtra map[string]string) Startup {
	env := map[string]string{"INFERYARD_CORE_PRIMARY_HELPER": "1"}
	for k, v := range envExtra {
		env[k] = v
	}
	return Startup{
		Kind:              "direct_process",
		Path:              os.Args[0],
		Args:              []string{"-test.run=^TestCoreLocalOwnerPrimaryHelper$"},
		WorkingDirectory:  ws,
		Environment:       env,
		Family:            "llama-cpp",
		EngineName:        "llama.cpp",
		ModelPath:         filepath.Join(ws, "models", modelName),
		ModelName:         modelName,
		ServedModel:       modelName,
		Local:             true,
		Endpoint:          fmt.Sprintf("http://127.0.0.1:%d", port),
		ContextSize:       8192,
		EstimatedMemoryGB: estGB,
		SweepID:           sweepID,
	}
}

func waitDaemonServiceState(t *testing.T, ctx context.Context, d *localnode.Daemon, serviceID, wantState string) localnode.ServiceRecord {
	t.Helper()
	var rec localnode.ServiceRecord
	var ok bool
	var err error
	for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
		rec, ok, err = d.Store().GetService(ctx, serviceID)
		if err == nil && ok && rec.State == wantState {
			return rec
		}
	}
	t.Fatalf("service %s did not reach state %q: ok=%v rec=%+v err=%v", serviceID, wantState, ok, rec, err)
	return rec
}

func TestLocalOwnerPrimaryOriginIsolationAndShutdownRetention(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	origSampler := sampleProcessTreeRSSFunc
	t.Cleanup(func() { sampleProcessTreeRSSFunc = origSampler })
	sampleProcessTreeRSSFunc = func(_ []int) *float64 { return nil }

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	s := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-iso-1")
	})

	pPrimary, pStandalone, pSweep := freeLocalPort(t), freeLocalPort(t), freeLocalPort(t)
	primarySt := primaryHelperStartup(ws, pPrimary, "bench-7b.gguf", "", 6.5, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pPrimary),
	})
	s.settingsMu.Lock()
	gotPrimary, cleanup, apiErr := s.startPrimaryViaLocalOwnerLocked(primarySt, EngineOriginBenchmark, "cand-bench")
	s.settingsMu.Unlock()
	if apiErr != nil || cleanup != nil || gotPrimary.ServiceID != primaryEngineServiceKey {
		t.Fatalf("startPrimaryViaLocalOwnerLocked: st=%+v cleanup=%v err=%+v", gotPrimary, cleanup != nil, apiErr)
	}

	standaloneSt := primaryHelperStartup(ws, pStandalone, "serve-4b.gguf", "", 3.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pStandalone),
	})
	if _, err := s.startManagedViaLocalOwner(standaloneSt, "serve-4b", "svc-stand-1", 0, ws); err != nil {
		t.Fatalf("startManagedViaLocalOwner standalone: %+v", err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		cli, err := localnode.Dial(c, d.SocketPath())
		if err == nil {
			_, _ = cli.StopService(c, "svc-stand-1")
			_ = cli.Close()
		}
	})

	sweepSt := primaryHelperStartup(ws, pSweep, "sweep-2b.gguf", "sw-keep", 2.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pSweep),
	})
	if _, err := s.startManagedViaLocalOwner(sweepSt, "sweep-2b", "svc-sweep-1", 0, ws); err != nil {
		t.Fatalf("startManagedViaLocalOwner sweep: %+v", err)
	}

	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateRunning)
	waitDaemonServiceState(t, ctx, d, "svc-stand-1", localnode.ServiceStateRunning)
	waitDaemonServiceState(t, ctx, d, "svc-sweep-1", localnode.ServiceStateRunning)
	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		t.Fatalf("refreshIfChanged: %+v", err)
	}

	pState, pOK := s.localOwnerPrimaryStateLocked()
	if !pOK || pState.State != "running" || pState.Origin != EngineOriginBenchmark || pState.Candidate != "cand-bench" || pState.Port != pPrimary {
		t.Fatalf("unexpected localOwnerPrimaryStateLocked: ok=%v st=%+v", pOK, pState)
	}
	if !withMu(&s.mu, s.localOwnerPrimaryActiveLocked) {
		t.Fatal("expected localOwnerPrimaryActiveLocked=true")
	}

	managed := s.ManagedServices()
	if slices.ContainsFunc(managed, func(st EngineState) bool { return st.ServiceID == primaryEngineServiceKey || st.Origin == EngineOriginBenchmark }) {
		t.Fatalf("primary benchmark service leaked into ManagedServices: %+v", managed)
	}
	if !slices.ContainsFunc(managed, func(st EngineState) bool { return st.ServiceID == "svc-stand-1" }) {
		t.Fatalf("standalone service missing from ManagedServices: %+v", managed)
	}
	routes := s.GatewayRoutes()
	if slices.ContainsFunc(routes, func(r GatewayRoute) bool { return r.ServiceID == primaryEngineServiceKey || r.DisplayName == "bench-7b.gguf" }) {
		t.Fatalf("primary benchmark service leaked into GatewayRoutes: %+v", routes)
	}
	if !slices.ContainsFunc(routes, func(r GatewayRoute) bool { return r.ServiceID == "svc-stand-1" }) {
		t.Fatalf("standalone route missing from GatewayRoutes: %+v", routes)
	}

	ports := withMu(&s.mu, s.occupiedPortsLocked)
	for _, wantPort := range []int{pPrimary, pStandalone, pSweep} {
		if !ports[wantPort] {
			t.Fatalf("occupiedPortsLocked missing port %d: %v", wantPort, ports)
		}
	}
	if mem := s.CurrentServiceMemorySummary(); mem.UsedGB != 11.5 {
		t.Fatalf("CurrentServiceMemorySummary().UsedGB = %v, want 11.5", mem.UsedGB)
	}
	if notices := s.ExitedServiceNotices(); len(notices) != 0 {
		t.Fatalf("unexpected exit notices: %+v", notices)
	}

	if err := s.ShutdownWithOptions(ctx, false); err != nil {
		t.Fatalf("ShutdownWithOptions(keepStandalone=true): %v", err)
	}
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateStopped)
	waitDaemonServiceState(t, ctx, d, "svc-sweep-1", localnode.ServiceStateStopped)
	standRec, ok, err := d.Store().GetService(ctx, "svc-stand-1")
	if err != nil || !ok || standRec.State != localnode.ServiceStateRunning {
		t.Fatalf("standalone RetentionKeepOnExit should survive keepStandalone shutdown: ok=%v rec=%+v err=%v", ok, standRec, err)
	}
}

func TestLocalOwnerPrimaryFailureClassificationAndEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	s1 := newTestService(t, ws, func(o *Options) {
		o.EngineStartTimeout = 5 * time.Second
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-fail-1")
	})
	s1.withLock(func() { s1.runtimeMemInterval = 40 * time.Millisecond })

	subCh, unsub, cur := s1.SubscribeRuntime()
	defer unsub()

	pOOM := freeLocalPort(t)
	gateFile := filepath.Join(stateDir, "primary-oom.gate")
	oomSt := primaryHelperStartup(ws, pOOM, "oom-8b.gguf", "", 4.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pOOM),
		"INFERYARD_CORE_PRIMARY_EXIT_GATE": gateFile,
		"INFERYARD_CORE_PRIMARY_STDERR":    "CUDA out of memory while allocating kv cache",
		"INFERYARD_CORE_PRIMARY_EXIT_CODE": "137",
	})
	s1.settingsMu.Lock()
	_, _, apiErr := s1.startPrimaryViaLocalOwnerLocked(oomSt, EngineOriginBenchmark, "cand-oom")
	s1.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start oom primary: %+v", apiErr)
	}
	waitBusEvent(t, s1, subCh, &cur, "engine.state", func(ev Event) bool {
		return strings.Contains(string(ev.Data), `"state":"running"`)
	}, 5*time.Second)

	mustWriteFile(t, gateFile, []byte("go"), 0o600)
	evOOM := waitBusEvent(t, s1, subCh, &cur, "engine.state", func(ev Event) bool {
		return strings.Contains(string(ev.Data), `"state":"failed"`) && strings.Contains(string(ev.Data), `"engine_oom"`)
	}, 5*time.Second)
	if !strings.Contains(string(evOOM.Data), "CUDA out of memory") {
		t.Fatalf("expected OOM log_tail in engine.state event: %s", string(evOOM.Data))
	}
	stOOM, okOOM := s1.localOwnerPrimaryStateLocked()
	if !okOOM || stOOM.State != "failed" || stOOM.Error == nil || stOOM.Error.Code != "engine_oom" || stOOM.Error.Details["exit_hint"] != ExitHintOOM {
		t.Fatalf("unexpected OOM primary state: ok=%v st=%+v", okOOM, stOOM)
	}

	s1.engineTimeout = 250 * time.Millisecond
	pTimeout := freeLocalPort(t)
	toSt := primaryHelperStartup(ws, pTimeout, "slow-8b.gguf", "", 4.0, nil)
	s1.settingsMu.Lock()
	_, _, apiErr = s1.startPrimaryViaLocalOwnerLocked(toSt, EngineOriginBenchmark, "cand-timeout")
	s1.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start timeout primary: %+v", apiErr)
	}
	waitBusEvent(t, s1, subCh, &cur, "engine.state", func(ev Event) bool {
		return strings.Contains(string(ev.Data), `"state":"failed"`) && strings.Contains(string(ev.Data), `"engine_start_timeout"`)
	}, 5*time.Second)
	stTO, okTO := s1.localOwnerPrimaryStateLocked()
	if !okTO || stTO.State != "failed" || stTO.Error == nil || stTO.Error.Code != "engine_start_timeout" {
		t.Fatalf("unexpected timeout primary state: ok=%v st=%+v", okTO, stTO)
	}
	s1.engineTimeout = 5 * time.Second

	pPreload := freeLocalPort(t)
	preSt := primaryHelperStartup(ws, pPreload, "preload-8b.gguf", "", 4.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR":   fmt.Sprintf("127.0.0.1:%d", pPreload),
		"INFERYARD_CORE_PRIMARY_PRELOAD_ERR": "failed to load shard 0",
	})
	s1.settingsMu.Lock()
	_, _, apiErr = s1.startPrimaryViaLocalOwnerLocked(preSt, EngineOriginAgentBench, "cand-preload")
	s1.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start preload primary: %+v", apiErr)
	}
	waitBusEvent(t, s1, subCh, &cur, "engine.state", func(ev Event) bool {
		return strings.Contains(string(ev.Data), `"state":"failed"`) && strings.Contains(string(ev.Data), `"model_preload_failed"`)
	}, 5*time.Second)
	stPre, okPre := s1.localOwnerPrimaryStateLocked()
	if !okPre || stPre.State != "failed" || stPre.Error == nil || stPre.Error.Code != "model_preload_failed" ||
		!strings.Contains(fmt.Sprint(stPre.Error.Details["preload_failures"]), "failed to load shard 0") {
		t.Fatalf("unexpected preload primary state: ok=%v st=%+v", okPre, stPre)
	}
	if notices := s1.ExitedServiceNotices(); len(notices) != 0 {
		t.Fatalf("primary failures must not create ServiceExitNotice: %+v", notices)
	}

	if err := s1.ShutdownWithOptions(ctx, false); err != nil {
		t.Fatalf("s1 shutdown: %v", err)
	}
	s2 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-fail-2")
	})
	if stale, ok := s2.localOwnerPrimaryStateLocked(); ok {
		t.Fatalf("fresh session must ignore previous-session exited primary: %+v", stale)
	}
}

func TestLocalOwnerPrimaryHandoffOrphanAndSweepRecords(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var blockPID atomic.Int64
	stateDir, d := startParityDaemon(t, localnode.ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if blockPID.Load() == pid {
				return 0, os.ErrPermission
			}
			return proctree.StartTicks(pid)
		},
	})
	ws := initTestWorkspace(t)
	s := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-handoff-1")
	})

	p1 := freeLocalPort(t)
	s.settingsMu.Lock()
	st1, _, apiErr := s.startPrimaryViaLocalOwnerLocked(primaryHelperStartup(ws, p1, "handoff.gguf", "", 2.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", p1),
	}), EngineOriginBenchmark, "cand-handoff")
	s.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start primary: %+v", apiErr)
	}
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateRunning)

	s.withLock(func() {
		s.runs = append(s.runs, &runEntry{Task: RunTask{TaskId: "r-1", State: "running"}})
	})
	if err := s.stopPrimaryViaLocalOwner(ctx, false); err == nil || err.Code != "run_active" {
		t.Fatalf("stopPrimaryViaLocalOwner(forHandoff=false) should block on active run, got %+v", err)
	}
	if err := s.stopPrimaryViaLocalOwner(ctx, true); err != nil {
		t.Fatalf("stopPrimaryViaLocalOwner(forHandoff=true) should succeed when commandActive=false, got %+v", err)
	}
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateStopped)
	if _, ok := s.localOwnerPrimaryStateLocked(); ok {
		t.Fatalf("primary state should be cleared after stop (pid=%d)", st1.Pid)
	}
	s.withLock(func() { s.runs = nil })

	pSweep := freeLocalPort(t)
	gateFile := filepath.Join(stateDir, "sweep-crash.gate")
	swSt := primaryHelperStartup(ws, pSweep, "sweep-fail.gguf", "sw-9", 2.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pSweep),
		"INFERYARD_CORE_PRIMARY_EXIT_GATE": gateFile,
		"INFERYARD_CORE_PRIMARY_STDERR":    "fatal: out of memory",
		"INFERYARD_CORE_PRIMARY_EXIT_CODE": "137",
	})
	launchedSw, err := s.startManagedViaLocalOwner(swSt, "sweep-fail", "svc-sw-9", 0, ws)
	if err != nil {
		t.Fatalf("start sweep service: %+v", err)
	}
	waitDaemonServiceState(t, ctx, d, "svc-sw-9", localnode.ServiceStateRunning)
	mustWriteFile(t, gateFile, []byte("go"), 0o600)
	waitDaemonServiceState(t, ctx, d, "svc-sw-9", localnode.ServiceStateExited)
	rec, meta, found, recErr := s.localOwnerRecordByID(ctx, "svc-sw-9")
	if recErr != nil || !found || rec.State != localnode.ServiceStateExited || meta.SweepID != "sw-9" || meta.LogPath != launchedSw.LogPath {
		t.Fatalf("localOwnerRecordByID did not preserve exited sweep metadata: found=%v rec=%+v meta=%+v err=%+v", found, rec, meta, recErr)
	}
	if fErr := s.classifyLocalOwnerFailure(rec, meta); fErr == nil || fErr.Code != "engine_oom" {
		t.Fatalf("expected engine_oom for exited sweep service, got %+v", fErr)
	}
	if err := s.stopManagedViaLocalOwnerForSweep(ctx, "svc-sw-9", "sw-9"); err != nil {
		t.Fatalf("stopManagedViaLocalOwnerForSweep on exited service should return nil, got %+v", err)
	}

	pOrph := freeLocalPort(t)
	s.settingsMu.Lock()
	orphSt, _, apiErr := s.startPrimaryViaLocalOwnerLocked(primaryHelperStartup(ws, pOrph, "orphan.gguf", "", 2.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pOrph),
	}), EngineOriginBenchmark, "cand-orphan")
	s.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start orphan primary: %+v", apiErr)
	}
	t.Cleanup(func() {
		if p, pErr := os.FindProcess(int(orphSt.Pid)); pErr == nil {
			_ = p.Kill()
		}
	})
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateRunning)

	blockPID.Store(orphSt.Pid)
	cli := dialParityCLI(t, ctx, d.SocketPath(), "cli-orph-1")
	_, _ = cli.StopService(ctx, primaryEngineServiceKey)
	blockPID.Store(0)
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateIdentityUnverified)

	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		t.Fatalf("refresh orphan: %+v", err)
	}
	if st, ok := s.localOwnerPrimaryStateLocked(); !ok || st.State != "orphaned" {
		t.Fatalf("expected orphaned primary state, got ok=%v st=%+v", ok, st)
	}
	discardSt, discardErr := s.localOwnerOrphanPrimaryOp(false)
	if discardErr != nil || discardSt.State != "stopped" {
		t.Fatalf("localOwnerOrphanPrimaryOp(discard): st=%+v err=%+v", discardSt, discardErr)
	}
	if _, err := s.localOwnerOrphanPrimaryOp(true); err == nil || err.Code != "not_found" {
		t.Fatalf("expected not_found after discard, got %+v", err)
	}

	pOrph2 := freeLocalPort(t)
	s.settingsMu.Lock()
	orphSt2, _, apiErr := s.startPrimaryViaLocalOwnerLocked(primaryHelperStartup(ws, pOrph2, "orphan2.gguf", "", 2.0, map[string]string{
		"INFERYARD_CORE_PRIMARY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", pOrph2),
	}), EngineOriginBenchmark, "cand-orphan-2")
	s.settingsMu.Unlock()
	if apiErr != nil {
		t.Fatalf("start orphan2 primary: %+v", apiErr)
	}
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateRunning)
	blockPID.Store(orphSt2.Pid)
	_, _ = cli.StopService(ctx, primaryEngineServiceKey)
	blockPID.Store(0)
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateIdentityUnverified)
	stopOrphSt, stopOrphErr := s.localOwnerOrphanPrimaryOp(true)
	if stopOrphErr != nil || stopOrphSt.State != "stopped" {
		t.Fatalf("localOwnerOrphanPrimaryOp(stop): st=%+v err=%+v", stopOrphSt, stopOrphErr)
	}
	waitDaemonServiceState(t, ctx, d, primaryEngineServiceKey, localnode.ServiceStateStopped)
}

func TestLocalOwnerVisibilityHelpers(t *testing.T) {
	engRoot := filepath.Join(t.TempDir(), "engines", "llama-v1")
	engBin := filepath.Join(engRoot, "bin", "llama-server")
	otherBin := filepath.Join(t.TempDir(), "engines", "other", "vllm")
	cpuOnly := 0
	gpuAll := -1

	bridge := &localOwnerBridge{}
	bridge.setCachedServices([]localnode.ServiceRecord{
		{ServiceID: primaryEngineServiceKey, State: localnode.ServiceStateRunning, Origin: EngineOriginBenchmark, Engine: "llama-cpp", Cmd: engBin, Model: "bench.gguf", PID: 101, StartTicks: 1},
		{ServiceID: "svc-gpu", State: localnode.ServiceStateRunning, Origin: EngineOriginStandalone, Engine: "vllm-main", Cmd: otherBin, Model: "gpu-model", PID: 102, StartTicks: 2},
		{ServiceID: "svc-cpu", State: localnode.ServiceStateStarting, Origin: EngineOriginStandalone, Engine: "llama-cpu", Cmd: engBin, Model: "cpu-model", PID: 103, StartTicks: 3},
		{ServiceID: "svc-sweep", State: localnode.ServiceStateRunning, Origin: EngineOriginStandalone, Engine: "llama-cpp", Cmd: engBin, Model: "sweep-model", PID: 104, StartTicks: 4},
		{ServiceID: "svc-stopped", State: localnode.ServiceStateStopped, Origin: EngineOriginStandalone, Engine: "old-engine", Cmd: "/old/dir/bin", Model: "old-model", PID: 105, StartTicks: 5},
		{ServiceID: "svc-orph", State: localnode.ServiceStateIdentityUnverified, Origin: EngineOriginStandalone, Engine: "orphan-eng", Cmd: filepath.Join(engRoot, "orphan-bin"), PID: 106, StartTicks: 6},
	})
	bridge.setServiceMeta(EngineState{ServiceID: "svc-gpu", ModelName: "GPU Model", EngineName: "vllm-display", GPULayers: &gpuAll, Pid: 102, StartTicks: 2})
	bridge.setServiceMeta(EngineState{ServiceID: "svc-cpu", ModelName: "CPU Model", GPULayers: &cpuOnly, Pid: 103, StartTicks: 3})
	bridge.setServiceMeta(EngineState{ServiceID: "svc-sweep", ModelName: "Sweep Model", SweepID: "sw-42", Pid: 104, StartTicks: 4})
	s := &Service{localOwner: bridge}

	busyAll := s.localOwnerBusyServicesLocked("")
	slices.Sort(busyAll)
	if want := []string{primaryEngineServiceKey, "svc-cpu", "svc-gpu", "svc-sweep"}; !slices.Equal(busyAll, want) {
		t.Fatalf("localOwnerBusyServicesLocked(\"\") = %v, want %v", busyAll, want)
	}
	busyOther := s.localOwnerBusyServicesLocked("sw-42")
	slices.Sort(busyOther)
	if want := []string{primaryEngineServiceKey, "svc-cpu", "svc-gpu"}; !slices.Equal(busyOther, want) {
		t.Fatalf("localOwnerBusyServicesLocked(\"sw-42\") = %v, want %v", busyOther, want)
	}

	vramPool := catalog.MemoryPool{Known: true, Unified: false, UsingHostPool: false}
	reclaimVRAM := s.localOwnerReclaimableIDsLocked(vramPool, "svc-sweep")
	if !slices.Equal(reclaimVRAM, []string{"svc-gpu"}) {
		t.Fatalf("localOwnerReclaimableIDsLocked(vram) = %v, want [svc-gpu]", reclaimVRAM)
	}
	hostPool := catalog.MemoryPool{Known: true, Unified: false, UsingHostPool: true}
	reclaimHost := s.localOwnerReclaimableIDsLocked(hostPool, "")
	if !slices.Equal(reclaimHost, []string{"svc-cpu"}) {
		t.Fatalf("localOwnerReclaimableIDsLocked(host) = %v, want [svc-cpu]", reclaimHost)
	}

	if !s.localOwnerEngineActiveLocked("vllm-display", "") || !s.localOwnerEngineActiveLocked("orphan-eng", "") || !s.localOwnerEngineActiveLocked("", engBin) {
		t.Fatal("expected localOwnerEngineActiveLocked=true for active/orphan engine name and path")
	}
	if s.localOwnerEngineActiveLocked("old-engine", "/old/dir/bin") || s.localOwnerEngineActiveLocked("nonexistent", "/no/such/bin") {
		t.Fatal("expected localOwnerEngineActiveLocked=false for stopped or unmatched engines")
	}
	if !s.localOwnerEngineDirInUseLocked(engRoot) || s.localOwnerEngineDirInUseLocked("/old/dir") || s.localOwnerEngineDirInUseLocked(filepath.Join(t.TempDir(), "unused")) {
		t.Fatal("unexpected localOwnerEngineDirInUseLocked result")
	}

	exit3 := 3
	preRec := localnode.ServiceRecord{ServiceID: "svc-pre", State: localnode.ServiceStateExited, ExitCode: &exit3}
	if got := s.classifyLocalOwnerFailure(preRec, EngineState{ServiceID: "svc-pre", State: "starting"}); got == nil || got.Code != "engine_start_failed" {
		t.Fatalf("pre-ready non-OOM exit must classify engine_start_failed, got %+v", got)
	}
	if got := s.classifyLocalOwnerFailure(preRec, EngineState{ServiceID: "svc-pre", State: "running"}); got == nil || got.Code != "engine_exited" {
		t.Fatalf("post-ready non-OOM exit must classify engine_exited, got %+v", got)
	}
}
