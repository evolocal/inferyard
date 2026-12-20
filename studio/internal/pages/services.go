package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) servicesView() {
	t := design.TokensOf()
	rt := s.activeRuntimeSlice()
	node := s.runtimeNodeSnapshot(rt)

	collapseReveal("services-remote-offline-"+rt.NodeID, rt.IsRemote && !rt.Online, 0, func() {
		s.libraryRemoteOfflineStrip(node)
	})

	s.renderServicesKPIStrip()
	s.renderExitedServiceCard()
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			heading(tr("services.section.managed"), 3).Style(style.Grow(1), style.MinWidth(0))
			s.renderServicesMagpieButton()
		})
		s.managedServiceSection()
	})

	if !rt.IsRemote {
		vStack(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.discovered"), 3).Style(style.Grow(1), style.MinWidth(0))
				refreshIconButton(tr("engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(func() {
					s.refreshDiscovery()
					s.notify()
				})
			})
			s.discoveredServicesSection()
		})
	}
}

func (s *viewState) managedServiceSection() {
	rt := s.activeRuntimeSlice()
	services := rt.Services
	preparing := s.pendingStandalonePreparations()
	gap := design.TokensOf().Space.Rel.Group
	vStack(gap, func() {
		if len(services) > 0 || len(preparing) > 0 {
			multi := len(services)+len(preparing) > 1
			staggerColumn("managed-service-list", gap, func(items *design.StaggerList) {
				for idx, svc := range services {
					key := pick(svc.ServiceID != "", "svc-"+svc.ServiceID, fmt.Sprintf("svc-at-%d", idx))
					items.Item(key, func() {
						if svc.State == "orphaned" {
							s.renderOrphanedServiceCard(svc)
						} else {
							s.renderRunningServiceCard(svc, idx, multi)
						}
					})
				}
				for _, prep := range preparing {
					items.Item("prep-"+prep.engine+"|"+prep.model, func() { s.renderPreparingServiceCard(prep) })
				}
			})
			return
		}
		if rt.PrimaryState.State == "failed" {
			s.renderFailedManagedCard(rt.PrimaryState)
			return
		}
		s.renderIdleManagedCard()
	}).Key("managed-service-section").Style(sizeHeightTransition())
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

func (s *viewState) renderRunningServiceToggleRow(info runningServiceCardInfo) {
	t := design.TokensOf()
	toggleRow := ui.Row().Key("toggle-"+info.svcKey).Style(
		style.Grow(1), style.MinWidth(200), style.MaxWidth(style.Percent(100)),
		style.Align(style.Center), style.Gap(t.Space.Rel.Group),
		style.Padding(t.Space.Inset.ControlY), style.Radius(t.Radius.XS),
		siblingPositionTransition(),
	).Role(ui.RoleButton).Focusable().Expanded(info.expanded).Label(info.modelName)
	applyHoverPressBg(toggleRow, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	toggleRow.OnClick(func() {
		s.toggleServiceExpanded(info.svcKey, info.idx)
		s.notify()
	})
	var nameEl, engEl, metaEl ui.Element
	var metaLine string
	toggleRow.Children(func() {
		chevronBox(info.expanded)
		modelIconBox(s.modelIconHint(info.modelName)+" "+info.state.Model, 32, info.innerR)
		vGrow(t.Space.Rel.Atomic, func() {
			nameEl = truncTextMiddleNoFocus(info.modelName, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			backendLabel := strings.TrimSpace(core.ComputeBackendLabel(s.serviceComputeBackend(info.state)))
			if backendLabel != "" && info.engineTitle != "" {
				engLower := strings.ToLower(info.engineTitle)
				parts := strings.Split(backendLabel, "·")
				tail := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
				if tail != "" && strings.Contains(engLower, tail) {
					backendLabel = ""
				}
			}
			metaParts := appendNonEmpty(nil,
				backendLabel,
				pick(info.state.Adopted, tr("services.card.badge.adopted"), ""),
				pick(info.isCurrent && info.state.LANAccess, tr("services.card.badge.lan"), ""),
			)
			hRow(t.Space.Rel.Atomic, func() {
				if info.engineTitle != "" {
					renderBrandEngineIcon(info.state.Family+" "+info.state.Adapter+" "+s.engineIconHint(info.engineTitle)+" "+info.state.Executable, 12, t.Color.FgSecondary)
					engEl = secondaryCaption(info.engineTitle).Style(style.NoShrink(true), style.MinWidth(0), style.MaxWidth(style.Percent(55)), style.SingleLine(true)).TruncateMiddle()
				}
				if len(metaParts) > 0 {
					metaLine = pick(info.engineTitle != "", "· ", "") + strings.Join(metaParts, " · ")
					metaEl = captionNum(metaLine).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				}
			}).Style(style.MinWidth(0), style.MinHeight(captionLineHeight()))
		})
	})
	var tips []string
	appendTruncatedTip(&tips, nameEl, info.modelName, t.Type.CardTitle, 700)
	if info.engineTitle != "" {
		appendTruncatedTip(&tips, engEl, info.engineTitle, t.Type.Caption, 400)
	}
	if metaLine != "" && isElementTextTruncated(metaEl, metaLine, metaLine, t.Type.Caption, 400) {
		tips = append(tips, strings.TrimPrefix(metaLine, "· "))
	}
	if len(tips) > 0 {
		design.Tooltip(toggleRow, strings.Join(tips, "\n"))
	}
}

func renderRunningServiceHeaderBadges(info runningServiceCardInfo) {
	t := design.TokensOf()
	ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		transitioning := info.state.State == "starting" || info.state.State == "stopping"
		inlineBadge(stateLabelFor(design.ContextLocale(), info.state.State), engineStateKind(info.state.State), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: transitioning}).
			Style(style.MinWidth(serviceStateBadgeMinWidth()))
		if info.isCurrent {
			b := smBadge(tr("services.magpie.badge.current"), design.StateNeutral, badgeSoft)
			if info.state.LANAccess {
				design.Tooltip(b, tr("services.card.badge.lan"))
			}
		} else if info.state.LANAccess {
			smBadge(tr("services.card.badge.lan"), design.StateNeutral, badgeSoft)
		}
	})
}

