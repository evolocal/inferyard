package pages

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func TestDownloadTasksPagePlacementAndAutoHideOnDone(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const (
		engActive = "llama.cpp · b13722"
		engDone   = "Splash · 1.9.2"
		modActive = "Qwen4-35B-A3B-Q4_K_M.gguf"
		modDone   = "Gemma4-E4B-Q4_K_M.gguf"
	)
	total := int64(20 << 20)
	s := readyState("overview")
	s.downloads = []core.DownloadTask{
		{TaskId: "e-act", Kind: "engine", DisplayName: engActive, OutName: engActive, State: "downloading", DownloadedBytes: 10 << 20, TotalBytes: &total},
		{TaskId: "e-done", Kind: "engine", DisplayName: engDone, OutName: engDone, State: "done", DownloadedBytes: total, TotalBytes: &total},
		{TaskId: "m-act", Kind: "model", DisplayName: modActive, OutName: modActive, State: "downloading", DownloadedBytes: 10 << 20, TotalBytes: &total},
		{TaskId: "m-done", Kind: "model", DisplayName: modDone, OutName: modDone, State: "done", DownloadedBytes: total, TotalBytes: &total},
	}

	for _, w := range []int{1440, 880} {
		ttOv := renderThemed(s.overviewView, w, 900)
		settleFrames(ttOv)
		requireTexts(t, ttOv, tr("downloads.section.tasks"), engActive, modActive)
		requireNoTexts(t, ttOv, engDone, modDone)
		ttOv.Close()
	}

	t2Assert(t, s.downloadsPage() == "models", "both active downloads should route to models, got %q", s.downloadsPage())

	s.selected = "engines"
	ttEng := renderThemed(s.enginesPageView, 1280, 900)
	defer ttEng.Close()
	settleFrames(ttEng)
	requireTexts(t, ttEng, tr("downloads.section.tasks"), engActive)
	requireNoTexts(t, ttEng, engDone, modActive, modDone)

	s.downloads[0].State = "done"
	settleFrames(ttEng)
	requireNoTexts(t, ttEng, tr("downloads.section.tasks"), engActive, engDone)

	s.selected = "models"
	ttMod := renderThemed(s.modelsPageView, 1280, 900)
	defer ttMod.Close()
	settleFrames(ttMod)
	requireTexts(t, ttMod, tr("downloads.section.tasks"), modActive)
	requireNoTexts(t, ttMod, modDone, engActive, engDone)

	s.downloads[2].State = "done"
	settleFrames(ttMod)
	requireNoTexts(t, ttMod, tr("downloads.section.tasks"), modActive, modDone)

	s.downloads = []core.DownloadTask{{TaskId: "e-only", Kind: "engine", DisplayName: engActive, State: "downloading"}}
	t2Assert(t, s.downloadsPage() == "engines", "engine-only active download should route to engines, got %q", s.downloadsPage())
	s.downloads = []core.DownloadTask{{TaskId: "m-only", Kind: "model", DisplayName: modActive, State: "downloading"}}
	t2Assert(t, s.downloadsPage() == "models", "model-only active download should route to models, got %q", s.downloadsPage())
	s.downloads = nil
	t2Assert(t, s.downloadsPage() == "models", "no active downloads should not route to overview, got %q", s.downloadsPage())
}

