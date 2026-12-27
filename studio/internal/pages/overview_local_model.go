package pages

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type overviewLocalModelCandidate struct {
	model           core.ModelAsset
	sourceKind      string
	preferredEngine string
	assessment      core.DualLayerMemoryAssessment
}

func (s *viewState) overviewPreferredLocalModel() (overviewLocalModelCandidate, bool) {
	reg := s.activeRegistry()
	avail := keepWhere(reg.Models, func(m core.ModelAsset) bool { return m.Available })
	if len(avail) == 0 {
		return overviewLocalModelCandidate{}, false
	}

	dlModel, dlAt, hasDL := s.latestCompletedModelForActiveNode()

	var usedModel core.ModelAsset
	var usedAt time.Time
	var usedEng string
	hasUsed := false
	for i, p := range s.activeRecentServices() {
		m, ok := findOne(avail, func(x core.ModelAsset) bool { return x.Name == p.Model })
		if !ok {
			continue
		}
		ts := parseStudioTimestamp(p.LastStartedAt)
		if !hasUsed || ts.After(usedAt) || (ts.Equal(usedAt) && i == 0 && usedAt.IsZero()) {
			usedModel, usedAt, usedEng, hasUsed = m, ts, p.Engine, true
		}
	}
	if !hasUsed && strings.TrimSpace(s.standalone.lastModel) != "" {
		if m, ok := findOne(avail, func(x core.ModelAsset) bool { return x.Name == s.standalone.lastModel }); ok {
			usedModel, hasUsed = m, true
		}
	}

	prefModel, prefEng, prefKind := "", "", "installed"
	switch {
	case hasDL && hasUsed:
		if usedAt.After(dlAt) {
			prefModel, prefEng, prefKind = usedModel.Name, usedEng, "recent_used"
		} else {
			prefModel, prefKind = dlModel.Name, "recent_download"
		}
	case hasDL:
		prefModel, prefKind = dlModel.Name, "recent_download"
	case hasUsed:
		prefModel, prefEng, prefKind = usedModel.Name, usedEng, "recent_used"
	}

	if sel := s.selectDefaultRunnableModel(prefModel, prefEng, 0); sel.Found {
		kind := "installed"
		if sel.Model.Name == prefModel && prefKind != "installed" {
			kind = prefKind
		} else if hasUsed && sel.Model.Name == usedModel.Name {
			kind = "recent_used"
		} else if hasDL && sel.Model.Name == dlModel.Name {
			kind = "recent_download"
		}
		return overviewLocalModelCandidate{
			model:           sel.Model,
			sourceKind:      kind,
			preferredEngine: sel.Engine.Name,
			assessment:      sel.Assessment,
		}, true
	}

	switch prefKind {
	case "recent_used":
		return overviewLocalModelCandidate{model: usedModel, sourceKind: "recent_used", preferredEngine: usedEng}, true
	case "recent_download":
		return overviewLocalModelCandidate{model: dlModel, sourceKind: "recent_download"}, true
	}

	inv := s.modelEngineInventory(reg.Engines)
	if readyM, ok := findOne(avail, func(m core.ModelAsset) bool { return len(s.modelEngineChoices(m, inv).ready) > 0 }); ok {
		return overviewLocalModelCandidate{model: readyM, sourceKind: "installed"}, true
	}
	return overviewLocalModelCandidate{model: avail[0], sourceKind: "installed"}, true
}

