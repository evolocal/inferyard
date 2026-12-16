package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) serviceParamsDrawer(c *ui.Context) {
	titleKey := "common.action.start_model_service"
	switch s.serviceParams.mode {
	case serviceParamsModePreset:
		titleKey = "services.params.title.preset"
	case serviceParamsModeRunning:
		titleKey = "services.params.title.running"
	}
	drawer(c, &s.serviceParams.open, drawerOptions{Title: tr(c, titleKey), Width: c.Theme().Space(142)}, func(_ ui.Element) {
		t, st := tokens(c), &s.serviceParams
		var req core.StandaloneStartRequest
		var valid, canStart bool
		startLabel := tr(c, pick(st.mode == serviceParamsModeRunning, "services.params.action.save_restart", "common.action.start_service"))

		if !s.remoteView() {
			s.verifyTaskEngines()
		}
		engineOpts := s.availableStandaloneEngineOptions()
		if st.mode == serviceParamsModePreset {
			if m, ok := s.findModelAsset(st.model); ok && m.Available {
				engineOpts = s.standaloneEngineOptions(m)
			}
		}

		drawerScrollScaffold(c, "service-params-scroll", func() {
			s.renderServiceParamsCascade(c, engineOpts)

			modelAsset, foundModel := s.findModelAsset(st.model)
			hasModel := foundModel && modelAsset.Available
			compactNoticeReveal(c, "service-params-model-missing", st.mode != serviceParamsModeNew && st.model != "" && !hasModel, t.Space.Rel.Atomic, stateWarning, tr(c, "services.params.model_missing"))

			if key := st.engine + "\x00" + st.model; st.engine != "" && st.model != "" && key != st.lastLookupKey {
				s.applyPresetForSelection(st.model, st.engine)
			}

			var validationErr string
			req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)

			collapseReveal(c, "service-params-preset-bar", hasModel && st.engine != "", t.Space.Rel.Atomic, func() {
				s.renderServiceParamsPresetBar(c, req, validationErr == "")
			})

			prevTier, tierVal := st.tier, st.tier
			tierOpts := []components.NativeSelectOption[string]{
				{Value: serviceParamsTierBalanced, Label: tr(c, "services.params.tier.balanced")},
				{Value: serviceParamsTierMemory, Label: tr(c, "services.params.tier.memory")},
				{Value: serviceParamsTierThroughput, Label: tr(c, "services.params.tier.throughput")},
			}
			vStack(c, t.Space.Rel.Atomic, func() {
				hRow(c, t.Space.Rel.Tight, func() {
					secondaryCaption(c, tr(c, "services.params.tier.label")).FontWeight(500).Shrink(0).SingleLine()
					if st.tier == serviceParamsTierCustom {
						smBadge(c, tr(c, "common.custom"), stateNeutral, badgeSoft)
					}
				}).MinHeight(badgeRowMinHeight(c))
				segmentedControlNoClamp(c, "service-params-tier", tr(c, "services.params.tier.label"), &tierVal, tierOpts).AlignSelf(ui.Start)
			})
			if tierVal != prevTier && tierVal != serviceParamsTierCustom {
				s.applyServiceParamsTier(tierVal)
				req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)
			}

			ctxHint := ""
			if hasModel && modelAsset.ContextLength != nil && *modelAsset.ContextLength > 0 {
				ctxHint = trf(c, "models.serve.drawer.context_limit", "limit", formatContextTokens(*modelAsset.ContextLength))
			}
			ui.Grid(c).Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Tight).Children(func() {
				prevCtx := st.contextPreset
				selectFieldStableHint(c, tr(c, "common.context_length"), ctxHint, &st.contextPreset, standaloneContextOptions(modelAsset))
				if st.contextPreset != prevCtx {
					st.tier = serviceParamsTierCustom
				}
				field(c, tr(c, "services.params.port_label"), &st.portText).
					Placeholder(tr(c, "services.params.port_placeholder")).Description(tr(c, "services.params.port_desc"))
			})
			collapseReveal(c, "service-params-custom-ctx", st.contextPreset == standaloneCustomContext, t.Space.Rel.Atomic, func() {
				field(c, tr(c, "models.serve.drawer.context_custom_label"), &st.customContext)
			})

			vStack(c, t.Space.Rel.Atomic, func() {
				labeledCheckboxRow(c, tr(c, "services.params.lan_label"), tr(c, "services.params.lan_desc"), &st.lanAccess)
				compactNoticeReveal(c, "service-params-lan-warn", st.lanAccess, t.Space.Rel.Atomic, stateWarning, tr(c, "services.params.lan_warning"))
			})

			req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)
			budget, weightsGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(st.model, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, s.serviceParamsKVFactor())
			displayBudget := budget
			if !hasModel {
				displayBudget.Known = false
			}
			engFamily := s.serviceParamsEngineFamily(st.engine)
			s.serviceMemoryBudgetBarWithOptions(c, displayBudget, serviceMemoryBarOptions{
				WeightsGB:        weightsGB,
				KVGB:             kvGB,
				HasLowMemoryTier: engineSupportsLowMemoryTier(engFamily),
				CanLowerContext:  engineSupportsContextTuning(engFamily) && weightsGB <= displayBudget.RemainingGB+1e-6,
				OnRefresh:        s.drawerMemoryRefreshAction(),
			})

			s.renderServiceEngineTuningSection(c)
			componentFoldKeyed(c, "service-params-advanced", tr(c, "services.params.advanced_fold"), func() {
				vStack(c, t.Space.Rel.Group, func() {
					collapseReveal(c, "service-params-threads", s.engineSupportsLlamaFlags(st.engine), t.Space.Rel.Atomic, func() {
						field(c, tr(c, "services.params.threads_label"), &st.threadsText).Description(tr(c, "services.params.threads_desc"))
					})
					field(c, tr(c, "services.params.extra_args_label"), &st.extraArgsText).
						Placeholder("--temp 0.6").Description(tr(c, "services.params.extra_args_desc"))
				})
			})

			req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)
			s.renderServiceCommandPreviewBox(c, modelAsset, hasModel, req)

			conflicts := s.detectServiceExtraArgsConflicts(st.extraArgsText)
			compactNoticeReveal(c, "service-params-conflicts", len(conflicts) > 0, t.Space.Rel.Atomic, stateWarning, trf(c, "services.params.conflict_warning", "fields", strings.Join(conflicts, " / ")))
			compactNoticeReveal(c, "service-params-validation", validationErr != "", t.Space.Rel.Atomic, stateWarning, validationErr)
			memErr := pick(hasModel && !budget.Known, s.standaloneMemoryShortfall(modelAsset), "")
			compactNoticeReveal(c, "service-params-mem-err", memErr != "", t.Space.Rel.Atomic, stateWarning, memErr)
			compactNoticeReveal(c, "service-params-save-err", st.saveError != "", t.Space.Rel.Atomic, stateDanger, st.saveError)

			engAsset, hasEng := s.findEngineAsset(st.engine)
			compatPair := !hasModel || !hasEng || s.compatibleStandaloneEngine(modelAsset, engAsset)
			valid = validationErr == "" && hasModel && compatPair && st.model != "" && st.engine != "" && len(engineOpts) > 0 && hasSelectOption(engineOpts, st.engine)
			canStart = valid && (!budget.Known || budget.Enough) && memErr == "" && !s.standalone.isPreparing(st.model) && s.activeCanLaunchService()
		}, func() {
			outlineButton(c, tr(c, "common.cancel")).OnClick(func() { st.open = false })
			outlineButton(c, tr(c, "services.params.action.save_only")).Disabled(!valid).OnClick(func() {
				if s.saveServicePresetFromRequest(req) {
					st.open = false
				}
			})
			primaryButton(c, startLabel).Disabled(!canStart).OnClick(func() {
				st.saveError = ""
				s.launchOrRestartService(req, pick(st.mode == serviceParamsModeRunning, st.serviceID, ""))
			})
		})
	})
}

