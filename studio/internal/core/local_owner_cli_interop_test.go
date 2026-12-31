package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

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
