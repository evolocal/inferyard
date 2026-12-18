package core

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"testing"
)

func smokeMetrics(passed, valid int64, complete bool) ReportCompareMetrics {
	return ReportCompareMetrics{
		Passed: ptr(passed), Valid: ptr(valid), QualityComplete: ptr(complete),
		DecodeTokensPerSecond: ptr(45.0), OutputTokensPerSecond: ptr(45.0), PeakMemoryBytes: ptr(float64(1 << 30)),
	}
}

func runInterruptedSmokeResume(t *testing.T, id string, setup func(*fakeSweepTarget, *SweepRecord)) (SweepRecord, *fakeSweepTarget) {
	t.Helper()
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	env.s.sweepTarget = f
	rec := sweepRunnerRecord(id, 1000)
	rec.State = SweepStateInterrupted
	rec.SmokeEnabled, rec.SmokeMinPassRate = true, SweepDefaultSmokeMinPassRate
	rec.Items[0].Status = SweepItemRunning
	setup(f, &rec)
	mustAPI(t, env.s.saveSweep(&rec))
	_, apiErr := env.s.ContinueSweep(context.Background(), id, false)
	mustAPI(t, apiErr)
	waitSweepDone(t, env.s.sweepDone)
	got, apiErr := env.s.LoadSweep(id)
	mustAPI(t, apiErr)
	return got, f
}

func TestNormalizeSmokeConfigAndLegacyCompat(t *testing.T) {
	if r, err := normalizeSmokeConfig(false, 1.5); err != nil || r != 0 {
		t.Fatalf("disabled smoke must zero threshold: r=%v err=%v", r, err)
	}
	if r, err := normalizeSmokeConfig(true, 0); err != nil || r != SweepDefaultSmokeMinPassRate {
		t.Fatalf("default threshold = %v err=%v", r, err)
	}
	if r, err := normalizeSmokeConfig(true, 0.8); err != nil || r != 0.8 {
		t.Fatalf("explicit threshold = %v err=%v", r, err)
	}
	for _, bad := range []float64{-0.1, 1.01, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := normalizeSmokeConfig(true, bad); err == nil || err.Code != "invalid_input" {
			t.Fatalf("expected invalid_input for %v, got %v", bad, err)
		}
	}

	env := newSweepStoreEnv(t, "", 1, 0)
	legacyPath := filepath.Join(env.ws, "sweeps", "legacy1", "sweep.json")
	legacyJSON := `{"schema_version":1,"id":"legacy1","node_id":"local","state":"completed","created_at":"2026-11-30T01:00:00Z","updated_at":"2026-11-30T01:05:00Z","family":"llama-cpp","base":{"model":"m","engine":"e","context_size":8192},"axes":[],"bundle":"zh-core","speed_floor_tps":20,"hardware":{"hardware":{"apple_silicon":true},"captured_at":"2026-11-30T01:00:00Z","os":"darwin","arch":"arm64"},"items":[{"index":0,"status":"done","request":{"model":"m","engine":"e","context_size":8192},"round":2}]}`
	mustWriteFile(t, legacyPath, []byte(legacyJSON), 0o644)
	got, apiErr := env.s.LoadSweep("legacy1")
	mustAPI(t, apiErr)
	if got.SmokeEnabled || got.SmokeMinPassRate != 0 || got.Items[0].Status != SweepItemDone {
		t.Fatalf("legacy record corrupted: %+v", got)
	}

	bad := sweepFixture("bad-smoke", now())
	bad.SmokeEnabled, bad.SmokeMinPassRate = true, 1.5
	if err := env.s.saveSweep(&bad); err == nil || err.Code != "invalid_input" {
		t.Fatalf("expected invalid_input on bad smoke_min_pass_rate, got %v", err)
	}

	blocked := sweepFixture("blocked-save", now())
	blocked.SmokeEnabled, blocked.SmokeMinPassRate = true, SweepDefaultSmokeMinPassRate
	blocked.Items[0].Status, blocked.Items[0].SmokeReason = SweepItemSmokeBlocked, SweepSmokeReasonBelowThreshold
	mustAPI(t, env.s.saveSweep(&blocked))
	loaded, apiErr := env.s.LoadSweep("blocked-save")
	mustAPI(t, apiErr)
	if loaded.Items[0].Status != SweepItemSmokeBlocked || loaded.Items[0].SmokeReason != SweepSmokeReasonBelowThreshold {
		t.Fatalf("smoke_blocked round-trip failed: %+v", loaded.Items[0])
	}
}

