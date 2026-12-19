package pages

import (
	"context"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func (s *viewState) syncNodeState() {
	s.applyNodeStateSnapshot(s.captureNodeStateSnapshot(false))
}

func (s *viewState) ingestNodeEvents(events []core.Event) {
	if s.service == nil {
		return
	}
	syncNodes, syncReports, openAdd, clearRemoteExcl := nodeEventsPlan(events)
	if openAdd {
		s.nodes.addOpen = true
	}
	if clearRemoteExcl {
		s.nodes.remoteReportExclusivities = nil
	}
	if syncNodes {
		s.applyNodeStateSnapshot(s.captureNodeStateSnapshot(syncReports))
		return
	}
	if syncReports {
		s.refreshUnifiedReports()
	}
}

func (s *viewState) refreshUnifiedReports() {
	s.applyNodeStateSnapshot(s.captureUnifiedReportsSnapshot())
}

func (s *viewState) selectViewNode(nodeID string) {
	if nodeID == "" || nodeID == s.nodes.activeID {
		return
	}
	setActive := s.nodes.setActiveNodeFn
	if setActive == nil && s.service != nil {
		setActive = s.service.SetActiveViewNodeID
	}
	if setActive == nil {
		return
	}
	if err := setActive(nodeID); err != nil {
		s.failure, s.failurePage = err, s.selected
		return
	}
	s.nodes.activeID = nodeID
	s.recordFeedbackEventForNode(nodeID, "node.switched", pick(core.CanonicalNodeID(nodeID) == core.LocalNodeID, "local", "remote"))
	s.resetTargetTransientSelections()
	if s.service == nil {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		s.syncNodeState()
		return
	}
	go func() {
		snap := s.captureNodeStateSnapshot(false)
		s.updateViewIfActive(func() { s.applyNodeStateSnapshot(snap) })
	}()
}

func (s *viewState) nodeDownloadOptions() (string, string) {
	if s.settingsLoaded || s.settings.Effective.DownloadSource != "" {
		return s.settings.Effective.DownloadSource, emptyText(s.settings.Effective.DownloadProxy)
	}
	if s.service == nil {
		return "", ""
	}
	effective := s.service.Settings().Effective
	return effective.DownloadSource, emptyText(effective.DownloadProxy)
}

func (s *viewState) openAddNodeDialog() {
	s.nodes.addOpen = true
	s.nodes.pairingErr = nil
	if s.service == nil && s.nodes.startPairingFn == nil {
		return
	}
	if s.service != nil {
		if session, ok := s.service.ActiveNodePairing(); ok {
			s.nodes.pairing = &session
			return
		}
	}
	s.refreshNodePairing()
}

func (s *viewState) refreshNodePairing() {
	s.nodes.pairingErr = nil
	start := s.nodes.startPairingFn
	if start == nil && s.service != nil {
		start = s.service.StartNodePairing
	}
	if start == nil {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		source, proxy := s.nodeDownloadOptions()
		session, err := start(s.nodeContext(), remote.PairingSessionOptions{DownloadSource: source, DownloadProxy: proxy})
		if err != nil {
			s.nodes.pairingErr = err
			return
		}
		s.nodes.pairing = &session
		s.nodes.pairCandidateIdx = 0
		return
	}
	ctx := s.nodeContext()
	svc := s.service
	hasCachedSettings := s.settingsLoaded || s.settings.Effective.DownloadSource != ""
	source, proxy := s.settings.Effective.DownloadSource, emptyText(s.settings.Effective.DownloadProxy)
	s.nodes.pairingSeq++
	seq := s.nodes.pairingSeq
	s.nodes.pairingLoading = true
	go func() {
		if !hasCachedSettings && svc != nil {
			eff := svc.Settings().Effective
			source, proxy = eff.DownloadSource, emptyText(eff.DownloadProxy)
		}
		session, err := start(ctx, remote.PairingSessionOptions{DownloadSource: source, DownloadProxy: proxy})
		s.updateViewIfActive(func() {
			if s.nodes.pairingSeq != seq {
				return
			}
			s.nodes.pairingLoading = false
			if err != nil {
				s.nodes.pairingErr = err
				return
			}
			s.nodes.pairing = &session
			s.nodes.pairCandidateIdx = 0
		})
	}()
}

func (s *viewState) pairingDecisionFor(request remote.PairingRequest, option remote.PairingOption) remote.PairingDecision {
	displayName := request.Hostname
	if s.nodes.approveRequestID == request.RequestID {
		if custom := strings.TrimSpace(s.nodes.approveDisplayName); custom != "" {
			displayName = custom
		}
	}
	return remote.PairingDecision{RequestID: request.RequestID, Option: option, DisplayName: displayName}
}

func (s *viewState) finishPairingDecisionSync(decide func(remote.PairingDecision) (core.NodeRecord, *core.ApiError), decision remote.PairingDecision) {
	record, err := decide(decision)
	if decision.Option != remote.PairingReject && err != nil {
		s.nodes.pairingErr = err
		return
	}
	s.nodes.pairingRequests = nil
	s.nodes.approveRequestID, s.nodes.approveDisplayName = "", ""
	s.nodes.addOpen = false
	if decision.Option != remote.PairingReject {
		s.selectViewNode(record.NodeID)
	}
}

func (s *viewState) submitPairingDecision(request remote.PairingRequest, option remote.PairingOption) {
	decide := s.nodes.decidePairingFn
	if decide == nil && s.service != nil {
		decide = s.service.DecideNodePairing
	}
	if decide == nil {
		return
	}
	decision := s.pairingDecisionFor(request, option)
	if s.win == nil && s.updateWindow == nil {
		s.finishPairingDecisionSync(decide, decision)
		return
	}
	setActive := s.nodes.setActiveNodeFn
	if setActive == nil && s.service != nil {
		setActive = s.service.SetActiveViewNodeID
	}
	s.workAs("decide-node-pairing", func() (string, *core.ApiError) {
		record, err := decide(decision)
		if option != remote.PairingReject && err != nil {
			s.updateViewIfActive(func() { s.nodes.pairingErr = err })
			return "", nil
		}
		var switchErr *core.ApiError
		if option != remote.PairingReject && record.NodeID != "" && setActive != nil {
			switchErr = setActive(record.NodeID)
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateViewIfActive(func() {
			s.nodes.pairingRequests = nil
			s.nodes.approveRequestID, s.nodes.approveDisplayName = "", ""
			s.nodes.addOpen = false
			if option != remote.PairingReject && record.NodeID != "" && switchErr == nil {
				s.nodes.activeID = record.NodeID
				s.resetTargetTransientSelections()
			}
			s.applyNodeStateSnapshot(nodeSnap)
		})
		return "", switchErr
	})
}

func (s *viewState) openServiceTunnel(node core.NodeSnapshot, service core.EngineState) {
	if service.Port < 1 {
		return
	}
	open := s.nodes.openTunnelFn
	if open == nil && s.service != nil {
		open = s.service.OpenNodeTunnel
	}
	if open == nil {
		return
	}
	req := remote.OpenTunnelRequest{
		NodeID: node.Record.NodeID, NodeName: node.Record.DisplayName,
		ServiceID: service.ServiceID, ModelName: s.serviceModelTitle(service),
		EngineName: serviceEngineTitle(service), RemotePort: service.Port,
	}
	if s.win == nil && s.updateWindow == nil {
		if _, err := open(s.ctx, req); err != nil {
			s.failure, s.failurePage = err, s.selected
			return
		}
		s.syncNodeState()
		return
	}
	ctx := s.nodeContext()
	s.workAs("open-node-tunnel", func() (string, *core.ApiError) {
		if _, err := open(ctx, req); err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateViewIfActive(func() { s.applyNodeStateSnapshot(nodeSnap) })
		return "", nil
	})
}

func (s *viewState) closeTunnel(tunnelID string) {
	closeFn := s.nodes.closeTunnelFn
	if closeFn == nil && s.service != nil {
		closeFn = s.service.CloseNodeTunnel
	}
	if closeFn == nil {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		if err := closeFn(tunnelID); err != nil {
			s.failure, s.failurePage = err, s.selected
			return
		}
		s.syncNodeState()
		return
	}
	s.workAs("close-node-tunnel", func() (string, *core.ApiError) {
		if err := closeFn(tunnelID); err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateViewIfActive(func() { s.applyNodeStateSnapshot(nodeSnap) })
		return "", nil
	})
}

func (s *viewState) nodeContext() context.Context {
	if s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

func (s *viewState) currentTime() time.Time {
	return time.Now()
}

const nodeReconnectCommand = "inferyardd node connect"

func (s *viewState) nodeCopyTime(command string) time.Time {
	if command == nodeReconnectCommand {
		return s.currentTime()
	}
	return time.Now()
}

func (s *viewState) saveNodeName(nodeID string) {
	name := strings.TrimSpace(s.nodes.configNameDraft)
	if name == "" || s.busy {
		return
	}
	rename := s.nodes.renameNodeFn
	if rename == nil && s.service != nil {
		rename = s.service.RenameNode
	}
	if rename == nil {
		return
	}
	s.performRemoteAction("rename-node", func() (string, *core.ApiError) {
		record, err := rename(nodeID, name)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(true)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			for i := range s.nodes.snapshots {
				if s.nodes.snapshots[i].Record.NodeID == nodeID {
					s.nodes.snapshots[i].Record.DisplayName = record.DisplayName
				}
			}
			for i := range s.nodes.tunnels {
				if s.nodes.tunnels[i].NodeID == nodeID {
					s.nodes.tunnels[i].NodeName = record.DisplayName
				}
			}
			for i := range s.nodes.unifiedReports {
				if s.nodes.unifiedReports[i].NodeID == nodeID {
					s.nodes.unifiedReports[i].NodeName = record.DisplayName
				}
			}
			if s.nodes.configNodeID == nodeID {
				s.nodes.configNameDraft = record.DisplayName
			}
		})
		return l10n.TRf("nodes.toast.renamed", "name", record.DisplayName), nil
	})
}

func (s *viewState) checkNode(nodeID string) { s.probeNodes(nodeID, false) }
func (s *viewState) checkAllNodes()          { s.probeNodes("", false) }

func (s *viewState) probeNodes(nodeID string, rescan bool) {
	if s.busy || s.nodes.checkAllBusy || (nodeID == "" && len(s.nodes.checking) != 0) || s.nodeChecking(nodeID) {
		return
	}
	probe, probeAll := s.nodes.probeNodeFn, s.nodes.probeAllNodesFn
	refreshAssets := s.nodes.refreshNodeAssetsFn
	if s.service != nil {
		if probe == nil {
			probe = s.service.ProbeNode
		}
		if probeAll == nil {
			probeAll = s.service.ProbeAllNodes
		}
	}
	if (nodeID == "" && probeAll == nil) || (nodeID != "" && probe == nil) {
		return
	}
	if nodeID == "" {
		s.nodes.checkAllBusy = true
	} else {
		setMap(&s.nodes.checking, nodeID, true)
	}
	node, _ := s.findNode(nodeID)
	run := func() (string, *core.ApiError) {
		defer func() {
			nodeSnap := s.captureNodeStateSnapshot(false)
			s.updateView(func() {
				s.nodes.checkAllBusy = false
				delete(s.nodes.checking, nodeID)
				s.applyNodeStateSnapshot(nodeSnap)
				s.syncCachedRemoteReportStates()
			})
		}()
		if nodeID == "" {
			results, err := probeAll(s.nodeContext())
			if err != nil {
				return "", err
			}
			online, localChecked := 0, false
			for _, result := range results {
				localChecked = localChecked || result.NodeID == core.LocalNodeID
				if result.Online {
					online++
				}
			}
			total := len(results)
			if !localChecked {
				total++
				if probe != nil {
					_, _ = probe(s.nodeContext(), core.LocalNodeID)
				}
				online++
			}
			return l10n.TRf("nodes.popover.checked_all", "online", online, "total", total), nil
		}
		result, err := probe(s.nodeContext(), nodeID)
		if err != nil {
			return "", err
		}
		name := nodeDisplayName(node)
		if !result.Online {
			return l10n.TRf("nodes.toast.offline", "node", name), nil
		}
		if rescan {
			if refreshAssets != nil {
				if _, err := refreshAssets(s.nodeContext(), nodeID); err != nil {
					return "", err
				}
			} else if s.service != nil {
				if refreshed, nodeErr := s.service.Node(nodeID); nodeErr == nil && refreshed.AssetsSnapshot.AssetsError != nil {
					return "", refreshed.AssetsSnapshot.AssetsError
				}
			}
			return l10n.TRf("nodes.lib.toast.rescanned", "node", name), nil
		}
		if result.LatencyMS != nil {
			return l10n.TRf("nodes.toast.online_ms", "node", name, "ms", *result.LatencyMS), nil
		}
		return l10n.TRf("nodes.toast.online", "node", name), nil
	}
	if s.nodes.scheduleNodeProbeFn != nil {
		originPage := s.selected
		s.nodes.scheduleNodeProbeFn(func() {
			if message, err := run(); err != nil {
				s.failure, s.failurePage = err, originPage
			} else {
				s.enqueueStatusToast(message)
			}
		})
		return
	}
	s.performRemoteAction("probe-nodes", run)
}

func (s *viewState) confirmRemoveNode(nodeID string, cleanCache bool) {
	node, ok := s.findNode(nodeID)
	if !ok || nodeID == core.LocalNodeID || s.busy {
		return
	}
	remove := s.nodes.removeNodeFn
	if remove == nil && s.service != nil {
		remove = s.service.RemoveNodeWithOptions
	}
	if remove == nil {
		return
	}
	opts := core.NodeRemoveOptions{CleanCachedReports: cleanCache}
	wasActive := s.nodes.activeID == nodeID
	setActive := s.nodes.setActiveNodeFn
	if setActive == nil && s.service != nil {
		setActive = s.service.SetActiveViewNodeID
	}
	s.performRemoteAction("remove-node", func() (string, *core.ApiError) {
		if err := remove(nodeID, opts); err != nil {
			return "", err
		}
		if wasActive && setActive != nil {
			_ = setActive(core.LocalNodeID)
		}
		nodeSnap := s.captureNodeStateSnapshot(true)
		s.updateView(func() {
			s.nodes.removeOpen, s.nodes.removeTargetID = false, ""
			if s.nodes.configNodeID == nodeID {
				s.nodes.configOpen, s.nodes.configNodeID = false, ""
			}
			delete(s.nodes.downloadRequests, nodeID)
			delete(s.nodes.remoteStarterSelected, nodeID)
			s.nodes.remoteReportExclusivities = nil
			if s.nodes.activeID == nodeID {
				s.nodes.activeID = core.LocalNodeID
				s.resetTargetTransientSelections()
			}
			s.applyNodeStateSnapshot(nodeSnap)
		})
		return l10n.TRf("nodes.toast.removed", "node", nodeDisplayName(node)), nil
	})
}
