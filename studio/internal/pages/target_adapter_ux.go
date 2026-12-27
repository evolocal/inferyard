package pages

import (
	"cmp"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func remoteNodeHardwareLine(node core.NodeSnapshot) string {
	if snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); err == nil && snap != nil {
		hw, missing := snap.object("hardware"), tr("common.unknown")
		cpu, mem := deviceMeasurementFor(hw, "cpu_model", false), deviceBytesFor(hw["memory_total_bytes"])
		if line := joinNonEmptyParts(pick(cpu != missing, cpu, ""), pick(mem != missing, mem, "")); line != "" {
			return line
		}
	}
	return cmp.Or(strings.TrimSpace(node.Record.HardwareSummary), strings.TrimSpace(node.Record.Platform))
}

func (v *viewState) renderRemoteBenchmarkPreflightStrip(node core.NodeSnapshot, reg core.Registry) {
	type remotePreflightExpandKey struct{ nodeID string }
	t := design.TokensOf()
	id := node.Record.NodeID
	expanded := pageStateOr(remotePreflightExpandKey{nodeID: id}, func() bool { return false })
	hwLine := remoteNodeHardwareLine(node)
	availModels := 0
	for _, m := range reg.Models {
		if m.Available {
			availModels++
		}
	}
	availEngines := len(reg.Engines)
	onlineOK := node.Online
	hwOK := hwLine != "" || len(node.DeviceSnapshot.Snapshot) > 0
	assetsOK := availEngines > 0 && availModels > 0
	ready := onlineOK && hwOK && assetsOK && !remoteNodeHasActiveJob(node)
	scale := design.StateScale(pick(ready, design.StateSuccess, design.StateWarning))
	hc := currentPreferences().HighContrast

	var summary string
	if ready {
		if hwLine != "" {
			summary = trf("dashboard.preflight.ready_summary_hw", "hardware", hwLine)
		} else {
			summary = tr("dashboard.preflight.ready_summary")
		}
	} else {
		summary = tr("dashboard.preflight.needs_attention")
	}

	keyCol("remote-preflight-strip-"+id, t.Space.Rel.Atomic, func() {
		toggleLabel := tr(pick(*expanded, "dashboard.preflight.collapse", "dashboard.preflight.expand"))
		strip := ui.ButtonBase().Key("remote-preflight-summary-"+id).Role(ui.RoleButton).Expanded(*expanded).Label(summary).Style(
			fillMin0, s.Align(s.Center), s.Gap(t.Space.Rel.Tight),
			s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
			s.Radius(t.Radius.Control),
			s.Background(pick(hc, t.Color.Surface, scale.SubtleBg)),
			border1(scale.Border),
			s.Hover(s.Background(pick(hc, t.Color.SurfaceHover, scale.SubtleBg.Mix(t.Color.SurfaceHover, .25)))),
			s.Cursor(s.CursorPointer),
		).OnClick(v.withNotify(func() { *expanded = !*expanded }))
		strip.Children(func() {
			svgGlyph(pick(ready, remixicon.CircleCheck, remixicon.TriangleAlert), 14, scale.Fg)
			capTxt(summary, scale.Fg, s.FontWeight(600), growMin0, s.SingleLine(true)).TruncateMiddle()
			hShrink(t.Space.Rel.Atomic, func() {
				capTxt(toggleLabel, scale.Fg, s.SingleLine(true))
				svgGlyph(pick(*expanded, remixicon.ChevronUp, remixicon.ChevronDown), 13, scale.Fg)
			})
		})

		collapseReveal("remote-preflight-details-"+id, *expanded || !ready, t.Space.Rel.Atomic, func() {
			checkItem := func(ok bool, text string) {
				itemScale := design.StateScale(pick(ok, design.StateSuccess, design.StateWarning))
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(pick(ok, remixicon.CircleCheck, remixicon.TriangleAlert), 13, itemScale.Fg)
					capTxt(text, pick(ok, t.Color.FgPrimary, itemScale.Fg), s.Pretty(true), s.MinWidth(0))
				}).Style(fillMin0)
			}
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				checkItem(onlineOK, tr(pick(onlineOK, "dashboard.preflight.item.env_ok", "dashboard.preflight.item.env_pending")))
				hwText := tr("dashboard.preflight.item.hw_pending")
				if hwOK {
					hwText = pick(hwLine != "", trf("dashboard.preflight.item.hw_ok", "hardware", hwLine), tr("dashboard.preflight.item.hw_ok_simple"))
				}
				checkItem(hwOK, hwText)
				checkItem(assetsOK, trf("dashboard.preflight.item.assets_ok", "engines", availEngines, "models", availModels))
			})
		})
	})
}

