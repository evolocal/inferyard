package pages

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func buildHeadlessComboSweepRecord() core.SweepRecord {
	const ll, mlx = "llama.cpp", "mlx-lm"
	const q4, small, dir = "Qwen3-14B-Q4.gguf", "Qwen3-4B-Q4.gguf", "Qwen3-4B-MLX-4bit"
	type rowSpec struct {
		engine, family, model string
		parent                *int
		fa, kv, status        string
		reason                string
		passed                int64
		tps, peak             float64
	}
	done, excl := core.SweepItemDone, core.SweepItemExcluded
	rows := []rowSpec{
		{engine: ll, family: "llama-cpp", model: q4, status: done, passed: 106, tps: 38.4, peak: 7.2},
		{engine: ll, family: "llama-cpp", model: small, status: done, passed: 98, tps: 61.2, peak: 3.1},
		{engine: ll, family: "llama-cpp", model: dir, status: excl, reason: core.SweepExcludeIncompatible},
		{engine: mlx, family: "mlx-lm", model: q4, status: excl, reason: core.SweepExcludeIncompatible},
		{engine: mlx, family: "mlx-lm", model: small, status: excl, reason: core.SweepExcludeIncompatible},
		{engine: mlx, family: "mlx-lm", model: dir, status: done, passed: 104, tps: 14.2, peak: 3.4},
		{engine: ll, family: "llama-cpp", model: q4, parent: ptr(0), fa: "on", kv: "f16", status: done, passed: 107, tps: 41.9, peak: 6.8},
		{engine: ll, family: "llama-cpp", model: q4, parent: ptr(0), fa: "on", kv: "q8_0", status: done, passed: 105, tps: 47.3, peak: 6.8},
		{engine: ll, family: "llama-cpp", model: q4, parent: ptr(0), fa: "off", kv: "f16", status: done, passed: 104, tps: 33.0, peak: 6.8},
		{engine: ll, family: "llama-cpp", model: q4, parent: ptr(0), fa: "off", kv: "q8_0", status: excl, reason: core.SweepExcludeInvalidCombo},
		{engine: ll, family: "llama-cpp", model: small, parent: ptr(1), fa: "on", kv: "f16", status: done, passed: 99, tps: 66.8, peak: 2.7},
		{engine: ll, family: "llama-cpp", model: small, parent: ptr(1), fa: "on", kv: "q8_0", status: done, passed: 97, tps: 72.5, peak: 2.7},
	}
	items := make([]core.SweepItem, len(rows))
	for i, r := range rows {
		req := core.StandaloneStartRequest{Model: r.model, Engine: r.engine, ContextSize: 8192}
		var vals map[core.RunParamField]string
		if r.fa != "" {
			vals = map[core.RunParamField]string{core.RunParamFlashAttn: r.fa, core.RunParamKVCacheType: r.kv}
			req.ExtraArgs = []string{"-fa", r.fa, "-ctk", r.kv, "-ctv", r.kv}
		}
		round := pick(r.parent != nil, 2, 1)
		it := core.SweepItem{
			SweepPlanItem: core.SweepPlanItem{Index: i, Family: r.family, Values: vals, Request: req, Status: r.status, Reason: r.reason},
			Round:         round, Parent: r.parent,
		}
		if r.status == done {
			it.RunID = fmt.Sprintf("combo-run-%d", i)
			it.ReportPath = fmt.Sprintf("/ws/reports/combo-%d/studio.json", i)
			it.Command = []string{"/engines/llama-server", "-m", "/models/" + r.model, "-c", "8192"}
			it.StartedAt, it.FinishedAt = "2026-11-30T11:00:00Z", "2026-11-30T11:01:30Z"
			it.Metrics = &core.ReportCompareMetrics{
				Passed: ptr(r.passed), Valid: ptr(int64(120)), Rate: ptr(float64(r.passed) / 120.0), QualityComplete: ptr(true),
				OutputTokensPerSecond: ptr(r.tps), DecodeTokensPerSecond: ptr(r.tps), PeakMemoryBytes: ptr(r.peak * float64(1<<30)),
			}
		}
		items[i] = it
	}
	rec := core.SweepRecord{
		SchemaVersion: 1, ID: "abcdef1234567890", NodeID: core.LocalNodeID, State: core.SweepStateCompleted,
		CreatedAt: "2026-11-30T11:00:00Z", UpdatedAt: "2026-11-30T11:24:00Z", Bundle: core.SweepBundle,
		ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 20, Base: items[0].Request,
		Hardware: core.SweepHardware{
			Hardware:   json.RawMessage(`{"cpu_model":"Apple M4 Pro","logical_cpus":14,"memory_total_bytes":51539607552,"apple_silicon":true}`),
			CapturedAt: "2026-11-30T10:00:00Z", OS: "darwin", Arch: "arm64",
			EngineVersions: map[string]string{ll: "b5123", mlx: "0.26.3"},
		},
		Items: items, Mode: core.SweepModeCombo,
		Combo: &core.SweepCombo{
			Engines: []string{ll, mlx}, Models: []string{q4, small, dir}, ContextSize: 8192,
			PromoteK: 3, TieQuestions: core.SweepTieQuestions, Promoted: []int{0, 1, 5}, PromotedAt: "2026-11-30T11:10:00Z",
			Round2Axes: []core.SweepFamilyAxes{{Family: "llama-cpp", Axes: []core.SweepAxis{
				{Field: core.RunParamFlashAttn, Values: []string{"on", "off"}},
				{Field: core.RunParamKVCacheType, Values: []string{"f16", "q8_0"}},
			}}},
		},
	}
	rec.Recommendation = rec.EffectiveRecommendation()
	return rec
}

