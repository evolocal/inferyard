package core

import (
	"context"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/remote"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestTerminateOwnedTreeWithWaitWakesImmediatelyOnWaitCh(t *testing.T) {
	prevTable := engineProcessTableFunc
	engineProcessTableFunc = func() ([]engineProcessRow, error) { return nil, nil }
	t.Cleanup(func() { engineProcessTableFunc = prevTable })

	f := &ownerFixture{ticks: 123}
	waitCh := make(chan error)
	f.onSignal = func(sig os.Signal) {
		if sig == syscall.SIGTERM {
			go func() {
				waitCh <- nil
				f.set(0, nil)
			}()
		}
	}
	dir := t.TempDir()
	s := newTestService(t, Options{
		SettingsPath:      filepath.Join(dir, "settings.json"),
		ProcessStartTicks: f.read,
		SignalProcess:     f.signal,
		OrphanStopTimeout: 2 * time.Second,
	})
	owner := engineOwner{
		PID: 4242, StartTicks: 123, Local: true, ProcessGroup: 4242,
		Endpoint: "http://127.0.0.1:8080", LogFile: "engine.log", Candidate: "c1",
	}
	start := time.Now()
	reaped, apiErr := s.terminateOwnedTreeWithWait(&owner, engineOwnerRef{}, true, waitCh)
	elapsed := time.Since(start)
	if apiErr != nil || !reaped {
		t.Fatalf("expected reaped=true and nil error, got reaped=%v err=%+v", reaped, apiErr)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("expected immediate wake on waitCh, took %v", elapsed)
	}
	if !slices.Equal(f.sent(), []os.Signal{syscall.SIGTERM}) {
		t.Fatalf("expected single SIGTERM, got %v", f.sent())
	}
}

func TestMonitorCleanExplicitStopSkipsDuplicateFinishEngineTree(t *testing.T) {
	f := &ownerFixture{ticks: 777}
	waitCh := make(chan error, 1)
	f.onSignal = func(sig os.Signal) {
		if sig == syscall.SIGTERM {
			f.ticks = 0
			select {
			case waitCh <- nil:
			default:
			}
		}
	}
	workspace := t.TempDir()
	path := ownerPath(workspace)
	owner := engineOwner{
		PID: 5151, StartTicks: 777, Local: true, ProcessGroup: 5151,
		Endpoint: "http://127.0.0.1:48899", LogFile: "engine.log", Candidate: "c1",
	}
	must(t, writeEngineOwner(path, owner))
	s := newTestService(t, Options{
		SettingsPath:      filepath.Join(t.TempDir(), "settings.json"),
		ProcessStartTicks: f.read,
		SignalProcess:     f.signal,
		OrphanStopTimeout: 2 * time.Second,
	})
	prevTable := engineProcessTableFunc
	engineProcessTableFunc = func() ([]engineProcessRow, error) { return nil, nil }
	t.Cleanup(func() { engineProcessTableFunc = prevTable })

	entry := &engineEntry{
		ownerRef: legacyOwnerRef(workspace, path, "", true),
		owner:    owner,
		stop:      make(chan struct{}),
		detach:    make(chan struct{}),
		done:      make(chan struct{}),
		state: EngineState{
			State: "running", Local: true, Pid: 5151, StartTicks: 777,
			Endpoint: owner.Endpoint, Candidate: "c1",
		},
	}
	m := &engineMonitorLoop{
		service:       s,
		entry:         entry,
		endpoint:      owner.Endpoint,
		waitCh:        waitCh,
		health:        &http.Client{Timeout: time.Second},
		probeCtx:      context.Background(),
		cancelProbe:   func() {},
		probeCh:       make(chan engineHealthProbeResult, 1),
		startedAt:     time.Now(),
		deadline:      time.Now().Add(time.Minute),
		probeInterval: time.Second,
		ticker:        time.NewTicker(time.Second),
		treeInterval:  2 * time.Second,
		treeTicker:    time.NewTicker(2 * time.Second),
	}
	defer m.close()

	var tableCalls atomic.Int32
	engineProcessTableFunc = func() ([]engineProcessRow, error) {
		tableCalls.Add(1)
		return nil, nil
	}

	s.mu.Lock()
	s.stopEngineLocked(entry)
	s.mu.Unlock()
	m.run()

	if entry.state.State != "stopped" || entry.state.Error != nil {
		t.Fatalf("expected clean stopped state, got state=%q err=%+v", entry.state.State, entry.state.Error)
	}
	if !slices.Equal(f.sent(), []os.Signal{syscall.SIGTERM}) {
		t.Fatalf("expected single SIGTERM, got %v", f.sent())
	}
	// Clean stop runs terminateOwnedTreeWithWait once (signal + post-signal check = 2 table reads)
	// and skips the duplicate finishEngineTree pass (which would add >= 2 more table reads).
	if got := tableCalls.Load(); got > 2 {
		t.Fatalf("expected duplicate finishEngineTree skipped (<=2 table calls), got %d", got)
	}
	assertOwnerGone(t, path)
}

