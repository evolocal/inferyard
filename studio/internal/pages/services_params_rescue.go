package pages

import (
	"cmp"
	"strconv"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) openServiceParamsDrawerForNew() {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshot()
	prefModel, prefEng := s.model, s.engine
	if m, eng, ok := s.latestCompletedLaunchableModel(); ok {
		prefModel, prefEng = m.Name, eng.Name
	}
	if sel := s.selectDefaultRunnableModel(prefModel, prefEng, 0); sel.Found {
		s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: sel.Engine.Name, model: sel.Model.Name}
		s.applyPresetForSelection(sel.Model.Name, sel.Engine.Name)
		return
	}
	eng := s.svcDefEngChoice(s.svcEngOpts())
	model := orDefault(pick(eng != "", s.svcCompatModels(eng), keepWhere(s.activeRegistry().Models, func(m svcMA) bool { return m.Available })), func(m svcMA) bool { return m.Name == s.model }).Name
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: cmp.Or(eng, s.defaultServiceEngineForModel(model)), model: model}
	s.applyPresetForSelection(model, s.serviceParams.engine)
}

func (s *viewState) renderLaunchMemoryRescueCard(
	ma core.ModelAsset,
	hm bool,
	req core.StandaloneStartRequest,
	fam string,
	assess core.DualLayerMemoryAssessment,
	valid bool,
) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	st := &s.serviceParams
	isDanger := assess.Live.Status == core.LiveLaunchExceedsHardwareBudget
	sc := design.StateScale(pick(isDanger, design.StateDanger, design.StateWarning))
	curCtx := defaultServiceContextSize(req.ContextSize)
	lighter := s.findLighterRunnableModel(st.model, st.engine, curCtx)
	nextCtx := nextLowerContextStep(curCtx)
	canLowerCtx := engineSupportsContextTuning(fam) && nextCtx > 0
	reclaimIDs := assess.Live.ReclaimableServiceIDs
	detail := liveLaunchDetailText(assess)

	box := ui.Column().Key("service-params-memory-rescue").Style(
		svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control),
	)
	hcBorderOr(box, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	box.Children(func() {
		hCenter(g.Atomic, func() {
			svgGlyph(remixicon.TriangleAlert, 14, semanticAccentColor(sc))
			txtOf(tr("models.launch.rescue.title"), ty.Caption, sc.Fg, sy.FontWeight(600), growMin0)
		}).Style(svcFill0)
		emitIf(detail != "", func() {
			capTxt(detail, c.FgSecondary, sy.FontFeatures("tnum"), sy.Pretty(true))
		})
		hWrapCenter(g.Atomic, func() {
			if lighter.Found {
				btn := sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Layers, tr("models.launch.rescue.switch_lighter")).
					Key("rescue-switch-lighter").
					OnClick(s.act(func() {
						st.mode = serviceParamsModeNew
						st.engine = lighter.Engine.Name
						st.model = lighter.Model.Name
						s.applyPresetForSelection(lighter.Model.Name, lighter.Engine.Name)
					}))
				design.Tooltip(btn, trf("models.launch.rescue.switch_lighter_tip", "model", lighter.Model.Name))
			} else {
				sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("models.launch.rescue.browse_lighter")).
					Key("rescue-browse-lighter").
					OnClick(s.act(func() {
						st.open = false
						s.browseModels("all", "")
					}))
			}
			emitIf(canLowerCtx, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.SlidersHorizontal, trf("models.launch.rescue.lower_context", "context", formatContextTokens(nextCtx))).
					Key("rescue-lower-context").
					OnClick(s.act(func() {
						s.svcSetCtx(ma, hm, nextCtx)
						st.tier = serviceParamsTierCustom
					}))
			})
			if len(reclaimIDs) > 0 {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Square, trf("models.launch.rescue.stop_services", "gb", formatMemoryGiB(assess.Live.ReclaimableGB))).
					Key("rescue-stop-services").
					Disabled(s.busy || s.stoppingForHandoff).
					OnClick(s.act(func() { s.reclaimRunningServicesForLaunch(reclaimIDs) }))
			} else {
				forceDis := !valid || s.busy || s.standalone.isPreparing(st.model) || !s.activeCanLaunchService()
				btn := sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Play, tr("models.launch.rescue.force_launch")).
					Key("rescue-force-launch").
					Disabled(forceDis).
					OnClick(s.act(func() {
						r, err := s.parseServiceParamsRequest(ma, hm)
						callIf(err == "", func() {
							st.saveError = ""
							s.launchStandaloneRequest(r)
						})
					}))
				design.Tooltip(btn, tr("models.launch.rescue.force_launch_tip"))
			}
		}).Style(svcFill0)
	})
}

