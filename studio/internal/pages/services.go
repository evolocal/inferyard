package pages

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	uiBytesPerGiB                                                 = 1024.0 * 1024.0 * 1024.0
	recentServicesCollapseThreshold, recentServicesDefaultVisible = 5, 4
)

type (
	uiHardwareMemoryInfo  = catalog.MemoryPool
	uiHardwareMemoryCache struct {
		valid          bool
		rawCopy        []byte
		host, discrete uiHardwareMemoryInfo
		parseCount     int
	}
	pendingServicePrep struct {
		model, engine string
		contextSize   int64
	}
	serviceMemoryBarOptions struct {
		WeightsGB, KVGB                   float64
		HasLowMemoryTier, CanLowerContext bool
		OnRefresh                         func()
	}
	serviceMetricTileSpec struct {
		Radius            float32
		Label, Value, Sub string
		Tabular           bool
		Icon              func()
	}
	recentServiceEntry struct {
		preset                                     core.ServicePreset
		modelAvailable, siblingRunning, memBlocked bool
		runningSvc                                 core.EngineState
		budget                                     core.ServiceMemoryBudget
		family                                     string
		ctxSize                                    int64
	}
	discEntry struct {
		s inferyard.DiscoveredService
		e inferyard.DiscoveredEndpoint
	}
)

func deref[T any](p *T) (z T) {
	if p != nil {
		return *p
	}
	return z
}
func firstTrimmed(xs []string) string {
	if len(xs) > 0 {
		return strings.TrimSpace(xs[0])
	}
	return ""
}
func filterSlice[T any](in []T, ok func(T) bool) []T {
	return filterMap(in, func(v T) (T, bool) { return v, ok(v) })
}
func filterMap[T, U any](in []T, fn func(T) (U, bool)) (out []U) {
	for _, v := range in {
		if u, keep := fn(v); keep {
			out = append(out, u)
		}
	}
	return
}
func findFirst[T any](xs []T, ok func(T) bool) (z T, _ bool) {
	if i := slices.IndexFunc(xs, ok); i >= 0 {
		return xs[i], true
	}
	return z, false
}
func defaultServiceContextSize(v int64) int64 { return cmp.Or(v, int64(8192)) }
func nonEmptyOrMissing(v string) string       { return pick(strings.TrimSpace(v) == "", "—", v) }
func roundUIMemoryGB(v float64) float64       { return pick(v <= 0, 0.0, math.Round(v*100)/100) }
func engineSupportsContextTuning(family string) bool {
	return !strings.EqualFold(strings.TrimSpace(family), "mlx-lm")
}
func applyAccentBorderOverlay(el ui.Element, a style.Color, r float32) {
	design.ApplyBorderOverlay(el, 1.5, a, r)
}
func svcOptBadge(cond bool, label string, kind design.StateKind, st badgeStyle) {
	if cond {
		smBadge(label, kind, st)
	}
}
func svcMaybeTip(el ui.Element, tip string) {
	if tip != "" {
		design.Tooltip(el, tip)
	}
}
func svcKV(cond bool, label, val string, tabular bool) {
	if cond && val != "" {
		keyValueRow(label, val, tabular)
	}
}
func svcHCBorder(attrs []style.Attr, c style.Color) []style.Attr {
	if currentPreferences().HighContrast {
		return append(attrs, style.BorderWidth(1), style.BorderColor(c))
	}
	return attrs
}
func svcActionRow(wrap bool, gap float32, fn func()) {
	design.TooltipGroup(ui.Row().Style(style.Align(style.Center), style.Gap(gap), pick(wrap, style.Wrap(true), style.NoShrink(true))), fn)
}
func svcShellLabel(txt string, extra ...style.Attr) ui.Element {
	t := design.TokensOf()
	return ui.Text(txt).Style(append([]style.Attr{style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true)}, extra...)...)
}
func svcFillCol(key string, gap float32, fn func()) ui.Element {
	return ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(gap), sizeHeightTransition()).Children(fn)
}

// --- Services Page View & Managed Cards ---

