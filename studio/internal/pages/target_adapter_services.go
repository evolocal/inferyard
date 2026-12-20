package pages

import (
	"cmp"
	"context"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) localExitedNotices() []core.ServiceExitNotice {
	if len(s.exitedNotices) > 0 {
		return s.exitedNotices
	}
	if s.exitedNotice != nil {
		return []core.ServiceExitNotice{*s.exitedNotice}
	}
	return nil
}

func (s *viewState) activeRuntimeSlice() core.NodeRuntimeSlice {
	targetID := s.requestedNodeID()
	if s.nodeReadAPI() != nil {
		if snap, ok := s.runtimeRead.guard.CurrentFor(targetID); ok {
			return snap
		}
		return core.NodeRuntimeSlice{NodeID: targetID, DisplayName: targetID, IsRemote: targetID != core.LocalNodeID, Online: targetID == core.LocalNodeID}
	}
	active := s.activeNode()
	if active.Record.NodeID != core.LocalNodeID {
		return core.ProjectRemoteRuntimeSlice(active)
	}
	return core.ProjectLocalRuntimeSlice(active.Record.DisplayName, s.managedServices, s.engineState, s.localExitedNotices(), s.tasks)
}

func (s *viewState) runtimeNodeSnapshot(rt core.NodeRuntimeSlice) core.NodeSnapshot {
	if node, ok := s.findNode(rt.NodeID); ok {
		node.Online = rt.Online
		if rt.DisplayName != "" && node.Record.DisplayName == "" {
			node.Record.DisplayName = rt.DisplayName
		}
		return node
	}
	return core.NodeSnapshot{
		Record: core.NodeRecord{NodeID: rt.NodeID, DisplayName: cmp.Or(rt.DisplayName, rt.NodeID)},
		Online: rt.Online,
	}
}

func (s *viewState) activeQueueActivity() queueActivity {
	q, _ := s.runtimeQueueState(s.activeRuntimeSlice())
	return q
}

func (s *viewState) activeCanLaunchService() bool {
	if s.busy {
		return false
	}
	return pick(s.remoteView(), s.activeNodeOnline(), s.serveSupported)
}

func (s *viewState) activeLauncherStatus() (canOpen bool, blockedTipKey string) {
	if s.remoteView() {
		return s.activeNodeOnline(), ""
	}
	canOpen = s.serveSupported
	if !canOpen && !s.serveProbing {
		blockedTipKey = "models.serve.blocked.cli_outdated"
	}
	return canOpen, blockedTipKey
}

func (s *viewState) activeRecentServices() []core.ServicePreset {
	if !s.remoteView() {
		return s.recentServices
	}
	nodeID := s.activeNodeID()
	if cached, ok := s.nodes.recentServices[nodeID]; ok {
		return cached
	}
	if s.service != nil {
		loaded := s.service.RecentNodeServices(nodeID)
		setMap(&s.nodes.recentServices, nodeID, loaded)
		return loaded
	}
	return nil
}

func (s *viewState) refreshActiveRecentServicesCache() {
	if s.service == nil {
		return
	}
	if !s.remoteView() {
		s.recentServices = s.service.RecentServices()
		return
	}
	nodeID := s.activeNodeID()
	setMap(&s.nodes.recentServices, nodeID, s.service.RecentNodeServices(nodeID))
}

