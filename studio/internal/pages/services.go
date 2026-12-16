package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) servicesView(c *ui.Context) {
	t := tokens(c)
	rt := s.activeRuntimeSlice()
	node := s.runtimeNodeSnapshot(rt)

	collapseReveal(c, "services-remote-offline-"+rt.NodeID, rt.IsRemote && !rt.Online, 0, func() {
		s.libraryRemoteOfflineStrip(c, node)
	})

	s.renderServicesKPIStrip(c)
	s.renderExitedServiceCard(c)
	vStack(c, t.Space.Rel.Group, func() {
		hRow(c, t.Space.Rel.Tight, func() {
			heading(c, tr(c, "services.section.managed"), 3).Grow(1).MinWidth(0)
			s.renderServicesMagpieButton(c)
		})
		s.managedServiceSection(c)
	})

	if !rt.IsRemote {
		vStack(c, t.Space.Rel.Tight, func() {
			hRow(c, t.Space.Rel.Tight, func() {
				heading(c, tr(c, "services.section.discovered"), 3).Grow(1).MinWidth(0)
				refreshIconButton(c, tr(c, "engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(s.refreshDiscovery)
			})
			s.discoveredServicesSection(c)
		})
	}
}

func (s *viewState) managedServiceSection(c *ui.Context) {
	rt := s.activeRuntimeSlice()
	services := rt.Services
	preparing := s.pendingStandalonePreparations()
	gap := tokens(c).Space.Rel.Group
	vStack(c.Key("managed-service-section-body"), gap, func() {
		if len(services) > 0 || len(preparing) > 0 {
			multi := len(services)+len(preparing) > 1
			staggerColumn(c, "managed-service-list", gap, func(items *staggerList) {
				for idx, svc := range services {
					key := pick(svc.ServiceID != "", "svc-"+svc.ServiceID, fmt.Sprintf("svc-at-%d", idx))
					items.item(key, func() {
						if svc.State == "orphaned" {
							s.renderOrphanedServiceCard(c, svc)
						} else {
							s.renderRunningServiceCard(c, svc, idx, multi)
						}
					})
				}
				for _, prep := range preparing {
					items.item("prep-"+prep.engine+"|"+prep.model, func() { s.renderPreparingServiceCard(c, prep) })
				}
			})
			return
		}
		if rt.PrimaryState.State == "failed" {
			s.renderFailedManagedCard(c, rt.PrimaryState)
			return
		}
		s.renderIdleManagedCard(c)
	}).Transition(sizeHeightTransition(c))
}

type runningServiceCardInfo struct {
	state       core.EngineState
	svcKey      string
	idx         int
	expanded    bool
	modelName   string
	engineTitle string
	ctxStr      string
	innerR      float32
	isCurrent   bool
}

func (s *viewState) runningServiceContextLabel(rt core.NodeRuntimeSlice, state core.EngineState, multi bool) string {
	ctxStr := formatContextTokens(state.ContextSize)
	if ctxStr == "" && !multi && !rt.IsRemote && s.startup.ContextSize > 0 {
		return formatContextTokens(s.startup.ContextSize)
	}
	return ctxStr
}

func (s *viewState) runningServiceDrawerActive(rt core.NodeRuntimeSlice, state core.EngineState, modelName string) bool {
	if s.serviceParams.open && s.serviceParams.mode == serviceParamsModeRunning &&
		(s.serviceParams.serviceID == state.ServiceID || (state.ServiceID == "" && s.serviceParams.model == modelName)) {
		return true
	}
	if !s.serviceUsage.open {
		return false
	}
	usageURL, hasUsageURL := serviceLocalURL(state)
	if rt.IsRemote {
		tunnel := s.tunnelForService(rt.NodeID, state.ServiceID)
		if tunnel == nil {
			return false
		}
		usageURL, hasUsageURL = tunnel.LocalURL, true
	}
	return hasUsageURL && normalizeOpenAIBaseURL(usageURL) == s.serviceUsage.baseURL
}

func (s *viewState) renderRunningServiceToggleRow(c *ui.Context, info runningServiceCardInfo) {
	t := tokens(c)
	toggleRow := ui.Row(c.Key("toggle-"+info.svcKey)).Grow(1).MinWidth(200).MaxWidthPercent(100).AlignItems(ui.Center).Gap(t.Space.Rel.Group).
		Padding(t.Space.Inset.ControlY).Radius(t.Radius.XS).Transition(siblingPositionTransition(c)).
		Role(ui.RoleButton).Focusable().Expanded(info.expanded).Label(info.modelName)
	applyHoverPressBg(toggleRow, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	toggleRow.OnClick(func() { s.toggleServiceExpanded(info.svcKey, info.idx) })
	var nameEl, engEl, metaEl ui.Element
	var metaLine string
	toggleRow.Children(func() {
		chevronBox(c, info.expanded)
		modelIconBox(c, s.modelIconHint(info.modelName)+" "+info.state.Model, 32, info.innerR)
		vGrow(c, t.Space.Rel.Atomic, func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				nameEl = truncTextMiddleNoFocus(c, info.modelName, t.Type.CardTitle, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
				transitioning := info.state.State == "starting" || info.state.State == "stopping"
				inlineBadge(c, stateLabelFor(contextLocale(c), info.state.State), engineStateKind(info.state.State), badgeOptions{Size: sizeSM, Style: badgeDot, Live: transitioning}).
					MinWidth(serviceStateBadgeMinWidth(c))
				if info.isCurrent {
					smBadge(c, tr(c, "services.magpie.badge.current"), stateInfo, badgeSoft)
				}
				if info.state.LANAccess {
					smBadge(c, tr(c, "services.card.badge.lan"), stateWarning, badgeSoft)
				}
			}).MinWidth(0)
			metaParts := appendNonEmpty(nil,
				strings.TrimSpace(core.ComputeBackendLabel(s.serviceComputeBackend(info.state))),
				info.ctxStr,
				pick(info.state.Pid > 0, fmt.Sprintf("PID %d", info.state.Pid), ""),
				pick(info.state.Adopted, tr(c, "services.card.badge.adopted"), ""),
			)
			hRow(c, t.Space.Rel.Atomic, func() {
				if info.engineTitle != "" {
					renderBrandEngineIcon(c, info.state.Family+" "+info.state.Adapter+" "+s.engineIconHint(info.engineTitle)+" "+info.state.Executable, 12, t.Color.FgSecondary)
					engEl = secondaryCaption(c, info.engineTitle).Shrink(0).MinWidth(0).MaxWidthPercent(55).SingleLine().TruncateMiddle()
				}
				if len(metaParts) > 0 {
					metaLine = pick(info.engineTitle != "", "· ", "") + strings.Join(metaParts, " · ")
					metaEl = captionNum(c, metaLine).Grow(1).Shrink(1).MinWidth(0).SingleLine().TruncateMiddle()
				}
			}).MinWidth(0).MinHeight(captionLineHeight(c))
		})
	})
	var tips []string
	appendTruncatedTip(c, &tips, nameEl, info.modelName, t.Type.CardTitle, 700)
	if info.engineTitle != "" {
		appendTruncatedTip(c, &tips, engEl, info.engineTitle, t.Type.Caption, 400)
	}
	if metaLine != "" && isElementTextTruncated(c, metaEl, metaLine, metaLine, t.Type.Caption, 400) {
		tips = append(tips, strings.TrimPrefix(metaLine, "· "))
	}
	if len(tips) > 0 {
		studioTooltip(c, toggleRow, strings.Join(tips, "\n"))
	}
}

func (s *viewState) renderServiceEndpointCopyPill(c *ui.Context, state core.EngineState, innerR float32) {
	displayURL, hasEndpoint := serviceEndpointDisplay(state)
	if !hasEndpoint {
		return
	}
	t := tokens(c)
	shortAddr := strings.TrimPrefix(strings.TrimPrefix(displayURL, "http://"), "https://")
	pillLabel := pick(state.LANAccess, trf(c, "services.card.lan_listen", "addr", shortAddr), shortAddr)
	copyPill := ui.Row(c.Key("svc-endpoint-pill-"+serviceKey(state))).AlignSelf(ui.Center).AlignItems(ui.Center).MinWidth(0).MaxWidthPercent(100).MinHeight(26).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlX).Radius(innerR).Transition(collapseTransition(c)).Role(ui.RoleButton).Focusable().
		Label(tr(c, "services.card.copy_endpoint") + " · " + pillLabel).
		OnClick(func() { s.copyServiceEndpoint(c, state) })
	studioTooltip(c, copyPill, tr(c, "services.card.copy_endpoint")+"\n"+displayURL)
	applyHoverPressBg(copyPill, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false).
		Border(1, hoverPressColor(copyPill, t.Color.BorderSubtle, t.Color.BorderDefault, t.Color.BorderStrong, false))
	copyPill.Children(func() {
		captionNum(c, pillLabel).MinWidth(0).SingleLine().TruncateMiddle()
		components.Icon(c, remixicon.Copy).Size(12, 12).Shrink(0).TextColor(t.Color.FgTertiary)
	})
}