func (s *viewState) servicesView() {
	t, rt := design.TokensOf(), s.activeRuntimeSlice()
	collapseReveal("services-remote-offline-"+rt.NodeID, rt.IsRemote && !rt.Online, 0, func() { s.libraryRemoteOfflineStrip(s.runtimeNodeSnapshot(rt)) })
	s.renderServicesKPIStrip()
	s.renderExitedServiceCard()
	sec := func(gap float32, titleKey string, trailing, body func()) {
		vStack(gap, func() {
			hRow(t.Space.Rel.Tight, func() { heading(tr(titleKey), 3).Style(style.Grow(1), style.MinWidth(0)); trailing() })
			body()
		})
	}
	sec(t.Space.Rel.Group, "services.section.managed", func() { s.renderMagpieConnectTrigger("services-magpie-connect", tr("services.magpie.connect")) }, s.managedServiceSection)
	if !rt.IsRemote {
		sec(t.Space.Rel.Tight, "services.section.discovered", func() {
			refreshIconButton(tr("engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(func() { s.refreshDiscovery(); s.notify() })
		}, s.discoveredServicesSection)
	}
}
func (s *viewState) managedServiceSection() {
	rt, gap := s.activeRuntimeSlice(), design.TokensOf().Space.Rel.Group
	services, preparing := rt.Services, s.pendingStandalonePreparations()
	vStack(gap, func() {
		if len(services) > 0 || len(preparing) > 0 {
			multi := len(services)+len(preparing) > 1
			staggerColumn("managed-service-list", gap, func(items *design.StaggerList) {
				for idx, svc := range services {
					items.Item(pick(svc.ServiceID != "", "svc-"+svc.ServiceID, fmt.Sprintf("svc-at-%d", idx)), func() {
						pick(svc.State == "orphaned", func() { s.renderOrphanedServiceCard(svc) }, func() { s.renderRunningServiceCard(svc, idx, multi) })()
					})
				}
				for _, prep := range preparing {
					items.Item("prep-"+prep.engine+"|"+prep.model, func() { s.renderPreparingServiceCard(prep) })
				}
			})
			return
		}
		if st := rt.PrimaryState; st.State == "failed" {
			actions := func() {
				if st.LogPath != "" {
					outlineIconButton(remixicon.FileText, tr("services.card.action.log")).OnClick(func() { s.openEngineCardLog(st.LogPath) })
				}
				if s.canStartManagedEngine() {
					primaryIconButton(remixicon.RotateCw, tr("services.card.action.retry")).OnClick(s.startManagedEngine)
				}
			}
			pick(st.Error != nil, func() { errorRecoveryBannerWithHeadline(tr("services.failed.title"), "", st.Error, actions) }, func() {
				noticeBanner(noticeBannerOptions{Kind: design.StateDanger, Icon: remixicon.CircleAlert, Title: tr("services.failed.title"), Actions: actions})
			})()
			return
		}
		emptyGuideCard(emptyGuideOptions{Icon: remixicon.Server, Title: tr("services.empty.title"), Description: tr("services.empty.desc"), Surface: emptySunken, Action: func() {
			hWrapCenter(design.TokensOf().Space.Rel.Tight, func() {
				if rt.IsRemote {
					leadingIconButton(design.ButtonPrimary, remixicon.Plus, tr("common.action.start_model")).Disabled(!rt.Online || s.busy).OnClick(func() { s.openServiceParamsDrawerForNew(); s.notify() })
				} else if s.canStartManagedEngine() {
					primaryActionButton(tr("common.action.start_service"), s.actionBusy("start-engine")).Disabled(s.busy).OnClick(func() { s.startManagedEngine(); s.notify() })
				}
				button(tr("overview.action.view_recommendations")).OnClick(func() { s.navigateTo("overview", ""); s.notify() })
				button(tr("common.action.open_models")).OnClick(func() { s.navigateTo("models", ""); s.notify() })
			})
		}})
	}).Key("managed-service-section").Style(sizeHeightTransition())
}
func (s *viewState) renderServiceEndpointCopyChip(state core.EngineState, innerR float32) {
	displayURL, ok := serviceEndpointDisplay(state)
	if !ok {
		return
	}
	t, shortAddr := design.TokensOf(), strings.TrimPrefix(strings.TrimPrefix(displayURL, "http://"), "https://")
	pillLabel := pick(state.LANAccess, trf("services.card.lan_listen", "addr", shortAddr), shortAddr)
	chip := applyHoverPressBg(ui.Row().Key("svc-endpoint-pill-"+serviceKey(state)).Style(svcHCBorder([]style.Attr{style.AlignSelf(style.Center), style.Align(style.Center), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.XS), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.MicroX), style.Radius(min(innerR, t.Radius.SM)), collapseTransition()}, t.Color.BorderDefault)...).Role(ui.RoleButton).Focusable().Label(tr("services.card.copy_endpoint")+" · "+pillLabel).OnClick(func() { s.copyServiceEndpoint(state) }), style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	design.Tooltip(chip, tr("services.card.copy_endpoint")+"\n"+displayURL)
	chip.Children(func() {
		ui.Text(pillLabel).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		design.Icon(remixicon.Copy).Style(style.Width(12), style.Height(12), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}

func (s *viewState) renderRunningServiceCard(state core.EngineState, idx int, multi bool) {
	t, rt := design.TokensOf(), s.activeRuntimeSlice()
	outerR, innerR, svcKey := t.Radius.Surface, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), serviceKey(state)
	expanded, hasExp := s.expandedServices[svcKey]
	expanded, modelName, engineTitle := pick(hasExp, expanded, idx == 0), s.serviceModelTitle(state), serviceEngineTitle(state)
	ctxStr := cmp.Or(formatContextTokens(state.ContextSize), pick(!multi && !rt.IsRemote && s.startup.ContextSize > 0, formatContextTokens(s.startup.ContextSize), ""))
	targetKey := s.serviceGatewayTargetKey(rt, state)
	isCurrent := targetKey != "" && isCurrentGatewayTarget(s.gatewayStatusSnapshot(), targetKey)
	drawerActive := s.serviceParams.open && s.serviceParams.mode == serviceParamsModeRunning && (s.serviceParams.serviceID == state.ServiceID || (state.ServiceID == "" && s.serviceParams.model == modelName))
	if !drawerActive && s.serviceUsage.open {
		localU, hasLocal := serviceLocalURL(state)
		tun := s.tunnelForService(rt.NodeID, state.ServiceID)
		drawerActive = (!rt.IsRemote && hasLocal && normalizeOpenAIBaseURL(localU) == s.serviceUsage.baseURL) || (rt.IsRemote && tun != nil && normalizeOpenAIBaseURL(tun.LocalURL) == s.serviceUsage.baseURL)
	}
	cardBox := design.ApplyMaterial(ui.Column().Key("managed-service-card-"+svcKey).Style(style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Group)), design.MaterialCard).Style(style.Radius(outerR))
	if drawerActive {
		applyAccentBorderOverlay(cardBox, t.Color.Accent, outerR)
	}
	cardBox.Children(func() {
		withContainerWidthHint(max(float32(200), containerWidth(cardBox, 0)-t.Card.PaddingX*2-2), func() {
			hWrap(t.Space.Rel.Tight, func() {
				toggleRow := applyHoverPressBg(ui.Row().Key("toggle-"+svcKey).Style(style.Grow(1), style.MinWidth(200), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY), style.Radius(t.Radius.XS), siblingPositionTransition()).Role(ui.RoleButton).Focusable().Expanded(expanded).Label(modelName).OnClick(func() { setMap(&s.expandedServices, svcKey, !expanded); s.notify() }), style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
				var nameEl, engEl, metaEl ui.Element
				var metaLine string
				toggleRow.Children(func() {
					chevronBox(expanded)
					modelIconBox(s.modelIconHint(modelName)+" "+state.Model, 32, innerR)
					vGrow(t.Space.Rel.Atomic, func() {
						nameEl = truncTextMiddleNoFocus(modelName, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
						backend := strings.TrimSpace(core.ComputeBackendLabel(s.serviceComputeBackend(state)))
						if parts := strings.Split(backend, "·"); backend != "" && engineTitle != "" && strings.TrimSpace(parts[len(parts)-1]) != "" && strings.Contains(strings.ToLower(engineTitle), strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))) {
							backend = ""
						}
						metaParts := appendNonEmpty(nil, backend, pick(state.Adopted, tr("services.card.badge.adopted"), ""), pick(isCurrent && state.LANAccess, tr("services.card.badge.lan"), ""))
						hRow(t.Space.Rel.Atomic, func() {
							if engineTitle != "" {
								renderBrandEngineIcon(state.Family+" "+state.Adapter+" "+s.engineIconHint(engineTitle)+" "+state.Executable, 12, t.Color.FgSecondary)
								engEl = secondaryCaption(engineTitle).Style(style.NoShrink(true), style.MinWidth(0), style.MaxWidth(style.Percent(55)), style.SingleLine(true)).TruncateMiddle()
							}
							if len(metaParts) > 0 {
								metaLine = pick(engineTitle != "", "· ", "") + strings.Join(metaParts, " · ")
								metaEl = captionNum(metaLine).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
							}
						}).Style(style.MinWidth(0), style.MinHeight(captionLineHeight()))
					})
				})
				var tips []string
				appendTruncatedTip(&tips, nameEl, modelName, t.Type.CardTitle, 700)
				appendTruncatedTip(&tips, engEl, engineTitle, t.Type.Caption, 400)
				if metaLine != "" && isElementTextTruncated(metaEl, metaLine, metaLine, t.Type.Caption, 400) {
					tips = append(tips, strings.TrimPrefix(metaLine, "· "))
				}
				svcMaybeTip(toggleRow, strings.Join(tips, "\n"))
				hShrink(t.Space.Rel.Atomic, func() {
					loc := design.ContextLocale()
					minW := dotBadgeMinWidth(currentTheme().Rem(.86), 12+t.Space.Rel.Atomic, stateLabelFor(loc, "running"), stateLabelFor(loc, "starting"), stateLabelFor(loc, "stopping"), stateLabelFor(loc, "stopped"), stateLabelFor(loc, "failed"))
					inlineBadge(stateLabelFor(loc, state.State), engineStateKind(state.State), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: state.State == "starting" || state.State == "stopping"}).Style(style.MinWidth(minW))
					if isCurrent || state.LANAccess {
						svcMaybeTip(smBadge(tr(pick(isCurrent, "services.magpie.badge.current", "services.card.badge.lan")), design.StateNeutral, badgeSoft), pick(isCurrent && state.LANAccess, tr("services.card.badge.lan"), ""))
					}
				})
			}).Style(style.MinHeight(40))
			collapseReveal("svc-body-"+svcKey, expanded, t.Space.Rel.Group, func() {
				s.renderRunningServiceMetricsWell(state, modelName, ctxStr, innerR)
				collapseReveal("svc-progress-"+svcKey, state.State == "starting" || state.State == "stopping", t.Space.Rel.Atomic, func() { progressBar(-1, tr("engine.status.transitioning")) })
				ui.Column().Key("svc-footer-"+svcKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), siblingPositionTransition()).Children(func() {
					cardDivider()
					s.renderServiceCardActionsAndTunnel(state, modelName, engineTitle, innerR, multi)
				})
			})
		})
	})
}
func (s *viewState) renderRunningServiceMetricsWell(state core.EngineState, modelName, ctxStr string, innerR float32) {
	t, rt := design.TokensOf(), s.activeRuntimeSlice()
	portCtxVal := nonEmptyOrMissing(joinParts(appendNonEmpty(nil, pick(state.Port > 0, trf("services.recent.port_fixed", "port", fmt.Sprintf("%d", state.Port)), ""), ctxStr)))
	sourceSub := pick(rt.IsRemote, s.nodeName(s.runtimeNodeSnapshot(rt)), pick(state.Adopted, tr("services.card.source.adopted"), tr("services.card.source.managed")))
	sourceSub = pick(state.Pid > 0, fmt.Sprintf("PID %d · %s", state.Pid, sourceSub), sourceSub)
	well := cardInsetWell(ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Style(style.Radius(innerR))
	cols := gridColumnsForWidth(max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2), 172, t.Space.Rel.Section, 3)
	col := func(k string, body func()) {
		ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			lbl := tr(k)
			design.TooltipIfTruncated(svcShellLabel(lbl), lbl, lbl, t.Type.ShellLabel, false)
			body()
		})
	}
	well.Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Section)).Children(func() {
			col("services.card.metric.speed", func() {
				best, _ := s.bestSpeedForService(state)
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Baseline), style.Gap(t.Space.Rel.Tight), style.MinHeight(t.Control.SM)).Children(func() {
					if best == nil {
						truncText(tr("services.card.metric.speed_unmeasured"), t.Type.Caption, 400, t.Color.FgTertiary, false)
						return
					}
					ui.Box().Style(style.MinWidth(tabularSampleWidth(trf("services.card.metric.speed_value", "tps", "999.9"), t.Type.Section, 600)), style.Shrink(1), style.MaxWidth(style.Percent(100))).Children(func() {
						truncText(trf("services.card.metric.speed_value", "tps", fmt.Sprintf("%.1f", best.TokensPerSecond)), t.Type.Section, 600, t.State.ForKind(design.StateSuccess), true).Style(style.MaxWidth(style.Percent(100)))
					})
					if ref := best.ReportRef; ref != "" {
						sizedButton(design.ButtonLink, design.SizeSM, tr("services.card.metric.view_report")).Label(trf("services.card.metric.view_report_label", "model", modelName)).Style(style.NoShrink(true)).OnClick(func() { s.openReport(ref); s.notify() })
					}
				})
			})
			col("services.card.metric.memory", func() {
				truncText(serviceMemoryDisplay(state), t.Type.Section, 600, t.Color.FgPrimary, true)
				memGB, _, ok := core.ServiceMemoryUsage(state)
				if memSum := s.currentMemorySummary(); ok && memSum.Known && memSum.AvailableGB > 0 {
					r := max(0, min(1, memGB/memSum.AvailableGB))
					miniProgressBar(r, pick(r >= 0.85, t.Color.Warning.Solid, t.Color.Accent), 180)
				} else {
					ui.Box().Style(style.Width(style.Fill), style.MaxWidth(180), style.Height(4))
				}
			})
			col("services.card.metric.runtime", func() {
				truncText(portCtxVal, t.Type.Section, 600, t.Color.FgPrimary, true)
				truncText(sourceSub, t.Type.Caption, 400, t.Color.FgSecondary, true)
			})
		})
	})
}
func (s *viewState) renderOrphanedServiceCard(state core.EngineState) {
	noticeBanner(noticeBannerOptions{
		Kind: design.StateWarning, Icon: remixicon.CircleAlert, Title: tr("services.orphan.title"), Message: tr("engine.service.orphan_notice"),
		Details: func() {
			vStack(design.TokensOf().Space.Rel.Atomic, func() {
				svcKV(state.ModelName != "", tr("common.model"), state.ModelName, false)
				svcKV(state.ModelName == "" && state.Candidate != "", tr("engine.service.candidate_label"), displayName(state.Candidate), false)
				svcKV(state.Pid > 0, "PID", fmt.Sprintf("%d", state.Pid), true)
				ep, ok := serviceEndpointDisplay(state)
				svcKV(ok, tr("common.service_endpoint"), ep, true)
			}).Key("orphan-details-" + serviceKey(state))
		},
		Actions: func() {
			if state.ServiceID == "" {
				s.stopOrphanButton()
				return
			}
			dis := s.busy || s.running() != nil
			s.destructiveDialog(destructiveOption{kind: destructiveStopOrphan, id: state.ServiceID, disabled: dis, label: tr("engine.orphan.stop"), confirmLabel: tr("engine.orphan.stop_confirm"), prompt: tr("engine.orphan.stop_prompt")}, func() { s.runOrphanAction(state.ServiceID, false); s.notify() })
			if orphanRecordRecoverable(state) {
				s.destructiveDialog(destructiveOption{kind: destructiveDiscardOrphan, id: state.ServiceID, disabled: dis, label: tr("engine.orphan.discard"), confirmLabel: tr("engine.orphan.discard_confirm"), prompt: tr("engine.orphan.discard_prompt")}, func() { s.runOrphanAction(state.ServiceID, true); s.notify() })
			}
		},
	})
}

