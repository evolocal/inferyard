package pages

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestC4BenchmarksPreflightRealBundlesAndCostSummaryHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	models := []core.ModelAsset{
		{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(22 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/qwen4.gguf"},
		{Name: "Wan-2.1-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/wan.gguf"},
		{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/models/qwen3-0.6b.gguf"},
	}
	s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, models)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","apple_silicon":true,"cpu_model":"Apple M5 Pro","memory_total_bytes":68719476736,"memory_available_bytes":33285996544,"gpu":{"devices":[{"name":"Apple M5 Pro","metal_supported":true}]}}}`)
	s.ready.Workspace.Initialized = true
	s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, models[0].Name, true, "prepare_candidate"
	s.agentBench = &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: "dima"}
	s.progress = &inferyard.WorkspaceProgress{
		NextAction:      "prepare_candidate",
		DevicePreflight: inferyard.ProgressPreflight{Status: "ok", Path: ptr("/ws/device.json")},
		Bundles: []inferyard.BundleProgress{
			{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
			{Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"},
			{Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"},
			{Bundle: "ext:custom-eval", Phase: "candidate_missing"},
		},
	}
	s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}

	tt := t3Render(t, s.dashboardView, 1440, 1200)

	// 1. 1-line green preflight summary strip replaces the legacy 3/6 stepper.
	requireTexts(t, tt,
		trf("dashboard.preflight.ready_summary_hw", "hardware", "Apple M5 Pro · 64.00 GiB"),
		tr("dashboard.preflight.expand"),
	)
	requireNoTexts(t, tt, "3 / 6", tr("dashboard.progress.row_label"), "快速摸底")

	// Expand preflight strip to inspect detailed checks.
	overlayClickSettle(t, tt, tr("dashboard.preflight.expand"))
	requireTexts(t, tt,
		tr("dashboard.preflight.item.env_ok"),
		trf("dashboard.preflight.item.hw_ok", "hardware", "Apple M5 Pro · 64.00 GiB"),
		trf("dashboard.preflight.item.assets_ok", "engines", 1, "models", 3),
	)

	// 2. Real suites preserved with question counts & ETA; zero invented suites.
	requireTexts(t, tt,
		inferyard.DefaultBundleCore,
		inferyard.DefaultBundlePelican,
		inferyard.DefaultBundleOSOps,
		"ext:custom-eval",
		trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", 6, "max", 12),
		trf("dashboard.bundle.meta_single_eta", "questions", 1, "min", 1, "max", 2),
		trf("dashboard.bundle.meta_count_eta", "questions", 30, "min", 5, "max", 10),
		tr("dashboard.bundle.meta_external"),
	)

	// 3. Total cost summary bar reflects selected suites & updates when toggling zh-os-ops.
	requireTexts(t, tt, trf("dashboard.cost.selected_summary_one", "questions", 120, "min", 6, "max", 12))
	overlayClickSettle(t, tt, inferyard.DefaultBundleOSOps)
	requireTexts(t, tt, trf("dashboard.cost.selected_summary", "suites", 2, "questions", 150, "min", 11, "max", 22))

	// 4. Rich model picker accepts rapid typing "Qwen3-0.6B" with zero dropped characters.
	rlOpenSelect(t, tt, tr("dashboard.candidate.model"))
	searchLbl := tr("dashboard.candidate.model") + " · " + tr("common.model_picker.search_placeholder")
	typeRealKeyboardChars(t, tt, searchLbl, "Qwen3-0.6B", func(i int, _ rune) {
		if i%2 == 0 {
			s.notify()
		}
	})
	tt.Frame()
	if got := requireRole(t, tt, ui.RoleTextField, searchLbl).Value; got != "Qwen3-0.6B" {
		t.Fatalf("benchmark model picker query = %q, want Qwen3-0.6B", got)
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0.gguf")
	requireNoTexts(t, tt, "Wan-2.1-Q4_K_M.gguf")
}

func TestC4RunDetailTimingSkipAndRuleBreakdownHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("live_timing_eta_and_honest_skip_button", func(t *testing.T) {
		s := readyState("benchmarks")
		now := time.Now().UTC()
		started := now.Add(-45 * time.Second).Format(time.RFC3339Nano)
		caseStart := now.Add(-18 * time.Second).Format(time.RFC3339Nano)
		s.detailID = "task-live-timing"
		s.detail = &core.RunTaskDetail{
			Task: core.RunTask{TaskId: "task-live-timing", State: "running", Bundle: ptr("zh-core"), StartedAt: &started},
			Progress: &core.RunProgress{
				Done:               2,
				Total:              ptr(int64(10)),
				CurrentCaseId:      ptr("zh-math-03"),
				CanSkipCurrentCase: true,
				Cases: []core.CaseProgress{
					{CaseId: "zh-math-01", State: "completed", QualityState: ptr("pass"), DurationMs: ptr(8000.0)},
					{CaseId: "zh-math-02", State: "completed", QualityState: ptr("fail"), DurationMs: ptr(12000.0), RuleChecks: []core.RuleCheck{
						{Rule: "numeric_with_unit", Label: "Numeric answer with unit", Passed: false, Expected: "135箱", Actual: "130", Message: "Expected 135箱"},
					}},
					{CaseId: "zh-math-03", State: "running", StartedAt: &caseStart},
				},
			},
		}
		tt := t3Render(t, s.detailView, 1440, 960)
		requireTexts(t, tt,
			tr("detail.action.skip_case"),
			trf("detail.timing.avg_case", "duration", "10.0s"),
			tr("detail.rules.title"),
			"Numeric answer with unit",
			"135箱",
			"130",
		)
		if !hasTextContaining(tt, "预计剩余 ~") {
			t.Fatalf("expected live ETA badge in run detail, got texts=%v", tt.Texts())
		}

		// When adapter does not support skipping (native / AgentBench), Skip button must not render.
		s.detail.Progress.CanSkipCurrentCase = false
		t3Notify(s, tt)
		requireNoTexts(t, tt, tr("detail.action.skip_case"))
	})

	t.Run("rule_breakdown_drawer_side_by_side_and_report_search", func(t *testing.T) {
		svc, root := newTestService(t, core.UserSettings{})
		runs := t3SevenRunBatch(t)
		lat := 420.0
		runs[0].Requests = []core.ReportRequest{
			{
				CaseID: "case-rule-fail-01", CategoryLabel: "math", State: "completed",
				Quality: ptr("fail"), LatencyMS: &lat,
				Prompt: ptr("Calculate total boxes."), Response: ptr("Total is 130."), ReferenceAnswer: ptr("135箱"),
				RuleChecks: []core.RuleCheck{
					{Rule: "valid_format", Label: "Format check", Passed: true},
					{Rule: "numeric_with_unit", Label: "Numeric with unit", Passed: false, Expected: "135箱", Actual: "130", Message: "Value mismatch"},
				},
			},
			{
				CaseID: "case-legacy-pass-02", CategoryLabel: "qa", State: "completed",
				Quality: ptr("pass"), LatencyMS: &lat,
				Prompt: ptr("Boiling point?"), Response: ptr("100C"),
			},
		}
		runs[0].Dashboard.Latency = core.ReportLatency{SampleCount: ptr(int64(2)), Excluded: ptr(int64(0)), Min: &lat, P50: &lat, Max: &lat}
		t3WriteRuns(t, root, "c4-rules-report", runs...)
		s := readyState("reports")
		s.ctx, s.service = t.Context(), svc
		s.openReport("c4-rules-report")

		tt := t3Render(t, s.reportView, 1440, 1800)

		// Inline inspector shows Rule Breakdown (Pass/Fail + expected vs actual) on wide screen.
		requireTexts(t, tt,
			tr("detail.rules.title"),
			trf("detail.rules.summary", "passed", 1, "total", 2),
			"Format check",
			"Numeric with unit",
			"135箱",
			"130",
			"Value mismatch",
		)

		// Clicking the failed case opens full drawer with side-by-side Response vs Expected Answer.
		t3ClickCheck(t, tt, "case-rule-fail-01", func() bool { return s.openedReport.detailCaseOpen })
		respHdr := requireFind(t, tt, tr("detail.case_drawer.response_title"))
		expHdr := requireFind(t, tt, tr("detail.case_drawer.expected_title"))
		if expHdr.X <= respHdr.X+100 {
			t.Fatalf("expected side-by-side Output vs Reference columns on wide modal: resp=%+v exp=%+v", respHdr, expHdr)
		}
		t3KeyCheck(t, tt, 0, ui.KeyEscape, func() bool { return !s.openedReport.detailCaseOpen })

		// Phase B search fix on report run picker: typing "polystrata" with real keyboard events drops 0 chars.
		rlClickSettle(t, tt, "53.8% · 12.25 tok/s")
		runSearchLbl := tr("reports.detail.search_runs_aria")
		requireRole(t, tt, ui.RoleTextField, runSearchLbl)
		typeRealKeyboardChars(t, tt, runSearchLbl, "polystrata", func(i int, _ rune) {
			if i%2 == 0 {
				s.notify()
			}
		})
		tt.Frame()
		if got := requireRole(t, tt, ui.RoleTextField, runSearchLbl).Value; got != "polystrata" {
			t.Fatalf("report run picker search = %q, want polystrata", got)
		}
		requireTexts(t, tt, "9.90 tok/s · 38.54 GiB")
		t3Key(tt, 0, ui.KeyEscape)

		// Phase B search fix on report requests filter: typing via real keyboard filters locally without losing focus.
		reqSearchPH := tr("reports.tables.requests.search_placeholder")
		clickMatchedRole(t, tt, ui.RoleTextField, reqSearchPH, false)
		typeRealKeyboardChars(t, tt, reqSearchPH, "legacy", nil)
		tt.Frame()
		if s.openedReport.requestsQuery != "legacy" {
			t.Fatalf("requestsQuery = %q, want legacy", s.openedReport.requestsQuery)
		}
		requireTexts(t, tt, "case-legacy-pass-02")
		requireNoTexts(t, tt, "case-rule-fail-01")
	})
}

func TestC4OptimizeMutexIntraGroupAndWhiteBoxHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("mutex_notice_plain_hints_and_starter_presets", func(t *testing.T) {
		model := t3LlamaModel(32768)
		s := t3SweepState(t3LlamaEng, model)
		s.selected = "optimize"
		s.ready.Workspace.Initialized = true
		s.strataTuneState().useManualSweep = true
		s.tasks = []core.RunTask{{TaskId: "bench-busy-1", State: "running", Bundle: ptr("zh-core"), ModelName: model.Name}}
		s.runProgress = &core.RunProgress{
			Done: 10, Total: ptr(int64(120)),
			Cases: []core.CaseProgress{{CaseId: "c1", State: "completed", DurationMs: ptr(4000.0)}},
		}

		tt := t3Render(t, s.optimizeView, 1440, 1800)
		requireTexts(t, tt,
			tr("sweep.mutex.view_running"),
			tr("sweep.hint.speed_floor"),
			tr("sweep.hint.smoke"),
			tr("sweep.starter.balanced"),
			tr("sweep.starter.low_memory"),
			tr("sweep.starter.long_context"),
			tr("sweep.axis_hint.context_size"),
			tr("sweep.axis_hint.kv_cache_type"),
		)

		// Starter preset populates axis selections cleanly.
		overlayClickSettle(t, tt, tr("sweep.starter.low_memory"))
		t3Assert(t, s.sweepState().values[core.RunParamKVCacheType]["q8_0"] && s.sweepState().values[core.RunParamFlashAttn]["on"],
			"low_memory starter preset did not populate expected axes: %+v", s.sweepState().values)

		// Clicking mutex CTA navigates back to the running benchmark flow.
		overlayClickSettle(t, tt, tr("sweep.mutex.view_running"))
		t3Assert(t, s.selected == "benchmarks" && s.benchFlowOpen,
			"mutex view running action: selected=%q benchFlowOpen=%v detailID=%q", s.selected, s.benchFlowOpen, s.detailID)
	})

	t.Run("intra_group_progress_whitebox_4dim_and_thinking_off_guard", func(t *testing.T) {
		// 1. Running sweep displays intra-group stage, 18/120 progress, elapsed, and ETA.
		runningRec := t3SweepRecord("sweep-intra-live", []core.SweepItem{
			{
				SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemRunning, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "f16"}, Request: t3LlamaBaseReq},
				Round:         2,
				LiveProgress: &core.SweepItemLiveProgress{
					ItemIndex:            0,
					Stage:                core.SweepStageBenchmark,
					CompletedCases:       18,
					TotalCases:           ptr(int64(120)),
					CurrentCaseID:        "zh-math-19",
					CurrentCaseElapsedMS: ptr(int64(14000)),
					ElapsedMS:            95000,
					EstimatedRemainingMS: ptr(int64(320000)),
				},
			},
			{SweepPlanItem: core.SweepPlanItem{Index: 1, Status: core.SweepItemPending, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "q8_0"}, Request: t3LlamaBaseReq}, Round: 2},
		}, nil)
		runningRec.State = core.SweepStateRunning

		s := readyState("optimize")
		s.sweeps = []core.SweepRecord{runningRec}
		s.openSweep(runningRec.ID)
		ttLive := t3Render(t, s.sweepResultView, 1440, 1200)
		requireTexts(t, ttLive,
			trf("sweep.live.stage_cases", "stage", tr("sweep.stage.benchmark"), "done", 18, "total", 120),
			trf("sweep.live.elapsed", "duration", "1m 35s"),
			trf("sweep.live.eta", "duration", "5m 20s"),
			"zh-math-19",
		)

		// 2. Completed sweep with 3 items across speed/memory/context dimensions.
		rec := t3SweepRecord("sweep-whitebox-4dim", []core.SweepItem{
			t3SweepDoneItem(0, "f16", 112, 48.0, 9.0, func(it *core.SweepItem) { it.Request.ContextSize = 8192 }),
			t3SweepDoneItem(1, "q8_0", 110, 72.0, 6.2, func(it *core.SweepItem) { it.Lossy = true; it.Request.ContextSize = 16384 }),
			t3SweepDoneItem(2, "q4_0", 108, 64.0, 4.8, func(it *core.SweepItem) { it.Lossy = true; it.Request.ContextSize = 32768 }),
		}, nil)
		s.sweeps = append(s.sweeps, rec)
		s.openSweep(rec.ID)
		tt := t3Render(t, s.sweepResultView, 1440, 1500)

		requireTexts(t, tt,
			tr("sweep.pref.recommended"),
			tr("sweep.pref.fastest"),
			tr("sweep.pref.lowest_memory"),
			tr("sweep.pref.largest_context"),
			trf("sweep.recommend.vs_runner_up", "index", 2),
		)

		// Switch to Fastest -> item #2 (72.0 tok/s) wins with explicit reason & deltas.
		overlayClickSettle(t, tt, tr("sweep.pref.fastest"))
		t3Assert(t, s.sweepResultUI().pref == core.SweepPrefFastest, "pref = %q", s.sweepResultUI().pref)
		requireTexts(t, tt, tr("sweep.recommend.reason.fastest_speed"), "72.00 tok/s")

		// Switch to Lowest Memory -> item #3 (4.80 GiB) wins.
		overlayClickSettle(t, tt, tr("sweep.pref.lowest_memory"))
		requireTexts(t, tt, tr("sweep.recommend.reason.lowest_memory"), "4.80 GiB")

		// Switch to Largest Context -> item #3 (32K) wins with context delta.
		overlayClickSettle(t, tt, tr("sweep.pref.largest_context"))
		requireTexts(t, tt, tr("sweep.recommend.reason.largest_context"), "+16K")

		// 3. Thinking-off batch MUST NEVER recommend and shows honest notice instead.
		offRec := rec
		offRec.ID = "sweep-thinking-off"
		offRec.ReasoningMode = core.ReasoningModeOff
		s.sweeps = append(s.sweeps, offRec)
		s.openSweep(offRec.ID)
		t3Notify(s, tt)
		requireTexts(t, tt, tr("sweep.recommend.thinking_off_notice"))
		requireNoTexts(t, tt, tr("sweep.pref.label"), tr("sweep.pref.fastest"), tr("sweep.pref.recommended"))
	})
}

