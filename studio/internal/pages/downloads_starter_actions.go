package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
)

func starterSourceControlMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	segChrome := float32(20)
	var sum float32 = 8
	for _, lbl := range []string{tr(c, "downloads.source.auto"), "ModelScope", "Hugging Face"} {
		sum += boldStableWidth(c, lbl, t.Type.Caption) + segChrome
	}
	return sum
}

func (s *viewState) renderStarterActionBar(c *ui.Context, st *downloadsUIState, chosen starterOption, contextMode string, onCanvas bool) {
	t := tokens(c)
	if !onCanvas {
		cardDivider(c)
	}
	bar := ui.Row(c.Key("starter-action-bar")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Transition(sizeHeightTransition(c))
	barW := containerWidth(c, bar, estimatedContentWidth(c))
	availW := max(float32(180), barW-t.Card.PaddingX*2)
	srcControlMinW := min(starterSourceControlMinWidth(c), availW)
	srcLabelW := tabularSampleWidth(c, tr(c, "downloads.starter.model_source"), t.Type.Caption, 400)
	srcRowMinW := min(srcLabelW+t.Space.Rel.Tight+srcControlMinW, availW)
	actionRow := func() {
		ui.Row(c.Key("starter-model-source-row")).Grow(1).MinWidth(srcRowMinW).MaxWidthPercent(100).MinHeight(t.Control.MD).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			secondaryCaption(c, tr(c, "downloads.starter.model_source")).Shrink(0).SingleLine()
			ui.Box(c).MinWidth(srcControlMinW).MaxWidthPercent(100).AlignItems(ui.Start).Children(func() {
				if chosen.Engine == "polystrata" {
					ui.Box(c.Key("starter-source-polystrata")).Children(func() {
						prev := st.polystrataModelSource
						segmentedControl(c, tr(c, "downloads.starter.polystrata_source_label"), &st.polystrataModelSource, []components.NativeSelectOption[string]{
							{Value: "auto", Label: tr(c, "downloads.source.auto")}, {Value: "modelscope", Label: "ModelScope"}, {Value: "huggingface", Label: "Hugging Face"},
						})
						if st.polystrataModelSource != prev {
							st.setPolystrataModelSource(st.polystrataModelSource)
						}
					})
				} else if !starterOptionHasModelScopeMirror(chosen) {
					inlineBadge(c, "Hugging Face", stateNeutral, badgeOptions{Style: badgeOutline, Size: sizeSM})
				} else {
					ui.Box(c.Key("starter-source-direct")).Children(func() {
						prev := st.modelSource
						segmentedControl(c, tr(c, "downloads.starter.direct_source_label"), &st.modelSource, []components.NativeSelectOption[string]{
							{Value: "modelscope", Label: "ModelScope"}, {Value: "huggingface", Label: "Hugging Face"},
						})
						if st.modelSource != prev {
							st.setDirectModelSource(st.modelSource)
						}
					})
				}
			})
		})
		hWrapCenter(c, t.Space.Rel.Atomic, func() {
			if contextMode == "dashboard" {
				outlineButton(c, tr(c, "common.action.go_overview")).OnClick(s.openDownloadsWithStarterExpanded)
			}
			s.starterPrimaryCTA(c, st, chosen, contextMode == "dashboard")
		}).MinHeight(t.Control.MD)
	}

	if onCanvas {
		applyMaterial(c, bar.Padding(t.Space.Inset.NestedX, t.Card.PaddingX), materialCard).Children(actionRow)
	} else {
		bar.Children(actionRow)
	}
}

func (s *viewState) renderStarterInstalledCTAs(c *ui.Context, chosen starterOption) {
	svc, running := s.findRunningStarterService(chosen)
	s.renderInstalledServiceActions(c, svc, running, func(configure bool) {
		s.launchStarterOption(chosen, configure)
	})
}

func (s *viewState) renderInstalledServiceActions(c *ui.Context, svc core.EngineState, running bool, launch func(bool)) {
	if running {
		if usageURL, ok := serviceLocalURL(svc); ok {
			morphingLabelButton(c, "starter-secondary-cta", components.ButtonOutline, sizeMD, tr(c, "common.usage_examples")).OnClick(func() {
				s.openServiceUsageDrawer(usageURL, s.serviceModelTitle(c, svc), serviceEngineTitle(svc))
			})
		}
		morphingLabelButton(c, "starter-primary-cta", components.ButtonPrimary, sizeMD, tr(c, "overview.rec.action.view_service")).OnClick(func() {
			s.navigateTo("services", "")
		})
		return
	}
	canStart := !s.busy && (!s.remoteView() || s.activeNodeOnline())
	morphingLabelButton(c, "starter-secondary-cta", components.ButtonOutline, sizeMD, tr(c, "overview.rec.action.configure_run")).Disabled(!canStart).OnClick(func() { launch(true) })
	morphingLabelButton(c, "starter-primary-cta", components.ButtonPrimary, sizeMD, tr(c, "overview.rec.action.run_now")).Disabled(!canStart).OnClick(func() { launch(false) })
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
	variant          components.ButtonVariant
	label            string
	disabled         bool
	onClick          func()
	fallbackModelURL string
}

