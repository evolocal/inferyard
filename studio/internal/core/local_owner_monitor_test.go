package core

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/localnode"
)

func TestCoreLocalOwnerParityHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_CORE_PARITY_HELPER") != "1" {
		return
	}
	if addr := os.Getenv("INFERYARD_CORE_PARITY_HTTP_ADDR"); addr != "" {
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
		srv := &http.Server{Addr: addr, Handler: mux}
		go func() { _ = srv.ListenAndServe() }()
	}
	if gate := os.Getenv("INFERYARD_CORE_PARITY_EXIT_GATE"); gate != "" {
		for dl := time.Now().Add(15 * time.Second); time.Now().Before(dl); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(gate); err == nil {
				if msg := os.Getenv("INFERYARD_CORE_PARITY_STDERR"); msg != "" {
					_, _ = fmt.Fprintln(os.Stderr, msg)
				}
				code, _ := strconv.Atoi(os.Getenv("INFERYARD_CORE_PARITY_EXIT_CODE"))
				os.Exit(code)
			}
		}
		os.Exit(0)
	}
	time.Sleep(30 * time.Second)
}

func startParityDaemon(t *testing.T, ops localnode.ProcessOps) (string, *localnode.Daemon) {
	t.Helper()
	stateDir, err := os.MkdirTemp("", "ln-core-parity-*")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	d, err := localnode.Start(localnode.Config{StateDir: stateDir, Version: "0.9.0", AdoptPollInterval: 50 * time.Millisecond, ProcessOps: ops})
	must(t, err)
	t.Cleanup(func() { _ = d.Close() })
	return stateDir, d
}

func dialParityCfg(stateDir, sock, clientID string) *localnode.DialConfig {
	return &localnode.DialConfig{StateDir: stateDir, SocketPath: sock, ClientID: clientID, ClientKind: localnode.ClientKindStudio, ExpectedVersion: "0.9.0", MinProtocolVersion: localnode.CurrentProtocolVersion}
}

func dialParityCLI(t *testing.T, ctx context.Context, sock, clientID string) *localnode.Client {
	t.Helper()
	c, err := localnode.Dial(ctx, sock)
	must(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = c.RegisterClient(ctx, clientID, localnode.ClientKindCLI)
	must(t, err)
	return c
}

func waitBusEvent(t *testing.T, s *Service, subCh <-chan struct{}, cur *uint64, eventType string, match func(Event) bool, timeout time.Duration) Event {
	t.Helper()
	dl := time.Now().Add(timeout)
	for time.Now().Before(dl) {
		events, _, next := s.Bus.After(*cur)
		*cur = next
		for _, ev := range events {
			if ev.Type == eventType && (match == nil || match(ev)) {
				return ev
			}
		}
		select {
		case <-subCh:
		case <-time.After(time.Until(dl)):
		}
	}
	t.Fatalf("timed out waiting for bus event %q", eventType)
	return Event{}
}

func waitExitAcked(t *testing.T, ctx context.Context, d *localnode.Daemon, serviceID string) localnode.ServiceRecord {
	t.Helper()
	var rec localnode.ServiceRecord
	var found bool
	var err error
	for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl); time.Sleep(15 * time.Millisecond) {
		rec, found, err = d.Store().GetService(ctx, serviceID)
		if err == nil && found && rec.State == localnode.ServiceStateExited && rec.ExitAcked {
			return rec
		}
	}
	t.Fatalf("expected %s ExitAcked=true in daemon store, got found=%v rec=%+v err=%v", serviceID, found, rec, err)
	return rec
}