func (s *viewState) renderOverviewLocalModelCard(isRemote bool, _ core.NodeSnapshot) {
	active, preparing := s.effectiveManagedServices(), s.pendingStandalonePreparations()
	if len(active) > 0 || len(preparing) > 0 {
		return
	}
	cand, ok := s.overviewPreferredLocalModel()
	if !ok {
		return
	}
	t, reg, nodeID := design.TokensOf(), s.activeRegistry(), s.activeNodeID()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	m := cand.model
	inv := s.modelEngineInventory(reg.Engines)
	ch := s.modelEngineChoices(m, inv)
	title := cmp.Or(strings.TrimSpace(m.Name), modelLabel(m))
	sizeVal := ""
	if m.SizeBytes != nil && *m.SizeBytes > 0 {
		sizeVal = pick(isRemote, formatDownloadBytes(*m.SizeBytes), compactAssetBytes(*m.SizeBytes))
	}
	quant := inferModelQuantBadge(title)
	sourceBadgeKey := map[string]string{
		"recent_download": "overview.local_ready.badge.recent_download",
		"recent_used":     "overview.local_ready.badge.recent_used",
		"installed":       "overview.local_ready.badge.installed",
	}[cand.sourceKind]
	ident := s.modelIdentityForAsset(m, nil)
	specs := nonEmptyStrings(ident.Org, core.ModelFormatLabel(m.Format), quant, sizeVal, tr(sourceBadgeKey))

	var chosenEng core.EngineAsset
	hasReady := len(ch.ready) > 0
	if hasReady {
		if cand.preferredEngine != "" {
			if matched, found := findOne(ch.ready, func(e core.EngineAsset) bool { return e.Name == cand.preferredEngine }); found {
				chosenEng = matched
			}
		}
		if chosenEng.Name == "" {
			chosenEng, _ = s.cardEngine(m, ch)
		}
	} else if len(ch.install) > 0 {
		chosenEng = ch.install[0]
	}

	assess := cand.assessment
	if !assess.Live.Known && chosenEng.Name != "" {
		assess = s.assessDualLayerMemoryFor(m, chosenEng.Name, defaultServiceContextSize(s.recommendedStandaloneContextFor(m, chosenEng.Name)), nil, nil, core.ServiceIDFor(m.Name, chosenEng.Name))
	}

	workbenchSection(g.Tight, tr("overview.local_ready.heading"), func() {
		trailingIconButton(design.ButtonGhost, tr("downloads.action.view_installed"), remixicon.ArrowRight).Style(noShrink, style.Margin(0, -design.TactileButtonMetricsFor(design.SizeMD).IconPaddingX, 0, 0)).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
	}, func() {
		card := design.ApplyMaterial(ui.Column().Key("overview-local-model-card-"+nodeID).Role(ui.RoleGroup).Label(tr("overview.local_ready.heading")).Style(wFill, style.Gap(g.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX), styleIf(hasReady && (!assess.Live.Known || assess.Live.RunnableNow), border1(c.Accent.Alpha(0.24)))), design.MaterialCard)
		card.Children(func() {
			rowOf(g.Group, func() {
				modelIconBox(resolveRichModelBrandIconHint(ident.Org, title), installedModelIconSize, t.Radius.Control)
				vStack(g.Atomic, func() {
					hWrap(g.Tight, func() {
						te := ui.Text(title).Style(style.FontSize(ty.CardTitle), style.FontWeight(700), style.TextColor(c.FgPrimary), style.MinWidth(0), style.Shrink(1), style.MaxLines(2), style.LineHeight(1.32)).TruncateMiddle()
						design.TooltipIfTruncated(te, title, title, ty.CardTitle, true)
					})
					if len(specs) > 0 || ident.Derived != nil {
						hWrapCenter(g.Tight, func() {
							for _, sp := range specs {
								captionNum(sp).Style(singleMin0)
							}
							renderDerivedFromInline(ident.Derived, c.FgSecondary)
						})
					}
					if assess.Live.Known || assess.Hardware.Known {
						renderDualLayerMemoryBadges(assess)
					}
				}).Style(growMin0)
			}, wFill, style.Align(style.Start))

			cardDivider()

			rowOf(g.Tight, func() {
				ui.Row().Style(growMin0, style.Align(style.Center), style.Gap(g.Atomic)).Children(func() {
					if chosenEng.Name != "" {
						engLbl := modelEngineLabel(chosenEng)
						renderBrandEngineIcon(chosenEng.Family, 14, pick(hasReady, c.FgSecondary, c.FgTertiary))
						secondaryCaption(trf(pick(hasReady, "overview.local_ready.engine_ready", "overview.local_ready.engine_missing"), "engine", engLbl)).Style(singleMin0).TruncateMiddle()
					} else if ch.checking {
						inlineBadge(tr("engine.badge.checking"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
					} else {
						secondaryCaption(tr("models.card.no_compatible_engine"))
					}
				})
				hWrapCenter(g.Tight, func() {
					switch {
					case hasReady:
						rsn := pick(isRemote, "", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), "")))
						dis := rsn != "" || s.busy || !s.activeNodeOnline()
						emitIf(engineSupportsOptimization(chosenEng.Family, isRemote), func() {
							leadingIconButton(design.ButtonGhost, remixicon.SlidersHorizontal, tr("sweep.entry.overview_action")).Key("overview-local-optimize").Style(noShrink).Disabled(s.busy || !s.activeNodeOnline()).OnClick(s.withNotify(func() { s.openOptimizePage(chosenEng.Name, m.Name, true) }))
						})
						outlineButton(tr("overview.rec.action.configure_run")).Style(noShrink).Disabled(dis).OnClick(s.withNotify(func() { s.openServiceParamsDrawerForModelEngine(m, chosenEng.Name) }))
						btnVar := pick(!assess.Live.Known || assess.Live.RunnableNow, design.ButtonPrimary, design.ButtonSecondary)
						btn := sizedIconLabelButton(btnVar, design.SizeMD, buttonIconLeading, remixicon.Play, tr("common.action.start_model")).Style(noShrink).Disabled(dis).OnClick(s.withNotify(func() { s.launchModelWithBudgetFallback(m, chosenEng.Name) }))
						design.WithDisabledTooltip(rsn, func() ui.Element { return btn })
					case ch.checking:
						outlineButton(tr("engine.badge.checking")).Style(noShrink).Disabled(true)
					case len(ch.install) > 0:
						engLbl := modelEngineLabel(chosenEng)
						ghostButton(tr("downloads.action.view_installed")).Style(noShrink).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
						sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.Download, trf("models.card.install_engine", "engine", engLbl)).Style(noShrink).Disabled(!s.activeNodeOnline() || s.busy).OnClick(s.withNotify(func() { s.openModelEngineInstall(chosenEng, ch.releases[chosenEng.Name]) }))
					default:
						ghostButton(tr("downloads.action.view_installed")).Style(noShrink).OnClick(s.withNotify(func() { s.openInstalledModel(m) }))
					}
				}).Style(style.Justify(style.End), noShrink)
			}, wFill, style.Wrap(true), style.Align(style.Center), style.Justify(style.SpaceBetween))
		})
	}).Key("overview-local-ready-" + nodeID)
}

