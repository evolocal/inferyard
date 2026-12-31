package pages

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/bundles"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestEvalLiveReasoningInspectorDrawerElapsedAndSkipCueHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("live_reasoning_in_inspector_and_drawer_with_collapsible_toggle", func(t *testing.T) {
		s := readyState("benchmarks")
		now := time.Now().UTC()
		started := now.Add(-20 * time.Second).Format(time.RFC3339Nano)
		caseStart := now.Add(-6 * time.Second).Format(time.RFC3339Nano)
		thinkText := "第一步拆解题意：每排 15 箱，共 9 排。"
		s.detailID = "task-live-reason"
		s.detail = &core.RunTaskDetail{
			Task: core.RunTask{TaskId: "task-live-reason", State: "running", Bundle: ptr("zh-core"), StartedAt: &started},
			Progress: &core.RunProgress{
				Done:               0,
				Total:              ptr(int64(10)),
				CurrentCaseId:      ptr("zh-math-01"),
				CanSkipCurrentCase: true,
				Cases: []core.CaseProgress{
					{
						CaseId:            "zh-math-01",
						State:             "running",
						StartedAt:         &caseStart,
						Prompt:            ptr("仓库有 9 排货架，每排 15 箱货物，共计多少箱？"),
						ReasoningResponse: ptr(thinkText),
						ReasoningChars:    len([]rune(thinkText)),
					},
				},
			},
		}

		tt := t3Render(t, s.detailView, 1440, 960)
		liveHdr := trf("detail.reasoning.live_chars", "chars", len([]rune(thinkText)))
		requireTexts(t, tt, liveHdr, thinkText)
		requireNoTexts(t, tt, tr("detail.inspector.empty_hint"), tr("detail.timing.slow_skip_hint"))

		t3ClickCheck(t, tt, liveHdr, func() bool { return !tt.HasText(thinkText) })
		t3ClickCheck(t, tt, liveHdr, func() bool { return tt.HasText(thinkText) })

		s.detailCaseID = "zh-math-01"
		t3Notify(s, tt)
		requireRole(t, tt, ui.RoleDialog, tr("detail.case_drawer.title"))
		requireTexts(t, tt, liveHdr, thinkText)
		if countText(tt, tr("chat.wait.thinking")) > 0 {
			t.Fatalf("drawer should stream live reasoning instead of blocking on static thinking wait label")
		}

		s.detail.Progress.Cases[0].Response = ptr("共计 135 箱。")
		t3Notify(s, tt)
		requireTexts(t, tt, "共计 135 箱。", trf("detail.reasoning.chars", "chars", len([]rune(thinkText))))
	})

	t.Run("table_row_live_elapsed_ticks_and_skip_cue_activates_at_15s", func(t *testing.T) {
		s := readyState("benchmarks")
		var uiClockNow time.Time
		probe := t3Render(t, func() { uiClockNow = ui.Current().Now() }, 400, 200)
		probe.Close()
		if uiClockNow.IsZero() {
			uiClockNow = time.Now().UTC()
		}
		started := uiClockNow.Add(-30 * time.Second).Format(time.RFC3339Nano)
		fastStart := uiClockNow.Add(-5 * time.Second).Format(time.RFC3339Nano)
		s.detailID = "task-skip-cue"
		s.detail = &core.RunTaskDetail{
			Task: core.RunTask{TaskId: "task-skip-cue", State: "running", Bundle: ptr("zh-core"), StartedAt: &started},
			Progress: &core.RunProgress{
				Done:               1,
				Total:              ptr(int64(10)),
				CurrentCaseId:      ptr("zh-math-02"),
				CanSkipCurrentCase: true,
				Cases: []core.CaseProgress{
					{CaseId: "zh-math-01", State: "completed", QualityState: ptr("pass"), DurationMs: ptr(4000.0)},
					{CaseId: "zh-math-02", State: "running", StartedAt: &fastStart},
				},
			},
		}

		tt := t3Render(t, s.detailView, 1440, 960)
		requireTexts(t, tt, tr("detail.action.skip_case"), "6s")
		requireNoTexts(t, tt, tr("detail.timing.slow_skip_hint"))

		tt.Advance(2 * time.Second)
		tt.Frame()
		requireTexts(t, tt, "8s")
		requireNoTexts(t, tt, tr("detail.timing.slow_skip_hint"))

		tt.Advance(8 * time.Second)
		tt.Frame()
		requireTexts(t, tt, "16s", tr("detail.action.skip_case"), tr("detail.timing.slow_skip_hint"))
		requireRole(t, tt, ui.RoleButton, tr("detail.action.skip_case"))

		s.detail.Progress.CanSkipCurrentCase = false
		t3Notify(s, tt)
		requireNoTexts(t, tt, tr("detail.action.skip_case"), tr("detail.timing.slow_skip_hint"))
	})
}

