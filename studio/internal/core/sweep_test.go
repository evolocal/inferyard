package core

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/catalog"
)

type fakeSweepTarget struct {
	online              bool
	smokePassRate       float64
	runPassRate         float64
	decodeTPS           float64
	cancelAfter         int
	runsStarted         int
	stopped             []string
	cancelFunc          context.CancelFunc
	lastStartServiceReq StandaloneStartRequest
	lastStartRunReq     StandaloneStartRequest
}

func (f *fakeSweepTarget) Online() bool                                   { return f.online }
func (f *fakeSweepTarget) PreflightItem(StandaloneStartRequest) *ApiError { return nil }
func (f *fakeSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	return BuildSweepItems("llama-cpp", base, axes, nil)
}
func (f *fakeSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	f.lastStartServiceReq = clone(req)
	return EngineState{ServiceID: "svc-sweep", State: "running", ModelName: req.Model, EngineName: req.Engine, Endpoint: "http://127.0.0.1:18080"}, []string{"llama-server"}, nil
}
func (f *fakeSweepTarget) WaitReady(_ context.Context, serviceID string) (EngineState, *ApiError) {
	return EngineState{ServiceID: serviceID, State: "running", Endpoint: "http://127.0.0.1:18080"}, nil
}
func (f *fakeSweepTarget) LogTail(string) []string { return []string{"ready"} }
func (f *fakeSweepTarget) StartRun(_ context.Context, _ string, _ EngineState, req StandaloneStartRequest, bundle, _ string) (string, *ApiError) {
	f.lastStartRunReq = clone(req)
	f.runsStarted++
	if f.cancelAfter > 0 && f.runsStarted == f.cancelAfter && f.cancelFunc != nil {
		f.cancelFunc()
	}
	return "task-" + bundle + "-" + now(), nil
}
func (f *fakeSweepTarget) RunTask(taskID string) (RunTask, bool) {
	runPath := "/fake/results/" + taskID
	return RunTask{TaskId: taskID, State: "done", RunId: ptr("run-" + taskID), RunPath: &runPath, Exit: &RunExit{ExitCode: 0, Completeness: ptr("complete")}}, true
}
func (f *fakeSweepTarget) CancelRun(string)                     {}
func (f *fakeSweepTarget) RunComplete(string) (bool, *ApiError) { return true, nil }
func (f *fakeSweepTarget) StopService(_ context.Context, _, id string) *ApiError {
	f.stopped = append(f.stopped, id)
	return nil
}
func (f *fakeSweepTarget) Report(_ context.Context, runPath string) (sweepReport, *ApiError) {
	pr := f.runPassRate
	if filepath.Base(runPath) != "" && f.smokePassRate >= 0 && containsFold(runPath, "smoke") {
		pr = f.smokePassRate
	}
	m := ReportCompareMetrics{
		Rate: ptr(pr), Passed: ptr(int64(pr * 100)), Valid: ptr(int64(100)),
		DecodeTokensPerSecond: ptr(f.decodeTPS), OutputTokensPerSecond: ptr(f.decodeTPS),
	}
	return sweepReport{ReportPath: runPath + "/studio.json", Metrics: m, Exclusivity: "exclusive"}, nil
}

func containsFold(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (s == sub || filepath.Base(s) == sub || func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	}())
}

