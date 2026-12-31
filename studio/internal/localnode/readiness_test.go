package localnode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