func TestMonitorUnexpectedExitStillRunsFinishEngineTree(t *testing.T) {
	f := &ownerFixture{ticks: 888}
	f.onSignal = func(sig os.Signal) {
		if sig == syscall.SIGTERM {
			f.ticks = 0
		}
	}
	workspace := t.TempDir()
	path := ownerPath(workspace)
	owner := engineOwner{
		PID: 6161, StartTicks: 888, Local: true, ProcessGroup: 6161,
		Endpoint: "http://127.0.0.1:48900", LogFile: "engine.log", Candidate: "c1",
	}
	must(t, writeEngineOwner(path, owner))
	s := newTestService(t, Options{
		SettingsPath:      filepath.Join(t.TempDir(), "settings.json"),
		ProcessStartTicks: f.read,
		SignalProcess:     f.signal,
		OrphanStopTimeout: 2 * time.Second,
	})
	prevTable := engineProcessTableFunc
	engineProcessTableFunc = func() ([]engineProcessRow, error) { return nil, nil }
	t.Cleanup(func() { engineProcessTableFunc = prevTable })

	waitCh := make(chan error, 1)
	entry := &engineEntry{
		ownerRef: legacyOwnerRef(workspace, path, "", true),
		owner:    owner,
		stop:      make(chan struct{}),
		detach:    make(chan struct{}),
		done:      make(chan struct{}),
		state: EngineState{
			State: "running", Local: true, Pid: 6161, StartTicks: 888,
			Endpoint: owner.Endpoint, Candidate: "c1",
		},
	}
	m := &engineMonitorLoop{
		service:       s,
		entry:         entry,
		endpoint:      owner.Endpoint,
		waitCh:        waitCh,
		health:        &http.Client{Timeout: time.Second},
		probeCtx:      context.Background(),
		cancelProbe:   func() {},
		probeCh:       make(chan engineHealthProbeResult, 1),
		startedAt:     time.Now(),
		deadline:      time.Now().Add(time.Minute),
		probeInterval: time.Second,
		ticker:        time.NewTicker(time.Second),
		treeInterval:  2 * time.Second,
		treeTicker:    time.NewTicker(2 * time.Second),
	}
	defer m.close()

	waitCh <- os.ErrClosed
	m.run()

	if entry.state.State != "failed" || entry.state.Error == nil || entry.state.Error.Code != "engine_exited" {
		t.Fatalf("expected failed engine_exited on unexpected crash, got state=%q err=%+v", entry.state.State, entry.state.Error)
	}
	if !slices.Equal(f.sent(), []os.Signal{syscall.SIGTERM}) {
		t.Fatalf("expected finishEngineTree to signal surviving process tree, got %v", f.sent())
	}
	assertOwnerGone(t, path)
}

