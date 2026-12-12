package pages

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestReportsPageBatchActionsFilteringAndDetailNavigation(t *testing.T) {
	s := sweepLauncherState()
	rec := sweepResultFixture()
	rec.Items[0].RunID, rec.Items[0].RunPath, rec.Items[0].ReportPath = "run-sweep-0", "/ws/results/run-sweep-0", "/ws/reports/rep-sweep-0"
	tps, decode, peak := 48.5, 56.2, float64(5<<30)
	passed, valid := ptr(int64(110)), ptr(int64(120))
	rec.Items[0].Metrics = &core.ReportCompareMetrics{
		Passed: passed, Valid: valid, QualityComplete: ptr(true),
		DecodeTokensPerSecond: &decode, OutputTokensPerSecond: &tps, PeakMemoryBytes: &peak,
	}
	rec.ReasoningMode = core.ReasoningModeOn
	rec.Recommendation = rec.EffectiveRecommendation()

	remoteRec := rec
	remoteRec.ID, remoteRec.NodeID, remoteRec.Items = "remotesweep001", "node-win", []core.SweepItem{rec.Items[0]}
	remoteRec.Items[0].RunID, remoteRec.Items[0].RunPath, remoteRec.Items[0].ReportPath = "win-run-0", `D:\inferyard\results\win-run-0`, "remote://node-win/rep-win-0"
	s.sweeps = []core.SweepRecord{rec, remoteRec}
	s.nodes.snapshots = twoNodeSnapshots("local", "node-win", "Win-RTX4090", true)
	s.nodes.activeID, s.nodes.reportsLoaded, s.selected = core.LocalNodeID, true, "reports"

	localRunPath := rec.Items[0].RunPath
	localSweepReport := core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: "rep-sweep-0", Path: rec.Items[0].ReportPath, RunIds: []string{"run-sweep-0"}, RunPaths: []*string{&localRunPath},
			RunSummaries: []core.ReportListRun{{
				RunID: "run-sweep-0", Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama-server", BundleLabel: core.SweepBundle, Backend: "metal",
				Quality:   core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: passed, Denominator: valid}, Complete: true},
				DecodeTPS: &decode, OutputTPS: &tps, PeakRSSBytes: &peak,
			}},
		},
		ReportRef: "rep-sweep-0", NodeID: core.LocalNodeID, NodeName: core.LocalNodeID,
	}
	remoteSweepReport := core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: "rep-win-0", Path: "/cache/remote_reports/node-win/rep-win-0", RunIds: []string{"win-run-0"},
			RunSummaries: []core.ReportListRun{{
				RunID: "win-run-0", Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama-server", BundleLabel: core.SweepBundle, Backend: "cuda",
				Quality: core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: passed, Denominator: valid}, Complete: true},
			}},
		},
		ReportRef: "remote://node-win/rep-win-0", NodeID: "node-win", NodeName: "Win-RTX4090",
		IsRemote: true, RemoteReportID: "rep-win-0", SourceOnline: true, RemoteRunPaths: []string{`D:\inferyard\results\win-run-0`},
	}
	standaloneReport := core.UnifiedReportSummary{
		ReportSummary: core.ReportSummary{
			ReportId: "rep-plain-1", Path: "/ws/reports/rep-plain-1", RunIds: []string{"run-plain-1"},
			RunSummaries: []core.ReportListRun{{
				RunID: "run-plain-1", Model: "Plain-Model.gguf", BundleLabel: "zh-core", Backend: "metal", OutputTPS: ptr(12.25),
				Quality: core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(8)), Denominator: ptr(int64(10))}, Complete: true},
			}},
		},
		ReportRef: "rep-plain-1", NodeID: core.LocalNodeID, NodeName: core.LocalNodeID,
	}
	s.nodes.unifiedReports = []core.UnifiedReportSummary{localSweepReport, remoteSweepReport, standaloneReport}
	s.reports = []core.ReportSummary{localSweepReport.ReportSummary, standaloneReport.ReportSummary}

	remoteNilPaths := remoteSweepReport
	remoteNilPaths.ReportRef, remoteNilPaths.RunIds, remoteNilPaths.RunSummaries, remoteNilPaths.RunPaths = "remote://node-win/rep-imported-copy", []string{"unmatched-run"}, nil, make([]*string, 1)
	for _, tc := range []struct {
		name string
		rep  core.UnifiedReportSummary
		want string
	}{
		{"local", localSweepReport, rec.ID},
		{"remote", remoteSweepReport, remoteRec.ID},
		{"remoteNilPaths", remoteNilPaths, remoteRec.ID},
		{"standalone", standaloneReport, ""},
	} {
		if got := s.findSweepIDForUnifiedReport(tc.rep); got != tc.want {
			t.Fatalf("%s matched %q, want %q", tc.name, got, tc.want)
		}
	}

	var backLabel string
	var backFn func()
	tt := testUI(func(c *ui.Context) {
		if hdr := s.activePageHeader(c); hdr.actions != nil {
			hdr.actions()
		}
		backLabel, backFn = s.activeBackAction(c)
		if s.selected == "benchmarks" {
			s.benchmarksView(c)
		} else {
			s.reportsView(c)
		}
	}, 1280, 1400)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("speed.metric.decode")+" 56.20 tok/s", l10n.TR("common.metric.output_throughput")+" 12.25 tok/s", "5.00 GiB", "llama-server")

	click(t, tt, l10n.Tf(l10n.LanguageZhHans, "reports.list.open_batch_aria", "id", "rep-sweep-0"))
	tt.Frame()
	if s.selected != "benchmarks" || s.openedSweepID() != rec.ID || backFn == nil || backLabel != l10n.TR("reports.detail.back") {
		t.Fatalf("card batch open failed: page=%q sweep=%q back=%q", s.selected, s.openedSweepID(), backLabel)
	}
	backFn()
	tt.Frame()
	if s.selected != "reports" || s.reportsTab != reportsTabList || s.openedSweepID() != "" {
		t.Fatalf("back from batch did not restore reports list: page=%q tab=%d sweep=%q", s.selected, s.reportsTab, s.openedSweepID())
	}

	s.reportsUI.sourceFilter = "sweep"
	tt.Frame()
	requireTexts(t, tt, "Win-RTX4090")
	requireNoTexts(t, tt, "Plain-Model.gguf")
	s.reportsUI.sourceFilter = "standalone"
	tt.Frame()
	requireTexts(t, tt, "Plain-Model.gguf")
	requireNoTexts(t, tt, "Win-RTX4090")
	s.reportsUI.sourceFilter = ""

	click(t, tt, l10n.TR("reports.action.view_batches"))
	tt.Frame()
	if s.reportsTab != reportsTabSweeps {
		t.Fatalf("view_batches did not switch to sweeps tab: %d", s.reportsTab)
	}
	requireTexts(t, tt, l10n.TR("sweep.recommend.title"), l10n.TR("common.metric.decode_speed")+" 56.20 tok/s", "Win-RTX4090")
	click(t, tt, l10n.Tf(l10n.LanguageZhHans, "reports.list.open_batch_aria", "id", sweepShortID(remoteRec.ID)))
	tt.Frame()
	if s.openedSweepID() != remoteRec.ID || backFn == nil || backLabel != l10n.TR("reports.sweeps.back") {
		t.Fatalf("sweeps tab open failed: sweep=%q back=%q", s.openedSweepID(), backLabel)
	}
	backFn()
	tt.Frame()
	if s.selected != "reports" || s.reportsTab != reportsTabSweeps {
		t.Fatalf("back did not return to sweeps tab: page=%q tab=%d", s.selected, s.reportsTab)
	}

	s.reportsTab = reportsTabList
	parsed, _ := coreReportFromFixture(t)
	parsed.Runs[0].Source.RunID, parsed.Runs[0].Source.Path = "run-sweep-0", localRunPath
	parsed.Runs[0].Dashboard.Throughput.DecodeTokensPerSecond = &decode
	s.openedReport = &reportViewState{reference: "rep-sweep-0", index: &parsed}
	tt.Frame()
	requireTexts(t, tt, l10n.TR("reports.throughput.decode_tokens_per_sec"), "56.20")

	s.openedReport.requestsFilter = "fail"
	tt.Frame()
	requireTexts(t, tt, "failed-answer")
	requireNoTexts(t, tt, "timed-case")

	click(t, tt, l10n.TR("sweep.history.open_batch"))
	tt.Frame()
	if s.openedSweepID() != rec.ID || backFn == nil || backLabel != l10n.TR("reports.detail.back_to_report") {
		t.Fatalf("report detail open batch failed: sweep=%q back=%q", s.openedSweepID(), backLabel)
	}
	backFn()
	tt.Frame()
	if s.selected != "reports" || s.openedReport == nil || s.openedReport.reference != "rep-sweep-0" {
		t.Fatalf("back from sweep did not return to report detail: page=%q opened=%v", s.selected, s.openedReport)
	}
}

