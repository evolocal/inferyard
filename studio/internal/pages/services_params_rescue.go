package pages

import (
	"cmp"
	"strconv"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) openServiceParamsDrawerForNew() {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshotSync()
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

func (s *viewState) findRunnableOtherNodeForModel(ma core.ModelAsset, hm bool, fam string, ctxSize int64, gpuLayers *int, extraArgs []string) (string, string, bool) {
	if !hm {
		return "", "", false
	}
	curNode := s.activeNodeID()
	bestID, bestName, bestRunnable, bestCap := "", "", false, 0.0
	for _, snap := range s.nodes.snapshots {
		id := core.CanonicalNodeID(snap.Record.NodeID)
		if id == curNode || !snap.Online || len(snap.DeviceSnapshot.Snapshot) == 0 {
			continue
		}
		a := core.AssessDualLayerMemory(snap.DeviceSnapshot.Snapshot, snap.DeviceSnapshot.CapturedAt, snap.Services, ma, fam, ctxSize, gpuLayers, extraArgs, "")
		if !a.Hardware.Known || !a.Hardware.Fits {
			continue
		}
		if bestID == "" || (a.Live.RunnableNow && !bestRunnable) || (a.Live.RunnableNow == bestRunnable && a.Hardware.CapGB > bestCap) {
			bestID, bestName, bestRunnable, bestCap = snap.Record.NodeID, s.nodeName(snap), a.Live.RunnableNow, a.Hardware.CapGB
		}
	}
	return bestID, bestName, bestID != ""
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
	altNodeID, altNodeName, hasAltNode := "", "", false
	if isDanger {
		altNodeID, altNodeName, hasAltNode = s.findRunnableOtherNodeForModel(ma, hm, fam, curCtx, req.GPULayers, req.ExtraArgs)
	}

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
			}
			emitIf(hasAltNode, func() {
				sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Server, trf("models.launch.rescue.switch_node", "node", altNodeName)).
					Key("rescue-switch-node").
					OnClick(s.act(func() {
						st.open = false
						s.selectViewNode(altNodeID)
					}))
			})
			forceDis := !valid || s.busy || s.standalone.isPreparing(st.model) || !s.activeCanLaunchService()
			btn := sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Play, tr("models.launch.rescue.force_launch")).
				Key("rescue-force-launch").
				Disabled(forceDis).
				OnClick(s.act(func() {
					r, err := s.parseServiceParamsRequest(ma, hm)
					callIf(err == "", func() {
						st.saveError = ""
						r.ForceMemoryOverride = true
						if !s.preflightStandaloneStart(s.selected, pick(s.remoteView(), s.activeNodeID(), ""), r) {
							return
						}
						s.launchStandaloneRequest(r)
					})
				}))
			design.Tooltip(btn, tr("models.launch.rescue.force_launch_tip"))
		}).Style(svcFill0)
	})
}

func renderServiceParamsPortField(label, desc string, box func(), portSig *ui.Signal[string]) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		ui.Field(label, box).Description(desc)
		ui.Dynamic(func() {
			if errMsg := serviceParamsPortError(portSig.Get()); errMsg != "" {
				capTxt(errMsg, t.Color.Danger.Fg)
			}
		})
	})
}

func serviceParamsPortError(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	v, err := strconv.Atoi(t)
	if err != nil || v < 0 || v > 65535 {
		return l10n.TR("services.params.err.port")
	}
	return ""
}