func removeMatchingServicePresets(existing []core.ServicePreset, keys []core.ServicePresetKey) ([]core.ServicePreset, int) {
	if len(existing) == 0 || len(keys) == 0 {
		return existing, 0
	}
	targets := make(map[core.ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		targets[core.ServicePresetKey{
			Model: strings.TrimSpace(k.Model), Engine: strings.TrimSpace(k.Engine), PresetName: strings.TrimSpace(k.PresetName),
		}] = true
	}
	kept := make([]core.ServicePreset, 0, len(existing))
	removed := 0
	for _, item := range existing {
		if targets[recentPresetKey(item)] {
			removed++
			continue
		}
		kept = append(kept, item)
	}
	return kept, removed
}

func (s *viewState) removeRecentPresetsForNodeLocal(nodeID string, keys []core.ServicePresetKey) int {
	if nodeID == "" || nodeID == core.LocalNodeID {
		kept, removed := removeMatchingServicePresets(s.recentServices, keys)
		s.recentServices = kept
		return removed
	}
	if s.nodes.recentServices == nil {
		return 0
	}
	kept, removed := removeMatchingServicePresets(s.nodes.recentServices[nodeID], keys)
	s.nodes.recentServices[nodeID] = kept
	return removed
}

func (s *viewState) removeActiveRecentPresetsLocal(keys []core.ServicePresetKey) int {
	return s.removeRecentPresetsForNodeLocal(s.activeNodeID(), keys)
}

func upsertServicePresetSlice(existing []core.ServicePreset, preset core.ServicePreset) []core.ServicePreset {
	preset.PresetName = strings.TrimSpace(preset.PresetName)
	out := make([]core.ServicePreset, 0, len(existing)+1)
	out = append(out, preset)
	for _, item := range existing {
		if item.Model == preset.Model && item.Engine == preset.Engine && strings.TrimSpace(item.PresetName) == preset.PresetName {
			continue
		}
		out = append(out, item)
	}
	return out
}

func (s *viewState) upsertActiveRecentServiceLocal(preset core.ServicePreset) {
	if !s.remoteView() {
		s.upsertRecentServiceLocal(preset)
		return
	}
	nodeID := s.activeNodeID()
	preset.NodeID = nodeID
	setMap(&s.nodes.recentServices, nodeID, upsertServicePresetSlice(s.nodes.recentServices[nodeID], preset))
}

func (s *viewState) openServiceParamsDrawerForModel(model core.ModelAsset) {
	if !s.remoteView() {
		s.verifyTaskEngines()
	}
	s.refreshDrawerMemorySnapshot()
	modelName := cmp.Or(model.Name, remotePathBase(model.Path))
	engineName := s.defaultServiceEngineForModel(modelName)
	s.serviceParams = serviceParamsDrawerState{
		open: true, mode: serviceParamsModeNew, engine: engineName, model: modelName,
	}
	s.applyPresetForSelection(modelName, engineName)
}

func (s *viewState) launchRemoteStandaloneRequestOnPage(originPage, nodeID string, req core.StandaloneStartRequest) {
	if nodeID == "" {
		return
	}
	activeNode := s.activeNodeID()
	s.standalone.drawerOpen, s.serviceParams.open = false, false
	s.standalone.setPreparingForNode(nodeID, req.Model, true, activeNode)
	if activeNode == nodeID {
		s.standalone.lastModel = req.Model
		setMap(&s.standalone.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
		s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, nil)
	}
	startFn := s.nodes.startTargetServiceFn
	if startFn == nil && s.service != nil {
		startFn = s.service.StartTargetService
	}
	if startFn == nil {
		s.standalone.setPreparingForNode(nodeID, req.Model, false, s.activeNodeID())
		return
	}
	go func() {
		state, apiErr := startFn(s.nodeContext(), nodeID, req)
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.standalone.setPreparingForNode(nodeID, req.Model, false, s.activeNodeID())
			s.applyNodeStateSnapshot(nodeSnap)
			if s.activeNodeID() != nodeID {
				return
			}
			if apiErr != nil {
				s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, apiErr)
				s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: nodeID, model: req.Model, engine: req.Engine}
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

func (s *viewState) stopRemoteManagedServiceByID(serviceID string) {
	nodeID := s.activeNodeID()
	if nodeID == "" || strings.TrimSpace(serviceID) == "" {
		return
	}
	stopFn := s.nodes.stopTargetServiceFn
	if stopFn == nil && s.service != nil {
		stopFn = s.service.StopTargetService
	}
	if stopFn == nil {
		return
	}
	s.performRemoteAction("stop-remote-service", func() (string, *core.ApiError) {
		if _, err := stopFn(s.nodeContext(), nodeID, serviceID); err != nil {
			return "", err
		}
		s.syncNodeStateFromBG(false)
		return l10n.TR("models.serve.toast.stopping"), nil
	})
}

func (s *viewState) stopRemoteServiceOnPageThen(originPage, nodeID, serviceID string, after func()) {
	stopFn := s.nodes.stopTargetServiceFn
	if stopFn == nil && s.service != nil {
		stopFn = s.service.StopTargetService
	}
	if stopFn == nil {
		if after != nil {
			after()
		}
		return
	}
	go func() {
		stopCtx, cancel := context.WithTimeout(s.nodeContext(), 15*time.Second)
		defer cancel()
		_, apiErr := stopFn(stopCtx, nodeID, serviceID)
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			if apiErr != nil {
				if nodeID != "" {
					s.standalone.clearPreparingForNode(nodeID, s.activeNodeID())
				}
				if s.activeNodeID() == nodeID {
					s.failure, s.failurePage = apiErr, originPage
				}
				return
			}
			// Keep node-pinned restart continuations running across view switches;
			// launchRemoteStandaloneRequestOnPage isolates state/errors/toasts by nodeID.
			if after != nil {
				after()
			}
		})
	}()
}

