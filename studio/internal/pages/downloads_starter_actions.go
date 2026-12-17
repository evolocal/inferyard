package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func starterSourceControlMinWidth() float32 {
	t := tokens()
	segChrome := float32(20)
	var sum float32 = 8
	for _, lbl := range []string{tr("downloads.source.auto"), "ModelScope", "Hugging Face"} {
		sum += boldStableWidth(lbl, t.Type.Caption) + segChrome
	}
	return sum
}

func (s *viewState) renderStarterActionBar(st *downloadsUIState, chosen starterOption, contextMode string, onCanvas bool) {
	t := tokens()
	if !onCanvas {
		cardDivider()
	}
	barAttrs := []style.Attr{style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()}
	if onCanvas {
		barAttrs = append(barAttrs, style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX))
	}
	bar := ui.Row().Key("starter-action-bar").Style(barAttrs...)
	barW := containerWidth(bar, estimatedContentWidth())
	availW := max(float32(180), barW-t.Card.PaddingX*2)
	srcControlMinW := min(starterSourceControlMinWidth(), availW)
	srcLabelW := tabularSampleWidth(tr("downloads.starter.model_source"), t.Type.Caption, 400)
	srcRowMinW := min(srcLabelW+t.Space.Rel.Tight+srcControlMinW, availW)
	actionRow := func() {
		ui.Row().Key("starter-model-source-row").Style(style.Grow(1), style.MinWidth(srcRowMinW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			secondaryCaption(tr("downloads.starter.model_source")).Style(style.NoShrink(true), style.SingleLine(true))
			ui.Box().Style(style.MinWidth(srcControlMinW), style.MaxWidth(style.Percent(100)), style.Align(style.Start)).Children(func() {
				if chosen.Engine == "polystrata" {
					ui.Box().Key("starter-source-polystrata").Children(func() {
						bindSignal(&st.polystrataModelSource, true, st.setPolystrataModelSource)
						segmentedControl(tr("downloads.starter.polystrata_source_label"), &st.polystrataModelSource, []design.NativeSelectOption[string]{
							{Value: "auto", Label: tr("downloads.source.auto")}, {Value: "modelscope", Label: "ModelScope"}, {Value: "huggingface", Label: "Hugging Face"},
						})
					})
				} else if !starterOptionHasModelScopeMirror(chosen) {
					inlineBadge("Hugging Face", stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
				} else {
					ui.Box().Key("starter-source-direct").Children(func() {
						bindSignal(&st.modelSource, true, st.setDirectModelSource)
						segmentedControl(tr("downloads.starter.direct_source_label"), &st.modelSource, []design.NativeSelectOption[string]{
							{Value: "modelscope", Label: "ModelScope"}, {Value: "huggingface", Label: "Hugging Face"},
						})
					})
				}
			})
		})
		hWrapCenter(t.Space.Rel.Atomic, func() {
			if contextMode == "dashboard" {
				outlineButton(tr("common.action.go_overview")).OnClick(func() {
					s.openDownloadsWithStarterExpanded()
					s.notify()
				})
			}
			s.starterPrimaryCTA(st, chosen, contextMode == "dashboard")
		}).Style(style.MinHeight(t.Control.MD))
	}

	if onCanvas {
		applyMaterial(bar, materialCard).Children(actionRow)
	} else {
		bar.Children(actionRow)
	}
}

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
			morphingLabelButton("starter-secondary-cta", design.ButtonOutline, sizeMD, tr("common.usage_examples")).OnClick(func() {
				s.openServiceUsageDrawer(usageURL, s.serviceModelTitle(svc), serviceEngineTitle(svc))
				s.notify()
			})
		}
		morphingLabelButton("starter-primary-cta", design.ButtonPrimary, sizeMD, tr("overview.rec.action.view_service")).OnClick(func() {
			s.navigateTo("services", "")
			s.notify()
		})
		return
	}
	canStart := !s.busy && (!s.remoteView() || s.activeNodeOnline())
	morphingLabelButton("starter-secondary-cta", design.ButtonOutline, sizeMD, tr("overview.rec.action.configure_run")).Disabled(!canStart).OnClick(func() {
		launch(true)
		s.notify()
	})
	morphingLabelButton("starter-primary-cta", design.ButtonPrimary, sizeMD, tr("overview.rec.action.run_now")).Disabled(!canStart).OnClick(func() {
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

type starterCTASpec struct {
	installed        bool
	variant          design.ButtonVariant
	label            string
	disabled         bool
	onClick          func()
	fallbackModelURL string
}

func (s *viewState) resolvePolystrataStarterCTA(chosen starterOption, startOpt func()) starterCTASpec {
	if s.downloadActive("polystrata") || s.downloadActive("polystrata_model") {
		return starterCTASpec{variant: design.ButtonSecondary, label: tr("downloads.action.installing"), disabled: true}
	}
	if s.isStarterOptionInstalled(chosen) {
		return starterCTASpec{installed: true}
	}
	key := pick(s.isEngineFamilyInstalled("polystrata"), "downloads.starter.cta.install_polystrata_model", "downloads.starter.cta.install_polystrata")
	return starterCTASpec{variant: design.ButtonPrimary, label: tr(key), disabled: s.busy, onClick: startOpt}
}

func (s *viewState) resolveManagedVenvStarterCTA(chosen starterOption, startOpt func()) starterCTASpec {
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(chosen), s.isStarterModelInstalled(chosen)
	if engineInstalled && modelInstalled {
		return starterCTASpec{installed: true}
	}
	if fam, _, _, ok := s.starterManagedVenvTarget(chosen.Engine); ok && s.isEngineFamilyDownloading(fam) {
		return starterCTASpec{variant: design.ButtonSecondary, label: tr("downloads.action.installing"), disabled: true}
	}
	if entry, ok := core.CatalogEntryByID(chosen.ModelID); ok && s.isModelEntryDownloading(entry) {
		return starterCTASpec{variant: design.ButtonSecondary, label: tr("downloads.action.downloading"), disabled: true}
	}
	key := pick(engineInstalled, "downloads.starter.cta.download_model", pick(modelInstalled, "downloads.starter.cta.download_engine", "downloads.starter.cta.download_bundle"))
	return starterCTASpec{variant: design.ButtonPrimary, label: tr(key), disabled: s.busy, onClick: startOpt}
}

func (s *viewState) resolveDirectStarterFallbackCTA(st *downloadsUIState, chosen starterOption, modelInstalled, navigateToDownloads bool) starterCTASpec {
	hostPlatform := s.downloadsHostPlatform()
	modelURL := starterModelURLForOption(chosen, st.modelSource)
	spec := starterCTASpec{
		variant: design.ButtonPrimary, label: tr("downloads.starter.cta.view_engine_install"),
		onClick: func() {
			if navigateToDownloads {
				s.navigateTo("engines", "")
			}
			famID, relID, buildID := starterDirectDrawerTarget(s.engineCatalogRegistry(), hostPlatform, chosen)
			st.openEngineDrawer(famID, relID, hostPlatform, buildID)
			s.notify()
		},
	}
	if !modelInstalled && modelURL != "" {
		spec.fallbackModelURL = modelURL
	}
	return spec
}

func (s *viewState) resolveDirectStarterCTA(st *downloadsUIState, chosen starterOption, navigateToDownloads bool, startOpt func()) starterCTASpec {
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(chosen), s.isStarterModelInstalled(chosen)
	if engineInstalled && modelInstalled {
		return starterCTASpec{installed: true}
	}
	hostPlatform := s.downloadsHostPlatform()
	engineURL, modelURL := starterDirectEngineURL(s.starterRecommendation(), hostPlatform, chosen), starterModelURLForOption(chosen, st.modelSource)
	switch {
	case engineInstalled && modelURL != "":
		return starterCTASpec{variant: design.ButtonPrimary, label: tr("downloads.starter.cta.download_model"), disabled: s.busy, onClick: startOpt}
	case modelInstalled && engineURL != "":
		return starterCTASpec{variant: design.ButtonPrimary, label: tr("downloads.starter.cta.download_engine"), disabled: s.busy, onClick: startOpt}
	case !engineInstalled && !modelInstalled && engineURL != "" && modelURL != "":
		return starterCTASpec{variant: design.ButtonPrimary, label: tr("downloads.starter.cta.download_bundle"), disabled: s.busy, onClick: startOpt}
	default:
		return s.resolveDirectStarterFallbackCTA(st, chosen, modelInstalled, navigateToDownloads)
	}
}

func (s *viewState) starterPrimaryCTA(st *downloadsUIState, chosen starterOption, navigateToDownloads bool) {
	startOpt := func() {
		s.startStarterOption(chosen, navigateToDownloads)
		s.notify()
	}
	var spec starterCTASpec
	switch chosen.Engine {
	case "polystrata":
		spec = s.resolvePolystrataStarterCTA(chosen, startOpt)
	case "mlx-lm", "omlx", "vllm":
		spec = s.resolveManagedVenvStarterCTA(chosen, startOpt)
	default:
		spec = s.resolveDirectStarterCTA(st, chosen, navigateToDownloads, startOpt)
	}
	if spec.installed {
		s.renderStarterInstalledCTAs(chosen)
		return
	}
	btn := morphingLabelButton("starter-primary-cta", spec.variant, sizeMD, spec.label).Disabled(spec.disabled)
	if spec.onClick != nil {
		btn.OnClick(spec.onClick)
	}
	if spec.fallbackModelURL != "" {
		outlineButton(tr("downloads.starter.cta.download_model")).Disabled(s.busy).OnClick(func() {
			s.collapseStarterAndOpenOverview(navigateToDownloads)
			s.acquireModelSource(spec.fallbackModelURL, "")
			s.notify()
		})
	}
}