func TestSweepSmokeBlocksBelowThresholdAndReusesService(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.smokeMetrics = map[int64]ReportCompareMetrics{
		1000: smokeMetrics(12, 24, true),  // 50% < 75% -> blocked
		2000: smokeMetrics(24, 24, false), // incomplete -> blocked
		3000: smokeMetrics(18, 24, true),  // 75% == 75% -> passes -> zh-core on same service
	}
	f.smokeRunFail[4000] = true // smoke run failed -> blocked
	rec := sweepRunnerRecord("smoke-screen", 1000, 2000, 3000, 4000)
	rec.ReasoningMode, rec.SpeedFloorTPS = ReasoningModeOn, 20
	rec.SmokeEnabled, rec.SmokeMinPassRate = true, SweepDefaultSmokeMinPassRate

	waitSweepDone(t, startFakeSweep(t, env.s, f, rec))
	got, apiErr := env.s.LoadSweep("smoke-screen")
	mustAPI(t, apiErr)

	want := []string{SweepItemSmokeBlocked, SweepItemSmokeBlocked, SweepItemDone, SweepItemSmokeBlocked}
	for i, st := range want {
		if got.Items[i].Status != st {
			t.Fatalf("item %d status = %s, want %s (%+v)", i, got.Items[i].Status, st, got.Items[i])
		}
	}
	if got.Items[0].SmokeReason != SweepSmokeReasonBelowThreshold || got.Items[0].SmokeReportPath == "" || *got.Items[0].SmokeMetrics.Passed != 12 {
		t.Fatalf("item 0 smoke evidence missing: %+v", got.Items[0])
	}
	if got.Items[1].SmokeReason != SweepSmokeReasonQualityMissing || got.Items[3].SmokeReason != SweepSmokeReasonRunFailed || got.Items[3].Error == nil {
		t.Fatalf("unexpected smoke reasons: item1=%+v item3=%+v", got.Items[1], got.Items[3])
	}
	if !slices.Equal(f.fullRuns, []string{"svc-3000"}) || !slices.Equal(f.started, []string{"svc-1000", "svc-2000", "svc-3000", "svc-4000"}) || len(f.stopped) != 4 || f.active != 0 {
		t.Fatalf("service/run mismatch: full=%v started=%v stopped=%v active=%d", f.fullRuns, f.started, f.stopped, f.active)
	}
	if !got.Items[2].SmokePassed || got.Items[2].SmokeReportPath == "" || got.Items[2].ReportPath == "" {
		t.Fatalf("passed item missing evidence: %+v", got.Items[2])
	}
	if got.Recommendation == nil || got.Recommendation.Index == nil || *got.Recommendation.Index != 2 {
		t.Fatalf("recommendation must pick item 2: %+v", got.Recommendation)
	}
	if r := RankSweepItems(got.Items, got.SpeedFloorTPS, nil); !slices.Equal(r.Qualified, []int{2}) || len(r.BelowFloor) != 0 || len(r.Unranked) != 0 {
		t.Fatalf("blocked items leaked into ranking: %+v", r)
	}
}

