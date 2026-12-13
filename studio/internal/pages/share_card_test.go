package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type stubShareCardSink struct {
	copied [][]byte
	saved  []string
	cancel bool
	err    error
}

func (s *stubShareCardSink) CopyPNG(data []byte) error {
	if s.err != nil {
		return s.err
	}
	s.copied = append(s.copied, append([]byte(nil), data...))
	return nil
}

func (s *stubShareCardSink) SavePNG(_ *mygo.Window, _, defaultName string, _ []byte) (string, bool, error) {
	if s.err != nil {
		return "", false, s.err
	}
	if s.cancel {
		return "", true, nil
	}
	s.saved = append(s.saved, defaultName)
	return "/tmp/" + defaultName, false, nil
}

func sampleShareCardRun(id, model, engine, backend string, passed, total int64, decodeTPS, outputTPS, rssGiB float64, cats [6]int64) core.ReportRun {
	catIDs := []string{"instruction", "extraction", "qa", "math", "classification", "structured"}
	catSlice := make([]core.ReportCategory, len(catIDs))
	for i, cid := range catIDs {
		catSlice[i] = core.ReportCategory{ID: cid, Label: cid, Rate: core.ReportCounts{Numerator: ptr(cats[i]), Denominator: ptr(int64(20))}}
	}
	return core.ReportRun{
		Source:      core.ReportSource{RunID: id, Path: "/Users/secret-user/results/" + id},
		Model:       model,
		ContextSize: ptr(int64(8192)),
		Facets:      core.ReportFacets{BundleLabel: "zh-core · 1.0"},
		Profile: core.ReportProfile{
			Engine:  core.ReportEngine{BinaryPath: ptr("/Users/secret-user/private/engines/llama-server"), Adapter: engine, Backend: backend},
			Machine: core.ReportMachine{CPU: ptr("Apple M5 Pro"), MemoryTotalBytes: ptr(int64(64) << 30)},
		},
		Summary: inferyard.StudioSummary{CompletionRate: core.ReportCounts{Numerator: &total, Denominator: &total}, StopReason: "completed"},
		Dashboard: core.ReportDashboard{
			Quality:                      core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: &passed, Denominator: &total}, Complete: true},
			Categories:                   catSlice,
			Latency:                      core.ReportLatency{P50: ptr(2410.0), P95: ptr(6840.0)},
			SampledPeakRSSBytes:          ptr(rssGiB * float64(1<<30)),
			SampledMinimumAvailableBytes: ptr(20.5 * float64(1<<30)),
			Throughput:                   &core.ReportThroughput{DecodeTokensPerSecond: &decodeTPS, OutputTokensPerSecond: &outputTPS},
		},
	}
}

func sampleBatchRuns() []core.ReportRun {
	return []core.ReportRun{
		sampleShareCardRun("20261204T080000Z-qwen4", "Qwen4-35B-A3B-Q4_K_M", "llama.cpp", "metal", 103, 120, 64.0, 37.3, 30.7, [6]int64{19, 18, 18, 18, 18, 12}),
		sampleShareCardRun("20261204T081000Z-qwen36", "Qwen3.6-35B-A3B-8bit", "mlx-lm", "metal", 104, 120, 31.3, 31.3, 25.6, [6]int64{20, 20, 20, 20, 20, 4}),
		sampleShareCardRun("20261204T082000Z-qwen80", "Qwen3-Next-80B-A3B-4bit", "mlx-lm", "metal", 103, 120, 34.3, 34.3, 16.7, [6]int64{20, 20, 20, 20, 20, 3}),
		sampleShareCardRun("20261204T083000Z-glm53", "GLM-5.3-Flash-152E-IQ2", "llama.cpp", "metal", 102, 120, 20.9, 17.8, 51.7, [6]int64{17, 19, 20, 20, 20, 6}),
	}
}

func TestShareCardRedactsPathsAndHandlesMissingMetrics(t *testing.T) {
	run := sampleBatchRuns()[0]
	run.Dashboard.Throughput, run.Dashboard.SampledPeakRSSBytes, run.Dashboard.Latency.P50 = nil, nil, nil

	spec := buildSingleRunShareCard(l10n.LanguageZhHans, run, "")
	joined := strings.Join([]string{spec.Kicker, spec.Title, spec.Subtitle, spec.Hardware, spec.BundleLabel, spec.SuggestedFilename}, " ")
	if strings.Contains(joined, "secret-user") || strings.Contains(joined, "/Users/") {
		t.Fatalf("share card spec leaked local path: %q", joined)
	}
	if spec.Entries[0].DecodeTPS != nil || spec.Entries[0].OutputTPS != nil || spec.Entries[0].PeakMemGiB != nil {
		t.Fatalf("missing metrics must remain nil instead of zero: %+v", spec.Entries[0])
	}
	opts := shareCardOptions{Template: shareTemplateSingle, Ratio: shareRatioLandscape, ThemeMode: core.ThemeLight, Accent: core.AccentCobalt, HideHardware: true, Locale: l10n.LanguageZhHans}
	if got := shareCardHardwareText(spec, opts); strings.Contains(got, "M5 Pro") {
		t.Fatalf("HideHardware must suppress hardware model, got %q", got)
	}
	pngBytes, img, err := renderShareCardPNG(spec, opts)
	if err != nil || len(pngBytes) == 0 || img.Bounds().Dx() != shareCardCanvasWidth(shareRatioLandscape)*int(shareCardRenderScale) {
		t.Fatalf("render failed: err=%v len=%d bounds=%v", err, len(pngBytes), img.Bounds())
	}
}
