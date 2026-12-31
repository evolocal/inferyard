package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/localnode"
)

func TestSweepLocalOwnerWaitReadyCrashTimeoutLogTailAndPortReuse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	s1 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-sweep-1")
	})
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = s1.ShutdownWithOptions(c, false)
	})

	target := nodeSweepTarget{s: s1, nodeID: LocalNodeID}

	portOOM := freeLocalPort(t)
	gateOOM := filepath.Join(stateDir, "sweep-oom.gate")
	mustWriteFile(t, gateOOM, []byte("oom"), 0o600)
	if _, apiErr := s1.startManagedServiceLocked(Startup{
		Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"}, WorkingDirectory: ws,
		Environment: map[string]string{
			"INFERYARD_CORE_PARITY_HELPER":    "1",
			"INFERYARD_CORE_PARITY_EXIT_GATE": gateOOM,
			"INFERYARD_CORE_PARITY_STDERR":    "CUDA out of memory while allocating kv cache",
			"INFERYARD_CORE_PARITY_EXIT_CODE": "137",
		},
		Family: "llama-cpp", EngineName: "llama.cpp", ModelPath: filepath.Join(ws, "models", "qwen-oom.gguf"), ModelName: "qwen-oom.gguf",
		Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", portOOM), ContextSize: 8192, ServiceID: "svc-sweep-oom", SweepID: "sw-oom",
	}, "qwen-oom", "svc-sweep-oom", 0, ws); apiErr != nil {
		t.Fatalf("start sweep oom service: %+v", apiErr)
	}
	if _, waitErr := target.WaitReady(ctx, "svc-sweep-oom"); waitErr == nil || waitErr.Code != "engine_oom" {
		t.Fatalf("WaitReady OOM = %+v, want code engine_oom", waitErr)
	}
	if rec, ok, err := d.Store().GetService(ctx, "svc-sweep-oom"); err != nil || !ok || rec.State != localnode.ServiceStateExited || rec.Retention != localnode.RetentionStopWithOwner {
		t.Fatalf("daemon record for svc-sweep-oom = ok=%v rec=%+v err=%v", ok, rec, err)
	}
	oomTail := target.LogTail("svc-sweep-oom")
	if !strings.Contains(strings.Join(oomTail, "\n"), "CUDA out of memory") {
		t.Fatalf("LogTail after OOM exit = %v, want CUDA out of memory", oomTail)
	}
	if clean := cleanSweepLogTail(target, "svc-sweep-oom"); !strings.Contains(strings.Join(clean, "\n"), "CUDA out of memory") {
		t.Fatalf("cleanSweepLogTail after OOM exit = %v, want CUDA out of memory", clean)
	}
	if err := s1.syncLocalOwnerState(ctx); err != nil {
		t.Fatalf("syncLocalOwnerState after OOM: %v", err)
	}
	if notices := s1.ExitedServiceNotices(); len(notices) != 0 {
		t.Fatalf("sweep OOM crash must not emit ServiceExitNotice, got %+v", notices)
	}

	sTimeout := newTestService(t, ws, func(o *Options) {
		o.EngineStartTimeout = 250 * time.Millisecond
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-sweep-timeout")
	})
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = sTimeout.ShutdownWithOptions(c, false)
	})
	targetTO := nodeSweepTarget{s: sTimeout, nodeID: LocalNodeID}
	portTO := freeLocalPort(t)
	if _, apiErr := sTimeout.startManagedServiceLocked(Startup{
		Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"}, WorkingDirectory: ws,
		Environment: map[string]string{"INFERYARD_CORE_LOCALOWNER_HELPER": "1"},
		Family:      "llama-cpp", EngineName: "llama.cpp", ModelPath: filepath.Join(ws, "models", "qwen-slow.gguf"), ModelName: "qwen-slow.gguf",
		Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", portTO), ContextSize: 8192, ServiceID: "svc-sweep-timeout", SweepID: "sw-timeout",
	}, "qwen-slow", "svc-sweep-timeout", 0, ws); apiErr != nil {
		t.Fatalf("start sweep timeout service: %+v", apiErr)
	}
	if _, waitErr := targetTO.WaitReady(ctx, "svc-sweep-timeout"); waitErr == nil || waitErr.Code != "engine_start_timeout" {
		t.Fatalf("WaitReady timeout = %+v, want code engine_start_timeout", waitErr)
	}
	if rec, ok, err := d.Store().GetService(ctx, "svc-sweep-timeout"); err != nil || !ok || rec.State != localnode.ServiceStateExited || rec.Retention != localnode.RetentionStopWithOwner {
		t.Fatalf("daemon record for svc-sweep-timeout = ok=%v rec=%+v err=%v", ok, rec, err)
	}
	toTail := targetTO.LogTail("svc-sweep-timeout")
	if !strings.Contains(strings.Join(toTail, "\n"), "localowner_helper_stdout_ok") {
		t.Fatalf("LogTail after readiness timeout = %v, want localowner_helper_stdout_ok", toTail)
	}
	if err := sTimeout.syncLocalOwnerState(ctx); err != nil {
		t.Fatalf("syncLocalOwnerState after timeout: %v", err)
	}
	if notices := sTimeout.ExitedServiceNotices(); len(notices) != 0 {
		t.Fatalf("sweep readiness timeout must not emit ServiceExitNotice, got %+v", notices)
	}

	claim, claimErr := s1.claimSweepOn("sw-seq", LocalNodeID, false)
	if claimErr != nil {
		t.Fatalf("claimSweepOn(sw-seq): %+v", claimErr)
	}
	defer s1.abortClaim(claim)

	seqPort := freeLocalPort(t)
	for i := 1; i <= 2; i++ {
		svcID := fmt.Sprintf("svc-sw-seq-%d", i)
		if _, apiErr := s1.startManagedServiceLocked(Startup{
			Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"}, WorkingDirectory: ws,
			Environment: map[string]string{
				"INFERYARD_CORE_PARITY_HELPER":    "1",
				"INFERYARD_CORE_PARITY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", seqPort),
			},
			Family: "llama-cpp", EngineName: "llama.cpp", ModelPath: filepath.Join(ws, "models", "qwen-seq.gguf"), ModelName: "qwen-seq.gguf",
			Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", seqPort), ContextSize: 8192, ServiceID: svcID, SweepID: "sw-seq",
		}, fmt.Sprintf("qwen-seq-%d", i), svcID, 0, ws); apiErr != nil {
			t.Fatalf("sequential item %d startManagedServiceLocked on port %d: %+v", i, seqPort, apiErr)
		}
		ready, waitErr := target.WaitReady(ctx, svcID)
		if waitErr != nil || ready.State != "running" || ready.Port != seqPort {
			t.Fatalf("sequential item %d WaitReady: st=%+v err=%+v", i, ready, waitErr)
		}
		if inProc := withMu(&s1.mu, func() int { return len(s1.services) }); inProc != 0 {
			t.Fatalf("item %d unexpectedly launched in-process (%d entries)", i, inProc)
		}
		if rec, ok, err := d.Store().GetService(ctx, svcID); err != nil || !ok || rec.State != localnode.ServiceStateRunning || rec.Retention != localnode.RetentionStopWithOwner {
			t.Fatalf("item %d daemon record = ok=%v rec=%+v err=%v", i, ok, rec, err)
		}
		if ownBusy := s1.localSweepBusyServices(ctx, "sw-seq"); len(ownBusy) != 0 {
			t.Fatalf("item %d own sweep reported busy: %v", i, ownBusy)
		}
		if otherBusy := s1.localSweepBusyServices(ctx, "sw-other"); len(otherBusy) == 0 {
			t.Fatalf("item %d active daemon sweep service should appear busy to other sweeps", i)
		}
		if stopErr := target.StopService(ctx, "sw-seq", svcID); stopErr != nil {
			t.Fatalf("sequential item %d StopService: %+v", i, stopErr)
		}
		if withMu(&s1.mu, func() bool { return s1.activePortInUseLocked(seqPort) }) {
			t.Fatalf("item %d left port %d active after stop", i, seqPort)
		}
		if !claimProcessPort(seqPort) {
			t.Fatalf("item %d leaked processReservedPorts[%d]", i, seqPort)
		}
		releaseProcessPort(seqPort)
	}
	if notices := s1.ExitedServiceNotices(); len(notices) != 0 {
		t.Fatalf("sequential sweep stops must not emit ServiceExitNotice, got %+v", notices)
	}
}