func TestSweepSmokeResumeThreeStates(t *testing.T) {
	t.Run("state1_smoke_passed_interrupted_in_full_skips_smoke", func(t *testing.T) {
		env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
		f.smokeMetrics = map[int64]ReportCompareMetrics{1000: smokeMetrics(20, 24, true)}
		f.block = true
		rec := sweepRunnerRecord("resume-s1", 1000)
		rec.SmokeEnabled, rec.SmokeMinPassRate = true, SweepDefaultSmokeMinPassRate
		done := startFakeSweep(t, env.s, f, rec)

		if <-f.runStarted != "smoke-task-svc-1000" || <-f.runStarted != "task-svc-1000" {
			t.Fatal("unexpected task start sequence")
		}
		env.s.mu.Lock()
		env.s.sweepCancel()
		env.s.mu.Unlock()
		waitSweepDone(t, done)

		interrupted, apiErr := env.s.LoadSweep("resume-s1")
		mustAPI(t, apiErr)
		if interrupted.State != SweepStateInterrupted || !interrupted.Items[0].SmokePassed || interrupted.Items[0].RunPath != "/runs/svc-1000" {
			t.Fatalf("unexpected interrupted state: %+v", interrupted.Items[0])
		}
		f.block = false
		_, apiErr = env.s.ContinueSweep(context.Background(), "resume-s1", false)
		mustAPI(t, apiErr)
		waitSweepDone(t, env.s.sweepDone)
		got, apiErr := env.s.LoadSweep("resume-s1")
		mustAPI(t, apiErr)
		if got.State != SweepStateCompleted || got.Items[0].Status != SweepItemDone || !got.Items[0].SmokePassed || len(f.smokeRuns) != 1 || len(f.fullRuns) != 2 {
			t.Fatalf("state1 resume mismatch: item=%+v smoke=%v full=%v", got.Items[0], f.smokeRuns, f.fullRuns)
		}
	})

	t.Run("state1_smoke_passed_and_full_complete_finishes_without_service", func(t *testing.T) {
		got, f := runInterruptedSmokeResume(t, "resume-s1-done", func(f *fakeSweepTarget, rec *SweepRecord) {
			f.complete["/runs/svc-1000"] = true
			rec.Items[0].SmokePassed = true
			rec.Items[0].SmokeMetrics = ptr(smokeMetrics(20, 24, true))
			rec.Items[0].RunPath = "/runs/svc-1000"
		})
		if got.Items[0].Status != SweepItemDone || len(f.started) != 0 || len(f.smokeRuns) != 0 || len(f.fullRuns) != 0 {
			t.Fatalf("expected 0 restarts: item=%+v started=%v smoke=%v full=%v", got.Items[0], f.started, f.smokeRuns, f.fullRuns)
		}
	})

	t.Run("state2_complete_smoke_blocked_without_service", func(t *testing.T) {
		got, f := runInterruptedSmokeResume(t, "resume-s2-block", func(f *fakeSweepTarget, rec *SweepRecord) {
			f.complete["/runs/smoke-svc-1000"] = true
			f.smokeMetrics = map[int64]ReportCompareMetrics{1000: smokeMetrics(10, 24, true)}
			rec.Items[0].SmokeTaskID, rec.Items[0].SmokeRunID, rec.Items[0].SmokeRunPath = "smoke-task-svc-1000", "smoke-run-svc-1000", "/runs/smoke-svc-1000"
		})
		if got.Items[0].Status != SweepItemSmokeBlocked || got.Items[0].SmokeReason != SweepSmokeReasonBelowThreshold || len(f.started) != 0 || len(f.smokeRuns) != 0 || len(f.fullRuns) != 0 {
			t.Fatalf("state2 block failed: item=%+v started=%v smoke=%v full=%v", got.Items[0], f.started, f.smokeRuns, f.fullRuns)
		}
	})

	t.Run("state2_complete_smoke_passes_then_runs_full_only", func(t *testing.T) {
		got, f := runInterruptedSmokeResume(t, "resume-s2-pass", func(f *fakeSweepTarget, rec *SweepRecord) {
			f.complete["/runs/smoke-svc-1000"] = true
			f.smokeMetrics = map[int64]ReportCompareMetrics{1000: smokeMetrics(21, 24, true)}
			rec.Items[0].SmokeTaskID, rec.Items[0].SmokeRunPath = "smoke-task-svc-1000", "/runs/smoke-svc-1000"
		})
		if got.Items[0].Status != SweepItemDone || !got.Items[0].SmokePassed || len(f.smokeRuns) != 0 || !slices.Equal(f.fullRuns, []string{"svc-1000"}) || len(f.started) != 1 {
			t.Fatalf("state2 pass failed: item=%+v smoke=%v full=%v started=%v", got.Items[0], f.smokeRuns, f.fullRuns, f.started)
		}
	})

	t.Run("state2_incomplete_smoke_reruns_and_archives_prior", func(t *testing.T) {
		got, f := runInterruptedSmokeResume(t, "resume-s2-rerun", func(f *fakeSweepTarget, rec *SweepRecord) {
			f.complete["/runs/smoke-svc-1000"] = false
			f.smokeMetrics = map[int64]ReportCompareMetrics{1000: smokeMetrics(22, 24, true)}
			rec.Items[0].SmokeTaskID, rec.Items[0].SmokeRunID, rec.Items[0].SmokeRunPath = "old-smoke-task", "old-smoke-run", "/runs/smoke-svc-1000"
		})
		it := got.Items[0]
		if it.Status != SweepItemDone || !it.SmokePassed || !slices.Contains(it.PriorTaskIDs, "old-smoke-task") || !slices.Contains(it.PriorRunIDs, "old-smoke-run") || !slices.Contains(it.PriorRunPaths, "/runs/smoke-svc-1000") || len(f.smokeRuns) != 1 || len(f.fullRuns) != 1 || len(f.started) != 1 {
			t.Fatalf("state2 rerun failed: item=%+v smoke=%v full=%v started=%v", it, f.smokeRuns, f.fullRuns, f.started)
		}
	})
}