func TestReportsCardsAndHeaderGeometryAcrossAllFontSizes(t *testing.T) {
	setTestFontSize(t, "")
	rawIdx, _ := coreReportFromFixture(t)

	for _, spec := range studioFontSizeSpecs() {
		setActiveFontSize(spec.ID)
		for _, width := range []int{800, 1120} {
			s := sweepLauncherState()
			rec := sweepResultFixture()
			rec.Items[0].RunID, rec.Items[0].RunPath, rec.Items[0].ReportPath = "run-geom-0", "/ws/results/run-geom-0", "/ws/reports/rep-geom-0"
			s.sweeps = []core.SweepRecord{rec}

			runPath := rec.Items[0].RunPath
			longModel := "Qwen3-235B-A22B-Instruct-2507-UD-Q4_K_XL-VeryLongName.gguf"
			s.reports = []core.ReportSummary{{
				ReportId: "rep-geom-0", Path: rec.Items[0].ReportPath, RunIds: []string{"run-geom-0"}, RunPaths: []*string{&runPath},
				RunSummaries: []core.ReportListRun{{
					RunID: "run-geom-0", Model: longModel, Title: &longModel, Engine: "llama-server", BundleLabel: core.SweepBundle, Backend: "metal",
					Quality: core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(115)), Denominator: ptr(int64(120))}, Complete: true},
				}},
			}}
			s.selected = "reports"

			var headerHeight float32
			tt := renderContentWithHeader(s, width, 2400, &headerHeight)
			batchRect := requireFind(t, tt, l10n.Tf(l10n.LanguageZhHans, "reports.list.open_batch_aria", "id", "rep-geom-0"))
			openRect := requireFind(t, tt, l10n.Tf(l10n.LanguageZhHans, "reports.list.open_aria", "id", "rep-geom-0"))
			if batchRect.W != batchRect.H || batchRect.W != openRect.W || batchRect.Y != openRect.Y || batchRect.X+batchRect.W > openRect.X {
				t.Fatalf("font=%s width=%d: misaligned card buttons batch=%+v open=%+v", spec.ID, width, batchRect, openRect)
			}

			idxCopy := rawIdx
			idxCopy.Runs[0].Source.RunID, idxCopy.Runs[0].Source.Path = "run-geom-0", runPath
			idxCopy.Runs[0].Model, idxCopy.Runs[0].Profile.Title = longModel, &longModel
			s.openedReport = &reportViewState{reference: "rep-geom-0", index: &idxCopy}
			tt.Frame()

			hdrBatchRect := requireFind(t, tt, l10n.TR("sweep.history.open_batch"))
			titleRect := requireFind(t, tt, longModel)
			if hdrBatchRect.Y < 0 || hdrBatchRect.Y+hdrBatchRect.H > headerHeight || hdrBatchRect.X+hdrBatchRect.W > float32(width) || hdrBatchRect.X < titleRect.X+titleRect.W {
				t.Fatalf("font=%s width=%d: header batch button %+v clipped or overlaps title %+v (h=%.1f)", spec.ID, width, hdrBatchRect, titleRect, headerHeight)
			}
			srcBatchRect := requireFind(t, tt, l10n.Tf(l10n.LanguageZhHans, "reports.list.open_batch_aria", "id", sweepShortID(rec.ID)))
			if srcBatchRect.W != srcBatchRect.H || srcBatchRect.W != openRect.W {
				t.Fatalf("font=%s width=%d: source card batch button %+v != %+v", spec.ID, width, srcBatchRect, openRect)
			}
		}
	}
}