func TestSweepPlanExclusionsComboAndRanking(t *testing.T) {
	base := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 8192}
	items, apiErr := BuildSweepItems("llama-cpp", base, []SweepAxis{
		{Field: RunParamBatchSize, Values: []string{"512"}},
		{Field: RunParamUBatchSize, Values: []string{"256", "1024"}},
	}, nil)
	if apiErr != nil || len(items) != 2 {
		t.Fatalf("BuildSweepItems: %+v err=%+v", items, apiErr)
	}
	if items[0].Status != SweepItemPending || items[1].Status != SweepItemExcluded {
		t.Fatalf("expected ubatch>batch excluded, got %+v", items)
	}

	// KV cache quantization without flash-attn on llama-cpp must be excluded.
	kvItems, apiErr := BuildSweepItems("llama-cpp", base, []SweepAxis{
		{Field: RunParamFlashAttn, Values: []string{"off", "on"}},
		{Field: RunParamKVCacheType, Values: []string{"q8_0"}},
	}, nil)
	if apiErr != nil || len(kvItems) != 2 || kvItems[0].Status != SweepItemExcluded || kvItems[1].Status != SweepItemPending {
		t.Fatalf("expected KV without flash-attn excluded, got %+v err=%+v", kvItems, apiErr)
	}

	// Combo planning & finishing.
	engines := []EngineAsset{{Name: "llama-cpp", Family: "llama-cpp"}}
	models := []ModelAsset{{Name: "qwen.gguf", Format: "gguf", Available: true}}
	plan := BuildSweepCombos(SweepComboRequest{Engines: []string{"llama-cpp"}, Models: []string{"qwen.gguf"}, ContextSize: 8192, PromoteK: 1}, engines, models)
	if apiErr := FinishSweepComboPlan(SweepComboRequest{Engines: []string{"llama-cpp"}, Models: []string{"qwen.gguf"}, ContextSize: 8192, PromoteK: 1}, &plan); apiErr != nil || len(plan.Items) != 1 {
		t.Fatalf("FinishSweepComboPlan: %+v err=%+v", plan, apiErr)
	}

	// Ranking & EffectiveRecommendation: lossless winner above floor beats faster lossy or below-floor item.
	scored := []SweepItem{
		{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemDone}, Metrics: &ReportCompareMetrics{QualityComplete: ptr(true), Rate: ptr(0.95), Passed: ptr(int64(95)), Valid: ptr(int64(100)), DecodeTokensPerSecond: ptr(5.0), PeakMemoryBytes: ptr(4e9)}},
		{SweepPlanItem: SweepPlanItem{Index: 1, Status: SweepItemDone}, Lossy: true, Metrics: &ReportCompareMetrics{QualityComplete: ptr(true), Rate: ptr(0.95), Passed: ptr(int64(95)), Valid: ptr(int64(100)), DecodeTokensPerSecond: ptr(60.0), PeakMemoryBytes: ptr(4e9)}},
		{SweepPlanItem: SweepPlanItem{Index: 2, Status: SweepItemDone}, Metrics: &ReportCompareMetrics{QualityComplete: ptr(true), Rate: ptr(0.95), Passed: ptr(int64(95)), Valid: ptr(int64(100)), DecodeTokensPerSecond: ptr(30.0), PeakMemoryBytes: ptr(4e9)}},
	}
	rk := RankSweepItemsBy(scored, 20.0, SweepSpeedDecode, nil)
	if len(rk.Qualified) != 2 || len(rk.BelowFloor) != 1 || rk.BelowFloor[0] != 0 {
		t.Fatalf("unexpected ranking: %+v", rk)
	}
	rec := SweepRecord{State: SweepStateCompleted, ReasoningMode: catalog.RecommendationReasoningMode, SpeedFloorTPS: 20.0, Items: scored}
	eff := rec.EffectiveRecommendation()
	if eff == nil || eff.Index == nil || *eff.Index != 2 || eff.Lossy {
		t.Fatalf("expected lossless item 2 recommended over lossy item 1, got %+v", eff)
	}
}

func TestSweepStoreSQLiteFallbackAndRunnerSmokeGate(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// Save a sweep record in SQLite and a legacy record only on disk; ListSweepsStatus must see both.
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	hw := SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)}
	rec1 := &SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-db-1", NodeID: LocalNodeID, State: SweepStateCompleted,
		CreatedAt: "2026-01-02T00:00:00Z", UpdatedAt: "2026-01-02T00:00:00Z", Family: "llama-cpp", Bundle: "zh-core",
		Base: baseReq, Hardware: hw,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemDone, Request: baseReq}}},
	}
	if apiErr := s.saveSweep(rec1); apiErr != nil {
		t.Fatalf("saveSweep: %+v", apiErr)
	}
	diskRec := SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-disk-2", NodeID: LocalNodeID, State: SweepStateCompleted,
		CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z", Family: "llama-cpp", Bundle: "zh-core",
		Base: baseReq, Hardware: hw,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemDone, Request: baseReq}}},
	}
	rawDisk, _ := json.Marshal(diskRec)
	mustWriteFile(t, filepath.Join(ws, "sweeps", "sweep-disk-2", "sweep.json"), rawDisk, 0o600)

	got, apiErr := s.readSweepByID("sweep-disk-2")
	if apiErr != nil || got.ID != "sweep-disk-2" {
		t.Fatalf("readSweepByID disk fallback failed: %+v err=%+v", got, apiErr)
	}
	list, _, apiErr := s.ListSweepsStatus()
	if apiErr != nil || len(list) != 2 || list[0].ID != "sweep-db-1" || list[1].ID != "sweep-disk-2" {
		t.Fatalf("ListSweepsStatus mismatch: %+v err=%+v", list, apiErr)
	}

	// Execute one sweep item through runSweepItem with smoke gate blocking low smoke pass rate.
	tgt := &fakeSweepTarget{online: true, smokePassRate: 0.2, runPassRate: 0.9, decodeTPS: 45}
	smokeRec := &SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-smoke-1", NodeID: LocalNodeID, State: SweepStateRunning,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
		Base: baseReq, Hardware: hw, SmokeEnabled: true, SmokeMinPassRate: 0.8,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
	}
	must(t, func() error {
		if e := s.saveSweep(smokeRec); e != nil {
			return e
		}
		return nil
	}())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out := s.runSweepItem(ctx, tgt, smokeRec, 0)
	if out != sweepItemNext || smokeRec.Items[0].Status != SweepItemSmokeBlocked || len(tgt.stopped) == 0 {
		t.Fatalf("expected smoke_blocked and service stopped, got out=%+v item=%+v stopped=%v", out, smokeRec.Items[0], tgt.stopped)
	}

	// With passing smoke rate, item completes with metrics.
	tgt2 := &fakeSweepTarget{online: true, smokePassRate: 0.95, runPassRate: 0.92, decodeTPS: 50}
	okRec := &SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-ok-1", NodeID: LocalNodeID, State: SweepStateRunning,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
		Base: baseReq, Hardware: hw, SmokeEnabled: true, SmokeMinPassRate: 0.8,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
	}
	_ = s.saveSweep(okRec)
	_ = s.runSweepItem(ctx, tgt2, okRec, 0)
	if okRec.Items[0].Status != "done" || okRec.Items[0].Metrics == nil || *okRec.Items[0].Metrics.DecodeTokensPerSecond != 50 {
		t.Fatalf("expected done item with decodeTPS=50, got %+v", okRec.Items[0])
	}
}