func TestSweepCancelOwnLeftoverRunsCancelsSmokeTaskID(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.tasks["smoke-leftover"] = &RunTask{TaskId: "smoke-leftover", State: "running"}
	rec := sweepRunnerRecord("remote-leftover", 1000)
	rec.NodeID, rec.SmokeEnabled, rec.Items[0].SmokeTaskID = "node-remote-1", true, "smoke-leftover"

	env.s.cancelOwnLeftoverRuns(f, rec)
	if f.tasks["smoke-leftover"].State != "cancelled" {
		t.Fatalf("expected smoke-leftover cancelled, got %+v", f.tasks["smoke-leftover"])
	}
}

func TestSweepComboModeSmokeBlockedNotPromotedToRound2(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.keyFor = func(req StandaloneStartRequest) int64 {
		if req.Model == "weak.gguf" {
			return 1000
		}
		if req.ContextSize == 16384 {
			return 3000
		}
		return 2000
	}
	f.smokeMetrics = map[int64]ReportCompareMetrics{
		1000: smokeMetrics(6, 24, true),
		2000: smokeMetrics(21, 24, true),
		3000: smokeMetrics(22, 24, true),
	}
	f.metrics = map[int64]ReportCompareMetrics{
		2000: smokeMetrics(98, 120, true),
		3000: smokeMetrics(100, 120, true),
	}
	rec := SweepRecord{
		ID: "combo-smoke", NodeID: LocalNodeID, State: SweepStateRunning, CreatedAt: now(),
		Bundle: SweepBundle, ReasoningMode: ReasoningModeOn, SpeedFloorTPS: 20,
		SmokeEnabled: true, SmokeMinPassRate: SweepDefaultSmokeMinPassRate, Mode: SweepModeCombo,
		Base:     StandaloneStartRequest{Model: "weak.gguf", Engine: "llama-cpp", ContextSize: 8192},
		Hardware: SweepHardware{Hardware: json.RawMessage(`{"apple_silicon":true}`), CapturedAt: now(), OS: "darwin", Arch: "arm64"},
		Combo: &SweepCombo{
			Engines: []string{"llama-cpp"}, Models: []string{"weak.gguf", "strong.gguf"},
			ContextSize: 8192, PromoteK: 2, TieQuestions: SweepTieQuestions,
			Round2Axes: []SweepFamilyAxes{{Family: "llama-cpp", Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"16384"}}}}},
		},
		Items: []SweepItem{
			{SweepPlanItem: SweepPlanItem{Index: 0, Family: "llama-cpp", Status: SweepItemPending, Request: StandaloneStartRequest{Model: "weak.gguf", Engine: "llama-cpp", ContextSize: 8192}}, Round: sweepComboRound},
			{SweepPlanItem: SweepPlanItem{Index: 1, Family: "llama-cpp", Status: SweepItemPending, Request: StandaloneStartRequest{Model: "strong.gguf", Engine: "llama-cpp", ContextSize: 8192}}, Round: sweepComboRound},
		},
	}

	waitSweepDone(t, startFakeSweep(t, env.s, f, rec))
	got, apiErr := env.s.LoadSweep("combo-smoke")
	mustAPI(t, apiErr)
	if got.State != SweepStateCompleted || got.Items[0].Status != SweepItemSmokeBlocked || got.Items[1].Status != SweepItemDone || !slices.Equal(got.Combo.Promoted, []int{1}) {
		t.Fatalf("combo smoke outcome unexpected: state=%s items=%+v promoted=%v", got.State, got.Items, got.Combo.Promoted)
	}
	if len(got.Items) != 3 || got.Items[2].Round != sweepParamRound || got.Items[2].Parent == nil || *got.Items[2].Parent != 1 || got.Items[2].Status != SweepItemDone {
		t.Fatalf("round 2 unexpected: %+v", got.Items)
	}
	entries, ledgerErr := env.s.TuningLedgerEntries()
	if ledgerErr != nil || len(entries) == 0 || slices.Contains(f.fullRuns, "svc-1000") {
		t.Fatalf("unexpected ledger or full runs: err=%v entries=%+v full=%v", ledgerErr, entries, f.fullRuns)
	}
	for _, e := range entries {
		if e.Model == "weak.gguf" {
			t.Fatalf("weak.gguf leaked to tuning ledger: %+v", e)
		}
	}
}
