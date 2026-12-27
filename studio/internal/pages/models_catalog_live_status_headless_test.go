package pages

import (
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func TestCatalogLiveStatusBadgesAndBudgetTooltipHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("installed_vs_uninstalled_status_badges", func(t *testing.T) {
		cases := []struct {
			status    core.LiveLaunchabilityStatus
			installed bool
			wantKey   string
			wantKind  design.StateKind
		}{
			{core.LiveLaunchRunnableNow, true, "common.memory_status.runnable_now", design.StateSuccess},
			{core.LiveLaunchRunnableNow, false, "models.catalog.live_status.download_runnable_now", design.StateSuccess},
			{core.LiveLaunchRunnableAfterStop, true, "common.memory_status.runnable_after_stop", design.StateWarning},
			{core.LiveLaunchRunnableAfterStop, false, "models.catalog.live_status.download_runnable_after_stop", design.StateWarning},
			{core.LiveLaunchExceedsLiveFree, false, "models.catalog.live_status.download_exceeds_live_free", design.StateWarning},
			{core.LiveLaunchExceedsHardwareBudget, false, "models.catalog.live_status.download_exceeds_hardware_budget", design.StateDanger},
		}
		for _, tc := range cases {
			got, kind := catalogLiveLaunchStatusBadgeSpec(tc.status, tc.installed)
			t2Assert(t, got == tr(tc.wantKey) && kind == tc.wantKind, "status=%s installed=%v got (%q,%d) want (%q,%d)", tc.status, tc.installed, got, kind, tr(tc.wantKey), tc.wantKind)
		}
	})

	t.Run("card_badges_and_budget_tooltip_explain_reserved_headroom", func(t *testing.T) {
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
				Status: core.LiveLaunchRunnableNow, Known: true,
				EstimatedGB: 8.3, LiveFreeGB: 31.1,
			},
			Budget: core.ServiceMemoryBudget{TotalGB: 64.0, Known: true},
		}
		ttInstalled := renderThemed(func() {
			renderCatalogCardFitBar(fit, assess, true, nil)
		}, 420, 120)
		defer ttInstalled.Close()
		requireTexts(t, ttInstalled, tr("common.memory_status.runnable_now"))
		requireNoTexts(t, ttInstalled, tr("models.catalog.live_status.download_runnable_now"))

		ttUninstalled := renderThemed(func() {
			renderCatalogCardFitBar(fit, assess, false, nil)
		}, 420, 120)
		defer ttUninstalled.Close()
		requireTexts(t, ttUninstalled,
			tr("models.catalog.live_status.download_runnable_now"),
			trf("models.catalog.hw_cap_caption", "cap", "48.0", "fit", hardwareFitLabel(core.HardwareFitOptimal)),
		)
		requireNoTexts(t, ttUninstalled, tr("common.memory_status.runnable_now"))

		hasMem, _, tip, _, _, hwCap, hwTip := catalogMemoryBarSpec(fit, assess)
		budgetNote := trf("models.catalog.budget_explain", "total", "64.0", "cap", "48.0")
		t2Assert(t, hasMem && hwCap != "" && strings.Contains(tip, budgetNote) && strings.Contains(hwTip, budgetNote),
			"budget explanation missing from tooltip: tip=%q hwTip=%q want=%q", tip, hwTip, budgetNote)

		noBudget := assess
		noBudget.Budget = core.ServiceMemoryBudget{TotalGB: 48.0, Known: true}
		_, _, plainTip, _, _, _, _ := catalogMemoryBarSpec(fit, noBudget)
		t2Assert(t, !strings.Contains(plainTip, "64.0"), "no budget explanation expected when total equals cap: %q", plainTip)

		overFit := mdlCatFit{
			Level:        catalog.FitIncompatible,
			ReasonCode:   "launch_memory",
			MemUsedBytes: int64(54) << 30,
			MemCapBytes:  int64(48) << 30,
			MemRatio:     1,
		}
		overAssess := core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{
				Status: core.HardwareFitExceeds, Known: true, Fits: false, Pool: "unified",
				TotalGB: 64.0, CapGB: 48.0, EstimatedGB: 54.0,
			},
			Live:   core.LiveLaunchability{Status: core.LiveLaunchExceedsHardwareBudget, Known: true, EstimatedGB: 54.0},
			Budget: core.ServiceMemoryBudget{TotalGB: 64.0, Known: true},
		}
		ttOver := renderThemed(func() {
			renderCatalogCardFitBar(overFit, overAssess, false, nil)
		}, 420, 120)
		defer ttOver.Close()
		requireTexts(t, ttOver,
			tr("models.catalog.live_status.download_exceeds_hardware_budget"),
			trf("models.catalog.hw_cap_caption", "cap", "48.0", "fit", hardwareFitLabel(core.HardwareFitExceeds)),
		)
		_, _, overTip, _, _, _, overHwTip := catalogMemoryBarSpec(overFit, overAssess)
		t2Assert(t, strings.Contains(overTip, budgetNote) && strings.Contains(overHwTip, budgetNote),
			"over-budget tooltip missing explanation: tip=%q hwTip=%q want=%q", overTip, overHwTip, budgetNote)
	})

	t.Run("drawer_shows_not_installed_catalog_badge", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, testM5Pro64GHealthyDisk)
		s.markModelsTabManual(modelsTabDownloadable)
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		t2Assert(t, len(snap.Families) > 0, "expected bundled catalog families")
		fam := snap.Families[0]
		s.mdlOpenDrawer("local", fam.ID, fam.BestVariant.ID)
		tt := renderThemed(s.view, 1440, 1800)
		defer tt.Close()
		requireTexts(t, tt, tr("models.catalog.drawer.not_installed_badge"), tr("models.catalog.live_status.download_runnable_now"))
		requireNoTexts(t, tt, tr("common.memory_status.runnable_now"))
	})
}

