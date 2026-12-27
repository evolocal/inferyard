package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestTuneRule2AWhiteBoxExplanationAndSwitcherHeadless(t *testing.T) {
	ctxTieRec := t3SweepRecord("sweep-rule2a-ctx", []core.SweepItem{
		t3SweepDoneItem(0, "f16", 100, 50.4, 6.00, func(it *core.SweepItem) { it.Request.ContextSize = 2048 }),
		t3SweepDoneItem(1, "f16", 100, 50.0, 6.03, func(it *core.SweepItem) { it.Request.ContextSize = 8192 }),
	}, nil)
	speedTieRec := t3SweepRecord("sweep-rule2a-speed", []core.SweepItem{
		t3SweepDoneItem(0, "f16", 100, 50.0, 6.00, func(it *core.SweepItem) { it.Request.ContextSize = 8192 }),
		t3SweepDoneItem(1, "q8_0", 100, 50.6, 6.02, func(it *core.SweepItem) { it.Request.ContextSize = 8192 }),
	}, nil)

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			s := readyState("optimize")
			s.sweeps = []core.SweepRecord{ctxTieRec, speedTieRec}
			s.openSweep(ctxTieRec.ID)

			tt := t3Render(t, s.sweepResultView, 1440, 1400)
			requireTexts(t, tt,
				tr("sweep.pref.recommended"),
				tr("sweep.pref.fastest"),
				tr("sweep.pref.lowest_memory"),
				tr("sweep.pref.largest_context"),
				trf("sweep.recommend.noise_note_larger_context", "ctx", "8K"),
				"#2",
			)

			overlayClickSettle(t, tt, tr("sweep.pref.lowest_memory"))
			t3Assert(t, s.sweepResultUI().pref == core.SweepPrefLowestMemory, "pref = %q", s.sweepResultUI().pref)
			requireTexts(t, tt, tr("sweep.recommend.reason.lowest_memory"), "6.00 GiB")

			overlayClickSettle(t, tt, tr("sweep.pref.fastest"))
			t3Assert(t, s.sweepResultUI().pref == core.SweepPrefFastest, "pref = %q", s.sweepResultUI().pref)
			requireTexts(t, tt, tr("sweep.recommend.reason.fastest_speed"), "50.40 tok/s")

			s.openSweep(speedTieRec.ID)
			t3Notify(s, tt)
			requireTexts(t, tt, tr("sweep.recommend.noise_note_higher_speed"))
		})
	}
}

