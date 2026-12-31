package pages

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/localnode"
	"inferyard/studio/internal/core"
)

func TestPagesMemoryRescueHelperSleeper(_ *testing.T) {
	if os.Getenv("INFERYARD_PAGES_RESCUE_CLI_HELPER") != "1" {
		return
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

func TestMemoryRescueProtectsActivelyCLILeasedService(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "pages-rescue-ln-*")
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

	ws := t.TempDir()
	for _, sub := range []string{"models", "engines", "logs", "reports", "results"} {
		if err := os.MkdirAll(filepath.Join(ws, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := core.New(ctx, core.Options{
		SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
		LocalNode: &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-pages-rescue",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.9.5",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		},
	})
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_ = svc.ShutdownWithOptions(c, false)
	})

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cliPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial CLI: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := cli.RegisterClient(ctx, "cli-rescue-owner", localnode.ClientKindCLI); err != nil {
		t.Fatalf("RegisterClient CLI: %v", err)
	}
	cliRec, err := cli.StartService(ctx, localnode.StartServiceParams{
		ServiceID:    "leased-cli",
		Family:       "llama-cpp",
		Cmd:          os.Args[0],
		Args:         []string{"-test.run=^TestPagesMemoryRescueHelperSleeper$"},
		Env:          []string{"INFERYARD_PAGES_RESCUE_CLI_HELPER=1"},
		Retention:    localnode.RetentionStopWithOwner,
		AcquireLease: true,
		Endpoint:     "http://127.0.0.1:" + strconv.Itoa(cliPort),
		Port:         cliPort,
		Model:        "leased.gguf",
		Engine:       "llama-cpp",
		Origin:       core.EngineOriginStandalone,
	})
	if err != nil {
		t.Fatalf("CLI StartService: %v", err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = cli.StopService(c, "leased-cli")
	})

	managed := svc.ManagedServices()
	if !slices.ContainsFunc(managed, func(st core.EngineState) bool {
		return st.ServiceID == "leased-cli" && st.LeaseProtected
	}) {
		t.Fatalf("expected leased-cli projected with LeaseProtected=true, got %+v", managed)
	}

	s := readyState("models")
	s.ctx = ctx
	s.service = svc
	s.managedServices = managed
	cliMem := 8.0
	for i := range s.managedServices {
		if s.managedServices[i].ServiceID == "leased-cli" {
			s.managedServices[i].RuntimeMemoryGB = &cliMem
		}
	}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"unified_memory":true,"memory_total_bytes":17179869184,"memory_available_bytes":4294967296}}`)
	targetSize := int64(6 * catalog.GiB)
	target := core.ModelAsset{Name: "target.gguf", Format: "gguf", Available: true, SizeBytes: &targetSize}

	assess := s.assessDualLayerMemoryFor(target, "llama.cpp", 4096, nil, nil, "")
	if slices.Contains(assess.Live.ReclaimableServiceIDs, "leased-cli") {
		t.Fatalf("assessDualLayerMemoryFor included CLI-leased service: %+v", assess.Live)
	}

	s.device.Snapshot = nil
	s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 16, AvailableGB: 14, UsedGB: 8, RemainingGB: 6}
	fallback := s.assessDualLayerMemoryFor(target, "llama.cpp", 4096, nil, nil, "")
	if slices.Contains(fallback.Live.ReclaimableServiceIDs, "leased-cli") || fallback.Live.ReclaimableGB != 0 {
		t.Fatalf("fallback assessDualLayerMemoryFor included CLI-leased service: %+v", fallback.Live)
	}

	s.reclaimRunningServicesForLaunch([]string{"leased-cli"})
	deadline := time.Now().Add(5 * time.Second)
	for s.busy && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	rec, ok, gErr := d.Store().GetService(ctx, "leased-cli")
	if gErr != nil || !ok || rec.State != localnode.ServiceStateRunning || rec.PID != cliRec.PID {
		t.Fatalf("memory rescue stopped actively CLI-leased service: ok=%v rec=%+v err=%v", ok, rec, gErr)
	}

	if err := svc.StopManagedServiceAndWait(ctx, "leased-cli"); err != nil {
		t.Fatalf("explicit StopManagedServiceAndWait should remain intact: %+v", err)
	}
	recAfter, ok, gErr := d.Store().GetService(ctx, "leased-cli")
	if gErr != nil || !ok || recAfter.State != localnode.ServiceStateStopped {
		t.Fatalf("explicit stop failed to stop service: ok=%v rec=%+v err=%v", ok, recAfter, gErr)
	}
}