func TestLocalOwnerLiveCrashExitNoticeAndAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	sharedSettings := filepath.Join(t.TempDir(), "settings.json")
	mustWriteFile(t, sharedSettings, []byte(`{"workspace_root": `+strconv.Quote(ws)+`}`), 0o600)

	s1 := newTestService(t, ws, func(o *Options) {
		o.SettingsPath = sharedSettings
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-crash-1")
	})

	port := freeLocalPort(t)
	gateFile := filepath.Join(stateDir, "crash.gate")
	st, apiErr := s1.startManagedServiceLocked(Startup{
		Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"}, WorkingDirectory: ws,
		Environment: map[string]string{
			"INFERYARD_CORE_PARITY_HELPER": "1", "INFERYARD_CORE_PARITY_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", port),
			"INFERYARD_CORE_PARITY_EXIT_GATE": gateFile, "INFERYARD_CORE_PARITY_STDERR": "CUDA out of memory while allocating kv cache",
			"INFERYARD_CORE_PARITY_EXIT_CODE": "137",
		},
		Family: "llama-cpp", EngineName: "llama.cpp", ModelPath: filepath.Join(ws, "models", "qwen3-8b.gguf"), ModelName: "qwen3-8b.gguf",
		PresetName: "balanced", Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port), ContextSize: 8192, ServiceID: "svc-live-crash",
	}, "qwen3-crash", "svc-live-crash", 0, ws)
	if apiErr != nil {
		t.Fatalf("startManagedServiceLocked: %+v", apiErr)
	}
	for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(25 * time.Millisecond) {
		if curSt, ok := s1.ManagedService("svc-live-crash"); ok && curSt.State == "running" {
			break
		}
	}

	subCh, unsub, cur := s1.SubscribeRuntime()
	defer unsub()
	mustWriteFile(t, gateFile, []byte("crash"), 0o600)

	ev := waitBusEvent(t, s1, subCh, &cur, "service.exited", nil, 5*time.Second)
	if !strings.Contains(string(ev.Data), "svc-live-crash") {
		t.Fatalf("unexpected service.exited payload: %s", string(ev.Data))
	}

	notices := s1.ExitedServiceNotices()
	if len(notices) != 1 {
		t.Fatalf("expected 1 exit notice, got %+v", notices)
	}
	n := notices[0]
	if n.ServiceID != "svc-live-crash" || n.WhileAway || n.ExitCode == nil || *n.ExitCode != 137 ||
		n.Hint != ExitHintOOM || !strings.Contains(strings.Join(n.LogTail, "\n"), "CUDA out of memory") ||
		n.Model != "qwen3-8b.gguf" || n.Engine != "llama.cpp" || n.PresetName != "balanced" ||
		n.Port != port || n.LogPath != st.LogPath || n.ExitedAt == "" {
		t.Fatalf("unexpected live crash notice: %+v", n)
	}

	waitExitAcked(t, ctx, d, "svc-live-crash")

	if err := s1.DismissExitedServiceNoticeByID(n.ID); err != nil {
		t.Fatalf("DismissExitedServiceNoticeByID: %v", err)
	}
	if err := s1.ShutdownWithOptions(ctx, false); err != nil {
		t.Fatalf("s1.ShutdownWithOptions: %v", err)
	}

	s2 := newTestService(t, ws, func(o *Options) {
		o.SettingsPath = sharedSettings
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-crash-2")
	})
	if got := s2.ExitedServiceNotices(); len(got) != 0 {
		t.Fatalf("dismissed notice resurfaced after restart: %+v", got)
	}
}