func TestConfigureEngineProcessAppliesFastStartEnvDefaults(t *testing.T) {
	workingDir := t.TempDir()

	t.Run("local mlx-lm gets offline defaults without overriding explicit values", func(t *testing.T) {
		t.Setenv("HF_HUB_OFFLINE", "")
		t.Setenv("TRANSFORMERS_OFFLINE", "")
		t.Setenv("HF_HUB_DISABLE_TELEMETRY", "")

		cmd := exec.Command("/bin/echo")
		must(t, configureEngineProcess(cmd, Startup{
			Local: true, Family: "mlx-lm", WorkingDirectory: workingDir,
			Environment: map[string]string{"HF_HUB_OFFLINE": "0"},
		}))
		for _, want := range []string{"HF_HUB_OFFLINE=0", "TRANSFORMERS_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1"} {
			if !slices.Contains(cmd.Env, want) {
				t.Fatalf("expected %s in cmd.Env, got %v", want, cmd.Env)
			}
		}
		if slices.Contains(cmd.Env, "HF_HUB_OFFLINE=1") {
			t.Fatalf("explicit HF_HUB_OFFLINE=0 must not be overridden: %v", cmd.Env)
		}
	})

	t.Run("non-local llama-cpp applies LLAMA_ARG_FIT=off only when unset", func(t *testing.T) {
		t.Setenv("LLAMA_ARG_FIT", "")
		cmd := exec.Command("/bin/echo")
		must(t, configureEngineProcess(cmd, Startup{Local: false, Family: "llama-cpp", WorkingDirectory: workingDir}))
		if !slices.Contains(cmd.Env, "LLAMA_ARG_FIT=off") {
			t.Fatalf("expected LLAMA_ARG_FIT=off for non-local llama-cpp, got %v", cmd.Env)
		}
		if slices.Contains(cmd.Env, "LLAMA_ARG_FIT=") {
			t.Fatalf("expected blank LLAMA_ARG_FIT= replaced cleanly, got %v", cmd.Env)
		}

		t.Setenv("LLAMA_ARG_FIT", "on")
		overrideCmd := exec.Command("/bin/echo")
		must(t, configureEngineProcess(overrideCmd, Startup{Local: false, Family: "llama-cpp", WorkingDirectory: workingDir}))
		if overrideCmd.Env != nil {
			t.Fatalf("expected cmd.Env unchanged (nil) when host already sets LLAMA_ARG_FIT=on, got %v", overrideCmd.Env)
		}

		ninferCmd := exec.Command("/bin/echo")
		must(t, configureEngineProcess(ninferCmd, Startup{Local: false, Family: "ninfer", WorkingDirectory: workingDir}))
		if ninferCmd.Env != nil {
			t.Fatalf("expected cmd.Env nil for non-local family with no fast-start defaults, got %v", ninferCmd.Env)
		}
	})
}

func TestProbeEngineHealthCachesModelsFallbackAndTightProbeIntervals(t *testing.T) {
	var healthHits, modelsHits atomic.Int32
	var modelsReady atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			healthHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/v1/models":
			modelsHits.Add(1)
			if modelsReady.Load() {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	res1 := probeEngineHealthContextWithFallback(context.Background(), srv.Client(), srv.URL, true, "mlx-lm", false, false)
	if res1.ready || !res1.useModelsFallback {
		t.Fatalf("first probe: expected ready=false useModelsFallback=true, got %+v", res1)
	}
	if healthHits.Load() != 1 || modelsHits.Load() != 1 {
		t.Fatalf("first probe hits: health=%d models=%d", healthHits.Load(), modelsHits.Load())
	}

	modelsReady.Store(true)
	res2 := probeEngineHealthContextWithFallback(context.Background(), srv.Client(), srv.URL, true, "mlx-lm", false, res1.useModelsFallback)
	if !res2.ready || !res2.useModelsFallback {
		t.Fatalf("second probe: expected ready=true useModelsFallback=true, got %+v", res2)
	}
	if healthHits.Load() != 1 || modelsHits.Load() != 2 {
		t.Fatalf("expected /health skipped on cached fallback (health=1 models=2), got health=%d models=%d", healthHits.Load(), modelsHits.Load())
	}

	cases := []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{0, time.Millisecond},
		{50 * time.Millisecond, 5 * time.Millisecond},
		{200 * time.Millisecond, 15 * time.Millisecond},
		{500 * time.Millisecond, 35 * time.Millisecond},
		{2 * time.Second, 65 * time.Millisecond},
		{10 * time.Second, 100 * time.Millisecond},
	}
	for _, tc := range cases {
		if got := startingProbeInterval(tc.elapsed); got != tc.want {
			t.Fatalf("startingProbeInterval(%v)=%v, want %v", tc.elapsed, got, tc.want)
		}
	}
}

