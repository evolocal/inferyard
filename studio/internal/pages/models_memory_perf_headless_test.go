package pages

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const testMac64G1p1Free = `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"cpu_model":"Apple M4 Max","memory_total_bytes":68719476736,"memory_available_bytes":1181116006,"disk_free_bytes":214748364800,"models_disk_free_bytes":214748364800,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4 Max","metal_supported":true}]}}}`

func TestCatalogRenderCacheEliminatesRepeatedWorkHeadless(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	s := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, testAppleSiliconSnapshot)
	s.markModelsTabManual(modelsTabDownloadable)

	tt := renderThemed(s.view, 1440, 2200)
	defer tt.Close()
	settleFrames(tt)

	cache := s.ensureCatalogRenderCache()
	launchMissBefore := cache.launchMisses.Load()
	hwHashMissBefore := cache.hwHashMisses.Load()
	filterMissBefore := cache.filterMisses.Load()
	statBefore := core.CatalogFingerprintStatCount()
	poolParseBefore := core.MemoryPoolParseCount()
	launchHitsBefore := cache.launchHits.Load()

	loopStart := time.Now()
	for range 5 {
		s.notify()
		settleFrames(tt)
	}
	loopElapsed := time.Since(loopStart)
	maxAllowedStats := int64(loopElapsed/catalogFingerprintStatInterval) + 1
	statDelta := core.CatalogFingerprintStatCount() - statBefore

	t2Assert(t, cache.launchMisses.Load() == launchMissBefore, "repeated renders must have 0 extra launch misses, got +%d", cache.launchMisses.Load()-launchMissBefore)
	t2Assert(t, cache.hwHashMisses.Load() == hwHashMissBefore, "repeated renders must have 0 extra hwHash misses, got +%d", cache.hwHashMisses.Load()-hwHashMissBefore)
	t2Assert(t, cache.filterMisses.Load() == filterMissBefore, "repeated renders must have 0 extra filter misses, got +%d", cache.filterMisses.Load()-filterMissBefore)
	t2Assert(t, statDelta <= maxAllowedStats, "repeated renders must stay within fingerprint throttle budget (<=%d in %v), got +%d", maxAllowedStats, loopElapsed, statDelta)
	t2Assert(t, core.MemoryPoolParseCount() == poolParseBefore, "repeated renders must have 0 extra LaunchMemoryPools parses, got +%d", core.MemoryPoolParseCount()-poolParseBefore)
	t2Assert(t, cache.launchHits.Load() > launchHitsBefore, "expected positive launch cache hits across repeated renders")

	s.device.Snapshot = json.RawMessage(testMac64G1p1Free)
	s.notify()
	settleFrames(tt)
	t2Assert(t, cache.launchMisses.Load() > launchMissBefore, "changing device memory snapshot must invalidate render cache")
	requireTexts(t, tt, tr("models.catalog.live_status.download_exceeds_live_free"))
}