func TestLocalOwnerWhileAwayExitAndReadinessFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	sharedSettings := filepath.Join(t.TempDir(), "settings.json")
	mustWriteFile(t, sharedSettings, []byte(`{"workspace_root": `+strconv.Quote(ws)+`}`), 0o600)

	oomLog := filepath.Join(ws, "logs", "away-oom.log")
	emptyLog := filepath.Join(ws, "logs", "away-empty.log")
	mustWriteFile(t, oomLog, []byte("fatal: CUDA out of memory\n"), 0o600)
	mustWriteFile(t, emptyLog, nil, 0o600)
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	exit137 := 137
	exit1 := 1
	seed := []localnode.ServiceRecord{
		{
			ServiceID: "svc-away-oom", OwnerClientID: "studio-old", OwnerKind: localnode.ClientKindStudio,
			Cmd: "/bin/false", PID: 11111, StartTicks: 101, Retention: localnode.RetentionKeepOnExit,
			State: localnode.ServiceStateExited, Endpoint: "http://127.0.0.1:18101", Port: 18101,
			Model: "model-oom.gguf", Engine: "llama-cpp", LogFile: oomLog, Origin: EngineOriginStandalone,
			ExitCode: &exit137, CreatedAt: ts, UpdatedAt: ts,
		},
		{
			ServiceID: "svc-away-reason", OwnerClientID: "studio-old", OwnerKind: localnode.ClientKindStudio,
			Cmd: "/bin/false", PID: 11112, StartTicks: 102, Retention: localnode.RetentionKeepOnExit,
			State: localnode.ServiceStateExited, Endpoint: "http://127.0.0.1:18102", Port: 18102,
			Model: "model-reason.gguf", Engine: "llama-cpp", LogFile: emptyLog, Origin: EngineOriginStandalone,
			ExitReason: "CUDA out of memory", CreatedAt: ts, UpdatedAt: ts,
		},
		{
			ServiceID: "svc-away-cli", OwnerClientID: "cli-old", OwnerKind: localnode.ClientKindCLI,
			Cmd: "/bin/false", PID: 11113, StartTicks: 103, Retention: localnode.RetentionKeepOnExit,
			State: localnode.ServiceStateExited, Model: "cli.gguf", Engine: "llama-cpp",
			Origin: EngineOriginStandalone, ExitCode: &exit1, CreatedAt: ts, UpdatedAt: ts,
		},
		{
			ServiceID: "svc-away-bench", OwnerClientID: "studio-old", OwnerKind: localnode.ClientKindStudio,
			Cmd: "/bin/false", PID: 11114, StartTicks: 104, Retention: localnode.RetentionKeepOnExit,
			State: localnode.ServiceStateExited, Model: "bench.gguf", Engine: "llama-cpp",
			Origin: EngineOriginBenchmark, ExitCode: &exit1, CreatedAt: ts, UpdatedAt: ts,
		},
	}
	for _, r := range seed {
		if err := d.Store().UpsertService(ctx, r); err != nil {
			t.Fatalf("UpsertService(%s): %v", r.ServiceID, err)
		}
	}

	s1 := newTestService(t, ws, func(o *Options) {
		o.SettingsPath = sharedSettings
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-away-1")
	})

	notices := s1.ExitedServiceNotices()
	if len(notices) != 2 {
		t.Fatalf("expected exactly 2 while-away notices, got %+v", notices)
	}
	byID := map[string]ServiceExitNotice{}
	for _, n := range notices {
		byID[n.ServiceID] = n
	}
	nOOM := byID["svc-away-oom"]
	if !nOOM.WhileAway || nOOM.DetectedAt == "" || nOOM.ExitedAt != ts || nOOM.Hint != ExitHintOOM ||
		nOOM.ExitCode == nil || *nOOM.ExitCode != 137 || !strings.Contains(strings.Join(nOOM.LogTail, "\n"), "CUDA out of memory") {
		t.Fatalf("unexpected svc-away-oom notice: %+v", nOOM)
	}
	nReason := byID["svc-away-reason"]
	if !nReason.WhileAway || nReason.DetectedAt == "" || nReason.Hint != ExitHintOOM ||
		!slices.Equal(nReason.LogTail, []string{"CUDA out of memory"}) {
		t.Fatalf("unexpected svc-away-reason notice: %+v", nReason)
	}
	for _, id := range []string{"svc-away-oom", "svc-away-reason"} {
		rec, ok, err := d.Store().GetService(ctx, id)
		if err != nil || !ok || !rec.ExitAcked {
			t.Fatalf("expected %s ExitAcked=true, got ok=%v rec=%+v err=%v", id, ok, rec, err)
		}
	}
	for _, id := range []string{"svc-away-cli", "svc-away-bench"} {
		rec, ok, err := d.Store().GetService(ctx, id)
		if err != nil || !ok || rec.ExitAcked {
			t.Fatalf("ignored record %s should remain unacked, got ok=%v rec=%+v err=%v", id, ok, rec, err)
		}
	}

	if err := s1.DismissExitedServiceNotice(); err != nil {
		t.Fatalf("DismissExitedServiceNotice: %v", err)
	}
	if err := s1.ShutdownWithOptions(ctx, false); err != nil {
		t.Fatalf("s1.ShutdownWithOptions: %v", err)
	}

	s2 := newTestService(t, ws, func(o *Options) {
		o.SettingsPath = sharedSettings
		o.EngineStartTimeout = 250 * time.Millisecond
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-away-2")
	})
	if got := s2.ExitedServiceNotices(); len(got) != 0 {
		t.Fatalf("while-away notices resurfaced on restart: %+v", got)
	}

	subCh, unsub, cur := s2.SubscribeRuntime()
	defer unsub()
	port := freeLocalPort(t)
	if _, apiErr := s2.startManagedServiceLocked(Startup{
		Kind: "direct_process", Path: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"}, WorkingDirectory: ws,
		Environment: map[string]string{"INFERYARD_CORE_PARITY_HELPER": "1"}, Family: "llama-cpp", EngineName: "llama.cpp",
		ModelPath: filepath.Join(ws, "models", "slow.gguf"), ModelName: "slow.gguf", Local: true,
		Endpoint: fmt.Sprintf("http://127.0.0.1:%d", port), ServiceID: "svc-ready-timeout",
	}, "slow-ready", "svc-ready-timeout", 0, ws); apiErr != nil {
		t.Fatalf("start svc-ready-timeout: %+v", apiErr)
	}
	waitBusEvent(t, s2, subCh, &cur, "service.exited", func(ev Event) bool {
		return strings.Contains(string(ev.Data), "svc-ready-timeout")
	}, 6*time.Second)

	gotReady := s2.ExitedServiceNotices()
	if len(gotReady) != 1 || gotReady[0].ServiceID != "svc-ready-timeout" || gotReady[0].WhileAway || len(gotReady[0].LogTail) == 0 {
		t.Fatalf("expected readiness failure notice with ExitReason fallback tail, got %+v", gotReady)
	}
	waitExitAcked(t, ctx, d, "svc-ready-timeout")
}