func TestSweepLocalOwnerActiveServiceBlocksSweepStrataMemoryAndUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	mustWriteFile(t, filepath.Join(ws, "models", "active-guard.gguf"), buildCoreTestGGUF("qwen3"), 0o600)
	engBin := filepath.Join(ws, "engines", "llama-cpp-guard", "llama-server")
	if runtime.GOOS == "windows" {
		engBin += ".exe"
	}
	mustWriteFile(t, engBin, []byte("#!/bin/sh\n"), 0o755)
	s1 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-guard-1")
	})
	s1.postSetupWG.Wait()
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = s1.ShutdownWithOptions(c, false)
	})

	reg := s1.Registry()
	modelName, engineName := reg.Models[0].Name, reg.Engines[0].Name
	svcID := ServiceIDFor(modelName, engineName)

	extCli := dialParityCLI(t, ctx, d.SocketPath(), "cli-guard-1")
	port := freeLocalPort(t)
	if _, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: svcID,
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerParityHelper$"},
		Env:       []string{"INFERYARD_CORE_PARITY_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  fmt.Sprintf("http://127.0.0.1:%d", port),
		Port:      port,
		Model:     modelName,
		Engine:    engineName,
		Origin:    EngineOriginStandalone,
	}); err != nil {
		t.Fatalf("extCli.StartService: %v", err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = extCli.StopService(c, svcID)
	})

	if _, swErr := s1.claimSweepOn("sw-blocked", LocalNodeID, false); swErr == nil || swErr.Code != "conflict" || swErr.Details["reason"] != "sweep_services_running" || fmt.Sprint(swErr.Details["services"]) != fmt.Sprint([]string{svcID}) {
		t.Fatalf("claimSweepOn with active daemon service = %+v, want sweep_services_running [%s]", swErr, svcID)
	}
	if _, _, _, _, stErr := s1.claimStrataTuneSlot(ctx, "tune-blocked", false, nil, nil); stErr == nil || stErr.Code != "conflict" || stErr.Details["reason"] != "sweep_services_running" || fmt.Sprint(stErr.Details["services"]) != fmt.Sprint([]string{svcID}) {
		t.Fatalf("claimStrataTuneSlot with active daemon service = %+v, want sweep_services_running [%s]", stErr, svcID)
	}

	capAt := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
	s1.withLock(func() {
		s1.device.Snapshot = testMac64Snapshot(10)
		s1.device.CapturedAt = &capAt
	})
	hw := cachedHardwareMemoryBudget(testMac64Snapshot(10), false)
	reclaimable := withMu(&s1.mu, func() []string { return s1.reclaimableServiceIDsForPoolLocked(hw, "") })
	if !slices.Contains(reclaimable, svcID) {
		t.Fatalf("reclaimableServiceIDsForPoolLocked = %v, missing %s", reclaimable, svcID)
	}
	if dual := s1.AssessServiceMemory(StandaloneStartRequest{Model: "next.gguf", Engine: "llama-cpp", ContextSize: 8192}); !slices.Contains(dual.Live.ReclaimableServiceIDs, svcID) {
		t.Fatalf("AssessServiceMemory.Live.ReclaimableServiceIDs = %v, missing %s", dual.Live.ReclaimableServiceIDs, svcID)
	}
	if excluded := withMu(&s1.mu, func() []string { return s1.reclaimableServiceIDsForPoolLocked(hw, svcID) }); slices.Contains(excluded, svcID) {
		t.Fatalf("reclaimableServiceIDsForPoolLocked did not exclude %s: %v", svcID, excluded)
	}
	s1.withLock(func() {
		s1.services[svcID] = &engineEntry{state: EngineState{ServiceID: svcID, State: "running"}}
	})
	deduped := withMu(&s1.mu, func() []string { return s1.reclaimableServiceIDsForPoolLocked(hw, "") })
	s1.withLock(func() { delete(s1.services, svcID) })
	count := 0
	for _, id := range deduped {
		if id == svcID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("reclaimableServiceIDsForPoolLocked not deduplicated: %v", deduped)
	}

	exeDir := cleanOrCanonical(filepath.Dir(os.Args[0]))
	unusedDir := filepath.Join(ws, "engines", "unused-dir")
	s1.mu.Lock()
	activeByName := s1.isEngineActiveLocked(engineName, registryEntry{engine: EngineAsset{Name: engineName, Family: "llama-cpp"}})
	activeByPath := s1.isEngineActiveLocked("other-name", registryEntry{path: os.Args[0], engine: EngineAsset{Name: "other-name", Family: "llama-cpp"}})
	activeUnrelated := s1.isEngineActiveLocked("unrelated", registryEntry{path: filepath.Join(unusedDir, "bin"), engine: EngineAsset{Name: "unrelated", Family: "mlx-lm"}})
	dirInUse := s1.isEngineDirInUseLocked(exeDir)
	dirUnused := s1.isEngineDirInUseLocked(unusedDir)
	s1.mu.Unlock()
	if !activeByName || !activeByPath || activeUnrelated {
		t.Fatalf("isEngineActiveLocked mismatch: byName=%v byPath=%v unrelated=%v", activeByName, activeByPath, activeUnrelated)
	}
	if !dirInUse || dirUnused {
		t.Fatalf("isEngineDirInUseLocked mismatch: inUse=%v unused=%v", dirInUse, dirUnused)
	}

	managed := s1.ManagedServices()
	if len(managed) != 1 || managed[0].ServiceID != svcID {
		t.Fatalf("ManagedServices = %+v, want [%s]", managed, svcID)
	}
	s1.sweepTarget = &fakeSweepTarget{online: true, runPassRate: 0.9, decodeTPS: 42}
	swReq := SweepStartRequest{
		Base: StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: 4096},
		Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"4096", "8192"}}},
	}
	if _, swErr := s1.StartSweep(ctx, swReq); swErr == nil || swErr.Details["reason"] != "sweep_services_running" || fmt.Sprint(swErr.Details["services"]) != fmt.Sprint([]string{svcID}) {
		t.Fatalf("StartSweep unconfirmed = %+v, want sweep_services_running [%s]", swErr, svcID)
	}
	swReq.StopRunningServices = true
	swReq.ConfirmedStopServices = []string{managed[0].ServiceID}
	startedSweep, swErr := s1.StartSweep(ctx, swReq)
	if swErr != nil {
		t.Fatalf("StartSweep with confirmed ServiceID %s failed: %+v", managed[0].ServiceID, swErr)
	}
	for dl := time.Now().Add(10 * time.Second); s1.ActiveSweepID() == startedSweep.ID && time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
	}
	if s1.ActiveSweepID() != "" {
		t.Fatalf("sweep %s did not finish", startedSweep.ID)
	}
	if _, still := s1.ManagedService(svcID); still {
		t.Fatalf("confirmed daemon service %s still active after StartSweep", svcID)
	}
	claim, swErr := s1.claimSweepOn("sw-unblocked", LocalNodeID, false)
	if swErr != nil {
		t.Fatalf("claimSweepOn after StartSweep stopped daemon service: %+v", swErr)
	}
	s1.abortClaim(claim)
	jobID, _, jobCancel, jobDone, stErr := s1.claimStrataTuneSlot(ctx, "tune-unblocked", false, nil, nil)
	if stErr != nil {
		t.Fatalf("claimStrataTuneSlot after StartSweep stopped daemon service: %+v", stErr)
	}
	s1.releaseStrataTuneClaim(jobID, jobCancel, jobDone)

	if afterReclaim := withMu(&s1.mu, func() []string { return s1.reclaimableServiceIDsForPoolLocked(hw, "") }); slices.Contains(afterReclaim, svcID) {
		t.Fatalf("stopped daemon service still reclaimable: %v", afterReclaim)
	}
	s1.mu.Lock()
	stillActive := s1.isEngineActiveLocked(engineName, registryEntry{path: os.Args[0], engine: EngineAsset{Name: engineName, Family: "llama-cpp"}})
	stillDirInUse := s1.isEngineDirInUseLocked(exeDir)
	s1.mu.Unlock()
	if stillActive || stillDirInUse {
		t.Fatalf("stopped daemon service still reported active=%v dirInUse=%v", stillActive, stillDirInUse)
	}
}