func (s *viewState) openLocalModelDirModal() {
	s.modelLibrary.linkLocalDirDraft = ""
	s.modelLibrary.linkLocalDirOpen = true
}

func (s *viewState) localModelDirDialog() {
	if s.remoteView() {
		s.modelLibrary.linkLocalDirOpen = false
		return
	}
	st := &s.modelLibrary
	title := tr("models.link_dir.title")
	studioDialog(&st.linkLocalDirOpen, design.DialogOptions{Label: title}, func(panel ui.Element) {
		t := design.TokensOf()
		g, c, ty := t.Space.Rel, t.Color, t.Type
		panel.Style(style.Width(currentTheme().Space(124)), style.MaxWidth(style.Percent(92)))
		draftSig := bindSignal(&st.linkLocalDirDraft, false)
		prim := emptyText(s.settings.Effective.ModelsRoot)
		extra := slices.DeleteFunc(slices.Clone(s.registry.ModelRoots), func(d string) bool { return strings.TrimSpace(prim) != "" && sameModelRoot(d, prim) })
		sug := s.suggestedDirsForView()
		closeModal := s.flagClick(&st.linkLocalDirOpen, false)
		submitPath := s.withNotify(func() {
			p := strings.TrimSpace(draftSig.Peek())
			if p == "" || pathError(p) != "" {
				return
			}
			st.linkLocalDirDraft = ""
			st.linkLocalDirOpen = false
			s.addExtraModelsRoot(p)
		})
		chooseFolder := s.withNotify(func() {
			st.linkLocalDirOpen = false
			s.pickExtraModelsRoot(cmp.Or(strings.TrimSpace(draftSig.Peek()), prim))
		})

		hdr := func() {
			hWrapCenter(g.Tight, func() {
				heading(title, 2)
				smBadge(tr("models.link_dir.readonly_badge"), design.StateInfo, badgeSoft)
			})
		}
		body := func() {
			vStack(g.Group, func() {
				noticeBanner(noticeBannerOptions{
					Key:          "link-local-dir-readonly-notice",
					Kind:         design.StateInfo,
					Size:         bannerCompact,
					Message:      tr("models.link_dir.notice"),
					NoTransition: true,
				})
				ui.Dynamic(func() {
					cur := draftSig.Get()
					st.linkLocalDirDraft = cur
					errMsg := pick(strings.TrimSpace(cur) != "", pathError(cur), "")
					f := ui.Field(tr("models.link_dir.path_label"), func() {
						studioTextBox(&st.linkLocalDirDraft, design.TextBoxOptions{
							Placeholder: tr("models.link_dir.path_placeholder"),
							OnSubmit:    submitPath,
						}).Key("link-local-dir-path-input").Style(wFill)
					})
					emitIf(errMsg != "", func() { f.Error(errMsg) })
				})
				emitIf(len(sug) > 0, func() {
					vStack(g.Atomic, func() {
						secondaryCaption(tr("models.roots.suggested"))
						hWrap(g.Tight, func() {
							for _, d := range sug {
								d := d
								btn := sizedButton(design.ButtonOutline, design.SizeSM, suggestedDirButtonText(d)).
									Label(trf("models.roots.add_suggested_label", "label", d.Label)).
									Description(d.Path).
									Disabled(s.busy).
									OnClick(s.withNotify(func() {
										st.linkLocalDirOpen = false
										s.addExtraModelsRoot(d.Path)
									}))
								design.Tooltip(btn, d.Path)
							}
						})
					})
				})
				emitIf(len(extra) > 0, func() {
					vStack(g.Atomic, func() {
						secondaryCaption(tr("models.link_dir.existing_heading"))
						cardInsetWell(vStack(0, func() {
							for i, d := range extra {
								d := d
								emitIf(i > 0, func() { cardDivider() })
								fillRow(g.Tight, func() {
									svgGlyph(remixicon.Folder, 14, c.FgSecondary)
									dirEl := txtOf(compactDisplayPath(d, 2), ty.Caption, c.FgPrimary, growMin0, style.SingleLine(true)).TruncateMiddle()
									design.Tooltip(dirEl, d)
									outlineIconButton(remixicon.X, tr("models.roots.remove")).
										Label(trf("models.roots.remove_label", "dir", d)).
										Disabled(s.busy).
										OnClick(s.withNotify(func() { s.mutateExtraModelsRoot(d, true) }))
								}).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
							}
						}))
					})
				})
			})
		}
		ftr := func() {
			vStack(g.Tight, func() {
				hCenter(g.Atomic, func() {
					svgGlyph(remixicon.CircleCheck, 13, c.FgSecondary)
					capTxt(tr("models.link_dir.footer_note"), c.FgSecondary, style.MinWidth(0))
				}).Style(wFill)
				dialogActionsRow(func() {
					button(tr("common.cancel")).OnClick(closeModal)
					emitIf(s.canBrowse(), func() {
						outlineIconLabelBtn := sizedIconLabelButton(design.ButtonOutline, design.SizeMD, buttonIconLeading, remixicon.FolderOpen, tr("models.link_dir.action_choose")).Disabled(s.busy).OnClick(chooseFolder)
						_ = outlineIconLabelBtn
					})
					ui.Dynamic(func() {
						cur := strings.TrimSpace(draftSig.Get())
						canMount := cur != "" && pathError(cur) == "" && !s.busy
						primaryButton(tr("models.link_dir.action_mount")).Disabled(!canMount).OnClick(submitPath)
					})
				})
			}).Style(wFill)
		}
		design.DialogScrollScaffold("link-local-model-dir", hdr, body, ftr)
	})
}