func (s *viewState) renderServiceParamsCascade(c *ui.Context, engineOpts []components.NativeSelectOption[string]) {
	t, st := tokens(c), &s.serviceParams
	cascade := ui.Column(c.Key("service-params-cascade")).FillWidth().
		Padding(t.Space.Inset.NestedX).Radius(t.Radius.Inset).Gap(t.Space.Rel.Tight).
		Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).Transition(sizeHeightTransition(c))
	if st.mode != serviceParamsModeRunning {
		cascade.MinHeight(140)
	}
	cascade.Children(func() {
		if st.mode == serviceParamsModeRunning {
			keyValueRowWithIcon(c, tr(c, "common.engine"), st.engine, false, func() { renderBrandEngineIcon(c, s.engineIconHint(st.engine), 15, t.Color.FgPrimary) })
			keyValueRowWithIcon(c, tr(c, "common.model"), st.model, false, func() { renderBrandModelIcon(c, s.modelIconHint(st.model), 15) })
			return
		}
		if len(engineOpts) == 0 {
			s.renderServiceParamsNoEngine(c)
			return
		}
		s.renderServiceParamsEngineAndModel(c, engineOpts)
	})
}

func (s *viewState) renderServiceParamsNoEngine(c *ui.Context) {
	st := &s.serviceParams
	st.engine = ""
	if !s.remoteView() && s.checks.Checking > 0 {
		prettyText(c, trf(c, "dashboard.candidate.verifying_engines", "count", s.checks.Checking)).TextColor(c.Theme().TextMuted)
		return
	}
	if !s.remoteView() && s.engineVerifyPending {
		return
	}
	noticeBanner(c, noticeBannerOptions{
		Key: "service-params-no-engine", Kind: stateWarning, Size: bannerCompact, Message: tr(c, "models.serve.drawer.no_engine"),
		Actions: func() {
			sizedButton(c, components.ButtonOutline, sizeSM, tr(c, "services.params.go_engines")).OnClick(func() {
				st.open = false
				s.navigateTo("engines", "")
			})
		},
	})
}