func TestDiscardOrphanServiceLocalOwnerAndLegacyCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var blockPID atomic.Int64
	stateDir, d := startParityDaemon(t, localnode.ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if blockPID.Load() == pid {
				return 0, os.ErrPermission
			}
			return proctree.StartTicks(pid)
		},
	})
	ws := initTestWorkspace(t)
	s1 := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-discard-1")
	})

	extCli := dialParityCLI(t, ctx, d.SocketPath(), "cli-discard-1")
	rec, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-discard-1", Cmd: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"},
		Env: []string{"INFERYARD_CORE_PARITY_HELPER=1"}, Retention: localnode.RetentionKeepOnExit, Origin: EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if p, pErr := os.FindProcess(int(rec.PID)); pErr == nil {
			_ = p.Kill()
		}
	})

	if _, runErr := s1.DiscardOrphanService("svc-discard-1"); runErr == nil || runErr.Code != "not_found" {
		t.Fatalf("DiscardOrphanService on running service must return not_found, got %+v", runErr)
	}

	blockPID.Store(rec.PID)
	_, stopErr := extCli.StopService(ctx, "svc-discard-1")
	blockPID.Store(0)
	if stopErr == nil {
		t.Fatal("expected identity_unverified error from StopService")
	}
	if st, ok := s1.ManagedService("svc-discard-1"); !ok || st.State != "orphaned" {
		t.Fatalf("expected orphaned state, got ok=%v st=%+v", ok, st)
	}

	var savedCaps []string
	s1.localOwner.mu.Lock()
	savedCaps = slices.Clone(s1.localOwner.capabilities)
	s1.localOwner.capabilities = slices.DeleteFunc(slices.Clone(savedCaps), func(c string) bool { return c == "discard_service" })
	s1.localOwner.mu.Unlock()

	if _, capErr := s1.DiscardOrphanService("svc-discard-1"); capErr == nil || capErr.Code != "unsupported_daemon_capability" {
		t.Fatalf("expected unsupported_daemon_capability without discard_service cap, got %+v", capErr)
	}
	if st, ok := s1.ManagedService("svc-discard-1"); !ok || st.State != "orphaned" {
		t.Fatalf("legacy cap rejection should leave service orphaned, got ok=%v st=%+v", ok, st)
	}

	s1.localOwner.mu.Lock()
	s1.localOwner.capabilities = savedCaps
	s1.localOwner.mu.Unlock()

	discardSt, discardErr := s1.DiscardOrphanService("svc-discard-1")
	if discardErr != nil || discardSt.State != "stopped" {
		t.Fatalf("DiscardOrphanService failed: st=%+v err=%+v", discardSt, discardErr)
	}
	if _, still := s1.ManagedService("svc-discard-1"); still {
		t.Fatal("svc-discard-1 still present in ManagedServices after DiscardOrphanService")
	}
	if _, found, gErr := d.Store().GetService(ctx, "svc-discard-1"); gErr != nil || found {
		t.Fatalf("svc-discard-1 still present in daemon store after discard: found=%v err=%v", found, gErr)
	}
	ticks, tErr := proctree.StartTicks(rec.PID)
	if tErr != nil || ticks != rec.StartTicks {
		t.Fatalf("DiscardOrphanService must never kill/signal PID %d: ticks=%d want=%d err=%v", rec.PID, ticks, rec.StartTicks, tErr)
	}
}