func (s *viewState) renderRunningServiceCard(c *ui.Context, state core.EngineState, idx int, multi bool) {
	t := tokens(c)
	rt := s.activeRuntimeSlice()
	outerR, innerR := t.Radius.Surface, concentricRadius(t.Radius.Surface, t.Card.Padding)
	svcKey := serviceKey(state)
	gwStatus := s.gatewayStatusSnapshot()
	targetKey := s.serviceGatewayTargetKey(rt, state)
	info := runningServiceCardInfo{
		state:       state,
		svcKey:      svcKey,
		idx:         idx,
		expanded:    s.isServiceExpanded(svcKey, idx),
		modelName:   s.serviceModelTitle(c, state),
		engineTitle: serviceEngineTitle(state),
		ctxStr:      s.runningServiceContextLabel(rt, state, multi),
		innerR:      innerR,
		isCurrent:   targetKey != "" && isCurrentGatewayTarget(gwStatus, targetKey),
	}

	cardBox := applyMaterial(c, ui.Column(c.Key("managed-service-card-"+svcKey)).FillWidth().Padding(t.Card.Padding).Gap(t.Space.Rel.Group), materialCard).Radius(outerR)
	if s.runningServiceDrawerActive(rt, state, info.modelName) {
		applyAccentBorderOverlay(cardBox, t.Color.Accent, outerR)
	}
	cardInnerW := max(float32(200), containerWidth(c, cardBox, 0)-t.Card.PaddingX*2-2)
	cardBox.Children(func() {
		withContainerWidthHint(c, cardInnerW, func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				s.renderRunningServiceToggleRow(c, info)
				s.renderServiceEndpointCopyPill(c, state, innerR)
			}).MinHeight(40)
			collapseReveal(c, "svc-body-"+svcKey, info.expanded, t.Space.Rel.Group, func() {
				s.renderRunningServiceMetricsWell(c, state, info.modelName, info.ctxStr, innerR)
				collapseReveal(c, "svc-progress-"+svcKey, state.State == "starting" || state.State == "stopping", t.Space.Rel.Atomic, func() {
					progressBar(c, -1, tr(c, "engine.status.transitioning"))
				})
				ui.Column(c.Key("svc-footer-"+svcKey)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).
					Transition(siblingPositionTransition(c)).Children(func() {
					cardDivider(c)
					s.renderServiceCardActionsAndTunnel(c, state, info.modelName, info.engineTitle, multi)
				})
			})
		})
	})
}

