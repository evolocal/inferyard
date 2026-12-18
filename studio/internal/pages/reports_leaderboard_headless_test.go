package pages

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func rlClickSettle(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	settleFrames(tt)
}

func rlOpenSelect(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info := requireRole(t, tt, ui.RolePopUpButton, label)
	tt.ClickAt(info.Bounds.Center())
	settleMotion(tt)
	tt.Frame()
}

func rlPickOption(t *testing.T, tt *ui.Tester, optionLabel string) {
	t.Helper()
	info := requireRole(t, tt, ui.RoleListItem, optionLabel)
	tt.ClickAt(info.Bounds.Center())
	settleMotion(tt)
	tt.Frame()
}

func rlSelectOption(t *testing.T, tt *ui.Tester, triggerLabel, optionLabel string) {
	t.Helper()
	rlOpenSelect(t, tt, triggerLabel)
	rlPickOption(t, tt, optionLabel)
}

func rlUnifiedReport(ref, reportID, nodeID, nodeName, model string, remote, online, canResume, canRerun bool) core.UnifiedReportSummary {
	return core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: reportID, Path: "/ws/reports/" + reportID, RunIds: []string{"run-" + reportID},
			RunSummaries: []core.ReportListRun{{RunID: "run-" + reportID, Model: model, Engine: "llama.cpp", BundleLabel: "zh-core"}},
		},
		ReportRef: ref, NodeID: nodeID, NodeName: nodeName,
		IsRemote: remote, SourceOnline: online, CanResume: canResume, CanRerun: canRerun,
	}
}

func TestReportsTabsFiltersAndRemoteActionsHeadless(t *testing.T) {
	s := readyState("reports")
	s.ctx = t.Context()
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	s.nodes.snapshots = []core.NodeSnapshot{
		{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, Transport: core.NodeTransportLocal}, Online: true},
		{Record: core.NodeRecord{NodeID: "node-gpu", DisplayName: "Linux GPU", Platform: "linux/amd64"}, Online: true},
	}
	s.nodes.reportsLoaded = true
	s.nodes.unifiedReports = []core.UnifiedReportSummary{
		rlUnifiedReport("local-solo", "local-solo", core.LocalNodeID, core.LocalNodeID, "Alpha-Solo-Q4.gguf", false, true, false, false),
		rlUnifiedReport("local-sweep", "local-sweep", core.LocalNodeID, core.LocalNodeID, "Beta-Sweep-Q4.gguf", false, true, false, false),
		rlUnifiedReport("remote://node-gpu/rem-1", "rem-1", "node-gpu", "Linux GPU", "Gamma-Remote-Q8.gguf", true, true, true, true),
	}
	sweepReq := core.StandaloneStartRequest{Model: "Beta-Sweep-Q4.gguf", Engine: "llama.cpp", ContextSize: 8192}
	s.sweeps = []core.SweepRecord{{
		ID: "sweep-101", NodeID: core.LocalNodeID, State: "done", Family: "llama-cpp", Base: sweepReq,
		Items: []core.SweepItem{{SweepPlanItem: core.SweepPlanItem{Index: 0, Status: "done", Request: sweepReq}, ReportPath: "/ws/reports/local-sweep"}},
	}}

	var resumedRef, rerunRef string
	s.nodes.resumeRemoteFn = func(_ context.Context, nodeID, reportID string) ([]core.RunTask, *core.ApiError) {
		resumedRef = nodeID + "/" + reportID
		return []core.RunTask{{TaskId: "resume-task-1", State: "queued"}}, nil
	}
	s.nodes.rerunRemoteFn = func(_ context.Context, nodeID, reportID string) ([]core.RunTask, *core.ApiError) {
		rerunRef = nodeID + "/" + reportID
		return []core.RunTask{{TaskId: "rerun-task-1", State: "queued"}}, nil
	}

	tt := renderThemed(s.view, 1280, 1800)
	defer tt.Close()
	settleFrames(tt)

	// Switch across all 3 Reports tabs.
	for _, tc := range []struct {
		label, expectText string
		tab               int
	}{
		{l10n.TR("common.context_speed"), l10n.TR("reports.speed.empty_description"), reportsTabSpeed},
		{l10n.TR("sweep.tab"), "Beta-Sweep-Q4.gguf", reportsTabSweeps},
		{l10n.TR("reports.tab.reports"), "Alpha-Solo-Q4.gguf", reportsTabList},
	} {
		rlClickSettle(t, tt, tc.label)
		if s.reportsTab != tc.tab {
			t.Fatalf("expected reportsTab=%d, got %d", tc.tab, s.reportsTab)
		}
		requireTexts(t, tt, tc.expectText)
	}

	// Source filter toggles: Standalone / Sweep / All.
	for _, tc := range []struct{ btn, want, show, hide string }{
		{l10n.TR("reports.list.filter.standalone"), "standalone", "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf"},
		{l10n.TR("sweep.history.badge"), "sweep", "Beta-Sweep-Q4.gguf", "Alpha-Solo-Q4.gguf"},
		{l10n.TR("dashboard.history.filter.all"), "", "Gamma-Remote-Q8.gguf", ""},
	} {
		rlClickSettle(t, tt, tc.btn)
		if s.reportsUI.sourceFilter != tc.want {
			t.Fatalf("expected sourceFilter=%q, got %q", tc.want, s.reportsUI.sourceFilter)
		}
		requireTexts(t, tt, tc.show)
		if tc.hide != "" {
			requireNoTexts(t, tt, tc.hide)
		}
	}

	// Unified search query typing & remote Resume/Rerun quick actions + Clear Filters.
	click(t, tt, l10n.TR("reports.list.search_placeholder"))
	tt.Type("Gamma-Remote")
	settleFrames(tt)
	if s.reportsUI.query != "Gamma-Remote" {
		t.Fatalf("expected query Gamma-Remote, got %q", s.reportsUI.query)
	}
	requireTexts(t, tt, "Gamma-Remote-Q8.gguf", l10n.TRf("common.table.filtered_count", "filtered", 1, "total", 3))
	requireNoTexts(t, tt, "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf")

	click(t, tt, l10n.TR("nodes.reports.resume"))
	drainNodeUpdates(t, updates, "remote report resume", func() bool { return !s.busy && resumedRef != "" })
	settleFrames(tt)
	if resumedRef != "node-gpu/rem-1" || s.failure != nil {
		t.Fatalf("unexpected remote resume result: ref=%q failure=%+v", resumedRef, s.failure)
	}
	click(t, tt, l10n.TR("nodes.reports.rerun"))
	drainNodeUpdates(t, updates, "remote report rerun", func() bool { return !s.busy && rerunRef != "" })
	settleFrames(tt)
	if rerunRef != "node-gpu/rem-1" || s.failure != nil {
		t.Fatalf("unexpected remote rerun result: ref=%q failure=%+v", rerunRef, s.failure)
	}

	rlClickSettle(t, tt, l10n.TR("common.table.clear_filters"))
	if s.reportsUI.query != "" {
		t.Fatalf("expected query cleared, got %q", s.reportsUI.query)
	}
	requireTexts(t, tt, "Alpha-Solo-Q4.gguf", "Beta-Sweep-Q4.gguf", "Gamma-Remote-Q8.gguf")
}

