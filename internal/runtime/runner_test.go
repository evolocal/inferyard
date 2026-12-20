package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

func TestRunnerProbePrism(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	res := ExecuteProbe(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, LockPath: filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath: filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if res.ExitCode != 0 || res.Status != "finished" || res.RunID == nil || res.EvidenceDir == nil {
		t.Fatalf("probe failed: %+v", res)
	}
	if !slices.Contains(res.Limitations, "check_only_no_formal_cases") {
		t.Fatalf("limitations = %v, want check_only_no_formal_cases", res.Limitations)
	}
	ev, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	for _, stage := range []string{"ordinary", "stream"} {
		if eff, err := ev.Observation("effective_parameters", stage, ""); err != nil || eff == nil {
			t.Fatalf("effective_parameters(%s) missing: err=%v", stage, err)
		}
	}
}

func TestRunnerSingleRunPrismAndRerun(t *testing.T) {
	env := setupPrismTestEnv(t, 1)
	t.Setenv(hostLockDirEnv, env.lockDir)

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, PreflightFn: env.mockPreflight(),
		SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("single run failed: %+v", res)
	}
	if asString(res.Details["compute_backend"]) != "cpu" || asString(res.Details["compute_backend_label"]) != "CPU" {
		t.Fatalf("unexpected backend details: %#v", res.Details)
	}

	// Same PID rerun must be rejected with rerun_requires_new_service.
	samePID := env.pid
	blocked := ExecuteSingleRun(context.Background(), SingleRunOptions{
		RerunFrom: *res.EvidenceDir, EndpointURL: env.server.srv.URL, ServerPID: &samePID,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if blocked.ExitCode != 2 || !slices.Contains(blocked.Limitations, "rerun_requires_new_service") {
		t.Fatalf("same-PID rerun expected exit 2 rerun_requires_new_service, got %+v", blocked)
	}

	// Valid rerun on a new service process succeeds and records parent observation.
	srv2 := newFakePrismServer(t, env.modelPath)
	srv2.answers = env.server.answers
	newPID, newTicks := env.pid+1000, env.ticks+99
	rerun := ExecuteSingleRun(context.Background(), SingleRunOptions{
		RerunFrom: *res.EvidenceDir, OutputRoot: filepath.Join(env.dir, "rerun-out"),
		EndpointURL: srv2.srv.URL, ServerPID: &newPID,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == newPID {
				return newTicks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if rerun.ExitCode != 0 || rerun.Status != "finished" || rerun.Completeness != "complete" {
		t.Fatalf("rerun failed: %+v", rerun)
	}
	ev, err := evidence.LoadTrialEvidence(*rerun.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("load rerun evidence: %v", err)
	}
	if parentObs, err := ev.Observation("parent", "prepare", ""); err != nil || parentObs == nil || asString(parentObs["run_id"]) != *res.RunID {
		t.Fatalf("parent observation mismatch: obs=%#v err=%v", parentObs, err)
	}
}

func TestRunnerContextSpeedRejected(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	csBundle := filepath.Join(repoRootForTest(t), "benchmarks", "bundles", "zh-context-speed.json")
	cfgRaw, _ := os.ReadFile(env.configPath)
	parsed, _ := canonicaljson.ParseStrict(cfgRaw)
	cfg := parsed.(map[string]any)
	asMap(cfg["bundle"])["path"] = csBundle
	asMap(cfg["bundle"])["version"] = "2026.10.1"
	cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
	_ = os.WriteFile(env.configPath, cfgBytes, 0o644)

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, LockPath: filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath: filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler,
	})
	if res.ExitCode != 2 || res.Status != "blocked" || !slices.Contains(res.Limitations, "context_speed_requires_new_plan_and_batch") {
		t.Fatalf("expected context_speed rejection, got %+v", res)
	}
}

func TestRunnerCancellationSealsIncomplete(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var once sync.Once
	env.server.onChat = func(w http.ResponseWriter, r *http.Request, _ map[string]any) bool {
		if env.server.chatCount == 2 {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			once.Do(cancel)
			<-r.Context().Done()
			return true
		}
		return false
	}
	res := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath: env.configPath, LockPath: filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath: filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if res.ExitCode != 130 || res.Status != "interrupted" || res.Completeness != "incomplete" || res.EvidenceDir == nil {
		t.Fatalf("expected exit 130 interrupted incomplete with evidence dir, got %+v", res)
	}
	if reasons, err := evidence.VerifyManifest(*res.EvidenceDir); err != nil || len(reasons) != 0 {
		t.Fatalf("VerifyManifest on cancelled run failed: err=%v reasons=%v", err, reasons)
	}
}

func TestRunnerDirtyLockAndManualRecovery(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	l, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatal(err)
	}
	token, err := l.MarkDirty("old-run-id", "http://127.0.0.1:9999", 999991, 111, "old-req", "run")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Release()

	blocked := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if blocked.ExitCode != 2 || !slices.Contains(blocked.Limitations, "dirty_service_requires_bound_recovery") {
		t.Fatalf("expected dirty_service_requires_bound_recovery, got %+v", blocked)
	}

	recovered := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath: env.configPath, LockPath: lockPath, StatePath: statePath,
		RecoveryToken: token, RecoveryNote: "restarted server cleanly",
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if recovered.ExitCode != 0 || recovered.Status != "finished" {
		t.Fatalf("recovered run failed: %+v", recovered)
	}
	ev, err := evidence.LoadTrialEvidence(*recovered.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatal(err)
	}
	if recObs, err := ev.Observation("recovery", "post_idle", ""); err != nil || recObs == nil || asString(recObs["dirty_token"]) != token {
		t.Fatalf("expected recovery observation with token %s, got %#v err=%v", token, recObs, err)
	}
}

func TestBatchRunnerParityPlanHandoffAndResume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	env := setupPrismTestEnv(t, 0)
	planDir := writeTestBatchPlanFromEnv(t, env, 2, true)
	batchOut := filepath.Join(t.TempDir(), "batch-out")
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	var sealedEvents atomic.Int32
	emitter := evidence.NewLiveEventEmitter(func(eventType string, _ map[string]any) {
		if eventType == "batch_trial_sealed" {
			sealedEvents.Add(1)
		}
	})

	step1 := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir: planDir, OutputRoot: batchOut, LockPath: lockPath, StatePath: statePath,
		LiveEvents: emitter, PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if step1.ExitCode != 3 || step1.Status != "awaiting_handoff" || step1.Completeness != "incomplete" || sealedEvents.Load() != 2 {
		t.Fatalf("batch step1 unexpected: %+v sealedEvents=%d", step1, sealedEvents.Load())
	}

	srvB := newFakePrismServer(t, env.modelPath)
	srvB.answers = env.server.answers
	pidB, ticksB := env.pid+3000, env.ticks+300
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	var once sync.Once
	srvB.onChat = func(w http.ResponseWriter, r *http.Request, _ map[string]any) bool {
		if srvB.chatCount == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut\"},\"finish_reason\":null}]}\n\n"))
				fl.Flush()
			}
			once.Do(cancelB)
			<-r.Context().Done()
			return true
		}
		return false
	}
	ticksBFn := func(pid int) (int64, error) {
		if pid == pidB {
			return ticksB, nil
		}
		return 0, os.ErrNotExist
	}
	step2 := ExecuteBatchRun(ctxB, BatchRunOptions{
		PlanDir: planDir, OutputRoot: batchOut, Workload: "wl-b", EndpointURL: srvB.srv.URL, ServerPID: &pidB,
		HandoffNote: "switched to wl-b service", LockPath: lockPath, StatePath: statePath,
		LiveEvents: emitter, PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler,
		EnvironmentFn: mockEnvSnapshot, ProcessStartTicksFn: ticksBFn,
	})
	runPaths, _ := step2.Details["runs"].([]string)
	if step2.ExitCode != 130 || step2.Status != "interrupted" || len(runPaths) != 3 {
		t.Fatalf("batch step2 unexpected: %+v", step2)
	}

	needResume := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir: planDir, OutputRoot: batchOut, LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
	})
	if needResume.ExitCode != 3 || needResume.Status != "resume_required" {
		t.Fatalf("expected resume_required exit 3, got %+v", needResume)
	}

	srvB.mu.Lock()
	srvB.onChat = nil
	srvB.mu.Unlock()
	step3 := ExecuteBatchRun(context.Background(), BatchRunOptions{
		ResumeFrom: runPaths[2], LockPath: lockPath, StatePath: statePath, LiveEvents: emitter,
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot, ProcessStartTicksFn: ticksBFn,
	})
	finalRuns, _ := step3.Details["runs"].([]string)
	if step3.ExitCode != 0 || step3.Status != "finished" || len(finalRuns) != 4 {
		t.Fatalf("batch resume unexpected: %+v", step3)
	}
	for _, rdir := range finalRuns {
		verifyRunDir(t, rdir, false)
	}
	if _, ok, err := analysis.VerifyBatch(context.Background(), batchOut); err != nil || !ok {
		t.Fatalf("VerifyBatch failed: ok=%v err=%v", ok, err)
	}
}