func TestLocalOwnerRuntimeMemorySampling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var rssBits atomic.Uint64
	rssBits.Store(math.Float64bits(4.25))
	var pidsMu sync.Mutex
	var capturedPIDs []int

	origSampler := sampleProcessTreeRSSFunc
	t.Cleanup(func() { sampleProcessTreeRSSFunc = origSampler })
	sampleProcessTreeRSSFunc = func(pids []int) *float64 {
		pidsMu.Lock()
		capturedPIDs = slices.Clone(pids)
		pidsMu.Unlock()
		v := math.Float64frombits(rssBits.Load())
		return &v
	}

	var fakeWorkerPID atomic.Int64
	stateDir, d := startParityDaemon(t, localnode.ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if wp := fakeWorkerPID.Load(); wp > 0 && pid == wp {
				return 0, os.ErrNotExist
			}
			return proctree.StartTicks(pid)
		},
		DiscoverWorkers: func(root proctree.Identity, _ int64, _ []proctree.Identity, _ bool) ([]proctree.Identity, error) {
			wp := root.PID + 100000
			fakeWorkerPID.Store(wp)
			return []proctree.Identity{{PID: root.PID, StartTicks: root.StartTicks}, {PID: wp, StartTicks: 77}, {PID: wp, StartTicks: 77}}, nil
		},
	})
	extCli := dialParityCLI(t, ctx, d.SocketPath(), "cli-mem-1")
	rec, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-mem-1", Cmd: os.Args[0], Args: []string{"-test.run=^TestCoreLocalOwnerParityHelper$"},
		Env: []string{"INFERYARD_CORE_PARITY_HELPER=1"}, Retention: localnode.RetentionKeepOnExit,
		Model: "mem-model.gguf", Engine: "llama-cpp", Origin: EngineOriginStandalone,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cCancel()
		_, _ = extCli.StopService(c, "svc-mem-1")
	})

	workerPID := rec.PID + 100000
	fakeWorkerPID.Store(workerPID)
	okW, wErr := d.Store().UpdateServiceWorkersIfMatch(ctx, "svc-mem-1", rec.PID, rec.StartTicks, []proctree.Identity{{PID: rec.PID, StartTicks: rec.StartTicks}, {PID: workerPID, StartTicks: 77}, {PID: workerPID, StartTicks: 77}}, time.Now().UTC().Format(time.RFC3339Nano))
	if wErr != nil || !okW {
		t.Fatalf("UpdateServiceWorkersIfMatch: ok=%v err=%v", okW, wErr)
	}
	ws := initTestWorkspace(t)
	s1 := newTestService(t, ws, func(o *Options) { o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-mem-1") })
	s1.withLock(func() { s1.runtimeMemInterval = 40 * time.Millisecond })
	subCh, unsub, cur := s1.SubscribeRuntime()
	defer unsub()
	ev1 := waitBusEvent(t, s1, subCh, &cur, "services.memory", nil, 5*time.Second)
	var p1 struct {
		Services []EngineState `json:"services"`
		Engine   EngineState   `json:"engine"`
	}
	must(t, json.Unmarshal(ev1.Data, &p1))
	if p1.Engine.ServiceID != "svc-mem-1" || p1.Engine.RuntimeMemoryGB == nil || *p1.Engine.RuntimeMemoryGB != 4.25 {
		t.Fatalf("unexpected services.memory engine payload: %+v", p1.Engine)
	}
	pidsMu.Lock()
	gotPIDs := slices.Clone(capturedPIDs)
	pidsMu.Unlock()
	if wantPIDs := []int{int(rec.PID), int(workerPID)}; !slices.Equal(gotPIDs, wantPIDs) {
		t.Fatalf("sampled PIDs = %v, want %v", gotPIDs, wantPIDs)
	}
	if st, ok := s1.ManagedService("svc-mem-1"); !ok || st.RuntimeMemoryGB == nil || *st.RuntimeMemoryGB != 4.25 {
		t.Fatalf("ManagedService missing RuntimeMemoryGB: ok=%v st=%+v", ok, st)
	}
	if sum := s1.CurrentServiceMemorySummary(); sum.UsedGB != 4.25 {
		t.Fatalf("CurrentServiceMemorySummary().UsedGB = %v, want 4.25", sum.UsedGB)
	}
	if slice, _, rErr := s1.ReadNodeRuntime(LocalNodeID); rErr != nil || len(slice.Services) != 1 || slice.Services[0].RuntimeMemoryGB == nil || *slice.Services[0].RuntimeMemoryGB != 4.25 {
		t.Fatalf("ReadNodeRuntime missing RuntimeMemoryGB: err=%v services=%+v", rErr, slice.Services)
	}
	rssBits.Store(math.Float64bits(5.75))
	waitBusEvent(t, s1, subCh, &cur, "services.memory", func(ev Event) bool { return strings.Contains(string(ev.Data), "5.75") }, 5*time.Second)
	if sum := s1.CurrentServiceMemorySummary(); sum.UsedGB != 5.75 {
		t.Fatalf("updated CurrentServiceMemorySummary().UsedGB = %v, want 5.75", sum.UsedGB)
	}
	if _, stopErr := s1.StopManagedService("svc-mem-1"); stopErr != nil {
		t.Fatalf("StopManagedService: %+v", stopErr)
	}
	s1.localOwner.cacheMu.Lock()
	_, stillSampled := s1.localOwner.memByID["svc-mem-1"]
	s1.localOwner.cacheMu.Unlock()
	if stillSampled {
		t.Fatal("memByID was not pruned after service stopped")
	}
}