func (s *viewState) renderServiceParamsEngineAndModel(c *ui.Context, engineOpts []components.NativeSelectOption[string]) {
	st := &s.serviceParams
	if !hasSelectOption(engineOpts, st.engine) {
		st.engine = cmp.Or(s.defaultServiceEngineChoice(), engineOpts[0].Value)
	}
	formatHint := tr(c, serviceParamsFormatKeyForFamily(s.serviceParamsEngineFamily(st.engine)))
	prevEngine := st.engine
	s.engineSelectField(c, "service-params-engine-select", tr(c, "common.engine"), formatHint, &st.engine, engineOpts)
	if st.engine != prevEngine {
		formatHint = tr(c, serviceParamsFormatKeyForFamily(s.serviceParamsEngineFamily(st.engine)))
	}
	if st.mode == serviceParamsModePreset {
		keyValueRowWithIcon(c, tr(c, "common.model"), st.model, false, func() { renderBrandModelIcon(c, s.modelIconHint(st.model), 15) })
		return
	}
	modelOpts := s.compatibleModelSelectOptions(st.engine)
	if len(modelOpts) == 0 {
		st.model = ""
		noticeBanner(c, noticeBannerOptions{
			Key: "service-params-no-compat-models", Kind: stateWarning, Size: bannerCompact, Message: trf(c, "services.params.no_compat_models", "format", formatHint),
			Actions: func() {
				sizedButton(c, components.ButtonOutline, sizeSM, tr(c, "common.action.open_models")).OnClick(func() {
					st.open = false
					s.navigateTo("models", "")
				})
			},
		})
		return
	}
	if !hasSelectOption(modelOpts, st.model) {
		st.model = s.defaultServiceModelForEngine(st.engine)
	}
	countHint := pick(len(modelOpts) == 1, tr(c, "services.params.compat_models_one"), trf(c, "services.params.compat_models_many", "count", strconv.Itoa(len(modelOpts))))
	modelMeta := ""
	if m, ok := s.findModelAsset(st.model); ok {
		modelMeta = formatModelCompactMeta(m)
	}
	s.modelSelectField(c, "service-params-model-select", tr(c, "common.model"), joinParts(appendNonEmpty([]string{countHint}, modelMeta)), &st.model, modelOpts)
}

