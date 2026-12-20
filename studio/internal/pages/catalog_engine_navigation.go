package pages

import (
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type modelsReturnTarget struct {
	page                string
	labelKey            string
	nodeID              string
	reopenServiceDrawer bool
}

func normalizeCatalogEngineFamily(family string) string {
	fam := strings.TrimSpace(family)
	if _, ok := engineFamilyTitles[fam]; ok {
		return fam
	}
	if fam != "" {
		if norm := core.EngineFamilyKey(fam, ""); norm != "" {
			if _, ok := engineFamilyTitles[norm]; ok {
				return norm
			}
		}
	}
	return ""
}

func (s *viewState) engineCatalogFamilyFor(eng core.EngineAsset, localOnly bool) string {
	if localOnly {
		eng = s.localEngineAssetForCompat(eng)
	} else {
		eng = s.engineAssetForCompat(eng)
	}
	if fam := normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)); fam != "" {
		return fam
	}
	if strings.TrimSpace(eng.Family) == "" && eng.Kind != "local_installation" {
		return "llama-cpp"
	}
	return ""
}

func (s *viewState) engineCatalogFamily(eng core.EngineAsset) string {
	return s.engineCatalogFamilyFor(eng, false)
}

func (s *viewState) resolveEngineCatalogFilter(engineName string) (family, resolvedName string) {
	name := strings.TrimSpace(engineName)
	if name == "" {
		return "all", ""
	}
	if eng, ok := s.findEngineAsset(name); ok {
		if fam := s.engineCatalogFamily(eng); fam != "" {
			return fam, eng.Name
		}
		return "all", ""
	}
	if fam := normalizeCatalogEngineFamily(name); fam != "" {
		return fam, ""
	}
	return "all", ""
}

func (s *viewState) clearModelsReturn() {
	s.modelsReturn = nil
}

func (s *viewState) modelsReturnToBenchmark() *modelsReturnTarget {
	return &modelsReturnTarget{
		page:     "benchmarks",
		labelKey: "models.back.benchmarks",
		nodeID:   s.activeNodeID(),
	}
}

func (s *viewState) modelsReturnToServiceDrawer() *modelsReturnTarget {
	return &modelsReturnTarget{
		page:                "services",
		labelKey:            "models.back.services",
		nodeID:              s.activeNodeID(),
		reopenServiceDrawer: true,
	}
}

func (s *viewState) browseModelsForEngine(engineName string, ret *modelsReturnTarget) {
	family, resolvedName := s.resolveEngineCatalogFilter(engineName)
	s.browseModels(family, resolvedName)
	if ret != nil {
		cp := *ret
		s.modelsReturn = &cp
	}
}

func (s *viewState) modelsBackAction() (string, func()) {
	ret := s.modelsReturn
	if ret == nil || ret.nodeID != s.activeNodeID() {
		return "", nil
	}
	target := *ret
	return tr(target.labelKey), func() {
		s.modelsReturn = nil
		switch target.page {
		case "benchmarks":
			s.benchFlowOpen = true
			s.navigateToNow("benchmarks", "")
		case "services":
			s.navigateToNow("services", "")
			if target.reopenServiceDrawer {
				s.serviceParams.open = true
			}
		}
	}
}

func (s *viewState) renderDownloadCompatibleModelsButton(engineName string, ret *modelsReturnTarget) {
	sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("downloads.action.download_compatible_models")).
		OnClick(func() {
			s.browseModelsForEngine(engineName, ret)
			s.notify()
		})
}

func (s *viewState) speedConfigNoticeAction(reason string) func() {
	if reason == l10n.TR("dashboard.candidate.no_compatible_models_hint") && s.engine != "" && len(s.compatibleModelsForSelectedEngine()) == 0 {
		return func() {
			s.renderDownloadCompatibleModelsButton(s.engine, s.modelsReturnToBenchmark())
		}
	}
	if engineLocked(s.engineState.State) {
		return func() {
			s.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{
				kind: destructiveStopEngine, label: tr("speed.stop_engine.label"), confirmLabel: tr("speed.stop_engine.confirm"),
				prompt: tr("speed.stop_engine.prompt"), disabled: s.busy || s.engineState.State == "stopping",
			}, func() {
				s.stopEngine()
				s.notify()
			})
		}
	}
	return nil
}

func (s *viewState) sweepMissingCompatibleModels(reason string) bool {
	return s.sweepState().mode != sweepModeCombo &&
		reason == l10n.TR("dashboard.candidate.no_compatible_models_hint") &&
		s.engine != "" &&
		len(s.compatibleModelsForSelectedEngine()) == 0
}

func (s *viewState) renderSweepStartReasonBanner(show bool, reason string) {
	var actions func()
	if show && s.sweepMissingCompatibleModels(reason) {
		actions = func() {
			s.renderDownloadCompatibleModelsButton(s.engine, s.modelsReturnToBenchmark())
		}
	}
	collapseReveal("sweep-start-reason", show, 0, func() {
		noticeBanner(noticeBannerOptions{
			Key: "sweep-start-reason-notice", Kind: design.StateWarning, Size: bannerCompact,
			Message: reason, Actions: actions, NoTransition: true,
		})
	})
}

func (s *viewState) renderRemoteBenchmarkMissingAssetsCard(reg core.Registry) {
	modelOpts := remoteBenchmarkModelOptions(reg)
	action := func() {
		primaryButton(tr("overview.action.view_recommendations")).OnClick(func() {
			s.navigateTo("overview", "")
			s.notify()
		})
	}
	if len(reg.Engines) > 0 && len(modelOpts) == 0 {
		targetEngine := ""
		if s.engine != "" {
			if _, found := s.findEngineAsset(s.engine); found {
				targetEngine = s.engine
			}
		}
		if targetEngine == "" && len(reg.Engines) == 1 {
			targetEngine = reg.Engines[0].Name
		}
		labelKey := pick(targetEngine != "", "downloads.action.download_compatible_models", "common.action.download_model")
		action = func() {
			leadingIconButton(design.ButtonPrimary, remixicon.Download, tr(labelKey)).OnClick(func() {
				s.browseModelsForEngine(targetEngine, s.modelsReturnToBenchmark())
				s.notify()
			})
		}
	}
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.Box, Title: tr("dashboard.assets.missing_title"),
		Description: tr("dashboard.assets.missing_body"), Surface: emptyCard,
		Action: action,
	})
}