func TestModelsTabSwitchClosesCatalogAndInstalledDrawersHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	installed := core.ModelAsset{
		Name: "Installed-Demo-Q4.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(4 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Installed-Demo-Q4.gguf",
	}
	s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{installed}, testM5Pro64GHealthyDisk)
	s.markModelsTabManual(modelsTabDownloadable)
	tt := renderThemed(s.view, 1280, 1800)
	defer tt.Close()

	snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
	fam, found := mdlCatFam{}, false
	for _, f := range snap.Families {
		if p := s.catalogLaunchFor(f, f.BestVariant); !p.installed {
			fam, found = f, true
			break
		}
	}
	t2Assert(t, found, "expected an uninstalled catalog family")

	s.mdlOpenDrawer("local", fam.ID, fam.BestVariant.ID)
	settleFrames(tt)
	t2Assert(t, s.modelCatalog.drawerOpen, "catalog drawer should open for uninstalled variant")
	requireTexts(t, tt, tr("models.catalog.drawer.not_installed_badge"))

	s.markModelsTabManual(modelsTabInstalled)
	s.notify()
	settleFrames(tt)
	t2Assert(t, s.modelsTab == modelsTabInstalled && !s.modelCatalog.drawerOpen, "switching to Installed must close catalog detail drawer")
	requireNoTexts(t, tt, tr("models.catalog.drawer.not_installed_badge"))

	s.standalone.drawerOpen, s.standalone.modelName = true, installed.Name
	s.notify()
	settleFrames(tt)
	t2Assert(t, s.standalone.drawerOpen, "installed model drawer should open")
	s.markModelsTabManual(modelsTabDownloadable)
	s.notify()
	settleFrames(tt)
	t2Assert(t, s.modelsTab == modelsTabDownloadable && !s.standalone.drawerOpen, "switching tab must close installed model drawer")

	s.modelCatalog.drawerOpen = true
	s.downloadsUI = &downloadsUIState{modelDrawerOpen: true}
	s.markModelsTabManual(modelsTabDownloadable)
	t2Assert(t, s.modelCatalog.drawerOpen && s.downloadsUI.modelDrawerOpen, "re-selecting the same tab must keep drawers open")
	s.markModelsTabManual(modelsTabInstalled)
	t2Assert(t, !s.modelCatalog.drawerOpen && !s.downloadsUI.modelDrawerOpen, "switching tab must close catalog and download model drawers")
}