// --- KPI Strip, Preparing & Exited Cards ---

func (s *viewState) renderServicesKPIStrip() {
	active, preparing, isRemote := s.activeManagedServices(), s.pendingStandalonePreparations(), s.remoteView()
	dot, sub := design.StateNeutral, tr("services.kpi.idle_sub")
	switch {
	case len(active) > 0:
		dot, sub = design.StateSuccess, trf("services.kpi.instances_count", "count", len(active))
	case len(preparing) > 0:
		dot, sub = design.StateActive, tr("sidebar.status.service_starting")
	case !isRemote && (s.hasOrphanService("") || s.engineState.State == "orphaned"):
		dot, sub = design.StateWarning, tr("services.page.summary_orphaned")
	case !isRemote && s.engineState.State == "failed":
		dot, sub = design.StateDanger, tr("services.page.summary_failed")
	}
	usedItem, availItem := kpiStripItem{Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"), Value: "—"}, kpiStripItem{Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"), Value: "—"}
	if mem := s.currentMemorySummary(); mem.Known {
		usedItem, availItem = knownMemoryKPIItems(mem)
	} else if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); snap != nil && err == nil {
		hw, missing := snap.object("hardware"), tr("common.unknown")
		avail, total := deviceBytesFor(hw["memory_available_bytes"]), deviceBytesFor(hw["memory_total_bytes"])
		avail, total = pick(avail == missing, "", avail), pick(total == missing, "", total)
		availItem.Value, availItem.Sub = cmp.Or(avail, "—"), pick(total != "", trf("services.page.summary_memory", "available", cmp.Or(avail, missing), "total", total), "")
	}
	kpiStrip([]kpiStripItem{{Icon: remixicon.Server, Label: tr("services.kpi.active"), Value: fmt.Sprintf("%d", len(active)), Sub: sub, DotKind: dot, ShowDot: true}, usedItem, availItem})
}
func knownMemoryKPIItems(mem core.ServiceMemoryBudget) (kpiStripItem, kpiStripItem) {
	usedSub, availSub, showBar, barKind := "", pick(mem.TotalGB > 0, trf("services.kpi.memory_total_sub", "total", fmt.Sprintf("%.0f", mem.TotalGB)), ""), false, design.StateSuccess
	var ratio float64
	if mem.AvailableGB > 0 {
		usedSub, ratio, showBar = trf("services.kpi.memory_budget_sub", "available", fmt.Sprintf("%.1f", mem.AvailableGB)), mem.UsedGB/mem.AvailableGB, true
		barKind = pick(ratio >= 0.98, design.StateDanger, pick(ratio >= 0.85, design.StateWarning, design.StateSuccess))
	}
	return kpiStripItem{Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"), Value: fmt.Sprintf("%.1f", mem.UsedGB), Unit: "GiB", Sub: usedSub},
		kpiStripItem{Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"), Value: fmt.Sprintf("%.1f", mem.RemainingGB), Unit: "GiB", Sub: availSub, ShowBar: showBar && availSub == "", BarRatio: ratio, BarKind: barKind}
}
func (s *viewState) pendingStandalonePreparations() (out []pendingServicePrep) {
	services := s.effectiveManagedServices()
	for model, active := range s.standalone.preparing {
		if !active || strings.TrimSpace(model) == "" {
			continue
		}
		modelAsset, hasModel := s.findModelAsset(model)
		att := s.standalone.lastParams[model]
		wantID := pick(att.engine != "", core.ServiceIDFor(model, att.engine), "")
		if !slices.ContainsFunc(services, func(st core.EngineState) bool {
			if wantID != "" && st.ServiceID != "" {
				return st.ServiceID == wantID
			}
			return ((st.ModelName != "" && st.ModelName == model) || displayName(st.Model) == model || (hasModel && standaloneServiceMatchesModel(st, modelAsset))) && (att.engine == "" || st.EngineName == "" || st.EngineName == att.engine)
		}) {
			out = append(out, pendingServicePrep{model: model, engine: att.engine, contextSize: att.context})
		}
	}
	slices.SortFunc(out, func(a, b pendingServicePrep) int { return cmp.Compare(a.model, b.model) })
	return
}
func (s *viewState) renderPreparingServiceCard(prep pendingServicePrep) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Key("preparing-service-card-"+core.ServiceIDFor(prep.model, prep.engine)).Style(style.Width(style.Fill), style.MinHeight(140), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Tight)), design.MaterialCard).Style(style.Radius(t.Radius.Surface)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			modelIconBox(s.modelIconHint(prep.model), 28, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding))
			truncTextMiddle(prep.model, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			if prep.engine != "" {
				s.enginePill(prep.engine)
			}
			ctxStr := formatContextTokens(prep.contextSize)
			svcOptBadge(ctxStr != "", ctxStr, design.StateNeutral, badgeOutline)
			hCenter(t.Space.Rel.Atomic, func() {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				smBadge(tr("models.serve.badge.preparing"), design.StateActive, badgeSoft)
			})
		})
		progressBar(-1, tr("sidebar.status.service_starting"))
	})
}
func (s *viewState) renderExitedServiceCard() {
	notices, t := s.effectiveExitedNotices(), design.TokensOf()
	collapseReveal("services-exited-notices", len(notices) > 0, t.Space.Rel.Group, func() {
		multi, hc, scale := len(notices) > 1, currentPreferences().HighContrast, design.StateScale(design.StateDanger)
		staggerColumn("services-exited-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for idx, n := range notices {
				cardKey, modelName := cmp.Or(n.ID, fmt.Sprintf("idx-%d", idx)), cmp.Or(strings.TrimSpace(n.Model), tr("engine.card.title"))
				items.Item("exited-notice-"+cardKey, func() {
					cardBox := ui.Column().Key("service-exited-notice-card-"+cardKey).Style(style.Width(style.Fill), style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface), style.Gap(t.Space.Rel.Group), style.Background(t.Color.Surface), style.BorderWidth(pick(hc, float32(1.5), t.Card.Edge)), style.BorderColor(pick(hc, scale.Solid, scale.Border)))
					if !hc {
						design.ApplyShadow(cardBox, t.Elevation.XS)
					}
					cardBox.Children(func() {
						timeMeta := pick(n.ExitedAt != "", trf("services.exited.exited_at", "time", formatTimestampShort(n.ExitedAt)), pick(n.DetectedAt != "", trf("services.exited.detected_at", "time", formatTimestampShort(n.DetectedAt)), ""))
						meta := joinParts(appendNonEmpty([]string{modelName}, strings.TrimSpace(n.Engine), pick(n.Port > 0, trf("services.recent.port_fixed", "port", fmt.Sprintf("%d", n.Port)), ""), timeMeta))
						hWrap(t.Space.Rel.Group, func() {
							noticeIconBadge(remixicon.CircleAlert, scale)
							ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
								hWrap(t.Space.Rel.Tight, func() {
									truncText(tr("services.exited.title"), t.Type.Body, 600, t.Color.FgPrimary, false)
									svcOptBadge(n.WhileAway, tr("services.exited.while_away_badge"), design.StateDanger, badgeSoft)
									svcOptBadge(n.ExitCode != nil, trf("services.exited.exit_code", "code", fmt.Sprintf("%d", deref(n.ExitCode))), design.StateDanger, badgeOutline)
								})
								ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Atomic)).Children(func() {
									if strings.TrimSpace(n.Model) != "" {
										ui.Box().Style(style.NoShrink(true)).Children(func() { renderBrandModelIcon(s.modelIconHint(n.Model), 14) })
									}
									ui.Text(meta).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0))
								})
							})
						})
						if n.WhileAway {
							prettyText(tr("services.exited.while_away_desc")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
						}
						if hint := pick(strings.TrimSpace(n.Hint) == core.ExitHintOOM, tr("core.service.exit_hint.oom"), strings.TrimSpace(n.Hint)); hint != "" {
							diagnosticCalloutLine(hint, design.StateDanger)
						}
						if len(n.LogTail) > 0 {
							diagnosticLogBlock("exited-log-"+cardKey, tr("services.exited.log_tail"), strings.Join(n.LogTail, "\n"), false)
						}
						cardDivider()
						canLaunch := !s.standalone.isPreparing(n.Model) && s.activeCanLaunchService()
						act := func(r func(func() *ui.SVG, string) ui.Element, ic func() *ui.SVG, k string, dis bool, fn func()) {
							lbl := tr(k)
							r(ic, lbl).Label(pick(multi, lbl+" · "+modelName, lbl)).Disabled(dis).OnClick(func() { fn(); s.notify() })
						}
						design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
							act(primaryIconButton, remixicon.RotateCw, "services.exited.action.restart_same", !canLaunch || n.Model == "" || n.Engine == "", func() { s.handleExitNoticeAction(n, false) })
							act(outlineIconButton, remixicon.SlidersHorizontal, "services.exited.action.adjust_params", !canLaunch, func() { s.handleExitNoticeAction(n, true) })
							if !s.remoteView() {
								act(outlineIconButton, remixicon.FileText, "services.exited.action.view_log", strings.TrimSpace(n.LogPath) == "", func() { s.openEngineCardLog(n.LogPath) })
							}
							ui.Box().Style(style.Grow(1))
							act(outlineIconButton, remixicon.X, "services.exited.action.dismiss", false, func() { s.dismissExitedServiceNoticeByID(n.ID) })
						})
					})
				})
			}
		})
	})
}

