package core

import (
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/catalog"
)

func makeDoneSweepItem(idx int, ctxSize int64, passed int64, speed, memGiB float64, lossy bool) SweepItem {
	return SweepItem{
		SweepPlanItem: SweepPlanItem{
			Index:  idx,
			Status: SweepItemDone,
			Request: StandaloneStartRequest{
				Model:       "m.gguf",
				Engine:      "llama-cpp",
				ContextSize: ctxSize,
			},
		},
		Lossy: lossy,
		Metrics: &ReportCompareMetrics{
			QualityComplete:       ptr(true),
			Passed:                ptr(passed),
			Valid:                 ptr(int64(120)),
			Rate:                  ptr(float64(passed) / 120.0),
			DecodeTokensPerSecond: ptr(speed),
			OutputTokensPerSecond: ptr(speed),
			PeakMemoryBytes:       ptr(memGiB * float64(catalog.GiB)),
		},
	}
}

func TestSweepIssue14CanRecommendAndMemoryNoiseTieBreak(t *testing.T) {
	// 1) ReasoningMode=off must never emit or persist a recommendation, including legacy disk fallback.
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	hw := SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)}
	items := []SweepItem{
		makeDoneSweepItem(0, 2048, 25, 50.0, 6.02, false),
		makeDoneSweepItem(1, 4096, 25, 50.3, 6.00, false),
	}

	offRec := SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-off-1", NodeID: LocalNodeID, State: SweepStateCompleted,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: SweepBundle,
		ReasoningMode: ReasoningModeOff, SpeedFloorTPS: 20.0, Base: baseReq, Hardware: hw,
		Items:          items,
		Recommendation: &SweepRecommendation{Index: ptr(1), Reason: SweepReasonTieWithinNoise},
	}
	if offRec.CanRecommend() || offRec.EffectiveRecommendation() != nil {
		t.Fatalf("reasoning_mode=off must not recommend: can=%v eff=%+v", offRec.CanRecommend(), offRec.EffectiveRecommendation())
	}
	if err := s.saveSweep(&offRec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
	if offRec.Recommendation != nil {
		t.Fatalf("saveSweep must strip recommendation when !CanRecommend, got %+v", offRec.Recommendation)
	}

	// Legacy disk sweep.json with reasoning_mode=off and stale recommendation must also strip it on read.
	diskOff := offRec
	diskOff.ID = "sweep-off-disk"
	diskOff.Recommendation = &SweepRecommendation{Index: ptr(1), Reason: SweepReasonTieWithinNoise}
	rawDisk, _ := json.Marshal(diskOff)
	mustWriteFile(t, filepath.Join(ws, "sweeps", diskOff.ID, "sweep.json"), rawDisk, 0o600)
	loadedDisk, apiErr := s.readSweepByID(diskOff.ID)
	if apiErr != nil || loadedDisk.Recommendation != nil {
		t.Fatalf("disk fallback must strip recommendation when !CanRecommend: rec=%+v err=%+v", loadedDisk.Recommendation, apiErr)
	}

	// 2) With ReasoningMode=on, 2K vs 4K both at 25/120 with speeds within 3% noise and 4K only 0.33% lower RSS
	// (pure sampling jitter < 1% band) must keep baseline 2K (index 0) instead of flipping randomly to 4K!
	onRec := SweepRecord{
		State: SweepStateCompleted, ReasoningMode: " ON ", SpeedFloorTPS: 20.0, Items: items,
	}
	if !onRec.CanRecommend() {
		t.Fatal("expected normalized ReasoningMode ' ON ' to satisfy CanRecommend")
	}
	eff := onRec.EffectiveRecommendation()
	if eff == nil || eff.Index == nil || *eff.Index != 0 || eff.Reason != SweepReasonTieWithinNoise {
		t.Fatalf("expected baseline 2K (index 0) under RSS jitter, got %+v", eff)
	}

	// 3) Real memory reduction (>1%, e.g. 5.40 GiB vs 6.00 GiB) at equal speed still cleanly picks lower memory!
	realMemItems := []SweepItem{
		makeDoneSweepItem(0, 4096, 80, 50.0, 6.00, false),
		makeDoneSweepItem(1, 4096, 80, 50.0, 5.40, false),
	}
	memRec := SweepRecord{State: SweepStateCompleted, ReasoningMode: catalog.RecommendationReasoningMode, SpeedFloorTPS: 20.0, Items: realMemItems}
	memEff := memRec.EffectiveRecommendation()
	if memEff == nil || memEff.Index == nil || *memEff.Index != 1 || memEff.Reason != SweepReasonTieLowerMemory {
		t.Fatalf("expected genuine lower-memory item 1 with tie_lower_memory, got %+v", memEff)
	}

	// 4) Non-finite PeakMemoryBytes or Inf speed must be marked unranked safely.
	badItem := makeDoneSweepItem(2, 4096, 80, math.Inf(1), 4.0, false)
	badMem := makeDoneSweepItem(3, 4096, 80, 40.0, math.NaN(), false)
	if !SweepUnranked(badItem, SweepSpeedDecode) || !SweepUnranked(badMem, SweepSpeedDecode) {
		t.Fatal("expected non-finite speed/memory items to be unranked")
	}
}

