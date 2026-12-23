package pages

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func newStrataSweepTestState() (*viewState, core.EngineAsset, core.ModelAsset) {
	eng := core.EngineAsset{Name: "strata-v0.2.40", Family: "strata", Backend: "metal", Path: "/engines/strata"}
	mod := core.ModelAsset{Name: "Qwen4-35B-A3B", Format: "strata_pack", Available: true, SizeBytes: ptr(int64(20 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/qwen4/strata-qwen4.json"}
	s := t3SweepState(eng, mod)
	s.ready.Workspace.Initialized = true
	s.progress = &inferyard.WorkspaceProgress{}
	return s, eng, mod
}

func makeSealedRunDirForShareTest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	manifest := []byte(`{"schema_version":3,"sealed":true,"run_id":"run-strata-1"}`)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStrataAutoTunePanelPlanProgressAndResultHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	t.Run("switches_to_strata_panel_and_ineligible_plan_disables_start", func(t *testing.T) {
		s, _, _ := newStrataSweepTestState()
		s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, _ tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{Supported: false, UnsupportedReason: "Hy4-Flash needs no tuning on this device"}, nil
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1200)
		requireTexts(t, tt, tr("sweep.strata.section.options"), tr("sweep.strata.plan.ineligible"), "Hy4-Flash needs no tuning on this device")
		requireNoTexts(t, tt, tr("sweep.block.engine_unsupported"))
		startBtn := requireRole(t, tt, ui.RoleButton, tr("sweep.strata.action.start"))
		t3Assert(t, startBtn.Disabled, "expected Start Strata Auto-Tune to be disabled when plan is ineligible")
	})

	t.Run("eligible_plan_displays_candidates_eta_skipped_and_enables_start", func(t *testing.T) {
		s, _, _ := newStrataSweepTestState()
		est := 12.0
		var startedReq *core.StrataAutoTuneRequest
		s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{
				Supported: true, Mode: opts.Mode, Use: opts.Use, Goal: opts.Goal, EstimatedMinutes: &est,
				Try: []tuning.StrataTunePlanArm{
					{Name: "kv_grow", Knob: "--kv-grow", AnswerClass: "exact"},
					{Name: "prefill_8k", Knob: "--prefill", AnswerClass: "placement"},
				},
				Skipped: []tuning.StrataTunePlanSkipped{{Name: "kv_q8", Reason: "requires allow-small-differences"}},
			}, nil
		}
		s.strataTuneState().startFn = func(_ context.Context, req core.StrataAutoTuneRequest) (core.StrataAutoTuneJob, *core.ApiError) {
			cp := req
			startedReq = &cp
			return core.StrataAutoTuneJob{
				ID: "job-1", State: core.StrataTuneStateRunning, Engine: req.Engine, Model: req.Model, ContextSize: req.ContextSize,
				Progress: tuning.StrataTuneProgress{Step: 1, TotalSteps: 4, Message: "measuring baseline"},
			}, nil
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
		requireTexts(t, tt, trf("sweep.strata.plan.summary_eta", "count", 2, "minutes", "12"), "kv_grow", "prefill_8k · Placement", trf("sweep.strata.plan.skipped", "count", 1))
		startBtn := requireRole(t, tt, ui.RoleButton, tr("sweep.strata.action.start"))
		t3Assert(t, !startBtn.Disabled, "expected Start Strata Auto-Tune to be enabled for eligible plan")

		// Expand Skipped fold and verify reason appears.
		click(t, tt, trf("sweep.strata.plan.skipped", "count", 1))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, "kv_q8: requires allow-small-differences")

		// Clicking Start launches the job and transitions to running state.
		click(t, tt, tr("sweep.strata.action.start"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, startedReq != nil && startedReq.AutoBenchmark, "expected StartStrataAutoTune with AutoBenchmark=true by default")
		requireTexts(t, tt, tr("sweep.strata.progress.title"), trf("sweep.strata.progress.step", "step", 1, "total", 4), "measuring baseline")
	})

	t.Run("running_progress_shows_eta_best_gain_and_cancel_works", func(t *testing.T) {
		s, eng, mod := newStrataSweepTestState()
		est, best := 10.0, 9.4
		cancelledID := ""
		st := s.strataTuneState()
		st.job = &core.StrataAutoTuneJob{
			ID: "job-run", State: core.StrataTuneStateRunning, Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
			Plan: &tuning.StrataTunePlan{Supported: true, EstimatedMinutes: &est},
			Progress: tuning.StrataTuneProgress{
				Phase: "evaluating", Step: 2, TotalSteps: 5, ElapsedSeconds: 180, CurrentArm: "kv_grow",
				Message: "testing kv_grow", BestGainPct: &best,
			},
		}
		st.cancelFn = func(id string) *core.ApiError {
			cancelledID = id
			st.job.State = core.StrataTuneStateCancelled
			st.cancelling = false
			return nil
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1200)
		requireTexts(t, tt,
			tr("sweep.strata.progress.title"),
			trf("sweep.strata.progress.step", "step", 2, "total", 5),
			trf("sweep.strata.progress.best_gain", "gain", "+9.4%"),
			trf("sweep.strata.progress.eta", "minutes", 7),
			"testing kv_grow",
		)
		click(t, tt, tr("sweep.strata.action.cancel"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, cancelledID == "job-run", "expected CancelStrataAutoTune called with job-run, got %q", cancelledID)
		requireTexts(t, tt, tr("sweep.strata.result.cancelled"))
	})

	t.Run("completed_result_exact_and_placement_save_benchmark_launch_and_share", func(t *testing.T) {
		s, eng, mod := newStrataSweepTestState()
		gain, baseTok, tunedTok := 14.2, 28.5, 32.55
		runDir := makeSealedRunDirForShareTest(t)
		st := s.strataTuneState()
		st.planFn = func(_ context.Context, _, _ string, _ int64, _ tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{Supported: true, Try: []tuning.StrataTunePlanArm{{Name: "kv_grow"}}}, nil
		}
		benchTriggered := false
		st.benchFn = func(_ context.Context, id string, _ bool, _ ...string) (core.StrataAutoTuneJob, *core.ApiError) {
			benchTriggered = true
			cp := *st.job
			cp.State = core.StrataTuneStateBenchmarking
			return cp, nil
		}

		// Case A: Placement result without benchmark yet -> Run Formal Benchmark + Save Preset + Launch Service.
		st.job = &core.StrataAutoTuneJob{
			ID: "job-done", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 16384,
			Result: &tuning.StrataTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "placement", AnswerNotice: "Matches logits up to placement order",
				Overlay: tuning.StrataTuneOverlay{
					Source: "strata_auto", AnswerClass: "placement", GainPct: &gain,
					Args:       map[string]any{"--kv-grow": true, "--prefill": int64(8192)},
					Env:        map[string]string{"STRATA_CUDA_GRAPHS": "1"},
					PerRequest: map[string]any{"draft_len": int64(4)},
				},
			},
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			trf("sweep.strata.result.faster_detail", "gain", "+14.2%", "base", reportDecimal(baseTok), "tuned", reportDecimal(tunedTok)),
			tr("sweep.strata.answer.placement"),
			"--kv-grow", "--prefill=8192", "STRATA_CUDA_GRAPHS=1", "draft_len=4",
			tr("sweep.strata.action.benchmark"), tr("sweep.action.save_preset"), tr("sweep.strata.action.launch"),
		)

		// Save as Preset works inline.
		click(t, tt, tr("sweep.action.save_preset"))
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.preset.save_button"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(s.recentServices) == 1 && s.recentServices[0].PresetName == "strata-tuned" && s.recentServices[0].StrataTuning != nil && s.recentServices[0].StrataTuning.Env["STRATA_CUDA_GRAPHS"] == "1",
			"expected saved preset with StrataTuning, got %+v", s.recentServices)

		// Run Formal Benchmark triggers benchFn.
		click(t, tt, tr("sweep.strata.action.benchmark"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, benchTriggered, "expected clicking Run Formal Benchmark to call benchFn")

		// Case B: Exact result WITH completed formal benchmark + sealed RunPath -> metrics + Community Share trigger!
		st.job.State = core.StrataTuneStateDone
		st.job.Result.AnswerClass = "exact"
		st.job.Result.Overlay.AnswerClass = "exact"
		st.job.RunID = "run-strata-1"
		st.job.RunPath = runDir
		st.job.ReportPath = filepath.Join(runDir, "studio.json")
		st.job.Metrics = &core.ReportCompareMetrics{
			Passed: ptr(int64(108)), Valid: ptr(int64(120)), QualityComplete: ptr(true),
			DecodeTokensPerSecond: ptr(32.55), PeakMemoryBytes: ptr(18.5 * float64(1<<30)),
		}
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, tr("sweep.strata.answer.exact"), "90.0% (108/120)", reportDecimal(32.55)+" tok/s", "18.50 GiB", tr("reports.community.heading"))

		// Clicking Launch Service navigates to Services and opens Service Params drawer carrying StrataTuning.
		click(t, tt, tr("sweep.strata.action.launch"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.strataTuning != nil && s.serviceParams.strataTuning.Env["STRATA_CUDA_GRAPHS"] == "1",
			"expected Launch Service to open params drawer with StrataTuning, got page=%q open=%v tuning=%+v", s.selected, s.serviceParams.open, s.serviceParams.strataTuning)
	})

	t.Run("toggle_allow_small_diffs_replans_and_default_confirmed_renders_in_zh", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, eng, mod := newStrataSweepTestState()
		var seenAllowDiffs []bool
		s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			seenAllowDiffs = append(seenAllowDiffs, opts.AllowSmallDifferences)
			return tuning.StrataTunePlan{Supported: true, Try: []tuning.StrataTunePlanArm{{Name: "kv_grow"}}}, nil
		}
		s.strataTuneState().job = &core.StrataAutoTuneJob{
			ID: "job-nogain", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
			Result: &tuning.StrataTuneResult{Outcome: "no_gain", Supported: true, AnswerClass: "exact"},
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
		requireTexts(t, tt, tr("sweep.strata.result.default_confirmed"), tr("sweep.strata.answer.exact"))
		click(t, tt, tr("sweep.strata.allow_small_diffs"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(seenAllowDiffs) >= 2 && !seenAllowDiffs[0] && seenAllowDiffs[len(seenAllowDiffs)-1],
			"expected toggling allow_small_diffs to re-run plan preview, got %v", seenAllowDiffs)
	})

	t.Run("progress_uses_eta_seconds_and_humanizes_known_benchmark_error_code", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, eng, mod := newStrataSweepTestState()
		best := 9.4
		s.strataTuneState().job = &core.StrataAutoTuneJob{
			ID: "job-eta", State: core.StrataTuneStateRunning, Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
			Progress: tuning.StrataTuneProgress{Step: 3, TotalSteps: 4, ETASeconds: 240, BestGainPct: &best, Message: "Testing prefill"},
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
		requireTexts(t, tt, trf("sweep.strata.progress.eta", "minutes", 4), "+9.4%")

		gain := 14.2
		s.strataTuneState().job = &core.StrataAutoTuneJob{
			ID: "job-err", State: core.StrataTuneStateFailed, Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
			Error:  "local_engine_installation_rejected",
			Result: &tuning.StrataTuneResult{Outcome: "tuned", Supported: true, GainPct: &gain, AnswerClass: "placement"},
		}
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, tr("err.local.installation_invalid"))
		t3Assert(t, !hasTextContaining(tt, "local_engine_installation_rejected"),
			"expected known benchmark error code to be humanized instead of leaking raw code")
	})

	t.Run("metal_supported_plan_with_empty_try_keeps_start_enabled", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, _, _ := newStrataSweepTestState()
		est := 2.0
		s.strataTuneState().planFn = func(context.Context, string, string, int64, tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Skipped: []tuning.StrataTunePlanSkipped{{Name: "kv_grow", Reason: "not a metal setting"}},
			}, nil
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
		requireTexts(t, tt, trf("sweep.strata.plan.summary_defaults_eta", "minutes", "2"))
		t3Assert(t, !requireRole(t, tt, ui.RoleButton, tr("sweep.strata.action.start")).Disabled,
			"expected Start button enabled when Metal plan is supported even with empty try list")
	})
}
