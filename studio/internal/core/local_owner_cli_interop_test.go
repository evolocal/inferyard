package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/localnode"
)

func TestLocalOwnerCLIBenchmarkServiceInteropWithStudio(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-cli-interop-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	d, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.9.5",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("localnode.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ws := initTestWorkspace(t)
	svc := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-cli-interop",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.9.5",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})
	svc.postSetupWG.Wait()

	cliClient, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial CLI client: %v", err)
	}
	defer func() { _ = cliClient.Close() }()
	if _, err := cliClient.RegisterClient(ctx, "cli-bench-interop-1", localnode.ClientKindCLI); err != nil {
		t.Fatalf("RegisterClient CLI: %v", err)
	}

	cliPort := freeLocalPort(t)
	rec, err := cliClient.StartService(ctx, localnode.StartServiceParams{
		ServiceID:    "cli-matrix-interop-1",
		Family:       "llama-cpp",
		Engine:       "llama.cpp",
		Cmd:          os.Args[0],
		Args:         []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:          []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention:    localnode.RetentionStopWithOwner,
		AcquireLease: true,
		Endpoint:     fmt.Sprintf("http://127.0.0.1:%d", cliPort),
		Port:         cliPort,
		Model:        "bench-qwen.gguf",
		Origin:       "benchmark",
	})
	if err != nil || rec.PID <= 0 {
		t.Fatalf("CLI StartService: rec=%+v err=%v", rec, err)
	}
	t.Cleanup(func() { _, _ = cliClient.StopService(context.Background(), "cli-matrix-interop-1") })

	if err := svc.localOwner.refreshIfChanged(ctx); err != nil {
		t.Fatalf("refreshIfChanged: %+v", err)
	}

	managed := svc.ManagedServices()
	for _, st := range managed {
		if st.ServiceID == "cli-matrix-interop-1" {
			t.Fatalf("CLI benchmark service must NOT render in Standalone ManagedServices(): %+v", managed)
		}
	}

	exeDir := filepath.Dir(os.Args[0])
	unusedDir := t.TempDir()
	svc.mu.Lock()
	occupied := svc.occupiedPortsLocked()
	portInUse := svc.activePortInUseLocked(cliPort)
	hasActive := svc.hasActiveServicesLocked()
	wsBusy := svc.assetWorkspaceBusyLocked()
	engineActiveByName := svc.isEngineActiveLocked("llama.cpp", registryEntry{engine: EngineAsset{Name: "llama.cpp", Family: "llama-cpp"}})
	engineActiveByPath := svc.isEngineActiveLocked("other-name", registryEntry{path: os.Args[0], engine: EngineAsset{Name: "other-name", Family: "llama-cpp"}})
	engineUnrelated := svc.isEngineActiveLocked("unrelated", registryEntry{path: filepath.Join(unusedDir, "bin"), engine: EngineAsset{Name: "unrelated", Family: "mlx-lm"}})
	dirInUse := svc.isEngineDirInUseLocked(exeDir)
	dirUnused := svc.isEngineDirInUseLocked(unusedDir)
	svc.mu.Unlock()

	if !occupied[cliPort] || !portInUse {
		t.Fatalf("Studio missed CLI benchmark port conflict %d: occupied=%v portInUse=%v", cliPort, occupied, portInUse)
	}
	if !hasActive || !wsBusy {
		t.Fatalf("Studio missed CLI benchmark busy state: hasActive=%v wsBusy=%v", hasActive, wsBusy)
	}
	if !engineActiveByName || !engineActiveByPath || engineUnrelated {
		t.Fatalf("Studio isEngineActiveLocked mismatch: byName=%v byPath=%v unrelated=%v", engineActiveByName, engineActiveByPath, engineUnrelated)
	}
	if !dirInUse || dirUnused {
		t.Fatalf("Studio isEngineDirInUseLocked mismatch: inUse=%v unused=%v", dirInUse, dirUnused)
	}

	if _, err := cliClient.StopService(ctx, "cli-matrix-interop-1"); err != nil {
		t.Fatalf("CLI StopService: %v", err)
	}
	if err := svc.localOwner.refreshIfChanged(ctx); err != nil {
		t.Fatalf("refreshIfChanged after stop: %+v", err)
	}

	svc.mu.Lock()
	stillPort := svc.activePortInUseLocked(cliPort)
	stillActive := svc.hasActiveServicesLocked()
	stillEngine := svc.isEngineActiveLocked("llama.cpp", registryEntry{path: os.Args[0], engine: EngineAsset{Name: "llama.cpp", Family: "llama-cpp"}})
	stillDir := svc.isEngineDirInUseLocked(exeDir)
	svc.mu.Unlock()

	if stillPort || stillActive || stillEngine || stillDir {
		t.Fatalf("Studio state not cleared after CLI stop: port=%v active=%v engine=%v dir=%v", stillPort, stillActive, stillEngine, stillDir)
	}
}