func (s *viewState) dismissRemoteExitNotice(nodeID, noticeID string) {
	if s.service == nil {
		for i := range s.nodes.snapshots {
			if s.nodes.snapshots[i].Record.NodeID != nodeID {
				continue
			}
			if noticeID == "" {
				s.nodes.snapshots[i].ExitNotices = nil
				break
			}
			kept := s.nodes.snapshots[i].ExitNotices[:0]
			for _, n := range s.nodes.snapshots[i].ExitNotices {
				if n.ID != noticeID {
					kept = append(kept, n)
				}
			}
			s.nodes.snapshots[i].ExitNotices = kept
			break
		}
		return
	}
	go func() {
		_ = s.service.DismissTargetExitedServiceNotice(nodeID, noticeID)
		s.syncNodeStateFromBG(false)
	}()
}

type serviceCardEndpointInfo struct {
	uiURL             string
	canOpenWebUI      bool
	webDisabledReason string
	localURL          string
	hasLocal          bool
	hasTunnel         bool
}

type serviceCardActionContext struct {
	rt               core.NodeRuntimeSlice
	state            core.EngineState
	modelName        string
	engineTitle      string
	multi            bool
	endpoints        serviceCardEndpointInfo
	gatewayTargetKey string
	canSetCurrent    bool
}

func (a serviceCardActionContext) aria(base string) string {
	return pick(a.multi, base+" · "+a.modelName, base)
}

func remoteServiceWebUIStatus(state core.EngineState) (bool, string) {
	if state.State != "running" {
		return false, ""
	}
	if state.WebUIDisabled {
		return false, tr("engine.webui.disabled")
	}
	if state.Family == "mlx-lm" {
		return false, tr("engine.webui.api_only")
	}
	return true, ""
}

func (s *viewState) resolveServiceCardEndpoints(rt core.NodeRuntimeSlice, state core.EngineState) serviceCardEndpointInfo {
	uiURL, canOpen, webDisabledReason := serviceWebUIInfo(state)
	localURL, hasLocal := serviceLocalURL(state)
	if !rt.IsRemote {
		return serviceCardEndpointInfo{
			uiURL: uiURL, canOpenWebUI: canOpen, webDisabledReason: webDisabledReason,
			localURL: localURL, hasLocal: hasLocal,
		}
	}
	tunnel := s.tunnelForService(rt.NodeID, state.ServiceID)
	if tunnel == nil {
		return serviceCardEndpointInfo{webDisabledReason: tr("nodes.remote.usage_requires_tunnel")}
	}
	canOpenWebUI, disabledReason := remoteServiceWebUIStatus(state)
	remoteWebUI := strings.TrimSuffix(tunnel.LocalURL, "/v1")
	if state.Family == "omlx" {
		remoteWebUI = strings.TrimRight(remoteWebUI, "/") + "/admin"
	}
	return serviceCardEndpointInfo{
		uiURL: remoteWebUI, canOpenWebUI: canOpenWebUI,
		webDisabledReason: disabledReason, localURL: tunnel.LocalURL, hasLocal: true, hasTunnel: true,
	}
}

func (s *viewState) canEditServiceParams(rt core.NodeRuntimeSlice, state core.EngineState) bool {
	return rt.IsRemote || state.Origin == core.EngineOriginStandalone || s.serveSupported
}

func canShowServiceLogs(rt core.NodeRuntimeSlice, state core.EngineState) bool {
	return (!rt.IsRemote && state.LogPath != "") || (rt.IsRemote && rt.Online && state.ServiceID != "")
}

func (s *viewState) serviceCardOverflowItems(act serviceCardActionContext) []moreMenuItem {
	canShowLogs := canShowServiceLogs(act.rt, act.state)
	items := []moreMenuItem{
		{
			Label: tr("workspace.benchmark"), Icon: remixicon.Gauge,
			Disabled: (act.rt.IsRemote && !act.rt.Online) || s.probingReuse || s.busy,
			OnClick:  func() { s.startBenchmarkForManagedService(act.state) },
		},
		{
			Label: tr("common.usage_examples"), Icon: remixicon.Code,
			Disabled: !act.endpoints.hasLocal,
			OnClick: func() {
				if act.endpoints.hasLocal {
					s.openServiceUsageDrawer(act.endpoints.localURL, cmp.Or(strings.TrimSpace(act.state.ServedModel), act.modelName), act.engineTitle)
				}
			},
		},
	}
	if act.canSetCurrent {
		items = append(items, moreMenuItem{
			Label: tr("services.magpie.action.set_current"), Icon: remixicon.Star,
			OnClick: func() { s.setCurrentGatewayTarget(act.gatewayTargetKey) },
		})
	}
	items = append(items, moreMenuItem{
		Label: tr("services.card.action.log"), Icon: remixicon.FileText,
		Disabled: !canShowLogs,
		OnClick: func() {
			if canShowLogs {
				s.openServiceLog(act.state)
			}
		},
	})
	if bestSpeed, _ := s.bestSpeedForService(act.state); bestSpeed != nil && bestSpeed.ReportRef != "" {
		ref := bestSpeed.ReportRef
		items = append(items, moreMenuItem{
			Label: tr("common.action.view_report"), Icon: remixicon.FileSearch, DividerBefore: true,
			OnClick: func() { s.openReport(ref) },
		})
	}
	return items
}