func TestC4LeaderboardLocalHardwareAnchorAndSearchHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("leaderboard")
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","apple_silicon":true,"cpu_model":"Apple M5 Pro","memory_total_bytes":68719476736,"gpu":{"devices":[{"name":"Apple M5 Pro","metal_supported":true}]}}}`)
	lb := s.ensureLeaderboardInited()
	lb.officialLoaded = true
	lb.officialRows = []leaderboardRow{
		{Key: "r1", ArtifactID: "qwen3-0.6b-q8", ModelTitle: "Qwen3-0.6B-Q8_0", Quantization: "Q8_0", HardwareKey: "apple-m5-pro-64gb", HardwareLabel: "Apple M5 Pro 64GB", Engine: "llama.cpp", Backend: "metal", Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.84), SpeedTPS: ptr(185.0), Date: "2026-12-20"},
		{Key: "r2", ArtifactID: "llama3-8b-q4", ModelTitle: "Llama-3-8B", Quantization: "Q4_K_M", HardwareKey: "nvidia-rtx-4090-24gb", HardwareLabel: "NVIDIA RTX 4090 24GB", Engine: "llama.cpp", Backend: "cuda", Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.91), SpeedTPS: ptr(120.0), Date: "2026-12-21"},
	}

	tt := t3Render(t, s.leaderboardView, 1440, 1000)

	// Local Hardware Anchor Strip renders machine hardware reference and 1-click filter.
	requireTexts(t, tt,
		trf("community.leaderboard.local_hw_label", "hardware", "Apple M5 Pro · 64.00 GiB"),
		tr("community.leaderboard.local_hw_filter"),
	)

	// 1-click "Filter to my hardware" narrows to local hardware, and toggles off cleanly.
	overlayClickSettle(t, tt, tr("community.leaderboard.local_hw_filter"))
	t3Assert(t, lb.filters.Hardware == "apple-m5-pro-64gb", "hardware filter = %q", lb.filters.Hardware)
	requireTexts(t, tt, tr("community.leaderboard.local_hw_filter_active"), "Qwen3-0.6B-Q8_0")
	requireNoTexts(t, tt, "Llama-3-8B")
	overlayClickSettle(t, tt, tr("community.leaderboard.local_hw_filter_active"))
	t3Assert(t, lb.filters.Hardware == "", "hardware filter should clear on second click, got %q", lb.filters.Hardware)

	// Real keyboard typing into lb-search filters locally without losing focus or dropping chars.
	searchPH := tr("community.leaderboard.search_placeholder")
	clickMatchedRole(t, tt, ui.RoleTextField, searchPH, false)
	typeRealKeyboardChars(t, tt, searchPH, "Qwen3-0.6B", nil)
	tt.Frame()
	if lb.filters.Query != "Qwen3-0.6B" {
		t.Fatalf("leaderboard query = %q, want Qwen3-0.6B", lb.filters.Query)
	}
	requireTexts(t, tt, "Qwen3-0.6B-Q8_0")
	requireNoTexts(t, tt, "Llama-3-8B")
}