func TestBatchAlwaysFinalizesDBStatusOnEveryExit(t *testing.T) {
	t.Parallel()
	env := setupPrismTestEnv(t, 0)
	plan1 := writeTestBatchPlanFromEnv(t, env, 1, false, 200.0)
	planBudget := writeTestBatchPlanFromEnv(t, env, 3, false, 200.0)

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	nilSampler := func(platforms.TrialSamplerSink, map[string]any, map[string]any, bool) platforms.LiveSampler { return nil }
	ticksFn := func(pid int) (int64, error) {
		if pid == env.pid {
			return env.ticks, nil
		}
		return 0, os.ErrNotExist
	}

	for i, mode := range []string{"finished", "blocked", "interrupted", "error_rethrow", "error_internal", "budget_exhausted"} {
		t.Run(mode, func(t *testing.T) {
			batchDir := filepath.Join(ws, fmt.Sprintf("batch-%d-%s", i, mode))
			lockDir := filepath.Join(ws, fmt.Sprintf("lock-%d", i))
			_ = os.MkdirAll(lockDir, 0o700)

			ctx := context.Background()
			var cancel context.CancelFunc
			planDir, preflight, envFn, wantStatus := plan1, env.mockPreflight(), mockEnvSnapshot, mode

			switch mode {
			case "blocked":
				preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
					return PreflightResult{}, &evidence.PreflightError{Code: "service_endpoint_unreachable"}
				}
			case "interrupted":
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
					cancel()
					return PreflightResult{}, context.Canceled
				}
			case "error_rethrow":
				wantStatus = "error"
				preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
					return PreflightResult{}, &evidence.UnsupportedFormatError{Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3}}
				}
			case "error_internal":
				wantStatus = "error"
				preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
					return PreflightResult{}, errors.New("synthetic_internal_error")
				}
			case "budget_exhausted":
				planDir = planBudget
				st, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
					PlanDir: planBudget, OutputRoot: batchDir, SourceIdentity: strings.Repeat("d", 64),
				})
				if err != nil {
					t.Fatalf("OpenOrCreateBatchState: %v", err)
				}
				sealBatchRunFixture(t, st, asMapSlice(st.Plan["trials"])[0], fmt.Sprintf("20261220T000000Z-%032x", i+1), 199.65, true)
				var envCalls atomic.Int32
				envFn = func(context.Context) (map[string]any, error) {
					if envCalls.Add(1) == 1 {
						time.Sleep(380 * time.Millisecond)
					}
					return mockEnvSnapshot(context.Background())
				}
			}

			out, runErr := runBatch(ctx, BatchRunOptions{
				PlanDir: planDir, OutputRoot: batchDir,
				LockPath: filepath.Join(lockDir, hostlock.LockFileName), StatePath: filepath.Join(lockDir, hostlock.StateFileName),
				WorkspaceDB: wdb, SamplerFactory: nilSampler, PreflightFn: preflight,
				EnvironmentFn: envFn, ProcessStartTicksFn: ticksFn, SourceIdentity: strings.Repeat("d", 64),
			})
			rec, found, gErr := wdb.GetBatch(context.Background(), filepath.Base(batchDir))
			if gErr != nil || !found || rec.Status != wantStatus || strings.TrimSpace(rec.FinishedAt) == "" {
				t.Fatalf("mode=%s: rec=%+v found=%v gErr=%v (out=%+v runErr=%v)", mode, rec, found, gErr, out, runErr)
			}
		})
	}
}

