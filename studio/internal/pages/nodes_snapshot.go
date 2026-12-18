package pages

import (
	"encoding/json"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

type nodeStateSnapshot struct {
	valid           bool
	hasNodeState    bool
	selectionNode   string
	selectionGen    uint64
	snapshots       []core.NodeSnapshot
	recentServices  map[string][]core.ServicePreset
	activeID        string
	tunnels         []remote.TunnelInfo
	gateway         core.GatewayStatus
	pairingRequests []remote.PairingRequest
	pairing         *remote.PairingSession
	catalogNodeID   string
	catalog         []core.EngineFamilyCatalog
	hasCatalog      bool
	hasReports      bool
	unifiedReports  []core.UnifiedReportSummary
}

func nodeJobEventTerminal(raw json.RawMessage) bool {
	var payload struct {
		Job struct {
			State string `json:"state"`
		} `json:"job"`
		State string `json:"state"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return false
	}
	state := strings.TrimSpace(payload.Job.State)
	if state == "" {
		state = strings.TrimSpace(payload.State)
	}
	return terminal(state)
}

func nodeJobEventProgressOnly(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	_, hasProgress := fields["progress"]
	_, hasJob := fields["job"]
	return hasProgress && !hasJob
}

func nodeEventsPlan(events []core.Event) (syncNodes, syncReports, openAdd, clearRemoteExcl bool) {
	for _, event := range events {
		switch event.Type {
		case "node.pairing_requested":
			openAdd, syncNodes = true, true
		case "remote_report.imported":
			syncNodes, syncReports, clearRemoteExcl = true, true, true
		case "node.job.updated":
			syncNodes = true
			if nodeJobEventTerminal(event.Data) {
				syncReports = true
			}
		default:
			if strings.HasPrefix(event.Type, "node.") {
				syncNodes = true
			}
		}
	}
	return syncNodes, syncReports, openAdd, clearRemoteExcl
}

func (s *viewState) captureNodeStateSnapshot(includeReports bool) nodeStateSnapshot {
	if s.service == nil {
		return nodeStateSnapshot{}
	}
	selNode, selGen := s.selectionForRead()
	return s.captureNodeStateSnapshotFor(includeReports, selNode, selGen)
}

func (s *viewState) captureNodeStateSnapshotFor(includeReports bool, selNode string, selGen uint64) nodeStateSnapshot {
	if s.service == nil {
		return nodeStateSnapshot{}
	}
	targetNode := core.CanonicalNodeID(selNode)
	snapshots := s.service.Nodes()
	recent := make(map[string][]core.ServicePreset, len(snapshots))
	for _, snap := range snapshots {
		if id := snap.Record.NodeID; id != "" && id != core.LocalNodeID {
			recent[id] = s.service.RecentNodeServices(id)
		}
	}
	out := nodeStateSnapshot{
		valid:           true,
		hasNodeState:    true,
		selectionNode:   targetNode,
		selectionGen:    selGen,
		snapshots:       snapshots,
		recentServices:  recent,
		activeID:        targetNode,
		tunnels:         s.service.Tunnels(),
		gateway:         s.service.GatewayStatus(),
		pairingRequests: s.service.PendingPairingRequests(),
	}
	if session, ok := s.service.ActiveNodePairing(); ok {
		out.pairing = &session
	}
	if targetNode != core.LocalNodeID {
		if catalog, err := s.service.EngineCatalogForNode(targetNode); err == nil {
			out.catalogNodeID, out.catalog, out.hasCatalog = targetNode, catalog, true
		}
	}
	if includeReports {
		if reports, err := s.service.AllReports(); err == nil {
			out.unifiedReports, out.hasReports = reports, true
		}
	}
	return out
}

func snapshotContainsNode(snapshots []core.NodeSnapshot, nodeID string) bool {
	for _, item := range snapshots {
		if item.Record.NodeID == nodeID {
			return true
		}
	}
	return false
}

func (s *viewState) activeNodeRemoved(snapshots []core.NodeSnapshot, activeID string) bool {
	if activeID == "" || activeID == core.LocalNodeID || snapshotContainsNode(snapshots, activeID) {
		return false
	}
	if s.service != nil {
		_, err := s.service.Node(activeID)
		return err != nil
	}
	return true
}

func (s *viewState) fallbackToLocalNode() {
	if s.service != nil {
		_ = s.service.SetActiveViewNodeID(core.LocalNodeID)
	}
	gen := s.runtimeRead.guard.Switch(core.LocalNodeID)
	s.nodes.activeID = core.LocalNodeID
	s.resetTargetTransientSelections()
	api := s.nodeReadAPI()
	if api == nil {
		return
	}
	if s.isHeadlessView() {
		if snap, cur, err := api.ReadNodeRuntime(core.LocalNodeID); err == nil {
			s.runtimeRead.guard.CommitSnapshot(core.LocalNodeID, gen, snap, cur)
		}
		return
	}
	go s.refreshRuntimeForNodeSerialized(core.LocalNodeID, gen)
}

func (s *viewState) reconcileActiveNodeSnapshot(snap nodeStateSnapshot, prevActiveSnap core.NodeSnapshot, hadPrevActive bool) {
	curActive := s.requestedNodeID()
	if curActive == core.LocalNodeID || snapshotContainsNode(snap.snapshots, curActive) {
		return
	}
	if s.activeNodeRemoved(snap.snapshots, curActive) {
		s.fallbackToLocalNode()
		return
	}
	if hadPrevActive && prevActiveSnap.Record.NodeID == curActive {
		s.nodes.snapshots = append(append([]core.NodeSnapshot(nil), snap.snapshots...), prevActiveSnap)
	}
}

func (s *viewState) applyNodeSnapshotFields(snap nodeStateSnapshot) {
	prevActiveSnap, hadPrevActive := s.findNode(s.requestedNodeID())
	s.nodes.snapshots = snap.snapshots
	s.nodes.recentServices = snap.recentServices
	s.nodes.tunnels = snap.tunnels
	s.gatewayStatus = snap.gateway
	s.nodes.pairingRequests = snap.pairingRequests
	s.nodes.pairing = snap.pairing
	guardActive, guardGen := s.runtimeRead.guard.CurrentSelection()
	if guardGen == 0 {
		s.nodes.activeID = snap.activeID
		if snap.hasCatalog {
			s.nodes.catalog, s.nodes.catalogNodeID = snap.catalog, snap.catalogNodeID
		}
		return
	}
	if snap.selectionGen > 0 && s.runtimeRead.guard.Matches(snap.selectionNode, snap.selectionGen) {
		s.nodes.activeID = guardActive
		if snap.hasCatalog && snap.catalogNodeID == guardActive {
			s.nodes.catalog, s.nodes.catalogNodeID = snap.catalog, snap.catalogNodeID
		}
	}
	s.reconcileActiveNodeSnapshot(snap, prevActiveSnap, hadPrevActive)
}

func (s *viewState) captureUnifiedReportsSnapshot() nodeStateSnapshot {
	if s.service == nil {
		return nodeStateSnapshot{}
	}
	reports, err := s.service.AllReports()
	if err != nil {
		return nodeStateSnapshot{}
	}
	return nodeStateSnapshot{
		valid:          true,
		hasReports:     true,
		unifiedReports: reports,
	}
}

func (s *viewState) applyNodeStateSnapshot(snap nodeStateSnapshot) {
	if !snap.valid {
		return
	}
	if snap.hasNodeState {
		s.applyNodeSnapshotFields(snap)
	}
	if snap.hasReports {
		s.nodes.unifiedReports = snap.unifiedReports
		s.nodes.reportsLoaded = true
	}
	if snap.hasNodeState || snap.hasReports {
		s.syncCachedRemoteReportStates()
	}
	if snap.hasNodeState {
		s.syncRemoteSpeedHistory()
	}
}

func (s *viewState) syncNodeStateFromBG(includeReports bool) {
	snap := s.captureNodeStateSnapshot(includeReports)
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	s.updateView(func() { s.applyNodeStateSnapshot(snap) })
}