// --- Memory Budget & Metric Tiles ---

func parseUIMemoryTimestamp(raw string) (time.Time, bool) {
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	return ts, err == nil
}
func (s *viewState) localHardwareMemoryBudget(forceHostMemory bool) uiHardwareMemoryInfo {
	snap := s.activeDevice().Snapshot
	if !s.hwMemoryCache.valid || !bytes.Equal(s.hwMemoryCache.rawCopy, snap) {
		host, discrete := catalog.LaunchMemoryPools(snap)
		s.hwMemoryCache = uiHardwareMemoryCache{true, append(s.hwMemoryCache.rawCopy[:0], snap...), host, discrete, s.hwMemoryCache.parseCount + 1}
	}
	return pick(forceHostMemory, s.hwMemoryCache.host, s.hwMemoryCache.discrete)
}
func uiEffectiveAvailableMemoryGB(hw uiHardwareMemoryInfo, reflectedUsed, excludedReflected float64) float64 {
	return pick(!hw.Known, 0.0, roundUIMemoryGB(pick(hw.HasSnapshotFree, min(hw.CapGB, hw.SnapshotFreeGB+reflectedUsed+excludedReflected), hw.CapGB)))
}
func (s *viewState) activeLocalServicesMemoryForPool(hw uiHardwareMemoryInfo, excludeServiceID string) (usedGB, reflectedUsedGB, excludedReflectedGB float64) {
	dev := s.activeDevice()
	capT, okC := parseUIMemoryTimestamp(deref(pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)))
	for _, st := range s.activeManagedServices() {
		if (st.State != "starting" && st.State != "running") || (hw.Known && !hw.Unified && (st.GPULayers != nil && *st.GPULayers == 0) != hw.UsingHostPool) {
			continue
		}
		usage := cmp.Or(st.EstimatedMemoryGB, deref(st.RuntimeMemoryGB))
		if m, ok := s.findModelAsset(cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))); usage <= 0 && ok && deref(m.EffectiveMemoryBytes()) > 0 {
			_, _, usage, _ = catalog.EstimateModelMemoryWithArch(*m.EffectiveMemoryBytes(), st.ContextSize, 1.0, m.KVArch())
		}
		if usage <= 0 {
			continue
		}
		startT, okS := parseUIMemoryTimestamp(st.StartedAt)
		ref := pick(st.State == "running" && okC && okS && !startT.After(capT), usage, 0.0)
		if excludeServiceID != "" && (st.ServiceID == excludeServiceID || serviceKey(st) == excludeServiceID) {
			excludedReflectedGB += ref
		} else {
			usedGB, reflectedUsedGB = usedGB+usage, reflectedUsedGB+ref
		}
	}
	return roundUIMemoryGB(usedGB), roundUIMemoryGB(reflectedUsedGB), roundUIMemoryGB(excludedReflectedGB)
}
func (s *viewState) estimateLocalMemoryBudgetWithFactor(model, engine string, ctx int64, gpu *int, kv float64) (core.ServiceMemoryBudget, float64, float64) {
	m, _ := s.findModelAsset(model)
	return s.modelMemoryBudget(m.EffectiveMemoryBytes(), model, engine, ctx, gpu, kv)
}
func (s *viewState) modelMemoryBudget(memBytes *int64, model, engine string, contextSize int64, gpuLayers *int, kvFactor float64) (core.ServiceMemoryBudget, float64, float64) {
	m, _ := s.findModelAsset(model)
	forceHost := gpuLayers != nil && *gpuLayers == 0
	hw := s.localHardwareMemoryBudget(forceHost)
	used, reflectedUsed, excludedReflected := s.activeLocalServicesMemoryForPool(hw, pick(strings.TrimSpace(model) != "" && strings.TrimSpace(engine) != "", core.ServiceIDFor(model, engine), ""))
	var totalGB, availGB, weightsGB, kvGB, est float64
	var hwKnown, estKnown bool
	if hw.Known {
		totalGB, availGB, hwKnown = hw.TotalGB, uiEffectiveAvailableMemoryGB(hw, reflectedUsed, excludedReflected), true
	} else if !s.remoteView() && !forceHost && s.memorySummary.Known {
		totalGB, availGB, hwKnown = s.memorySummary.TotalGB, s.memorySummary.AvailableGB, true
	}
	if deref(memBytes) > 0 {
		weightsGB, kvGB, est, estKnown = catalog.EstimateModelMemoryWithArch(*memBytes, contextSize, kvFactor, m.KVArch())
	}
	remaining, known := roundUIMemoryGB(max(0.0, availGB-used)), hwKnown && estKnown
	return core.ServiceMemoryBudget{TotalGB: totalGB, AvailableGB: availGB, UsedGB: used, EstimatedGB: est, RemainingGB: remaining, Enough: !known || est <= remaining+1e-6, Known: known}, weightsGB, kvGB
}
func (s *viewState) checkMemoryBudget(model, engine string, ctx int64, gpu *int) core.ServiceMemoryBudget {
	b, _, _ := s.estimateLocalMemoryBudgetWithFactor(model, engine, ctx, gpu, 1.0)
	return b
}
func (s *viewState) currentMemorySummary() core.ServiceMemoryBudget {
	if !s.remoteView() && s.memorySummary.Known {
		return s.memorySummary
	}
	return s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
}
func (s *viewState) memorySummaryForPool(hw uiHardwareMemoryInfo) core.ServiceMemoryBudget {
	used, reflectedUsed, _ := s.activeLocalServicesMemoryForPool(hw, "")
	if !hw.Known {
		return core.ServiceMemoryBudget{UsedGB: used, Enough: true}
	}
	avail := uiEffectiveAvailableMemoryGB(hw, reflectedUsed, 0)
	rem := roundUIMemoryGB(max(0.0, avail-used))
	return core.ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: avail, UsedGB: used, RemainingGB: rem, Enough: rem > 0, Known: true}
}
func (s *viewState) refreshDrawerMemorySnapshotSync() {
	if !s.remoteView() && s.service != nil && s.service.RefreshHostMemorySnapshot() {
		s.device, s.memorySummary = s.service.Device(), s.service.CurrentServiceMemorySummary()
	}
}
func (s *viewState) refreshDrawerMemorySnapshot() {
	if s.remoteView() || s.service == nil {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		s.refreshDrawerMemorySnapshotSync()
		return
	}
	svc := s.service
	go func() {
		if svc.RefreshHostMemorySnapshot() {
			dev, sum := svc.Device(), svc.CurrentServiceMemorySummary()
			s.updateView(func() {
				if !s.remoteView() {
					s.device, s.memorySummary = dev, sum
				}
			})
		}
	}()
}
func (s *viewState) drawerMemoryRefreshAction() func() {
	return pick(s.remoteView() || s.service == nil, (func())(nil), s.refreshDrawerMemorySnapshot)
}