func TestPreflightRealBundleCountsAndDynamicETAHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("real_embedded_external_and_custom_file_question_counts", func(t *testing.T) {
		for _, tc := range []struct {
			spec  string
			wantQ int
		}{
			{inferyard.DefaultBundleCore, 120},
			{inferyard.DefaultBundleOSOps, 30},
			{inferyard.DefaultBundlePelican, 1},
			{"zh-smoke", 24},
			{"zh-core-v3", 120},
		} {
			q, minM, maxM, ok := benchmarkBundleMeta(tc.spec)
			if !ok || q != tc.wantQ || minM <= 0 || maxM <= minM {
				t.Fatalf("benchmarkBundleMeta(%q) = (q=%d min=%d max=%d ok=%v), want q=%d", tc.spec, q, minM, maxM, ok, tc.wantQ)
			}
		}

		prev := bundles.ExternalSuites()
		t.Cleanup(func() { bundles.SetExternalSuites(prev) })
		extCases := make([]map[string]any, 40)
		for i := range extCases {
			extCases[i] = map[string]any{"case_id": "ext-c", "category": "qa"}
		}
		if errs := bundles.SetExternalSuites([]bundles.ExternalSuite{{
			Name:             "ext:custom-40q",
			Version:          "1.0.0",
			PredictsWorkload: "Custom Q&A evaluation workload",
			Cases:            extCases,
		}}); len(errs) > 0 {
			t.Fatalf("SetExternalSuites: %v", errs)
		}
		if q, minM, maxM, ok := benchmarkBundleMeta("ext:custom-40q"); !ok || q != 40 || minM != 2 || maxM != 4 {
			t.Fatalf("external suite meta = (%d, %d, %d, %v), want (40, 2, 4, true)", q, minM, maxM, ok)
		}

		customPath := filepath.Join(t.TempDir(), "local-custom.json")
		localCases := make([]map[string]any, 15)
		for i := range localCases {
			localCases[i] = map[string]any{"case_id": "loc-c", "category": "math"}
		}
		rawCustom, _ := json.Marshal(map[string]any{"bundle_id": "local-custom", "cases": localCases})
		writeTestFile(t, customPath, rawCustom)
		if q, minM, maxM, ok := benchmarkBundleMeta(customPath); !ok || q != 15 || minM <= 0 || maxM <= minM {
			t.Fatalf("custom local file bundle meta = (%d, %d, %d, %v), want q=15", q, minM, maxM, ok)
		}

		if _, _, _, ok := benchmarkBundleMeta("ext:unregistered-suite"); ok {
			t.Fatal("unregistered external suite should fall back cleanly to unknown")
		}
	})

	t.Run("dynamic_eta_scales_with_model_size_and_measured_tps", func(t *testing.T) {
		small := core.ModelAsset{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/models/small.gguf"}
		mid := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/mid.gguf"}
		large := core.ModelAsset{Name: "Llama-3.3-70B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(42 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/large.gguf"}

		_, sMin, sMax, _ := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, benchmarkETAProfile{Model: &small})
		_, mMin, mMax, _ := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, benchmarkETAProfile{Model: &mid})
		_, lMin, lMax, _ := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, benchmarkETAProfile{Model: &large})
		if !(sMin < mMin && mMin < lMin && sMax < mMax && mMax < lMax) {
			t.Fatalf("ETA should scale monotonically with model size: small=%d-%d mid=%d-%d large=%d-%d", sMin, sMax, mMin, mMax, lMin, lMax)
		}

		_, fastMin, fastMax, _ := benchmarkBundleMetaFor(inferyard.DefaultBundleCore, benchmarkETAProfile{Model: &large, MeasuredTPS: 80.0})
		if !(fastMin < mMin && fastMax < mMax) {
			t.Fatalf("high measured TPS should lower ETA below baseline: fast=%d-%d mid=%d-%d", fastMin, fastMax, mMin, mMax)
		}

		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{small, large})
		s.ready.Workspace.Initialized = true
		s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, small.Name, true, "prepare_candidate"
		s.progress = &inferyard.WorkspaceProgress{
			NextAction:      "prepare_candidate",
			DevicePreflight: inferyard.ProgressPreflight{Status: "ok", Path: ptr("/ws/device.json")},
			Bundles: []inferyard.BundleProgress{
				{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
				{Bundle: "zh-smoke", Phase: "candidate_missing"},
			},
		}
		s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}

		tt := t3Render(t, s.dashboardView, 1440, 1200)
		requireTexts(t, tt,
			trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", sMin, "max", sMax),
			trf("dashboard.cost.selected_summary_one", "questions", 120, "min", sMin, "max", sMax),
		)

		s.model = large.Name
		t3Notify(s, tt)
		requireTexts(t, tt,
			trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", lMin, "max", lMax),
			trf("dashboard.cost.selected_summary_one", "questions", 120, "min", lMin, "max", lMax),
		)
	})
}

