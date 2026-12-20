package pages

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"inferyard/studio/internal/design"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) markStandalonePreparing(req core.StandaloneStartRequest) {
	s.standalone.drawerOpen, s.serviceParams.open = false, false
	s.standalone.setPreparing(req.Model, true)
	s.standalone.lastModel = req.Model
	setMap(&s.standalone.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
	s.standalone.setLastError(req.Model, nil)
}

func (s *viewState) launchOrRestartService(req core.StandaloneStartRequest, restartServiceID string) {
	originPage := s.selected
	isRemote := s.remoteView()
	targetNodeID := ""
	if isRemote {
		targetNodeID = s.activeNodeID()
	}
	if !isRemote {
		s.refreshDrawerMemorySnapshotSync()
		kvFactor := core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(req.Engine), req.ExtraArgs)
		budget, _, _ := s.estimateLocalMemoryBudgetWithFactor(req.Model, req.Engine, req.ContextSize, req.GPULayers, kvFactor)
		if budget.Known && !budget.Enough {
			s.failure = &core.ApiError{
				Code: "insufficient_memory",
				Message: l10n.TRf("core.engine.err.insufficient_memory",
					"required", fmt.Sprintf("%.1f", budget.EstimatedGB),
					"remaining", fmt.Sprintf("%.1f", budget.RemainingGB)),
			}
			s.failurePage = originPage
			return
		}
	}
	stopID := restartServiceID
	if stopID == "" {
		if existing, ok := s.findRunningServiceByModelEngine(req.Model, req.Engine); ok {
			stopID = existing.ServiceID
		}
	}
	launch := func() {
		if targetNodeID != "" {
			s.launchRemoteStandaloneRequestOnPage(originPage, targetNodeID, req)
			return
		}
		s.launchLocalStandaloneRequestOnPage(originPage, req)
	}
	if stopID != "" {
		s.markStandalonePreparing(req)
		if targetNodeID != "" {
			s.stopRemoteServiceOnPageThen(originPage, targetNodeID, stopID, launch)
			return
		}
		s.stopManagedServiceOnPageThen(originPage, stopID, launch)
		return
	}
	launch()
}

func (s *viewState) launchStandaloneRequest(req core.StandaloneStartRequest) {
	s.launchStandaloneRequestOnPage(s.selected, req)
}

func (s *viewState) launchStandaloneRequestOnPage(originPage string, req core.StandaloneStartRequest) {
	if s.remoteView() {
		s.launchRemoteStandaloneRequestOnPage(originPage, s.activeNodeID(), req)
		return
	}
	s.launchLocalStandaloneRequestOnPage(originPage, req)
}

func (s *viewState) launchLocalStandaloneRequestOnPage(originPage string, req core.StandaloneStartRequest) {
	s.markStandalonePreparing(req)
	if s.service == nil {
		s.standalone.setPreparing(req.Model, false)
		return
	}
	go func() {
		state, apiErr := s.service.StartStandalone(s.ctx, req)
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		snap := s.captureServiceStateSnapshot()
		s.runOnUI(func() {
			s.standalone.setPreparingForNode(core.LocalNodeID, req.Model, false, s.activeNodeID())
			s.applyServiceStateSnapshot(snap)
			if s.activeNodeID() != core.LocalNodeID {
				return
			}
			if apiErr != nil {
				s.standalone.setLastErrorForTarget(req.Model, core.LocalNodeID, req.Engine, apiErr)
				s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: core.LocalNodeID, model: req.Model, engine: req.Engine}
				s.failure, s.failurePage = apiErr, originPage
				return
			}
			s.standalone.setLastError(req.Model, nil)
			s.standalone.bannerRepairTarget = standaloneRepairTarget{}
			s.markServiceExpanded(serviceKey(state))
			s.enqueueStatusToast(l10n.TR("models.serve.toast.started"))
		})
	}()
}

func (s *viewState) stopManagedServiceOnPageThen(originPage, serviceID string, after func()) {
	if s.remoteView() {
		s.stopRemoteServiceOnPageThen(originPage, s.activeNodeID(), serviceID, after)
		return
	}
	if s.service == nil {
		if after != nil {
			after()
		}
		return
	}
	go func() {
		parentCtx := s.ctx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
		stopCtx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		var apiErr *core.ApiError
		if strings.TrimSpace(serviceID) != "" {
			apiErr = s.service.StopManagedServiceAndWait(stopCtx, serviceID)
		} else {
			apiErr = s.service.StopPrimaryEngineAndWait(stopCtx)
		}
		if parentCtx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			if apiErr != nil {
				s.standalone.clearPreparingForNode(core.LocalNodeID, s.activeNodeID())
				if s.activeNodeID() == core.LocalNodeID {
					s.failure, s.failurePage = apiErr, originPage
				}
				return
			}
			s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
			if after != nil {
				after()
			}
		})
	}()
}

func engineLocked(state string) bool {
	return state == "starting" || state == "running" || state == "stopping"
}