func TestUnifiedMemoryLedgerDenominatorsAndDrawerConsistencyHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}

	t.Run("card_bar_never_mixes_48g_hardware_denominator_with_live_shortage", func(t *testing.T) {
		fit := mdlCatFit{
			Level:        catalog.FitOptimal,
			Backend:      "metal",
			MemUsedBytes: int64(83) * (1 << 30) / 10,
			MemCapBytes:  int64(48) << 30,
			MemRatio:     8.3 / 48.0,
		}
		assess := core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{
				Status: core.HardwareFitOptimal, Known: true, Fits: true, Pool: "unified",
				TotalGB: 64.0, CapGB: 48.0, EstimatedGB: 8.3,
			},
			Live: core.LiveLaunchability{
				Status: core.LiveLaunchExceedsLiveFree, Known: true,
				EstimatedGB: 8.3, LiveFreeGB: 1.1, ShortfallNowGB: 7.2,
			},
		}
		tt := renderThemed(func() {
			renderCatalogCardFitBar(fit, assess, false, nil)
		}, 420, 120)
		defer tt.Close()

		requireTexts(t, tt,
			tr("models.catalog.live_status.download_exceeds_live_free"),
			trf("models.catalog.mem_bar_live_short", "used", "8.3", "free", "1.1"),
			trf("models.catalog.hw_cap_caption", "cap", "48.0", "fit", hardwareFitLabel(core.HardwareFitOptimal)),
		)
		requireNoTexts(t, tt, trf("models.catalog.mem_bar", "used", "8.3", "cap", "48.0"))
	})

	t.Run("detail_drawer_deduplicates_warning_and_aligns_variant_row_badges", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, testMac64G1p1Free)
		s.markModelsTabManual(modelsTabDownloadable)
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		var targetFam mdlCatFam
		for _, fam := range snap.Families {
			if fam.BestVariant.DownloadBytes >= 3<<30 && fam.BestVariant.DownloadBytes <= 20<<30 {
				targetFam = fam
				break
			}
		}
		t2Assert(t, targetFam.ID != "", "expected mid-sized family in bundled catalog")
		s.mdlOpenDrawer("local", targetFam.ID, targetFam.BestVariant.ID)

		tt := renderThemed(s.view, 1440, 1800)
		defer tt.Close()

		joined := strings.Join(tt.Texts(), "\n")
		t2Assert(t, strings.Contains(joined, tr("models.catalog.live_status.download_exceeds_live_free")), "drawer should display live shortage status")
		t2Assert(t, !strings.Contains(joined, "启动前请先释放部分内存"), "drawer must not duplicate live_memory_hint alongside dual-layer badges")
		t2Assert(t, !strings.Contains(joined, tr("models.catalog.fit.optimal")), "variant rows must not show green hardware-optimal badge under live shortage")
		t2Assert(t, strings.Contains(joined, "当前可用 1.1 GiB"), "drawer memory bar should show live available denominator")
	})

	t.Run("spotlight_never_reports_bogus_hardware_headroom_when_live_short", func(t *testing.T) {
		s := newLOCA24TestState("overview", []core.EngineAsset{eng}, nil, testMac64G1p1Free)
		tt := renderThemed(s.view, 1440, 1800)
		defer tt.Close()

		joined := strings.Join(tt.Texts(), "\n")
		t2Assert(t, !strings.Contains(joined, "启动后还剩"), "spotlight must not claim fake headroom when live free is 1.1 GiB: %s", joined)
		t2Assert(t, !strings.Contains(joined, "启动前请先释放部分内存"), "spotlight must not duplicate live_memory_hint alongside dual-layer badges")
	})
}

func TestPresetContextStepDownAndRescueEscapeHatchHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	med := core.ModelAsset{
		Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(10) << 30), ContextLength: ptr(int64(131072)), Path: "/models/Qwen3-14B-Q4_K_M.gguf",
	}
	tiny := core.ModelAsset{
		Name: "Qwen3-1.7B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(1) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-1.7B-Q4_K_M.gguf",
	}

	t.Run("saved_64k_preset_steps_down_to_runnable_context_with_notice", func(t *testing.T) {
		snap11p8Free := `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":12670153523,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4 Max","metal_supported":true}]}}}`
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{med}, snap11p8Free)
		s.recentServices = []core.ServicePreset{{Model: med.Name, Engine: eng.Name, ContextSize: 65536}}

		s.openServiceParamsDrawerForModelEngine(med, eng.Name)
		t2Assert(t, s.serviceParams.contextStepDownNotice != "", "expected context step-down notice when 64K preset exceeds 11.8 GiB live free")

		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()
		requireTexts(t, tt, s.serviceParams.contextStepDownNotice)
		startBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.start_service"))
		t2Assert(t, !startBtn.Disabled, "Start button must be immediately enabled after stepping down preset context")
	})

	t.Run("rescue_card_keeps_force_launch_even_when_running_service_exists", func(t *testing.T) {
		snap8GFree := `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":8589934592,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4 Max","metal_supported":true}]}}}`
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{med, tiny}, snap8GFree)
		smallSvc := runningStandaloneSvc("svc-small", tiny.Name, eng.Name, "llama-cpp", 8192, 48857)
		smallSvc.EstimatedMemoryGB = 1.5
		s.managedServices = []core.EngineState{smallSvc}

		s.openServiceParamsDrawerForModelEngine(med, eng.Name)
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		stopLbl := trf("models.launch.rescue.stop_services", "gb", formatMemoryGiB(1.5))
		requireTexts(t, tt,
			tr("common.memory_status.exceeds_live_free"),
			stopLbl,
			tr("models.launch.rescue.force_launch"),
		)
		forceBtn := requireRole(t, tt, ui.RoleButton, tr("models.launch.rescue.force_launch"))
		t2Assert(t, !forceBtn.Disabled, "force-launch escape hatch must stay enabled alongside stop-services button")
	})
}