func (s *viewState) renderServiceEndpointCopyChip(state core.EngineState, innerR float32) {
	displayURL, hasEndpoint := serviceEndpointDisplay(state)
	if !hasEndpoint {
		return
	}
	t := design.TokensOf()
	shortAddr := strings.TrimPrefix(strings.TrimPrefix(displayURL, "http://"), "https://")
	pillLabel := pick(state.LANAccess, trf("services.card.lan_listen", "addr", shortAddr), shortAddr)
	attrs := []style.Attr{
		style.AlignSelf(style.Center), style.Align(style.Center), style.MinWidth(0),
		style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.XS), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.MicroX), style.Radius(min(innerR, t.Radius.SM)),
		collapseTransition(),
	}
	if currentPreferences().HighContrast {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault))
	}
	copyChip := ui.Row().Key("svc-endpoint-pill-" + serviceKey(state)).Style(attrs...).
		Role(ui.RoleButton).Focusable().
		Label(tr("services.card.copy_endpoint") + " · " + pillLabel).
		OnClick(func() { s.copyServiceEndpoint(state) })
	design.Tooltip(copyChip, tr("services.card.copy_endpoint")+"\n"+displayURL)
	applyHoverPressBg(copyChip, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	copyChip.Children(func() {
		ui.Text(pillLabel).Style(
			style.Font("monospace"), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"),
			style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true),
		).TruncateMiddle()
		design.Icon(remixicon.Copy).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}

func (s *viewState) renderRunningServiceCard(state core.EngineState, idx int, multi bool) {
	t := design.TokensOf()
	rt := s.activeRuntimeSlice()
	outerR, innerR := t.Radius.Surface, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding)
	svcKey := serviceKey(state)
	gwStatus := s.gatewayStatusSnapshot()
	targetKey := s.serviceGatewayTargetKey(rt, state)
	info := runningServiceCardInfo{
		state:       state,
		svcKey:      svcKey,
		idx:         idx,
		expanded:    s.isServiceExpanded(svcKey, idx),
		modelName:   s.serviceModelTitle(state),
		engineTitle: serviceEngineTitle(state),
		ctxStr:      s.runningServiceContextLabel(rt, state, multi),
		innerR:      innerR,
		isCurrent:   targetKey != "" && isCurrentGatewayTarget(gwStatus, targetKey),
	}

	cardBox := design.ApplyMaterial(ui.Column().Key("managed-service-card-"+svcKey).Style(style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Group)), design.MaterialCard).Style(style.Radius(outerR))
	if s.runningServiceDrawerActive(rt, state, info.modelName) {
		applyAccentBorderOverlay(cardBox, t.Color.Accent, outerR)
	}
	cardInnerW := max(float32(200), containerWidth(cardBox, 0)-t.Card.PaddingX*2-2)
	cardBox.Children(func() {
		withContainerWidthHint(cardInnerW, func() {
			hWrap(t.Space.Rel.Tight, func() {
				s.renderRunningServiceToggleRow(info)
				renderRunningServiceHeaderBadges(info)
			}).Style(style.MinHeight(40))
			collapseReveal("svc-body-"+svcKey, info.expanded, t.Space.Rel.Group, func() {
				s.renderRunningServiceMetricsWell(state, info.modelName, info.ctxStr, innerR)
				collapseReveal("svc-progress-"+svcKey, state.State == "starting" || state.State == "stopping", t.Space.Rel.Atomic, func() {
					progressBar(-1, tr("engine.status.transitioning"))
				})
				ui.Column().Key("svc-footer-"+svcKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), siblingPositionTransition()).Children(func() {
					cardDivider()
					s.renderServiceCardActionsAndTunnel(state, info.modelName, info.engineTitle, innerR, multi)
				})
			})
		})
	})
}