func (s *viewState) serviceParamsLiveValidationError(
	ma core.ModelAsset,
	hm bool,
	portSig, customCtxSig, gpuSig, thrSig, extraSig *ui.Signal[string],
) string {
	st := &s.serviceParams
	portRaw := portSig.Get()
	customCtxRaw := customCtxSig.Get()
	gpuRaw := gpuSig.Get()
	thrRaw := thrSig.Get()
	extraRaw := extraSig.Get()
	if errMsg := serviceParamsPortError(portRaw); errMsg != "" {
		return errMsg
	}
	fam := s.serviceParamsEngineFamily(st.engine)
	isL := fam == "" || fam == "llama-cpp"
	cl := derefOr(ma.ContextLength)
	ctxRaw := pick(st.contextPreset == standaloneCustomContext, strings.TrimSpace(customCtxRaw), st.contextPreset)
	ctxV, ctxE := strconv.ParseInt(ctxRaw, 10, 64)
	if ctxE != nil || ctxV <= 0 || (hm && cl > 0 && ctxV > cl) {
		return pick(hm && cl > 0, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(cl, 10)), l10n.TR("models.serve.drawer.context_invalid_nolimit"))
	}
	if isL {
		if t := strings.TrimSpace(gpuRaw); t != "" {
			if v, e := strconv.Atoi(t); e != nil || v < -1 {
				return l10n.TR("services.params.err.gpu_layers")
			}
		}
		if t := strings.TrimSpace(thrRaw); t != "" {
			if v, e := strconv.Atoi(t); e != nil || v < 1 {
				return l10n.TR("services.params.err.threads")
			}
		}
	}
	ux, ok := splitExtraArgs(extraRaw)
	if !ok {
		return l10n.TR("services.params.err.extra_args")
	}
	cln, cok := core.SanitizeExtraArgs(ux)
	if len(ux) > 0 && (!cok || pick(s.remoteView(), core.HasForbiddenRemoteExtraArgs(cln), core.HasForbiddenStandaloneExtraArgs(cln))) {
		return l10n.TR("services.params.err.extra_network_flags")
	}
	return ""
}

func (s *viewState) renderServiceParamsFooter(
	ma core.ModelAsset,
	hm bool,
	req core.StandaloneStartRequest,
	rescueFam string,
	assess core.DualLayerMemoryAssessment,
	needsRescue, valid, canStart bool,
	runK string,
	liveErr func() string,
	sub func(bool) func(),
) {
	t := design.TokensOf()
	st := &s.serviceParams
	ui.Column().Style(svcFill0, sy.Gap(t.Space.Rel.Tight)).Children(func() {
		emitIf(needsRescue, func() {
			s.renderLaunchMemoryRescueCard(ma, hm, req, rescueFam, assess, valid)
		})
		ui.Dynamic(func() {
			if errMsg := liveErr(); errMsg != "" && errMsg != serviceParamsPortError(st.portText) {
				capTxt(errMsg, t.Color.Danger.Fg, sy.Pretty(true))
			}
		})
		dialogActionsRow(svcDo(
			func() { ghostButton(tr("common.cancel")).OnClick(s.act(func() { st.open = false })) },
			func() {
				outlineButton(tr("services.params.action.save_only")).
					Disabled(func() bool { return !valid || liveErr() != "" }).
					OnClick(sub(false))
			},
			func() {
				primaryButton(tr(runK)).
					Disabled(func() bool { return !canStart || liveErr() != "" }).
					OnClick(sub(true))
			},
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
		cmCtx := defaultServiceContextSize(s.recommendedStandaloneContextFor(cm, st.engine))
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
			bodyTxt(tr("services.params.memory.title"), t.Color.FgPrimary, sy.FontWeight(600), svc1L)
			renderDualLayerMemoryBadges(assess)
			if assess.Hardware.TotalGB > 0 || assess.Budget.TotalGB > 0 {
				renderLiveMemoryBar(assess)
			}
			if wGB > 0 || kvGB > 0 {
				captionNum(trf("services.params.memory.breakdown", "weights", svcFmt("%.1f", wGB), "kv", svcFmt("%.1f", kvGB), "est", svcFmt("%.1f", pick(assess.Live.EstimatedGB > 0, assess.Live.EstimatedGB, b.EstimatedGB)), "remaining", svcFmt("%.1f", pick(assess.Live.Known, assess.Live.LiveFreeGB, b.RemainingGB))))
			}
			s.renderServiceParamsContextStepDownNotice()
		})
	})
}