func TestReportsRoundTripContextRemoteNewSweepAndQualityGates(t *testing.T) {
	svc, summaryDir := reportFixtureService(t)
	reportsDir := filepath.Dir(summaryDir)
	rawIdx, apiErr := svc.ReportIndex("summary-1")
	if apiErr != nil {
		t.Fatal(apiErr)
	}

	s := sweepLauncherState()
	s.service = svc
	rec := sweepResultFixture()
	rec.Items[0].RunID, rec.Items[0].RunPath, rec.Items[0].ReportPath = "run-sweep-0", "/private/fixture/run-sweep-0", filepath.Join(reportsDir, "trial-1")
	s.sweeps = []core.SweepRecord{rec}

	baseRaw := string(reportFixture(t))
	start, end := strings.Index(baseRaw, `"runs": [`)+len(`"runs": [`), strings.LastIndex(baseRaw, "]")
	run0JSON := strings.TrimSpace(baseRaw[start:end])
	run1JSON := strings.Replace(strings.Replace(run0JSON, `"run_id": "fixture-run"`, `"run_id": "run-sweep-0"`, 1), `"/private/fixture/run"`, `"/private/fixture/run-sweep-0"`, 1)
	multiRaw := baseRaw[:start] + "\n" + run0JSON + ",\n" + run1JSON + "\n" + baseRaw[end:]
	writeTestFile(t, filepath.Join(reportsDir, "multi-1", "studio.json"), []byte(multiRaw))
	writeTestFile(t, filepath.Join(reportsDir, "trial-1", "studio.json"), []byte(baseRaw))

	s.openReportAtRun("multi-1", 1)
	if s.openedReport == nil || s.openedReport.run != 1 {
		t.Fatalf("openReportAtRun did not select run 1: %+v", s.openedReport)
	}
	s.openSweepFromReports(rec.ID, "multi-1")
	s.openSweepReport(rec.ID, "trial-1")
	if s.openedReport == nil || s.openedReport.reference != "trial-1" || s.reportReturnSweepID != rec.ID {
		t.Fatalf("openSweepReport failed: %+v ret=%q", s.openedReport, s.reportReturnSweepID)
	}
	s.openSweepFromReports(rec.ID, "trial-1")
	if s.selected != "benchmarks" || s.openedSweepID() != rec.ID {
		t.Fatalf("inner openSweepFromReports failed: page=%q sweep=%q", s.selected, s.openedSweepID())
	}
	s.closeSweep()
	if s.selected != "reports" || s.openedReport == nil || s.openedReport.reference != "multi-1" || s.openedReport.run != 1 {
		t.Fatalf("second back did not restore multi-1 run 1: page=%q opened=%+v", s.selected, s.openedReport)
	}

	s.openSweepFromReports(rec.ID, "multi-1")
	s.openSweepReport(rec.ID, "trial-1")
	s.selectPage("reports")
	if s.openedReport != nil || s.reportReturnSweepID != "" {
		t.Fatalf("sidebar reset left state set: opened=%+v ret=%q", s.openedReport, s.reportReturnSweepID)
	}
	s.openSweepFromReports(rec.ID, "")
	s.closeSweep()
	if s.selected != "reports" || s.openedReport != nil {
		t.Fatalf("back after list reopen jumped to stale report: page=%q opened=%+v", s.selected, s.openedReport)
	}

	incomp := *rawIdx
	incomp.Runs[0].Dashboard.Quality.Complete = false
	incomp.Runs[0].Dashboard.Categories = []inferyard.StudioCategory{{
		ID: "qa", Label: "QA", Rate: inferyard.StudioCounts{Numerator: ptr(int64(0)), Denominator: ptr(int64(1))},
	}}
	incomp.Runs[0].Requests = []inferyard.StudioRequest{
		{CaseID: "case-pass", CategoryLabel: "QA", State: "completed", Quality: ptr("pass")},
		{CaseID: "case-fail", CategoryLabel: "QA", State: "completed", Quality: ptr("fail")},
		{CaseID: "case-unscorable", CategoryLabel: "QA", State: "completed", Quality: ptr("unscorable")},
	}
	s.openedReport = &reportViewState{reference: "incomp", index: &incomp}
	tt := testUI(func(c *ui.Context) { s.reportsView(c) }, 1200, 1400)
	tt.Frame()
	requireNoTexts(t, tt, "0%")
	s.openedReport.requestsFilter = "fail"
	tt.Frame()
	requireTexts(t, tt, "case-fail")
	requireNoTexts(t, tt, "case-unscorable", "case-pass")
	s.openedReport.requestsFilter = "unscorable"
	tt.Frame()
	requireTexts(t, tt, "case-unscorable")
	requireNoTexts(t, tt, "case-fail")

	rs := remoteFormTestState("reports", true)
	rs.nodes.snapshots[0].AssetsSnapshot.Snapshot = json.RawMessage(`{"definition":"asset-scan.v1","models":[{"path":"/srv/models/Qwen3-8B.gguf","name":"Qwen3-8B","format":"gguf","size_bytes":5368709120,"context_length":131072,"available":true}],"engines":[{"path":"/srv/engines/llama-cpp-b8500/llama-server","family":"llama-cpp","version":"b8500","install_mode":"binary","managed":true,"deletable":true,"modified_ns":2}],"roots":[],"model_requests_sent":0}`)
	rs.ensureSpeedWorkspace().current = &speedTask{id: "finished-speed", nodeID: "node-a", stage: speedDone}
	rs.openNewSweepBenchmark()
	if rs.selected != "benchmarks" || !rs.benchFlowOpen || rs.speed == nil || !rs.speed.sweep || rs.speed.current != nil {
		t.Fatalf("remote openNewSweepBenchmark state wrong: page=%q flow=%v speed=%+v", rs.selected, rs.benchFlowOpen, rs.speed)
	}
	wizTester := testUI(func(c *ui.Context) { rs.benchmarksView(c) }, 1200, 1400)
	wizTester.Frame()
	requireTexts(t, wizTester, l10n.TR("sweep.action.start"))
}