func TestSplashSweepExpandedAxesValidationAndBuild(t *testing.T) {
	axes := SweepAxesForFamily("splash")
	for _, want := range []RunParamField{
		SweepAxisContextSize,
		RunParamSplashKVFormat,
		RunParamSplashStateFormat,
		RunParamSplashWeights,
		RunParamSplashActivations,
		RunParamSplashVerifyRows,
		RunParamSplashMaxConc,
		RunParamSplashDisableANE,
	} {
		found := false
		for _, a := range axes {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("SweepAxesForFamily(splash) missing %q: %v", want, axes)
		}
	}

	for _, tc := range []struct {
		field RunParamField
		val   string
		want  bool
	}{
		{RunParamSplashStateFormat, "fp32", true},
		{RunParamSplashStateFormat, "bf16", true},
		{RunParamSplashStateFormat, "int8", false},
		{RunParamSplashVerifyRows, "auto", true},
		{RunParamSplashVerifyRows, "all", true},
		{RunParamSplashVerifyRows, "none", false},
		{RunParamSplashDisableANE, "on", true},
		{RunParamSplashDisableANE, "off", true},
		{RunParamSplashDisableANE, "true", false},
	} {
		if got := ValidSweepValue(tc.field, tc.val); got != tc.want {
			t.Errorf("ValidSweepValue(%q, %q) = %v, want %v", tc.field, tc.val, got, tc.want)
		}
	}

	// Base preset carrying --disable-ane must cleanly strip it for the "off" variant and keep it for "on".
	base := StandaloneStartRequest{
		Model:       "Qwen3-8B.gguf",
		Engine:      "Splash · 1.9.1",
		ContextSize: 8192,
		ExtraArgs:   []string{"--disable-ane"},
	}
	items, apiErr := BuildSweepItems("splash", base, []SweepAxis{
		{Field: RunParamSplashStateFormat, Values: []string{"fp32", "bf16"}},
		{Field: RunParamSplashVerifyRows, Values: []string{"auto", "all"}},
		{Field: RunParamSplashDisableANE, Values: []string{"off", "on"}},
	}, nil)
	if apiErr != nil || len(items) != 8 {
		t.Fatalf("BuildSweepItems(splash expanded) = len %d err=%+v", len(items), apiErr)
	}
	hasDisableANE := func(args []string) bool {
		for _, a := range args {
			if a == "--disable-ane" {
				return true
			}
		}
		return false
	}
	for _, it := range items {
		if it.Status != SweepItemPending {
			t.Fatalf("expected pending Splash sweep item, got %+v", it)
		}
		wantANE := it.Values[RunParamSplashDisableANE] == "on"
		if got := hasDisableANE(it.Request.ExtraArgs); got != wantANE {
			t.Fatalf("item %d (%v): has --disable-ane = %v, want %v (args=%v)", it.Index, it.Values, got, wantANE, it.Request.ExtraArgs)
		}
	}
}