func (v *viewState) renderRemoteBenchmarkCostSummaryBar(checked []string, createDisabled, busy bool, onStart func()) {
	t := design.TokensOf()
	costText := benchmarkSelectionCostSummaryFor(checked, v.benchmarkETAProfile())
	var assess core.DualLayerMemoryAssessment
	if selM, ok := v.findModelAsset(v.model); ok && v.engine != "" {
		fam := v.serviceParamsEngineFamily(v.engine)
		ctxSz := v.benchmarkDefaultContextForBundles(checked, selM, true, defaultBenchmarkContextSize)
		dev := v.activeDevice()
		assess = core.AssessDualLayerMemory(dev.Snapshot, dev.CapturedAt, v.activeStandaloneServices(), selM, fam, ctxSz, nil, nil, "")
	}
	design.ApplyMaterial(ui.Column().Key("remote-cost-summary-bar").Style(
		fillMin0, s.Gap(t.Space.Rel.Tight),
		s.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
		styleIf(len(checked) > 0, border1(t.Color.Accent.Alpha(0.32))),
	), design.MaterialCard).Children(func() {
		hWrapCenter(t.Space.Rel.Group, func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(remixicon.Clock, 14, pick(len(checked) > 0, t.Color.AccentFg, t.Color.FgTertiary))
					bodyTxt(costText, pick(len(checked) > 0, t.Color.FgPrimary, t.Color.FgSecondary), s.FontWeight(600), s.FontFeatures("tnum"), s.Pretty(true), s.MinWidth(0))
				}).Style(fillMin0)
				emitIf(len(checked) > 0, func() {
					capTxt(tr("dashboard.cost.eta_hint"), t.Color.FgTertiary, s.MinWidth(0), s.Pretty(true))
				})
				emitIf(assess.Live.Known || assess.Hardware.Known, func() {
					renderDualLayerMemoryBadges(assess)
				})
			})
			primaryActionButton(tr("dashboard.candidate.start"), busy).Style(s.AlignSelf(s.Center)).Disabled(createDisabled).OnClick(onStart)
		}).Style(fillMin0)
	})
}

func ndTipCardBtn(danger bool, icon func() *ui.SVG, tip, lbl string, dis bool, fn func()) {
	mk := pick(danger, cardDangerIconButton, cardGhostIconButton)
	iconButtonWithTooltip(tip, func() ui.Element { return mk(icon, "").Label(lbl).Disabled(dis) }).OnClick(fn)
}

