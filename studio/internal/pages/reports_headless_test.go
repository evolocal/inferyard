package pages

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const testPelicanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 80" width="120" height="80"><rect width="120" height="80" fill="#f8fafc"/><circle cx="40" cy="50" r="14"/></svg>`

func buildSevenRunBatchIndex(t *testing.T) *core.ReportIndex {
	t.Helper()
	raw := reportFixture(t)
	idx, err := inferyard.ParseStudioReport(raw)
	if err != nil {
		t.Fatal(err)
	}
	base := &idx.Runs[0]
	base.Source.RunID, base.Source.Path = "run-0", "/ws/results/run-0"
	base.Model, base.Profile.Title, base.ContextSize = "Preview-Model-Q4.gguf", ptr("Preview-Model-Q4.gguf"), ptr(int64(8192))
	base.Profile.Engine.Adapter = "local_openai_v1"
	for _, spec := range []struct {
		id, model, family string
		binary            *string
		ctx, passed       int64
		tps, latMS, rssGB float64
	}{
		{"run-1", "Preview-Small.gguf", "mlx-lm", ptr("/engines/mlx-lm"), 8192, 10, 54.2, 615.0, 3.8},
		{"20261201T110312Z-a84e40e29aa24d4da2b3ab571385cf2d", "Qwen3.8-27B-4bit", "mlx-lm", nil, 8192, 12, 13.52, 463.1, 14.48},
		{"20261201T142133Z-4046898e7f214f3690c73e9205c4a1da", "Qwen3.6-35B-A3B-4bit", "mlx-lm", nil, 8192, 11, 36.77, 178.0, 18.68},
		{"20261201T143040Z-1efcc426d6ed44958aa101cc76faee3e", "GPT-OSS-20B-MXFP4-Q8", "vllm", nil, 8192, 11, 69.00, 1494.6, 13.84},
		{"20261201T144512Z-9bc1426d6ed44958aa101cc76faee991", "Qwen3.6-35B-A3B-8bit", "vllm", nil, 32768, 12, 26.89, 248.4, 37.78},
		{"20261201T150218Z-7de1426d6ed44958aa101cc76faee552", "Qwen3.8-Flash-Next-Q2_0", "polystrata", nil, 8192, 11, 9.90, 912.0, 38.54},
	} {
		extraIdx, err := inferyard.ParseStudioReport(raw)
		if err != nil {
			t.Fatal(err)
		}
		extra := extraIdx.Runs[0]
		extra.Source.RunID, extra.Source.Path = spec.id, "/ws/results/"+spec.id
		extra.Model, extra.ContextSize, extra.Profile.Title = spec.model, ptr(spec.ctx), ptr(spec.model)
		extra.Profile.Engine.BinaryPath, extra.Profile.Engine.Family, extra.Profile.Engine.Adapter = spec.binary, ptr(spec.family), "local_openai_v1"
		mathPassed := min(spec.passed, int64(8))
		qaPassed := spec.passed - mathPassed
		extra.Dashboard.Quality = core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(spec.passed), Denominator: ptr(int64(13)), Excluded: ptr(int64(0))}, Complete: true}
		extra.Dashboard.Categories = []core.ReportCategory{
			{ID: "math", Label: "数学计算", Rate: core.ReportCounts{Numerator: ptr(mathPassed), Denominator: ptr(int64(8)), Excluded: ptr(int64(0))}},
			{ID: "qa", Label: "知识问答", Rate: core.ReportCounts{Numerator: ptr(qaPassed), Denominator: ptr(int64(5)), Excluded: ptr(int64(0))}},
		}
		extra.Dashboard.Throughput.OutputTokensPerSecond = ptr(spec.tps)
		extra.Dashboard.Latency.Min, extra.Dashboard.Latency.P50, extra.Dashboard.Latency.Max = ptr(spec.latMS), ptr(spec.latMS), ptr(spec.latMS)
		extra.Dashboard.SampledPeakRSSBytes, extra.Dashboard.SampledPeakRSSReason = ptr(spec.rssGB*float64(1<<30)), nil
		idx.Runs = append(idx.Runs, extra)
	}
	return &idx
}

