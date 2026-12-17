package pages

import (
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestSweepSmokeLauncherToggleAndThreshold(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			restore := l10n.SetTestLocale(loc)
			defer restore()

			s := setupSweepLauncherTestState(eng, model)
			s.progress = &inferyard.WorkspaceProgress{}
			l := s.sweepState()
			l.values[core.RunParamFlashAttn] = map[string]bool{"on": true}

			tt := renderThemed(func() { _ = s.sweepSelection() }, 1280, 1600)
			settleFrames(tt)
			requireTexts(t, tt, l10n.T(loc, "sweep.smoke.label"))
			requireNoTexts(t, tt, l10n.T(loc, "sweep.smoke.min_pass_rate"))

			// Enable quick check screening via state toggle and verify threshold field reveals.
			l.smokeEnabled = true
			s.notify()
			settleFrames(tt)
			requireTexts(t, tt, l10n.T(loc, "sweep.smoke.min_pass_rate"))

			if enabled, rate, ok := s.sweepSmokeStartConfig(); !enabled || !ok || rate != core.SweepDefaultSmokeMinPassRate {
				t.Fatalf("default smoke start config = (%v, %v, %v), want (true, 0.75, true)", enabled, rate, ok)
			}

			// Invalid threshold blocks both params and combo start reasons.
			l.smokeMinPassRate = "120"
			if reason := s.sweepStartBlockReason(); reason != l10n.T(loc, "sweep.block.smoke_min_pass_rate") {
				t.Fatalf("params block reason = %q, want %q", reason, l10n.T(loc, "sweep.block.smoke_min_pass_rate"))
			}

			l.mode = sweepModeCombo
			l.combo.init()
			l.combo.engines[eng.Name] = true
			l.combo.models[model.Name] = true
			s.refreshSweepComboPlan()
			if reason := s.sweepComboBlockReason(); reason != l10n.T(loc, "sweep.block.smoke_min_pass_rate") {
				t.Fatalf("combo block reason = %q, want %q", reason, l10n.T(loc, "sweep.block.smoke_min_pass_rate"))
			}

			// Valid custom threshold clears error and renders in combo mode.
			l.smokeMinPassRate = "80"
			if enabled, rate, ok := s.sweepSmokeStartConfig(); !enabled || !ok || rate != 0.8 {
				t.Fatalf("custom smoke start config = (%v, %v, %v), want (true, 0.8, true)", enabled, rate, ok)
			}
			ttCombo := renderThemed(func() { _ = s.sweepModeSwitch() }, 1280, 1600)
			settleFrames(ttCombo)
			requireTexts(t, ttCombo,
				l10n.T(loc, "sweep.smoke.label"),
				l10n.T(loc, "sweep.smoke.min_pass_rate"),
			)
		})
	}
}

