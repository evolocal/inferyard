package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) copyServiceParamsCommandPreview() {
	st := &s.serviceParams
	modelAsset, found := s.findModelAsset(st.model)
	hasModel := found && modelAsset.Available
	req, _ := s.parseServiceParamsRequest(modelAsset, hasModel)
	s.copyUsageText(s.buildServiceParamsCommandPreview(modelAsset, hasModel, req))
}

func (s *viewState) serviceParamsDrawer() {
	titleKey := "common.action.start_model_service"
	switch s.serviceParams.mode {
	case serviceParamsModePreset:
		titleKey = "services.params.title.preset"
	case serviceParamsModeRunning:
		titleKey = "services.params.title.running"
	}
	st := &s.serviceParams
	var modelAsset core.ModelAsset
	var hasModel, valid, canStart bool
	startLabel := tr(pick(st.mode == serviceParamsModeRunning, "services.params.action.save_restart", "common.action.start_service"))

	drawer(&s.serviceParams.open, drawerOptions{
		Title:     tr(titleKey),
		Width:     currentTheme().Space(142),
		ScrollKey: "service-params-scroll",
		HeaderTools: func() {
			if refreshFn := s.drawerMemoryRefreshAction(); refreshFn != nil {
				cardGhostIconButton(remixicon.RefreshCw, tr("services.params.memory.refresh")).OnClick(func() {
					refreshFn()
					s.notify()
				})
			}
			cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).OnClick(func() {
				s.copyServiceParamsCommandPreview()
			})
		},
		Footer: func() {
			outlineButton(tr("common.cancel")).OnClick(func() {
				st.open = false
				s.notify()
			})
			outlineButton(tr("services.params.action.save_only")).Disabled(!valid).OnClick(func() {
				liveReq, liveErr := s.parseServiceParamsRequest(modelAsset, hasModel)
				if liveErr != "" {
					s.notify()
					return
				}
				if s.saveServicePresetFromRequest(liveReq) {
					st.open = false
				}
				s.notify()
			})
			primaryButton(startLabel).Disabled(!canStart).OnClick(func() {
				liveReq, liveErr := s.parseServiceParamsRequest(modelAsset, hasModel)
				if liveErr != "" {
					s.notify()
					return
				}
				st.saveError = ""
				s.launchOrRestartService(liveReq, pick(st.mode == serviceParamsModeRunning, st.serviceID, ""))
				s.notify()
			})
		},
	}, func(_ ui.Element) {
		t := design.TokensOf()
		var req core.StandaloneStartRequest

		if !s.remoteView() {
			s.verifyTaskEngines()
		}
		engineOpts := s.availableStandaloneEngineOptions()
		if st.mode == serviceParamsModePreset {
			if m, ok := s.findModelAsset(st.model); ok && m.Available {
				engineOpts = s.standaloneEngineOptions(m)
			}
		}

		vStack(t.Space.Rel.Section, func() {
			vStack(t.Space.Rel.Group, func() {
				s.renderServiceParamsCascade(engineOpts)

				var foundModel bool
				modelAsset, foundModel = s.findModelAsset(st.model)
				hasModel = foundModel && modelAsset.Available
				compactNoticeReveal("service-params-model-missing", st.mode != serviceParamsModeNew && st.model != "" && !hasModel, t.Space.Rel.Atomic, design.StateWarning, tr("services.params.model_missing"))

				if key := st.engine + "\x00" + st.model; st.engine != "" && st.model != "" && key != st.lastLookupKey {
					s.applyPresetForSelection(st.model, st.engine)
				}

				var validationErr string
				req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)

				collapseReveal("service-params-preset-bar", hasModel && st.engine != "", t.Space.Rel.Atomic, func() {
					s.renderServiceParamsPresetBar(modelAsset, hasModel, validationErr == "")
				})
			})

			cardDivider()

			vStack(t.Space.Rel.Group, func() {
				tierOpts := []design.NativeSelectOption[string]{
					{Value: serviceParamsTierBalanced, Label: tr("services.params.tier.balanced")},
					{Value: serviceParamsTierMemory, Label: tr("services.params.tier.memory")},
					{Value: serviceParamsTierThroughput, Label: tr("services.params.tier.throughput")},
				}
				bindSignal(&st.tier, true, func(next string) {
					if next != serviceParamsTierCustom {
						s.applyServiceParamsTier(next)
					}
				})
				vStack(t.Space.Rel.Atomic, func() {
					hRow(t.Space.Rel.Tight, func() {
						secondaryCaption(tr("services.params.tier.label")).Style(style.FontWeight(500), style.NoShrink(true), style.SingleLine(true))
						if st.tier == serviceParamsTierCustom {
							smBadge(tr("common.custom"), design.StateNeutral, badgeSoft)
						}
					}).Style(style.MinHeight(badgeRowMinHeight()))
					segmentedControlNoClamp("service-params-tier", tr("services.params.tier.label"), &st.tier, tierOpts).Style(style.AlignSelf(style.Start))
				})

				ctxHint := ""
				if hasModel && modelAsset.ContextLength != nil && *modelAsset.ContextLength > 0 {
					ctxHint = trf("models.serve.drawer.context_limit", "limit", formatContextTokens(*modelAsset.ContextLength))
				}
				bindSignal(&st.contextPreset, true, func(string) { st.tier = serviceParamsTierCustom })
				cols := contentColumns(210, 2)
				ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
					selectFieldStableHint(tr("common.context_length"), ctxHint, &st.contextPreset, standaloneContextOptions(modelAsset))
					ui.Field(tr("services.params.port_label"), func() {
						studioTextBox(&st.portText, design.TextBoxOptions{Placeholder: tr("services.params.port_placeholder")})
					}).Description(tr("services.params.port_desc"))
				})
				collapseReveal("service-params-custom-ctx", st.contextPreset == standaloneCustomContext, t.Space.Rel.Atomic, func() {
					field(tr("models.serve.drawer.context_custom_label"), &st.customContext)
				})

				vStack(t.Space.Rel.Atomic, func() {
					labeledCheckboxRow(tr("services.params.lan_label"), tr("services.params.lan_desc"), &st.lanAccess)
					compactNoticeReveal("service-params-lan-warn", st.lanAccess, t.Space.Rel.Atomic, design.StateWarning, tr("services.params.lan_warning"))
				})
			})

			var validationErr string
			req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)
			budget, weightsGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(st.model, st.engine, defaultServiceContextSize(req.ContextSize), req.GPULayers, s.serviceParamsKVFactor())
			displayBudget := budget
			if !hasModel {
				displayBudget.Known = false
			}
			engFamily := s.serviceParamsEngineFamily(st.engine)
			s.serviceMemoryBudgetBarWithOptions(displayBudget, serviceMemoryBarOptions{
				WeightsGB:        weightsGB,
				KVGB:             kvGB,
				HasLowMemoryTier: engineSupportsLowMemoryTier(engFamily),
				CanLowerContext:  engineSupportsContextTuning(engFamily) && weightsGB <= displayBudget.RemainingGB+1e-6,
			})

			s.renderServiceEngineTuningSection()

			cardDivider()

			vStack(t.Space.Rel.Group, func() {
				design.FoldKeyed("service-params-advanced", tr("services.params.advanced_fold"), func() {
					vStack(t.Space.Rel.Group, func() {
						collapseReveal("service-params-threads", s.engineSupportsLlamaFlags(st.engine), t.Space.Rel.Atomic, func() {
							field(tr("services.params.threads_label"), &st.threadsText).Description(tr("services.params.threads_desc"))
						})
						ui.Field(tr("services.params.extra_args_label"), func() {
							studioTextBox(&st.extraArgsText, design.TextBoxOptions{Placeholder: "--temp 0.6"})
						}).Description(tr("services.params.extra_args_desc"))
					})
				})

				req, validationErr = s.parseServiceParamsRequest(modelAsset, hasModel)
				s.renderServiceCommandPreviewBox(modelAsset, hasModel, req)

				conflicts := s.detectServiceExtraArgsConflicts(st.extraArgsText)
				compactNoticeReveal("service-params-conflicts", len(conflicts) > 0, t.Space.Rel.Atomic, design.StateWarning, trf("services.params.conflict_warning", "fields", strings.Join(conflicts, " / ")))
				compactNoticeReveal("service-params-validation", validationErr != "", t.Space.Rel.Atomic, design.StateWarning, validationErr)
				memErr := pick(hasModel && !budget.Known, s.standaloneMemoryShortfall(modelAsset), "")
				compactNoticeReveal("service-params-mem-err", memErr != "", t.Space.Rel.Atomic, design.StateWarning, memErr)
				compactNoticeReveal("service-params-save-err", st.saveError != "", t.Space.Rel.Atomic, design.StateDanger, st.saveError)

				engAsset, hasEng := s.findEngineAsset(st.engine)
				compatPair := !hasModel || !hasEng || s.compatibleStandaloneEngine(modelAsset, engAsset)
				valid = validationErr == "" && hasModel && compatPair && st.model != "" && st.engine != "" && len(engineOpts) > 0 && hasSelectOption(engineOpts, st.engine)
				canStart = valid && (!budget.Known || budget.Enough) && memErr == "" && !s.standalone.isPreparing(st.model) && s.activeCanLaunchService()
			})
		})
	})
}

