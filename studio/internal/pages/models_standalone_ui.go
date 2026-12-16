package pages

import (
	"cmp"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) standaloneDrawer(c *ui.Context) {
	drawer(c, &s.standalone.drawerOpen, drawerOptions{Title: tr(c, "common.action.start_model_service")}, func(_ ui.Element) {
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
		drawerScrollScaffold(c, "standalone-drawer-scroll", func() {
			keyValueRowWithIcon(c, tr(c, "common.model"), modelLabel(model), false, func() {
				renderBrandModelIcon(c, modelLabel(model)+" "+s.modelIconHint(model.Name), 15)
			})
			ui.Column(c.Key("standalone-drawer-engine-slot")).FillWidth().MinHeight(62).Transition(sizeHeightTransition(c)).Children(func() {
				if len(engineOptions) == 0 {
					if s.checks.Checking > 0 {
						ui.Text(c, trf(c, "dashboard.candidate.verifying_engines", "count", s.checks.Checking)).FontFeatures("tnum").TextColor(c.Theme().TextMuted)
					} else if !s.engineVerifyPending {
						compactNotice(c, stateWarning, tr(c, "models.serve.drawer.no_engine"))
					}
				} else {
					s.engineSelectField(c, "standalone-drawer-engine-select", tr(c, "common.engine"), "", &s.standalone.engineName, engineOptions)
				}
			})
			ctxHint := ""
			if model.ContextLength != nil && *model.ContextLength > 0 {
				ctxHint = trf(c, "models.serve.drawer.context_limit", "limit", strconv.FormatInt(*model.ContextLength, 10))
			}
			selectFieldStableHint(c, tr(c, "common.context_length"), ctxHint, &s.standalone.contextPreset, standaloneContextOptions(model))
			collapseReveal(c, "standalone-drawer-custom-ctx", s.standalone.contextPreset == standaloneCustomContext, 0, func() {
				field(c, tr(c, "models.serve.drawer.context_custom_label"), &s.standalone.customContext)
			})
			compactNoticeReveal(c, "standalone-drawer-ctx-err", ctxErr != "", 0, stateWarning, ctxErr)
			collapseReveal(c, "standalone-drawer-mem-budget", budget.Known, 0, func() { s.serviceMemoryBudgetBarWithOptions(c, budget, memBarOpts) })
			compactNoticeReveal(c, "standalone-drawer-mem-err", !budget.Known && memErr != "", 0, stateWarning, memErr)
		}, func() {
			button(c, tr(c, "common.cancel")).OnClick(func() { s.standalone.drawerOpen = false })
			primaryButton(c, tr(c, "common.action.start_model")).Disabled(!canStart).OnClick(func() {
				s.launchStandalone(model.Name, s.standalone.engineName, ctxVal)
			})
		})
	})
}

func (s *viewState) standaloneDialogs(c *ui.Context) {
	c.Key("standalone-switch-dialog")
	switchTitle := tr(c, "models.serve.switch.title")
	if res := confirmAlertDialog(c, &s.standalone.switchConfirm, switchTitle, switchTitle, trf(c, "models.serve.switch.message", "model", s.standalone.switchModel), tr(c, "models.serve.action.switch_confirm"), "", false); res == components.DialogConfirmed || res == components.DialogCancelled {
		targetName, prefill, action := s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction
		s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction = false, "", false, nil
		if res == components.DialogConfirmed {
			if action == nil {
				action = func() {
					if target, ok := s.findModelAsset(targetName); ok {
						s.openStandaloneDrawer(target, prefill)
					}
				}
			}
			s.stopActiveServiceThen(action)
		}
	}

	c.Key("standalone-benchmark-handoff-dialog")
	activeCount := len(s.activeStandaloneServices())
	titleKey, confirmKey, handoffMsg := "models.serve.handoff.title", "models.serve.handoff.confirm", tr(c, "models.serve.handoff.message")
	if activeCount > 1 {
		titleKey, confirmKey = "models.serve.handoff.multi_title", "models.serve.handoff.multi_confirm"
		handoffMsg = trf(c, "models.serve.handoff.multi_message", "count", strconv.Itoa(activeCount))
	}
	handoffTitle := tr(c, titleKey)
	if res := confirmAlertDialog(c, &s.standalone.benchmarkConfirm, handoffTitle, handoffTitle, handoffMsg, tr(c, confirmKey), "", false); res == components.DialogConfirmed || res == components.DialogCancelled {
		next := s.standalone.benchmarkAction
		s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = false, nil
		if res == components.DialogConfirmed {
			s.stopActiveServiceThen(next)
		}
	}
}

