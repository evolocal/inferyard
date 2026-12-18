package localnode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestResolveStartServiceFamilyAndFastStartEnvDefaults(t *testing.T) {
	cases := []struct {
		name   string
		params StartServiceParams
		want   string
	}{
		{name: "explicit family wins", params: StartServiceParams{Family: "vllm", Cmd: "/bin/llama-server"}, want: "vllm"},
		{name: "llama-server binary", params: StartServiceParams{Cmd: "/opt/bin/llama-server", Args: []string{"-m", "model.gguf"}}, want: "llama-cpp"},
		{name: "mlx_lm python module", params: StartServiceParams{Cmd: "/venv/bin/python", Args: []string{"-m", "mlx_lm.server", "--model", "m"}}, want: "mlx-lm"},
		{name: "mlx_vlm python module", params: StartServiceParams{Cmd: "/venv/bin/python3", Args: []string{"-m", "mlx_vlm.server"}}, want: "mlx-lm"},
		{name: "omlx python module", params: StartServiceParams{Cmd: "python", Args: []string{"-m", "omlx.cli", "serve"}}, want: "omlx"},
		{name: "vllm python module", params: StartServiceParams{Cmd: "python", Args: []string{"-m", "vllm.entrypoints.openai.api_server"}}, want: "vllm"},
		{name: "polystrata engine arg", params: StartServiceParams{Cmd: "python", Args: []string{"/opt/server.py", "--engine", "strata"}}, want: "polystrata"},
		{name: "polystrata script name", params: StartServiceParams{Cmd: "python", Args: []string{"/opt/polystrata_server.py"}}, want: "polystrata"},
		{name: "generic binary untouched", params: StartServiceParams{Cmd: "/usr/bin/echo", Args: []string{"hello"}}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveStartServiceFamily(tc.params); got != tc.want {
				t.Fatalf("resolveStartServiceFamily(%+v) = %q, want %q", tc.params, got, tc.want)
			}
		})
	}

	dir := shortTempDir(t)
	d, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	c := mustDial(t, d.SocketPath())
	if _, err := c.RegisterClient(ctx, "cli-fastenv", ClientKindCLI); err != nil {
		t.Fatalf("register: %v", err)
	}

	// 1. Unset defaults are populated for explicit Family.
	t.Setenv("LLAMA_ARG_FIT", "")
	dump1 := filepath.Join(t.TempDir(), "env-llama-default.txt")
	p1 := helperStartParams(t, "svc-llama-default", RetentionKeepOnExit, false)
	p1.Family = "llama-cpp"
	p1.Env = append(p1.Env, "HELPER_ENV_DUMP_FILE="+dump1)
	svc1, err := c.StartService(ctx, p1)
	if err != nil {
		t.Fatalf("start svc-llama-default: %v", err)
	}
	cleanupProcess(t, svc1.PID, svc1.StartTicks)
	env1 := waitReadFile(t, dump1)
	if !strings.Contains(env1, "LLAMA_ARG_FIT=off") {
		t.Fatalf("expected LLAMA_ARG_FIT=off in child env, got:\n%s", env1)
	}
	_, _ = c.StopService(ctx, "svc-llama-default")
	waitProcessGone(t, svc1.PID, svc1.StartTicks, 3*time.Second)

	// 2. Explicit params.Env and parent overrides win, while secrets remain scrubbed.
	t.Setenv("HF_HUB_OFFLINE", "0")
	t.Setenv("HF_TOKEN", "hf_must_be_scrubbed")
	dump2 := filepath.Join(t.TempDir(), "env-mlx-override.txt")
	p2 := helperStartParams(t, "svc-mlx-override", RetentionKeepOnExit, false)
	p2.Family = "mlx-lm"
	p2.Env = append(p2.Env,
		"HELPER_ENV_DUMP_FILE="+dump2,
		"HF_HUB_DISABLE_TELEMETRY=0",
	)
	svc2, err := c.StartService(ctx, p2)
	if err != nil {
		t.Fatalf("start svc-mlx-override: %v", err)
	}
	cleanupProcess(t, svc2.PID, svc2.StartTicks)
	env2 := waitReadFile(t, dump2)
	for _, want := range []string{
		"HF_HUB_OFFLINE=0",
		"HF_HUB_DISABLE_TELEMETRY=0",
		"TRANSFORMERS_OFFLINE=1",
	} {
		if !strings.Contains(env2, want) {
			t.Fatalf("missing %q in child env:\n%s", want, env2)
		}
	}
	if strings.Contains(env2, "HF_TOKEN=") || strings.Contains(env2, "hf_must_be_scrubbed") {
		t.Fatalf("secret HF_TOKEN leaked into child env:\n%s", env2)
	}
	_, _ = c.StopService(ctx, "svc-mlx-override")
	waitProcessGone(t, svc2.PID, svc2.StartTicks, 3*time.Second)
}

