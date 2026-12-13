package remotenode

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func TestServicePortStartEnvOverride(t *testing.T) {
	t.Setenv("INFERYARD_SERVICE_PORT_START", "")
	if got := servicePortStart(); got != defaultServicePortStart {
		t.Fatalf("default servicePortStart() = %d, want %d", got, defaultServicePortStart)
	}

	t.Setenv("INFERYARD_SERVICE_PORT_START", "52300")
	if got := servicePortStart(); got != 52300 {
		t.Fatalf("overridden servicePortStart() = %d, want 52300", got)
	}

	for _, bad := range []string{"0", "80", "1023", "65536", "not-a-port"} {
		t.Setenv("INFERYARD_SERVICE_PORT_START", bad)
		if got := servicePortStart(); got != defaultServicePortStart {
			t.Fatalf("invalid INFERYARD_SERVICE_PORT_START=%q gave %d, want %d", bad, got, defaultServicePortStart)
		}
	}
}

func startLocalTestServer(t *testing.T, handler http.Handler) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen 127.0.0.1:0: %v", err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: handler}}
	srv.Start()
	port := ln.Addr().(*net.TCPAddr).Port
	return port, srv.Close
}

func TestWaitForServiceReadyMLXVLMAndLegacyEngines(t *testing.T) {
	// 1. mlx_vlm.server: stays unready while model_ready=false/preload_in_progress=true,
	// then becomes ready and returns loaded_model directly.
	var calls atomic.Int32
	portVLM, closeVLM := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n < 3 {
			_, _ = w.Write([]byte(`{"status":"healthy","model_ready":false,"preload_in_progress":true,"preload_failures":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"healthy","model_ready":true,"preload_in_progress":false,"preload_failures":[],"loaded_model":"/models/Qwen4-MLX"}`))
	}))
	defer closeVLM()

	ready, served, reason := waitForServiceReady(context.Background(), portVLM, func() bool { return true }, 3*time.Second, 15*time.Millisecond)
	if !ready || served != "/models/Qwen4-MLX" || reason != "" || calls.Load() < 3 {
		t.Fatalf("mlx_vlm loading->ready: ready=%v served=%q reason=%q calls=%d", ready, served, reason, calls.Load())
	}

	// 2. mlx_vlm.server preload_failures (slice & map) fails fast with reason prefix.
	for _, body := range []string{
		`{"status":"healthy","model_ready":false,"preload_in_progress":false,"preload_failures":["Out of memory"]}`,
		`{"status":"healthy","model_ready":false,"preload_in_progress":false,"preload_failures":{"/models/q4":"bad weights"}}`,
	} {
		portFail, closeFail := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		start := time.Now()
		rdy, _, rsn := waitForServiceReady(context.Background(), portFail, func() bool { return true }, 5*time.Second, 15*time.Millisecond)
		elapsed := time.Since(start)
		closeFail()
		if rdy || !strings.HasPrefix(rsn, preloadFailureReasonPrefix) || elapsed > 2*time.Second {
			t.Fatalf("expected fast preload_failed for %s, got ready=%v reason=%q elapsed=%v", body, rdy, rsn, elapsed)
		}
	}

	// 3. Existing engines: /health 200 {"status":"ok"} falls through to /v1/models.
	portStd, closeStd := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3-8b"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer closeStd()
	ready, served, reason = waitForServiceReady(context.Background(), portStd, func() bool { return true }, 2*time.Second, 15*time.Millisecond)
	if !ready || served != "qwen3-8b" || reason != "" {
		t.Fatalf("standard /health+/v1/models: ready=%v served=%q reason=%q", ready, served, reason)
	}

	// 4. Existing engines: /health 404 falls back to /v1/models.
	port404, close404 := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"default_model"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer close404()
	ready, served, reason = waitForServiceReady(context.Background(), port404, func() bool { return true }, 2*time.Second, 15*time.Millisecond)
	if !ready || served != "default_model" || reason != "" {
		t.Fatalf("404 /health fallback: ready=%v served=%q reason=%q", ready, served, reason)
	}
}