func (s *viewState) renderServiceParamsFooter(
	ma core.ModelAsset,
	hm bool,
	req core.StandaloneStartRequest,
	rescueFam string,
	assess core.DualLayerMemoryAssessment,
	needsRescue, valid, canStart bool,
	runK string,
	sub func(bool) func(),
) {
	t := design.TokensOf()
	st := &s.serviceParams
	ui.Column().Style(svcFill0, sy.Gap(t.Space.Rel.Tight)).Children(func() {
		emitIf(needsRescue, func() {
			s.renderLaunchMemoryRescueCard(ma, hm, req, rescueFam, assess, valid)
		})
		dialogActionsRow(svcDo(
			func() { svcLblBtn(true, ghostButton, "common.cancel", false, s.act(func() { st.open = false })) },
			func() { svcLblBtn(true, outlineButton, "services.params.action.save_only", !valid, sub(false)) },
			func() { svcLblBtn(true, primaryButton, runK, !canStart, sub(true)) },
		))
	})
}

func (s *viewState) renderServiceParamsModelPickerField(ms []svcMA) {
	st := &s.serviceParams
	engAsset, hasEngAsset := s.findEngineAsset(st.engine)
	mOpts := mapTo(ms, func(m svcMA) selectOpt { return svcOpt(m.Name, modelLabel(m)) })
	if !hasSelectOption(mOpts, st.model) {
		if hasEngAsset {
			if sel := s.selectDefaultRunnableModelForEngine(engAsset, s.model, 0); sel.Found {
				st.model = sel.Model.Name
			}
		}
		setIf(&st.model, !hasSelectOption(mOpts, st.model), orDefault(ms, func(m svcMA) bool { return m.Name == s.model }).Name)
	}
	m, ok := s.findModelAsset(st.model)
	memSizeText := ""
	if ok && derefOr(m.EffectiveMemoryBytes()) > 0 {
		memSizeText = compactAssetBytes(derefOr(m.EffectiveMemoryBytes()))
	}
	ps := appendNonEmpty([]string{pick(len(mOpts) == 1, tr("services.params.compat_models_one"), trf("services.params.compat_models_many", "count", strconv.Itoa(len(mOpts))))}, memSizeText, pick(ok && derefOr(m.ContextLength) > 0, l10n.TRf("models.serve.drawer.context_limit", "limit", formatContextTokens(derefOr(m.ContextLength))), ""))
	engLbl := pick(hasEngAsset, modelEngineLabel(engAsset), st.engine)
	richOpts := make([]richModelOption, 0, len(ms))
	for _, cm := range ms {
		cmCtx := defaultServiceContextSize(s.recommendedStandaloneContext(cm))
		cmAssess := s.assessDualLayerMemoryFor(cm, st.engine, cmCtx, nil, nil, core.ServiceIDFor(cm.Name, st.engine))
		richOpts = append(richOpts, buildRichModelOption(cm, engLbl, cmAssess, s.isModelEngineServiceRunning(cm.Name, st.engine)))
	}
	ui.Field(tr("common.model"), func() {
		renderRichModelPicker("service-params-model-select", &st.model, richOpts, tr("common.model"), func(next string) {
			st.model = next
			s.notify()
		})
	}).Description(joinParts(ps))
}

func (s *viewState) evaluateServiceParamsMemory(ma svcMA, hm bool, req core.StandaloneStartRequest, fam string, ux []string) (core.ServiceMemoryBudget, float64, float64, core.DualLayerMemoryAssessment, bool) {
	st := &s.serviceParams
	composedExtra := svcRunParams(st, ux).ComposeExtraArgs(fam)
	b, wGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(st.model, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, core.ExtraArgsKVFactor(fam, composedExtra))
	b.Known = b.Known && hm
	exclID := pick(st.mode == serviceParamsModeRunning, st.serviceID, core.ServiceIDFor(st.model, st.engine))
	assess := s.assessDualLayerMemoryFor(ma, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, composedExtra, exclID)
	if !hm {
		assess.Live.Known = false
	}
	needsRescue := hm && assess.Live.Known && (assess.Live.Status == core.LiveLaunchExceedsLiveFree || assess.Live.Status == core.LiveLaunchRunnableAfterStop || assess.Live.Status == core.LiveLaunchExceedsHardwareBudget)
	return b, wGB, kvGB, assess, needsRescue
}

func (s *viewState) renderServiceParamsMemoryCard(hm bool, b core.ServiceMemoryBudget, wGB, kvGB float64, assess core.DualLayerMemoryAssessment) {
	t := design.TokensOf()
	g := t.Space.Rel
	svcRev("service-memory-budget-reveal", hm && (assess.Live.Known || assess.Hardware.Known || b.Known), func() {
		ui.Column().Key("service-memory-budget-card").Style(svcFill0, sy.Gap(g.Tight), sy.Padding(t.Space.Inset.NestedY, 0, t.Space.Inset.NestedX, 0), sizeHeightTransition()).Children(func() {
			renderDualLayerMemoryBadges(assess)
			if assess.Hardware.TotalGB > 0 || assess.Budget.TotalGB > 0 {
				renderLiveMemoryBar(assess)
			}
			if wGB > 0 || kvGB > 0 {
				captionNum(trf("services.params.memory.breakdown", "weights", svcFmt("%.1f", wGB), "kv", svcFmt("%.1f", kvGB), "est", svcFmt("%.1f", pick(assess.Live.EstimatedGB > 0, assess.Live.EstimatedGB, b.EstimatedGB)), "remaining", svcFmt("%.1f", pick(assess.Live.Known, assess.Live.LiveFreeGB, b.RemainingGB))))
			}
		})
	})
}