func (s *viewState) renderRunningServiceMetricsWell(c *ui.Context, state core.EngineState, modelName, ctxStr string, innerR float32) {
	t := tokens(c)
	portCtxVal, sourceSub := s.runningServiceRuntimeSummary(c, state, ctxStr)

	well := cardInsetWell(c, ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Stretch).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).Gap(t.Space.Rel.Section)).Radius(innerR)
	wellW := containerWidth(c, well, 0)
	minThreeColW := 3*float32(160) + 4*t.Space.Rel.Section + 34
	showDividers := !compactForWidth(c, wellW, minThreeColW)

	well.Children(func() {
		renderServiceMetricColumn(c, "services.card.metric.speed", func() {
			s.renderRunningServiceSpeedMetric(c, state, modelName)
		})
		if showDividers {
			cardVerticalDivider(c)
		}
		renderServiceMetricColumn(c, "services.card.metric.memory", func() {
			s.renderRunningServiceMemoryMetric(c, state)
		})
		if showDividers {
			cardVerticalDivider(c)
		}
		renderServiceMetricColumn(c, "services.card.metric.runtime", func() {
			truncText(c, portCtxVal, t.Type.Section, 600, t.Color.FgPrimary, true)
			truncText(c, sourceSub, t.Type.Caption, 400, t.Color.FgSecondary, true)
		})
	})
}