func (s *viewState) renderServiceCardRankedActions(act serviceCardActionContext) {
	svcKey := serviceKey(act.state)
	canChat := act.state.State == "running" && (!act.rt.IsRemote || act.rt.Online) && !s.busy && !s.chatTargetSwitchBlocked(s.chatServiceTargetID(act.state))
	tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, tr("chat.nav.label")).
		Label(act.aria(tr("services.card.action.chat"))).Disabled(!canChat).
		OnClick(func() { s.openChatForService(act.state); s.notify() })

	webTip := cmp.Or(act.endpoints.webDisabledReason, tr("common.action.open_web_ui"))
	iconButtonWithTooltip(webTip, func() ui.Element {
		return cardGhostIconButton(remixicon.ExternalLink, "").
			Label(act.aria(tr("common.action.open_web_ui"))).Disabled(!act.endpoints.canOpenWebUI)
	}).OnClick(func() {
		if act.endpoints.canOpenWebUI {
			s.openEngineWebUI(act.endpoints.uiURL)
			s.notify()
		}
	})

	if s.canEditServiceParams(act.rt, act.state) {
		ui.Box().Key("svc-act-params-"+svcKey).Style(style.NoShrink(true), collapseTransition()).Children(func() {
			cardGhostIconButton(remixicon.SlidersHorizontal, tr("common.params")).
				Label(act.aria(tr("services.card.action.params"))).Disabled(act.rt.IsRemote && !act.rt.Online).
				OnClick(func() { s.openServiceParamsDrawerForService(act.state); s.notify() })
		})
	}

	q := s.activeQueueActivity()
	stopDisabled := !s.serviceStopEnabled(act.state, q.active())
	stopLabel := tr("common.stop")
	stopTip := cmp.Or(pick(stopDisabled && q.active(), tr("engine.tooltip.stop_busy_run"), ""), stopLabel)
	ui.Box().Key("svc-act-stop-"+svcKey).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
		iconButtonWithTooltip(stopTip, func() ui.Element {
			return cardDangerIconButton(remixicon.Square, "").Label(act.aria(stopLabel)).Disabled(stopDisabled)
		}).OnClick(func() {
			if act.state.ServiceID != "" {
				s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopService, id: act.state.ServiceID})
			} else {
				s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopEngine, id: "header"})
			}
			s.notify()
		})
	})

	moreMenuButton(moreMenuOptions{ID: "svc-" + svcKey, Tooltip: act.aria(tr("common.more")), Items: s.serviceCardOverflowItems(act)})
}

func (s *viewState) renderServiceCardActionsAndTunnel(state core.EngineState, modelName, engineTitle string, innerR float32, multi bool) {
	t := design.TokensOf()
	rt := s.activeRuntimeSlice()
	gwStatus := s.gatewayStatusSnapshot()
	targetKey := s.serviceGatewayTargetKey(rt, state)
	canSetCurrent := targetKey != "" && len(gwStatus.Routes) > 1 && gatewayHasRoute(gwStatus, targetKey) && !isCurrentGatewayTarget(gwStatus, targetKey)
	act := serviceCardActionContext{
		rt: rt, state: state, modelName: modelName, engineTitle: engineTitle, multi: multi,
		endpoints:        s.resolveServiceCardEndpoints(rt, state),
		gatewayTargetKey: targetKey,
		canSetCurrent:    canSetCurrent,
	}
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		s.renderServiceEndpointCopyChip(state, innerR)
		ui.Box().Style(style.Grow(1))
		design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
			s.renderServiceCardRankedActions(act)
		})
	})
	collapseReveal("remote-tunnel-bar-"+state.ServiceID, rt.IsRemote && state.Port > 0, t.Space.Rel.Atomic, func() {
		s.remoteTunnelBar(rt.NodeID, state.ServiceID, state.Port)
	})
}