func (v *viewState) renderServiceCardActionsAndTunnel(st core.EngineState, modelName, engineTitle string, innerR float32, multi bool) {
	t, rt, act := design.TokensOf(), v.activeRuntimeSlice(), ndActCtx(pick(multi, " · "+modelName, ""))
	gw, tgtKey := v.gatewayStatusSnapshot(), v.serviceGatewayTargetKey(rt, st)
	uiURL, webReason, locURL, canWeb, hasLoc := "", pick(rt.IsRemote, tr("nodes.remote.usage_requires_tunnel"), ""), "", false, false
	if !rt.IsRemote {
		uiURL, canWeb, webReason = serviceWebUIInfo(st)
		locURL, hasLoc = serviceLocalURL(st)
	} else if tn := v.tunnelForService(rt.NodeID, st.ServiceID); tn != nil {
		locURL, hasLoc, webReason = tn.LocalURL, true, ""
		callIf(st.State == "running", func() { uiURL, canWeb, webReason = webUIInfoForURL(st, dlTrimSfx(tn.LocalURL, "/v1"), true) })
	}
	svcKey, served := serviceKey(st), cmp.Or(trim(st.ServedModel), modelName)
	canChat, canLogs := st.State == "running" && (!rt.IsRemote || rt.Online) && !v.busy && !v.chatTargetSwitchBlocked(v.chatServiceTargetID(st)), (!rt.IsRemote && st.LogPath != "") || (rt.IsRemote && rt.Online && st.ServiceID != "")
	overflow := []moreMenuItem{
		{Label: tr("workspace.benchmark"), Icon: remixicon.Gauge, Disabled: (rt.IsRemote && !rt.Online) || v.probingReuse || v.busy, OnClick: func() { v.startBenchmarkForManagedService(st) }},
		{Label: tr("common.action.open_web_ui"), Icon: remixicon.ExternalLink, Disabled: !canWeb, OnClick: func() { callIf(canWeb, func() { v.openEngineWebUI(uiURL) }) }},
	}
	pushIf(&overflow, tgtKey != "" && len(gw.Routes) > 1 && gatewayHasRoute(gw, tgtKey) && !isCurrentGatewayTarget(gw, tgtKey), moreMenuItem{Label: tr("services.gateway.action.set_current"), Icon: remixicon.Star, OnClick: func() { v.setCurrentGatewayTarget(tgtKey) }})
	overflow = append(overflow, moreMenuItem{Label: tr("services.card.action.log"), Icon: remixicon.FileText, Disabled: !canLogs, OnClick: func() { callIf(canLogs, func() { v.openServiceLog(st) }) }})
	best, _ := v.bestSpeedForService(st)
	pushIf(&overflow, best != nil && best.ReportRef != "", moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileSearch, DividerBefore: true, OnClick: func() { v.openReport(best.ReportRef) }})
	hWrap(t.Space.Rel.Tight, func() {
		v.renderServiceEndpointCopyChip(st, innerR)
		ui.Box().Style(dlGrow)
		tooltipRow(t.Space.Rel.Atomic, func() {
			tactileLabeledButton(labeledActionSecondary, remixicon.MessageSquare, tr("chat.nav.label")).Label(act.aria(tr("services.card.action.chat"))).Disabled(!canChat).OnClick(v.act(func() { v.openChatForService(st) }))
			usageBtn := tactileLabeledButton(labeledActionSecondary, remixicon.Code, tr("common.usage_examples")).Label(act.aria(tr("common.usage_examples"))).Disabled(!hasLoc).OnClick(v.act(func() { callIf(hasLoc, func() { v.openServiceUsageDrawer(locURL, served, engineTitle) }) }))
			callIf(!hasLoc && webReason != "", func() { design.Tooltip(usageBtn, webReason) })
			pT, pA, pD, pC := tr("common.params"), act.aria(tr("services.card.action.params")), rt.IsRemote && !rt.Online, v.act(func() { v.openServiceParamsDrawerForService(st) })
			dlKeyed(rt.IsRemote || st.Origin == core.EngineOriginStandalone || v.serveSupported, "svc-act-params-"+svcKey, collapseTransition(), func() { cardGhostIconButton(remixicon.SlidersHorizontal, pT).Label(pA).Disabled(pD).OnClick(pC) })
			q, stopLbl := v.activeQueueActivity(), tr("common.stop")
			stopDis, stopOpt := !v.serviceStopEnabled(st, q.active()), destructiveOption{kind: pick(st.ServiceID != "", destructiveStopService, destructiveStopEngine), id: cmp.Or(st.ServiceID, "header")}
			stopTip, onStop := cmp.Or(pick(stopDis && q.active(), tr("engine.tooltip.stop_busy_run"), ""), stopLbl), v.act(func() { v.pendingDestructive = v.destructiveRequestFor(stopOpt) })
			keyedWrap("svc-act-stop-"+svcKey, siblingPositionTransition(), func() { ndTipCardBtn(true, remixicon.Square, stopTip, act.aria(stopLbl), stopDis, onStop) })
			moreMenuButton(moreMenuOptions{ID: "svc-" + svcKey, Tooltip: act.aria(tr("common.more")), Items: overflow})
		})
	}).Style(dlMin0)
	collapseReveal("remote-tunnel-bar-"+st.ServiceID, rt.IsRemote && st.Port > 0, t.Space.Rel.Atomic, func() { v.remoteTunnelBar(rt.NodeID, st.ServiceID, st.Port) })
}