func (s *viewState) serviceMemoryBudgetBarWithOptions(budget core.ServiceMemoryBudget, opts serviceMemoryBarOptions) {
	c, t, wGB, kvGB := ui.Current(), design.TokensOf(), opts.WeightsGB, opts.KVGB
	collapseReveal("service-memory-budget-reveal", budget.Known && budget.AvailableGB > 0, t.Space.Rel.Atomic, func() {
		ratio := max(0.0, min(1.0, (budget.UsedGB+budget.EstimatedGB)/budget.AvailableGB))
		kvColor, kind, lbl := pick(!budget.Enough, t.Color.Danger.Solid, pick(ratio >= 0.85, t.Color.Warning.Solid, t.Color.Success.Solid)), pick(!budget.Enough, design.StateDanger, pick(ratio >= 0.85, design.StateWarning, design.StateSuccess)), pick(!budget.Enough, tr("services.params.memory.over_budget"), pick(ratio >= 0.85, tr("services.params.memory.tight"), trf("services.params.memory.headroom", "free", fmt.Sprintf("%.1f", max(0.0, budget.RemainingGB-budget.EstimatedGB)))))
		bf := c.Theme().Rem(.86)
		statusMinW := min(float32(160), max(tabularSampleWidth(trf("services.params.memory.headroom", "free", "999.9"), bf, 400), max(tabularSampleWidth(tr("services.params.memory.tight"), bf, 400), tabularSampleWidth(tr("services.params.memory.over_budget"), bf, 400)))+t.Space.Rel.Tight*2+2)
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Atomic, func() {
				svcShellLabel(tr("services.params.memory.title"), style.Grow(1))
				if opts.OnRefresh != nil {
					cardGhostIconButton(remixicon.RefreshCw, tr("services.params.memory.refresh")).Style(style.NoShrink(true)).OnClick(func() { opts.OnRefresh(); s.notify() })
				}
				badge(lbl, kind, badgeOptions{Size: design.SizeSM}).Style(style.MinWidth(statusMinW))
			})
			ui.Row().Style(style.Width(style.Fill), style.Height(6), style.Radius(t.Radius.Full), style.Overflow(style.Clip), style.Background(t.Color.BorderSubtle)).Children(func() {
				usedPct := min(100.0, (budget.UsedGB/budget.AvailableGB)*100)
				seg := func(pct float64, bg style.Color, full bool) {
					if pct > 0 {
						ui.Box().Style(style.Width(style.Percent(float32(pct))), style.Height(6), style.Background(bg), style.Radius(pick(full, t.Radius.Full, float32(0))))
					}
				}
				seg(usedPct, t.Color.FgTertiary.Alpha(0.45), false)
				if wGB > 0 || kvGB > 0 {
					wPct := min(100-usedPct, (wGB/budget.AvailableGB)*100)
					seg(wPct, t.Color.Accent, false)
					seg(min(100-usedPct-wPct, (kvGB/budget.AvailableGB)*100), kvColor, false)
				} else {
					seg(ratio*100, kvColor, true)
				}
			})
			sumTxt := pick(wGB > 0 || kvGB > 0, trf("services.params.memory.breakdown", "weights", fmt.Sprintf("%.1f", wGB), "kv", fmt.Sprintf("%.1f", kvGB), "est", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB)), trf("services.params.memory.summary", "used", fmt.Sprintf("%.1f", budget.UsedGB), "est", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB), "available", fmt.Sprintf("%.1f", budget.AvailableGB)))
			ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight()*2)).Children(func() { captionNum(sumTxt) })
		}).Key("service-memory-budget-card").Style(sizeHeightTransition())
		nk := pick(opts.HasLowMemoryTier, "services.params.memory.insufficient", pick(budget.UsedGB > 0 && opts.CanLowerContext, "services.params.memory.insufficient_ctx_stop", pick(budget.UsedGB > 0, "services.params.memory.insufficient_stop", pick(opts.CanLowerContext, "services.params.memory.insufficient_ctx", "services.params.memory.insufficient_free_ram"))))
		compactNoticeReveal("service-memory-over-budget", !budget.Enough, t.Space.Rel.Atomic, design.StateDanger, trf(nk, "remaining", fmt.Sprintf("%.1f", budget.RemainingGB), "est", fmt.Sprintf("%.1f", budget.EstimatedGB)))
	})
}
func serviceMetricTile(radius float32, label, value, sub string, tabular bool) {
	serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: radius, Label: label, Value: value, Sub: sub, Tabular: tabular})
}
func serviceMetricTileWithIcon(spec serviceMetricTileSpec) {
	t := design.TokensOf()
	cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Atomic))).Style(style.Radius(spec.Radius)).Children(func() {
		design.TooltipIfTruncated(svcShellLabel(spec.Label), spec.Label, spec.Label, t.Type.ShellLabel, false)
		hRow(t.Space.Rel.Atomic, func() {
			if spec.Icon != nil {
				ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(spec.Icon)
			}
			truncTextMiddle(spec.Value, t.Type.Section, 600, t.Color.FgPrimary, spec.Tabular).Style(style.Grow(1))
		}).Style(style.MinWidth(0))
		hRow(0, func() {
			if spec.Sub != "" {
				truncTextMiddle(spec.Sub, t.Type.Caption, 400, t.Color.FgSecondary, hasDigit(spec.Sub))
			}
		}).Style(style.MinHeight(t.Control.SM))
	})
}

// --- Recent Services UI ---

func recentPresetKey(p core.ServicePreset) core.ServicePresetKey {
	return core.ServicePresetKey{Model: strings.TrimSpace(p.Model), Engine: strings.TrimSpace(p.Engine), PresetName: strings.TrimSpace(p.PresetName)}
}
func recentPresetUniqueID(p core.ServicePreset) string {
	k := recentPresetKey(p)
	return k.Model + "\x00" + k.Engine + "\x00" + k.PresetName
}
func recentPresetDisplayTitle(model string) string {
	t := strings.TrimSpace(model)
	return pick(len(t) > 5 && strings.EqualFold(t[max(0, len(t)-5):], ".gguf"), cmp.Or(strings.TrimSpace(t[:max(0, len(t)-5)]), t), t)
}
func (s *viewState) presetRunningStatus(preset core.ServicePreset) (exact, sibling bool, runningSvc core.EngineState) {
	st, ok := s.findRunningServiceByModelEngine(preset.Model, preset.Engine)
	if !ok {
		return false, false, core.EngineState{}
	}
	name := strings.TrimSpace(st.PresetName)
	if p, found := findFirst(s.lookupServicePresets(preset.Model, preset.Engine), func(p core.ServicePreset) bool {
		return strings.TrimSpace(p.PresetName) != "" && presetMatchesServiceState(p, st, st.RequestedPort)
	}); name == "" && found {
		name = strings.TrimSpace(p.PresetName)
	}
	return name == strings.TrimSpace(preset.PresetName), name != strings.TrimSpace(preset.PresetName), st
}
func (s *viewState) hasVisibleRecentServices() bool {
	return slices.ContainsFunc(s.activeRecentServices(), func(p core.ServicePreset) bool { exact, _, _ := s.presetRunningStatus(p); return !exact })
}
func (s *viewState) isRecentPresetSelected(p core.ServicePreset) bool {
	return s.serviceParams.open && s.serviceParams.mode == serviceParamsModePreset && s.serviceParams.model == p.Model && s.serviceParams.engine == p.Engine && strings.TrimSpace(s.serviceParams.presetChoice) == strings.TrimSpace(p.PresetName)
}
func (s *viewState) recentPresetTuningChips(family string, preset core.ServicePreset) []string {
	p, fam := core.ParseDrawerRunParams(family, core.StandaloneStartRequest{ExtraArgs: preset.ExtraArgs}), strings.TrimSpace(family)
	kv := pick(fam == "vllm", p.KVCacheDtype, pick(p.KVCacheType != "f16", p.KVCacheType, ""))
	conc := cmp.Or(p.MaxNumSeqs, pick(p.OMLXMaxConc != "1", p.OMLXMaxConc, ""), pick(p.ParallelSlots != "1", p.ParallelSlots, ""))
	llamaGPU := fam != "vllm" && fam != "mlx-lm" && fam != "omlx" && preset.GPULayers != nil && *preset.GPULayers >= 0
	chips := appendNonEmpty(nil,
		pick(kv != "", trf("services.recent.chip.kv", "value", kv), ""),
		pick(p.TensorParallel != "" && p.TensorParallel != "1", trf("services.recent.chip.tp", "count", p.TensorParallel), ""),
		pick(p.MaxTokens != "", trf("services.recent.chip.max_tokens", "count", p.MaxTokens), ""),
		pick(p.OMLXMemGuard != "", trf("services.recent.chip.mem_guard", "value", p.OMLXMemGuard), ""),
		pick(conc != "", trf("services.recent.chip.parallel", "count", conc), ""),
		pick(p.OMLXHotCache != "", trf("services.recent.chip.hot_cache", "value", p.OMLXHotCache), ""),
		pick(p.OMLXNoCache == "on", tr("services.recent.chip.no_cache"), ""),
		pick(llamaGPU, pick(deref(preset.GPULayers) == 0, tr("services.recent.chip.cpu_only"), trf("services.recent.chip.gpu_layers", "count", fmt.Sprintf("%d", deref(preset.GPULayers)))), ""),
		pick(p.FlashAttn == "on", tr("common.flash_attn"), ""),
	)
	return chips[:min(2, len(chips))]
}
func (s *viewState) formatRecentStartedAgo(raw string, compact bool) (string, string) {
	ts, ok := parseUIMemoryTimestamp(raw)
	if !ok {
		return "", ""
	}
	full, now := formatTimestampShort(raw), s.currentTime()
	diff := max(0, now.Sub(ts))
	unit := func(n int, suf, k string) string {
		return pick(compact, fmt.Sprintf("%d%s", n, suf), trf(k, "count", n))
	}
	switch {
	case diff < time.Minute:
		return tr("nodes.time.just_now"), full
	case diff < time.Hour:
		return unit(max(1, int(diff.Minutes())), "m", "common.time.minutes_ago"), full
	case diff < 24*time.Hour:
		return unit(max(1, int(diff.Hours())), "h", "common.time.hours_ago"), full
	case diff < 48*time.Hour:
		return pick(compact, "1d", tr("services.recent.time.yesterday")), full
	case diff < 30*24*time.Hour:
		return unit(max(2, int(diff.Hours()/24)), "d", "nodes.time.days_ago"), full
	}
	loc := ts.In(now.Location())
	return loc.Format(pick(loc.Year() == now.Year(), "01/02", "2006/01/02")), full
}