func (s *viewState) renderServiceParamsCascade(engineOpts []design.NativeSelectOption[string]) {
	t, st := design.TokensOf(), &s.serviceParams
	if st.mode == serviceParamsModeRunning {
		ui.Box().Key("service-params-cascade").Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() {
			factGridWell([]factGridItem{
				{
					Label:      tr("common.engine"),
					Value:      st.engine,
					SingleLine: true,
					Leading:    func() { renderBrandEngineIcon(s.engineIconHint(st.engine), 14, t.Color.FgPrimary) },
				},
				{
					Label:      tr("common.model"),
					Value:      st.model,
					SingleLine: true,
					Leading:    func() { renderBrandModelIcon(s.modelIconHint(st.model), 14) },
				},
			}, factGridOptions{MaxCols: 2, MinColWidth: 180})
		})
		return
	}
	cascade := ui.Column().Key("service-params-cascade").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), sizeHeightTransition(),
	)
	cascade.Children(func() {
		if len(engineOpts) == 0 {
			s.renderServiceParamsNoEngine()
			return
		}
		s.renderServiceParamsEngineAndModel(engineOpts)
	})
}

func (s *viewState) renderServiceParamsNoEngine() {
	st := &s.serviceParams
	st.engine = ""
	if !s.remoteView() && s.checks.Checking > 0 {
		prettyText(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(style.TextColor(style.Palette.TextMuted))
		return
	}
	if !s.remoteView() && s.engineVerifyPending {
		return
	}
	noticeBanner(noticeBannerOptions{
		Key: "service-params-no-engine", Kind: design.StateWarning, Size: bannerCompact, Message: tr("models.serve.drawer.no_engine"),
		Actions: func() {
			sizedButton(design.ButtonOutline, design.SizeSM, tr("services.params.go_engines")).OnClick(func() {
				st.open = false
				s.navigateTo("engines", "")
				s.notify()
			})
		},
	})
}

func (s *viewState) renderServiceParamsEngineAndModel(engineOpts []design.NativeSelectOption[string]) {
	st := &s.serviceParams
	if !hasSelectOption(engineOpts, st.engine) {
		st.engine = cmp.Or(s.defaultServiceEngineChoice(), engineOpts[0].Value)
	}
	formatHint := tr(serviceParamsFormatKeyForFamily(s.serviceParamsEngineFamily(st.engine)))
	s.engineSelectField("service-params-engine-select", tr("common.engine"), formatHint, &st.engine, engineOpts)
	if st.mode == serviceParamsModePreset {
		factGrid([]factGridItem{{
			Label:      tr("common.model"),
			Value:      st.model,
			SingleLine: true,
			FullWidth:  true,
			Leading:    func() { renderBrandModelIcon(s.modelIconHint(st.model), 14) },
		}}, factGridOptions{MaxCols: 2, MinColWidth: 180})
		return
	}
	modelOpts := s.compatibleModelSelectOptions(st.engine)
	if len(modelOpts) == 0 {
		st.model = ""
		noticeBanner(noticeBannerOptions{
			Key: "service-params-no-compat-models", Kind: design.StateWarning, Size: bannerCompact, Message: trf("services.params.no_compat_models", "format", formatHint),
			Actions: func() {
				sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("downloads.action.download_compatible_models")).OnClick(func() {
					engName := st.engine
					st.open = false
					s.browseModelsForEngine(engName, s.modelsReturnToServiceDrawer())
					s.notify()
				})
			},
		})
		return
	}
	if !hasSelectOption(modelOpts, st.model) {
		st.model = s.defaultServiceModelForEngine(st.engine)
	}
	countHint := pick(len(modelOpts) == 1, tr("services.params.compat_models_one"), trf("services.params.compat_models_many", "count", strconv.Itoa(len(modelOpts))))
	modelMeta := ""
	if m, ok := s.findModelAsset(st.model); ok {
		modelMeta = formatModelCompactMeta(m)
	}
	s.modelSelectField("service-params-model-select", tr("common.model"), joinParts(appendNonEmpty([]string{countHint}, modelMeta)), &st.model, modelOpts)
}

