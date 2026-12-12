package pages

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func TestLayoutStabilityBatch5ReportsTableAndPickers(t *testing.T) {
	// L1: filtering reports or toggling remote SourceOnline must not shift report table columns.
	s := readyState("reports")
	s.nodes.snapshots = twoNodeSnapshots("Local", "node-gpu", "Linux GPU", true)
	s.nodes.reportsLoaded = true
	localRep := core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: "rep-local-1", Path: "/ws/reports/rep-local-1",
			RunIds: []string{"run-phi"},
			RunSummaries: []core.ReportListRun{{
				RunID: "run-phi", Model: "Phi-3-Mini", Engine: "llama-server", Backend: "metal",
				Quality:   core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(10)), Denominator: ptr(int64(12))}, Complete: true},
				OutputTPS: ptr(48.5), PeakRSSBytes: ptr(3.2 * float64(1<<30)),
			}},
		},
		ReportRef: "rep-local-1", NodeID: core.LocalNodeID, NodeName: "Local",
	}
	remoteRep := core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: "rep-remote-2", Path: "/cache/rep-remote-2",
			RunIds: []string{"r1", "r2"},
			RunSummaries: []core.ReportListRun{
				{RunID: "r1", Model: "Qwen3-32B", Engine: "llama-server", Backend: "cuda", OutputTPS: ptr(82.0)},
				{RunID: "r2", Model: "Qwen3-32B", Engine: "vllm", Backend: "cuda", OutputTPS: ptr(91.0)},
			},
		},
		ReportRef: "remote://node-gpu/rep-remote-2", NodeID: "node-gpu", NodeName: "Linux GPU",
		IsRemote: true, SourceOnline: true, RemoteReportID: "rep-remote-2", VerifiedFromRaw: true,
	}
	s.nodes.unifiedReports = []core.UnifiedReportSummary{localRep, remoteRep}

	tt := testUI(func(c *ui.Context) { s.reportsTableView(c) }, 1280, 720)
	tt.Frame()
	colHeaders := []string{
		l10n.TR("common.engine"), l10n.TR("reports.metrics.answer_pass"),
		l10n.TR("reports.list.col.throughput"), l10n.TR("common.memory"), l10n.TR("reports.list.col.actions"),
	}
	captureCols := func() []ui.Rect {
		out := make([]ui.Rect, len(colHeaders))
		for i, title := range colHeaders {
			out[i] = requireFind(t, tt, title)
		}
		return out
	}
	baseCols := captureCols()

	s.reportsUI.query = "Phi-3"
	tt.Frame()
	for i, got := range captureCols() {
		if !almostEq(baseCols[i].X, got.X, 1.0) || !almostEq(baseCols[i].W, got.W, 1.0) {
			t.Fatalf("L1 search filter shifted column %q: %+v -> %+v", colHeaders[i], baseCols[i], got)
		}
	}

	s.reportsUI.query = ""
	s.nodes.unifiedReports[1].SourceOnline = false
	tt.Frame()
	for i, got := range captureCols() {
		if !almostEq(baseCols[i].X, got.X, 1.0) || !almostEq(baseCols[i].W, got.W, 1.0) {
			t.Fatalf("L1 remote offline toggle shifted column %q: %+v -> %+v", colHeaders[i], baseCols[i], got)
		}
	}

	// L2: runPickerTrigger fixed width keeps Prev/Next arrows anchored across short/long runs.
	runShort := makeBatchReportRun("r-short", "Phi", "llama.cpp", 8192, ptr(int64(90)), ptr(120.5))
	runLong := makeBatchReportRun("r-long", "Qwen3-32B-Instruct-FP8-Ultra-Long-Variant-Name-v2", "llama.cpp", 65536, ptr(int64(115)), ptr(42.1))
	rep := &reportViewState{reference: "rep-batch", index: &core.ReportIndex{Runs: []core.ReportRun{runShort, runLong}}}
	facets := analyzeReportBatch(rep.index.Runs)
	ttRun := testUI(func(c *ui.Context) { rep.runPicker(c, facets) }, 960, 180)
	ttRun.Frame()
	trig0 := requireRole(t, ttRun, ui.RolePopUpButton, l10n.TR("reports.detail.select_run")).Bounds
	prev0 := requireRole(t, ttRun, ui.RoleButton, l10n.TR("reports.detail.prev_run")).Bounds
	next0 := requireRole(t, ttRun, ui.RoleButton, l10n.TR("reports.detail.next_run")).Bounds
	rep.run = 1
	ttRun.Frame()
	trig1 := requireRole(t, ttRun, ui.RolePopUpButton, l10n.TR("reports.detail.select_run")).Bounds
	prev1 := requireRole(t, ttRun, ui.RoleButton, l10n.TR("reports.detail.prev_run")).Bounds
	next1 := requireRole(t, ttRun, ui.RoleButton, l10n.TR("reports.detail.next_run")).Bounds
	if !almostEq(trig0.W, trig1.W, 0.5) || !almostEq(prev0.X, prev1.X, 0.5) || !almostEq(next0.X, next1.X, 0.5) {
		t.Fatalf("L2 runPicker shifted: trig %.1f->%.1f prevX %.1f->%.1f nextX %.1f->%.1f", trig0.W, trig1.W, prev0.X, prev1.X, next0.X, next1.X)
	}

	// L2: reportSVGCasePicker fixed width stays constant across short/long case IDs.
	outputs := []core.ReportSVGOutput{{CaseID: "c1", Status: "ok"}, {CaseID: "very-long-svg-pelican-riding-a-bicycle-case-099", Status: "ok"}}
	ttSVG := testUI(func(c *ui.Context) { reportSVGCasePicker(c, rep, outputs) }, 720, 120)
	ttSVG.Frame()
	svg0 := requireRole(t, ttSVG, ui.RolePopUpButton, l10n.TR("reports.svg.select_case")).Bounds
	rep.svgIndex = 1
	ttSVG.Frame()
	svg1 := requireRole(t, ttSVG, ui.RolePopUpButton, l10n.TR("reports.svg.select_case")).Bounds
	if !almostEq(svg0.W, svg1.W, 0.5) {
		t.Fatalf("L2 reportSVGCasePicker trigger shifted width: %.1f -> %.1f", svg0.W, svg1.W)
	}
}