func TestPrepareStandalonePlanGoUsesInMemoryDocWithoutDiskRead(t *testing.T) {
	dir := t.TempDir()
	svc := newTestService(t, Options{SettingsPath: filepath.Join(dir, "settings.json")})
	serveDir := filepath.Join(dir, "serve", "combo")
	engineBin := filepath.Join(dir, "llama-server")
	receiptPath := filepath.Join(dir, ".inferyard-managed-engine.json")
	modelPath := filepath.Join(dir, "model.gguf")
	port := freePort(t)
	portStr := strconv.Itoa(port)

	var gotOpts preparation.ServePrepareOptions
	t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (map[string]any, error) {
		gotOpts = opts
		// Deliberately do NOT write serve-plan.json to disk to prove in-memory doc is used directly.
		return map[string]any{
			"schema_version":    3,
			"argv":              []string{engineBin, "--host", "127.0.0.1", "--port", portStr},
			"environment":       map[string]string{"FOO": "bar"},
			"working_directory": dir,
			"endpoint":          "http://127.0.0.1:" + portStr,
			"model_path":        opts.ModelPath,
			"model_kind":        "gguf",
			"context_size":      opts.ContextSize,
			"family":            "llama-cpp",
			"adapter":           "prism_llama_server_v1",
			"local":             false,
			"plan_path":         filepath.Join(opts.OutDir, "serve-plan.json"),
		}, nil
	}))

	target := standaloneLaunchTarget{
		workspace:  dir,
		modelEntry: registryEntry{path: modelPath},
		engEntry:   registryEntry{path: engineBin, receipt: receiptPath},
	}
	startup, apiErr := svc.prepareStandalonePlanGo(context.Background(), target, StandaloneStartRequest{ContextSize: 8192}, serveDir, port)
	if apiErr != nil {
		t.Fatalf("expected in-memory plan doc parsed without disk read, got err=%+v", apiErr)
	}
	if runtime.GOOS == "windows" {
		if gotOpts.RuntimeReceiptPath != receiptPath {
			t.Fatalf("expected RuntimeReceiptPath=%q on windows, got %+v", receiptPath, gotOpts)
		}
	} else if gotOpts.EnginePath != engineBin {
		t.Fatalf("expected EnginePath=%q, got %+v", engineBin, gotOpts)
	}
	if startup.Path != engineBin || startup.Endpoint != "http://127.0.0.1:"+portStr || startup.Environment["FOO"] != "bar" {
		t.Fatalf("unexpected parsed startup: %+v", startup)
	}
}

func TestRemoteSweepWaitReadyWakesOnBusAndStopsServicesConcurrently(t *testing.T) {
	hub := newMockRemoteHub()
	const nodeID = "node-sweep-fast"
	peer := newMockNodePeer(nodeID, "linux/amd64")
	hub.peers[nodeID] = peer
	svc, _ := newNodeTestService(t, hub)

	t.Run("WaitReady wakes immediately on bus event", func(t *testing.T) {
		svc.nodes.publishServiceUpdate(nodeID, EngineState{ServiceID: "svc-1", State: "starting"}, "", "")
		go func() {
			time.Sleep(25 * time.Millisecond)
			svc.nodes.publishServiceUpdate(nodeID, EngineState{ServiceID: "svc-1", State: "running"}, "", "")
		}()
		start := time.Now()
		st, apiErr := (remoteSweepTarget{s: svc, nodeID: nodeID}).WaitReady(context.Background(), "svc-1")
		elapsed := time.Since(start)
		if apiErr != nil || st.State != "running" {
			t.Fatalf("WaitReady failed: st=%+v err=%+v", st, apiErr)
		}
		if elapsed > 250*time.Millisecond {
			t.Fatalf("expected bus wake faster than 500ms fallback poll, took %v", elapsed)
		}
	})

	t.Run("stopRemoteServicesForSweep stops services in parallel", func(t *testing.T) {
		svc.nodes.publishServiceUpdate(nodeID, EngineState{ServiceID: "svc-1", State: "stopped"}, "", "")
		svc.nodes.publishServiceUpdate(nodeID, EngineState{ServiceID: "svc-a", State: "running"}, "", "")
		svc.nodes.publishServiceUpdate(nodeID, EngineState{ServiceID: "svc-b", State: "running"}, "", "")

		var entered atomic.Int32
		bothEntered := make(chan struct{})
		var once sync.Once
		peer.beforeCall = func(ctx context.Context, method string) error {
			if method != remote.MethodServiceStop {
				return nil
			}
			if entered.Add(1) == 2 {
				once.Do(func() { close(bothEntered) })
			}
			select {
			case <-bothEntered:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		peer.responses[remote.MethodServiceStop] = map[string]any{"state": "stopped"}
		t.Cleanup(func() { peer.beforeCall = nil })

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if apiErr := svc.stopRemoteServicesForSweep(ctx, nodeID, "sweep-1"); apiErr != nil {
			t.Fatalf("stopRemoteServicesForSweep failed: %+v", apiErr)
		}
		if entered.Load() != 2 {
			t.Fatalf("expected both remote stop RPCs concurrently, got %d", entered.Load())
		}
	})
}