func renderServiceMetricColumn(c *ui.Context, labelKey string, body func()) {
	t := tokens(c)
	ui.Column(c).Grow(1).MinWidth(160).Gap(t.Space.Rel.Atomic).Children(func() {
		lbl := tr(c, labelKey)
		lblEl := ui.Text(c, lbl).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, lblEl, lbl, lbl, t.Type.ShellLabel, false)
		body()
	})
}

func (s *viewState) runningServiceRuntimeSummary(c *ui.Context, state core.EngineState, ctxStr string) (string, string) {
	portCtxParts := appendNonEmpty(nil,
		pick(state.Port > 0, trf(c, "services.recent.port_fixed", "port", fmt.Sprintf("%d", state.Port)), ""),
		ctxStr,
	)
	portCtxVal := nonEmptyOrMissing(c, joinParts(portCtxParts))
	rt := s.activeRuntimeSlice()
	sourceSub := pick(rt.IsRemote, s.nodeName(c, s.runtimeNodeSnapshot(rt)),
		pick(state.Adopted, tr(c, "services.card.source.adopted"), tr(c, "services.card.source.managed")))
	if state.Pid > 0 {
		sourceSub = fmt.Sprintf("PID %d · %s", state.Pid, sourceSub)
	}
	return portCtxVal, sourceSub
}

func (s *viewState) renderRunningServiceSpeedMetric(c *ui.Context, state core.EngineState, modelName string) {
	t := tokens(c)
	bestSpeed, _ := s.bestSpeedForService(state)
	speedMinW := tabularSampleWidth(c, trf(c, "services.card.metric.speed_value", "tps", "999.9"), t.Type.Section, 600)
	hRow(c, t.Space.Rel.Tight, func() {
		if bestSpeed == nil {
			truncText(c, tr(c, "services.card.metric.speed_unmeasured"), t.Type.Caption, 400, t.Color.FgTertiary, false)
			return
		}
		speedText := trf(c, "services.card.metric.speed_value", "tps", fmt.Sprintf("%.1f", bestSpeed.TokensPerSecond))
		ui.Box(c).MinWidth(speedMinW).Shrink(1).MaxWidthPercent(100).Children(func() {
			truncText(c, speedText, t.Type.Section, 600, stateColor(c, stateSuccess), true).MaxWidthPercent(100)
		})
		if bestSpeed.ReportRef != "" {
			ref := bestSpeed.ReportRef
			inlineButton(c, components.ButtonGhost, tr(c, "services.card.metric.view_report")).
				Label(trf(c, "services.card.metric.view_report_label", "model", modelName)).Shrink(0).
				OnClick(func() { s.openReport(ref) })
		}
	}).MinWidth(0).MinHeight(t.Control.SM)
}

func (s *viewState) renderRunningServiceMemoryMetric(c *ui.Context, state core.EngineState) {
	t := tokens(c)
	memVal := serviceMemoryDisplay(c, state)
	memGB, _, memKnown := core.ServiceMemoryUsage(state)
	memSummary := s.currentMemorySummary()
	truncText(c, memVal, t.Type.Section, 600, t.Color.FgPrimary, true)
	if memKnown && memSummary.Known && memSummary.AvailableGB > 0 {
		ratio := max(0, min(1, memGB/memSummary.AvailableGB))
		miniProgressBar(c, ratio, pick(ratio >= 0.85, t.Color.Warning.Solid, t.Color.Accent), 180)
		return
	}
	ui.Box(c).FillWidth().MaxWidth(180).Height(4)
}

