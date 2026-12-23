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
		requireTexts(t, tt, trf("sweep.strata.section.options", "engine", "Strata"), tr("sweep.strata.plan.ineligible"), "Hy4-Flash needs no tuning on this device")
		requireNoTexts(t, tt, tr("sweep.block.engine_unsupported"), tr("sweep.strata.allow_lossy"), tr("sweep.autotune.toggle.manual"))
		startBtn := requireRole(t, tt, ui.RoleButton, trf("sweep.strata.action.start", "engine", "Strata"))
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
		startBtn := requireRole(t, tt, ui.RoleButton, trf("sweep.strata.action.start", "engine", "Strata"))
		t3Assert(t, !startBtn.Disabled, "expected Start Strata Auto-Tune to be enabled for eligible plan")

		// Expand Skipped fold and verify reason appears.
		click(t, tt, trf("sweep.strata.plan.skipped", "count", 1))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, "kv_q8: requires allow-small-differences")

		// Clicking Start launches the job and transitions to running state.
		click(t, tt, trf("sweep.strata.action.start", "engine", "Strata"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, startedReq != nil && startedReq.AutoBenchmark, "expected StartStrataAutoTune with AutoBenchmark=true by default")
		requireTexts(t, tt, trf("sweep.strata.progress.title", "engine", "Strata"), trf("sweep.strata.progress.step", "step", 1, "total", 4), "measuring baseline")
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
			trf("sweep.strata.progress.title", "engine", "Strata"),
			trf("sweep.strata.progress.step", "step", 2, "total", 5),
			trf("sweep.strata.progress.best_gain", "gain", "+9.4%"),
			trf("sweep.strata.progress.eta", "minutes", 7),
			"testing kv_grow",
		)
		click(t, tt, tr("sweep.strata.action.cancel"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, cancelledID == "job-run", "expected CancelStrataAutoTune called with job-run, got %q", cancelledID)
		requireTexts(t, tt, trf("sweep.strata.result.cancelled", "engine", "Strata"))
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
		t3Assert(t, !requireRole(t, tt, ui.RoleButton, trf("sweep.strata.action.start", "engine", "Strata")).Disabled,
			"expected Start button enabled when Metal plan is supported even with empty try list")
	})
}