func (s *viewState) renderRecentServicesBlock() {
	var entries []recentServiceEntry
	var unavailable []core.ServicePresetKey
	for _, preset := range s.activeRecentServices() {
		if exact, sibling, runSvc := s.presetRunningStatus(preset); !exact {
			m, found := s.findModelAsset(preset.Model)
			avail, ctxSize, fam := found && m.Available, defaultServiceContextSize(preset.ContextSize), s.serviceParamsEngineFamily(preset.Engine)
			var budget core.ServiceMemoryBudget
			if avail {
				budget, _, _ = s.estimateLocalMemoryBudgetWithFactor(preset.Model, preset.Engine, ctxSize, preset.GPULayers, core.ExtraArgsKVFactor(fam, preset.ExtraArgs))
			} else {
				unavailable = append(unavailable, recentPresetKey(preset))
			}
			entries = append(entries, recentServiceEntry{preset, avail, sibling, avail && budget.Known && !budget.Enough, runSvc, budget, fam, ctxSize})
		}
	}
	if len(entries) == 0 {
		return
	}
	t := design.TokensOf()
	fgShift := style.Of(style.TextColor(t.Color.FgSecondary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
	captionBtn := func(key, lbl string, bg style.Color, ic func() *ui.SVG, onClick func(), attrs ...style.Attr) {
		b := applyHoverPressBg(ui.ButtonBase().Group().Style(append([]style.Attr{style.Align(style.Center), style.Justify(style.Center)}, attrs...)...).Label(lbl).OnClick(func() { onClick(); s.notify() }), bg, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		if key != "" {
			b.Key(key)
		}
		b.Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				ui.Text(lbl).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), fgShift, style.SingleLine(true))
				if ic != nil {
					design.Icon(ic).Style(style.Width(13), style.Height(13), fgShift).Role(ui.RoleNone)
				}
			})
		})
	}
	vStack(t.Space.Rel.Group, func() {
		hRow(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() {
				heading(tr("services.section.recent"), 3)
				svcOptBadge(len(entries) > 1, fmt.Sprintf("%d", len(entries)), design.StateNeutral, badgeSoft)
			}).Style(style.Grow(1), style.MinWidth(0))
			if len(unavailable) > 0 {
				captionBtn("", trf("services.recent.action.prune_unavailable", "count", len(unavailable)), style.Transparent, nil, func() { s.deleteRecentPresets(unavailable, false, "services.recent.toast.pruned_unavailable") }, style.NoShrink(true), style.MinHeight(24), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact), style.Radius(t.Radius.XS))
			}
		}).Style(style.MinHeight(badgeRowMinHeight()))
		canLaunchBase, collapsible := s.activeCanLaunchService(), len(entries) > recentServicesCollapseThreshold
		expanded := !collapsible || s.recentServicesExpanded[s.activeNodeID()]
		visibleCount, outerR, pad := pick(collapsible && !expanded, recentServicesDefaultVisible, len(entries)), t.Radius.LG, t.Space.Inset.ControlY
		rowR := design.ConcentricRadius(outerR, pad)
		surface := design.ApplyMaterial(ui.Column().Key("recent-services-surface").Style(style.Width(style.Fill), style.Padding(pad)), design.MaterialCard).Style(style.Radius(outerR))
		compact := isCompactContainer(surface, 0) || isCompactContent(0)
		surface.Children(func() {
			staggerColumn("recent-services-list", 0, func(items *design.StaggerList) {
				for i, entry := range entries[:visibleCount] {
					items.Item("recent-row-"+recentPresetUniqueID(entry.preset), func() {
						if i > 0 {
							ui.Box().Style(style.Width(style.Fill), style.PaddingStart(t.Space.Scale.S12), style.PaddingEnd(t.Space.Inset.NestedX)).Children(func() {
								ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(pick(s.isRecentPresetSelected(entry.preset) || s.isRecentPresetSelected(entries[i-1].preset), style.Transparent, t.Color.BorderSubtle)))
							})
						}
						s.renderRecentServiceRow(entry, rowR, canLaunchBase, compact)
					})
				}
			})
			if collapsible {
				captionBtn("recent-services-toggle-expand", pick(expanded, tr("services.recent.action.collapse"), trf("services.recent.action.expand_more", "count", len(entries)-visibleCount)), t.Color.Sunken, pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown), func() { setMap(&s.recentServicesExpanded, s.activeNodeID(), !expanded) }, style.Width(style.Fill), style.MinHeight(30), style.Margin(t.Space.Rel.Atomic, 0, 0, 0), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX), style.Radius(max(t.Radius.SM, rowR-2)))
			}
		})
	}).Key("recent-services-block")
}

