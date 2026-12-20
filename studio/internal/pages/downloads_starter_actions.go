package pages

import (
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func (s *viewState) renderStarterInstalledCTAs(chosen starterOption) {
	svc, running := s.findRunningStarterService(chosen)
	s.renderInstalledServiceActions(svc, running, func(configure bool) {
		s.launchStarterOption(chosen, configure)
		s.notify()
	})
}

func (s *viewState) renderInstalledServiceActions(svc core.EngineState, running bool, launch func(bool)) {
	if running {
		if usageURL, ok := serviceLocalURL(svc); ok {
			morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, tr("common.usage_examples")).OnClick(func() {
				s.openServiceUsageDrawer(usageURL, s.serviceModelTitle(svc), serviceEngineTitle(svc))
				s.notify()
			})
		}
		morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.view_service")).OnClick(func() {
			s.navigateTo("services", "")
			s.notify()
		})
		return
	}
	canStart := !s.busy && (!s.remoteView() || s.activeNodeOnline())
	morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, tr("overview.rec.action.configure_run")).Disabled(!canStart).OnClick(func() {
		launch(true)
		s.notify()
	})
	morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.run_now")).Disabled(!canStart).OnClick(func() {
		launch(false)
		s.notify()
	})
}

func (s *viewState) starterContext(opt starterOption, model core.ModelAsset) int64 {
	ctxSize := opt.RecommendedContext
	if ctxSize <= 0 {
		ctxSize = s.recommendedStandaloneContext(model)
	}
	if ctxSize <= 0 {
		ctxSize = 8192
	}
	if model.ContextLength != nil && *model.ContextLength > 0 && ctxSize > *model.ContextLength {
		ctxSize = *model.ContextLength
	}
	return ctxSize
}

func (s *viewState) launchStarterPair(opt starterOption, model core.ModelAsset, eng core.EngineAsset, configure bool) {
	ctxSize := s.starterContext(opt, model)
	extraArgs := append([]string(nil), opt.RecommendedArgs...)
	if configure {
		s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: model.Name, Engine: eng.Name, ContextSize: ctxSize, ExtraArgs: extraArgs})
		return
	}
	s.launchOrRestartService(core.StandaloneStartRequest{Model: model.Name, Engine: eng.Name, ContextSize: ctxSize, ExtraArgs: extraArgs}, "")
}