func TestFreshMemorySnapshotsAndSplashParityHeadless(t *testing.T) {
	t.Run("openServiceParamsDrawerForNew_sync_refreshes_memory_before_default_pick", func(t *testing.T) {
		var curFree atomic.Int64
		curFree.Store(int64(5) << 30)
		t.Cleanup(core.SetTestHostAvailableMemoryBytes(func() (int64, bool) { return curFree.Load(), true }))
		t1StubAppleDevice(t, 64, 32, nil)
		svc, _ := newTestService(t, core.UserSettings{})
		_ = svc.RefreshDevice()
		t1Poll(t, "initial device snapshot", func() bool {
			dev := svc.Device()
			return !dev.Refreshing && len(dev.Snapshot) > 0
		})

		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		med := core.ModelAsset{Name: "Med-14B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(10) << 30), Path: "/models/Med-14B-Q4_K_M.gguf"}
		small := core.ModelAsset{Name: "Small-2B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2) << 30), Path: "/models/Small-2B-Q4_K_M.gguf"}

		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{med, small}, string(svc.Device().Snapshot))
		s.service = svc
		s.model = med.Name
		s.openServiceParamsDrawerForNew()
		t2Assert(t, s.serviceParams.model == small.Name, "expected fresh 5 GiB live RAM to pick runnable %q over stale-preferred %q, got %q", small.Name, med.Name, s.serviceParams.model)

		curFree.Store(int64(28) << 30)
		s.modelCatalog.memoryRefreshedAt = time.Now().Add(-5 * time.Second)
		s.mdlOpenDrawer("local", "qwen3-0.6b", "model-qwen3-0.6b-q8")
		hw := s.localHardwareMemoryBudget(true)
		t2Assert(t, hw.SnapshotFreeGB >= 27.5, "expected mdlOpenDrawer to refresh live memory snapshot to ~28 GiB, got %.1f", hw.SnapshotFreeGB)
	})

	t.Run("splash_catalog_launch_estimate_matches_params_drawer", func(t *testing.T) {
		splashEng := core.EngineAsset{Name: "splash · 0.5.0", Family: "splash", Backend: "metal", Version: "0.5.0", Path: "/engines/splash"}
		sz := int64(20) << 30
		v := mdlCatVar{
			ID:                 "custom-splash-20g",
			Engine:             "splash",
			Format:             "gguf",
			Quantization:       "Q4_K_M",
			URL:                "https://huggingface.co/example/splash-20g/resolve/main/splash-20g.gguf",
			DownloadBytes:      sz,
			RecommendedContext: 131072,
			Fit:                mdlCatFit{Level: catalog.FitOptimal, Backend: "metal"},
		}
		fam := mdlCatFam{ID: "splash-20g", Title: "Splash-20G", Architecture: "qwen3", BestVariant: v, Variants: []mdlCatVar{v}}
		m := core.ModelAsset{
			Name: "splash-20g.gguf", Format: "gguf", Available: true, SizeBytes: &sz,
			ContextLength: ptr(int64(131072)), Path: "/models/splash-20g.gguf", SourceURL: v.URL,
		}
		s := newLOCA24TestState("models", []core.EngineAsset{splashEng}, []core.ModelAsset{m}, testAppleSiliconSnapshot)
		plan := s.catalogLaunchFor(fam, v)
		b, _, kvGB := s.estimateLocalMemoryBudgetWithFactor(m.Name, splashEng.Name, 131072, nil, core.ExtraArgsKVFactor("splash", nil))
		t2Assert(t, kvGB <= 1.0+1e-6, "expected splash KV <= 1.0 GiB, got %.2f", kvGB)
		t2Assert(t, plan.assess.Live.EstimatedGB == b.EstimatedGB, "catalog splash estimate %.2f GiB != params drawer %.2f GiB", plan.assess.Live.EstimatedGB, b.EstimatedGB)
	})
}

func TestModelCardLongFilenameTwoLineReadabilityHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	longName := "Qwen3.5-35B-A3B-Uncensored-HauhauCS-Aggressive-Q4_K_M.gguf"
	shortName := "Qwen3-4B-Q4_K_M.gguf"
	longMod := core.ModelAsset{Name: longName, Format: "gguf", Available: true, SizeBytes: ptr(int64(20) << 30), Path: "/models/" + longName}
	shortMod := core.ModelAsset{Name: shortName, Format: "gguf", Available: true, SizeBytes: ptr(int64(3) << 30), Path: "/models/" + shortName}

	sLong := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{longMod, longMod}, testAppleSiliconSnapshot)
	sLong.registry.Models[1].Name = longName + "-b"
	sLong.registry.Models[1].Path = "/models/" + longName + "-b"
	sLong.markModelsTabManual(modelsTabInstalled)
	ttLong := renderThemed(sLong.view, 1190, 1200)
	defer ttLong.Close()

	sShort := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{shortMod, shortMod}, testAppleSiliconSnapshot)
	sShort.registry.Models[1].Name = "Qwen3-8B-Q4_K_M.gguf"
	sShort.registry.Models[1].Path = "/models/Qwen3-8B-Q4_K_M.gguf"
	sShort.markModelsTabManual(modelsTabInstalled)
	ttShort := renderThemed(sShort.view, 1190, 1200)
	defer ttShort.Close()

	longCard := requireRole(t, ttLong, ui.RoleGroup, longName).Bounds
	shortCard := requireRole(t, ttShort, ui.RoleGroup, shortName).Bounds
	t2Assert(t, longCard.H > shortCard.H+10, "long installed model filename should wrap to 2 lines instead of single-line middle truncation: longH=%.1f shortH=%.1f", longCard.H, shortCard.H)
	requireTexts(t, ttLong, "35B-A3B", "Q4_K_M")

	longCatTitle := "Qwen3.5-35B-A3B-Uncensored-HauhauCS-Aggressive-Instruct"
	shortCatTitle := "Qwen3-4B"
	mkFam := func(id, title string) mdlCatFam {
		v := mdlCatVar{
			ID: "v-" + id, Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M",
			URL:           "https://huggingface.co/example/" + id + "/resolve/main/" + id + ".gguf",
			DownloadBytes: 4 << 30, Fit: mdlCatFit{Level: catalog.FitOptimal, Backend: "metal"},
		}
		return mdlCatFam{
			ID: id, Title: title, Publisher: "DemoOrg", Params: "35B-A3B", Architecture: "qwen35moe",
			CurationTier: "verified", BestVariant: v, Variants: []mdlCatVar{v},
		}
	}
	sCatLong := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, testAppleSiliconSnapshot)
	sCatLong.ensureModelCatalogUI().snapshots["local"] = mdlCatSnap{Families: []mdlCatFam{mkFam("long1", longCatTitle), mkFam("long2", longCatTitle+"-2")}}
	sCatLong.ensureModelCatalogUI().snapshotHashes["local"] = ""
	sCatLong.markModelsTabManual(modelsTabDownloadable)
	ttCatLong := renderThemed(sCatLong.view, 1190, 1200)
	defer ttCatLong.Close()

	sCatShort := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, testAppleSiliconSnapshot)
	sCatShort.ensureModelCatalogUI().snapshots["local"] = mdlCatSnap{Families: []mdlCatFam{mkFam("short1", shortCatTitle), mkFam("short2", "Qwen3-8B")}}
	sCatShort.ensureModelCatalogUI().snapshotHashes["local"] = ""
	sCatShort.markModelsTabManual(modelsTabDownloadable)
	ttCatShort := renderThemed(sCatShort.view, 1190, 1200)
	defer ttCatShort.Close()

	longCatRect := requireFind(t, ttCatLong, longCatTitle)
	shortCatRect := requireFind(t, ttCatShort, shortCatTitle)
	t2Assert(t, longCatRect.H > shortCatRect.H+10, "long catalog title should wrap to 2 lines instead of single-line middle truncation: longH=%.1f shortH=%.1f", longCatRect.H, shortCatRect.H)
}