func (s *viewState) renderOrphanedServiceCard(c *ui.Context, state core.EngineState) {
	t := tokens(c)
	noticeBanner(c, noticeBannerOptions{
		Kind: stateWarning, Icon: remixicon.CircleAlert,
		Title: tr(c, "services.orphan.title"), Message: tr(c, "engine.service.orphan_notice"),
		Details: func() {
			vStack(c.Key("orphan-details-"+serviceKey(state)), t.Space.Rel.Atomic, func() {
				if state.ModelName != "" {
					keyValueRow(c, tr(c, "common.model"), state.ModelName, false)
				} else if state.Candidate != "" {
					keyValueRow(c, tr(c, "engine.service.candidate_label"), displayName(state.Candidate), false)
				}
				if state.Pid > 0 {
					keyValueRow(c, "PID", fmt.Sprintf("%d", state.Pid), true)
				}
				if ep, ok := serviceEndpointDisplay(state); ok {
					keyValueRow(c, tr(c, "common.service_endpoint"), ep, true)
				}
			})
		},
		Actions: func() {
			if state.ServiceID == "" {
				s.stopOrphanButton(c)
				return
			}
			disabled := s.busy || s.running() != nil
			if s.destructiveDialog(c, destructiveOption{
				kind: destructiveStopOrphan, id: state.ServiceID, disabled: disabled,
				label: tr(c, "engine.orphan.stop"), confirmLabel: tr(c, "engine.orphan.stop_confirm"), prompt: tr(c, "engine.orphan.stop_prompt"),
			}) {
				s.stopOrphanServiceByID(state.ServiceID)
			}
			if orphanRecordRecoverable(state) && s.destructiveDialog(c, destructiveOption{
				kind: destructiveDiscardOrphan, id: state.ServiceID, disabled: disabled,
				label: tr(c, "engine.orphan.discard"), confirmLabel: tr(c, "engine.orphan.discard_confirm"), prompt: tr(c, "engine.orphan.discard_prompt"),
			}) {
				s.discardOrphanServiceByID(state.ServiceID)
			}
		},
	})
}

func (s *viewState) renderFailedManagedCard(c *ui.Context, state core.EngineState) {
	actions := func() {
		if state.LogPath != "" {
			outlineIconButton(c, remixicon.FileText, tr(c, "services.card.action.log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
		}
		if s.canStartManagedEngine() {
			primaryIconButton(c, remixicon.RotateCw, tr(c, "services.card.action.retry")).OnClick(s.startManagedEngine)
		}
	}
	if state.Error != nil {
		errorRecoveryBannerWithHeadline(c, tr(c, "services.failed.title"), "", state.Error, actions)
		return
	}
	noticeBanner(c, noticeBannerOptions{Kind: stateDanger, Icon: remixicon.CircleAlert, Title: tr(c, "services.failed.title"), Actions: actions})
}

func (s *viewState) renderIdleManagedCard(c *ui.Context) {
	rt := s.activeRuntimeSlice()
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.Server, Title: tr(c, "services.empty.title"), Description: tr(c, "services.empty.desc"), Surface: emptySunken,
		Action: func() {
			hWrapCenter(c, tokens(c).Space.Rel.Tight, func() {
				if rt.IsRemote {
					leadingIconButton(c, components.ButtonPrimary, remixicon.Plus, tr(c, "common.action.start_model")).
						Disabled(!rt.Online || s.busy).OnClick(s.openServiceParamsDrawerForNew)
				} else if s.canStartManagedEngine() {
					primaryActionButton(c, tr(c, "common.action.start_service"), s.actionBusy("start-engine")).
						Disabled(s.busy).OnClick(s.startManagedEngine)
				}
				button(c, tr(c, "overview.action.view_recommendations")).OnClick(func() { s.navigateTo("overview", "") })
				button(c, tr(c, "common.action.open_models")).OnClick(func() { s.navigateTo("models", "") })
			})
		},
	})
}

func defaultServiceContextSize(v int64) int64 { return cmp.Or(v, int64(8192)) }