func TestReportTableNoEmptyActionsColAndUnreadableRowHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("no_empty_actions_column_when_rows_have_no_actions", func(t *testing.T) {
		s := readyState("reports")
		s.nodes.reportsLoaded = true
		solo := t3UnifiedReport("solo-local-1", core.LocalNodeID, core.LocalNodeID, "Qwen3-8B-Q4_K_M.gguf", false)
		solo.RunSummaries[0].DecodeTPS = ptr(62.4)
		solo.RunSummaries[0].PeakRSSBytes = ptr(5.4 * float64(1<<30))
		solo.RunSummaries[0].Quality = core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(110)), Denominator: ptr(int64(120))}, Complete: true}
		s.nodes.unifiedReports = []core.UnifiedReportSummary{solo}

		var layout reportTableLayout
		tt := t3Render(t, func() {
			layout = computeReportTableLayout(s.nodes.unifiedReports, map[string]string{}, 1200)
			s.reportsTableView()
		}, 1280, 720)
		if layout.hasActions || layout.actionsW != 0 {
			t.Fatalf("expected no actions column when !hasActions, got hasActions=%v actionsW=%.1f", layout.hasActions, layout.actionsW)
		}
		requireTexts(t, tt,
			tr("reports.list.col.model"),
			tr("common.engine"),
			tr("reports.metrics.answer_pass"),
			tr("reports.list.col.throughput"),
			tr("common.memory"),
			"Qwen3-8B-Q4_K_M.gguf",
			"5.40 GiB",
		)
		requireNoTexts(t, tt, tr("reports.list.col.actions"))
	})

	t.Run("actions_column_shown_when_row_has_expandable_runs", func(t *testing.T) {
		s := readyState("reports")
		s.nodes.reportsLoaded = true
		multi := t3UnifiedReport("multi-local-1", core.LocalNodeID, core.LocalNodeID, "Qwen3-8B-Q4_K_M.gguf", false)
		multi.RunIds = []string{"run-1", "run-2"}
		multi.RunSummaries = append(multi.RunSummaries, core.ReportListRun{RunID: "run-2", Model: "Qwen3-14B-Q4_K_M.gguf", Engine: "mlx-lm", BundleLabel: "zh-core"})
		s.nodes.unifiedReports = []core.UnifiedReportSummary{multi}

		var layout reportTableLayout
		tt := t3Render(t, func() {
			layout = computeReportTableLayout(s.nodes.unifiedReports, map[string]string{}, 1200)
			s.reportsTableView()
		}, 1280, 720)
		if !layout.hasActions || layout.actionsW <= 0 {
			t.Fatalf("expected actions column for multi-run report, got hasActions=%v actionsW=%.1f", layout.hasActions, layout.actionsW)
		}
		requireTexts(t, tt, tr("reports.list.col.actions"))
	})

	t.Run("unreadable_row_renders_clean_status_affordance_wide_and_compact", func(t *testing.T) {
		s := readyState("reports")
		s.nodes.reportsLoaded = true
		healthy := t3UnifiedReport("healthy-1", core.LocalNodeID, core.LocalNodeID, "Qwen3-8B-Q4_K_M.gguf", false)
		healthy.RunSummaries[0].DecodeTPS = ptr(55.0)
		healthy.RunSummaries[0].PeakRSSBytes = ptr(5.1 * float64(1<<30))
		broken := core.UnifiedReportSummary{
			ReportSummary: core.ReportSummary{
				ReportId:   "corrupt-report-01",
				Path:       "/ws/reports/corrupt-report-01",
				Unreadable: true,
			},
			ReportRef: "corrupt-report-01",
			NodeID:    core.LocalNodeID,
			NodeName:  core.LocalNodeID,
		}
		s.nodes.unifiedReports = []core.UnifiedReportSummary{healthy, broken}

		ttWide := t3Render(t, s.reportsTableView, 1280, 720)
		requireTexts(t, ttWide,
			trf("reports.list.unreadable_heading", "id", "corrupt-report-01"),
			tr("reports.list.unreadable_body"),
			tr("reports.list.unreadable_status"),
			tr("reports.list.unreadable_inspect"),
		)
		statusR := requireFind(t, ttWide, tr("reports.list.unreadable_status"))
		headingR := requireFind(t, ttWide, trf("reports.list.unreadable_heading", "id", "corrupt-report-01"))
		if statusR.X <= headingR.X+100 {
			t.Fatalf("wide unreadable status should span metric columns to the right of heading: heading=%+v status=%+v", headingR, statusR)
		}

		ttCompact := t3Render(t, s.reportsTableView, 520, 720)
		requireTexts(t, ttCompact,
			trf("reports.list.unreadable_heading", "id", "corrupt-report-01"),
			tr("reports.list.unreadable_status"),
			tr("reports.list.unreadable_inspect"),
		)

		allTexts := ttWide.Texts()
		if slices.Contains(allTexts, "") {
			t.Fatalf("unexpected blank text node in reports table: %v", allTexts)
		}
		if strings.TrimSpace(tr("reports.list.unreadable_status")) == "" {
			t.Fatal("unreadable_status l10n must be non-empty")
		}
	})
}
