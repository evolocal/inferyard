package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
)

const testM5Pro64GLowFreeRAMAndDisk = `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"cpu_model":"Apple M5 Pro","memory_total_bytes":68719476736,"memory_available_bytes":21474836480,"disk_free_bytes":26843545600,"models_disk_free_bytes":26843545600,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M5 Pro","metal_supported":true}]}}}`
const testM5Pro64GHealthyDisk = `{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"cpu_model":"Apple M5 Pro","memory_total_bytes":68719476736,"memory_available_bytes":33285996544,"disk_free_bytes":64424509440,"models_disk_free_bytes":64424509440,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M5 Pro","metal_supported":true}]}}}`

func TestLOCA27FamilyInstalledDiskExemptSteadyStateAndSiblingConfirm(t *testing.T) {
	mlxEng := core.EngineAsset{
		Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal",
		Version: "0.32.2", MLXVLMVersion: "0.8.4", Path: "/engines/mlx-lm",
	}
	ad2Entry, ok2 := core.CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-2bit")
	ad3Entry, ok3 := core.CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-3bit")
	t2Assert(t, ok2 && ok3, "expected qwen4 uncensored AD-2bit and AD-3bit in catalog")

	ad2Model := core.ModelAsset{
		Name: "Qwen4-35B-A3B-Uncensored-MLX-AD-2bit", Format: "directory",
		QuantFormat: "mlx", Architecture: "qwen4_moe", Available: true,
		SizeBytes: ptr(ad2Entry.Bytes), Path: "/models/Qwen4-35B-A3B-Uncensored-MLX-AD-2bit",
		SourceURL: ad2Entry.URL,
	}
	ad3Model := core.ModelAsset{
		Name: "Qwen4-35B-A3B-Uncensored-MLX-AD-3bit", Format: "directory",
		QuantFormat: "mlx", Architecture: "qwen4_moe", Available: true,
		SizeBytes: ptr(ad3Entry.Bytes), Path: "/models/Qwen4-35B-A3B-Uncensored-MLX-AD-3bit",
		SourceURL: ad3Entry.URL,
	}

	t.Run("installed_variant_exempts_disk_gate_and_uses_steady_state_fit_with_live_hint", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad3Model}, testM5Pro64GLowFreeRAMAndDisk)
		s.checks = eligibleChecks(mlxEng)
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		fam, found := findCatalogFamily(snap.Families, "qwen4-35b-a3b-uncensored")
		t2Assert(t, found, "expected qwen4-35b-a3b-uncensored family")
		var v3 mdlCatVar
		for _, v := range fam.Variants {
			if v.ID == ad3Entry.ID {
				v3 = v
				break
			}
		}
		t2Assert(t, v3.ID != "", "expected AD-3bit variant")
		// Raw hardware fit on 25 GiB free disk is insufficient_disk, but installed launch plan recovers runtime fit.
		t2Assert(t, v3.Fit.Level == catalog.FitIncompatible && v3.Fit.ReasonCode == "insufficient_disk", "uninstalled snapshot should report insufficient_disk, got %+v", v3.Fit)

		plan := s.catalogLaunchFor(fam, v3)
		t2Assert(t, plan.installed && plan.ready, "AD-3bit should be detected as installed and ready")
		t2Assert(t, plan.fit.Level != catalog.FitIncompatible, "installed AD-3bit must exempt min_disk gate and use steady-state cap, got %+v", plan.fit)
		t2Assert(t, plan.canLaunch(), "installed AD-3bit should remain launchable")
		t2Assert(t, plan.liveBudget.Known && !plan.liveBudget.Enough, "20 GiB transient free RAM should surface live memory hint without making steady-state fit incompatible, got %+v", plan.liveBudget)
	})

	t.Run("plan_b_spotlight_family_card_and_drawer_show_installed_sibling_and_deltas", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad2Model}, testM5Pro64GHealthyDisk)
		s.checks = eligibleChecks(mlxEng)
		s.markModelsTabManual(modelsTabDownloadable)
		s.modelCatalog.engineFilter = "mlx-lm"

		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()

		// Primary spotlight card for mlx-lm recommends higher-quantization variant of qwen4-35b-a3b-uncensored (Plan B).
		requireTexts(t, tt,
			tr("models.catalog.spot.sibling_upgrade_badge"),
			"AD-2bit",
		)

		// Switch to all engines where qwen4-35b-a3b-uncensored is rendered in the catalog family grid card.
		s.modelCatalog.engineFilter = "all"
		s.modelLibrary.catalogQuery = "Uncensored"
		settleFrames(tt)
		requireTexts(t, tt,
			trf("models.catalog.installed_sibling_badge", "quant", "AD-2bit"),
		)

		// Open family drawer and verify installed badge + comparison strip appear.
		s.mdlOpenDrawer("local", "qwen4-35b-a3b-uncensored", ad3Entry.ID)
		settleFrames(tt)
		requireTexts(t, tt,
			tr("downloads.badge.installed"),
			trf("models.catalog.delta.quality_up", "diff", 10),
			trf("models.catalog.delta.extra_disk", "size", catalogHumanSize(ad3Entry.Bytes)),
		)
	})

	t.Run("sibling_download_confirm_blocks_silent_download_and_proceeds_on_confirm", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad2Model}, testM5Pro64GHealthyDisk)
		s.checks = eligibleChecks(mlxEng)
		s.registry.DiskFreeBytes = ptr(int64(34 * catalog.GiB))
		updates := t2BindRefresh(s, nil)
		modelCalls := 0
		s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createModelDownload: func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError) {
				modelCalls++
				return core.DownloadTask{TaskId: "dl-ad3", Kind: "model", State: "downloading"}, nil
			},
		}

		intent := localCatalogEntryDownloadIntent(ad3Entry, core.DownloadSourceHuggingFace, ad3Entry.URL)
		plan := s.resolveModelDownloadPlan(intent)
		t2Assert(t, plan.Kind == modelDownloadSiblingExists && plan.Sibling != nil, "expected modelDownloadSiblingExists when AD-2bit already installed, got %+v", plan)
		t2Assert(t, plan.Sibling.ExtraDiskBytes == ad3Entry.Bytes, "unexpected extra disk bytes: %d", plan.Sibling.ExtraDiskBytes)

		s.requestModelDownload(intent)
		t2Assert(t, s.pendingModelDownload != nil && modelCalls == 0, "download must wait for user confirmation instead of starting silently")

		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()
		requireTexts(t, tt,
			tr("downloads.confirm.title.sibling_exists"),
			tr("downloads.confirm.action.download_alongside"),
			"AD-2bit",
			"AD-3bit",
			trf("models.catalog.delta.quality_up", "diff", 10),
		)

		click(t, tt, tr("downloads.confirm.action.download_alongside"))
		drainNodeUpdates(t, updates, "sibling-confirm", func() bool { return !s.busy })
		t2Assert(t, modelCalls == 1 && s.pendingModelDownload == nil, "confirming alongside download must enqueue once, got calls=%d", modelCalls)
	})

	t.Run("recommended_tab_shows_local_baseline_selector_and_respects_comparability", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad2Model}, testM5Pro64GHealthyDisk)
		s.checks = eligibleChecks(mlxEng)
		s.markModelsTabManual(modelsTabRecommended)

		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()
		requireTexts(t, tt, tr("models.catalog.baseline.label"), "AD-2bit")

		// Comparability guard: differing suite or reasoning mode must NOT compute a bogus quality delta,
		// and differing reference hardware must NOT compute a bogus speed delta.
		mkVar := func(suite, mode, hw string, passed int, tps float64) mdlCatVar {
			m := "decode_tps"
			return mdlCatVar{
				ID: "v", Quantization: "Q4", DownloadBytes: 10 * catalog.GiB, RecommendedContext: 8192,
				Evidence: &catalog.RawEvidence{
					Suite: suite, ReasoningMode: mode, HardwareLabel: hw,
					Passed: ptr(passed), Total: ptr(120), SpeedMetric: &m, SpeedTPS: ptr(tps),
				},
			}
		}
		base := catalogInstalledVariant{
			family:  mdlCatFam{ID: "fam-a", Title: "Fam A"},
			variant: mkVar("zh-core", "on", "Apple M5 Pro", 105, 50.0),
			plan:    catalogLaunch{installed: true},
		}
		same := computeCatalogVariantDelta(base, mdlCatFam{ID: "fam-b", Title: "Fam B"}, mkVar("zh-core", "on", "Apple M5 Pro", 115, 56.5), catalogLaunch{ready: true})
		t2Assert(t, same.hasQualityDelta && same.passedDelta == 10 && same.hasSpeedDelta && same.speedDeltaTPS == 6.5, "comparable delta mismatch: %+v", same)

		diffSuite := computeCatalogVariantDelta(base, mdlCatFam{ID: "fam-b", Title: "Fam B"}, mkVar("zh-smoke", "on", "Apple M5 Pro", 24, 56.5), catalogLaunch{})
		t2Assert(t, !diffSuite.hasQualityDelta, "differing suite must not produce quality delta")

		diffHW := computeCatalogVariantDelta(base, mdlCatFam{ID: "fam-b", Title: "Fam B"}, mkVar("zh-core", "on", "RTX 5090", 115, 120.0), catalogLaunch{})
		t2Assert(t, diffHW.hasQualityDelta && !diffHW.hasSpeedDelta, "differing hardware must not produce speed delta: %+v", diffHW)

		_ = json.RawMessage{}
	})

	t.Run("custom_tree_main_url_triggers_sibling_confirm_and_preserves_original_url", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad2Model}, testM5Pro64GHealthyDisk)
		s.checks = eligibleChecks(mlxEng)
		updates := t2BindRefresh(s, nil)
		gotURL := ""
		s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createModelDownload: func(_ context.Context, req core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
				gotURL = req.SourceUrl
				return core.DownloadTask{TaskId: "dl-custom-ad3", Kind: "model", State: "downloading"}, nil
			},
		}
		mainURL := strings.Split(ad3Entry.URL, "/tree/")[0] + "/tree/main"
		s.requestModelDownload(localCustomModelDownloadIntent(mainURL, "", nil))
		t2Assert(t, s.pendingModelDownload != nil && s.pendingModelDownload.plan.Kind == modelDownloadSiblingExists && gotURL == "", "custom /tree/main URL must trigger sibling confirm")

		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()
		click(t, tt, tr("downloads.confirm.action.download_alongside"))
		drainNodeUpdates(t, updates, "custom-sibling-confirm", func() bool { return !s.busy })
		t2Assert(t, gotURL == mainURL, "confirmed download must preserve original URL %q, got %q", mainURL, gotURL)
	})

	t.Run("calibrated_ad6_launch_drawer_agrees_with_catalog_budget", func(t *testing.T) {
		ad6Entry, ok6 := core.CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-6bit")
		t2Assert(t, ok6, "expected AD-6bit in catalog")
		ad6Model := core.ModelAsset{
			Name: ad6Entry.ID, Format: "directory", QuantFormat: "mlx", Architecture: "qwen4_moe",
			Available: true, SizeBytes: ptr(ad6Entry.Bytes), Path: "/models/" + ad6Entry.ID, SourceURL: ad6Entry.URL,
		}
		hwHighFree := strings.Replace(testM5Pro64GHealthyDisk, "33285996544", "55834574848", 1)
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad6Model}, hwHighFree)
		s.checks = eligibleChecks(mlxEng)
		fam, found := findCatalogFamily(s.modelCatalogSnapshotFor("local", s.device.Snapshot).Families, "qwen4-35b-a3b-uncensored")
		t2Assert(t, found, "expected family")
		var v6 mdlCatVar
		for _, v := range fam.Variants {
			if v.ID == ad6Entry.ID {
				v6 = v
				break
			}
		}
		p := s.catalogLaunchFor(fam, v6)
		t2Assert(t, p.canLaunch() && p.liveBudget.Enough, "expected catalog AD-6bit launchable")
		s.launchStarterPair(p.opt, ad6Model, mlxEng, true)
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()
		startBtn, okStart := tt.AccessNamed(tr("common.action.start_service"))
		t2Assert(t, okStart && !startBtn.Disabled, "start button must stay enabled for calibrated AD-6bit")
	})

	t.Run("engine_filter_keeps_cross_engine_installed_sibling_markers", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ad2Model}, testM5Pro64GHealthyDisk)
		s.checks = eligibleChecks(mlxEng)
		s.markModelsTabManual(modelsTabDownloadable)
		s.modelCatalog.engineFilter = "llama-cpp"
		s.modelLibrary.catalogQuery = "Uncensored"

		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()
		requireTexts(t, tt, trf("models.catalog.installed_sibling_badge", "quant", "AD-2bit"))

		c, _ := s.filterCatalogFamilies(s.modelCatalogSnapshotFor("local", s.device.Snapshot).Families, &s.modelCatalog, "uncensored", "en")
		fam, ok := findCatalogFamily(c, "qwen4-35b-a3b-uncensored")
		t2Assert(t, ok, "expected filtered family")
		s.mdlOpenDrawer("local", fam.ID, fam.BestVariant.ID)
		settleFrames(tt)
		requireTexts(t, tt, "AD-2bit")
	})
}
