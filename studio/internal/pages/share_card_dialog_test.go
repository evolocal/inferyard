package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestShareCardDialogTemplateRatioAndExport(t *testing.T) {
	sink := &stubShareCardSink{}
	s := &viewState{
		navigationViewState: navigationViewState{selected: "reports"},
		refreshRuntimeState: refreshRuntimeState{loaded: true},
		reportsViewState:    reportsViewState{shareCardSink: sink, openedReport: &reportViewState{reference: "batch-1", index: &core.ReportIndex{Runs: sampleBatchRuns()}}},
	}
	s.openShareCard(nil, buildBatchReportShareCard(l10n.LanguageZhHans, sampleBatchRuns(), 0, "Apple M4 Pro · 64 GB"))
	if s.shareCard == nil || !s.shareCard.open || len(s.shareCard.pngBytes) == 0 || s.shareCard.preview == nil {
		t.Fatal("expected share card dialog open with rendered PNG")
	}
	tt := renderThemed(func(c *ui.Context) { s.shareCardDialog(c) }, 1280, 900)
	click(t, tt, l10n.TR("share_card.template.pareto"))
	tt.Frame()
	if s.shareCard.opts.Template != shareTemplatePareto {
		t.Fatalf("expected pareto template, got %v", s.shareCard.opts.Template)
	}
	click(t, tt, l10n.TR("share_card.ratio.portrait"))
	tt.Frame()
	wantW := shareCardCanvasWidth(shareRatioPortrait) * int(shareCardRenderScale)
	if s.shareCard.opts.Ratio != shareRatioPortrait || s.shareCard.imgW != wantW {
		t.Fatalf("expected portrait (%d px), got ratio=%v imgW=%d", wantW, s.shareCard.opts.Ratio, s.shareCard.imgW)
	}
	click(t, tt, l10n.TR("share_card.dialog.copy"))
	tt.Frame()
	click(t, tt, l10n.TR("share_card.dialog.save"))
	tt.Frame()
	if len(sink.copied) != 1 || len(sink.saved) != 1 || !strings.HasSuffix(sink.saved[0], ".png") {
		t.Fatalf("expected copy and save sink deliveries, got copied=%d saved=%v", len(sink.copied), sink.saved)
	}
	if len(s.pendingToasts) == 0 && s.activeToastID == "" {
		t.Fatal("expected copy/save toast feedback")
	}
}

func TestShareCardCompareRedactsHostnamesPathsAndHardware(t *testing.T) {
	m := &core.ReportCompareMetrics{Passed: ptr(int64(103)), Valid: ptr(int64(120)), Rate: ptr(103.0 / 120), DecodeTokensPerSecond: ptr(64.0)}
	spec := buildCompareShareCard(l10n.LanguageZhHans, &core.ReportComparison{
		LeftRef: "remote:node-secret-host/report-1", RightRef: "local-report-2", LeftBackend: "cuda", RightBackend: "metal",
		Runs: []core.ReportCompareRun{{LeftModel: "/Users/alice/private/Qwen4-35B-A3B.gguf", RightModel: `C:\Users\bob\models\Qwen4-35B-A3B.gguf`, SpeedMetric: "decode", Left: m, Right: m}},
		Cases: []core.ReportCompareCase{
			{CaseID: "c1", Left: &core.ReportRequest{CategoryLabel: "math", State: "completed", Quality: ptr("pass")}, Right: &core.ReportRequest{CategoryLabel: "math", State: "failed"}},
			{CaseID: "c2", Left: &core.ReportRequest{CategoryLabel: "math", State: "failed"}, Right: &core.ReportRequest{CategoryLabel: "math", State: "completed", Quality: ptr("pass")}},
		},
	})
	allText := strings.Join([]string{spec.Title, spec.Subtitle, spec.Hardware, spec.SuggestedFilename, spec.Entries[0].Name, spec.Entries[0].Subtitle, spec.Entries[1].Name, spec.Entries[1].Subtitle}, " ")
	for _, forbidden := range []string{"secret-host", "alice", "bob", "/Users/", `C:\Users`} {
		if strings.Contains(allText, forbidden) {
			t.Fatalf("compare share card leaked %q in %q", forbidden, allText)
		}
	}
	if spec.Hardware != "" || spec.Entries[0].Name == spec.Entries[1].Name {
		t.Fatalf("unexpected hardware=%q or duplicate names %q/%q", spec.Hardware, spec.Entries[0].Name, spec.Entries[1].Name)
	}
	for i, e := range spec.Entries {
		if len(e.Categories) != 1 || e.Categories[0].Passed != 1 || e.Categories[0].Total != 2 {
			t.Fatalf("entry %d category missed failed request: %+v", i, e.Categories)
		}
	}
}