func writeReportIndexFixture(t *testing.T, root, reportID string, idx *core.ReportIndex) {
	t.Helper()
	for i := range idx.Runs {
		if tp := idx.Runs[i].Dashboard.Throughput; tp != nil && tp.DecodeTokensPerSecond == nil && tp.DecodeTokensPerSecondReason == nil {
			tp.DecodeTokensPerSecondReason = ptr("decode_speed_unavailable")
		}
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inferyard.ParseStudioReport(raw); err != nil {
		t.Fatalf("invalid studio report fixture %q: %v", reportID, err)
	}
	writeTestFile(t, filepath.Join(root, "reports", reportID, "studio.json"), raw)
}

func TestReportsHeadlessBatchOverviewNavigationAndCreateFromHistory(t *testing.T) {
	batchIdx := buildSevenRunBatchIndex(t)
	for i := range batchIdx.Runs {
		if tp := batchIdx.Runs[i].Dashboard.Throughput; tp != nil && tp.DecodeTokensPerSecond == nil && tp.DecodeTokensPerSecondReason == nil {
			tp.DecodeTokensPerSecondReason = ptr("decode_speed_unavailable")
		}
	}
	svc, root := newTestService(t, core.UserSettings{})
	writeReportIndexFixture(t, root, "compare-report", batchIdx)
	_, reports, apiErr := svc.Reports()
	if apiErr != nil || len(reports) != 1 {
		t.Fatalf("expected 1 seeded report, got len=%d err=%v", len(reports), apiErr)
	}

	s := readyState("reports")
	s.ctx, s.service, s.reports = t.Context(), svc, reports
	s.openReport("compare-report")

	tt := renderThemed(s.view, 1200, 2200)
	if s.openedReport == nil || s.openedReport.index == nil || len(s.openedReport.index.Runs) != 7 {
		t.Fatalf("expected 7 runs in batch report, got %+v", s.openedReport)
	}
	requireTexts(t, tt,
		l10n.TR("reports.batch.title"), l10n.TRf("reports.list.run_count", "count", 7),
		"Preview-Model-Q4.gguf", "Qwen3.6-35B-A3B-8bit", "Qwen3.8-Flash-Next-Q2_0", "PolyStrata · 8K", "vLLM · 32K",
	)
	requireNoTexts(t, tt, "local_openai_v1", "9bc1426d6ed44958aa101cc76faee991")

	click(t, tt, "53.8% · 12.25 tok/s")
	tt.Frame()
	requireTexts(t, tt, "69.00 tok/s · 13.84 GiB", "92.3% (12/13)")
	s.openedReport.runQuery = "nonexistent-model-xyz"
	syncTestSignals(tt)
	tt.Frame()
	requireTexts(t, tt, l10n.TR("reports.detail.search_runs_empty"))
	s.openedReport.runQuery = "polystrata"
	syncTestSignals(tt)
	tt.Frame()
	click(t, tt, "9.90 tok/s · 38.54 GiB")
	tt.Frame()
	if s.openedReport.run != 6 || !tt.HasText("PolyStrata · GPU · Metal") {
		t.Fatalf("expected run 6 (PolyStrata): run=%d", s.openedReport.run)
	}
	click(t, tt, l10n.TR("reports.detail.prev_run"))
	tt.Frame()
	if s.openedReport.run != 5 || !tt.HasText("vLLM · GPU · Metal") {
		t.Fatalf("expected run 5 (vLLM): run=%d", s.openedReport.run)
	}
	click(t, tt, l10n.TR("reports.detail.next_run"))
	tt.Frame()
	if s.openedReport.run != 6 {
		t.Fatalf("expected run 6, got %d", s.openedReport.run)
	}
	click(t, tt, l10n.TR("reports.batch.collapse"))
	tt.Frame()
	if !s.openedReport.overviewCollapsed || tt.HasText("GPT-OSS-20B-MXFP4-Q8") {
		t.Fatal("expected batch overview collapsed")
	}
	click(t, tt, l10n.TR("reports.batch.expand"))
	tt.Frame()
	if s.openedReport.overviewCollapsed || !tt.HasText("GPT-OSS-20B-MXFP4-Q8") {
		t.Fatal("expected batch overview re-expanded")
	}
	click(t, tt, l10n.TR("reports.detail.back"))
	tt.Frame()
	expandToggle := l10n.TRf("reports.list.expand_runs", "count", 7)
	requireTexts(t, tt, l10n.TRf("reports.list.multi_model_heading", "model", "Preview-Model-Q4.gguf", "count", 7), expandToggle)
	click(t, tt, expandToggle)
	tt.Frame()
	settleMotion(tt)
	click(t, tt, "Qwen3.6-35B-A3B-8bit · vLLM · 32K · "+l10n.TRf("reports.list.pass_rate", "rate", "12 / 13"))
	tt.Frame()
	if s.openedReport == nil || s.openedReport.run != 5 {
		t.Fatalf("expected run 5 opened from expanded list, got %+v", s.openedReport)
	}

	// Create-from-history drawer through real core.Service.CreateReport + batch overview sort.
	runA, runB := filepath.Join(root, "results", "hist-a"), filepath.Join(root, "results", "hist-b")
	for _, pair := range [][2]string{
		{filepath.Join("..", "..", "..", "internal", "reporting", "testdata", "sealed_run"), runA},
		{filepath.Join("..", "..", "..", "internal", "reporting", "testdata", "sealed_run_b"), runB},
	} {
		entries, readErr := os.ReadDir(pair[0])
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			raw, fErr := os.ReadFile(filepath.Join(pair[0], ent.Name()))
			if fErr != nil {
				t.Fatal(fErr)
			}
			writeTestFile(t, filepath.Join(pair[1], ent.Name()), raw)
		}
	}
	s.closeOpenedReport()
	s.history = core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{
		{RunId: "sealed_run", Path: runA, Status: "complete", ModelName: ptr("Fixture-Model-Q4.gguf"), Bundle: ptr("zh-core")},
		{RunId: "sealed_run_b", Path: runB, Status: "complete", ModelName: ptr("Fixture-Small-Q4.gguf"), Bundle: ptr("zh-core")},
	}}
	drain := withWindowUpdates(s, 8)
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("reports.action.create_from_history"))
	tt.Frame()
	settleMotion(tt)
	if !s.reportDialogOpen || len(s.historyRuns()) < 2 {
		t.Fatalf("expected create_from_history drawer with >=2 runs: open=%v", s.reportDialogOpen)
	}
	s.reportChoices.Add(runA)
	s.reportChoices.Add(runB)
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("reports.dialog.create"))
	drain(t, 2)
	if s.lastManualReportID == "" {
		t.Fatalf("expected created report id, got id=%q err=%+v", s.lastManualReportID, s.failure)
	}
	s.updateWindow = nil
	s.openReport(s.lastManualReportID)
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("reports.batch.sort_default"))
	tt.Frame()
	click(t, tt, l10n.TR("reports.batch.sort_speed"))
	tt.Frame()
	if s.openedReport.overviewSort != batchOverviewSortSpeed {
		t.Fatalf("expected overviewSort=speed, got %d", s.openedReport.overviewSort)
	}
}