func TestSweepLocalOwnerOrphanBlocksSweepStrataAndEnginesGuard(t *testing.T) {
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
	s1 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-orphan-guard")
	})
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = s1.ShutdownWithOptions(c, false)
	})

	extCli := dialParityCLI(t, ctx, d.SocketPath(), "cli-orphan-guard")
	rec, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-orphan-guard",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerParityHelper$"},
		Env:       []string{"INFERYARD_CORE_PARITY_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Model:     "orphan.gguf",
		Engine:    "llama-cpp",
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatalf("extCli.StartService: %v", err)
	}
	t.Cleanup(func() {
		if p, pErr := os.FindProcess(int(rec.PID)); pErr == nil {
			_ = p.Kill()
		}
	})

	blockPID.Store(rec.PID)
	_, stopErr := extCli.StopService(ctx, "svc-orphan-guard")
	blockPID.Store(0)
	if stopErr == nil {
		t.Fatal("expected identity_unverified error from StopService")
	}
	if n := withMu(&s1.mu, func() int { return len(s1.orphanedServices) }); n != 0 {
		t.Fatalf("expected 0 in-process orphans, got %d", n)
	}

	if _, swErr := s1.claimSweepOn("sw-orphan", LocalNodeID, false); swErr == nil || swErr.Code != "engine_orphaned" {
		t.Fatalf("claimSweepOn with daemon orphan = %+v, want engine_orphaned", swErr)
	}
	if _, _, _, _, stErr := s1.claimStrataTuneSlot(ctx, "tune-orphan", false, nil, nil); stErr == nil || stErr.Code != "engine_orphaned" {
		t.Fatalf("claimStrataTuneSlot with daemon orphan = %+v, want engine_orphaned", stErr)
	}
	dummyEng := EngineAsset{Name: "dummy-venv", Family: "mlx-lm", InstallMode: "managed_venv"}
	dummyResolve := func(UserSettings, *BoundPaths, string, string) (string, bool) { return "", false }
	replaced := &replacedEngineTarget{name: "dummy-venv", dir: filepath.Join(ws, "engines", "dummy-venv")}
	if _, unErr := s1.uninstallManagedDirEngine(dummyEng, "", "", "", "managed_venv_engine", dummyResolve, false, replaced); unErr == nil || unErr.Code != "conflict" || unErr.Details["reason"] != "workspace_busy" {
		t.Fatalf("uninstallManagedDirEngine with daemon orphan = %+v, want workspace_busy", unErr)
	}
	if _, clErr := s1.CleanupOldEngines([]OldEngineCleanupItem{{Name: "dummy-venv"}}); clErr == nil || clErr.Code != "conflict" || clErr.Details["reason"] != "workspace_busy" {
		t.Fatalf("CleanupOldEngines with daemon orphan = %+v, want workspace_busy", clErr)
	}

	if _, discErr := s1.DiscardOrphanService("svc-orphan-guard"); discErr != nil {
		t.Fatalf("DiscardOrphanService: %+v", discErr)
	}
	claim, swErr := s1.claimSweepOn("sw-after-discard", LocalNodeID, false)
	if swErr != nil {
		t.Fatalf("claimSweepOn after discard: %+v", swErr)
	}
	s1.abortClaim(claim)
	jobID, _, jobCancel, jobDone, stErr := s1.claimStrataTuneSlot(ctx, "tune-after-discard", false, nil, nil)
	if stErr != nil {
		t.Fatalf("claimStrataTuneSlot after discard: %+v", stErr)
	}
	s1.releaseStrataTuneClaim(jobID, jobCancel, jobDone)
	if _, unErr := s1.uninstallManagedDirEngine(dummyEng, "", "", "", "managed_venv_engine", dummyResolve, false, replaced); unErr == nil || unErr.Code != "not_found" {
		t.Fatalf("uninstallManagedDirEngine after discard = %+v, want not_found (past orphan guard)", unErr)
	}
}
