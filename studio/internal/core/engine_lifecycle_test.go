package core

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/supervisor/proctree"
)

func TestEngineLifecycleStartStopAndCrashNotice(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	ws := initTestWorkspace(t)
	port := freePort(t)
	bin, err := os.Executable()
	must(t, err)
	candDir := filepath.Join(ws, "candidates", "c1")
	writeTestCandidate(t, candDir, bin, []string{"--port", strconv.Itoa(port), "--host", "127.0.0.1"})

	s := newTestService(t, ws)
	st, apiErr := s.StartEngine(candDir)
	if apiErr != nil {
		t.Fatalf("StartEngine: %+v details=%+v lims=%+v", apiErr, apiErr.Details, apiErr.Limitations)
	}
	if st.State != "starting" && st.State != "running" {
		t.Fatalf("unexpected initial state: %+v", st)
	}
	pollUntilCond(t, 8*time.Second, func() bool { return s.Engine().State == "running" })
	running := s.Engine()
	if running.Pid <= 0 || running.StartTicks <= 0 || running.Port != port {
		t.Fatalf("expected live identity & port %d, got %+v", port, running)
	}

	// Verify endpoint probe against running helper.
	probe := TestServiceEndpoint(t.Context(), running.Endpoint+"/v1", "test")
	if !probe.OK || probe.Reply != "OK" {
		t.Fatalf("TestServiceEndpoint failed: %+v", probe)
	}

	stopped, apiErr := s.StopEngine()
	if apiErr != nil {
		t.Fatalf("StopEngine: %+v", apiErr)
	}
	if stopped.State != "stopping" && stopped.State != "stopped" {
		t.Fatalf("unexpected stop state: %+v", stopped)
	}
	pollUntilCond(t, 8*time.Second, func() bool { return s.Engine().State == "stopped" })

	// Start a standalone helper and trigger an unexpected OOM crash to verify exit notice + hint.
	port2 := freePort(t)
	startup := Startup{
		Path: bin, Args: []string{"--port", strconv.Itoa(port2), "--host", "127.0.0.1"},
		Kind: "direct_process", Family: "llama-cpp", Endpoint: "http://127.0.0.1:" + strconv.Itoa(port2),
		ModelName: "qwen.gguf", EngineName: "llama-cpp", ServiceID: ServiceIDFor("qwen.gguf", "llama-cpp"),
		ContextSize: 4096,
	}
	st2, apiErr := s.startManagedServiceLocked(startup, "qwen-llama", startup.ServiceID, 0, ws)
	if apiErr != nil {
		t.Fatalf("startManagedServiceLocked: %+v", apiErr)
	}
	pollUntilCond(t, 8*time.Second, func() bool {
		cur, ok := s.ManagedService(st2.ServiceID)
		return ok && cur.State == "running"
	})
	resp, err := http.Get(startup.Endpoint + "/crash?msg=CUDA+out+of+memory+allocating+tensor")
	must(t, err)
	_ = resp.Body.Close()

	pollUntilCond(t, 8*time.Second, func() bool { return len(s.ExitedServiceNotices()) > 0 })
	notices := s.ExitedServiceNotices()
	if notices[0].Hint != ExitHintOOM {
		t.Fatalf("expected OOM exit hint, got %+v", notices[0])
	}
	must(t, s.DismissExitedServiceNoticeByID(notices[0].ID))
	if len(s.ExitedServiceNotices()) != 0 {
		t.Fatalf("expected notice dismissed")
	}
}

func TestValidateStartupSecurityInvariants(t *testing.T) {
	bin, err := os.Executable()
	must(t, err)
	dir := t.TempDir()

	// Reject non-loopback bind without LANAccess.
	if _, _, apiErr := validateStartup(Startup{Path: bin, Args: []string{"--host", "0.0.0.0", "--port", "8080"}}); apiErr == nil || apiErr.Code != "engine_host_not_loopback" {
		t.Fatalf("expected loopback rejection, got %+v", apiErr)
	}
	// Allow 0.0.0.0 when LANAccess is explicitly set.
	if host, port, apiErr := validateStartup(Startup{Path: bin, Args: []string{"--host", "0.0.0.0", "--port", "8080"}, LANAccess: true}); apiErr != nil || host != "0.0.0.0" || port != 8080 {
		t.Fatalf("expected LAN bind allowed, got host=%q port=%d err=%+v", host, port, apiErr)
	}
	// Reject credentials in args.
	for _, badArgs := range [][]string{
		{"--host", "127.0.0.1", "--port", "8080", "--api-key", "secret"},
		{"--host", "127.0.0.1", "--port", "8080", "--hf-token=hf_abc"},
		{"--host", "127.0.0.1", "--port", "8080", "https://user:pass@example.com"},
	} {
		if _, _, apiErr := validateStartup(Startup{Path: bin, Args: badArgs}); apiErr == nil || apiErr.Code != "engine_credentials_forbidden" {
			t.Fatalf("expected credentials forbidden for %v, got %+v", badArgs, apiErr)
		}
	}
	// Reject invalid working dir or HOME override for local engines.
	if _, _, apiErr := validateStartup(Startup{
		Path: bin, Kind: "direct_process", Local: true, Endpoint: "http://127.0.0.1:8080",
		Args: []string{"--host", "127.0.0.1", "--port", "8080"}, WorkingDirectory: dir,
		Environment: map[string]string{"HOME": "/tmp/spoofed"},
	}); apiErr == nil || apiErr.Code != "engine_environment_invalid" {
		t.Fatalf("expected env invalid for spoofed HOME, got %+v", apiErr)
	}
}

