package localnode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func TestAdoptPersistedStartingServicesRaceVLMAndMetadata(t *testing.T) {
	ctx := t.Context()
	stateDir := testStateDir(t)

	var normalReady atomic.Bool
	normalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !normalReady.Load() {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"observed-model","context_length":4096}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer normalSrv.Close()

	var vlmReady atomic.Bool
	vlmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		if vlmReady.Load() {
			_, _ = w.Write([]byte(`{"status":"ok","model_ready":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer vlmSrv.Close()

	d1, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c1, err := Dial(ctx, d1.SocketPath())
	if err != nil {
		_ = d1.Close()
		t.Fatal(err)
	}
	if _, err := c1.RegisterClient(ctx, "adopt-client-1", ClientKindStudio); err != nil {
		_ = c1.Close()
		_ = d1.Close()
		t.Fatal(err)
	}

	pNormal := sleeperParams(t, "svc-adopt-normal", RetentionKeepOnExit, false)
	pNormal.InitialState = ServiceStateStarting
	pNormal.Endpoint = normalSrv.URL
	pNormal.Family = "vllm"
	pNormal.Engine = "vLLM"
	pNormal.ServedModel = "launch-model"
	pNormal.ContextSize = 8192

	pVLM := sleeperParams(t, "svc-adopt-vlm", RetentionKeepOnExit, false)
	pVLM.InitialState = ServiceStateStarting
	pVLM.Endpoint = vlmSrv.URL
	pVLM.Family = "mlx-lm"
	pVLM.Engine = "MLX-LM"
	pVLM.RequireMLXVLM = true

	if _, err := c1.StartService(ctx, pNormal); err != nil {
		_ = c1.Close()
		_ = d1.Close()
		t.Fatal(err)
	}
	if _, err := c1.StartService(ctx, pVLM); err != nil {
		_ = c1.Close()
		_ = d1.Close()
		t.Fatal(err)
	}
	_ = c1.Close()
	if err := d1.Close(); err != nil {
		t.Fatal(err)
	}

	normalReady.Store(true)
	d2, err := Start(Config{
		StateDir:          stateDir,
		AdoptPollInterval: 50 * time.Millisecond,
		ProcessOps: ProcessOps{
			ReadTicks: func(pid int64) (int64, error) {
				time.Sleep(15 * time.Millisecond)
				return proctree.StartTicks(pid)
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d2.Close() })

	c2, err := Dial(ctx, d2.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c2.Close() })
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, sErr := c2.StopService(cleanCtx, "svc-adopt-normal"); sErr != nil {
			t.Errorf("cleanup StopService(svc-adopt-normal): %v", sErr)
		}
		if _, sErr := c2.StopService(cleanCtx, "svc-adopt-vlm"); sErr != nil {
			t.Errorf("cleanup StopService(svc-adopt-vlm): %v", sErr)
		}
	})

	var gotNormal ServiceRecord
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		svcs, lErr := c2.ListServices(ctx)
		if lErr != nil {
			t.Fatal(lErr)
		}
		for _, s := range svcs {
			if s.ServiceID == "svc-adopt-normal" {
				gotNormal = s
			}
			if s.ServiceID == "svc-adopt-vlm" && s.State == ServiceStateRunning {
				t.Fatalf("adopted VLM service marked running without model_ready: %+v", s)
			}
		}
		if gotNormal.State == ServiceStateRunning {
			break
		}
	}
	if gotNormal.State != ServiceStateRunning || gotNormal.ServedModel != "observed-model" || gotNormal.ContextSize != 4096 {
		t.Fatalf("unexpected adopted normal service: %+v", gotNormal)
	}

	vlmReady.Store(true)
	var gotVLM ServiceRecord
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		svcs, lErr := c2.ListServices(ctx)
		if lErr != nil {
			t.Fatal(lErr)
		}
		for _, s := range svcs {
			if s.ServiceID == "svc-adopt-vlm" {
				gotVLM = s
			}
		}
		if gotVLM.State == ServiceStateRunning {
			break
		}
	}
	if gotVLM.State != ServiceStateRunning || !gotVLM.RequireMLXVLM {
		t.Fatalf("unexpected adopted VLM service after model_ready: %+v", gotVLM)
	}
}

func TestWaitDaemonDownWaitsForLockRelease(t *testing.T) {
	stateDir := testStateDir(t)
	sockPath := filepath.Join(stateDir, DefaultSocketName)
	lock, err := AcquireExclusiveLock(filepath.Join(stateDir, DefaultLockName))
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = lock.Close()
		close(released)
	}()
	start := time.Now()
	if err := waitDaemonDown(t.Context(), stateDir, sockPath, 15*time.Millisecond, 2*time.Second); err != nil {
		t.Fatalf("waitDaemonDown failed: %v", err)
	}
	<-released
	if time.Since(start) < 100*time.Millisecond {
		t.Fatalf("waitDaemonDown returned before lock was released: dur=%v", time.Since(start))
	}

	lock2, err := AcquireExclusiveLock(filepath.Join(stateDir, DefaultLockName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock2.Close() }()
	if err := waitDaemonDown(t.Context(), stateDir, sockPath, 15*time.Millisecond, 80*time.Millisecond); err == nil {
		t.Fatalf("expected waitDaemonDown timeout while lock remains held")
	}
}

func TestFailStartingServiceFatalErrTimeoutAndGuards(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	d, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })

	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.RegisterClient(ctx, "studio-ready", ClientKindStudio); err != nil {
		t.Fatal(err)
	}

	fatalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model_ready":false,"preload_failures":["out of memory allocating kv cache"]}`))
	}))
	defer fatalSrv.Close()

	pFatal := sleeperParams(t, "svc-fatal-ready", RetentionKeepOnExit, false)
	pFatal.InitialState = ServiceStateStarting
	pFatal.Endpoint = fatalSrv.URL
	pFatal.Family = "mlx-lm"
	pFatal.RequireMLXVLM = true
	recFatal, err := c.StartService(ctx, pFatal)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-fatal-ready")
	})
	gotFatal := waitForServiceRecord(t, ctx, c, "svc-fatal-ready", func(r ServiceRecord) bool {
		return r.State == ServiceStateExited
	})
	waitProcessGone(t, recFatal.PID, recFatal.StartTicks)
	if !strings.Contains(gotFatal.ExitReason, "out of memory") || gotFatal.ExitAcked {
		t.Fatalf("unexpected fatal readiness record: %+v", gotFatal)
	}

	timeoutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "loading", http.StatusServiceUnavailable)
	}))
	defer timeoutSrv.Close()

	pTimeout := sleeperParams(t, "svc-timeout-ready", RetentionKeepOnExit, false)
	pTimeout.InitialState = ServiceStateStarting
	pTimeout.Endpoint = timeoutSrv.URL
	pTimeout.Family = "vllm"
	pTimeout.ReadyTimeoutMs = 250
	recTimeout, err := c.StartService(ctx, pTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-timeout-ready")
	})
	gotTimeout := waitForServiceRecord(t, ctx, c, "svc-timeout-ready", func(r ServiceRecord) bool {
		return r.State == ServiceStateExited
	})
	waitProcessGone(t, recTimeout.PID, recTimeout.StartTicks)
	if !strings.HasPrefix(gotTimeout.ExitReason, "readiness_timeout") || gotTimeout.ExitAcked {
		t.Fatalf("expected readiness_timeout ExitReason, got: %+v", gotTimeout)
	}

	pGuard := sleeperParams(t, "svc-guard-ready", RetentionKeepOnExit, false)
	pGuard.InitialState = ServiceStateStarting
	recGuard, err := c.StartService(ctx, pGuard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-guard-ready")
	})
	if _, err := c.MarkServiceReady(ctx, "svc-guard-ready", recGuard.PID, recGuard.StartTicks); err != nil {
		t.Fatal(err)
	}
	d.failStartingService("svc-guard-ready", recGuard.PID, recGuard.StartTicks, "late_timeout")
	afterRunning, found, err := d.Store().GetService(ctx, "svc-guard-ready")
	if err != nil || !found || afterRunning.State != ServiceStateRunning || afterRunning.ExitReason != "" {
		t.Fatalf("failStartingService overwrote running service: found=%v rec=%+v err=%v", found, afterRunning, err)
	}
	if _, err := c.StopService(ctx, "svc-guard-ready"); err != nil {
		t.Fatal(err)
	}
	d.failStartingService("svc-guard-ready", recGuard.PID, recGuard.StartTicks, "late_timeout")
	afterStopped, found, err := d.Store().GetService(ctx, "svc-guard-ready")
	if err != nil || !found || afterStopped.State != ServiceStateStopped || afterStopped.ExitReason != "" {
		t.Fatalf("failStartingService overwrote intentional stop: found=%v rec=%+v err=%v", found, afterStopped, err)
	}

	closedReaped := make(chan struct{})
	close(closedReaped)
	now := nowRFC3339()
	reapedRec := ServiceRecord{
		ServiceID: "svc-reaped-guard", OwnerClientID: "studio-ready", OwnerKind: ClientKindStudio,
		Cmd: "/bin/engine", PID: 99999995, StartTicks: 55555, Retention: RetentionKeepOnExit,
		State: ServiceStateStarting, CreatedAt: now, UpdatedAt: now,
	}
	if err := d.Store().UpsertService(ctx, reapedRec); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.services["svc-reaped-guard"] = &managedService{rec: reapedRec, leases: map[string]struct{}{}, reaped: closedReaped}
	d.mu.Unlock()
	d.failStartingService("svc-reaped-guard", 99999995, 55555, "readiness_timeout")
	d.mu.Lock()
	ms := d.services["svc-reaped-guard"]
	stillStarting := ms != nil && !ms.stopping && ms.rec.State == ServiceStateStarting
	delete(d.services, "svc-reaped-guard")
	d.mu.Unlock()
	if !stillStarting {
		t.Fatalf("failStartingService must skip already-reaped service")
	}
}