func TestProbeManagedLifecycleFailsFastOnMLXVLMPreloadFailures(t *testing.T) {
	portFail, closeFail := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "healthy", "model_ready": false, "preload_in_progress": false,
			"preload_failures": []string{"Model architecture qwen4_moe failed to load"},
		})
	}))
	defer closeFail()

	stateDir := t.TempDir()
	var eventsMu sync.Mutex
	var events []remote.ControlV2Frame
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir})
	mgr := newServiceManager(stateDir, receipts, func(f remote.ControlV2Frame) {
		eventsMu.Lock()
		events = append(events, f)
		eventsMu.Unlock()
	})

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), sleepHelperEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep helper: %v", err)
	}
	pid := int64(cmd.Process.Pid)
	ticks, err := proctree.StartTicks(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		t.Fatalf("StartTicks: %v", err)
	}

	svcDir := filepath.Join(stateDir, servicesDirName, "svc-vlm-fail")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(svcDir, "service.json")
	ms := &managedService{
		record: ServiceRecord{
			ServiceID: "svc-vlm-fail", Status: "starting", State: "starting",
			PID: pid, StartTicks: ticks, Port: portFail, Family: "mlx-lm",
		},
		receiptPath: receiptPath,
		cmd:         cmd,
		exited:      make(chan struct{}),
	}
	_ = writeAtomicPrivateJSON(receiptPath, ms.record)
	go mgr.monitorManagedExit(ms)

	start := time.Now()
	mgr.probeManagedLifecycle(context.Background(), ms, 10*time.Second)
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("probeManagedLifecycle did not fail fast: elapsed=%v", elapsed)
	}

	ms.mu.Lock()
	rec := ms.record
	ms.mu.Unlock()
	if rec.Status != "exited" || !rec.Crashed || !strings.Contains(rec.Error, "model_preload_failed") ||
		!strings.Contains(rec.Error, "qwen4_moe failed to load") {
		t.Fatalf("unexpected failed service record: %+v", rec)
	}
	eventsMu.Lock()
	evCount := len(events)
	eventsMu.Unlock()
	if evCount == 0 {
		t.Fatalf("expected EventServiceExited to be emitted on preload failure")
	}
}

func TestWatchAdoptedServiceTerminatesProcessOnPreloadFailure(t *testing.T) {
	portFail, closeFail := startLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "healthy", "model_ready": false, "preload_in_progress": false,
			"preload_failures": []string{"Model architecture qwen4_moe failed to load"},
		})
	}))
	defer closeFail()

	stateDir := t.TempDir()
	exitedCh := make(chan remote.ControlV2Frame, 4)
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir})
	mgr := newServiceManager(stateDir, receipts, func(f remote.ControlV2Frame) {
		if f.Event == remote.EventServiceExited {
			exitedCh <- f
		}
	})
	defer mgr.Close()

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), sleepHelperEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep helper: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		select {
		case <-reaped:
		default:
			_ = cmd.Process.Kill()
			<-reaped
		}
	})

	pid := int64(cmd.Process.Pid)
	ticks, err := proctree.StartTicks(pid)
	if err != nil {
		t.Fatalf("StartTicks: %v", err)
	}

	const serviceID = "svc-adopted-vlm-fail"
	svcDir := filepath.Join(stateDir, servicesDirName, serviceID)
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initial := ServiceRecord{
		ServiceID: serviceID, Status: "starting", State: "starting",
		PID: pid, StartTicks: ticks, Port: portFail, Family: "mlx-lm",
		StartedAt: time.Now().UTC().Format(time.RFC3339), ReadyTimeout: 10,
	}
	if err := writeAtomicPrivateJSON(filepath.Join(svcDir, receiptFileName), initial); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_ = mgr.List()

	select {
	case <-reaped:
	case <-time.After(4 * time.Second):
		t.Fatalf("adopted helper process was not terminated on preload failure")
	}
	select {
	case <-exitedCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("expected EventServiceExited for adopted service on preload failure")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("adopted preload failure did not fail fast: elapsed=%v", elapsed)
	}
	if receipts.isLiveIdentity(pid, ticks) {
		t.Fatalf("adopted helper process %d is still live after preload failure", pid)
	}
	_, rec, err := receipts.readServiceReceipt(serviceID)
	if err != nil {
		t.Fatalf("readServiceReceipt: %v", err)
	}
	if rec.Status != "exited" || !rec.Crashed ||
		!strings.Contains(rec.Error, "model_preload_failed") ||
		!strings.Contains(rec.Error, "qwen4_moe failed to load") {
		t.Fatalf("unexpected adopted failed service record: %+v", rec)
	}
}