func (s *viewState) renderRecentServiceRow(entry recentServiceEntry, rowR float32, canLaunchBase, compact bool) {
	c, t, preset := ui.Current(), design.TokensOf(), entry.preset
	presetName, displayTitle := strings.TrimSpace(preset.PresetName), recentPresetDisplayTitle(preset.Model)
	bodyLabel, rowKey := preset.Model+pick(presetName != "", " · "+presetName, ""), "recent-svc-"+recentPresetUniqueID(preset)
	selected, preparing := s.isRecentPresetSelected(preset), s.standalone.isPreparing(preset.Model)
	agoLabel, fullTS := s.formatRecentStartedAgo(preset.LastStartedAt, compact)
	row := ui.Row().Key(rowKey).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(rowR), style.MinHeight(54), pick(selected, style.Background(t.Color.AccentSelection), style.Hover(style.Background(t.Color.SurfaceHover))))
	if selected {
		row.Draw(func(p *ui.Painter, r ui.Rect) {
			if barH := max(0, r.H-20); barH > 0 {
				p.Fill(ui.Rect{X: r.X + 2, Y: r.Y + 10, W: 3, H: barH}, t.Color.Accent, 1.5)
			}
		})
	}
	row.Children(func() {
		body := ui.Row().Key("body-"+rowKey).Style(style.Grow(1), style.MinWidth(0), style.Overflow(style.ClipX), style.Align(style.Center), style.Gap(t.Space.Rel.Group)).Role(ui.RoleButton).Focusable().Label(tr("common.params") + " · " + bodyLabel).OnClick(func() { s.openServiceParamsDrawerForPreset(preset); s.notify() })
		titleW := pick(entry.modelAvailable, 700, 400)
		titleNatW := c.ShapeText(displayTitle, style.Of(style.FontSize(t.Type.Body), style.FontWeight(style.Weight(titleW))), 0).Width
		var titleEl, presetEl, tailEl ui.Element
		var tailText, tailJoined string
		body.Children(func() {
			if entry.modelAvailable {
				modelIconBox(s.modelIconHint(preset.Model), 32, t.Radius.SM)
			} else {
				ui.Box().Style(svcHCBorder([]style.Attr{style.Width(32), style.Height(32), style.Radius(t.Radius.SM), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(t.Color.Sunken), style.Align(style.Center), style.Justify(style.Center)}, t.Color.BorderDefault)...).Children(func() { renderBrandModelIcon(s.modelIconHint(preset.Model), 20) })
			}
			vGrow(t.Space.Rel.Atomic, func() {
				hWrap(t.Space.Rel.Tight, func() {
					titleEl = truncTextMiddleNoFocus(displayTitle, t.Type.Body, titleW, pick(entry.modelAvailable, t.Color.FgPrimary, t.Color.FgTertiary), false).Style(style.MinWidth(min(float32(140), titleNatW+2)), style.MaxWidth(style.Percent(100)))
					if entry.modelAvailable {
						s.enginePill(preset.Engine)
					}
					if presetName != "" {
						presetEl = smBadge(presetName, design.StateNeutral, badgeOutline)
					}
					svcOptBadge(preset.LANAccess && entry.modelAvailable, tr("common.lan"), design.StateWarning, badgeSoft)
					svcOptBadge(!entry.modelAvailable, tr("services.recent.badge.model_missing"), design.StateNeutral, badgeOutline)
				}).Style(style.MinWidth(0))
				hWrap(t.Space.Rel.Atomic, func() {
					recentMetaChip(formatContextTokens(entry.ctxSize), false)
					if entry.modelAvailable {
						for _, chip := range s.recentPresetTuningChips(entry.family, preset) {
							recentMetaChip(chip, false)
						}
						recentMetaChip(pick(entry.memBlocked, trf("services.recent.chip.memory_shortfall", "est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", entry.budget.RemainingGB)), pick(entry.budget.Known && entry.budget.EstimatedGB > 0, trf("services.recent.chip.memory_est", "est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB)), "")), entry.memBlocked)
					}
					tc := pick(entry.modelAvailable && entry.siblingRunning, t.Color.Success.Fg, t.Color.FgSecondary)
					tp := appendNonEmpty(nil, pick(!entry.modelAvailable, strings.TrimSpace(preset.Engine), pick(entry.siblingRunning, tr("services.recent.sibling_running"), pick(!entry.memBlocked && preset.Port > 0, fmt.Sprintf(":%d", preset.Port), pick(!entry.memBlocked && !compact, tr("services.recent.port_auto"), "")))), pick(compact, agoLabel, ""))
					if tailJoined = strings.Join(tp, " · "); tailJoined != "" {
						tailText = "· " + tailJoined
						tailEl = truncTextNoFocus(tailText, t.Type.Caption, 400, tc, true).Style(style.MaxWidth(style.Percent(100)))
					}
				}).Key("recent-meta-"+recentPresetUniqueID(preset)).Style(style.MinWidth(0), sizeHeightTransition())
			})
		})
		tips := appendNonEmpty(nil,
			pick(isElementTextTruncated(titleEl, displayTitle, preset.Model, t.Type.Body, titleW), preset.Model, ""),
			pick(presetName != "" && presetEl.Valid() && presetEl.LayoutBounds().W > 0 && c.ShapeText(presetName, style.FontSize(currentTheme().Rem(.86)), 0).Width > presetEl.LayoutBounds().W, presetName, ""),
			pick(tailJoined != "" && tailEl.Valid() && isElementTextTruncated(tailEl, tailText, tailJoined, t.Type.Caption, 400), tailJoined, ""),
		)
		svcMaybeTip(body, strings.Join(tips, "\n"))
		if !compact && agoLabel != "" {
			agoW := float32(68)
			for _, smp := range []string{tr("services.recent.time.yesterday"), trf("common.time.minutes_ago", "count", 59), trf("common.time.hours_ago", "count", 23), trf("nodes.time.days_ago", "count", 29), "2026/12/31"} {
				agoW = max(agoW, tabularSampleWidth(smp, t.Type.Caption, 400))
			}
			ui.Box().Style(style.MinWidth(agoW), style.NoShrink(true), style.Align(style.End)).Children(func() { svcMaybeTip(mutedNum(agoLabel).Style(style.SingleLine(true)), fullTS) })
		}
		svcActionRow(false, t.Space.Rel.Atomic, func() {
			remLbl := tr(pick(presetName != "", "services.recent.action.delete_preset", "services.recent.action.remove"))
			if !entry.modelAvailable {
				d := t.State.Danger
				cardSquareIconButton(remixicon.Trash, remLbl, cardSquareButtonStyle{iconSize: 14, bg: t.Color.Surface, hoverBg: c.Theme().Surface.Mix(d, .14), pressedBg: c.Theme().Surface.Mix(d, .24), border: t.Color.BorderDefault, hoverBorder: d.Alpha(.48), pressedBorder: d.Alpha(.68), fg: t.Color.FgSecondary, hoverFg: d}).Label(remLbl + " · " + bodyLabel).OnClick(func() { s.requestDeleteRecentPreset(preset); s.notify() })
				return
			}
			cardDangerIconButton(remixicon.X, remLbl).Label(remLbl + " · " + bodyLabel).OnClick(func() { s.requestDeleteRecentPreset(preset); s.notify() })
			pLbl, pBtn := tr("common.params"), cardGhostIconButton(remixicon.SlidersHorizontal, tr("common.params"))
			if entry.memBlocked || selected {
				fg := pick(selected, t.Color.Accent, t.Color.FgPrimary)
				pBtn = cardSquareIconButton(remixicon.SlidersHorizontal, pLbl, cardSquareButtonStyle{iconSize: 14, bg: pick(selected, t.Color.AccentSubtleBg, t.Color.Surface), hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed, border: pick(selected, t.Color.Accent.Alpha(.38), t.Color.BorderStrong), hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong, fg: fg, hoverFg: fg})
			}
			pBtn.Label(pLbl + " · " + preset.Model).OnClick(func() { s.openServiceParamsDrawerForPreset(preset); s.notify() })
			lLbl := tr(pick(entry.siblingRunning, "services.recent.action.switch_restart", "common.start"))
			dis := pick(preparing, tr("services.recent.disabled.preparing"), pick(entry.memBlocked, trf("services.recent.disabled.memory_insufficient", "est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", entry.budget.RemainingGB)), pick(s.remoteView() && !s.activeNodeOnline(), tr("services.recent.disabled.node_offline"), pick(!canLaunchBase, tr("services.recent.disabled.unavailable"), ""))))
			iconButtonWithTooltip(dis, func() ui.Element {
				return cardPrimaryIconButton(pick(entry.siblingRunning, remixicon.RotateCw, remixicon.Play), pick(dis == "", lLbl, "")).Label(lLbl + " · " + preset.Model).Disabled(!(canLaunchBase && !preparing && entry.modelAvailable && !entry.memBlocked))
			}).OnClick(func() {
				s.startFromPresetWithRestart(preset, pick(entry.siblingRunning, entry.runningSvc.ServiceID, ""))
				s.notify()
			})
		})
	})
}
func recentMetaChip(label string, danger bool) {
	if label == "" {
		return
	}
	t := design.TokensOf()
	chip := ui.Row().Style(svcHCBorder([]style.Attr{style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Center), style.Align(style.Center), style.MinHeight(max(float32(18), currentTheme().Rem(1.4))), style.Padding(0, t.Space.Inset.MicroX), style.Radius(t.Radius.XS), style.Background(pick(danger, t.Color.Danger.SubtleBg, t.Color.Sunken))}, pick(danger, t.Color.Danger.Border, t.Color.BorderDefault))...)
	var txt ui.Element
	chip.Children(func() {
		txt = ui.Text(label).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.FontWeight(style.Weight(pick(danger, 700, 400))), style.TextColor(pick(danger, t.Color.Danger.Fg, t.Color.FgSecondary)), style.MinWidth(0), style.SingleLine(true))
	})
	tooltipOnParentIfTruncated(chip, txt, label, t.Type.ShellLabel, pick(danger, 700, 400))
}

// --- Service Discovery UI ---