func newSplashSweepTestState(t *testing.T) (*viewState, core.EngineAsset, core.ModelAsset) {
	t.Helper()
	t.Cleanup(core.SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M4 Pro" }))
	eng := core.EngineAsset{Name: "Splash · 1.9.1", Family: "splash", Backend: "metal", Path: "/engines/splash-1.9.1/splash"}
	mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
	s := t3SweepState(eng, mod)
	s.ready.Workspace.Initialized = true
	s.progress = &inferyard.WorkspaceProgress{}
	return s, eng, mod
}

func TestSplashAutoTunePanelToggleAllowLossyAndDrawerHydrationHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	t.Run("plan_allow_lossy_toggle_manual_sweep_and_result_scoping", func(t *testing.T) {
		s, eng, mod := newSplashSweepTestState(t)
		est := 5.0
		var seenAllowLossy []bool
		var startedReq *core.StrataAutoTuneRequest

		// Finished Strata job must NOT leak into Splash's Auto-Tune panel.
		strataGain := 11.0
		st := s.strataTuneState()
		st.job = &core.StrataAutoTuneJob{
			ID: "old-strata", Family: "strata", Engine: "strata-v0.2.40", Model: "Qwen4-35B-A3B", State: core.StrataTuneStateDone,
			Result: &tuning.AutoTuneResult{Outcome: "tuned", Supported: true, GainPct: &strataGain, AnswerClass: "exact"},
		}
		st.planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			seenAllowLossy = append(seenAllowLossy, opts.AllowLossy)
			arms := []tuning.AutoTunePlanArm{{Name: "kv_bf16", Knob: "--kv-format", Value: "bf16", AnswerClass: "exact"}}
			if opts.AllowLossy {
				arms = append(arms, tuning.AutoTunePlanArm{Name: "weights_auto", Knob: "--weights", Value: "auto", AnswerClass: "quality"})
			}
			return tuning.AutoTunePlan{Supported: true, Mode: opts.Mode, Use: opts.Use, Goal: opts.Goal, EstimatedMinutes: &est, Try: arms}, nil
		}
		st.startFn = func(_ context.Context, req core.StrataAutoTuneRequest) (core.StrataAutoTuneJob, *core.ApiError) {
			cp := req
			startedReq = &cp
			return core.StrataAutoTuneJob{
				ID: "splash-job-1", Family: "splash", State: core.StrataTuneStateRunning, Engine: req.Engine, Model: req.Model, ContextSize: req.ContextSize,
				Progress: tuning.AutoTuneProgress{Step: 1, TotalSteps: 3, Message: "measuring baseline"},
			}, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			tr("sweep.autotune.toggle.auto"), tr("sweep.autotune.toggle.manual"),
			trf("sweep.strata.section.options", "engine", "Splash"),
			tr("sweep.strata.allow_lossy"),
			trf("sweep.strata.action.start", "engine", "Splash"),
			"kv_bf16",
		)
		requireNoTexts(t, tt, "+11.0% faster")

		// Toggling "Allow quantized tuning" re-runs plan with AllowLossy=true.
		click(t, tt, tr("sweep.strata.allow_lossy"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(seenAllowLossy) >= 2 && !seenAllowLossy[0] && seenAllowLossy[len(seenAllowLossy)-1],
			"expected toggling allow_lossy to re-plan with AllowLossy=true, got %v", seenAllowLossy)
		requireTexts(t, tt, "weights_auto · Lossy")

		// Switching to Manual Sweep shows Splash's manual axes including the 3 newly added axes.
		click(t, tt, tr("sweep.autotune.toggle.manual"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, st.useManualSweep, "expected useManualSweep=true after clicking Manual Sweep")
		requireTexts(t, tt,
			tr("sweep.axis.splash_kv_format"),
			tr("sweep.axis.splash_state_format"),
			tr("sweep.axis.splash_verify_rows"),
			tr("sweep.axis.splash_disable_ane"),
		)

		// Switching back to Auto-Tune restores Splash Auto-Tune and Start passes AllowLossy=true.
		click(t, tt, tr("sweep.autotune.toggle.auto"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, !st.useManualSweep, "expected useManualSweep=false after clicking Auto-Tune")
		click(t, tt, trf("sweep.strata.action.start", "engine", "Splash"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, startedReq != nil && startedReq.AllowLossy && startedReq.Options.AllowLossy,
			"expected Splash StartStrataAutoTune with AllowLossy=true, got %+v", startedReq)
		requireTexts(t, tt, trf("sweep.strata.progress.title", "engine", "Splash"))
		// While running, the Manual Sweep toggle is hidden.
		requireNoTexts(t, tt, tr("sweep.autotune.toggle.manual"))

		// Completed Splash result card: Save Preset defaults to "splash-tuned" with ExtraArgs, and Launch Service hydrates Splash drawer controls!
		gain, baseTok, tunedTok := 16.4, 40.0, 46.56
		runDir := makeSealedRunDirForShareTest(t)
		st.job = &core.StrataAutoTuneJob{
			ID: "splash-done", Family: "splash", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 16384,
			RunID: "run-splash-1", RunPath: runDir, ReportPath: filepath.Join(runDir, "studio.json"),
			Metrics: &core.ReportCompareMetrics{
				Passed: ptr(int64(110)), Valid: ptr(int64(120)), QualityComplete: ptr(true),
				DecodeTokensPerSecond: ptr(46.56), PeakMemoryBytes: ptr(9.2 * float64(1<<30)),
			},
			Result: &tuning.AutoTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "placement",
				Overlay: tuning.AutoTuneOverlay{
					Source: "splash_auto", AnswerClass: "placement", Mode: "quick", GainPct: &gain,
					Args: map[string]any{"--kv-format": "bf16", "--state-format": "bf16", "--disable-ane": true},
				},
			},
		}
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, tr("sweep.strata.answer.placement"), "--kv-format=bf16", "--state-format=bf16", "--disable-ane", "91.7% (110/120)", tr("reports.community.heading"))

		// Save as Preset defaults to "splash-tuned" with ExtraArgs (no StrataTuning).
		click(t, tt, tr("sweep.action.save_preset"))
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.preset.save_button"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(s.recentServices) == 1 && s.recentServices[0].PresetName == "splash-tuned" && s.recentServices[0].StrataTuning == nil && len(s.recentServices[0].ExtraArgs) == 5,
			"expected saved Splash preset with ExtraArgs and nil StrataTuning, got %+v", s.recentServices)

		// Launch Service opens Services Params drawer with Splash native controls hydrated!
		click(t, tt, tr("sweep.strata.action.launch"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.strataTuning == nil &&
			s.serviceParams.splashKVFormat == "bf16" && s.serviceParams.splashStateFormat == "bf16" && s.serviceParams.splashDisableANE,
			"expected Splash Launch Service to hydrate drawer controls, got page=%q open=%v tuning=%+v kv=%q state=%q ane=%v",
			s.selected, s.serviceParams.open, s.serviceParams.strataTuning, s.serviceParams.splashKVFormat, s.serviceParams.splashStateFormat, s.serviceParams.splashDisableANE)
	})

	t.Run("splash_zh_hans_labels_and_manual_sweep_axes", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, _, _ := newSplashSweepTestState(t)
		est := 3.0
		s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, _ tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			return tuning.AutoTunePlan{Supported: true, EstimatedMinutes: &est, Try: []tuning.AutoTunePlanArm{{Name: "kv_bf16"}}}, nil
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			"Splash 自动调优",
			"开始 Splash 自动调优",
			"允许量化调优",
			"自动调优",
			"手动扫参",
		)
		click(t, tt, "手动扫参")
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, "状态缓存格式", "推测验证行数", "禁用 ANE")
	})
}

