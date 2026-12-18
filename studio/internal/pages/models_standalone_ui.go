package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func standaloneSvcErrorSig(svc core.EngineState) string {
	var errCode, errMsg, errDetail string
	if svc.Error != nil {
		errCode, errMsg = svc.Error.Code, svc.Error.Message
		errDetail = stringDetail(svc.Error.Details, "detail") + "|" + stringDetail(svc.Error.Details, "log_tail")
	}
	return strings.Join([]string{
		svc.ServiceID, svc.StartedAt, strconv.FormatInt(svc.StartTicks, 10),
		strconv.FormatInt(svc.Pid, 10), svc.LogPath, errCode, errMsg, errDetail,
	}, "|")
}

func (st *standaloneServeState) dismissSvcError(model string, svc core.EngineState) {
	if model != "" {
		setMap(&st.dismissedSvcErrors, model, standaloneSvcErrorSig(svc))
	}
}

func (st *standaloneServeState) isSvcErrorDismissed(model string, svc core.EngineState) bool {
	if model == "" || len(st.dismissedSvcErrors) == 0 {
		return false
	}
	sig, ok := st.dismissedSvcErrors[model]
	return ok && sig == standaloneSvcErrorSig(svc)
}

func (s *viewState) standaloneDrawer() {
	drawer(&s.standalone.drawerOpen, drawerOptions{Title: tr("common.action.start_model_service")}, func(_ ui.Element) {
		model, ok := s.findModelAsset(s.standalone.modelName)
		if !ok {
			s.standalone.drawerOpen = false
			return
		}
		s.verifyTaskEngines()
		engineOptions := s.standaloneEngineOptions(model)
		if len(engineOptions) > 0 && !hasSelectOption(engineOptions, s.standalone.engineName) {
			s.standalone.engineName = firstStandaloneEngine(engineOptions)
		}
		customCtxSig := bindSignal(&s.standalone.customContext, false)
		computeStandaloneMetrics := func() (int64, string, core.ServiceMemoryBudget, serviceMemoryBarOptions, string, bool) {
			s.standalone.customContext = customCtxSig.Get()
			ctxVal, ctxErr := s.resolvedStandaloneContext(model)
			budget, weightsGB, _ := s.estimateLocalMemoryBudgetWithFactor(model.Name, s.standalone.engineName, pick(ctxVal > 0, ctxVal, int64(8192)), nil, 1.0)
			engFamily := s.serviceParamsEngineFamily(s.standalone.engineName)
			memBarOpts := serviceMemoryBarOptions{
				CanLowerContext: engineSupportsContextTuning(engFamily) && weightsGB <= budget.RemainingGB+1e-6,
				OnRefresh:       s.drawerMemoryRefreshAction(),
			}
			memErr := ""
			if !budget.Known {
				memErr = s.standaloneMemoryShortfall(model)
			}
			canStart := len(engineOptions) > 0 && s.standalone.engineName != "" && ctxErr == "" && (!budget.Known || budget.Enough) && memErr == "" && !s.busy && !s.standalone.isPreparing(model.Name)
			return ctxVal, ctxErr, budget, memBarOpts, memErr, canStart
		}
		drawerScrollScaffold("standalone-drawer-scroll", func() {
			keyValueRowWithIcon(tr("common.model"), modelLabel(model), false, func() {
				renderBrandModelIcon(modelLabel(model)+" "+s.modelIconHint(model.Name), 15)
			})
			ui.Column().Key("standalone-drawer-engine-slot").Style(style.Width(style.Fill), style.MinHeight(62), sizeHeightTransition()).Children(func() {
				if len(engineOptions) == 0 {
					if s.checks.Checking > 0 {
						ui.Text(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
					} else if !s.engineVerifyPending {
						compactNotice(stateWarning, tr("models.serve.drawer.no_engine"))
					}
				} else {
					s.engineSelectField("standalone-drawer-engine-select", tr("common.engine"), "", &s.standalone.engineName, engineOptions)
				}
			})
			ctxHint := ""
			if model.ContextLength != nil && *model.ContextLength > 0 {
				ctxHint = trf("models.serve.drawer.context_limit", "limit", strconv.FormatInt(*model.ContextLength, 10))
			}
			selectFieldStableHint(tr("common.context_length"), ctxHint, &s.standalone.contextPreset, standaloneContextOptions(model))
			collapseReveal("standalone-drawer-custom-ctx", s.standalone.contextPreset == standaloneCustomContext, 0, func() {
				field(tr("models.serve.drawer.context_custom_label"), &s.standalone.customContext)
			})
			ui.Dynamic(func() {
				_, ctxErr, budget, memBarOpts, memErr, _ := computeStandaloneMetrics()
				compactNoticeReveal("standalone-drawer-ctx-err", ctxErr != "", 0, stateWarning, ctxErr)
				collapseReveal("standalone-drawer-mem-budget", budget.Known, 0, func() { s.serviceMemoryBudgetBarWithOptions(budget, memBarOpts) })
				compactNoticeReveal("standalone-drawer-mem-err", !budget.Known && memErr != "", 0, stateWarning, memErr)
			})
		}, func() {
			button(tr("common.cancel")).OnClick(func() {
				s.standalone.drawerOpen = false
				s.notify()
			})
			ui.Dynamic(func() {
				ctxVal, _, _, _, _, canStart := computeStandaloneMetrics()
				primaryButton(tr("common.action.start_model")).Disabled(!canStart).OnClick(func() {
					s.launchStandalone(model.Name, s.standalone.engineName, ctxVal)
					s.notify()
				})
			})
		})
	})
}

func (s *viewState) standaloneDialogs() {
	switchTitle := tr("models.serve.switch.title")
	confirmAlertDialog(&s.standalone.switchConfirm, switchTitle, switchTitle, trf("models.serve.switch.message", "model", s.standalone.switchModel), tr("models.serve.action.switch_confirm"), "", false,
		func() {
			targetName, prefill, action := s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction
			s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction = false, "", false, nil
			if action == nil {
				action = func() {
					if target, ok := s.findModelAsset(targetName); ok {
						s.openStandaloneDrawer(target, prefill)
					}
				}
			}
			s.stopActiveServiceThen(action)
			s.notify()
		},
		func() {
			s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction = false, "", false, nil
			s.notify()
		},
	)

	activeCount := len(s.activeStandaloneServices())
	titleKey, confirmKey, handoffMsg := "models.serve.handoff.title", "models.serve.handoff.confirm", tr("models.serve.handoff.message")
	if activeCount > 1 {
		titleKey, confirmKey = "models.serve.handoff.multi_title", "models.serve.handoff.multi_confirm"
		handoffMsg = trf("models.serve.handoff.multi_message", "count", strconv.Itoa(activeCount))
	}
	handoffTitle := tr(titleKey)
	confirmAlertDialog(&s.standalone.benchmarkConfirm, handoffTitle, handoffTitle, handoffMsg, tr(confirmKey), "", false,
		func() {
			next := s.standalone.benchmarkAction
			s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = false, nil
			s.stopActiveServiceThen(next)
			s.notify()
		},
		func() {
			s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = false, nil
			s.notify()
		},
	)
}

func standaloneBadgeMinWidth() float32 {
	c := ui.Current()
	return dotBadgeMinWidth(c.Theme().Rem(.86), 12+tokens().Space.Rel.Atomic,
		tr("models.serve.badge.preparing"),
		tr("models.serve.badge.starting"),
		tr("models.serve.badge.running"),
		tr("models.serve.badge.stopping"),
		tr("models.serve.badge.failed"),
	)
}

func (s *viewState) renderModelStandaloneBadge(m core.ModelAsset) {
	if !m.Available {
		inlineBadge(tr("common.unavailable"), stateWarning, badgeOptions{Style: badgeDot, Size: sizeSM})
		return
	}
	minW := standaloneBadgeMinWidth()
	switch rowState, _, _, _, _ := s.standaloneRowState(m); rowState {
	case "preparing", "starting", "running", "stopping":
		inlineBadge(tr("models.serve.badge."+rowState), pick(rowState == "running", stateSuccess, stateActive), badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(minW))
	case "failed":
		inlineBadge(tr("models.serve.badge.failed"), stateDanger, badgeOptions{Style: badgeDot, Size: sizeSM}).Style(style.MinWidth(minW))
	}
}

type modelStandaloneSubrow struct {
	rowState, endpoint, logPath, webURL, errSummary string
	svc                                             core.EngineState
	webOK, hasLastErr                               bool
	apiErr                                          *core.ApiError
}

func (sub modelStandaloneSubrow) visible() bool {
	switch sub.rowState {
	case "preparing", "starting", "running", "stopping":
		return sub.endpoint != "" || sub.rowState == "running"
	case "failed":
		return sub.errSummary != "" || sub.logPath != "" || sub.hasLastErr
	default:
		return false
	}
}

func (s *viewState) prepareModelStandaloneSubrow(m core.ModelAsset) modelStandaloneSubrow {
	if !m.Available {
		return modelStandaloneSubrow{}
	}
	rowState, svc, endpoint, logPath, canWebUI := s.standaloneRowState(m)
	sub := modelStandaloneSubrow{rowState: rowState, svc: svc, endpoint: endpoint, logPath: logPath}
	switch rowState {
	case "preparing", "starting", "running", "stopping":
		if canWebUI {
			sub.webURL, sub.webOK, _ = serviceWebUIInfo(svc)
		}
	case "failed":
		lastErr := s.standalone.lastErrors[m.Name]
		sub.hasLastErr = lastErr != nil
		sub.apiErr = pick(lastErr != nil, lastErr, svc.Error)
		if sub.apiErr != nil {
			sub.errSummary = apiErrorSummary(sub.apiErr)
		}
	}
	return sub
}

func (s *viewState) renderModelStandaloneSubrow(m core.ModelAsset, sub modelStandaloneSubrow) {
	if !sub.visible() {
		return
	}
	t := tokens()
	ui.Column().Key("standalone-subrow-inner-"+installedModelKey(m)).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
		switch sub.rowState {
		case "preparing", "starting", "running", "stopping":
			studioTooltipGroup(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
				if sub.endpoint != "" {
					epEl := captionNum(sub.endpoint).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
					studioTooltipIfTruncated(epEl, sub.endpoint, sub.endpoint, t.Type.Caption, false)
				} else {
					ui.Box().Style(style.Grow(1))
				}
				if sub.rowState == "running" {
					chatLabel := tr("models.serve.action.chat")
					tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, chatLabel).
						Label(chatLabel + " · " + m.Name).Style(style.NoShrink(true)).Disabled(s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(sub.svc))).
						OnClick(func() {
							s.openChatForService(sub.svc)
							s.notify()
						})
				}
			})
		case "failed":
			studioTooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				if sub.errSummary != "" {
					design.Icon(remixicon.CircleAlert).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(stateColor(stateDanger))).Role(ui.RoleNone)
					txtEl := ui.Text(sub.errSummary).Style(style.FontSize(t.Type.Caption), style.TextColor(stateColor(stateDanger)), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					studioTooltipIfTruncated(txtEl, sub.errSummary, sub.errSummary, t.Type.Caption, false)
				} else {
					ui.Box().Style(style.Grow(1))
				}
				if sub.apiErr != nil {
					s.mlxRepairModelCardAction(m, sub.apiErr)
				}
				if sub.apiErr != nil {
					dismissLabel := tr("models.serve.action.dismiss_error")
					cardGhostIconButton(remixicon.X, dismissLabel).Label(dismissLabel + " · " + m.Name).OnClick(func() {
						s.standalone.setLastError(m.Name, nil)
						if sub.svc.State == "failed" {
							s.standalone.dismissSvcError(m.Name, sub.svc)
						}
						s.notify()
					})
				}
			})
		}
	})
}

