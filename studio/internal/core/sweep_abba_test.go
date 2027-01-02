package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
)

type scriptedSweepThermalSampler struct {
	readings []platforms.ThermalReading
	idx      int
}

func (s *scriptedSweepThermalSampler) Sample(context.Context) platforms.ThermalReading {
	if len(s.readings) == 0 {
		return platforms.ThermalReading{}
	}
	pos := min(s.idx, len(s.readings)-1)
	s.idx++
	return s.readings[pos]
}

func (s *scriptedSweepThermalSampler) Close() {}

func sweepThermalSample(tempC, freqHz float64) platforms.ThermalReading {
	return platforms.ThermalReading{
		Available: true, Source: "fake",
		SensorTemps: map[string]float64{"gpu": tempC},
		SensorFreqs: map[string]float64{"cpu0": freqHz},
	}
}

type scriptedSweepTarget struct {
	reportFor func(seq int, req StandaloneStartRequest) ReportCompareMetrics
	runs      []StandaloneStartRequest
	reqByPath map[string]StandaloneStartRequest
	stopped   int
}

func (f *scriptedSweepTarget) Online() bool                                   { return true }
func (f *scriptedSweepTarget) PreflightItem(StandaloneStartRequest) *ApiError { return nil }
func (f *scriptedSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	return BuildSweepItems("llama-cpp", base, axes, nil)
}
func (f *scriptedSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	return EngineState{ServiceID: fmt.Sprintf("svc-%d", len(f.runs)+1), State: "running", ModelName: req.Model, EngineName: req.Engine, Endpoint: "http://127.0.0.1:18080"}, []string{"llama-server"}, nil
}
func (f *scriptedSweepTarget) WaitReady(_ context.Context, serviceID string) (EngineState, *ApiError) {
	return EngineState{ServiceID: serviceID, State: "running", Endpoint: "http://127.0.0.1:18080"}, nil
}
func (f *scriptedSweepTarget) LogTail(string) []string { return []string{"ready"} }
func (f *scriptedSweepTarget) StartRun(_ context.Context, _ string, _ EngineState, req StandaloneStartRequest, bundle, _ string) (string, *ApiError) {
	if f.reqByPath == nil {
		f.reqByPath = map[string]StandaloneStartRequest{}
	}
	f.runs = append(f.runs, clone(req))
	tid := fmt.Sprintf("task-%s-%d", bundle, len(f.runs))
	f.reqByPath["/fake/results/"+tid] = clone(req)
	return tid, nil
}
func (f *scriptedSweepTarget) RunTask(taskID string) (RunTask, bool) {
	rp := "/fake/results/" + taskID
	return RunTask{TaskId: taskID, State: "done", RunId: ptr("run-" + taskID), RunPath: &rp, Exit: &RunExit{ExitCode: 0, Completeness: ptr("complete")}}, true
}
func (f *scriptedSweepTarget) CancelRun(string)                     {}
func (f *scriptedSweepTarget) RunComplete(string) (bool, *ApiError) { return true, nil }
func (f *scriptedSweepTarget) StopService(_ context.Context, _, _ string) *ApiError {
	f.stopped++
	return nil
}
func (f *scriptedSweepTarget) Report(_ context.Context, runPath string) (sweepReport, *ApiError) {
	req := f.reqByPath[runPath]
	m := f.reportFor(len(f.runs), req)
	return sweepReport{ReportPath: runPath + "/studio.json", RunID: "run-" + runPath, Metrics: m, Exclusivity: "exclusive"}, nil
}