func TestColdWireLogsDroppedAndInlineL05MatchesOfflineQuantiles(t *testing.T) {
	// 2 cases x 12 blocks => 22 pooled intervals (>=20 so p95 is active), including 0ns batched & 5s (>MaxUint32 ns) overflow.
	caseDeltas := [][]int64{
		{0, 500, 1_500_000, 3_000_000, 4_500_000, 6_000_000, 7_500_000, 9_000_000, 10_500_000, 12_000_000, 5_000_000_000},
		{2_000_000, 4_000_000, 6_000_000, 8_000_000, 10_000_000, 12_000_000, 14_000_000, 16_000_000, 18_000_000, 20_000_000, 22_000_000},
	}
	var clockMu sync.Mutex
	var curClock int64 = 1_000_000_000
	advance := func(d int64) { clockMu.Lock(); curClock += d; clockMu.Unlock() }
	clock := func() int64 { clockMu.Lock(); defer clockMu.Unlock(); return curClock }

	env := setupPrismTestEnv(t, 0)
	var srvMu sync.Mutex
	var caseIdx int
	var inFormal bool
	chunkSeen := make(chan struct{}, 1)

	env.server.onChat = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		prompt := ""
		if msgs, _ := body["messages"].([]any); len(msgs) > 0 {
			prompt = asString(asMap(msgs[0])["content"])
		}
		if prompt != "计算1+1米" && prompt != "计算2+2米" {
			advance(1_000_000)
			return false
		}
		srvMu.Lock()
		inFormal = true
		cIdx := caseIdx
		caseIdx++
		srvMu.Unlock()
		deltas := caseDeltas[cIdx%len(caseDeltas)]

		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		ansNum := "2"
		if prompt == "计算2+2米" {
			ansNum = "4"
		}
		for i := 0; i <= len(deltas); i++ {
			tok := " "
			if i == len(deltas)-1 {
				tok = ansNum
			} else if i == len(deltas) {
				tok = "米"
			}
			if i > 0 {
				advance(deltas[i-1])
			} else {
				advance(1_000_000)
			}
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", tok)
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-chunkSeen:
			case <-r.Context().Done():
				return true
			}
		}
		advance(1_000_000)
		_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":10,"prompt_ms":5.0,"predicted_n":12,"predicted_ms":100.0},"usage":{"prompt_tokens":10,"completion_tokens":12}}` + "\n\ndata: [DONE]\n\n"))
		if fl != nil {
			fl.Flush()
		}
		srvMu.Lock()
		inFormal = false
		srvMu.Unlock()
		return true
	}

	var liveMu sync.Mutex
	var liveCnt, liveSeq0 int
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if eventType != "trial_event" {
			return
		}
		if row, _ := payload["row"].(map[string]any); row == nil || row["event_type"] != "content" {
			return
		} else {
			liveMu.Lock()
			liveCnt++
			if row["seq"] == int64(0) {
				liveSeq0++
			}
			liveMu.Unlock()
		}
		srvMu.Lock()
		f := inFormal
		srvMu.Unlock()
		if f {
			select {
			case chunkSeen <- struct{}{}:
			default:
			}
		}
	})

	planDir := writeTestBatchPlanFromEnv(t, env, 1, false)
	state, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planDir, OutputRoot: env.outDir})
	if err != nil {
		t.Fatalf("OpenOrCreateBatchStateWithOptions: %v", err)
	}
	trial := asMapSlice(state.Plan["trials"])[0]
	outcome, err := RunTrial(context.Background(), TrialOptions{
		Plan: state.Plan, TrialID: asString(trial["trial_id"]), Loaded: state.Workloads[asString(trial["workload_id"])],
		OutputRoot: env.outDir, LiveEvents: emitter,
		Dependencies: &TrialDependencies{
			Preflight: env.mockPreflight(), Sampler: mockMemorySampler, Environment: mockEnvSnapshot,
			LockPath: filepath.Join(env.lockDir, "host.lock"), StatePath: filepath.Join(env.lockDir, "host.state.json"),
			ClockNS: clock,
		},
	})
	if err != nil || outcome.Code != 0 || outcome.Path == "" {
		t.Fatalf("RunTrial failed: err=%v outcome=%+v", err, outcome)
	}
	liveMu.Lock()
	if liveCnt < 24 || liveSeq0 != liveCnt {
		t.Fatalf("expected >=24 live content deltas with seq=0, got total=%d seq0=%d", liveCnt, liveSeq0)
	}
	liveMu.Unlock()

	ev, _ := evidence.LoadTrialEvidence(outcome.Path, evidence.LoadOptions{})
	events, _, _ := ev.Events()
	for _, e := range events {
		switch e["event_type"] {
		case "native_wire", "lab_wire", "block_arrived", "content", "reasoning":
			t.Fatalf("cold events.jsonl must not contain %v", e["event_type"])
		}
	}

	td := verifyRunDir(t, outcome.Path, true)
	var allOffline []float64
	for _, ds := range caseDeltas {
		for _, d := range ds {
			allOffline = append(allOffline, float64(d)/1e6)
		}
	}
	slices.Sort(allOffline)
	wantMin, wantMax := allOffline[0], allOffline[len(allOffline)-1]
	wantP50 := allOffline[int(math.Ceil(float64(len(allOffline))*0.5))-1]
	wantP95 := allOffline[int(math.Ceil(float64(len(allOffline))*0.95))-1]

	iv, _ := reporting.DashboardView(td.Summary, td.Requests, td.Samples)["output_block_intervals"].(map[string]any)
	if iv == nil || iv["min"] != wantMin || iv["p50"] != wantP50 || iv["p95"] != wantP95 || iv["max"] != wantMax || iv["p95_reason"] != nil {
		t.Fatalf("output_block_intervals mismatch: got=%#v want=(%v,%v,%v,%v)", iv, wantMin, wantP50, wantP95, wantMax)
	}
	foundBatched := false
	for _, obs := range td.Summary["metric_observations"].([]map[string]any) {
		if obs["metric_id"] == "L05" && obs["statistic"] == "pooled_min" {
			if lims, _ := obs["limitations"].([]string); slices.Contains(lims, "arrival_timestamps_batched") {
				foundBatched = true
			}
		}
	}
	if !foundBatched {
		t.Fatal("expected arrival_timestamps_batched limitation on pooled L05")
	}
	for i, ds := range caseDeltas {
		ref := make([]float64, len(ds))
		for j, d := range ds {
			ref[j] = float64(d) / 1e6
		}
		wantDist := analysis.Distribution(ref)
		gotL05 := analysis.RequestTiming(td.Requests[i])["L05"].(map[string]any)["distribution"].(map[string]any)
		for _, k := range []string{"sample_count", "min", "p50", "p95", "max", "p95_reason", "p95_exploratory"} {
			if gotL05[k] != wantDist[k] {
				t.Fatalf("req[%d] L05.%s = %#v, want %#v", i, k, gotL05[k], wantDist[k])
			}
		}
	}
}