func TestOrphanOwnerDetectionAndIdentityGuard(t *testing.T) {
	ws := initTestWorkspace(t)
	// Seed a corrupt legacy engine-owners JSON file to verify read-only recovery notice.
	mustWriteFile(t, filepath.Join(ws, "engine-owners", "svc-corrupt.json"), []byte("{bad json"), 0o600)
	s := newTestService(t, ws)
	if len(s.ManagedServices()) == 0 {
		t.Fatalf("expected corrupt owner surfaced as orphaned service")
	}
	foundOrphan := false
	for _, svc := range s.ManagedServices() {
		if svc.State == "orphaned" && svc.Error != nil && svc.Error.Code == "engine_owner_invalid" {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("expected engine_owner_invalid orphan, got %+v", s.ManagedServices())
	}

	// Verify PID start-ticks mismatch refuses to signal reused PID.
	signaled := false
	ws2 := initTestWorkspace(t)
	s2 := newTestService(t, ws2, func(o *Options) {
		o.ProcessStartTicks = func(pid int64) (int64, error) { return 999999, nil }
		o.SignalProcess = func(pid int64, sig os.Signal) error { signaled = true; return nil }
	})
	same, err := s2.sameEngineProcess(proctree.Identity{PID: int64(os.Getpid()), StartTicks: 12345})
	must(t, err)
	if same {
		t.Fatal("expected start ticks mismatch to report different process")
	}
	owner := engineOwner{PID: int64(os.Getpid()), StartTicks: 12345}
	must(t, s2.signalEngineTreeMode(&owner, engineOwnerRef{}, os.Interrupt, false))
	if signaled {
		t.Fatal("must never signal process whose start ticks do not match")
	}
}

func TestMultiServiceKeepOnShutdownAndAdoption(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	ws := initTestWorkspace(t)
	port := freePort(t)
	bin, err := os.Executable()
	must(t, err)
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	rawSettings, _ := json.Marshal(UserSettings{WorkspaceRoot: ptr(ws), KeepServicesOnQuit: ptr(true)})
	mustWriteFile(t, settingsPath, rawSettings, 0o600)

	s1, err := New(t.Context(), Options{SettingsPath: settingsPath, EngineStartTimeout: 3 * time.Second})
	must(t, err)
	svcID := ServiceIDFor("m1.gguf", "llama-cpp")
	startup := Startup{
		Path: bin, Args: []string{"--port", strconv.Itoa(port), "--host", "127.0.0.1"},
		Kind: "direct_process", Family: "llama-cpp", Endpoint: "http://127.0.0.1:" + strconv.Itoa(port),
		ModelName: "m1.gguf", EngineName: "llama-cpp", ServiceID: svcID, ContextSize: 4096,
	}
	_, apiErr := s1.startManagedServiceLocked(startup, "m1-llama", svcID, 0, ws)
	if apiErr != nil {
		t.Fatalf("startManagedServiceLocked: %+v", apiErr)
	}
	pollUntilCond(t, 8*time.Second, func() bool {
		st, ok := s1.ManagedService(svcID)
		return ok && st.State == "running"
	})
	pid := s1.ManagedServices()[0].Pid

	// Shutdown with keepServicesOnQuit=true detaches instead of killing the engine.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	must(t, s1.Shutdown(ctx))

	// A new Service pointing at the same workspace should adopt the detached running service.
	s2, err := New(t.Context(), Options{SettingsPath: settingsPath, EngineStartTimeout: 3 * time.Second})
	must(t, err)
	defer func() {
		c, k := context.WithTimeout(context.Background(), 10*time.Second)
		defer k()
		_ = s2.ShutdownWithOptions(c, true)
	}()
	pollUntilCond(t, 5*time.Second, func() bool {
		st, ok := s2.ManagedService(svcID)
		return ok && st.State == "running" && st.Pid == pid && st.Adopted
	})
	if stopErr := s2.StopManagedServiceAndWait(t.Context(), svcID); stopErr != nil {
		t.Fatalf("StopManagedServiceAndWait: %+v", stopErr)
	}
	if strings.TrimSpace(detectServiceExitHint([]string{"address already in use"})) != ExitHintPortInUse {
		t.Fatal("expected ExitHintPortInUse")
	}
}

func TestRunEngineCheckOptsDistinguishesCancelAndTimeout(t *testing.T) {
	if legacyEngineCheckTimeout <= 60*time.Second {
		t.Fatalf("legacyEngineCheckTimeout (%v) must exceed inner version query timeout (60s)", legacyEngineCheckTimeout)
	}

	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, apiErr := runEngineCheckOpts(cancelCtx, func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return nil, nil
	}, engines.CheckOptions{}); apiErr == nil || apiErr.Code != "cancelled" {
		t.Fatalf("expected cancelled on pre-canceled ctx, got %+v", apiErr)
	}

	if _, apiErr := runEngineCheckOpts(t.Context(), func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return nil, context.DeadlineExceeded
	}, engines.CheckOptions{}); apiErr == nil || apiErr.Code != "engine_check_error" {
		t.Fatalf("expected engine_check_error on deadline exceeded, got %+v", apiErr)
	}

	expiredCtx, expireCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer expireCancel()
	if _, apiErr := runEngineCheckOpts(expiredCtx, func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return nil, nil
	}, engines.CheckOptions{}); apiErr == nil || apiErr.Code != "engine_check_error" {
		t.Fatalf("expected engine_check_error on expired deadline ctx, got %+v", apiErr)
	}
}