func makeThreeItemSweepRecord(id, reasoningMode string, disableTiebreak bool) SweepRecord {
	base := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 8192}
	reqA := clone(base)
	reqB := clone(base)
	reqB.ExtraArgs = []string{"-fa", "on"}
	reqC := clone(base)
	reqC.ExtraArgs = []string{"-ub", "128"}
	return SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: id, NodeID: LocalNodeID, State: SweepStateRunning,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: SweepBundle,
		ReasoningMode: reasoningMode, SpeedFloorTPS: 20, Base: base, DisableTiebreakABBA: disableTiebreak,
		Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`), CapturedAt: now(), OS: "linux", Arch: "amd64"},
		Items: []SweepItem{
			{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: reqA, Values: map[RunParamField]string{RunParamFlashAttn: "off"}}, Round: sweepParamRound},
			{SweepPlanItem: SweepPlanItem{Index: 1, Status: SweepItemPending, Request: reqB, Values: map[RunParamField]string{RunParamFlashAttn: "on"}}, Round: sweepParamRound},
			{SweepPlanItem: SweepPlanItem{Index: 2, Status: SweepItemPending, Request: reqC, Values: map[RunParamField]string{RunParamUBatchSize: "128"}}, Round: sweepParamRound},
		},
	}
}

func TestSweepFastScreenSkipsABBAWhenWinnerClear(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	tgt := &scriptedSweepTarget{
		reportFor: func(_ int, req StandaloneStartRequest) ReportCompareMetrics {
			spd := 45.0
			if slices.Contains(req.ExtraArgs, "-fa") {
				spd = 56.0
			} else if slices.Contains(req.ExtraArgs, "-ub") {
				spd = 38.0
			}
			return ReportCompareMetrics{
				QualityComplete: ptr(true), Passed: ptr(int64(95)), Valid: ptr(int64(100)), Rate: ptr(0.95),
				DecodeTokensPerSecond: ptr(spd), OutputTokensPerSecond: ptr(spd), PeakMemoryBytes: ptr(4e9),
			}
		},
	}
	s.sweepTarget = tgt
	rec := makeThreeItemSweepRecord("sw-clear", catalog.RecommendationReasoningMode, false)
	if err := s.saveSweep(&rec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
	s.runSweep(t.Context(), &rec)

	if rec.State != SweepStateCompleted || len(tgt.runs) != 3 || rec.Tiebreak != nil {
		t.Fatalf("expected single-round fast screen (3 runs, no tiebreak), got state=%q runs=%d tb=%+v", rec.State, len(tgt.runs), rec.Tiebreak)
	}
	if rec.Recommendation == nil || rec.Recommendation.Index == nil || *rec.Recommendation.Index != 1 {
		t.Fatalf("expected item 1 recommended, got %+v", rec.Recommendation)
	}
}

func TestSweepCloseTopTwoRunsABBAWithWashoutAndFlipsRecommendation(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	cur := time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)
	var slept time.Duration
	clk := &tuning.WashoutClock{
		Now:   func() time.Time { return cur },
		Sleep: func(_ context.Context, d time.Duration) error { cur = cur.Add(d); slept += d; return nil },
	}
	sampler := &scriptedSweepThermalSampler{readings: []platforms.ThermalReading{sweepThermalSample(48.0, 3.0e9)}}
	s.sweepTiebreakHooks = &SweepTiebreakHooks{Sampler: sampler, Clock: clk}

	tgt := &scriptedSweepTarget{
		reportFor: func(seq int, req StandaloneStartRequest) ReportCompareMetrics {
			isFA := slices.Contains(req.ExtraArgs, "-fa")
			isUB := slices.Contains(req.ExtraArgs, "-ub")
			spd := 50.5
			if seq <= 3 {
				if isFA {
					spd = 49.8
				} else if isUB {
					spd = 36.0
				}
			} else {
				if isFA {
					spd = 54.5
				} else {
					spd = 49.5
				}
			}
			return ReportCompareMetrics{
				QualityComplete: ptr(true), Passed: ptr(int64(95)), Valid: ptr(int64(100)), Rate: ptr(0.95),
				DecodeTokensPerSecond: ptr(spd), OutputTokensPerSecond: ptr(spd), PeakMemoryBytes: ptr(4e9),
			}
		},
	}
	s.sweepTarget = tgt
	rec := makeThreeItemSweepRecord("sw-abba-flip", catalog.RecommendationReasoningMode, false)
	if err := s.saveSweep(&rec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
	s.runSweep(t.Context(), &rec)

	if rec.State != SweepStateCompleted {
		t.Fatalf("expected completed sweep, got %q", rec.State)
	}
	if len(tgt.runs) != 7 || tgt.stopped != 7 {
		t.Fatalf("expected 3 fast-screen + 4 ABBA runs (7 total, 7 stops), got runs=%d stopped=%d", len(tgt.runs), tgt.stopped)
	}
	if slept < 20*time.Second {
		t.Fatalf("expected >=20s washout wait, got %v", slept)
	}
	if rec.Tiebreak == nil || rec.Tiebreak.State != SweepTiebreakDone || rec.Tiebreak.Result == nil {
		t.Fatalf("expected completed tiebreak, got %+v", rec.Tiebreak)
	}
	res := rec.Tiebreak.Result
	if res.Status != tuning.TiebreakStatusConfirmed || res.WinnerSide != "b" || !res.Flipped || res.Verdict != tuning.VerdictPassed {
		t.Fatalf("expected B confirmed flip, got %+v", res)
	}
	if rec.Recommendation == nil || rec.Recommendation.Index == nil || *rec.Recommendation.Index != 1 || rec.Recommendation.Reason != SweepReasonABBAConfirmed {
		t.Fatalf("expected recommendation flipped to item 1 (abba_confirmed), got %+v", rec.Recommendation)
	}
	if *rec.Items[0].Metrics.DecodeTokensPerSecond != 50.5 || *rec.Items[1].Metrics.DecodeTokensPerSecond != 49.8 {
		t.Fatalf("fast-screen item metrics must stay immutable: item0=%.2f item1=%.2f", *rec.Items[0].Metrics.DecodeTokensPerSecond, *rec.Items[1].Metrics.DecodeTokensPerSecond)
	}
	ranked := rec.RankWithPreference(SweepPrefRecommended)
	if len(ranked.Qualified) < 2 || ranked.Qualified[0] != 1 || ranked.Qualified[1] != 0 || ranked.Explanation.ReasonCode != SweepReasonABBAConfirmed || ranked.Explanation.Tiebreak == nil {
		t.Fatalf("RankWithPreference mismatch: %+v", ranked)
	}
	reloaded, loadErr := s.LoadSweep(rec.ID)
	if loadErr != nil || reloaded.Tiebreak == nil || reloaded.Tiebreak.Result == nil || reloaded.Recommendation == nil || *reloaded.Recommendation.Index != 1 {
		t.Fatalf("reloaded sweep mismatch: err=%+v tb=%+v rec=%+v", loadErr, reloaded.Tiebreak, reloaded.Recommendation)
	}
}

func TestSweepTiebreakThermalCarryoverLeaningAndLiveProgress(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	cur := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	clk := &tuning.WashoutClock{
		Now:   func() time.Time { return cur },
		Sleep: func(_ context.Context, d time.Duration) error { cur = cur.Add(d); return nil },
	}
	pol := tuning.DefaultCloseWinnerPolicy()
	pol.Washout.MinSeconds, pol.Washout.MaxSeconds = 5, 5
	sampler := &scriptedSweepThermalSampler{readings: []platforms.ThermalReading{
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(62.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
		sweepThermalSample(50.0, 3.0e9),
	}}
	s.sweepTiebreakHooks = &SweepTiebreakHooks{Policy: &pol, Sampler: sampler, Clock: clk}
	tgt := &scriptedSweepTarget{
		reportFor: func(seq int, req StandaloneStartRequest) ReportCompareMetrics {
			isFA := slices.Contains(req.ExtraArgs, "-fa")
			isUB := slices.Contains(req.ExtraArgs, "-ub")
			spd, mem := 50.2, 4.0e9
			if seq <= 3 {
				if isFA {
					spd, mem = 49.8, 5.0e9
				} else if isUB {
					spd = 35.0
				}
			} else if isFA {
				spd = 56.0
			}
			return ReportCompareMetrics{
				QualityComplete: ptr(true), Passed: ptr(int64(95)), Valid: ptr(int64(100)), Rate: ptr(0.95),
				DecodeTokensPerSecond: ptr(spd), OutputTokensPerSecond: ptr(spd), PeakMemoryBytes: ptr(mem),
			}
		},
	}
	s.sweepTarget = tgt
	rec := makeThreeItemSweepRecord("sw-hot-leaning", catalog.RecommendationReasoningMode, false)
	if err := s.saveSweep(&rec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
	s.runSweep(t.Context(), &rec)

	if rec.Tiebreak == nil || rec.Tiebreak.Result == nil || rec.Tiebreak.Result.Status != tuning.TiebreakStatusInconclusive || rec.Tiebreak.Result.Verdict != tuning.VerdictLeaning {
		t.Fatalf("expected inconclusive leaning tiebreak, got %+v", rec.Tiebreak)
	}
	if !slices.Contains(rec.Tiebreak.Result.Reasons, "thermal_carryover") {
		t.Fatalf("expected thermal_carryover reason, got %v", rec.Tiebreak.Result.Reasons)
	}
	if rec.Recommendation == nil || rec.Recommendation.Index == nil || *rec.Recommendation.Index != 0 || rec.Recommendation.Reason != SweepReasonABBALeaning {
		t.Fatalf("expected deterministic winner 0 kept with abba_leaning, got %+v", rec.Recommendation)
	}

	running := makeThreeItemSweepRecord("sw-live", catalog.RecommendationReasoningMode, false)
	for i := range running.Items {
		running.Items[i].Status = SweepItemDone
		running.Items[i].StartedAt = cur.Add(-time.Duration(3-i) * time.Minute).Format(time.RFC3339Nano)
		running.Items[i].FinishedAt = cur.Add(-time.Duration(2-i) * time.Minute).Format(time.RFC3339Nano)
	}
	running.Tiebreak = &SweepTiebreakABBA{
		State: SweepTiebreakRunning, Stage: SweepStageTiebreakWashout,
		ItemAIndex: 0, ItemBIndex: 1, ActiveBlock: "abba_b_1", ActiveItemIndex: ptr(1),
		CompletedBlocks: 1, TotalBlocks: 4, StartedAt: cur.Format(time.RFC3339Nano),
	}
	lp := BuildSweepLiveProgress(running, nil, cur.Add(10*time.Second))
	if lp.RemainingItems != 3 || lp.ActiveItem == nil || lp.ActiveItem.Stage != SweepStageTiebreakWashout || lp.ActiveItem.ItemIndex != 1 {
		t.Fatalf("unexpected tiebreak live progress: %+v", lp)
	}
	if lp.EstimatedRemainingMS == nil || *lp.EstimatedRemainingMS <= 0 {
		t.Fatalf("expected positive ETA while 3 tiebreak blocks remain, got %+v", lp.EstimatedRemainingMS)
	}
	if lp.OverallFraction <= 0.5 || lp.OverallFraction >= 0.7 {
		t.Fatalf("expected overall fraction ~4/7, got %.3f", lp.OverallFraction)
	}
	runningNoDur := makeThreeItemSweepRecord("sw-live-nodur", catalog.RecommendationReasoningMode, false)
	for i := range runningNoDur.Items {
		runningNoDur.Items[i].Status = SweepItemDone
	}
	runningNoDur.Tiebreak = running.Tiebreak
	lpNoDur := BuildSweepLiveProgress(runningNoDur, nil, cur.Add(10*time.Second))
	if lpNoDur.EstimatedRemainingMS != nil {
		t.Fatalf("expected nil ETA when duration cannot be estimated, got %d", *lpNoDur.EstimatedRemainingMS)
	}

	optOut := makeThreeItemSweepRecord("sw-optout", catalog.RecommendationReasoningMode, true)
	tgt2 := &scriptedSweepTarget{
		reportFor: func(_ int, _ StandaloneStartRequest) ReportCompareMetrics {
			return ReportCompareMetrics{
				QualityComplete: ptr(true), Passed: ptr(int64(95)), Valid: ptr(int64(100)), Rate: ptr(0.95),
				DecodeTokensPerSecond: ptr(50.0), OutputTokensPerSecond: ptr(50.0), PeakMemoryBytes: ptr(4e9),
			}
		},
	}
	s.sweepTarget = tgt2
	_ = s.saveSweep(&optOut)
	s.runSweep(t.Context(), &optOut)
	if len(tgt2.runs) != 3 || optOut.Tiebreak != nil {
		t.Fatalf("disable_tiebreak_abba should skip runoff: runs=%d tb=%+v", len(tgt2.runs), optOut.Tiebreak)
	}
	if strings.TrimSpace(optOut.State) != SweepStateCompleted {
		t.Fatalf("expected optOut completed, got %q", optOut.State)
	}
}