func (s *viewState) renderServiceParamsPresetBar(c *ui.Context, req core.StandaloneStartRequest, valid bool) {
	t, st := tokens(c), &s.serviceParams
	presets := s.lookupServicePresets(st.model, st.engine)
	presetOpts := []components.NativeSelectOption[string]{{Value: "", Label: tr(c, "services.params.preset.default")}}
	for _, p := range presets {
		if name := strings.TrimSpace(p.PresetName); name != "" {
			presetOpts = append(presetOpts, components.NativeSelectOption[string]{Value: name, Label: name})
		}
	}
	if choice := strings.TrimSpace(st.presetChoice); choice != "" && !hasSelectOption(presetOpts, choice) {
		presetOpts = append(presetOpts, components.NativeSelectOption[string]{Value: choice, Label: choice})
		st.presetChoice = choice
	} else if !hasSelectOption(presetOpts, st.presetChoice) {
		st.presetChoice = ""
	}

	vStack(c.Key("service-params-presets"), t.Space.Rel.Atomic, func() {
		ui.Row(c).FillWidth().AlignItems(ui.End).Gap(t.Space.Rel.Tight).Children(func() {
			prevChoice := st.presetChoice
			ui.Column(c).Grow(1).MinWidth(0).Children(func() {
				selectField(c, tr(c, "services.params.preset.label"), "", &st.presetChoice, presetOpts)
			})
			if st.presetChoice != prevChoice {
				if st.presetChoice == "" {
					if def, ok := s.lookupServicePreset(st.model, st.engine); ok && strings.TrimSpace(def.PresetName) == "" {
						s.populateServiceParamsFromPreset(def)
					} else {
						s.resetServiceParamsToDefault()
					}
				} else {
					for _, p := range presets {
						if strings.TrimSpace(p.PresetName) == st.presetChoice {
							s.populateServiceParamsFromPreset(p)
							st.presetChoice = strings.TrimSpace(p.PresetName)
							break
						}
					}
				}
			}
			studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
				outlineIconButton(c, remixicon.Plus, tr(c, "services.params.preset.save_as")).OnClick(func() { st.savingNamedPreset = !st.savingNamedPreset })
				outlineIconButton(c, remixicon.RotateCw, tr(c, "services.params.action.reset_defaults")).OnClick(s.resetServiceParamsToDefault)
			})
		})
		collapseReveal(c, "service-params-save-named", st.savingNamedPreset, t.Space.Rel.Atomic, func() {
			hRow(c, t.Space.Rel.Tight, func() {
				box := studioTextBox(c, &st.namedPresetDraft).Grow(1).MinWidth(0).
					Label(tr(c, "common.preset_name")).Placeholder(tr(c, "services.params.preset.name_placeholder"))
				canSaveNamed := valid && strings.TrimSpace(st.namedPresetDraft) != ""
				saveNamed := func() {
					if s.saveServicePresetWithName(req, st.namedPresetDraft) {
						st.savingNamedPreset, st.namedPresetDraft = false, ""
					}
				}
				if box.Submitted() && canSaveNamed {
					saveNamed()
				}
				sizedButton(c, components.ButtonSecondary, sizeMD, tr(c, "common.save")).Disabled(!canSaveNamed).OnClick(saveNamed)
			})
		})
	})
}