func (s *viewState) renderRunningServiceMetricsWell(state core.EngineState, modelName, ctxStr string, innerR float32) {
	t := design.TokensOf()
	portCtxVal, sourceSub := s.runningServiceRuntimeSummary(state, ctxStr)

	well := cardInsetWell(ui.Box().Style(
		style.Width(style.Fill), style.MinWidth(0),
		style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
	)).Style(style.Radius(innerR))
	innerW := max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2)
	cols := gridColumnsForWidth(innerW, 172, t.Space.Rel.Section, 3)

	well.Children(func() {
		ui.Box().Style(
			style.Width(style.Fill), style.MinWidth(0),
			style.Columns(style.Repeat(cols, style.Fr(1))),
			style.Gap(t.Space.Rel.Section),
		).Children(func() {
			renderServiceMetricColumn("services.card.metric.speed", func() {
				s.renderRunningServiceSpeedMetric(state, modelName)
			})
			renderServiceMetricColumn("services.card.metric.memory", func() {
				s.renderRunningServiceMemoryMetric(state)
			})
			renderServiceMetricColumn("services.card.metric.runtime", func() {
				truncText(portCtxVal, t.Type.Section, 600, t.Color.FgPrimary, true)
				truncText(sourceSub, t.Type.Caption, 400, t.Color.FgSecondary, true)
			})
		})
	})
}

func renderServiceMetricColumn(labelKey string, body func()) {
	t := design.TokensOf()
	ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		lbl := tr(labelKey)
		lblEl := ui.Text(lbl).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(lblEl, lbl, lbl, t.Type.ShellLabel, false)
		body()
	})
}

func (s *viewState) runningServiceRuntimeSummary(state core.EngineState, ctxStr string) (string, string) {
	portCtxParts := appendNonEmpty(nil,
		pick(state.Port > 0, trf("services.recent.port_fixed", "port", fmt.Sprintf("%d", state.Port)), ""),
		ctxStr,
	)
	portCtxVal := nonEmptyOrMissing(joinParts(portCtxParts))
	rt := s.activeRuntimeSlice()
	sourceSub := pick(rt.IsRemote, s.nodeName(s.runtimeNodeSnapshot(rt)),
		pick(state.Adopted, tr("services.card.source.adopted"), tr("services.card.source.managed")))
	if state.Pid > 0 {
		sourceSub = fmt.Sprintf("PID %d · %s", state.Pid, sourceSub)
	}
	return portCtxVal, sourceSub
}

func (s *viewState) renderRunningServiceSpeedMetric(state core.EngineState, modelName string) {
	t := design.TokensOf()
	bestSpeed, _ := s.bestSpeedForService(state)
	speedMinW := tabularSampleWidth(trf("services.card.metric.speed_value", "tps", "999.9"), t.Type.Section, 600)
	ui.Row().Style(
		style.Width(style.Fill), style.MinWidth(0), style.Wrap(true),
		style.Align(style.Baseline), style.Gap(t.Space.Rel.Tight), style.MinHeight(t.Control.SM),
	).Children(func() {
		if bestSpeed == nil {
			truncText(tr("services.card.metric.speed_unmeasured"), t.Type.Caption, 400, t.Color.FgTertiary, false)
			return
		}
		speedText := trf("services.card.metric.speed_value", "tps", fmt.Sprintf("%.1f", bestSpeed.TokensPerSecond))
		ui.Box().Style(style.MinWidth(speedMinW), style.Shrink(1), style.MaxWidth(style.Percent(100))).Children(func() {
			truncText(speedText, t.Type.Section, 600, design.TokensOf().State.ForKind(design.StateSuccess), true).Style(style.MaxWidth(style.Percent(100)))
		})
		if bestSpeed.ReportRef != "" {
			ref := bestSpeed.ReportRef
			sizedButton(design.ButtonLink, design.SizeSM, tr("services.card.metric.view_report")).
				Label(trf("services.card.metric.view_report_label", "model", modelName)).Style(style.NoShrink(true)).
				OnClick(func() {
					s.openReport(ref)
					s.notify()
				})
		}
	})
}