func (s *viewState) refreshDiscovery() {
	if s.discovering {
		return
	}
	s.engineState, s.discovering = s.service.Engine(), true
	cliKey, ctx := s.discoveryCLI, s.nodeContext()
	go func() {
		if result, e := s.service.Discover(ctx); ctx.Err() == nil {
			s.updateViewIfActive(func() {
				if cliKey != s.discoveryCLI {
					s.discovering = false
					s.refreshDiscovery()
					return
				}
				s.discovery, s.discoveryError, s.discovering, s.discoveryLoaded = result, e, false, true
			})
		}
	}()
}
func (s *viewState) managedEndpoint(service inferyard.DiscoveredService, ep inferyard.DiscoveredEndpoint) bool {
	return !ep.AmbiguousListener && slices.ContainsFunc(s.activeManagedServices(), func(st core.EngineState) bool {
		u, ok := serviceLocalURL(st)
		return st.Pid > 0 && service.PID == st.Pid && ((st.Endpoint != "" && ep.URL == st.Endpoint) || (ok && ep.URL == u))
	})
}
func (s *viewState) externalDiscoveredEntries() (out []discEntry) {
	for _, svc := range s.discovery.Services {
		for _, ep := range svc.Endpoints {
			if ep.Models != nil && !s.managedEndpoint(svc, ep) {
				out = append(out, discEntry{svc, ep})
			}
		}
	}
	return
}
func (s *viewState) discoveryEmptyMessage() string {
	return tr(pick(!s.discoveryLoaded, "engine.discovery.not_loaded", pick(len(s.activeManagedServices()) > 0, "engine.discovery.none_other_found", "engine.discovery.none_found")))
}
func renderDiscoveredModelsFold(prefix string, pid int64, rawURL string, models []string, fontSize float32) {
	t, id := design.TokensOf(), fmt.Sprintf("%d-%s", pid, rawURL)
	design.FoldKeyed(prefix+"-fold-"+id, trf("engine.discovery.model_catalog_count", "count", fmt.Sprintf("%d", len(models))), func() {
		renderList := func() {
			vStack(t.Space.Rel.Atomic, func() {
				for _, m := range models {
					truncTextMiddle(m, fontSize, 400, t.Color.FgPrimary, false).Selectable()
				}
			}).Style(style.MinWidth(0))
		}
		pick(len(models) > 8, func() { verticalFadeScroll(prefix+"-"+id, 220, tr("nav.models"), renderList) }, renderList)()
	})
}
func (s *viewState) discoveryBody(bindable bool) {
	t, st, active := design.TokensOf(), s.engineState, len(s.activeManagedServices()) > 0
	if active || st.State == "orphaned" {
		heading(tr(pick(active, "engine.service.managed_heading", "engine.service.orphan_heading")), 3)
		pick(active, func() { ui.Text(trf("engine.service.state_line", "state", stateLabel(st.State))) }, func() { compactNotice(design.StateWarning, tr("engine.service.orphan_notice")) })()
		keyValueRow(tr("common.source"), engineOriginLabel(st.Origin), false)
		svcKV(st.Origin == core.EngineOriginStandalone && st.Model != "", tr("common.model"), displayName(st.Model), false)
		svcKV(st.Origin == core.EngineOriginStandalone, tr("common.context"), formatContextTokens(st.ContextSize), true)
		svcKV(st.Origin != core.EngineOriginStandalone && st.Candidate != "", tr("engine.service.candidate_label"), displayName(st.Candidate), false)
		svcKV(st.Pid > 0, "PID", fmt.Sprintf("%d", st.Pid), true)
		svcKV(st.Endpoint != "", tr("common.service_endpoint"), loopbackEndpoint(st.Endpoint), true)
		if active {
			svcActionRow(true, t.Space.Rel.Tight, func() {
				if _, ok := validLoopbackURL(st.Endpoint); ok {
					outlineIconButton(remixicon.Copy, tr("engine.action.copy_endpoint")).OnClick(func() { s.copyEngineEndpoint(st.Endpoint) })
				}
				if _, canOpen, _ := engineWebUIInfo(st); canOpen {
					outlineIconButton(remixicon.ExternalLink, tr("common.action.open_web_ui")).OnClick(func() { s.openEngineWebUI(st.Endpoint) })
				}
				if st.LogPath != "" {
					outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { s.openEngineCardLog(st.LogPath) })
				}
				dangerIconButton(remixicon.Square, tr("common.stop")).Disabled(st.State == "stopping" || s.roundWorkActive() || s.busy).OnClick(func() { s.stopStandaloneService(); s.notify() })
			})
		}
	} else {
		ui.Text(tr("engine.service.none_managed")).Style(style.TextColor(t.Color.FgSecondary))
	}
	collapseReveal("disc-body-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() { errorView(s.discoveryError) })
	entries := s.externalDiscoveredEntries()
	svcFillCol("disc-body-content", t.Space.Rel.Tight, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			slot := ui.Box().Key("disc-body-empty-slot").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(captionLineHeight()*2))
			if len(entries) == 0 && s.discoveryError == nil && !s.discovering {
				slot.Children(func() { ui.Text(s.discoveryEmptyMessage()).Style(style.TextColor(t.Color.FgSecondary)) })
			}
			refreshIconButton(tr("engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(func() { s.refreshDiscovery(); s.notify() })
		})
		collapseReveal("disc-body-entries", len(entries) > 0, t.Space.Rel.Tight, func() {
			design.FoldKeyed("disc-compatible-fold", tr("engine.discovery.compatible_fold"), func() {
				for _, entry := range entries {
					svc, ep := entry.s, entry.e
					ui.Column().Key(fmt.Sprintf("service-%d-%s", svc.PID, ep.URL)).Style(style.Gap(t.Space.Rel.Tight)).Children(func() {
						heading(displayName(svc.ProcessName), 3)
						ui.Textf("PID %d · %s", svc.PID, ep.URL).Style(style.FontFeatures("tnum"))
						ui.Text(pick(ep.Health == nil, tr("engine.discovery.health_missing"), trf("engine.discovery.health_value", "status", deref(ep.Health))))
						if ep.AmbiguousListener {
							warningBanner(tr("engine.discovery.ambiguous_listener"))
						}
						if ep.Reason != nil {
							ui.Text(human(*ep.Reason))
						}
						renderDiscoveredModelsFold("compat-models", svc.PID, ep.URL, ep.Models, t.Type.Body)
						if bindable {
							button(tr("engine.discovery.bind")).Disabled(s.busy || s.discovering || !s.bindingPhase()).OnClick(func() { s.bindDiscovered(svc.PID, ep.URL); s.notify() })
						}
					})
				}
			})
		})
	})
}
func (s *viewState) discoveredServicesSection() {
	t, entries := design.TokensOf(), s.externalDiscoveredEntries()
	collapseReveal("discovered-svc-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() { errorView(s.discoveryError) })
	collapseReveal("discovered-svc-list", len(entries) > 0, t.Space.Rel.Group, func() {
		design.ApplyMaterial(ui.Column().Key("discovered-svc-group").Style(style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Group)), design.MaterialCard).Children(func() {
			for idx, entry := range entries {
				if idx > 0 {
					cardDivider()
				}
				svc, ep, name, id := entry.s, entry.e, displayName(entry.s.ProcessName), fmt.Sprintf("%d-%s", entry.s.PID, entry.e.URL)
				validURL, hasValidURL := validLoopbackURL(ep.URL)
				bg := pick(s.serviceUsage.open && hasValidURL && normalizeOpenAIBaseURL(validURL) == s.serviceUsage.baseURL, t.Color.Sunken, style.Transparent)
				vStack(t.Space.Rel.Tight, func() {
					hWrap(t.Space.Rel.Tight, func() {
						engineIconBox(name, 32, t.Radius.Inset)
						ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
							hWrapCenter(t.Space.Rel.Tight, func() {
								truncTextMiddle(name, t.Type.Section, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
								extLbl := tr("services.discovered.external_badge") + " · " + trf("common.models_count", "count", len(ep.Models))
								design.TooltipIfTruncated(tertiaryCaption(extLbl).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true)), extLbl, extLbl, t.Type.Caption, false)
							}).Style(style.MinWidth(0))
							captionNum(fmt.Sprintf("PID %d · %s", svc.PID, ep.URL)).Style(style.MinWidth(0))
						})
						svcActionRow(true, t.Space.Rel.Tight, func() {
							firstModel := firstTrimmed(ep.Models)
							if hasValidURL && firstModel != "" {
								tid := chatDiscoveredTargetID(ep.URL)
								tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, tr("chat.nav.label")).Label(tr("services.card.action.chat") + " · " + name).Disabled(s.busy || s.chatTargetSwitchBlocked(tid)).OnClick(func() { s.openChatForTargetID(tid); s.notify() })
							}
							if hasValidURL {
								outlineIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() { s.copyEngineEndpoint(validURL) })
								tactileLabeledButton(labeledActionSecondary, remixicon.Code, tr("common.usage_examples")).OnClick(func() { s.openExternalServiceUsageDrawer(validURL, cmp.Or(firstModel, name), name); s.notify() })
							}
							tactileLabeledButton(labeledActionSecondary, remixicon.Gauge, tr("services.discovered.benchmark")).Disabled(s.probingReuse || s.busy).OnClick(func() { s.startBenchmarkForDiscoveredService(svc, ep); s.notify() })
						})
					})
					collapseReveal("disc-ambig-"+id, ep.AmbiguousListener, t.Space.Rel.Atomic, func() { warningBanner(tr("engine.discovery.ambiguous_listener")) })
					if len(ep.Models) > 0 {
						ui.Box().Key("disc-models-wrap-"+id).Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
							renderDiscoveredModelsFold("disc-models", svc.PID, ep.URL, ep.Models, t.Type.Caption)
						})
					}
				}).Key("disc-svc-"+id).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Inset), style.Background(bg))
			}
		})
	})
	collapseReveal("discovered-svc-empty", len(entries) == 0 && s.discoveryError == nil, t.Space.Rel.Atomic, func() {
		ui.Box().Key("discovered-svc-empty-slot").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight()*2), sizeHeightTransition()).Children(func() {
			if !s.discovering {
				secondaryCaption(s.discoveryEmptyMessage())
			}
		})
	})
}
