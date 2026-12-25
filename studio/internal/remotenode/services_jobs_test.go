package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

// TestHelperProcess acts as a lightweight loopback fake engine when spawned by service lifecycle tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("INFERYARD_TEST_HELPER_MODE") == "" {
		return
	}
	mode := os.Getenv("INFERYARD_TEST_HELPER_MODE")
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "simulated engine crash")
		os.Exit(7)
	}
	port := os.Getenv("INFERYARD_TEST_HELPER_PORT")
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"qwen-stub"}]}`))
	})
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(2)
	}
	srv := &http.Server{Handler: mux}
	_ = srv.Serve(ln)
	os.Exit(0)
}

func TestReceiptStoreIdentityStopAndTunnelPermissions(t *testing.T) {
	stateDir := t.TempDir()
	var alive atomic.Bool
	alive.Store(true)
	var workerAlive atomic.Bool
	workerAlive.Store(true)
	var mu sync.Mutex
	var signals []string

	ops := proctree.Ops{
		ReadTicks: func(pid int64) (int64, error) {
			switch {
			case pid == 1001 && alive.Load():
				return 555, nil
			case pid == 2002 && workerAlive.Load():
				return 666, nil
			default:
				return 0, os.ErrNotExist
			}
		},
		ReadGroup: func(int64) (int64, error) { return 1001, nil },
		Table: func() ([]proctree.Row, error) {
			rows := []proctree.Row{{PID: 1001, Parent: 1, Group: 1001}}
			if workerAlive.Load() {
				rows = append(rows, proctree.Row{PID: 2002, Parent: 1001, Group: 1001})
			}
			return rows, nil
		},
		ReadParent: func(pid int64) (int64, error) {
			if pid == 2002 {
				return 1001, nil
			}
			return 1, nil
		},
	}
	store := NewReceiptStore(ReceiptStoreOptions{
		StateDir: stateDir, AllowedPorts: []int{9999}, Ops: ops, StopTimeout: 60 * time.Millisecond,
		SignalPID: func(pid int64, sig os.Signal) error {
			mu.Lock()
			signals = append(signals, fmt.Sprintf("%d:%v", pid, sig))
			mu.Unlock()
			if pid == 1001 && sig == os.Kill {
				alive.Store(false)
			}
			if pid == 2002 {
				workerAlive.Store(false)
			}
			return nil
		},
	})

	rec := ServiceRecord{ServiceID: "svc-1", Status: "running", PID: 1001, StartTicks: 555, Port: 49100}
	if err := store.UpsertService(rec); err != nil {
		t.Fatalf("UpsertService: %v", err)
	}
	if !store.AllowsTunnelPort(9999, "") || !store.AllowsTunnelPort(49100, "svc-1") || store.AllowsTunnelPort(49100, "svc-other") || store.AllowsTunnelPort(49101, "") {
		t.Fatalf("AllowsTunnelPort policy mismatch")
	}
	if adopted := store.AdoptedServices(); len(adopted) != 1 || adopted[0].ServiceID != "svc-1" {
		t.Fatalf("AdoptedServices: %+v", adopted)
	}

	// Wrong start ticks -> fail-closed ErrProcessIdentityMismatch
	_ = store.UpsertService(ServiceRecord{ServiceID: "svc-stale", Status: "running", PID: 1001, StartTicks: 999, Port: 49102})
	if store.AllowsTunnelPort(49102, "svc-stale") {
		t.Fatalf("stale service ticks must not allow tunnel port")
	}
	if _, err := store.StopService(context.Background(), "svc-stale", 50*time.Millisecond); !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("expected ErrProcessIdentityMismatch, got %v", err)
	}

	// StopService escalates SIGTERM -> SIGKILL when root ignores SIGTERM, and cleans worker 2002.
	stopped, err := store.StopService(context.Background(), "svc-1", 40*time.Millisecond)
	if err != nil || stopped.Status != "stopped" || stopped.Crashed {
		t.Fatalf("StopService: %+v err=%v", stopped, err)
	}
	mu.Lock()
	joined := strings.Join(signals, ",")
	mu.Unlock()
	if !strings.Contains(joined, fmt.Sprintf("1001:%v", syscall.SIGTERM)) || !strings.Contains(joined, fmt.Sprintf("1001:%v", os.Kill)) || !strings.Contains(joined, "2002:") {
		t.Fatalf("expected SIGTERM->SIGKILL and worker cleanup, got %s", joined)
	}
}

func TestServiceManagerLifecycleProbeStopAndCrash(t *testing.T) {
	// Parameter validation checks
	for _, bad := range []map[string]any{
		{"plan": map[string]any{}},
		{"service_id": "../bad"},
		{"port": json.Number("70000")},
		{"gpu_layers": json.Number("-2")},
		{"threads": json.Number("0")},
		{"ready_timeout": json.Number("0")},
		{"lan_access": "yes"},
		{"extra_args": []any{"--api-key", "secret"}},
	} {
		if _, rpcErr := parseServiceStartParams(bad); rpcErr == nil {
			t.Fatalf("expected parseServiceStartParams error for %+v", bad)
		}
	}

	stateDir := t.TempDir()
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: dbRef})
	var evMu sync.Mutex
	var events []string
	mgr := &ServiceManager{
		stateDir: stateDir, receipts: receipts,
		onEvent: func(f remote.ControlV2Frame) {
			evMu.Lock()
			events = append(events, f.Event)
			evMu.Unlock()
		},
		reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{},
	}
	defer mgr.Close()

	// 1. Healthy fake engine transitions starting -> running with ServedModel, then Stop -> RemoveStopped.
	parsed := parsedServiceStart{serviceID: "svc-live", readyTimeout: 5 * time.Second, extraArgs: []string{}}
	svcDir, port, rpcErr := mgr.reserveServiceSlot(parsed)
	if rpcErr != nil {
		t.Fatalf("reserveServiceSlot: %+v", rpcErr)
	}
	plan := servicePlanResult{
		ServePlan: preparation.ServePlan{
			Argv:        []string{os.Args[0], "-test.run=^TestHelperProcess$"},
			Endpoint:    loopbackPortEndpoint(port),
			Environment: map[string]string{"INFERYARD_TEST_HELPER_MODE": "serve", "INFERYARD_TEST_HELPER_PORT": fmt.Sprintf("%d", port)},
			Family:      "llama-cpp", ModelPath: "/models/stub.gguf",
		},
		Engine: "llama-cpp", EnginePath: os.Args[0],
	}
	rec, rpcErr := mgr.launchPreparedService(parsed, map[string]any{"model_name": "stub"}, svcDir, port, plan)
	if rpcErr != nil || rec.Status != "starting" {
		t.Fatalf("launchPreparedService: %+v err=%+v", rec, rpcErr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := receipts.GetService("svc-live"); err == nil && cur.Status == "running" {
			if cur.ServedModel != "qwen-stub" {
				t.Fatalf("expected served_model=qwen-stub, got %q", cur.ServedModel)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur, err := receipts.GetService("svc-live"); err != nil || cur.Status != "running" {
		t.Fatalf("service did not become running: %+v err=%v", cur, err)
	}
	// RemoveStopped refuses running service
	if err := mgr.RemoveStopped("svc-live"); err == nil {
		t.Fatalf("expected RemoveStopped to refuse running service")
	}
	stopped, err := mgr.Stop(context.Background(), "svc-live", 3*time.Second)
	if err != nil || stopped.Status != "stopped" {
		t.Fatalf("Stop: %+v err=%v", stopped, err)
	}
	if err := mgr.RemoveStopped("svc-live"); err != nil {
		t.Fatalf("RemoveStopped: %v", err)
	}
	if _, err := receipts.GetService("svc-live"); !errors.Is(err, ErrServiceNotFound) {
		t.Fatalf("expected service deleted from DB, got %v", err)
	}

	// 2. Crashing fake engine emits service.exited with exit code.
	crashParsed := parsedServiceStart{serviceID: "svc-crash", readyTimeout: 5 * time.Second, extraArgs: []string{}}
	crashDir, crashPort, rpcErr := mgr.reserveServiceSlot(crashParsed)
	if rpcErr != nil {
		t.Fatalf("reserveServiceSlot crash: %+v", rpcErr)
	}
	crashPlan := servicePlanResult{
		ServePlan: preparation.ServePlan{
			Argv:        []string{os.Args[0], "-test.run=^TestHelperProcess$"},
			Endpoint:    loopbackPortEndpoint(crashPort),
			Environment: map[string]string{"INFERYARD_TEST_HELPER_MODE": "crash"},
			Family:      "llama-cpp",
		},
		Engine: "llama-cpp", EnginePath: os.Args[0],
	}
	_, rpcErr = mgr.launchPreparedService(crashParsed, map[string]any{}, crashDir, crashPort, crashPlan)
	if rpcErr != nil {
		t.Fatalf("launchPreparedService crash: %+v", rpcErr)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := receipts.GetService("svc-crash"); err == nil && cur.Status == "exited" && cur.Crashed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cur, err := receipts.GetService("svc-crash"); err != nil || cur.Status != "exited" || !cur.Crashed {
		t.Fatalf("crashing service did not transition to exited: %+v err=%v", cur, err)
	}
	evMu.Lock()
	hasExited := strings.Contains(strings.Join(events, ","), remote.EventServiceExited)
	evMu.Unlock()
	if !hasExited {
		t.Fatalf("expected service.exited event")
	}
}

func TestJobManagerFIFOQueueCancelAndParamValidation(t *testing.T) {
	// Validate candidate_run & agent_bench parameter guards
	if _, err := validateCandidateRunParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "bundles": []any{"b1", "b1"}}); err == nil {
		t.Fatalf("expected duplicate bundle error")
	}
	if _, err := validateCandidateRunParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "bundles": []any{"b1"}, "reasoning_mode": "invalid"}); err == nil {
		t.Fatalf("expected invalid reasoning_mode error")
	}
	if spec, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "installation": "/inst/installation.json", "engine_family": "mlx-lm", "agent_id": "dima", "context_tier": json.Number("204800")}); err != nil || spec.AgentID != "dima" || spec.ContextTier != 204800 || spec.EngineFamily != "mlx-lm" {
		t.Fatalf("expected local_installation engine allowed for agent_bench, got spec=%+v err=%+v", spec, err)
	}
	if _, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "agent_id": "unknown", "context_tier": json.Number("204800")}); err == nil || err.Message != "agent_driver_unsupported" {
		t.Fatalf("expected agent_driver_unsupported, got %+v", err)
	}
	if _, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "agent_id": "codex", "context_tier": json.Number("65536")}); err == nil || err.Message != "context_unsupported" {
		t.Fatalf("expected context_unsupported, got %+v", err)
	}
	if _, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "agent_id": "dima", "context_tier": json.Number("204800"), "reasoning_mode": "on"}); err == nil || err.Message != "invalid_reasoning_mode" {
		t.Fatalf("expected invalid_reasoning_mode for reasoning_mode=on, got %+v", err)
	}
	for _, badRep := range []any{json.Number("2"), json.Number("-1"), "2"} {
		if _, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "agent_id": "dima", "context_tier": json.Number("204800"), "repeats": badRep}); err == nil || err.Message != "invalid_repeats" {
			t.Fatalf("expected invalid_repeats for repeats=%v, got %+v", badRep, err)
		}
	}
	if spec, err := validateAgentBenchParams(map[string]any{"model_path": "/m.gguf", "engine_path": "/e", "agent_id": "dima", "context_tier": json.Number("204800"), "reasoning_mode": "off", "repeats": json.Number("1")}); err != nil || spec.ReasoningMode != "off" || spec.Repeats != 1 {
		t.Fatalf("expected reasoning_mode=off repeats=1 allowed, got spec=%+v err=%+v", spec, err)
	}

	// FIFO execution + Cancel queued + Cancel running
	stateDir := t.TempDir()
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	block1 := make(chan struct{})
	started1 := make(chan struct{})
	started2 := make(chan struct{})
	jm := &JobManager{
		stateDir: stateDir, dbRef: dbRef, active: map[string]*activeJobEntry{},
		execStandardFn: func(ctx context.Context, req preparedCommandRequest, _ *evidence.LiveEventEmitter) rt.RunResult {
			switch req.FromRun {
			case "/runs/r1":
				close(started1)
				select {
				case <-block1:
					return rt.RunResult{ExitCode: 0, Status: "completed"}
				case <-ctx.Done():
					return rt.RunResult{ExitCode: 130, Status: "cancelled"}
				}
			case "/runs/r2":
				close(started2)
				<-ctx.Done()
				return rt.RunResult{ExitCode: 130, Status: "cancelled"}
			default:
				return rt.RunResult{ExitCode: 0, Status: "completed"}
			}
		},
	}
	defer jm.Close()

	if _, rpcErr := jm.Start(context.Background(), map[string]any{"action": "resume", "from_run": "/runs/r1", "job_id": "job-1"}); rpcErr != nil {
		t.Fatalf("Start job-1: %+v", rpcErr)
	}
	<-started1
	res2, rpcErr := jm.Start(context.Background(), map[string]any{"action": "resume", "from_run": "/runs/r2", "job_id": "job-2"})
	if rpcErr != nil {
		t.Fatalf("Start job-2: %+v", rpcErr)
	}
	if m, _ := res2.(map[string]any); m["state"] != "queued" || m["queued"] != true {
		t.Fatalf("expected job-2 queued, got %+v", res2)
	}
	if _, rpcErr := jm.Start(context.Background(), map[string]any{"action": "resume", "from_run": "/runs/r3", "job_id": "job-3"}); rpcErr != nil {
		t.Fatalf("Start job-3: %+v", rpcErr)
	}
	// Cancel queued job-3 before it ever starts.
	c3, rpcErr := jm.Cancel(map[string]any{"job_id": "job-3"})
	if rpcErr != nil || c3["state"] != "cancelled" {
		t.Fatalf("Cancel queued job-3: %+v err=%+v", c3, rpcErr)
	}
	// Finish job-1 -> job-2 starts -> cancel running job-2.
	close(block1)
	<-started2
	c2, rpcErr := jm.Cancel(map[string]any{"job_id": "job-2"})
	if rpcErr != nil || c2["state"] != "cancelled" {
		t.Fatalf("Cancel running job-2: %+v err=%+v", c2, rpcErr)
	}
	if prog, rpcErr := jm.Progress("job-1"); rpcErr != nil || prog["state"] != "done" {
		t.Fatalf("expected job-1 done, got %+v err=%+v", prog, rpcErr)
	}
	if len(jm.List()) != 3 {
		t.Fatalf("expected 3 jobs in DB, got %d", len(jm.List()))
	}
}

func TestLiveRunTailerCPUPercentRollingWindowAndCoalescer(t *testing.T) {
	runDir := t.TempDir()
	inputsDoc := map[string]any{
		"documents": map[string]any{
			"config":    map[string]any{"payload": map[string]any{"telemetry": map[string]any{"interval_ms": 1000}}},
			"bundle":    map[string]any{"payload": map[string]any{"cases": []any{map[string]any{"case_id": "c1", "category": "reasoning", "prompt": "2+2?", "reference_answer": "4"}}}},
			"selection": map[string]any{"payload": map[string]any{"case_ids": []any{"c1"}}},
		},
	}
	_ = writeAtomicPrivateJSON(filepath.Join(runDir, "inputs.json"), inputsDoc)

	stateDir := t.TempDir()
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	var evMu sync.Mutex
	var progressEvents []map[string]any
	jm := &JobManager{
		stateDir: stateDir, dbRef: dbRef, active: map[string]*activeJobEntry{},
		onEvent: func(f remote.ControlV2Frame) {
			if f.Event == remote.EventJobProgress {
				var doc map[string]any
				if json.Unmarshal(f.Data, &doc) == nil {
					evMu.Lock()
					progressEvents = append(progressEvents, doc)
					evMu.Unlock()
				}
			}
		},
	}
	var recMu sync.Mutex
	record := map[string]any{"job_id": "j-live", "state": "running"}
	var rolling []map[string]any
	emitter, stop := jm.startJobLiveTracker("j-live", record, &recMu, &rolling)

	emitter.Emit("run_created", map[string]any{"run_path": runDir})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": 1, "phase": "formal", "event_type": "request_started", "request_id": "r1", "utc": "2026-01-01T00:00:00Z", "data": map[string]any{"case_id": "c1", "plan_index": 0}}})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": 2, "phase": "formal", "event_type": "content", "request_id": "r1", "data": map[string]any{"text": "The answer is "}}})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": 3, "phase": "formal", "event_type": "content", "request_id": "r1", "data": map[string]any{"text": "4"}}})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": 4, "phase": "formal", "event_type": "request_finished", "request_id": "r1", "utc": "2026-01-01T00:00:01Z", "data": map[string]any{"execution_state": "completed", "t_send_ns": 1_000_000_000, "t_terminal_ns": 1_250_000_000}}})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": 5, "phase": "formal", "event_type": "score", "request_id": "r1", "data": map[string]any{"category": "reasoning", "quality_state": "pass"}}})

	cpuBase := func(seq int, val, user, sys, sNS, eNS int64) map[string]any {
		return map[string]any{
			"seq": seq, "metric_name": "service_cpu_ticks", "capture": "periodic", "collector": "proc", "source": "pid1", "clock_id": "mono", "unit": "ticks", "semantics": "counter",
			"server_pid": 1, "process_start_ticks": 10, "boot_id": "b1", "clock_ticks_per_second": 100,
			"value": val, "read_started_ns": sNS, "read_finished_ns": eNS, "phase": "formal",
			"raw_cpu": map[string]any{"user_ticks": user, "system_ticks": sys},
		}
	}
	emitter.Emit("memory_sample", map[string]any{"row": cpuBase(1, 100, 80, 20, 1_000_000_000, 1_001_000_000)})
	emitter.Emit("memory_sample", map[string]any{"row": cpuBase(2, 150, 120, 30, 2_000_000_000, 2_001_000_000)})
	emitter.Emit("memory_sample", map[string]any{"row": cpuBase(3, 140, 110, 30, 3_000_000_000, 3_001_000_000)}) // counter_reset
	stop()

	recMu.Lock()
	prog, _ := record["progress"].(map[string]any)
	resCopy := append([]map[string]any(nil), rolling...)
	recMu.Unlock()
	if prog["done"] != 1 || prog["total"] != 1 {
		t.Fatalf("unexpected progress summary: %+v", prog)
	}
	cases, _ := prog["cases"].([]map[string]any)
	if len(cases) != 1 || cases[0]["response"] != "The answer is 4" || cases[0]["quality_state"] != "pass" || cases[0]["duration_ms"] != 250.0 {
		t.Fatalf("unexpected case row: %+v", cases)
	}
	if len(resCopy) != 3 || resCopy[0]["missing_reason"] != "baseline_required" || resCopy[1]["value"] != 50.0 || resCopy[2]["missing_reason"] != "counter_reset" {
		t.Fatalf("unexpected CPU percent samples: %+v", resCopy)
	}
	// Verify rolling window caps per-source samples at liveResourceWindow (600).
	many := make([]map[string]any, 650)
	for i := range many {
		many[i] = map[string]any{"seq": i, "source": map[string]any{"metric": "service_rss"}}
	}
	if capped := appendRollingResources(nil, many); len(capped) != liveResourceWindow || capped[0]["seq"] != 50 {
		t.Fatalf("expected rolling window capped at %d starting at seq 50, got len=%d first=%+v", liveResourceWindow, len(capped), capped[0])
	}
	evMu.Lock()
	if len(progressEvents) == 0 {
		t.Fatalf("expected emitted job.progress events")
	}
	evMu.Unlock()
}