func TestCollectBudgetsDeduplicatesPromptsAndBracketsLabIdentity(t *testing.T) {
	instanceID := strings.Repeat("1", 32)
	var identityHits, budgetHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lab/v1/identity":
			identityHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol": evidence.LabProtocolVersion, "server_instance_id": instanceID,
				"engine": adapters.KVMemAdapterID, "build_id": "lab-v1.2.3",
				"model":           map[string]any{"kind": "gguf", "sha256": strings.Repeat("a", 64), "bytes": 1024},
				"template_sha256": strings.Repeat("b", 64),
				"capabilities":    map[string]any{"lifecycle": true, "request_cancel": true, "request_id": true, "token_budget": true, "effective_parameters": true},
			})
		case "/lab/v1/lifecycle":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol": evidence.LabProtocolVersion, "server_instance_id": instanceID,
				"snapshot_seq": 1, "poisoned": false, "active_total": 0,
				"stages":   map[string]any{"accepted_waiting": 0, "preparing": 0, "prefilling": 0, "decoding": 0, "output_draining": 0, "releasing": 0},
				"requests": []any{},
			})
		case "/lab/v1/token-budget":
			budgetHits.Add(1)
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			prompt := ""
			if msgs, ok := reqBody["messages"].([]any); ok && len(msgs) > 0 {
				prompt = asString(asMap(msgs[0])["content"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"protocol": evidence.LabProtocolVersion, "server_instance_id": instanceID,
				"input_tokens": len(prompt) + 5, "context_size": 4096,
				"template_sha256": strings.Repeat("b", 64), "template_prompt_sha256": strings.Repeat("c", 64),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := map[string]any{
		"engine":     map[string]any{"adapter": adapters.KVMemAdapterID, "release": "lab-v1.2.3", "observation_mode": "auto"},
		"model":      map[string]any{"display_name": "demo-lab", "kind": "gguf", "sha256": strings.Repeat("a", 64), "bytes": int64(1024), "template_sha256": strings.Repeat("b", 64)},
		"conditions": map[string]any{"context_size": int64(4096), "threads": int64(4), "threads_batch": int64(8), "slots": int64(1), "cache_policy": "disabled"},
		"generation": map[string]any{"temperature": 0.0, "top_p": 1.0, "top_k": int64(40), "min_p": 0.0, "presence_penalty": 0.0, "repeat_penalty": 1.0, "seed": int64(42), "seed_support": "supported", "max_tokens": int64(128), "reasoning_mode": "off", "stop": []any{"STOP"}},
		"execution":  map[string]any{"idle_wait_seconds": int64(5), "warmup_count": int64(1), "probe_prompt": "shared-probe", "warmup_prompt": "shared-warmup"},
	}
	bundle := map[string]any{"cases": []any{
		map[string]any{"case_id": "c1", "prompt": "prompt-alpha"},
		map[string]any{"case_id": "c2", "prompt": "prompt-beta"},
		map[string]any{"case_id": "c3", "prompt": "prompt-alpha"},
	}}
	adapter, err := adapters.NewLabAdapter(adapters.KVMemAdapterID, srv.URL, adapters.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer adapter.Close()
	if _, err := adapter.VerifyProperties(context.Background(), cfg); err != nil {
		t.Fatalf("VerifyProperties: %v", err)
	}
	identityHits.Store(0)

	res, err := CollectBudgets(context.Background(), adapter, cfg, bundle, []string{"c1", "c2", "c3", "c1", "c2", "c3"}, "run")
	if err != nil {
		t.Fatalf("CollectBudgets: %v", err)
	}
	if budgetHits.Load() != 3 || identityHits.Load() != 2 {
		t.Fatalf("hits: budget=%d identity=%d, want 3 and 2", budgetHits.Load(), identityHits.Load())
	}
	var b1, b3 map[string]any
	for _, e := range asMapSlice(res["entries"]) {
		switch asString(e["case_id"]) {
		case "c1":
			b1 = asMap(e["budget"])
		case "c3":
			b3 = asMap(e["budget"])
		}
	}
	if b1 == nil || b3 == nil {
		t.Fatalf("missing c1/c3 budgets")
	}
	b1["mutated_sentinel"] = true
	if _, leaked := b3["mutated_sentinel"]; leaked {
		t.Fatal("deduplicated CollectBudgets entries shared underlying map reference")
	}
}

func TestPrepareServicePrismStartupParametersAndBatchEngineLogForwarding(t *testing.T) {
	if adapters.ObservesBeforeIdle(adapters.PrismAdapterID) {
		t.Fatal("prism_llama_server_v1 must not be in ObservesBeforeIdle")
	}
	appendArgs := func(cfgPath string, extra []string) {
		raw, _ := os.ReadFile(cfgPath)
		parsed, _ := canonicaljson.ParseStrict(raw)
		cfg := parsed.(map[string]any)
		eng := asMap(cfg["engine"])
		args, _ := eng["startup_args"].([]any)
		for _, a := range extra {
			args = append(args, a)
		}
		eng["startup_args"] = args
		out, _ := canonicaljson.MarshalCompact(cfg)
		_ = os.WriteFile(cfgPath, out, 0o644)
	}

	fullLog := "llm_load_tensors: offloaded 0/32 layers to GPU\nllama_context: n_ctx = 4096\nllama_context: flash_attn = enabled\nllama_kv_cache: size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB"
	for _, tc := range []struct {
		name               string
		logText            string
		wantV, wantU, wantM int64
		wantKStatus        string
	}{
		{"verified", fullLog, 6, 0, 0, "verified"},
		{"partial", "llm_load_tensors: offloaded 0/32 layers to GPU\nllama_context: n_ctx = 4096\nllama_kv_cache: type_k = q8_0", 4, 2, 0, "verified"},
		{"mismatch", "llm_load_tensors: offloaded 0/32 layers to GPU\nllama_context: n_ctx = 4096\nllama_context: flash_attn = enabled\nllama_kv_cache: type_k = f16, type_v = q8_0", 5, 0, 1, "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := setupPrismTestEnv(t, 0)
			appendArgs(env.configPath, []string{"-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"})
			logPath := filepath.Join(env.dir, "engine.log")
			_ = os.WriteFile(logPath, []byte(tc.logText), 0o600)

			res := ExecuteSingleRun(context.Background(), SingleRunOptions{
				ConfigPath: env.configPath, EngineLogPath: logPath,
				LockPath: filepath.Join(env.lockDir, hostlock.LockFileName), StatePath: filepath.Join(env.lockDir, hostlock.StateFileName),
				PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
			})
			if res.ExitCode != 0 || res.EvidenceDir == nil {
				t.Fatalf("ExecuteSingleRun failed: %+v", res)
			}
			td, err := analysis.ReadTrial(*res.EvidenceDir, analysis.ReadTrialOptions{AllowUnsealed: false})
			if err != nil {
				t.Fatalf("ReadTrial: %v", err)
			}
			if _, hasFam := asMap(td.Config["engine"])["family"]; hasFam {
				t.Fatal("saved Prism config must not be mutated with engine.family")
			}
			if props, err := td.Evidence.Observation("service_properties", "post_idle", ""); err != nil || len(props) == 0 {
				t.Fatalf("expected post_idle service_properties: err=%v", err)
			}
			if hasCaps, _ := td.Evidence.HasObservation("engine_capabilities", "pre_idle", ""); hasCaps {
				t.Fatal("Prism must not observe local engine_capabilities")
			}
			obs, err := td.Evidence.Observation("startup_parameters", "pre_idle", "")
			if err != nil || asString(obs["family"]) != "llama-cpp" || !asBool(obs["has_startup_log"]) {
				t.Fatalf("unexpected startup_parameters: %#v err=%v", obs, err)
			}
			sum := asMap(obs["summary"])
			gv, _ := strictInt64(sum["verified_count"])
			gu, _ := strictInt64(sum["unverified_count"])
			gm, _ := strictInt64(sum["mismatch_count"])
			if gv != tc.wantV || gu != tc.wantU || gm != tc.wantM || asString(asMap(asMap(obs["parameters"])["kv_cache_type_k"])["status"]) != tc.wantKStatus {
				t.Fatalf("startup_parameters mismatch: got (%d,%d,%d,k=%v) want (%d,%d,%d,k=%s)", gv, gu, gm, asMap(obs["parameters"])["kv_cache_type_k"], tc.wantV, tc.wantU, tc.wantM, tc.wantKStatus)
			}
		})
	}

	// Verify ExecuteBatchRun forwards EngineLogPath to all child trials.
	env := setupPrismTestEnv(t, 0)
	appendArgs(env.configPath, []string{"-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"})
	logPath := filepath.Join(env.dir, "prism-batch.log")
	_ = os.WriteFile(logPath, []byte(fullLog), 0o600)
	planDir := writeTestBatchPlanFromEnv(t, env, 2, false)
	res := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir: planDir, OutputRoot: filepath.Join(env.dir, "batch-out"), EngineLogPath: logPath,
		LockPath: filepath.Join(env.lockDir, hostlock.LockFileName), StatePath: filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn: env.mockPreflight(), SamplerFactory: mockMemorySampler, EnvironmentFn: mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	rawRuns, _ := res.Details["runs"].([]string)
	if res.ExitCode != 0 || res.Status != "finished" || len(rawRuns) != 2 {
		t.Fatalf("ExecuteBatchRun failed: %+v", res)
	}
	for i, runDir := range rawRuns {
		ev, err := evidence.LoadTrialEvidence(runDir, evidence.LoadOptions{AllowUnsealed: false})
		if err != nil {
			t.Fatalf("run[%d] LoadTrialEvidence: %v", i, err)
		}
		obs, err := ev.Observation("startup_parameters", "pre_idle", "")
		sum := asMap(obs["summary"])
		gv, _ := strictInt64(sum["verified_count"])
		gu, _ := strictInt64(sum["unverified_count"])
		gm, _ := strictInt64(sum["mismatch_count"])
		if err != nil || gv != 6 || gu != 0 || gm != 0 {
			t.Fatalf("run[%d] startup_parameters = (%d,%d,%d) err=%v, want (6,0,0)", i, gv, gu, gm, err)
		}
	}
}
