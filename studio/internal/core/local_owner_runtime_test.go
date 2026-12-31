package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/localnode"
)

func TestLocalOwnerWatcherCrossSessionShutdownBusyUpgradeAndRouting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-core-rt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	d, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.0.79",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ws := initTestWorkspace(t)
	s1 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-s1",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.0.79",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})

	var nativeEnabled atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/responses":
			if !nativeEnabled.Load() {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"id":"resp_nat","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"native"}]}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"bridged"},"finish_reason":"stop"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upPort := portFromEndpoint(upstream.URL)

	gw, err := StartLocalGateway(s1, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close(context.Background()) })

	subCh, unsub, cur := s1.SubscribeRuntime()
	defer unsub()

	prevStudioCli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prevStudioCli.Close() })
	if _, err := prevStudioCli.RegisterClient(ctx, "studio-prev", localnode.ClientKindStudio); err != nil {
		t.Fatal(err)
	}
	recA, err := prevStudioCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-cross-a",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  upstream.URL,
		Port:      upPort,
		Model:     "model-a",
		Engine:    "llama-cpp",
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	extCli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = extCli.Close() })
	if _, err := extCli.RegisterClient(ctx, "cli-ext-rt", localnode.ClientKindCLI); err != nil {
		t.Fatal(err)
	}
	sawWatcherEvent := false
	for deadline := time.Now().Add(3 * time.Second); !sawWatcherEvent && time.Now().Before(deadline); {
		events, _, next := s1.Bus.After(cur)
		cur = next
		for _, ev := range events {
			if ev.Type == "services.state" && strings.Contains(string(ev.Data), `"local_owner"`) {
				sawWatcherEvent = true
				break
			}
		}
		if sawWatcherEvent {
			break
		}
		select {
		case <-subCh:
		case <-time.After(time.Until(deadline)):
		}
	}
	if !sawWatcherEvent {
		t.Fatal("background localOwner watcher did not publish services.state event")
	}

	if pids := s1.managedPIDsOnPort(upPort); !slices.Contains(pids, int(recA.PID)) {
		t.Fatalf("managedPIDsOnPort(%d) = %v, missing daemon pid %d", upPort, pids, recA.PID)
	}

	reqBody := `{"model":"model-a","input":"hi"}`
	resp1, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/v1/responses", gw.Port()), "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	var doc1 map[string]any
	_ = json.NewDecoder(resp1.Body).Decode(&doc1)
	_ = resp1.Body.Close()
	if doc1["id"] == "resp_nat" {
		t.Fatalf("expected bridged response before native enabled, got %+v", doc1)
	}
	nativeEnabled.Store(true)
	if _, err := extCli.StopService(ctx, "svc-cross-a"); err != nil {
		t.Fatal(err)
	}
	recA, err = prevStudioCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-cross-a",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  upstream.URL,
		Port:      upPort,
		Model:     "model-a",
		Engine:    "llama-cpp",
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = prevStudioCli.ClientDisconnect(ctx, "studio-prev", false)
	if _, _, err := s1.ReadNodeRuntime(LocalNodeID); err != nil {
		t.Fatalf("ReadNodeRuntime after same-endpoint restart: %v", err)
	}
	resp2, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/v1/responses", gw.Port()), "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	var doc2 map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&doc2)
	_ = resp2.Body.Close()
	if doc2["id"] != "resp_nat" {
		t.Fatalf("expected native response after foreground ReadNodeRuntime sync, got %+v", doc2)
	}
	origProbePort := probePortFunc
	var probedPort int
	var probedExclude []int
	probePortFunc = func(_ context.Context, port int, excludePIDs []int) ExternalConnProbe {
		probedPort, probedExclude = port, slices.Clone(excludePIDs)
		return ExternalConnProbe{Status: ExclusivityExternal, Port: port, ExcludePIDs: slices.Clone(excludePIDs)}
	}
	probe := s1.ProbeServiceConnections(ctx, "svc-cross-a")
	probePortFunc = origProbePort
	if probe.Status != ExclusivityExternal || probedPort != upPort || !slices.Contains(probedExclude, int(recA.PID)) {
		t.Fatalf("ProbeServiceConnections(svc-cross-a) = %+v (port=%d exclude=%v), want port=%d pid=%d", probe, probedPort, probedExclude, upPort, recA.PID)
	}

	fakeDaemonBin := filepath.Join(t.TempDir(), "inferyardd")
	if err := os.WriteFile(fakeDaemonBin, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := connectLocalOwner(ctx, &localnode.DialConfig{
		StateDir:           stateDir,
		SocketPath:         d.SocketPath(),
		DaemonBinary:       fakeDaemonBin,
		ExpectedVersion:    "0.0.80",
		MinProtocolVersion: localnode.CurrentProtocolVersion + 1,
	}); !errors.Is(err, localnode.ErrProtocolMismatch) {
		t.Fatalf("incompatible protocol must still fail closed, got %v", err)
	}
	busyBridge, err := connectLocalOwner(ctx, &localnode.DialConfig{
		StateDir:           stateDir,
		SocketPath:         d.SocketPath(),
		DaemonBinary:       fakeDaemonBin,
		ClientID:           "studio-s2-upgrade",
		ClientKind:         localnode.ClientKindStudio,
		ExpectedVersion:    "0.0.80",
		MinProtocolVersion: localnode.CurrentProtocolVersion,
	})
	if err != nil {
		t.Fatalf("busy older compatible daemon should connect cleanly during upgrade, got %v", err)
	}
	if busyBridge.dialCfg.ExpectedVersion != "0.0.80" || busyBridge.fallbackPID <= 0 {
		t.Fatalf("expected busy fallback to preserve ExpectedVersion and pin daemon PID, got cfg=%+v fbPID=%d", busyBridge.dialCfg, busyBridge.fallbackPID)
	}
	if eff := busyBridge.effectiveDialConfig(localnode.PingResult{PID: busyBridge.fallbackPID + 1, StartTicks: busyBridge.fallbackTicks}); eff.ExpectedVersion != "0.0.80" {
		t.Fatalf("replacement daemon should restore ExpectedVersion=0.0.80, got %+v", eff)
	}
	_ = busyBridge.disconnect(ctx, false)

	recLeased, apiErr := s1.StartLocalOwnedService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-leased-b",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	if _, err := extCli.AcquireLease(ctx, "svc-leased-b"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = extCli.StopService(c, "svc-leased-b")
	})
	recCLIUnleased, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-cli-keep",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = extCli.StopService(c, "svc-cli-keep")
	})

	if err := s1.ShutdownWithOptions(ctx, true); err != nil {
		t.Fatalf("ShutdownWithOptions(stop=true): %v", err)
	}
	svcsAfterQuit, err := extCli.ListServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range svcsAfterQuit {
		if r.ServiceID == "svc-cross-a" && (r.State == localnode.ServiceStateRunning || r.State == localnode.ServiceStateStarting) {
			t.Fatalf("cross-session service without external lease survived Stop All & Quit: %+v", r)
		}
		if r.ServiceID == "svc-leased-b" && r.State != localnode.ServiceStateRunning {
			t.Fatalf("externally leased service %d should stay running across Studio quit: %+v", recLeased.PID, r)
		}
		if r.ServiceID == "svc-cli-keep" && r.State != localnode.ServiceStateRunning {
			t.Fatalf("cli-owned keep_on_exit service %d should stay running across Studio quit: %+v", recCLIUnleased.PID, r)
		}
	}

	if _, err := extCli.StopService(ctx, "svc-leased-b"); err != nil {
		t.Fatalf("stop svc-leased-b: %v", err)
	}
	if _, err := extCli.StopService(ctx, "svc-cli-keep"); err != nil {
		t.Fatalf("stop svc-cli-keep: %v", err)
	}

	s3 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-s3",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.0.79",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})
	t.Cleanup(func() { _ = s3.ShutdownWithOptions(context.Background(), false) })

	recC, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-interfere-c",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, closeErr := s3.CloseInterferenceProcess(ctx, platforms.ProcessCloseRequest{
		Name:    "helper",
		Targets: []platforms.ProcessCloseTarget{{PID: int(recC.PID), StartTicks: recC.StartTicks}},
	})
	if closeErr != nil || res.Status != "closed" || !slices.Contains(res.ClosedPIDs, int(recC.PID)) {
		t.Fatalf("CloseInterferenceProcess failed for daemon service: res=%+v err=%+v", res, closeErr)
	}
	if _, ok := s3.ManagedService("svc-interfere-c"); ok {
		t.Fatalf("svc-interfere-c still active after CloseInterferenceProcess")
	}

	if _, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-sweep-d",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	}); err != nil {
		t.Fatal(err)
	}
	s3.withLock(func() { s3.activeSweep, s3.activeSweepNode = "sw-1", LocalNodeID })
	if swErr := s3.stopActiveServicesAndWait(ctx, "sw-1"); swErr != nil {
		t.Fatalf("stopActiveServicesAndWait(sw-1): %+v", swErr)
	}
	s3.withLock(func() { s3.activeSweep, s3.activeSweepNode = "", "" })
	if _, ok := s3.ManagedService("svc-sweep-d"); ok {
		t.Fatalf("svc-sweep-d survived sweep stopActiveServicesAndWait")
	}

	if _, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-stop-eng-e",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	}); err != nil {
		t.Fatal(err)
	}
	if _, stErr := s3.StopEngine(); stErr != nil {
		t.Fatalf("StopEngine() failed for daemon-owned service: %+v", stErr)
	}
	if _, ok := s3.ManagedService("svc-stop-eng-e"); ok {
		t.Fatalf("svc-stop-eng-e survived StopEngine()")
	}
}