func TestSweepHeadlessConfigComboThemesAndRecommendedPreset(t *testing.T) {
	s := sweepLauncherState()
	s.benchFlowOpen = true
	s.speed.typeTab, s.speed.typeTabSeen = 2, 2
	l := s.sweepState()
	l.speedFloor = "20"
	l.values[core.RunParamFlashAttn] = map[string]bool{"on": true, "off": true}
	l.values[core.RunParamKVCacheType] = map[string]bool{"f16": true, "q8_0": true}

	tt := renderThemed(s.view, 1280, 2200)
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
		requireTexts(t, tt, core.SweepBundle)
	}
	if l.plan == nil || len(l.plan.Items) != 4 {
		t.Fatalf("expected 4 planned grid items, got %+v", l.plan)
	}

	// Combo mode with mixed GGUF + directory models surfaces format_incompatible and computes Round2Max.
	s.registry.Engines = append(s.registry.Engines, core.EngineAsset{Name: "mlx-lm", Family: "mlx-lm", Kind: "local_installation", Version: "0.26.3"})
	s.checks.Engines["mlx-lm"] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "mlx-lm"}
	s.registry.Models = append(s.registry.Models,
		core.ModelAsset{Name: "Qwen3-4B-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/small.gguf"},
		core.ModelAsset{Name: "Qwen3-4B-MLX-4bit", Format: "directory", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/mlx"},
	)
	l.mode = sweepModeCombo
	cl := &l.combo
	cl.init()
	cl.engines["llama.cpp"], cl.engines["mlx-lm"] = true, true
	cl.models["tiny.gguf"], cl.models["Qwen3-4B-Q4.gguf"], cl.models["Qwen3-4B-MLX-4bit"] = true, true, true
	vals, _ := cl.familyState("llama-cpp")
	vals[core.RunParamFlashAttn] = map[string]bool{"on": true, "off": true}
	vals[core.RunParamKVCacheType] = map[string]bool{"f16": true, "q8_0": true}
	tt.SetDark(false)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("sweep.exclude.format_incompatible"))
	if cl.plan == nil || cl.plan.Round2Max != 8 {
		t.Fatalf("expected combo plan Round2Max=8, got plan=%+v err=%v", cl.plan, cl.planErr)
	}

	// Recommended round-2 combo item: save_preset focuses round-2 row and persists via real core.Service.
	svc, root := newTestService(t, core.UserSettings{})
	rec := buildHeadlessComboSweepRecord()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(root, "sweeps", rec.ID, "sweep.json"), raw)
	s.service = svc
	s.sweeps = []core.SweepRecord{rec}
	s.openSweep(rec.ID)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("sweep.recommend.reason.tie_faster"))
	best, ok := rec.ItemByIndex(*rec.Recommendation.Index)
	if !ok || best.Round != 2 || best.Values[core.RunParamKVCacheType] != "q8_0" {
		t.Fatalf("unexpected recommended item: ok=%v best=%+v", ok, best)
	}
	click(t, tt, l10n.TR("sweep.action.save_preset"))
	tt.Frame()
	settleMotion(tt)
	if r := s.sweepResultUI(); r.saveItemIndex != best.Index || r.table2.Selected == nil {
		t.Fatalf("save_preset did not focus round-2 row: saveItemIndex=%d", r.saveItemIndex)
	}
	click(t, tt, l10n.TR("sweep.preset.save_button"))
	tt.Frame()
	if s.sweepResultUI().saveItemIndex != -1 {
		t.Fatal("expected preset form to close after saving")
	}
	wantName := sweepDefaultPresetName(rec.ID)
	persisted := svc.RecentServices()
	if !slices.ContainsFunc(persisted, func(p core.ServicePreset) bool {
		return p.PresetName == wantName && p.Model == best.Request.Model && p.Engine == best.Request.Engine
	}) {
		t.Fatalf("saved preset %q not persisted in core.Service: %+v", wantName, persisted)
	}
}

func TestSweepExpandedRowDetailAlignmentAndMetadata(t *testing.T) {
	s := sweepLauncherState()
	rec := buildHeadlessComboSweepRecord()
	s.sweeps = []core.SweepRecord{rec}
	s.openSweep(rec.ID)
	r := s.sweepResultUI()
	r.table2.selectedKey = 6

	tt := renderThemed(s.view, 1240, 1600)
	settleMotion(tt)
	wantDur := formatDurationFor(l10n.CurrentLocale(), 90*time.Second)
	requireTexts(t, tt, l10n.TR("sweep.axis.context_size"), "8K", l10n.TR("common.duration"), wantDur)

	colRect, ok := tt.Find(l10n.TR("sweep.table.col.combo_params"))
	if !ok {
		t.Fatal("expected round-2 identity column header")
	}
	ctxRect, ok := tt.Find(l10n.TR("sweep.axis.context_size"))
	if !ok {
		t.Fatal("expected context size label in expanded row detail")
	}
	if !almostEq(ctxRect.X, colRect.X, 1.0) {
		t.Fatalf("expanded detail X=%v does not align with identity column X=%v", ctxRect.X, colRect.X)
	}
}