func (s *viewState) renderModelStandalonePrimaryAction(m core.ModelAsset, canConfigure bool) {
	if !m.Available {
		return
	}
	rowState, _, _, _, _ := s.standaloneRowState(m)
	switch rowState {
	case "preparing":
		t, prepLabel, sz := tokens(), tr("models.serve.badge.preparing"), squareIconButtonSize()
		b := ui.ButtonBase().Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.Radius(max(t.Radius.SM, t.Radius.Control-2)), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center), style.Background(t.Color.AccentSubtleBg), style.BorderWidth(1), style.BorderColor(t.Color.Accent.Alpha(.28)), style.TextColor(t.Color.Accent)).
			Label(prepLabel + " · " + m.Name).Disabled(true)
		b.Children(func() { dotLoader(dots.PatternOrbit, 14, t.Color.Accent, prepLabel) })
		studioTooltip(b, prepLabel)
		return
	case "starting", "running", "stopping":
		reason := pick(rowState == "stopping", tr("models.serve.badge.stopping"), pick(s.busy, tr("models.action.blocked.busy"), ""))
		modelRowButton(cardActiveDangerIconButton, remixicon.Square, tr("common.stop"), m.Name, reason, func() {
			s.pendingDestructive = destructiveRequest{kind: string(destructiveStopStandalone), id: m.Name}
			s.notify()
		})
		return
	}
	retry := rowState == "failed"
	label := tr(pick(retry, "common.retry", "common.start"))
	render := pick(retry, cardGhostIconButton, cardPrimaryIconButton)
	icon := pick(retry, remixicon.RotateCw, remixicon.Play)
	reason := s.standaloneStartBlockReason()
	if reason == "" && s.serveProbing {
		reason = tr("models.serve.blocked.probing")
	}
	if reason == "" && !canConfigure {
		reason = tr("models.serve.drawer.no_engine")
	}
	modelRowButton(render, icon, label, m.Name, reason, func() {
		s.requestStandaloneStart(m, retry)
		s.notify()
	})
}