func TestRankSweepItemsWithPreferenceAndExplanation(t *testing.T) {
	items := []SweepItem{
		// #0: 2K, 92/120, 40 tok/s, 5.0 GiB (lossless, lowest memory)
		makeDoneSweepItem(0, 2048, 92, 40.0, 5.0, false),
		// #1: 4K, 96/120, 45 tok/s, 6.0 GiB (lossless, best quality -> recommended winner)
		makeDoneSweepItem(1, 4096, 96, 45.0, 6.0, false),
		// #2: 8K, 94/120, 60 tok/s, 7.0 GiB (lossy, fastest + largest context)
		makeDoneSweepItem(2, 8192, 94, 60.0, 7.0, true),
		// #3: 16K, 98/120, 12 tok/s, 8.0 GiB (below 20 tok/s floor)
		makeDoneSweepItem(3, 16384, 98, 12.0, 8.0, false),
	}

	rec := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefRecommended)
	if rec.Explanation.WinnerIndex == nil || *rec.Explanation.WinnerIndex != 1 {
		t.Fatalf("recommended winner = %+v, want 1", rec.Explanation)
	}
	if rec.Explanation.RunnerUpIndex == nil || *rec.Explanation.RunnerUpIndex != 0 {
		t.Fatalf("recommended runner-up = %+v, want 0", rec.Explanation)
	}
	if rec.Explanation.QualityDelta == nil || *rec.Explanation.QualityDelta != 4 {
		t.Fatalf("expected quality delta +4, got %+v", rec.Explanation.QualityDelta)
	}
	if rec.Explanation.SpeedDeltaPct == nil || *rec.Explanation.SpeedDeltaPct != 12.5 {
		t.Fatalf("expected speed delta +12.5%%, got %+v", rec.Explanation.SpeedDeltaPct)
	}
	if rec.Explanation.MemoryDeltaBytes == nil || *rec.Explanation.MemoryDeltaBytes != float64(catalog.GiB) {
		t.Fatalf("expected memory delta +1 GiB, got %+v", rec.Explanation.MemoryDeltaBytes)
	}
	if rec.Explanation.ContextDelta == nil || *rec.Explanation.ContextDelta != 2048 {
		t.Fatalf("expected context delta +2048, got %+v", rec.Explanation.ContextDelta)
	}
	if len(rec.BelowFloor) != 1 || rec.BelowFloor[0] != 3 {
		t.Fatalf("expected item 3 below floor, got %v", rec.BelowFloor)
	}

	fast := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefFastest)
	if fast.Explanation.WinnerIndex == nil || *fast.Explanation.WinnerIndex != 2 || !fast.Explanation.Lossy || fast.Explanation.ReasonCode != SweepReasonFastest {
		t.Fatalf("expected fastest winner 2 (lossy), got %+v", fast.Explanation)
	}
	if fast.Explanation.RunnerUpIndex == nil || *fast.Explanation.RunnerUpIndex != 1 || *fast.Explanation.QualityDelta != -2 {
		t.Fatalf("expected fastest runner-up 1 with quality delta -2, got %+v", fast.Explanation)
	}

	lowMem := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefLowestMemory)
	if lowMem.Explanation.WinnerIndex == nil || *lowMem.Explanation.WinnerIndex != 0 || lowMem.Explanation.ReasonCode != SweepReasonLowestMemory {
		t.Fatalf("expected lowest_memory winner 0, got %+v", lowMem.Explanation)
	}
	if lowMem.Explanation.MemoryDeltaBytes == nil || *lowMem.Explanation.MemoryDeltaBytes != -float64(catalog.GiB) {
		t.Fatalf("expected memory delta -1 GiB vs runner-up 1, got %+v", lowMem.Explanation.MemoryDeltaBytes)
	}

	bigCtx := RankSweepItemsWithPreference(items, 20.0, SweepSpeedDecode, SweepPrefLargestContext)
	if bigCtx.Explanation.WinnerIndex == nil || *bigCtx.Explanation.WinnerIndex != 2 || bigCtx.Explanation.ReasonCode != SweepReasonLargestContext {
		t.Fatalf("expected largest_context winner 2, got %+v", bigCtx.Explanation)
	}
	if bigCtx.Explanation.ContextDelta == nil || *bigCtx.Explanation.ContextDelta != 4096 {
		t.Fatalf("expected context delta +4096 vs runner-up 1, got %+v", bigCtx.Explanation.ContextDelta)
	}

	none := RankSweepItemsWithPreference(items, 100.0, SweepSpeedDecode, SweepPrefRecommended)
	if none.Explanation.WinnerIndex != nil || none.Explanation.ReasonCode != SweepReasonNoQualified || len(none.BelowFloor) != 4 {
		t.Fatalf("expected no_qualified when floor > all speeds, got %+v", none)
	}
}