func TestSweepSmokeResultBadgesProgressAndDetailView(t *testing.T) {
	items := []core.SweepItem{
		sweepTestDoneItem(0, "f16", 104, 48.0, 7.5, func(it *core.SweepItem) {
			it.SmokeTaskID = "smoke-task-0"
			it.SmokeRunID = "smoke-run-0"
			it.SmokeRunPath = "/ws/results/smoke-0"
			it.SmokeReportPath = "/ws/reports/rep-smoke-0"
			it.SmokePassed = true
			it.SmokeMetrics = &core.ReportCompareMetrics{
				Passed: ptr(int64(21)), Valid: ptr(int64(24)), QualityComplete: ptr(true),
			}
		}),
		{
			SweepPlanItem: core.SweepPlanItem{
				Index:   1,
				Status:  core.SweepItemSmokeBlocked,
				Values:  map[core.RunParamField]string{core.RunParamKVCacheType: "q4_0"},
				Request: core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama.cpp", ContextSize: 8192},
			},
			Round:           2,
			SmokeTaskID:     "smoke-task-1",
			SmokeRunID:      "smoke-run-1",
			SmokeRunPath:    "/ws/results/smoke-1",
			SmokeReportPath: "/ws/reports/rep-smoke-1",
			SmokePassed:     false,
			SmokeReason:     core.SweepSmokeReasonBelowThreshold,
			SmokeMetrics: &core.ReportCompareMetrics{
				Passed: ptr(int64(12)), Valid: ptr(int64(24)), QualityComplete: ptr(true),
			},
		},
	}
	rec := makeSweepResultTestRecord("sweep-smoke-ui", items, nil)
	rec.State = core.SweepStateRunning
	rec.SmokeEnabled = true
	rec.SmokeMinPassRate = core.SweepDefaultSmokeMinPassRate

	// Verify progress counts treat smoke_blocked as finished (0 remaining).
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	if done != 1 || failed != 0 || excluded != 0 || skipped != 1 || active != 0 {
		t.Fatalf("sweepProgressCounts = (%d,%d,%d,%d,%d), want (1,0,0,1,0)", done, failed, excluded, skipped, active)
	}
	dDone, dFailed, dBlocked, dExcluded, dSkipped, dActive := sweepDetailedCounts(rec)
	if dDone != 1 || dFailed != 0 || dBlocked != 1 || dExcluded != 0 || dSkipped != 0 || dActive != 0 {
		t.Fatalf("sweepDetailedCounts = (%d,%d,%d,%d,%d,%d), want (1,0,1,0,0,0)", dDone, dFailed, dBlocked, dExcluded, dSkipped, dActive)
	}

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			restore := l10n.SetTestLocale(loc)
			defer restore()

			s := readyState("benchmarks")
			s.sweeps = []core.SweepRecord{rec}
			s.openSweep(rec.ID)

			tt := renderThemed(s.sweepResultView, 1280, 1400)
			settleFrames(tt)

			wantBlockedSummary := l10n.Tf(loc, "sweep.smoke.reason.below_threshold", "passed", 12, "valid", 24, "rate", "50.0", "threshold", "75")
			wantPassedSummary := l10n.Tf(loc, "sweep.smoke.reason.passed", "passed", 21, "valid", 24, "rate", "87.5", "threshold", "75")
			requireTexts(t, tt,
				l10n.Tf(loc, "sweep.smoke.summary_badge", "threshold", "75"),
				l10n.Tf(loc, "sweep.kpi.breakdown_blocked", "failed", 0, "blocked", 1, "excluded", 0),
				l10n.Tf(loc, "sweep.result.progress", "finished", 2, "total", 2, "remaining", 0),
				l10n.T(loc, "sweep.item.status.smoke_blocked"),
				wantBlockedSummary,
			)

			// Expand blocked item #2 to verify detail header renders smoke metrics and report button.
			click(t, tt, l10n.Tf(loc, "sweep.action.expand_row", "index", 2))
			settleFrames(tt)
			requireTexts(t, tt,
				l10n.T(loc, "sweep.action.view_smoke_report"),
				wantBlockedSummary,
			)

			// Expand passed item #1 to verify detail header renders passed smoke summary too.
			click(t, tt, l10n.Tf(loc, "sweep.action.expand_row", "index", 1))
			settleFrames(tt)
			requireTexts(t, tt,
				l10n.T(loc, "sweep.action.view_smoke_report"),
				wantPassedSummary,
			)

			// Verify history attribution indexes smoke task/run/report identifiers.
			lookup := s.buildSweepRunLookup()
			if got := lookup.sweepIDForTask(core.RunTask{TaskId: "smoke-task-1"}); got != rec.ID {
				t.Fatalf("sweepIDForTask(smoke-task-1) = %q, want %q", got, rec.ID)
			}
			if got := lookup.sweepIDForRun(core.RunSummary{Path: "/ws/results/smoke-1", RunId: "smoke-run-1"}); got != rec.ID {
				t.Fatalf("sweepIDForRun(smoke-1) = %q, want %q", got, rec.ID)
			}
			if got := lookup.sweepIDForReport(core.ReportSummary{Path: "/ws/reports/rep-smoke-1", ReportId: "rep-smoke-1"}); got != rec.ID {
				t.Fatalf("sweepIDForReport(rep-smoke-1) = %q, want %q", got, rec.ID)
			}
		})
	}
}