func standaloneBadgeMinWidth(c *ui.Context) float32 {
	return dotBadgeMinWidth(c, c.Theme().Rem(.86), 12+tokens(c).Space.Rel.Atomic,
		tr(c, "models.serve.badge.preparing"),
		tr(c, "models.serve.badge.starting"),
		tr(c, "models.serve.badge.running"),
		tr(c, "models.serve.badge.stopping"),
		tr(c, "models.serve.badge.failed"),
	)
}

func (s *viewState) renderModelStandaloneBadge(c *ui.Context, m core.ModelAsset) {
	if !m.Available {
		inlineBadge(c, tr(c, "common.unavailable"), stateWarning, badgeOptions{Style: badgeDot, Size: sizeSM})
		return
	}
	minW := standaloneBadgeMinWidth(c)
	switch rowState, _, _, _, _ := s.standaloneRowState(m); rowState {
	case "preparing", "starting", "running", "stopping":
		inlineBadge(c, tr(c, "models.serve.badge."+rowState), pick(rowState == "running", stateSuccess, stateActive), badgeOptions{Style: badgeDot, Size: sizeSM}).MinWidth(minW)
	case "failed":
		inlineBadge(c, tr(c, "models.serve.badge.failed"), stateDanger, badgeOptions{Style: badgeDot, Size: sizeSM}).MinWidth(minW)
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
		return sub.endpoint != "" || sub.webOK || sub.logPath != ""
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

func (s *viewState) renderModelStandaloneSubrow(c *ui.Context, m core.ModelAsset, sub modelStandaloneSubrow) {
	if !sub.visible() {
		return
	}
	t := tokens(c)
	ui.Column(c.Key("standalone-subrow-inner-" + installedModelKey(m))).FillWidth().MinWidth(0).Children(func() {
		switch sub.rowState {
		case "preparing", "starting", "running", "stopping":
			studioTooltipGroup(c, ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
				if sub.endpoint != "" {
					epEl := captionNum(c, sub.endpoint).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, epEl, sub.endpoint, sub.endpoint, t.Type.Caption, false)
					outlineIconButton(c, remixicon.Copy, tr(c, "engine.action.copy_endpoint")).Shrink(0).OnClick(func() { s.copyServiceEndpoint(c, sub.svc) })
				}
				if sub.webOK {
					outlineIconButton(c, remixicon.ExternalLink, tr(c, "common.action.open_web_ui")).Shrink(0).OnClick(func() { s.openEngineWebUI(c, sub.webURL) })
				}
				if sub.logPath != "" {
					outlineIconButton(c, remixicon.FileText, tr(c, "common.action.open_log")).Shrink(0).OnClick(func() { s.openEngineCardLog(sub.logPath) })
				}
			})
		case "failed":
			studioTooltipGroup(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
				if sub.errSummary != "" {
					components.Icon(c, remixicon.CircleAlert).Size(14, 14).Shrink(0).TextColor(stateColor(c, stateDanger)).Role(ui.RoleNone)
					txtEl := ui.Text(c, sub.errSummary).FontSize(t.Type.Caption).TextColor(stateColor(c, stateDanger)).Grow(1).MinWidth(0).SingleLine()
					studioTooltipIfTruncated(c, txtEl, sub.errSummary, sub.errSummary, t.Type.Caption, false)
				} else {
					ui.Box(c).Grow(1)
				}
				if sub.apiErr != nil {
					s.mlxRepairModelCardAction(c, m, sub.apiErr)
				}
				if sub.logPath != "" {
					cardGhostIconButton(c, remixicon.FileText, tr(c, "common.action.open_log")).
						Label(tr(c, "common.action.open_log") + " · " + m.Name).
						OnClick(func() { s.openEngineCardLog(sub.logPath) })
				}
				if sub.apiErr != nil {
					dismissLabel := tr(c, "models.serve.action.dismiss_error")
					cardGhostIconButton(c, remixicon.X, dismissLabel).Label(dismissLabel + " · " + m.Name).OnClick(func() {
						s.standalone.setLastError(m.Name, nil)
						if sub.svc.State == "failed" {
							s.standalone.dismissSvcError(m.Name, sub.svc)
						}
					})
				}
			})
		}
	})
}