func TestDownloadTasksVisualAudit(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	const m5Snap = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M5 Pro","logical_cpus":14,"memory_total_bytes":68719476736,"memory_available_bytes":36077725286,"apple_silicon":true,"unified_memory":true,"disk_free_bytes":210507091148,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M5 Pro","memory_total_bytes":68719476736}]}}}`
	step2, stepTotal := 2, 4
	engTotal, modTotal := int64(17_920_000), int64(28_700_000_000)

	seedFull := func(page string, dark bool) (*viewState, func()) {
		s := readyState(page)
		s.themeMode = pick(dark, core.ThemeDark, core.ThemeLight)
		s.device = core.DeviceResponse{Snapshot: json.RawMessage(m5Snap)}
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		s.registry = core.Registry{
			Engines: []core.EngineAsset{
				{Name: "llama.cpp · PrismML · b12397", Family: "llama-cpp", Version: "prism-b12397", Distribution: "prismml", Backend: "metal", Managed: true, IsDefault: true, Path: "/engines/llama-prism"},
				{Name: "llama.cpp · b13722", Family: "llama-cpp", Version: "b13722", Backend: "metal", Managed: true, Path: "/engines/llama-b13722"},
				{Name: "Strata · v0.2.41", Family: "strata", Version: "v0.2.41", Backend: "metal", Managed: true, IsDefault: true, Path: "/engines/strata"},
				{Name: "oMLX · 0.8.9", Family: "omlx", Version: "0.8.9", Backend: "metal", Managed: true, IsDefault: true, Path: "/engines/omlx"},
				{Name: "Splash · 1.9.2", Family: "splash", Version: "1.9.2", Backend: "metal", Managed: true, IsDefault: true, Path: "/engines/splash"},
			},
			Models: []core.ModelAsset{
				{Name: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(15_687_000_000)), ContextLength: ptr(int64(131072)), Path: "/models/Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf"},
				{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-0.6B-Q8_0.gguf"},
			},
		}
		s.checks = eligibleChecks(s.registry.Engines...)
		s.nodes.snapshots = []core.NodeSnapshot{{
			Record:         core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, OS: "darwin", Arch: "arm64", HardwareSummary: "Apple M5 Pro · 64GB RAM"},
			Online:         true,
			DeviceSnapshot: s.device,
		}}
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		return s, view
	}

	s, view := seedFull("overview", false)
	s.downloads = []core.DownloadTask{
		{TaskId: "e-act-1", Kind: "engine", DisplayName: "llama.cpp · b13722", OutName: "llama.cpp-b13722", State: "downloading", Stage: "downloading", DownloadedBytes: 11_400_000, TotalBytes: &engTotal, BytesPerSecond: ptr(float64(8_200_000)), StartedAt: "2026-12-27T09:28:00Z"},
		{TaskId: "e-act-2", Kind: core.ManagedStrataInstallMode, DisplayName: "Strata · v0.2.41", OutName: "strata-v0.2.41", State: "downloading", Stage: "downloading_runtime", Step: &step2, StepTotal: &stepTotal, Percent: ptr(62.0), OverallPercent: ptr(48.0), Detail: ptr("Downloading strata-runtime-darwin-arm64.tar.gz"), StartedAt: "2026-12-27T09:28:10Z"},
		{TaskId: "e-done-1", Kind: "engine", DisplayName: "llama.cpp · prism-b12397-30256a2", OutName: "llama-prism", State: "done", DownloadedBytes: 12_630_000, TotalBytes: ptr(int64(12_630_000))},
		{TaskId: "e-done-2", Kind: "engine", DisplayName: "oMLX · 0.8.9", OutName: "omlx", State: "done"},
		{TaskId: "e-done-3", Kind: "polystrata", DisplayName: "PolyStrata · v0.2.20-poly.18", OutName: "polystrata", State: "done"},
		{TaskId: "e-done-4", Kind: "engine", DisplayName: "Splash · 1.9.2", OutName: "splash", State: "done", DownloadedBytes: 121_540_000, TotalBytes: ptr(int64(121_540_000))},
		{TaskId: "m-act-1", Kind: "model", DisplayName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", OutName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", State: "downloading", Stage: "downloading", DownloadedBytes: 14_350_000_000, TotalBytes: &modTotal, BytesPerSecond: ptr(float64(42_500_000)), StartedAt: "2026-12-27T09:25:00Z"},
		{TaskId: "m-done-1", Kind: "model", DisplayName: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", OutName: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", State: "done"},
	}

	tt := ui.NewTesterWith(view, 1440, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, tr("downloads.section.tasks"), "llama.cpp · b13722", "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf")
	requireNoTexts(t, tt, "PolyStrata · v0.2.20-poly.18", "Splash · 1.9.2")
	dumpVisualPNG(t, tt, "01_overview_clean_1440.png")

	s.selected = "engines"
	s.notify()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, tr("downloads.section.tasks"), "llama.cpp · b13722", "Strata · v0.2.41")
	requireNoTexts(t, tt, "PolyStrata · v0.2.20-poly.18")
	dumpVisualPNG(t, tt, "02_engines_downloading_1440.png")

	s.downloads[0].State = "done"
	s.downloads[1].State = "done"
	s.ingestDownloadStateEvent(s.downloads[1])
	s.ingestDownloadStateEvent(s.downloads[0])
	s.notify()
	advanceSettle(tt, time.Second)
	requireNoTexts(t, tt, tr("downloads.section.tasks"))
	requireTexts(t, tt, trf("notif.download.engine_done_ready.body", "target", trf("desktop.notif.download.target", "kind", tr("common.engine"), "name", "llama.cpp · b13722")))
	dumpVisualPNG(t, tt, "03_engines_after_done_toast_1440.png")

	s.clearNotifications(false)
	s.downloads = []core.DownloadTask{
		{TaskId: "e-fail-1", Kind: "engine_update", DisplayName: "mlx-lm · 0.31.1 -> 0.32.2", OutName: "mlx-lm", State: "failed", Stage: "installing_packages", Step: &step2, StepTotal: &stepTotal, Error: &core.ApiError{Code: "network_timeout", Message: "connection timed out"}},
		{TaskId: "e-cancel-1", Kind: core.ManagedStrataInstallMode, DisplayName: "Strata · v0.2.41", OutName: "strata-v0.2.41", State: "cancelled", Step: &step2, StepTotal: &stepTotal},
		{TaskId: "e-done-x", Kind: "engine", DisplayName: "Splash · 1.9.2", OutName: "splash", State: "done"},
	}
	s.notify()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, tr("downloads.section.tasks"), "mlx-lm · 0.31.1 -> 0.32.2", "Strata · v0.2.41")
	dumpVisualPNG(t, tt, "04_engines_failed_cancelled_1440.png")

	s.selected = "models"
	s.downloads = []core.DownloadTask{
		{TaskId: "e-act-3", Kind: "engine", DisplayName: "llama.cpp · b13722", OutName: "llama.cpp-b13722", State: "downloading", Stage: "downloading", DownloadedBytes: 11_400_000, TotalBytes: &engTotal, BytesPerSecond: ptr(float64(8_200_000))},
		{TaskId: "m-act-2", Kind: "model", DisplayName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", OutName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", SourceUrl: "https://huggingface.co/Qwen/Qwen4-35B-A3B-GGUF/blob/0123456789abcdef0123456789abcdef01234567/Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", State: "downloading", Stage: "downloading", DownloadedBytes: 14_350_000_000, TotalBytes: &modTotal, BytesPerSecond: ptr(float64(42_500_000))},
		{TaskId: "m-done-2", Kind: "model", DisplayName: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", OutName: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", State: "done"},
	}
	s.notify()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, tr("downloads.section.tasks"), "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", tr("downloads.banner.view_engines"))
	dumpVisualPNG(t, tt, "05_models_downloading_banner_1440.png")

	s.downloads[0].State = "done"
	s.downloads[1].State = "done"
	s.registry.Models = append(s.registry.Models, core.ModelAsset{Name: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", Format: "gguf", Available: true, SizeBytes: &modTotal, Path: "/models/Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf"})
	s.ingestDownloadStateEvent(s.downloads[1])
	s.notify()
	advanceSettle(tt, time.Second)
	requireNoTexts(t, tt, tr("downloads.section.tasks"))
	dumpVisualPNG(t, tt, "06_models_after_done_toast_1440.png")

	sDark, viewDark := seedFull("engines", true)
	sDark.downloads = []core.DownloadTask{
		{TaskId: "e-dark-1", Kind: "engine", DisplayName: "llama.cpp · b13722", OutName: "llama.cpp-b13722", State: "downloading", Stage: "downloading", DownloadedBytes: 11_400_000, TotalBytes: &engTotal, BytesPerSecond: ptr(float64(8_200_000))},
		{TaskId: "e-dark-done", Kind: "engine", DisplayName: "Splash · 1.9.2", OutName: "splash", State: "done"},
	}
	ttDark := ui.NewTesterWith(viewDark, 1440, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer ttDark.Close()
	ttDark.Frame()
	advanceSettle(ttDark, time.Second)
	dumpVisualPNG(t, ttDark, "07_engines_dark_1440.png")

	sCompact, viewCompact := seedFull("overview", false)
	sCompact.downloads = []core.DownloadTask{
		{TaskId: "e-cmp-done", Kind: "engine", DisplayName: "Splash · 1.9.2", OutName: "splash", State: "done"},
		{TaskId: "m-cmp-act", Kind: "model", DisplayName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", OutName: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf", State: "downloading", DownloadedBytes: 14_350_000_000, TotalBytes: &modTotal},
	}
	ttCompact := ui.NewTesterWith(viewCompact, 960, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer ttCompact.Close()
	ttCompact.Frame()
	advanceSettle(ttCompact, time.Second)
	requireTexts(t, ttCompact, tr("downloads.section.tasks"), "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS.gguf")
	requireNoTexts(t, ttCompact, "Splash · 1.9.2")
	dumpVisualPNG(t, ttCompact, "08_overview_compact_960.png")
}