func TestMultiEngineCLITunePanelsAndDrawerHydrationHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	t.Run("llama_cpp_panel_toggle_preset_and_drawer_hydration", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b5000", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}
		mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
		s := t3SweepState(eng, mod)
		s.ready.Workspace.Initialized = true
		s.progress = &inferyard.WorkspaceProgress{}

		est := 3.0
		var seenOpts tuning.AutoTuneOptions
		st := s.strataTuneState()
		// Even if allowSmallDiffs was previously true, llama-cpp must not pass it through or render the checkbox.
		st.allowSmallDiffs = true
		st.planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			seenOpts = opts
			return tuning.AutoTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Try: []tuning.AutoTunePlanArm{{Name: "flash_attn_on", Knob: "-fa", Value: "on", AnswerClass: "exact"}},
			}, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			tr("sweep.autotune.toggle.auto"), tr("sweep.autotune.toggle.manual"),
			trf("sweep.strata.section.options", "engine", "llama.cpp"),
			tr("sweep.strata.allow_lossy"),
			trf("sweep.strata.action.start", "engine", "llama.cpp"),
			"flash_attn_on",
		)
		requireNoTexts(t, tt, tr("sweep.strata.allow_small_diffs"))
		t3Assert(t, !seenOpts.AllowSmallDifferences, "expected AllowSmallDifferences=false for llama-cpp, got %+v", seenOpts)

		// Toggle Manual Sweep -> shows llama-cpp axes -> toggle back to Auto-Tune.
		click(t, tt, tr("sweep.autotune.toggle.manual"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, st.useManualSweep, "expected llama-cpp Manual Sweep toggle to activate")
		requireTexts(t, tt, tr("sweep.axis.batch_size"), tr("sweep.axis.ubatch_size"))
		click(t, tt, tr("sweep.autotune.toggle.auto"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, !st.useManualSweep, "expected llama-cpp Auto-Tune toggle to restore Auto-Tune")

		// Completed result -> Save Preset + Launch Service hydrates GPULayers, Threads, FlashAttn, KVCacheType, ExtraArgs.
		gain, baseTok, tunedTok := 18.0, 50.0, 59.0
		st.job = &core.StrataAutoTuneJob{
			ID: "llama-done", Family: "llama-cpp", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 16384,
			Result: &tuning.AutoTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "quality",
				Overlay: tuning.AutoTuneOverlay{
					Source: "llama_cpp_auto", AnswerClass: "quality", Mode: "quick", GainPct: &gain,
					Args: map[string]any{"-ngl": 99, "-t": 8, "-fa": "on", "-ctk": "q8_0", "-ctv": "q8_0", "-b": "2048"},
				},
			},
		}
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.action.save_preset"))
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.preset.save_button"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(s.recentServices) == 1 && s.recentServices[0].PresetName == "llama-cpp-tuned" &&
			s.recentServices[0].GPULayers != nil && *s.recentServices[0].GPULayers == 99 &&
			s.recentServices[0].Threads != nil && *s.recentServices[0].Threads == 8 &&
			s.recentServices[0].StrataTuning == nil,
			"expected saved llama-cpp preset with split GPULayers/Threads, got %+v", s.recentServices)

		click(t, tt, tr("sweep.strata.action.launch"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.strataTuning == nil &&
			s.serviceParams.gpuLayersText == "99" && s.serviceParams.threadsText == "8" &&
			s.serviceParams.flashAttn && s.serviceParams.kvCacheType == "q8_0" && s.serviceParams.extraArgsText == "-b 2048",
			"expected llama-cpp Launch Service drawer hydration, got page=%q open=%v ngl=%q thr=%q fa=%v kv=%q extra=%q tuning=%+v",
			s.selected, s.serviceParams.open, s.serviceParams.gpuLayersText, s.serviceParams.threadsText,
			s.serviceParams.flashAttn, s.serviceParams.kvCacheType, s.serviceParams.extraArgsText, s.serviceParams.strataTuning)
	})

	t.Run("mlx_lm_panel_toggle_formal_clamp_and_drawer_hydration", func(t *testing.T) {
		eng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: "/engines/mlx-lm/installation.json"}
		mod := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/Qwen3-8B-MLX"}
		s := t3SweepState(eng, mod)
		s.ready.Workspace.Initialized = true
		s.progress = &inferyard.WorkspaceProgress{}

		est := 4.0
		var seenCtx int64
		var seenOpts tuning.AutoTuneOptions
		st := s.strataTuneState()
		st.allowSmallDiffs = true
		st.planFn = func(_ context.Context, _, _ string, ctxSize int64, opts tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			seenCtx, seenOpts = ctxSize, opts
			return tuning.AutoTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Try: []tuning.AutoTunePlanArm{{Name: "prefill_step_2048", Knob: "--prefill-step-size", Value: "2048", AnswerClass: "exact"}},
			}, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			tr("sweep.autotune.toggle.auto"), tr("sweep.autotune.toggle.manual"),
			trf("sweep.strata.section.options", "engine", "mlx-lm"),
			tr("sweep.strata.allow_lossy"),
			trf("sweep.strata.action.start", "engine", "mlx-lm"),
			"prefill_step_2048",
		)
		requireNoTexts(t, tt, tr("sweep.strata.allow_small_diffs"))
		t3Assert(t, !seenOpts.AllowSmallDifferences && seenCtx <= 32768, "expected AllowSmallDifferences=false and ctx<=32768 for mlx-lm, got ctx=%d opts=%+v", seenCtx, seenOpts)

		// Toggle Manual Sweep -> shows mlx-lm axes -> toggle back to Auto-Tune.
		click(t, tt, tr("sweep.autotune.toggle.manual"))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, tr("sweep.axis.mlx_kv_bits"), tr("sweep.axis.mlx_prefill_step_size"))
		click(t, tt, tr("sweep.autotune.toggle.auto"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, !st.useManualSweep, "expected mlx-lm Auto-Tune toggle to restore Auto-Tune")

		// Completed result with oversized ContextSize (65536) clamps to 32768 and sets Formal=true in preset & drawer.
		gain, baseTok, tunedTok := 10.5, 48.0, 53.04
		st.job = &core.StrataAutoTuneJob{
			ID: "mlx-done", Family: "mlx-lm", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 65536,
			Result: &tuning.AutoTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "exact",
				Overlay: tuning.AutoTuneOverlay{
					Source: "mlx_lm_auto", AnswerClass: "exact", Mode: "quick", GainPct: &gain,
					Args: map[string]any{"--prefill-step-size": "2048"},
				},
			},
		}
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.action.save_preset"))
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.preset.save_button"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(s.recentServices) == 1 && s.recentServices[0].PresetName == "mlx-lm-tuned" &&
			s.recentServices[0].Formal && s.recentServices[0].ContextSize == 32768 && s.recentServices[0].StrataTuning == nil,
			"expected saved mlx-lm preset with Formal=true & ContextSize=32768, got %+v", s.recentServices)

		click(t, tt, tr("sweep.strata.action.launch"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.strataTuning == nil &&
			s.serviceParams.formal && (s.serviceParams.contextPreset == "32768" || s.serviceParams.customContext == "32768") &&
			s.serviceParams.extraArgsText == "--prefill-step-size 2048",
			"expected mlx-lm Launch Service drawer hydration, got page=%q open=%v formal=%v ctx=%q/%q extra=%q tuning=%+v",
			s.selected, s.serviceParams.open, s.serviceParams.formal, s.serviceParams.contextPreset, s.serviceParams.customContext,
			s.serviceParams.extraArgsText, s.serviceParams.strataTuning)
	})

	t.Run("vllm_panel_toggle_preset_and_drawer_hydration", func(t *testing.T) {
		eng := core.EngineAsset{Name: "vLLM · 0.8.5", Family: "vllm", Kind: "local_installation", Backend: "cuda", Path: "/engines/vllm/installation.json"}
		mod := core.ModelAsset{Name: "Qwen3-8B-HF", Format: "directory", Available: true, SizeBytes: ptr(int64(16 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-HF"}
		s := t3SweepState(eng, mod)
		s.ready.Workspace.Initialized = true
		s.progress = &inferyard.WorkspaceProgress{}

		est := 5.0
		var seenOpts tuning.AutoTuneOptions
		st := s.strataTuneState()
		st.allowSmallDiffs = true
		st.planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			seenOpts = opts
			return tuning.AutoTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Try: []tuning.AutoTunePlanArm{
					{Name: "gpu_mem_90", Knob: "--gpu-memory-utilization", Value: "0.90", AnswerClass: "exact"},
				},
			}, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			tr("sweep.autotune.toggle.auto"), tr("sweep.autotune.toggle.manual"),
			trf("sweep.strata.section.options", "engine", "vLLM"),
			tr("sweep.strata.allow_lossy"),
			trf("sweep.strata.action.start", "engine", "vLLM"),
			"gpu_mem_90",
		)
		requireNoTexts(t, tt, tr("sweep.strata.allow_small_diffs"))
		t3Assert(t, !seenOpts.AllowSmallDifferences, "expected AllowSmallDifferences=false for vLLM, got %+v", seenOpts)

		// Toggle Manual Sweep -> shows vLLM axes -> toggle back to Auto-Tune.
		click(t, tt, tr("sweep.autotune.toggle.manual"))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, tr("sweep.axis.gpu_memory_utilization"), tr("sweep.axis.kv_cache_dtype"))
		click(t, tt, tr("sweep.autotune.toggle.auto"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, !st.useManualSweep, "expected vLLM Auto-Tune toggle to restore Auto-Tune")

		// Completed result -> Save Preset + Launch Service hydrates vllmMemUtil and vllmKVDtype.
		gain, baseTok, tunedTok := 22.0, 70.0, 85.4
		st.job = &core.StrataAutoTuneJob{
			ID: "vllm-done", Family: "vllm", State: core.StrataTuneStateDone, Engine: eng.Name, Model: mod.Name, ContextSize: 16384,
			Result: &tuning.AutoTuneResult{
				Outcome: "tuned", Supported: true, GainPct: &gain, BaseDecodeTokS: &baseTok, ChosenDecodeTokS: &tunedTok,
				AnswerClass: "quality",
				Overlay: tuning.AutoTuneOverlay{
					Source: "vllm_auto", AnswerClass: "quality", Mode: "thorough", GainPct: &gain,
					Args: map[string]any{"--gpu-memory-utilization": "0.90", "--kv-cache-dtype": "fp8"},
				},
			},
		}
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.action.save_preset"))
		bumpTestTester(tt)
		settleFrames(tt)
		click(t, tt, tr("sweep.preset.save_button"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, len(s.recentServices) == 1 && s.recentServices[0].PresetName == "vllm-tuned" && s.recentServices[0].StrataTuning == nil,
			"expected saved vLLM preset, got %+v", s.recentServices)

		click(t, tt, tr("sweep.strata.action.launch"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.strataTuning == nil &&
			s.serviceParams.vllmMemUtil == "0.90" && s.serviceParams.vllmKVDtype == "fp8" && s.serviceParams.extraArgsText == "",
			"expected vLLM Launch Service drawer hydration, got page=%q open=%v mem=%q kv=%q extra=%q tuning=%+v",
			s.selected, s.serviceParams.open, s.serviceParams.vllmMemUtil, s.serviceParams.vllmKVDtype,
			s.serviceParams.extraArgsText, s.serviceParams.strataTuning)
	})
}
