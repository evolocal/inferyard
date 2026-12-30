package widgets

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func TestPureFormattersAndMasks(t *testing.T) {
	if got := GroupedInt(1234567); got != "1,234,567" {
		t.Fatalf("GroupedInt = %q, want 1,234,567", got)
	}
	if got := FormatRate(2 * 1048576); got != "2.00 MiB/s" {
		t.Fatalf("FormatRate = %q, want 2.00 MiB/s", got)
	}
	if got := DisplayName(`C:\models\qwen.gguf`); got != "qwen.gguf" {
		t.Fatalf("DisplayName = %q, want qwen.gguf", got)
	}
	if got := DisplayValue(filepath.Join(t.TempDir(), "models", "demo.gguf")); got != "demo.gguf" {
		t.Fatalf("DisplayValue = %q, want demo.gguf", got)
	}
	twoGiB := int64(2 << 30)
	if got := FormatBytes(&twoGiB); got != "2.00 GiB" {
		t.Fatalf("FormatBytes = %q, want 2.00 GiB", got)
	}
	dur := 1500.0
	if got := FormatDurationMs(&dur); got != "1.50 s" {
		t.Fatalf("FormatDurationMs = %q, want 1.50 s", got)
	}
	if got := FormatElapsedDurationFor(l10n.LanguageEn, 65*time.Second); got == "" {
		t.Fatal("FormatElapsedDurationFor returned empty string")
	}
	if got := BindNoBreakPairs("12 GiB — ok"); !strings.Contains(got, "\u00a0") {
		t.Fatalf("BindNoBreakPairs did not bind NBSP: %q", got)
	}
	if got := ProgressValue(5, &twoGiB); got <= 0 || got >= 1 {
		t.Fatalf("ProgressValue = %v, want in (0,1)", got)
	}
	if got := ProgressTotal(nil); got != "—" {
		t.Fatalf("ProgressTotal(nil) = %q, want —", got)
	}
	if fg := SolidContrastFg(style.RGB(255, 255, 255)); fg != style.RGB(17, 24, 39) {
		t.Fatalf("SolidContrastFg(white) = %+v", fg)
	}
	if fg := SolidContrastFg(style.RGB(10, 10, 10)); fg != style.RGB(255, 255, 255) {
		t.Fatalf("SolidContrastFg(black) = %+v", fg)
	}
	if _, ok := HorizontalFadeMask(false, false, 0.1); ok {
		t.Fatal("HorizontalFadeMask(false,false) should be disabled")
	}
	if g, ok := VerticalFadeMask(true, true, 0.1); !ok || len(g.Stops) < 4 {
		t.Fatalf("VerticalFadeMask(true,true) invalid: ok=%v stops=%d", ok, len(g.Stops))
	}
}

func TestResourceSeriesCollectionAndFormatting(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	v1, v2 := 2147483648.0, 4294967296.0
	zero := 0.0
	wddm := "per_process_memory_unavailable"
	invalid := "invalid_counter"
	srcRSS := core.ResourceSource{Name: "llama", Metric: "service_rss", Unit: "bytes"}
	srcGPU := core.ResourceSource{Name: "gpu0", Metric: "service_gpu_memory", Unit: "bytes"}
	samples := []core.ResourceSample{
		{Seq: 1, Utc: "2026-01-01T00:00:00Z", ReadStartedNs: 100, ReadFinishedNs: 200, Source: srcRSS, Value: &v1},
		{Seq: 2, Utc: "2026-01-01T00:00:01Z", ReadStartedNs: 1_100_000_000, ReadFinishedNs: 1_100_000_200, Source: srcRSS, Value: &v2},
		{Seq: 3, Utc: "2026-01-01T00:00:00Z", ReadStartedNs: 100, ReadFinishedNs: 200, Source: srcGPU, Value: &zero},
		{Seq: 4, Utc: "2026-01-01T00:00:01Z", ReadStartedNs: 200, ReadFinishedNs: 300, Source: srcGPU, MissingReason: &wddm},
	}
	valid, selected := CollectResourceSeries(samples)
	if len(valid) != 1 || len(selected) != 2 {
		t.Fatalf("CollectResourceSeries got valid=%d selected=%d, want 1 and 2", len(valid), len(selected))
	}
	data := ResourceLineData(valid[0], style.RGB(0, 120, 255))
	if len(data.Series) != 1 || len(data.Series[0].Values) != 2 || math.Abs(data.Series[0].Values[0]-2.0) > 0.01 {
		t.Fatalf("ResourceLineData unexpected: %+v", data)
	}
	if got := FormatSampleValUnit(samples[0]); got != "2.00 GiB" {
		t.Fatalf("FormatSampleValUnit = %q, want 2.00 GiB", got)
	}
	if got := FormatResourceMissingReason(&invalid); got == "" {
		t.Fatal("FormatResourceMissingReason(invalid_counter) returned empty")
	}
}

func TestPureWidgetsRenderHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	th := design.BasePalette(false)
	design.ApplyPalette(th, design.PaletteFor(false))
	v := 1073741824.0
	pts := []core.ResourceSample{{Seq: 1, Utc: "2026-01-01T00:00:00Z", Source: core.ResourceSource{Name: "rss", Metric: "service_rss", Unit: "bytes"}, Value: &v}}
	tt := ui.NewTesterWith(func() {
		ui.Current().SetTheme(th)
		VStack(8, func() {
			GroupedSection("Section Title", func() { SMBadge("Ready", design.StateSuccess, BadgeSoft) }, func() {
				CardSettingRow("Setting", "Description", func() { InlineBadge("Active", design.StateActive, BadgeOptions{Size: design.SizeSM, Style: BadgeDot}) })
				KeyValueRow("Model", "Qwen", false)
				PathKeyValueRow("Path", "/tmp/model.gguf")
				PhaseProgress(PhaseProgressOptions{Labels: []string{"Download", "Verify", "Run"}, Current: 1, RowLabel: "Pipeline"})
				KPIStrip([]KPIStripItem{{Label: "Speed", Value: "42.5", Unit: "tok/s", Sub: "p50"}, {Label: "Memory", Value: "8.0", Unit: "GiB", ShowBar: true, BarRatio: 0.5, BarKind: design.StateSuccess}})
				FactGridWell([]FactGridItem{{Label: "Endpoint", Value: "http://127.0.0.1:8080", Copyable: true, SingleLine: true}})
				ProgressBar(0.6, "Progress")
				MiniProgressBar(0.4, design.TokensOf().Color.Accent, 120)
				NoticeBanner(NoticeBannerOptions{Kind: design.StateWarning, Title: "Warn", Message: "Check config"})
				EmptyState(EmptyStateOptions{Icon: remixicon.Server, Title: "Empty", Description: "Nothing yet"})
				SkeletonCard("Loading", 2, "Loading items", 0)
				ResourceEmptyState(false, false, "task-1")
				ResourceMetricCardHeader("RSS", pts, 60, "process", 14)
				ChevronBox(true)
			})
			DangerSection("Danger Zone", func() { CompactNotice(design.StateDanger, "Careful") })
		})
	}, 900, 1200, ui.TesterOptions{})
	tt.Frame()
	for _, want := range []string{"Section Title", "Ready", "Setting", "Qwen", "42.5", "http://127.0.0.1:8080", "Warn", "Empty", "Danger Zone"} {
		if !tt.HasText(want) {
			t.Errorf("missing rendered widget text %q", want)
		}
	}
}

func TestWidgetsPackageIsolationInvariants(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(thisFile)
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != dir && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", relSlash, parseErr)
		}
		for _, imp := range file.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if impPath == "inferyard/studio/internal/pages" || strings.HasPrefix(impPath, "inferyard/studio/internal/desktop") || strings.HasPrefix(impPath, "inferyard/studio/internal/mcp") {
				t.Errorf("%s imports forbidden package %q", relSlash, impPath)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "viewState" {
				t.Errorf("%s references viewState", relSlash)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk widgets dir: %v", err)
	}
}