func (s *viewState) renderModelStandalonePrimaryAction(c *ui.Context, m core.ModelAsset, canConfigure bool) {
	if !m.Available {
		return
	}
	rowState, _, _, _, _ := s.standaloneRowState(m)
	switch rowState {
	case "preparing":
		t, prepLabel, sz := tokens(c), tr(c, "models.serve.badge.preparing"), squareIconButtonSize(c)
		b := ui.ButtonBase(c).Size(sz, sz).Shrink(0).Radius(max(t.Radius.SM, t.Radius.Control-2)).
			AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).
			Background(t.Color.AccentSubtleBg).Border(1, t.Color.Accent.Alpha(.28)).TextColor(t.Color.Accent).
			Label(prepLabel + " · " + m.Name).Disabled(true)
		b.Children(func() { dotLoader(c, dots.PatternOrbit, 14, t.Color.Accent, prepLabel) })
		studioTooltip(c, b, prepLabel)
		return
	case "starting", "running", "stopping":
		reason := pick(rowState == "stopping", tr(c, "models.serve.badge.stopping"), pick(s.busy, tr(c, "models.action.blocked.busy"), ""))
		if modelRowButtonClicked(c, cardActiveDangerIconButton, remixicon.Square, tr(c, "common.stop"), m.Name, reason) {
			s.pendingDestructive = destructiveRequest{kind: string(destructiveStopStandalone), id: m.Name}
		}
		return
	}
	retry := rowState == "failed"
	label := tr(c, pick(retry, "common.retry", "common.start"))
	render := pick(retry, cardGhostIconButton, cardPrimaryIconButton)
	icon := pick(retry, remixicon.RotateCw, remixicon.Play)
	reason := s.standaloneStartBlockReason()
	if reason == "" && s.serveProbing {
		reason = tr(c, "models.serve.blocked.probing")
	}
	if reason == "" && !canConfigure {
		reason = tr(c, "models.serve.drawer.no_engine")
	}
	if modelRowButtonClicked(c, render, icon, label, m.Name, reason) {
		s.requestStandaloneStart(m, retry)
	}
}

func (s *viewState) standaloneStopDialog(c *ui.Context) {
	targetModel := pick(destructiveKind(s.pendingDestructive.kind) == destructiveStopStandalone, s.pendingDestructive.id, "")
	var targetID string
	displayModel, disabled := targetModel, !s.idleForEngineStop()
	if targetModel != "" {
		if m, ok := s.findModelAsset(targetModel); ok {
			rowState, svc, _, _, _ := s.standaloneRowState(m)
			targetID, displayModel = svc.ServiceID, cmp.Or(s.serviceModelTitle(c, svc), displayModel)
			if rowState != "starting" && rowState != "running" {
				disabled = true
			}
		} else {
			disabled = true
		}
	}
	if s.destructiveDialogModal(c, destructiveOption{
		kind: destructiveStopStandalone, id: targetModel, label: tr(c, "common.confirm.stop_engine.label"),
		confirmLabel: tr(c, "services.card.stop_confirm_action"),
		prompt:       trf(c, "services.card.stop_confirm_prompt", "model", displayModel), disabled: disabled,
	}) {
		if targetID != "" {
			s.stopManagedServiceByID(targetID)
		} else {
			s.stopStandaloneService()
		}
	}
}