func TestLayoutStabilityBatch5DashboardBenchmarksAndDetail(t *testing.T) {
	// L19: activeRunElapsedStrip stays single-line across empty/short/long case IDs.
	s := readyState("benchmarks")
	started := time.Now().Add(-42 * time.Second).UTC().Format(time.RFC3339)
	task := &core.RunTask{TaskId: "task-live-1", State: "running", StartedAt: &started}
	var stripBelow ui.Rect
	ttStrip := testUI(func(c *ui.Context) {
		ui.Column(c).FillWidth().Gap(8).Children(func() {
			value, label := s.activeRunProgressMetrics(c, task)
			s.activeRunElapsedStrip(c, task, label, value, true)
			stripBelow = ui.Box(c).FillWidth().Height(16).LayoutBounds()
		})
	}, 640, 200)
	ttStrip.Frame()
	y0 := stripBelow.Y
	s.runProgress = &core.RunProgress{Done: 1, Total: ptr(int64(20)), CurrentCaseId: ptr("c1")}
	ttStrip.Frame()
	y1 := stripBelow.Y
	s.runProgress.CurrentCaseId = ptr("very-long-reasoning-quadratic-optimization-solver-case-id-099")
	ttStrip.Frame()
	y2 := stripBelow.Y
	if !almostEq(y0, y1, 1.0) || !almostEq(y0, y2, 1.0) {
		t.Fatalf("L19 activeRunElapsedStrip bounced height: y0=%.1f y1=%.1f y2=%.1f", y0, y1, y2)
	}

	// L19: sweep list row Continue placeholder keeps badges left of it anchored.
	rec := sweepResultFixture()
	rec.State = core.SweepStateInterrupted
	ttRow := testUI(func(c *ui.Context) { s.renderSweepListRowWithTask(c, rec, nil) }, 960, 220)
	ttRow.Frame()
	tabBadge0 := requireFind(t, ttRow, l10n.TR("sweep.tab"))
	rec.State = core.SweepStateCompleted
	ttRow.Frame()
	tabBadge1 := requireFind(t, ttRow, l10n.TR("sweep.tab"))
	if !almostEq(tabBadge0.X, tabBadge1.X, 1.0) {
		t.Fatalf("L19 sweep list row badge shifted when Continue disappeared: %.1f -> %.1f", tabBadge0.X, tabBadge1.X)
	}

	// L20: detailOutcomeBadges width stays stable when 2-digit total arrives.
	var total *int64
	var tailBox ui.Rect
	ttOut := testUI(func(c *ui.Context) {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			detailOutcomeBadges(c, 3, 1, total)
			tailBox = ui.Box(c).Size(20, 20).LayoutBounds()
		})
	}, 520, 100)
	ttOut.Frame()
	outX0 := tailBox.X
	total = ptr(int64(20))
	ttOut.Frame()
	if !almostEq(outX0, tailBox.X, 0.5) {
		t.Fatalf("L20 detailOutcomeBadges shifted when 2-digit total arrived: %.1f -> %.1f", outX0, tailBox.X)
	}

	// L20: caseDetailDrawer split ExpectedAnswer divider matches Frame 1 and Frame 2.
	open := true
	longBody := strings.Repeat("Detailed prompt and answer content line for testing split pane sizing.\n", 18)
	item := caseDetailItem{
		Key: "c-split", CaseID: "case-01", Category: "math", StateLabel: "Done",
		QualityText: "Fail", QualityKind: stateDanger, HasQualityBadge: true, DurationText: "1.4s",
		Prompt: longBody, Response: longBody, ExpectedAnswer: longBody, ShowExpected: true,
	}
	ttDrawer := testUI(func(c *ui.Context) { s.caseDetailDrawer(c, "drawer-f1-f2", &open, item) }, 1120, 800)
	ttDrawer.Frame()
	expF1 := requireFind(t, ttDrawer, l10n.TR("detail.case_drawer.expected_title"))
	ttDrawer.Frame()
	expF2 := requireFind(t, ttDrawer, l10n.TR("detail.case_drawer.expected_title"))
	if !almostEq(expF1.Y, expF2.Y, 4.0) {
		t.Fatalf("L20 caseDetailDrawer ExpectedAnswer jumped between Frame 1 and Frame 2: %.1f -> %.1f", expF1.Y, expF2.Y)
	}

	// L20: speedElapsedRow % right edge stays aligned across 0% -> 100%, and speedTaskView stage pill width stays stable.
	st := &speedTask{id: "spd-1", model: "Qwen3-8B", engine: "llama-server", context: 65536, stage: speedMeasuring, completed: 0}
	pct := 0
	ttSpeed := testUI(func(c *ui.Context) { speedElapsedRow(c, st, "12s", pct, true) }, 640, 100)
	ttSpeed.Frame()
	p0 := requireFind(t, ttSpeed, "0%")
	pct, st.completed = 100, 5
	ttSpeed.Frame()
	p100 := requireFind(t, ttSpeed, "100%")
	if !almostEq(p0.X+p0.W, p100.X+p100.W, 1.0) {
		t.Fatalf("L20 speedElapsedRow pct right edge shifted: %.1f -> %.1f", p0.X+p0.W, p100.X+p100.W)
	}
	s.ensureSpeedWorkspace().current = st
	st.stage = speedPreparing
	ttTask := testUI(func(c *ui.Context) { s.speedTaskView(c) }, 960, 480)
	ttTask.Frame()
	stg0 := requireFind(t, ttTask, l10n.TR(speedStageKeys[speedPreparing]))
	st.stage = speedCancelling
	ttTask.Frame()
	stg1 := requireFind(t, ttTask, l10n.TR(speedStageKeys[speedCancelling]))
	if !almostEq(stg0.W, stg1.W, 0.5) {
		t.Fatalf("L20 speedTaskView stage pill shifted width: %.1f -> %.1f", stg0.W, stg1.W)
	}
}