func TestReportsHeadlessPaginationBrokenRetryAndPelicanSVG(t *testing.T) {
	svc, root := newTestService(t, core.UserSettings{})
	longIdx, err := inferyard.ParseStudioReport(reportFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 52 {
		longIdx.Runs[0].Requests = append(longIdx.Runs[0].Requests, core.ReportRequest{
			CaseID: fmt.Sprintf("long-case-%03d", i), CategoryLabel: "math", State: "completed",
		})
	}
	longIdx.Runs[0].Dashboard.Latency.Excluded = ptr(int64(len(longIdx.Runs[0].Requests)) - *longIdx.Runs[0].Dashboard.Latency.SampleCount)
	writeReportIndexFixture(t, root, "long-report", &longIdx)

	s := readyState("reports")
	s.service = svc
	s.openReport("long-report")
	tt := renderThemed(s.view, 1200, 2200)
	if !tt.HasText("long-case-000") || tt.HasText("long-case-051") {
		t.Fatalf("expected page 1 of long report requests: %v", tt.Texts())
	}
	click(t, tt, l10n.TR("common.pagination.next_cases"))
	tt.Frame()
	if s.openedReport.requestsPage != 1 || !tt.HasText("long-case-051") {
		t.Fatalf("expected page 2 with long-case-051: page=%d", s.openedReport.requestsPage)
	}
	click(t, tt, l10n.TR("common.pagination.prev_cases"))
	tt.Frame()
	if s.openedReport.requestsPage != 0 {
		t.Fatalf("expected page 1 restored: page=%d", s.openedReport.requestsPage)
	}

	// Broken report read failure banner + retry_read recovery via real core.Service disk read.
	brokenPath := filepath.Join(root, "reports", "broken-report", "studio.json")
	writeTestFile(t, brokenPath, []byte("{corrupt json"))
	s.openReport("broken-report")
	s.notify()
	tt.Frame()
	if s.openedReport == nil || s.openedReport.failure == nil || !tt.HasText(l10n.TR("reports.detail.retry_read")) {
		t.Fatalf("expected read failure banner with retry_read button: failure=%+v", s.openedReport)
	}
	writeTestFile(t, brokenPath, reportFixture(t))
	click(t, tt, l10n.TR("reports.detail.retry_read"))
	tt.Frame()
	if s.openedReport.failure != nil || s.openedReport.index == nil || len(s.openedReport.index.Runs) == 0 {
		t.Fatalf("retry_read did not recover broken-report: failure=%+v", s.openedReport.failure)
	}

	// Pelican SVG raw source starts collapsed and reveals <svg on fold click.
	pelicanIdx, err := inferyard.ParseStudioReport(reportFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	svgStr, lat := testPelicanSVG, 2480.0
	pelicanIdx.Runs[0].Facets.BundleLabel = inferyard.DefaultBundlePelican + " · 1.0.0"
	pelicanIdx.Runs[0].Dashboard.Quality = core.ReportQuality{
		StudioCounts: core.ReportCounts{Numerator: ptr(int64(0)), Denominator: ptr(int64(0)), Excluded: ptr(int64(0))},
		Complete:     false, Reason: ptr("quality_incomplete_or_not_applicable"),
	}
	pelicanIdx.Runs[0].Dashboard.Categories = []core.ReportCategory{}
	pelicanIdx.Runs[0].Summary.CompletionRate = core.ReportCounts{Numerator: ptr(int64(1)), Denominator: ptr(int64(1)), Excluded: ptr(int64(0))}
	pelicanIdx.Runs[0].Dashboard.Latency = core.ReportLatency{SampleCount: ptr(int64(1)), Excluded: ptr(int64(0)), Min: &lat, P50: &lat, Max: &lat}
	pelicanIdx.Runs[0].Requests = []core.ReportRequest{{
		CaseID: "svg-pelican-01", CategoryLabel: "svg", State: "completed", Quality: ptr("not_applicable"),
		LatencyMS: &lat, Prompt: ptr("Generate an animated SVG of a pelican riding a bicycle"), Response: ptr(svgStr),
	}}
	pelicanIdx.Runs[0].SVGOutputs = []core.ReportSVGOutput{{
		CaseID: "svg-pelican-01", Prompt: "Generate an animated SVG of a pelican riding a bicycle",
		Status: "ok", SVG: &svgStr, Bytes: int64(len(svgStr)),
	}}
	writeReportIndexFixture(t, root, "pelican-report", &pelicanIdx)
	s.openReport("pelican-report")
	s.notify()
	tt.Frame()
	requireTexts(t, tt, l10n.TR("reports.svg.title"), l10n.TR("reports.svg.source_fold"), "svg-pelican-01")
	if strings.Contains(strings.Join(tt.Texts(), "\n"), "<svg") {
		t.Fatal("SVG raw source should start collapsed")
	}
	click(t, tt, l10n.TR("reports.svg.source_fold"))
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "<svg") {
		t.Fatal("clicking source_fold did not reveal raw <svg source")
	}
}