func (s *viewState) standaloneStopDialog() {
	targetModel := pick(destructiveKind(s.pendingDestructive.kind) == destructiveStopStandalone, s.pendingDestructive.id, "")
	var targetID string
	displayModel, disabled := targetModel, !s.idleForEngineStop()
	if targetModel != "" {
		if m, ok := s.findModelAsset(targetModel); ok {
			rowState, svc, _, _, _ := s.standaloneRowState(m)
			targetID, displayModel = svc.ServiceID, cmp.Or(s.serviceModelTitle(svc), displayModel)
			if rowState != "starting" && rowState != "running" {
				disabled = true
			}
		} else {
			disabled = true
		}
	}
	s.destructiveDialogModal(destructiveOption{
		kind: destructiveStopStandalone, id: targetModel, label: tr("common.confirm.stop_engine.label"),
		confirmLabel: tr("services.card.stop_confirm_action"),
		prompt:       trf("services.card.stop_confirm_prompt", "model", displayModel), disabled: disabled,
	}, func() {
		if targetID != "" {
			s.stopManagedServiceByID(targetID)
		} else {
			s.stopStandaloneService()
		}
		s.notify()
	})
}

func (s *viewState) appendInstalledModelMenuLinks(items []moreMenuItem, title string, links []modelHomepageLink) []moreMenuItem {
	for _, link := range links {
		u, src := link.URL, link.SourceLabel
		if u == "" {
			continue
		}
		lbl := trf("models.card.homepage_label", "name", title)
		if src != "" {
			lbl = trf("models.card.homepage_source_label", "source", src, "name", title)
		}
		items = append(items, moreMenuItem{
			Label:   lbl,
			Icon:    remixicon.Globe,
			OnClick: func() { s.openDownloadURL(title, u) },
		})
	}
	return items
}