func TestLayoutStabilityBatch5SweepLauncherAndResult(t *testing.T) {
	// L21: renderSweepComboPickerCard keeps fixed height while filtering and stable picked/total badge width.
	items := make([]string, 8)
	for i := range items {
		items[i] = fmt.Sprintf("model-%02d", i+1)
	}
	sel := map[string]bool{}
	var belowPicker ui.Rect
	ttPick := testUI(func(c *ui.Context) {
		picked := 0
		for _, v := range items {
			if sel[v] {
				picked++
			}
		}
		ui.Column(c).Width(420).Gap(8).Children(func() {
			renderSweepComboPickerCard(c, sweepComboPickerSpec[string]{
				cardKey: "combo-test-card", searchKey: "combo-test-search", barKey: "combo-test-bar",
				title: "Models", icon: remixicon.Box, items: items, picked: picked, sel: sel,
				nameFn:  func(v string) string { return v },
				matchFn: func(v, q string) bool { return selectQueryMatches(q, v) },
				renderRow: func(v string, checked *bool) {
					sweepAssetCheckRow(c, sweepAssetCheckSpec{key: "row-" + v, a11yLabel: v, title: v, checked: checked})
				},
			})
			belowPicker = ui.Box(c).FillWidth().Height(16).LayoutBounds()
		})
	}, 480, 420)
	ttPick.Frame()
	yAll := belowPicker.Y
	badge0 := requireFind(t, ttPick, "0 / 8")
	searchField := requireRole(t, ttPick, ui.RoleTextField, "Models · "+l10n.TR("common.select.search_placeholder"))
	ttPick.ClickAt(searchField.Bounds.X+8, searchField.Bounds.Y+8)
	ttPick.Type("model-01")
	ttPick.Frame()
	yOne := belowPicker.Y
	ttPick.Type("zzz-no-match")
	ttPick.Frame()
	yNone := belowPicker.Y
	for _, it := range items {
		sel[it] = true
	}
	ttPick.Frame()
	badge8 := requireFind(t, ttPick, "8 / 8")
	if !almostEq(yAll, yOne, 0.5) || !almostEq(yAll, yNone, 0.5) {
		t.Fatalf("L21 sweep combo picker jumped height on filter: all=%.1f one=%.1f none=%.1f", yAll, yOne, yNone)
	}
	if !almostEq(badge0.X, badge8.X, 1.0) || !almostEq(badge0.W, badge8.W, 1.0) {
		t.Fatalf("L21 sweep combo count badge shifted: 0/8=%+v 8/8=%+v", badge0, badge8)
	}

	// L21: renderSweepRowPassCell reserves identical height for pending vs completed with bar.
	item := core.SweepItem{Index: 0, Status: core.SweepItemPending}
	var passBelow ui.Rect
	ttPass := testUI(func(c *ui.Context) {
		ui.Column(c).Width(200).Gap(4).Children(func() {
			renderSweepRowPassCell(c, item, 140)
			passBelow = ui.Box(c).FillWidth().Height(10).LayoutBounds()
		})
	}, 240, 120)
	ttPass.Frame()
	passY0 := passBelow.Y
	item.Status = core.SweepItemDone
	item.Metrics = &core.ReportCompareMetrics{Passed: ptr(int64(19)), Valid: ptr(int64(20)), QualityComplete: ptr(true)}
	ttPass.Frame()
	if !almostEq(passY0, passBelow.Y, 0.5) {
		t.Fatalf("L21 sweep pass cell changed height on completion: %.1f -> %.1f", passY0, passBelow.Y)
	}

	// L21: nearest banner selection keeps model weight constant so metaEl never shifts.
	s := readyState("benchmarks")
	rec := sweepResultFixture()
	rec.Items[0].Values = nil
	rec.Items[0].Metrics = &core.ReportCompareMetrics{Passed: ptr(int64(10)), Valid: ptr(int64(20)), QualityComplete: ptr(true), OutputTokensPerSecond: ptr(12.0)}
	rc := &core.SweepRecommendation{Reason: "no_qualified", Nearest: []int{0}}
	ttNear := testUI(func(c *ui.Context) { s.renderSweepNoQualifiedBanner(c, rec, rc) }, 840, 260)
	ttNear.Frame()
	meta0 := requireFind(t, ttNear, "· "+rec.Items[0].Request.Engine)
	s.sweepResultUI().table.selectedKey = 0
	ttNear.Frame()
	meta1 := requireFind(t, ttNear, "· "+rec.Items[0].Request.Engine)
	if !almostEq(meta0.X, meta1.X, 0.5) {
		t.Fatalf("L21 nearest banner shifted metaEl on select: %.1f -> %.1f", meta0.X, meta1.X)
	}

	// L21: compact sweepRowIndexCell reserves star slot + bold width so winning doesn't shift sibling.
	var idxSib ui.Rect
	ttIdx := testUI(func(c *ui.Context) {
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			sweepRowIndexCell(c, rec, rec.Items[0], 0, false)
			idxSib = ui.Box(c).Size(30, 16).LayoutBounds()
		})
	}, 320, 80)
	ttIdx.Frame()
	sibX0 := idxSib.X
	rec.ReasoningMode = core.ReasoningModeOn
	rec.Recommendation = &core.SweepRecommendation{Index: ptr(0)}
	ttIdx.Frame()
	if !almostEq(sibX0, idxSib.X, 0.5) {
		t.Fatalf("L21 compact sweepRowIndexCell shifted sibling on win: %.1f -> %.1f", sibX0, idxSib.X)
	}
}