func TestHandleDisconnectStopsMultipleServicesInParallelDeterministicOrder(t *testing.T) {
	const totalServices = 3
	var mu sync.Mutex
	signaledPIDs := make(map[int64]struct{})
	allEntered := make(chan struct{})
	var barrierReleased atomic.Bool

	dir := shortTempDir(t)
	d, err := Start(Config{
		StateDir: dir,
		ProcessOps: ProcessOps{
			Signal: func(pid int64, sig os.Signal) error {
				if sig == syscall.SIGTERM {
					mu.Lock()
					signaledPIDs[pid] = struct{}{}
					if len(signaledPIDs) == totalServices && !barrierReleased.Swap(true) {
						close(allEntered)
					}
					mu.Unlock()
					// Wait until all 3 services enter Signal concurrently (fails barrier if serial).
					select {
					case <-allEntered:
					case <-time.After(1200 * time.Millisecond):
					}
				}
				return proctree.SignalPID(pid, sig)
			},
		},
	})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	studio := mustDial(t, d.SocketPath())
	if _, err := studio.RegisterClient(ctx, "studio-parallel", ClientKindStudio); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Start in unsorted order to verify deterministic sorted StoppedServiceIDs output.
	startOrder := []string{"svc-c", "svc-a", "svc-b"}
	var records []ServiceRecord
	for _, id := range startOrder {
		rec, err := studio.StartService(ctx, helperStartParams(t, id, RetentionStopWithOwner, true))
		if err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
		cleanupProcess(t, rec.PID, rec.StartTicks)
		records = append(records, rec)
	}

	disc, err := studio.ClientDisconnect(ctx, "studio-parallel", true)
	if err != nil {
		t.Fatalf("ClientDisconnect: %v", err)
	}
	if !barrierReleased.Load() {
		t.Fatal("expected all 3 services to be signaled in parallel during handleDisconnect")
	}
	wantSorted := []string{"svc-a", "svc-b", "svc-c"}
	if !slices.Equal(disc.StoppedServiceIDs, wantSorted) {
		t.Fatalf("StoppedServiceIDs = %v, want deterministic sorted %v", disc.StoppedServiceIDs, wantSorted)
	}
	if len(disc.FailedServices) != 0 {
		t.Fatalf("unexpected failed services: %+v", disc.FailedServices)
	}
	for _, rec := range records {
		waitProcessGone(t, rec.PID, rec.StartTicks, 3*time.Second)
	}
}

func TestVerifyAndStopWakesImmediatelyOnReapedChannel(t *testing.T) {
	reaped := make(chan struct{})
	var sigs []os.Signal
	var mu sync.Mutex
	ops := ProcessOps{
		GracefulWait: 2 * time.Second,
		ReadTicks: func(pid int64) (int64, error) {
			return 5555, nil
		},
		Signal: func(pid int64, sig os.Signal) error {
			mu.Lock()
			sigs = append(sigs, sig)
			mu.Unlock()
			if sig == syscall.SIGTERM {
				go func() {
					time.Sleep(10 * time.Millisecond)
					close(reaped)
				}()
			}
			return nil
		},
	}

	start := time.Now()
	if err := VerifyAndStop(ops, 9001, 5555, reaped); err != nil {
		t.Fatalf("VerifyAndStop: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("expected immediate wake on reaped channel, took %v", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sigs) != 1 || sigs[0] != syscall.SIGTERM {
		t.Fatalf("expected only SIGTERM when reaped closes early, got %v", sigs)
	}
}

func waitReadFile(t *testing.T, path string) string {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			return string(raw)
		}
	}
	t.Fatalf("timed out waiting for file %s", path)
	return ""
}

func TestLocalNodeStopSendsStrataUnloadBeforeSIGTERM(t *testing.T) {
	var mu sync.Mutex
	var order []string
	var gotMethod, gotCT, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unload" {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotMethod = r.Method
			gotCT = r.Header.Get("Content-Type")
			gotBody = string(raw)
			order = append(order, "unload")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := shortTempDir(t)
	d, err := Start(Config{
		StateDir: dir,
		ProcessOps: ProcessOps{
			Signal: func(pid int64, sig os.Signal) error {
				if sig == syscall.SIGTERM {
					mu.Lock()
					order = append(order, "sigterm")
					mu.Unlock()
				}
				return proctree.SignalPID(pid, sig)
			},
		},
	})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	ctx := context.Background()
	c := mustDial(t, d.SocketPath())
	if _, err := c.RegisterClient(ctx, "cli-strata", ClientKindCLI); err != nil {
		t.Fatalf("register: %v", err)
	}
	params := helperStartParams(t, "svc-strata-unload", RetentionKeepOnExit, false)
	params.Engine = "polystrata"
	params.Endpoint = srv.URL
	svc, err := c.StartService(ctx, params)
	if err != nil {
		t.Fatalf("start strata service: %v", err)
	}
	cleanupProcess(t, svc.PID, svc.StartTicks)

	if _, err := c.StopService(ctx, "svc-strata-unload"); err != nil {
		t.Fatalf("StopService: %v", err)
	}
	waitProcessGone(t, svc.PID, svc.StartTicks, 3*time.Second)

	mu.Lock()
	defer mu.Unlock()
	if gotMethod != http.MethodPost || gotCT != "application/json" || gotBody != "{}" {
		t.Fatalf("unexpected /unload request: method=%q ct=%q body=%q", gotMethod, gotCT, gotBody)
	}
	if !slices.Equal(order, []string{"unload", "sigterm"}) {
		t.Fatalf("expected [unload sigterm], got %v", order)
	}
}