func (s *viewState) renderRunningServiceMemoryMetric(state core.EngineState) {
	t := design.TokensOf()
	memVal := serviceMemoryDisplay(state)
	memGB, _, memKnown := core.ServiceMemoryUsage(state)
	memSummary := s.currentMemorySummary()
	truncText(memVal, t.Type.Section, 600, t.Color.FgPrimary, true)
	if memKnown && memSummary.Known && memSummary.AvailableGB > 0 {
		ratio := max(0, min(1, memGB/memSummary.AvailableGB))
		miniProgressBar(ratio, pick(ratio >= 0.85, t.Color.Warning.Solid, t.Color.Accent), 180)
		return
	}
	ui.Box().Style(style.Width(style.Fill), style.MaxWidth(180), style.Height(4))
}

func (s *viewState) renderOrphanedServiceCard(state core.EngineState) {
	t := design.TokensOf()
	noticeBanner(noticeBannerOptions{
		Kind: design.StateWarning, Icon: remixicon.CircleAlert,
		Title: tr("services.orphan.title"), Message: tr("engine.service.orphan_notice"),
		Details: func() {
			vStack(t.Space.Rel.Atomic, func() {
				if state.ModelName != "" {
					keyValueRow(tr("common.model"), state.ModelName, false)
				} else if state.Candidate != "" {
					keyValueRow(tr("engine.service.candidate_label"), displayName(state.Candidate), false)
				}
				if state.Pid > 0 {
					keyValueRow("PID", fmt.Sprintf("%d", state.Pid), true)
				}
				if ep, ok := serviceEndpointDisplay(state); ok {
					keyValueRow(tr("common.service_endpoint"), ep, true)
				}
			}).Key("orphan-details-" + serviceKey(state))
		},
		Actions: func() {
			if state.ServiceID == "" {
				s.stopOrphanButton()
				return
			}
			disabled := s.busy || s.running() != nil
			s.destructiveDialog(destructiveOption{
				kind: destructiveStopOrphan, id: state.ServiceID, disabled: disabled,
				label: tr("engine.orphan.stop"), confirmLabel: tr("engine.orphan.stop_confirm"), prompt: tr("engine.orphan.stop_prompt"),
			}, func() {
				s.stopOrphanServiceByID(state.ServiceID)
				s.notify()
			})
			if orphanRecordRecoverable(state) {
				s.destructiveDialog(destructiveOption{
					kind: destructiveDiscardOrphan, id: state.ServiceID, disabled: disabled,
					label: tr("engine.orphan.discard"), confirmLabel: tr("engine.orphan.discard_confirm"), prompt: tr("engine.orphan.discard_prompt"),
				}, func() {
					s.discardOrphanServiceByID(state.ServiceID)
					s.notify()
				})
			}
		},
	})
}

func (s *viewState) renderFailedManagedCard(state core.EngineState) {
	actions := func() {
		if state.LogPath != "" {
			outlineIconButton(remixicon.FileText, tr("services.card.action.log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
		}
		if s.canStartManagedEngine() {
			primaryIconButton(remixicon.RotateCw, tr("services.card.action.retry")).OnClick(s.startManagedEngine)
		}
	}
	if state.Error != nil {
		errorRecoveryBannerWithHeadline(tr("services.failed.title"), "", state.Error, actions)
		return
	}
	noticeBanner(noticeBannerOptions{Kind: design.StateDanger, Icon: remixicon.CircleAlert, Title: tr("services.failed.title"), Actions: actions})
}

func (s *viewState) renderIdleManagedCard() {
	rt := s.activeRuntimeSlice()
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.Server, Title: tr("services.empty.title"), Description: tr("services.empty.desc"), Surface: emptySunken,
		Action: func() {
			hWrapCenter(design.TokensOf().Space.Rel.Tight, func() {
				if rt.IsRemote {
					leadingIconButton(design.ButtonPrimary, remixicon.Plus, tr("common.action.start_model")).
						Disabled(!rt.Online || s.busy).OnClick(func() {
						s.openServiceParamsDrawerForNew()
						s.notify()
					})
				} else if s.canStartManagedEngine() {
					primaryActionButton(tr("common.action.start_service"), s.actionBusy("start-engine")).
						Disabled(s.busy).OnClick(func() {
						s.startManagedEngine()
						s.notify()
					})
				}
				button(tr("overview.action.view_recommendations")).OnClick(func() {
					s.navigateTo("overview", "")
					s.notify()
				})
				button(tr("common.action.open_models")).OnClick(func() {
					s.navigateTo("models", "")
					s.notify()
				})
			})
		},
	})
}

func defaultServiceContextSize(v int64) int64 { return cmp.Or(v, int64(8192)) }