func (s *viewState) installedModelMoreItems(m core.ModelAsset, titleText string, engines modelEngineChoices, homepages []modelHomepageLink, sub modelStandaloneSubrow, pending *pendingAssetDelete) []moreMenuItem {
	var items []moreMenuItem
	if sub.rowState == "preparing" || sub.rowState == "starting" || sub.rowState == "running" || sub.rowState == "stopping" {
		if sub.endpoint != "" {
			items = append(items, moreMenuItem{Label: tr("engine.action.copy_endpoint"), Icon: remixicon.Copy, OnClick: func() { s.copyServiceEndpoint(sub.svc) }})
		}
		if sub.webOK {
			items = append(items, moreMenuItem{Label: tr("common.action.open_web_ui"), Icon: remixicon.ExternalLink, OnClick: func() { s.openEngineWebUI(sub.webURL) }})
		}
	}
	if sub.logPath != "" {
		items = append(items, moreMenuItem{Label: tr("common.action.open_log"), Icon: remixicon.FileText, OnClick: func() { s.openEngineCardLog(sub.logPath) }})
	}
	firstModelSection := len(items) > 0
	addModelItem := func(it moreMenuItem) {
		if firstModelSection {
			it.DividerBefore = true
			firstModelSection = false
		}
		items = append(items, it)
	}
	if m.Path != "" {
		addModelItem(moreMenuItem{Label: tr("models.card.open_dir_action"), Icon: remixicon.FolderOpen, Disabled: s.busy, OnClick: func() { s.revealAsset("model", m.Name) }})
		addModelItem(moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { copyStudioText(m.Path) }})
	}
	if m.Available && len(engines.ready)+len(engines.install) >= 2 {
		addModelItem(moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}})
	}
	if m.Available && len(engines.ready) > 0 {
		if eng, _ := s.cardEngine(m, engines); engines.speed(eng).ReportRef != "" {
			reportRef := engines.speed(eng).ReportRef
			addModelItem(moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileText, OnClick: func() { s.openReport(reportRef) }})
		}
	}
	items = s.appendInstalledModelMenuLinks(items, titleText, homepages)
	if m.Deletable {
		items = append(items, moreMenuItem{
			Label: trf("models.action.delete_label", "name", m.Name), Icon: remixicon.Trash, Danger: true,
			Disabled: s.busy || pending.inspecting, DividerBefore: len(items) > 0,
			OnClick: func() {
				s.openDeleteConfirm(pending, assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes})
			},
		})
	}
	return items
}

func (s *viewState) remoteInstalledModelMoreItems(node core.NodeSnapshot, m core.ModelAsset, name string, engines modelEngineChoices, homepages []modelHomepageLink, pending *pendingAssetDelete) []moreMenuItem {
	var items []moreMenuItem
	if m.Path != "" {
		items = append(items, moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { copyStudioText(m.Path) }})
	}
	if m.Available && len(engines.ready)+len(engines.install) >= 2 {
		items = append(items, moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}})
	}
	items = s.appendInstalledModelMenuLinks(items, name, homepages)
	if m.Deletable {
		items = append(items, moreMenuItem{
			Label: tr("nodes.lib.delete_remote_asset"), Icon: remixicon.Trash, Danger: true,
			Disabled: !node.Online || s.busy, DividerBefore: len(items) > 0,
			OnClick: func() {
				s.openRemoteDeleteConfirm(pending, node.Record.NodeID, "model", name, m.Path, m.DeletePath, m.SizeBytes)
			},
		})
	}
	return items
}