func TestStopAllAndReclaimProtectActivelyCLILeasedService(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	s := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-lease-guard")
	})
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = s.ShutdownWithOptions(c, false)
	})

	studioPort := freeLocalPort(t)
	studioSt := Startup{
		Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		WorkingDirectory: ws, Environment: map[string]string{"INFERYARD_CORE_LOCALOWNER_HELPER": "1"},
		Family: "llama-cpp", EngineName: "llama.cpp", ModelPath: filepath.Join(ws, "models", "studio.gguf"),
		ModelName: "studio.gguf", Local: true, Endpoint: "http://127.0.0.1:" + strconv.Itoa(studioPort),
		ContextSize: 4096, ServiceID: "svc-studio-stop-target",
	}
	if _, err := s.startManagedServiceLocked(studioSt, "studio-stop", "svc-studio-stop-target", 0, ws); err != nil {
		t.Fatalf("start Studio service: %+v", err)
	}

	cli := dialParityCLI(t, ctx, d.SocketPath(), "cli-leased-owner")
	cliPort := freeLocalPort(t)
	cliRec, err := cli.StartService(ctx, localnode.StartServiceParams{
		ServiceID:    "cli-leased-standalone-origin",
		Family:       "llama-cpp",
		Cmd:          os.Args[0],
		Args:         []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:          []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention:    localnode.RetentionStopWithOwner,
		AcquireLease: true,
		Endpoint:     "http://127.0.0.1:" + strconv.Itoa(cliPort),
		Port:         cliPort,
		Model:        "cli-model.gguf",
		Engine:       "llama-cpp",
		Origin:       EngineOriginStandalone,
	})
	if err != nil {
		t.Fatalf("CLI StartService: %v", err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = cli.StopService(c, "cli-leased-standalone-origin")
	})

	if err := s.localOwner.refreshIfChanged(ctx); err != nil {
		t.Fatalf("refreshIfChanged: %+v", err)
	}

	reclaimIDs := withMu(&s.mu, func() []string {
		return s.localOwnerReclaimableIDsLocked(catalog.MemoryPool{}, "")
	})
	if slices.Contains(reclaimIDs, "cli-leased-standalone-origin") {
		t.Fatalf("actively CLI-leased service must not be reclaimable: %v", reclaimIDs)
	}
	if !slices.Contains(reclaimIDs, "svc-studio-stop-target") {
		t.Fatalf("expected Studio standalone service to remain reclaimable: %v", reclaimIDs)
	}

	managed := s.ManagedServices()
	var cliProj, studioProj EngineState
	for _, st := range managed {
		switch st.ServiceID {
		case "cli-leased-standalone-origin":
			cliProj = st
		case "svc-studio-stop-target":
			studioProj = st
		}
	}
	if !cliProj.LeaseProtected {
		t.Fatalf("expected ManagedServices() to project LeaseProtected=true for CLI-leased service: %+v", cliProj)
	}
	if studioProj.LeaseProtected {
		t.Fatalf("expected ManagedServices() to project LeaseProtected=false for Studio service: %+v", studioProj)
	}
	cliMem := 8.0
	cliProj.RuntimeMemoryGB = &cliMem
	studioMem := 2.0
	studioProj.RuntimeMemoryGB = &studioMem
	hwSnap := json.RawMessage(`{"hardware":{"unified_memory":true,"memory_total_bytes":17179869184,"memory_available_bytes":4294967296}}`)
	targetModel := ModelAsset{Name: "big-target.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(6 * catalog.GiB))}
	dual := AssessDualLayerMemory(hwSnap, nil, []EngineState{cliProj, studioProj}, targetModel, "llama-cpp", 4096, nil, nil, "")
	if dual.Live.ManagedUsedGB < 9.9 {
		t.Fatalf("expected ManagedUsedGB to retain CLI-leased + Studio usage (~10 GiB), got %.2f", dual.Live.ManagedUsedGB)
	}
	if slices.Contains(dual.Live.ReclaimableServiceIDs, "cli-leased-standalone-origin") {
		t.Fatalf("AssessDualLayerMemory must exclude CLI-leased service from reclaimable IDs: %v", dual.Live.ReclaimableServiceIDs)
	}
	if !slices.Contains(dual.Live.ReclaimableServiceIDs, "svc-studio-stop-target") {
		t.Fatalf("AssessDualLayerMemory must retain Studio service in reclaimable IDs: %v", dual.Live.ReclaimableServiceIDs)
	}
	cliOnly := AssessDualLayerMemory(hwSnap, nil, []EngineState{cliProj}, targetModel, "llama-cpp", 4096, nil, nil, "")
	if len(cliOnly.Live.ReclaimableServiceIDs) != 0 || cliOnly.Live.ReclaimableGB != 0 || cliOnly.Live.RunnableAfterStop {
		t.Fatalf("CLI-only leased memory must not be marked reclaimable: %+v", cliOnly.Live)
	}

	if err := s.ReclaimManagedServiceAndWait(ctx, "cli-leased-standalone-origin"); err != nil {
		t.Fatalf("ReclaimManagedServiceAndWait(cli): %+v", err)
	}
	if rec, ok, gErr := d.Store().GetService(ctx, "cli-leased-standalone-origin"); gErr != nil || !ok || rec.State != localnode.ServiceStateRunning || rec.PID != cliRec.PID {
		t.Fatalf("ReclaimManagedServiceAndWait must not stop actively CLI-leased service: ok=%v rec=%+v err=%v", ok, rec, gErr)
	}

	if err := s.StopAllLocalOwnedServices(ctx); err != nil {
		t.Fatalf("StopAllLocalOwnedServices: %+v", err)
	}
	if rec, ok, gErr := d.Store().GetService(ctx, "svc-studio-stop-target"); gErr != nil || !ok || rec.State != localnode.ServiceStateStopped {
		t.Fatalf("Studio service should be stopped: ok=%v rec=%+v err=%v", ok, rec, gErr)
	}
	if rec, ok, gErr := d.Store().GetService(ctx, "cli-leased-standalone-origin"); gErr != nil || !ok || rec.State != localnode.ServiceStateRunning || rec.PID != cliRec.PID {
		t.Fatalf("actively CLI-leased service must survive StopAllLocalOwnedServices: ok=%v rec=%+v err=%v", ok, rec, gErr)
	}

	if _, err := cli.ClientDisconnect(ctx, "cli-leased-owner", true); err != nil {
		t.Fatalf("cli disconnect: %v", err)
	}
	if rec, ok, gErr := d.Store().GetService(ctx, "cli-leased-standalone-origin"); gErr != nil || !ok || rec.State != localnode.ServiceStateStopped {
		t.Fatalf("CLI service should stop after owner disconnect: ok=%v rec=%+v err=%v", ok, rec, gErr)
	}
}