func (s *viewState) resolvePolystrataStarterCTA(c *ui.Context, chosen starterOption, startOpt func()) starterCTASpec {
	if s.downloadActive("polystrata") || s.downloadActive("polystrata_model") {
		return starterCTASpec{variant: components.ButtonSecondary, label: tr(c, "downloads.action.installing"), disabled: true}
	}
	if s.isStarterOptionInstalled(chosen) {
		return starterCTASpec{installed: true}
	}
	key := pick(s.isEngineFamilyInstalled("polystrata"), "downloads.starter.cta.install_polystrata_model", "downloads.starter.cta.install_polystrata")
	return starterCTASpec{variant: components.ButtonPrimary, label: tr(c, key), disabled: s.busy, onClick: startOpt}
}

func (s *viewState) resolveManagedVenvStarterCTA(c *ui.Context, chosen starterOption, startOpt func()) starterCTASpec {
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(chosen), s.isStarterModelInstalled(chosen)
	if engineInstalled && modelInstalled {
		return starterCTASpec{installed: true}
	}
	if fam, _, _, ok := s.starterManagedVenvTarget(chosen.Engine); ok && s.isEngineFamilyDownloading(fam) {
		return starterCTASpec{variant: components.ButtonSecondary, label: tr(c, "downloads.action.installing"), disabled: true}
	}
	if entry, ok := core.CatalogEntryByID(chosen.ModelID); ok && s.isModelEntryDownloading(entry) {
		return starterCTASpec{variant: components.ButtonSecondary, label: tr(c, "downloads.action.downloading"), disabled: true}
	}
	key := pick(engineInstalled, "downloads.starter.cta.download_model", pick(modelInstalled, "downloads.starter.cta.download_engine", "downloads.starter.cta.download_bundle"))
	return starterCTASpec{variant: components.ButtonPrimary, label: tr(c, key), disabled: s.busy, onClick: startOpt}
}

func (s *viewState) resolveDirectStarterFallbackCTA(c *ui.Context, st *downloadsUIState, chosen starterOption, modelInstalled, navigateToDownloads bool) starterCTASpec {
	hostPlatform := s.downloadsHostPlatform()
	modelURL := starterModelURLForOption(chosen, st.modelSource)
	spec := starterCTASpec{
		variant: components.ButtonPrimary, label: tr(c, "downloads.starter.cta.view_engine_install"),
		onClick: func() {
			if navigateToDownloads {
				s.navigateTo("engines", "")
			}
			famID, relID, buildID := starterDirectDrawerTarget(s.engineCatalogRegistry(), hostPlatform, chosen)
			st.openEngineDrawer(famID, relID, hostPlatform, buildID)
		},
	}
	if !modelInstalled && modelURL != "" {
		spec.fallbackModelURL = modelURL
	}
	return spec
}

func (s *viewState) resolveDirectStarterCTA(c *ui.Context, st *downloadsUIState, chosen starterOption, navigateToDownloads bool, startOpt func()) starterCTASpec {
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(chosen), s.isStarterModelInstalled(chosen)
	if engineInstalled && modelInstalled {
		return starterCTASpec{installed: true}
	}
	hostPlatform := s.downloadsHostPlatform()
	engineURL, modelURL := starterDirectEngineURL(s.starterRecommendation(), hostPlatform, chosen), starterModelURLForOption(chosen, st.modelSource)
	switch {
	case engineInstalled && modelURL != "":
		return starterCTASpec{variant: components.ButtonPrimary, label: tr(c, "downloads.starter.cta.download_model"), disabled: s.busy, onClick: startOpt}
	case modelInstalled && engineURL != "":
		return starterCTASpec{variant: components.ButtonPrimary, label: tr(c, "downloads.starter.cta.download_engine"), disabled: s.busy, onClick: startOpt}
	case !engineInstalled && !modelInstalled && engineURL != "" && modelURL != "":
		return starterCTASpec{variant: components.ButtonPrimary, label: tr(c, "downloads.starter.cta.download_bundle"), disabled: s.busy, onClick: startOpt}
	default:
		return s.resolveDirectStarterFallbackCTA(c, st, chosen, modelInstalled, navigateToDownloads)
	}
}

func (s *viewState) starterPrimaryCTA(c *ui.Context, st *downloadsUIState, chosen starterOption, navigateToDownloads bool) {
	startOpt := func() { s.startStarterOption(chosen, navigateToDownloads) }
	var spec starterCTASpec
	switch chosen.Engine {
	case "polystrata":
		spec = s.resolvePolystrataStarterCTA(c, chosen, startOpt)
	case "mlx-lm", "omlx", "vllm":
		spec = s.resolveManagedVenvStarterCTA(c, chosen, startOpt)
	default:
		spec = s.resolveDirectStarterCTA(c, st, chosen, navigateToDownloads, startOpt)
	}
	if spec.installed {
		s.renderStarterInstalledCTAs(c, chosen)
		return
	}
	btn := morphingLabelButton(c, "starter-primary-cta", spec.variant, sizeMD, spec.label).Disabled(spec.disabled)
	if spec.onClick != nil && btn.Clicked() {
		spec.onClick()
	}
	if spec.fallbackModelURL != "" {
		outlineButton(c, tr(c, "downloads.starter.cta.download_model")).Disabled(s.busy).OnClick(func() {
			s.collapseStarterAndOpenOverview(navigateToDownloads)
			s.acquireModelSource(spec.fallbackModelURL, "")
		})
	}
}