func TestManagedServicesUsageParityAndScrollResetHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const eng, mA, mB = "llama.cpp · Metal", "Qwen3-14B-Instruct-LongName-Alpha-HorizontalScroll-Test-Model-Q4_K_M.gguf", "DeepSeek-R1-Beta-Q8_0.gguf"
	s := newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{
		{Name: mA, Format: "gguf", Available: true, SizeBytes: ptr(int64(8 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/a.gguf"},
		{Name: mB, Format: "gguf", Available: true, SizeBytes: ptr(int64(6 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/b.gguf"},
	})
	svcA := runningStandaloneSvc("svc-a", mA, eng, "llama-cpp", 16384, 8080)
	svcA.Model, svcA.Endpoint = mA, "http://127.0.0.1:8080"
	svcB := runningStandaloneSvc("svc-b", mB, eng, "llama-cpp", 8192, 8081)
	svcB.Model, svcB.Endpoint = mB, "http://127.0.0.1:8081"
	s.managedServices, s.engineState = []core.EngineState{svcA, svcB}, svcA
	s.markServiceExpanded(serviceKey(svcA))
	s.markServiceExpanded(serviceKey(svcB))

	var scA, scAPy, scB *ui.ScrollState
	keyACurl := serviceUsageCodeBlockKey("http://127.0.0.1:8080/v1", mA, "curl")
	keyAPy := serviceUsageCodeBlockKey("http://127.0.0.1:8080/v1", mA, "python")
	keyBCurl := serviceUsageCodeBlockKey("http://127.0.0.1:8081/v1", mB, "curl")
	t3Assert(t, keyACurl != keyBCurl && strings.Contains(keyACurl, mA) && strings.Contains(keyBCurl, mB), "keys must isolate services: %q vs %q", keyACurl, keyBCurl)

	tt := t3Render(t, func() {
		s.view()
		scA = studioCodeBlockScrollState(keyACurl)
		scAPy = studioCodeBlockScrollState(keyAPy)
		scB = studioCodeBlockScrollState(keyBCurl)
	}, 1280, 1400)

	requireRole(t, tt, ui.RoleButton, tr("common.usage_examples")+" · "+mA)
	requireRole(t, tt, ui.RoleButton, tr("common.usage_examples")+" · "+mB)
	requireNoRole(t, tt, ui.RoleButton, tr("common.action.open_web_ui")+" · "+mA)

	overlayClickSettle(t, tt, tr("common.more")+" · "+mA)
	requireTexts(t, tt, tr("common.action.open_web_ui"))
	tt.Key(0, ui.KeyEscape)
	settleFrames(tt)

	overlayClickSettle(t, tt, tr("common.usage_examples")+" · "+mA)
	t3Assert(t, s.serviceUsage.open && s.serviceUsage.baseURL == "http://127.0.0.1:8080/v1" && s.serviceUsage.model == mA, "expected service A usage drawer")
	requireTexts(t, tt, tr("common.codeblock.wrap_mode"))
	t3Assert(t, scA.MaxX() <= 0.5, "usage snippet should wrap by default without horizontal overflow, maxX=%.1f", scA.MaxX())

	overlayClickSettle(t, tt, tr("services.usage.copy_code"))
	t3Assert(t, tt.Clipboard() == buildUsageSnippet("curl", "http://127.0.0.1:8080/v1", mA), "copy must keep original un-wrapped snippet, got %q", tt.Clipboard())

	overlayClickSettle(t, tt, tr("common.codeblock.switch_to_single_line"))
	requireTexts(t, tt, tr("common.codeblock.single_line_mode"))
	t3Assert(t, scA.MaxX() > 0.5, "single-line mode should expose horizontal overflow, maxX=%.1f", scA.MaxX())
	scA.ScrollTo(140, 24, ui.Animation{})
	settleFrames(tt)
	t3Assert(t, scA.X() > 0, "expected scrolled X on service A curl, got %.1f", scA.X())

	overlayClickSettle(t, tt, tr("services.usage.tab.python"))
	t3Assert(t, s.serviceUsage.tab == "python" && scAPy.X() == 0 && scAPy.Y() == 0, "python tab must start at (0,0), got (%.1f,%.1f)", scAPy.X(), scAPy.Y())
	requireTexts(t, tt, tr("common.codeblock.wrap_mode"))

	scAPy.ScrollTo(90, 12, ui.Animation{})
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("services.usage.tab.curl"))
	t3Assert(t, s.serviceUsage.tab == "curl" && scA.X() == 0 && scA.Y() == 0, "switching back to curl must reset scroll to (0,0), got (%.1f,%.1f)", scA.X(), scA.Y())
	requireTexts(t, tt, tr("common.codeblock.single_line_mode"))

	scA.ScrollTo(110, 16, ui.Animation{})
	settleFrames(tt)
	s.serviceUsage.open = false
	t3Notify(s, tt)

	overlayClickSettle(t, tt, tr("common.usage_examples")+" · "+mB)
	t3Assert(t, s.serviceUsage.open && s.serviceUsage.baseURL == "http://127.0.0.1:8081/v1" && scB.X() == 0 && scB.Y() == 0, "service B must start at (0,0), got (%.1f,%.1f)", scB.X(), scB.Y())
	requireTexts(t, tt, tr("common.codeblock.wrap_mode"))

	s.serviceUsage.open = false
	t3Notify(s, tt)
	overlayClickSettle(t, tt, tr("common.usage_examples")+" · "+mA)
	t3Assert(t, s.serviceUsage.open && scA.X() == 0 && scA.Y() == 0, "reopening service A must reset scroll to (0,0), got (%.1f,%.1f)", scA.X(), scA.Y())
	requireTexts(t, tt, tr("common.codeblock.single_line_mode"))
}

func TestRemoteEvalPreflightCostBarTuneSkipTickAndRoutingHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("remote_eval_preflight_strip_and_cost_bar", func(t *testing.T) {
		s := seedHeadlessNodesState("benchmarks", false)
		s.openRemoteNewBenchmark()
		s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}
		tt := t3Render(t, s.remoteBenchmarkFlowView, 1440, 1200)

		requireNoTexts(t, tt, "3 / 6", tr("dashboard.progress.row_label"))
		requireTexts(t, tt,
			trf("dashboard.preflight.ready_summary_hw", "hardware", "Ryzen 9 · 64.00 GiB"),
			tr("dashboard.preflight.expand"),
		)
		_, minCore, maxCore, okCore := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, s.benchmarkETAProfile())
		t3Assert(t, okCore, "expected known meta for zh-core")
		requireTexts(t, tt, trf("dashboard.cost.selected_summary_one", "questions", 120, "min", minCore, "max", maxCore))

		overlayClickSettle(t, tt, tr("dashboard.preflight.expand"))
		requireTexts(t, tt,
			tr("dashboard.preflight.item.env_ok"),
			trf("dashboard.preflight.item.hw_ok", "hardware", "Ryzen 9 · 64.00 GiB"),
			trf("dashboard.preflight.item.assets_ok", "engines", 1, "models", 1),
		)

		overlayClickSettle(t, tt, inferyard.DefaultBundleOSOps)
		_, minOS, maxOS, okOS := benchmarkBundleMetaFor(inferyard.DefaultBundleOSOps, s.benchmarkETAProfile())
		t3Assert(t, okOS, "expected known meta for zh-os-ops")
		requireTexts(t, tt, trf("dashboard.cost.selected_summary", "suites", 2, "questions", 150, "min", minCore+minOS, "max", maxCore+maxOS))
	})

	t.Run("tune_live_trial_skip_button_and_1s_tick", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		var uiNow time.Time
		probe := t3Render(t, func() { uiNow = ui.Current().Now() }, 400, 200)
		probe.Close()
		if uiNow.IsZero() {
			uiNow = time.Now().UTC()
		}
		caseStart := uiNow.Add(-5 * time.Second).Format(time.RFC3339Nano)
		runningRec := t3SweepRecord("sweep-live-skip-tick", []core.SweepItem{
			{
				SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemRunning, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "f16"}, Request: t3LlamaBaseReq},
				Round:         2,
				TaskID:        "task-sweep-skip-1",
				RunID:         "run-sweep-skip-1",
				LiveProgress: &core.SweepItemLiveProgress{
					ItemIndex:            0,
					Stage:                core.SweepStageBenchmark,
					TaskID:               "task-sweep-skip-1",
					RunID:                "run-sweep-skip-1",
					CompletedCases:       4,
					TotalCases:           ptr(int64(20)),
					CurrentCaseID:        "zh-math-05",
					CurrentCaseStartedAt: &caseStart,
					CurrentCaseElapsedMS: ptr(int64(5000)),
					ElapsedMS:            42000,
					CanSkipCurrentCase:   true,
				},
			},
		}, nil)
		runningRec.State = core.SweepStateRunning

		s := readyState("optimize")
		s.ctx, s.sweeps = t.Context(), []core.SweepRecord{runningRec}
		s.openSweep(runningRec.ID)
		s.service = svc

		tt := t3Render(t, s.sweepResultView, 1440, 1200)
		requireTexts(t, tt,
			"zh-math-05",
			trf("detail.timing.current_elapsed", "duration", "6s"),
			tr("detail.action.skip_case"),
		)
		requireRole(t, tt, ui.RoleButton, tr("detail.action.skip_case"))

		tt.Advance(2 * time.Second)
		tt.Frame()
		requireTexts(t, tt, trf("detail.timing.current_elapsed", "duration", "8s"))

		overlayClickSettle(t, tt, tr("detail.action.skip_case"))
		t3Assert(t, s.failure != nil && s.failure.Code == "not_found", "clicking skip must call service.SkipCase(taskID, caseID), got failure=%+v", s.failure)

		s.failure = nil
		s.sweeps[0].Items[0].LiveProgress.CanSkipCurrentCase = false
		t3Notify(s, tt)
		requireNoTexts(t, tt, tr("detail.action.skip_case"))
	})

	t.Run("benchmarks_running_sweep_rows_route_to_optimize", func(t *testing.T) {
		recA := t3SweepRecord("sw-route-a", []core.SweepItem{
			{SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemRunning, Request: core.StandaloneStartRequest{Model: "Alpha-Model.gguf", Engine: "llama.cpp", ContextSize: 8192}}},
		}, nil)
		recA.State = core.SweepStateRunning
		recA.Base = core.StandaloneStartRequest{Model: "Alpha-Model.gguf", Engine: "llama.cpp", ContextSize: 8192}

		recB := t3SweepRecord("sw-route-b", []core.SweepItem{
			{SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemPending, Request: core.StandaloneStartRequest{Model: "Beta-Model.gguf", Engine: "llama.cpp", ContextSize: 8192}}},
		}, nil)
		recB.State = core.SweepStateInterrupted
		recB.Base = core.StandaloneStartRequest{Model: "Beta-Model.gguf", Engine: "llama.cpp", ContextSize: 8192}

		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{t3LlamaModel(32768)})
		s.sweeps = []core.SweepRecord{recA, recB}

		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1440, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		overlayClickSettle(t, tt, "Alpha-Model.gguf · llama.cpp")
		advanceSettle(tt, time.Second)
		t3Assert(t, s.selected == "optimize" && s.openedSweepID() == recA.ID && !s.benchmarksOwnsOpenedSweep(), "expected optimize routing for recA, got sel=%q id=%q benchOwn=%v", s.selected, s.openedSweepID(), s.benchmarksOwnsOpenedSweep())
		optNav, ok := tt.AccessNamed(tr("nav.optimize"))
		t3Assert(t, ok && optNav.Current == ui.CurrentPage, "optimize nav must be active, got ok=%v cur=%v", ok, optNav.Current)

		clickMatchedRole(t, tt, ui.RoleButton, tr("nav.benchmarks"), false)
		advanceSettle(tt, time.Second)
		t3Assert(t, s.selected == "benchmarks", "expected return to benchmarks, got %q", s.selected)

		overlayClickSettle(t, tt, "Beta-Model.gguf · llama.cpp")
		advanceSettle(tt, time.Second)
		t3Assert(t, s.selected == "optimize" && s.openedSweepID() == recB.ID && !s.benchmarksOwnsOpenedSweep(), "expected optimize routing for recB, got sel=%q id=%q benchOwn=%v", s.selected, s.openedSweepID(), s.benchmarksOwnsOpenedSweep())
	})
}