func (s *viewState) eligibility(name string) core.EngineEligibility {
	e := s.checks.Engines[name]
	e.State = cmp.Or(e.State, core.EngineCheckUnknown)
	return e
}

func (s *viewState) preflightReady() bool {
	p := s.progress
	if s.localEngine() != nil || s.selectedEngineAsset() != nil {
		return p != nil && s.ready.Workspace.Initialized
	}
	if p == nil {
		return false
	}
	if p.DevicePreflight.Status == "ok" && p.DevicePreflight.Path != nil && p.NextAction != "device_check" {
		return true
	}
	return s.ready.Workspace.Initialized && s.skipsLegacyDevicePreflight() && p.DevicePreflight.Status == "missing"
}

func (s *viewState) stopEnabled(active, runActive bool) bool {
	return active && !runActive && !s.busy && !s.newTaskPending && (s.engineState.State == "starting" || s.engineState.State == "running")
}

func isLoopbackURL(raw string) bool {
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		host := u.Hostname()
		return host == "localhost" || net.ParseIP(host).IsLoopback()
	}
	return false
}

func loopbackEndpoint(raw string) string {
	return pick(isLoopbackURL(raw), raw, l10n.TR("engine.endpoint.non_local"))
}

func (s *viewState) renderExitedServiceCard() {
	notices := s.effectiveExitedNotices()
	t := design.TokensOf()
	collapseReveal("services-exited-notices", len(notices) > 0, t.Space.Rel.Group, func() {
		multi := len(notices) > 1
		staggerColumn("services-exited-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for idx, notice := range notices {
				key := cmp.Or(notice.ID, fmt.Sprintf("idx-%d", idx))
				items.Item("exited-notice-"+key, func() { s.renderSingleExitedNoticeCard(notice, key, multi) })
			}
		})
	})
}

func (s *viewState) renderSingleExitedNoticeCard(notice core.ServiceExitNotice, cardKey string, multi bool) {
	c := ui.Current()
	t := design.TokensOf()
	scale := design.StateScale(design.StateDanger)
	outerR := t.Radius.Surface
	modelName := cmp.Or(strings.TrimSpace(notice.Model), tr("engine.card.title"))

	cardAttrs := []style.Attr{
		style.Width(style.Fill), style.Padding(t.Card.PaddingY, t.Card.PaddingX),
		style.Radius(outerR), style.Gap(t.Space.Rel.Group), style.Background(t.Color.Surface),
	}
	if c.Preferences().HighContrast {
		cardAttrs = append(cardAttrs, style.BorderWidth(1.5), style.BorderColor(scale.Solid))
	} else {
		cardAttrs = append(cardAttrs, style.BorderWidth(t.Card.Edge), style.BorderColor(scale.Border))
	}
	cardBox := ui.Column().Key("service-exited-notice-card-" + cardKey).Style(cardAttrs...)
	if !c.Preferences().HighContrast {
		design.ApplyShadow(cardBox, t.Elevation.XS)
	}
	cardBox.Children(func() {
		s.renderExitedNoticeHeader(notice, modelName)
		if notice.WhileAway {
			prettyText(tr("services.exited.while_away_desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		if hintText := serviceExitHintText(notice.Hint); hintText != "" {
			diagnosticCalloutLine(hintText, design.StateDanger)
		}
		if len(notice.LogTail) > 0 {
			diagnosticLogBlock("exited-log-"+cardKey, tr("services.exited.log_tail"), strings.Join(notice.LogTail, "\n"), false)
		}
		cardDivider()
		s.renderExitedNoticeActions(notice, modelName, multi)
	})
}

func (s *viewState) renderExitedNoticeHeader(notice core.ServiceExitNotice, modelName string) {
	t := design.TokensOf()
	timeMeta := ""
	if notice.ExitedAt != "" {
		timeMeta = trf("services.exited.exited_at", "time", formatTimestampShort(notice.ExitedAt))
	} else if notice.DetectedAt != "" {
		timeMeta = trf("services.exited.detected_at", "time", formatTimestampShort(notice.DetectedAt))
	}
	metaParts := appendNonEmpty([]string{modelName},
		strings.TrimSpace(notice.Engine),
		pick(notice.Port > 0, trf("services.recent.port_fixed", "port", fmt.Sprintf("%d", notice.Port)), ""),
		timeMeta,
	)

	ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Children(func() {
		noticeIconBadge(remixicon.CircleAlert, design.StateScale(design.StateDanger))
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			hWrap(t.Space.Rel.Tight, func() {
				truncText(tr("services.exited.title"), t.Type.Body, 600, t.Color.FgPrimary, false)
				if notice.WhileAway {
					smBadge(tr("services.exited.while_away_badge"), design.StateDanger, badgeSoft)
				}
				if notice.ExitCode != nil {
					smBadge(trf("services.exited.exit_code", "code", fmt.Sprintf("%d", *notice.ExitCode)), design.StateDanger, badgeOutline)
				}
			})
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				if strings.TrimSpace(notice.Model) != "" {
					ui.Box().Style(style.NoShrink(true)).Children(func() {
						renderBrandModelIcon(s.modelIconHint(notice.Model), 14)
					})
				}
				ui.Text(joinParts(metaParts)).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0))
			})
		})
	})
}