func TestSweepLiveIntraGroupProgressAndETA(t *testing.T) {
	base := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	recStart := base.Format(time.RFC3339Nano)
	it0Start := base.Format(time.RFC3339Nano)
	it0End := base.Add(60 * time.Second).Format(time.RFC3339Nano)
	it1Start := base.Add(60 * time.Second).Format(time.RFC3339Nano)
	curCaseStart := base.Add(88 * time.Second).Format(time.RFC3339Nano)

	rec := SweepRecord{
		ID:        "sweep-live-1",
		State:     SweepStateRunning,
		CreatedAt: recStart,
		Items: []SweepItem{
			{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemDone}, StartedAt: it0Start, FinishedAt: it0End},
			{SweepPlanItem: SweepPlanItem{Index: 1, Status: SweepItemRunning}, TaskID: "task-item-1", RunID: "run-item-1", StartedAt: it1Start},
			{SweepPlanItem: SweepPlanItem{Index: 2, Status: SweepItemPending}},
		},
	}
	detail := &RunTaskDetail{
		Task: RunTask{TaskId: "task-item-1", State: "running", RunId: ptr("run-item-1"), StartedAt: &it1Start},
		Progress: &RunProgress{
			Phase:              ptr("formal"),
			Done:               5,
			Total:              ptr(int64(10)),
			CurrentCaseId:      ptr("case-6"),
			CanSkipCurrentCase: true,
			Cases: []CaseProgress{
				{CaseId: "case-1", State: "completed", DurationMs: ptr(6000.0)},
				{CaseId: "case-2", State: "completed", DurationMs: ptr(6000.0)},
				{CaseId: "case-3", State: "completed", DurationMs: ptr(6000.0)},
				{CaseId: "case-4", State: "completed", DurationMs: ptr(6000.0)},
				{CaseId: "case-5", State: "completed", DurationMs: ptr(6000.0)},
				{CaseId: "case-6", State: "running", StartedAt: &curCaseStart},
			},
		},
	}

	// At t+90s: item 0 took 60s; item 1 is at 5/10 cases (case-6 elapsed 2s, avg 6s -> active ETA = 4s + 4*6s = 28s).
	// Overall fraction = (1 + 0.5) / 3 = 0.5; Overall ETA = 28s (active) + 60s (1 pending * avg item 60s) = 88s.
	prog := BuildSweepLiveProgress(rec, detail, base.Add(90*time.Second))
	if prog.CompletedItems != 1 || prog.FinishedItems != 1 || prog.TotalItems != 3 || prog.RemainingItems != 2 {
		t.Fatalf("unexpected counts: %+v", prog)
	}
	if math.Abs(prog.OverallFraction-0.5) > 1e-6 {
		t.Fatalf("expected overall fraction 0.5, got %.4f", prog.OverallFraction)
	}
	if prog.ActiveItem == nil || prog.ActiveItem.Stage != SweepStageBenchmark || prog.ActiveItem.CompletedCases != 5 || *prog.ActiveItem.TotalCases != 10 {
		t.Fatalf("unexpected active item progress: %+v", prog.ActiveItem)
	}
	if prog.ActiveItem.CurrentCaseID != "case-6" || *prog.ActiveItem.CurrentCaseElapsedMS != 2000 || *prog.ActiveItem.EstimatedRemainingMS != 28000 || !prog.ActiveItem.CanSkipCurrentCase {
		t.Fatalf("unexpected active case timing: %+v", prog.ActiveItem)
	}
	if prog.EstimatedRemainingMS == nil || *prog.EstimatedRemainingMS != 88000 {
		t.Fatalf("expected overall sweep ETA 88000ms, got %+v", prog.EstimatedRemainingMS)
	}

	// Verify Service.LoadSweep attaches LiveProgress for an active sweep and saveSweep never persists it.
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	rec.SchemaVersion = sweepSchemaVersion
	rec.NodeID = LocalNodeID
	rec.Family = "llama-cpp"
	rec.Bundle = SweepBundle
	rec.Base = baseReq
	rec.Hardware = SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)}
	for i := range rec.Items {
		rec.Items[i].Request = baseReq
	}
	rec.Items[1].LiveProgress = prog.ActiveItem
	if err := s.saveSweep(&rec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
	s.withLock(func() {
		s.activeSweep = rec.ID
		s.runs = append(s.runs, &runEntry{Task: detail.Task, Progress: detail.Progress})
	})
	loaded, apiErr := s.LoadSweep(rec.ID)
	if apiErr != nil || loaded.Items[1].LiveProgress == nil || loaded.Items[1].LiveProgress.CompletedCases != 5 {
		t.Fatalf("expected LoadSweep to attach live intra-group progress, got item=%+v err=%+v", loaded.Items[1], apiErr)
	}
}