func TestReportsDrawerDetailAndCompareHeadless(t *testing.T) {
	t.Run("create_from_history_search_select_clear_and_discard_confirm", func(t *testing.T) {
		s := readyState("reports")
		models := []string{"Alpha-8B.gguf", "Beta-14B.gguf", "Cobalt-4B.gguf", "Delta-7B.gguf", "Echo-3B.gguf", "Falcon-7B.gguf"}
		runs := make([]core.RunSummary, 0, len(models))
		for i, m := range models {
			runs = append(runs, core.RunSummary{
				RunId: fmt.Sprintf("run-%02d", i), Path: fmt.Sprintf("/ws/results/run-%02d", i),
				Status: "complete", ModelName: ptr(m), Bundle: ptr("zh-core"),
			})
		}
		s.history = core.RunHistoryResponse{StandaloneRuns: runs}

		tt := renderThemed(s.view, 1240, 1400)
		defer tt.Close()
		settleFrames(tt)

		rlClickSettle(t, tt, l10n.TR("reports.action.create_from_history"))
		if !s.reportDialogOpen {
			t.Fatal("expected create-from-history drawer open")
		}

		// Search runs (>= selectSearchThreshold renders search textbox), toggle checkbox on/off.
		searchLbl := l10n.TR("reports.dialog.sources_list_aria") + " · " + l10n.TR("common.select.search_placeholder")
		click(t, tt, searchLbl)
		tt.Type("Falcon")
		settleFrames(tt)
		requireTexts(t, tt, "Falcon-7B.gguf")
		requireNoTexts(t, tt, "Alpha-8B.gguf")

		rlClickSettle(t, tt, "Falcon-7B.gguf")
		if !s.reportChoices.Has("/ws/results/run-05") || s.reportChoices.Len() != 1 {
			t.Fatalf("expected Falcon selected, len=%d", s.reportChoices.Len())
		}
		rlClickSettle(t, tt, "Falcon-7B.gguf")
		if s.reportChoices.Len() != 0 {
			t.Fatalf("expected Falcon unchecked, len=%d", s.reportChoices.Len())
		}

		// Clear search, Select All, Clear.
		click(t, tt, searchLbl)
		for range len("Falcon") {
			tt.Key(0, ui.KeyBackspace)
		}
		settleFrames(tt)
		rlClickSettle(t, tt, l10n.TR("common.select_all"))
		if s.reportChoices.Len() != 6 {
			t.Fatalf("expected 6 runs selected via Select All, got %d", s.reportChoices.Len())
		}
		rlClickSettle(t, tt, l10n.TR("common.clear_selection"))
		if s.reportChoices.Len() != 0 {
			t.Fatalf("expected 0 runs after Clear, got %d", s.reportChoices.Len())
		}

		// Dirty close triggers reportDiscardConfirm; Cancel keeps open, Discard closes & clears.
		rlClickSettle(t, tt, "Alpha-8B.gguf")
		rlClickSettle(t, tt, l10n.TR("common.close"))
		if !s.reportDiscardConfirm || !s.reportDialogOpen {
			t.Fatalf("expected discard confirm dialog: confirm=%v open=%v", s.reportDiscardConfirm, s.reportDialogOpen)
		}
		requireTexts(t, tt, l10n.TR("reports.dialog.discard_title"))

		rlClickSettle(t, tt, l10n.TR("reports.dialog.discard_cancel"))
		if s.reportDiscardConfirm || !s.reportDialogOpen || s.reportChoices.Len() != 1 {
			t.Fatalf("cancel discard should preserve drawer & choice: confirm=%v open=%v len=%d", s.reportDiscardConfirm, s.reportDialogOpen, s.reportChoices.Len())
		}
		rlClickSettle(t, tt, l10n.TR("common.close"))
		rlClickSettle(t, tt, l10n.TR("reports.dialog.discard_confirm"))
		if s.reportDiscardConfirm || s.reportDialogOpen || s.reportChoices.Len() != 0 {
			t.Fatalf("confirm discard should close & clear: confirm=%v open=%v len=%d", s.reportDiscardConfirm, s.reportDialogOpen, s.reportChoices.Len())
		}
	})

	t.Run("report_detail_requests_filter_and_case_drawer", func(t *testing.T) {
		svc, root := newTestService(t, core.UserSettings{})
		idx, err := inferyard.ParseStudioReport(reportFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		lat := 320.0
		idx.Runs[0].Requests = []core.ReportRequest{
			{CaseID: "case-pass-01", CategoryLabel: "math", State: "completed", Quality: ptr("pass"), LatencyMS: &lat, Prompt: ptr("Compute 2+2"), Response: ptr("4")},
			{CaseID: "case-fail-02", CategoryLabel: "qa", State: "completed", Quality: ptr("fail"), LatencyMS: &lat, Prompt: ptr("Capital of Atlantis?"), Response: ptr("Unknown Island")},
			{CaseID: "case-unscorable-03", CategoryLabel: "math", State: "completed", Quality: ptr("unscorable"), LatencyMS: &lat, Prompt: ptr("Explain paradox"), Response: ptr("Incomplete")},
			{CaseID: "case-pass-04", CategoryLabel: "qa", State: "completed", Quality: ptr("pass"), LatencyMS: &lat, Prompt: ptr("Boiling point?"), Response: ptr("100C")},
			{CaseID: "case-fail-05", CategoryLabel: "math", State: "completed", Quality: ptr("fail"), LatencyMS: &lat, Prompt: ptr("Integrate x"), Response: ptr("wrong")},
		}
		idx.Runs[0].Dashboard.Latency.SampleCount, idx.Runs[0].Dashboard.Latency.Excluded = ptr(int64(5)), ptr(int64(0))
		writeReportIndexFixture(t, root, "req-filter-report", &idx)

		s := readyState("reports")
		s.service = svc
		s.openReport("req-filter-report")

		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()
		settleFrames(tt)

		for _, tc := range []struct{ btn, want, show, hide string }{
			{l10n.TR("reports.quality.pass"), "pass", "case-pass-01", "case-fail-02"},
			{l10n.TR("reports.quality.fail"), "fail", "case-fail-02", "case-pass-01"},
			{l10n.TR("reports.quality.unscorable"), "unscorable", "case-unscorable-03", "case-pass-01"},
			{l10n.TR("dashboard.history.filter.all"), "", "case-pass-01", ""},
		} {
			rlClickSettle(t, tt, tc.btn)
			if s.openedReport.requestsFilter != tc.want {
				t.Fatalf("expected requestsFilter=%q, got %q", tc.want, s.openedReport.requestsFilter)
			}
			requireTexts(t, tt, tc.show)
			if tc.hide != "" {
				requireNoTexts(t, tt, tc.hide)
			}
		}

		// Search requests, then click row to open reportCaseDrawer for that case.
		click(t, tt, l10n.TR("reports.tables.requests.search_placeholder"))
		tt.Type("case-fail-02")
		settleFrames(tt)
		if s.openedReport.requestsQuery != "case-fail-02" {
			t.Fatalf("expected requestsQuery=case-fail-02, got %q", s.openedReport.requestsQuery)
		}
		requireNoTexts(t, tt, "case-pass-01")

		rlClickSettle(t, tt, "case-fail-02")
		if !s.openedReport.detailCaseOpen || s.openedReport.detailCaseIndex != 1 {
			t.Fatalf("expected reportCaseDrawer open at index 1: open=%v idx=%d", s.openedReport.detailCaseOpen, s.openedReport.detailCaseIndex)
		}
		requireRole(t, tt, ui.RoleDialog, l10n.TR("detail.case_drawer.title"))
		requireTexts(t, tt, "Capital of Atlantis?", "Unknown Island")

		tt.Key(0, ui.KeyEscape)
		settleFrames(tt)
		if s.openedReport.detailCaseOpen {
			t.Fatal("expected Escape to close reportCaseDrawer")
		}
	})

	t.Run("report_compare_picker_dropdowns_same_report_guard_and_compare", func(t *testing.T) {
		s := readyState("reports")
		s.ctx = t.Context()
		updates := make(chan func(), 16)
		s.updateWindow = func(fn func()) { updates <- fn }
		s.nodes.reportsLoaded = true
		s.nodes.unifiedReports = []core.UnifiedReportSummary{
			rlUnifiedReport("rep-a", "rep-a", core.LocalNodeID, core.LocalNodeID, "Model-A-Q4.gguf", false, true, false, false),
			rlUnifiedReport("rep-b", "rep-b", core.LocalNodeID, core.LocalNodeID, "Model-B-Q4.gguf", false, true, false, false),
			rlUnifiedReport("rep-c", "rep-c", core.LocalNodeID, core.LocalNodeID, "Model-C-Q8.gguf", false, true, false, false),
		}
		var gotLeft, gotRight string
		s.nodes.compareReportsFn = func(left, right string) (*core.ReportComparison, *core.ApiError) {
			gotLeft, gotRight = left, right
			qual := core.ReportCompareMetrics{Passed: ptr(int64(11)), Valid: ptr(int64(12)), Rate: ptr(11.0 / 12.0)}
			return &core.ReportComparison{
				LeftRef: left, RightRef: right, LeftQuality: qual, RightQuality: qual,
				Runs: []core.ReportCompareRun{{
					LeftRunID: "r-left", RightRunID: "r-right", Model: "Model-C-Q8.gguf", LeftModel: "Model-C-Q8.gguf", RightModel: "Model-A-Q4.gguf",
					Left:  &core.ReportCompareMetrics{OutputTokensPerSecond: ptr(48.5), LatencyP50Ms: ptr(210.0)},
					Right: &core.ReportCompareMetrics{OutputTokensPerSecond: ptr(31.2), LatencyP50Ms: ptr(340.0)},
				}},
			}, nil
		}

		tt := renderThemed(s.view, 1240, 1400)
		defer tt.Close()
		settleFrames(tt)

		rlClickSettle(t, tt, l10n.TR("nodes.compare.action"))
		if !s.nodes.comparePickerOpen || s.nodes.compareLeftRef != "rep-a" || s.nodes.compareRightRef != "rep-b" {
			t.Fatalf("unexpected compare picker state: open=%v left=%q right=%q", s.nodes.comparePickerOpen, s.nodes.compareLeftRef, s.nodes.compareRightRef)
		}
		labelA, labelB, labelC := s.comparisonReportNameFor("rep-a"), s.comparisonReportNameFor("rep-b"), s.comparisonReportNameFor("rep-c")

		// Left dropdown disables current Right report (rep-b); select rep-c.
		rlOpenSelect(t, tt, l10n.TR("nodes.compare.left"))
		if !requireRole(t, tt, ui.RoleListItem, labelB).Disabled {
			t.Fatalf("expected right report %q disabled in left dropdown", labelB)
		}
		rlPickOption(t, tt, labelC)

		// Right dropdown disables current Left report (rep-c); select rep-a.
		rlOpenSelect(t, tt, l10n.TR("nodes.compare.right"))
		if !requireRole(t, tt, ui.RoleListItem, labelC).Disabled {
			t.Fatalf("expected left report %q disabled in right dropdown", labelC)
		}
		rlPickOption(t, tt, labelA)

		// Same-report guard disables Compare CTA if both sides match.
		s.nodes.compareRightRef = "rep-c"
		settleFrames(tt)
		if !requireRole(t, tt, ui.RoleButton, l10n.TR("nodes.compare.run")).Disabled {
			t.Fatal("expected Compare button disabled when left == right")
		}
		s.nodes.compareRightRef = "rep-a"
		settleFrames(tt)

		click(t, tt, l10n.TR("nodes.compare.run"))
		drainNodeUpdates(t, updates, "report comparison load", func() bool { return !s.nodes.compareLoading && !s.busy })
		settleFrames(tt)
		if s.nodes.comparePickerOpen || !s.nodes.compareOpen || gotLeft != "rep-c" || gotRight != "rep-a" {
			t.Fatalf("unexpected compare view: picker=%v open=%v left=%q right=%q", s.nodes.comparePickerOpen, s.nodes.compareOpen, gotLeft, gotRight)
		}
		requireTexts(t, tt, "48.5 tok/s", "31.2 tok/s", "Model-C-Q8.gguf", "Model-A-Q4.gguf")
	})
}

func TestReportsShareCardControlsAndTwoStepEscHeadless(t *testing.T) {
	s := readyState("reports")
	spec := buildBatchReportShareCard(l10n.CurrentLocale(), sampleBatchRuns(), 0, "Apple M4 Max 64GB")
	if strings.TrimSpace(spec.Hardware) == "" {
		spec.Hardware = "Apple M4 Max 64GB"
	}
	s.openShareCard(spec)
	st := s.shareCard
	if st == nil || !st.canExport() {
		t.Fatalf("expected share card ready: %+v", st)
	}

	tt := renderThemed(s.shareCardDialog, 1080, 760)
	defer tt.Close()
	settleFrames(tt)

	// Switch Theme: Light -> Dark -> Follow.
	for _, tc := range []struct{ label, mode string }{
		{l10n.TR("common.theme.light"), core.ThemeLight},
		{l10n.TR("common.theme.dark"), core.ThemeDark},
		{l10n.TR("share_card.theme.follow"), core.ThemeSystem},
	} {
		rlClickSettle(t, tt, tc.label)
		if st.opts.ThemeMode != tc.mode || !st.canExport() {
			t.Fatalf("expected ThemeMode=%q ready, got mode=%q export=%v", tc.mode, st.opts.ThemeMode, st.canExport())
		}
	}
	// Toggle Hide Hardware, Leaderboard Rank By, Zoom + two-step Esc.
	rlClickSettle(t, tt, l10n.TR("share_card.field.hide_hardware"))
	if !st.opts.HideHardware || !st.canExport() {
		t.Fatalf("expected HideHardware=true ready, got hide=%v export=%v", st.opts.HideHardware, st.canExport())
	}
	rlClickSettle(t, tt, l10n.TR("share_card.field.hide_hardware"))
	if st.opts.HideHardware {
		t.Fatal("expected HideHardware=false after second toggle")
	}
	rlClickSettle(t, tt, l10n.TR("share_card.template.leaderboard"))
	rankMetrics := shareCardRankMetrics(st.spec.Entries)
	rlClickSettle(t, tt, l10n.TR("common.metric.score"))
	if !st.opts.RankByScore {
		t.Fatal("expected RankByScore=true")
	}
	rlClickSettle(t, tt, l10n.TR(shareCardMetricKey(rankMetrics[0])))
	if st.opts.RankByScore {
		t.Fatal("expected RankByScore=false")
	}
	rlClickSettle(t, tt, l10n.TR("share_card.dialog.zoom"))
	if !st.zoomed || !st.open {
		t.Fatalf("expected zoomed=true open=true, got zoomed=%v open=%v", st.zoomed, st.open)
	}
	requireTexts(t, tt, l10n.TR("share_card.dialog.edit"))
	tt.Key(0, ui.KeyEscape)
	settleFrames(tt)
	if st.zoomed || !st.open {
		t.Fatalf("first Esc must exit zoom only: zoomed=%v open=%v", st.zoomed, st.open)
	}
	tt.Key(0, ui.KeyEscape)
	settleFrames(tt)
	if st.open {
		t.Fatal("second Esc must close share card dialog")
	}
}

func TestLeaderboardFiltersHeadless(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	s := readyState("leaderboard")
	lb := &s.community.leaderboard
	lb.filters, lb.filtersInited, lb.officialLoaded = defaultLeaderboardFilters(), true, true
	lb.officialRows = []leaderboardRow{
		{Key: "r1", ArtifactID: "qwen3-8b-q4", ModelTitle: "Qwen3 8B", Quantization: "Q4_K_M", HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal", Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.92), SpeedTPS: ptr(58.4), Date: "2026-12-10"},
		{Key: "r2", ArtifactID: "qwen3-14b-8bit", ModelTitle: "Qwen3 14B", Quantization: "8bit", HardwareKey: "nvidia-rtx-4090-24gb", HardwareLabel: "NVIDIA RTX 4090 24GB", Engine: "mlx-lm", Backend: "cuda", Suite: "zh-core", ReasoningMode: leaderboardReasonOff, PassRate: ptr(0.86), SpeedTPS: ptr(84.2), Date: "2026-12-11"},
		{Key: "r3", ArtifactID: "deepseek-r1-q4", ModelTitle: "DeepSeek R1", Quantization: "Q4_K_M", HardwareKey: "nvidia-rtx-4090-24gb", HardwareLabel: "NVIDIA RTX 4090 24GB", Engine: "llama.cpp", Backend: "cuda", Suite: "en-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.95), SpeedTPS: ptr(71.0), Date: "2026-12-12"},
	}

	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	settleFrames(tt)
	requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B", "DeepSeek R1")

	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.suite"), "zh-core")
	if lb.filters.Suite != "zh-core" {
		t.Fatalf("expected Suite=zh-core, got %q", lb.filters.Suite)
	}
	requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B")
	requireNoTexts(t, tt, "DeepSeek R1")

	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.sort"), l10n.TR("community.leaderboard.sort.speed"))
	if lb.filters.SortKey != leaderboardSortSpeed || lb.filters.SortAsc {
		t.Fatalf("expected sort speed desc, got key=%q asc=%v", lb.filters.SortKey, lb.filters.SortAsc)
	}
	rlClickSettle(t, tt, l10n.TR("community.leaderboard.sort.desc"))
	if !lb.filters.SortAsc {
		t.Fatal("expected sort direction toggled to asc")
	}
	rlClickSettle(t, tt, l10n.TR("community.leaderboard.sort.asc"))
	if lb.filters.SortAsc {
		t.Fatal("expected sort direction toggled back to desc")
	}

	// Secondary Filters popover: Hardware / Engine / Quantization / Reasoning / GroupBy + badge + Reset.
	rlClickSettle(t, tt, l10n.TR("common.filters"))
	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.hardware"), "Apple M4 Max 64GB")
	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.engine"), "llama.cpp")
	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.quant"), "Q4_K_M")
	rlClickSettle(t, tt, l10n.TR("community.leaderboard.reasoning.on"))
	rlSelectOption(t, tt, l10n.TR("community.leaderboard.filter.group"), l10n.TR("community.leaderboard.group.hardware"))

	if got := leaderboardSecondaryFilterCount(lb.filters); got != 5 ||
		lb.filters.Hardware != "apple-m4-max-64gb" || lb.filters.Engine != "llama.cpp" ||
		lb.filters.Quant != "Q4_K_M" || lb.filters.Reasoning != leaderboardReasonOn || lb.filters.GroupBy != leaderboardGroupHardware {
		t.Fatalf("unexpected secondary filter state (count=%d): %+v", got, lb.filters)
	}
	requireTexts(t, tt, "5", "Qwen3 8B")
	requireNoTexts(t, tt, "Qwen3 14B")

	rlClickSettle(t, tt, l10n.TR("community.leaderboard.filter.reset"))
	if lb.filters != defaultLeaderboardFilters() || leaderboardSecondaryFilterCount(lb.filters) != 0 {
		t.Fatalf("expected filters reset to default, got %+v", lb.filters)
	}
	requireTexts(t, tt, "Qwen3 8B", "Qwen3 14B", "DeepSeek R1")
}