func (s *viewState) renderExitedNoticeActions(notice core.ServiceExitNotice, modelName string, multi bool) {
	t := design.TokensOf()
	canLaunch := !s.standalone.isPreparing(notice.Model) && s.activeCanLaunchService()
	noticeAction := func(render func(func() *ui.SVG, string) ui.Element, icon func() *ui.SVG, labelKey string, disabled bool, onClick func()) {
		lbl := tr(labelKey)
		btn := render(icon, lbl).Disabled(disabled)
		if multi {
			btn.Label(lbl + " · " + modelName)
		}
		btn.OnClick(func() {
			onClick()
			s.notify()
		})
	}
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		noticeAction(primaryIconButton, remixicon.RotateCw, "services.exited.action.restart_same", !canLaunch || notice.Model == "" || notice.Engine == "", func() { s.restartFromExitNotice(notice) })
		noticeAction(outlineIconButton, remixicon.SlidersHorizontal, "services.exited.action.adjust_params", !canLaunch, func() { s.openServiceParamsDrawerFromExitNotice(notice) })
		if !s.remoteView() {
			noticeAction(outlineIconButton, remixicon.FileText, "services.exited.action.view_log", strings.TrimSpace(notice.LogPath) == "", func() { s.openEngineCardLog(notice.LogPath) })
		}
		ui.Box().Style(style.Grow(1))
		noticeAction(outlineIconButton, remixicon.X, "services.exited.action.dismiss", false, func() { s.dismissExitedServiceNoticeByID(notice.ID) })
	})
}

func serviceExitHintText(hint string) string {
	trimmed := strings.TrimSpace(hint)
	return pick(trimmed == core.ExitHintOOM, tr("core.service.exit_hint.oom"), trimmed)
}

func (s *viewState) resolveExitNoticePresetName(notice core.ServiceExitNotice) string {
	if name := strings.TrimSpace(notice.PresetName); name != "" {
		return name
	}
	st := core.EngineState{
		ContextSize: notice.ContextSize, LANAccess: notice.LANAccess,
		GPULayers: notice.GPULayers, Threads: notice.Threads, ExtraArgs: notice.ExtraArgs,
	}
	for _, p := range s.lookupServicePresets(notice.Model, notice.Engine) {
		if presetMatchesServiceState(p, st, notice.RequestedPort) {
			return p.PresetName
		}
	}
	return ""
}

func (s *viewState) restartFromExitNotice(notice core.ServiceExitNotice) {
	s.launchOrRestartService(core.StandaloneStartRequest{
		PresetName: s.resolveExitNoticePresetName(notice), Model: notice.Model, Engine: notice.Engine,
		ContextSize: defaultServiceContextSize(notice.ContextSize), Port: notice.RequestedPort,
		LANAccess: notice.LANAccess, GPULayers: cloneIntPtrUI(notice.GPULayers),
		Threads: cloneIntPtrUI(notice.Threads), ExtraArgs: append([]string(nil), notice.ExtraArgs...),
	}, "")
}

func (s *viewState) dismissExitedServiceNoticeByID(id string) {
	if s.remoteView() {
		s.dismissRemoteExitNotice(s.activeNodeID(), id)
		return
	}
	if id != "" {
		setMap(&s.dismissingNoticeIDs, id, true)
	} else {
		s.dismissingAllNotices = true
	}
	s.removeExitedNotice(id)
	s.bumpServiceSnapshotSeq()
	clearDismissing := func() {
		if id != "" {
			delete(s.dismissingNoticeIDs, id)
		} else {
			s.dismissingAllNotices = false
		}
	}
	if s.service == nil {
		clearDismissing()
		return
	}
	originPage := s.selected
	go func() {
		var dismissErr error
		if id != "" {
			dismissErr = s.service.DismissExitedServiceNoticeByID(id)
		} else {
			dismissErr = s.service.DismissExitedServiceNotice()
		}
		var restored []core.ServiceExitNotice
		if dismissErr != nil {
			restored = s.service.ExitedServiceNotices()
		}
		s.runOnUI(func() {
			clearDismissing()
			if dismissErr != nil {
				s.syncExitedNotices(restored)
				var apiErr *core.ApiError
				if !errors.As(dismissErr, &apiErr) || apiErr == nil {
					apiErr = core.Err("internal_error")
				}
				s.failure, s.failurePage = apiErr, originPage
				return
			}
			s.bumpServiceSnapshotSeq()
		})
	}()
}

func cloneIntPtrUI(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func formatTimestampShort(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 19 && strings.Contains(trimmed, "T") {
		return strings.ReplaceAll(trimmed[:19], "T", " ")
	}
	return trimmed
}