func (s *viewState) renderServiceParamsPresetBar(modelAsset core.ModelAsset, hasModel, valid bool) {
	t, st := design.TokensOf(), &s.serviceParams
	presets := s.lookupServicePresets(st.model, st.engine)
	presetOpts := []design.NativeSelectOption[string]{{Value: "", Label: tr("services.params.preset.default")}}
	for _, p := range presets {
		if name := strings.TrimSpace(p.PresetName); name != "" {
			presetOpts = append(presetOpts, design.NativeSelectOption[string]{Value: name, Label: name})
		}
	}
	if choice := strings.TrimSpace(st.presetChoice); choice != "" && !hasSelectOption(presetOpts, choice) {
		presetOpts = append(presetOpts, design.NativeSelectOption[string]{Value: choice, Label: choice})
		st.presetChoice = choice
	} else if !hasSelectOption(presetOpts, st.presetChoice) {
		st.presetChoice = ""
	}

	bindSignal(&st.presetChoice, true, func(choice string) {
		if choice == "" {
			if def, ok := s.lookupServicePreset(st.model, st.engine); ok && strings.TrimSpace(def.PresetName) == "" {
				s.populateServiceParamsFromPreset(def)
			} else {
				s.resetServiceParamsToDefault()
			}
			return
		}
		for _, p := range s.lookupServicePresets(st.model, st.engine) {
			if strings.TrimSpace(p.PresetName) == choice {
				s.populateServiceParamsFromPreset(p)
				st.presetChoice = strings.TrimSpace(p.PresetName)
				break
			}
		}
	})

	vStack(t.Space.Rel.Atomic, func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				selectField(tr("services.params.preset.label"), "", &st.presetChoice, presetOpts)
			})
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				outlineIconButton(remixicon.Plus, tr("services.params.preset.save_as")).OnClick(func() {
					st.savingNamedPreset = !st.savingNamedPreset
					s.notify()
				})
				outlineIconButton(remixicon.RotateCw, tr("services.params.action.reset_defaults")).OnClick(func() {
					s.resetServiceParamsToDefault()
					s.notify()
				})
			})
		})
		collapseReveal("service-params-save-named", st.savingNamedPreset, t.Space.Rel.Atomic, func() {
			draftSig := bindSignal(&st.namedPresetDraft, false)
			saveNamed := func() {
				liveReq, liveErr := s.parseServiceParamsRequest(modelAsset, hasModel)
				if liveErr != "" || strings.TrimSpace(draftSig.Peek()) == "" {
					s.notify()
					return
				}
				if s.saveServicePresetWithName(liveReq, draftSig.Peek()) {
					st.savingNamedPreset, st.namedPresetDraft = false, ""
				}
				s.notify()
			}
			hRow(t.Space.Rel.Tight, func() {
				studioTextBox(&st.namedPresetDraft, design.TextBoxOptions{
					Placeholder: tr("services.params.preset.name_placeholder"),
					OnSubmit: func() {
						if valid && strings.TrimSpace(draftSig.Peek()) != "" {
							saveNamed()
						}
					},
				}).Key("service-params-named-preset").Style(style.Grow(1), style.MinWidth(0)).Label(tr("common.preset_name"))
				sizedButton(design.ButtonSecondary, design.SizeMD, tr("common.save")).
					Disabled(func() bool { return !valid || strings.TrimSpace(draftSig.Get()) == "" }).
					OnClick(saveNamed)
			})
		})
	}).Key("service-params-preset-bar-box")
}
