package core

import (
	"cmp"
	"encoding/json"
	"strings"
	"sync"
)

// NodeRuntimeSlice is the unified read-only runtime view for a single node.
type NodeRuntimeSlice struct {
	NodeID, DisplayName string
	IsRemote, Online    bool
	Services            []EngineState
	PrimaryState        EngineState
	ExitNotices         []ServiceExitNotice
	Tasks               []RunTask
}

// RuntimeDelta is the server-projected result from PollRuntimeDelta.
// Whenever Changed is true, Snapshot always carries the full authoritative
// NodeRuntimeSlice re-projected on the server (never a client-side partial patch).
type RuntimeDelta struct {
	NodeID, ResyncReason    string
	Changed, ResyncRequired bool
	NextCursor              uint64
	Snapshot                *NodeRuntimeSlice
}

// NodeReadAPI exposes a narrow read-only runtime view over local and remote nodes.
type NodeReadAPI interface {
	ReadNodeRuntime(nodeID string) (NodeRuntimeSlice, uint64, error)
	SubscribeRuntime() (<-chan struct{}, func(), uint64)
	PollRuntimeDelta(nodeID string, afterCursor uint64) (RuntimeDelta, error)
}

var _ NodeReadAPI = (*Service)(nil)

func CanonicalNodeID(nodeID string) string { return cmp.Or(strings.TrimSpace(nodeID), LocalNodeID) }

func isEffectiveServiceState(s string) bool {
	return s == "starting" || s == "running" || s == "stopping" || s == "orphaned"
}

// LocalRuntimeServices returns managed local services with primary-engine fallback.
func LocalRuntimeServices(managed []EngineState, primary EngineState) []EngineState {
	if len(managed) > 0 {
		return cloneEngineStatesFast(managed)
	}
	if isEffectiveServiceState(primary.State) {
		return []EngineState{cloneEngineStateFast(primary)}
	}
	return nil
}

// RemoteRuntimeServices keeps effective remote services and defaults empty origin to standalone.
func RemoteRuntimeServices(services []EngineState) []EngineState {
	var out []EngineState
	for _, svc := range services {
		if isEffectiveServiceState(svc.State) {
			cp := cloneEngineStateFast(svc)
			cp.Origin = cmp.Or(cp.Origin, EngineOriginStandalone)
			out = append(out, cp)
		}
	}
	return out
}

func ProjectLocalRuntimeSlice(displayName string, managed []EngineState, primary EngineState, notices []ServiceExitNotice, tasks []RunTask) NodeRuntimeSlice {
	return NodeRuntimeSlice{
		NodeID: LocalNodeID, DisplayName: cmp.Or(strings.TrimSpace(displayName), LocalNodeID), Online: true,
		Services: LocalRuntimeServices(managed, primary), PrimaryState: cloneEngineStateFast(primary),
		ExitNotices: cloneServiceExitNoticesFast(notices), Tasks: cloneRunTasksFast(tasks),
	}
}

func extractJobTasks(jobs []RemoteNodeJob) []RunTask {
	tasks := make([]RunTask, len(jobs))
	for i, job := range jobs {
		tasks[i] = cloneRunTaskFast(job.Task)
	}
	return tasks
}

func ProjectRemoteRuntimeSlice(snap NodeSnapshot) NodeRuntimeSlice {
	id := CanonicalNodeID(snap.Record.NodeID)
	return NodeRuntimeSlice{
		NodeID: id, DisplayName: cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(snap.Record.Hostname), id),
		IsRemote: true, Online: snap.Online,
		Services: RemoteRuntimeServices(snap.Services), ExitNotices: cloneServiceExitNoticesFast(snap.ExitNotices), Tasks: extractJobTasks(snap.Jobs),
	}
}

func (s *Service) ReadNodeRuntime(nodeID string) (NodeRuntimeSlice, uint64, error) {
	return s.readNodeRuntimeWithHook(nodeID, nil)
}

func (s *Service) readNodeRuntimeWithHook(nodeID string, beforeSnapshot func()) (NodeRuntimeSlice, uint64, error) {
	targetID, cursor := CanonicalNodeID(nodeID), uint64(0)
	if targetID == LocalNodeID && s.localOwner != nil {
		if err := s.localOwner.syncBusIfChanged(s.ctx, s.Bus); err != nil {
			return NodeRuntimeSlice{}, 0, err
		}
	}
	// Capture cursor before reading state so any concurrent event landing during
	// the snapshot read has ID > cursor and is guaranteed to be seen on the next poll.
	if s.Bus != nil {
		_, cursor = s.Bus.Recent(0)
	}
	if beforeSnapshot != nil {
		beforeSnapshot()
	}
	snap, apiErr := s.Node(targetID)
	if apiErr != nil {
		return NodeRuntimeSlice{}, cursor, apiErr
	}
	if targetID != LocalNodeID {
		return ProjectRemoteRuntimeSlice(snap), cursor, nil
	}
	slice := ProjectLocalRuntimeSlice(snap.Record.DisplayName, snap.Services, s.Engine(), snap.ExitNotices, extractJobTasks(snap.Jobs))
	if s.localOwner != nil {
		if err := s.mergeLocalOwnerIntoSlice(&slice); err != nil {
			return NodeRuntimeSlice{}, cursor, err
		}
	}
	return slice, cursor, nil
}

func (s *Service) SubscribeRuntime() (<-chan struct{}, func(), uint64) {
	if s.Bus == nil {
		return make(chan struct{}), func() {}, 0
	}
	return s.Bus.Subscribe()
}

func (s *Service) reprojectRuntimeDelta(targetID string, resync bool, reason string, fallbackCursor uint64) (RuntimeDelta, error) {
	snap, snapCursor, err := s.ReadNodeRuntime(targetID)
	if err != nil {
		return RuntimeDelta{NodeID: targetID, ResyncRequired: resync, ResyncReason: reason, NextCursor: fallbackCursor}, err
	}
	return RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: resync, ResyncReason: reason, NextCursor: snapCursor, Snapshot: &snap}, nil
}

func (s *Service) PollRuntimeDelta(nodeID string, afterCursor uint64) (RuntimeDelta, error) {
	targetID := CanonicalNodeID(nodeID)
	if s.Bus == nil {
		return s.reprojectRuntimeDelta(targetID, true, "no_bus", 0)
	}
	if targetID == LocalNodeID && s.localOwner != nil {
		if err := s.localOwner.syncBusIfChanged(s.ctx, s.Bus); err != nil {
			return RuntimeDelta{NodeID: targetID, NextCursor: afterCursor}, err
		}
	}
	events, overflow, latest := s.Bus.After(afterCursor)
	if overflow {
		return s.reprojectRuntimeDelta(targetID, true, "cursor_expired", latest)
	}
	relevant, resyncReason := classifyRuntimeEvents(targetID, events)
	if !relevant {
		return RuntimeDelta{NodeID: targetID, Changed: false, NextCursor: latest}, nil
	}
	// Always re-project directly from authoritative server state rather than
	// patching a stale client slice from partial EventBus payloads.
	return s.reprojectRuntimeDelta(targetID, resyncReason != "", resyncReason, latest)
}

func classifyRuntimeEvents(targetID string, events []Event) (relevant bool, resyncReason string) {
	for _, ev := range events {
		switch ev.Type {
		case "sync.reset":
			relevant, resyncReason = true, cmp.Or(resyncReason, "sync_reset")
			continue
		case "node.switched":
			relevant, resyncReason = true, cmp.Or(resyncReason, "node_switched")
			continue
		}
		if targetID == LocalNodeID {
			if isLocalRuntimeEvent(ev) {
				relevant = true
			}
			continue
		}
		if rel, connResync := classifyRemoteRuntimeEvent(targetID, ev); rel {
			relevant = true
			if connResync {
				resyncReason = cmp.Or(resyncReason, "node_connectivity")
			}
		}
	}
	return relevant, resyncReason
}

func decodeEventFields(raw json.RawMessage) (nodeID string, fields map[string]json.RawMessage, ok bool) {
	if json.Unmarshal(raw, &fields) != nil {
		return "", nil, false
	}
	if idRaw, exists := fields["node_id"]; exists {
		var id string
		if json.Unmarshal(idRaw, &id) == nil {
			nodeID = strings.TrimSpace(id)
		}
	}
	return nodeID, fields, true
}

func isLocalRuntimeEvent(ev Event) bool {
	switch ev.Type {
	case "engine.check", "engine.updates", "run.progress", "run.resources":
		return false
	case "node.updated":
		nodeID, _, ok := decodeEventFields(ev.Data)
		return !ok || nodeID == "" || nodeID == LocalNodeID
	}
	return strings.HasPrefix(ev.Type, "service.") ||
		strings.HasPrefix(ev.Type, "services.") ||
		strings.HasPrefix(ev.Type, "engine.") ||
		strings.HasPrefix(ev.Type, "run.") ||
		strings.HasPrefix(ev.Type, "job.")
}

func hasAnyField(fields map[string]json.RawMessage, keys ...string) bool {
	for _, key := range keys {
		if _, ok := fields[key]; ok {
			return true
		}
	}
	return false
}

func classifyRemoteNodeUpdated(targetID string, raw json.RawMessage) (relevant bool, connectivityResync bool) {
	nodeID, fields, ok := decodeEventFields(raw)
	if !ok || nodeID == "" {
		return true, true
	}
	if nodeID != targetID {
		return false, false
	}
	if hasAnyField(fields, "online", "record") {
		return true, true
	}
	if hasAnyField(fields, "services", "jobs") {
		return true, false
	}
	return !hasAnyField(fields, "device", "assets"), false
}

func isRemoteRuntimeEventPrefix(eventType string) bool {
	return strings.HasPrefix(eventType, "node.service.") ||
		strings.HasPrefix(eventType, "node.job.") ||
		strings.HasPrefix(eventType, "job.")
}

func classifyRemoteRuntimeEvent(targetID string, ev Event) (relevant bool, connectivityResync bool) {
	if ev.Type == "node.updated" {
		return classifyRemoteNodeUpdated(targetID, ev.Data)
	}
	if !isRemoteRuntimeEventPrefix(ev.Type) {
		return false, false
	}
	nodeID, fields, ok := decodeEventFields(ev.Data)
	if !ok || nodeID == "" {
		return true, false
	}
	if nodeID != targetID {
		return false, false
	}
	if ev.Type == "node.job.updated" && hasAnyField(fields, "progress") && !hasAnyField(fields, "job") {
		return false, false
	}
	return true, false
}

// NodeRuntimeGuard serializes client-side commits of authoritative NodeRuntimeSlice
// snapshots by tracking active node ID and monotonically increasing selection generation.
type NodeRuntimeGuard struct {
	mu                 sync.RWMutex
	activeNode         string
	generation, cursor uint64
	hasSnapshot        bool
	current            NodeRuntimeSlice
}

// Switch selects nodeID. Changing nodes (or first init) resets cached snapshot/cursor
// and advances generation. Only explicit selection via Switch may change an active node.
func (g *NodeRuntimeGuard) Switch(nodeID string) uint64 {
	target := CanonicalNodeID(nodeID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.activeNode != target || g.generation == 0 {
		g.activeNode, g.cursor, g.hasSnapshot, g.current = target, 0, false, NodeRuntimeSlice{}
		g.generation++
	}
	return g.generation
}

// EnsureInit initializes an uninitialized guard (generation == 0) to nodeID with
// generation 1. Once initialized, it never mutates activeNode or generation.
func (g *NodeRuntimeGuard) EnsureInit(nodeID string) (string, uint64) {
	target := CanonicalNodeID(nodeID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == 0 {
		g.activeNode, g.generation = target, 1
	}
	return g.activeNode, g.generation
}

// CurrentSelection returns the selected node and generation without mutating state.
// When uninitialized (generation == 0), it returns (LocalNodeID, 0).
func (g *NodeRuntimeGuard) CurrentSelection() (nodeID string, generation uint64) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.generation == 0 {
		return LocalNodeID, 0
	}
	return g.activeNode, g.generation
}

// BeginRead checks that nodeID matches the current selection without mutating an
// already-selected node or advancing generation. If uninitialized (generation == 0),
// it initializes to nodeID with generation 1.
func (g *NodeRuntimeGuard) BeginRead(nodeID string) (gen uint64, cursor uint64, hasSnapshot bool, ok bool) {
	target := CanonicalNodeID(nodeID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation == 0 {
		g.activeNode, g.generation = target, 1
		return g.generation, 0, false, true
	}
	if g.activeNode != target {
		return 0, 0, false, false
	}
	return g.generation, g.cursor, g.hasSnapshot, true
}

func (g *NodeRuntimeGuard) Matches(nodeID string, gen uint64) bool {
	target := CanonicalNodeID(nodeID)
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.generation > 0 && g.generation == gen && g.activeNode == target
}

func (g *NodeRuntimeGuard) Cursor() uint64 { g.mu.RLock(); defer g.mu.RUnlock(); return g.cursor }
func (g *NodeRuntimeGuard) Generation() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.generation
}
func (g *NodeRuntimeGuard) ActiveNode() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.activeNode
}

func (g *NodeRuntimeGuard) CurrentFor(nodeID string) (NodeRuntimeSlice, bool) {
	target := CanonicalNodeID(nodeID)
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.hasSnapshot || g.activeNode != target {
		return NodeRuntimeSlice{}, false
	}
	return cloneNodeRuntimeSlice(g.current), true
}

// PatchLocalServices updates the cached local services/primary state in place
// from incremental EventBus memory/state events without forcing a full slice poll.
func (g *NodeRuntimeGuard) PatchLocalServices(services []EngineState, primary EngineState, cursor uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.hasSnapshot || g.activeNode != LocalNodeID {
		return false
	}
	g.current.Services = LocalRuntimeServices(services, primary)
	g.current.PrimaryState = cloneEngineStateFast(primary)
	if cursor > g.cursor {
		g.cursor = cursor
	}
	return true
}

func (g *NodeRuntimeGuard) CommitSnapshot(nodeID string, gen uint64, snap NodeRuntimeSlice, cursor uint64) bool {
	return g.CommitDelta(nodeID, gen, RuntimeDelta{
		NodeID: CanonicalNodeID(snap.NodeID), Changed: true, ResyncRequired: true, NextCursor: cursor, Snapshot: &snap,
	})
}

func (g *NodeRuntimeGuard) commitMatchesLocked(target, deltaID string, gen uint64) bool {
	return g.generation > 0 && gen == g.generation && target == g.activeNode && deltaID == g.activeNode
}

func (g *NodeRuntimeGuard) CommitDelta(nodeID string, gen uint64, delta RuntimeDelta) bool {
	target, deltaID := CanonicalNodeID(nodeID), CanonicalNodeID(delta.NodeID)
	if delta.Snapshot != nil {
		deltaID = CanonicalNodeID(delta.Snapshot.NodeID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.commitMatchesLocked(target, deltaID, gen) {
		return false
	}
	if delta.Snapshot != nil && (delta.Changed || delta.ResyncRequired) {
		if g.hasSnapshot && delta.NextCursor < g.cursor {
			return false
		}
		g.current, g.cursor, g.hasSnapshot = cloneNodeRuntimeSlice(*delta.Snapshot), delta.NextCursor, true
		g.current.NodeID = g.activeNode
		return true
	}
	if !delta.Changed && !delta.ResyncRequired && g.hasSnapshot {
		g.cursor = max(g.cursor, delta.NextCursor)
		return true
	}
	return false
}

// Poll advances the guarded slice for nodeID via ReadNodeRuntime (initial) or PollRuntimeDelta.
// If another node is currently selected, Poll refuses to hijack activeNode and returns committed=false.
func (g *NodeRuntimeGuard) Poll(api NodeReadAPI, nodeID string) (RuntimeDelta, bool, error) {
	target := CanonicalNodeID(nodeID)
	gen, cursor, hasSnap, ok := g.BeginRead(target)
	if !ok {
		return RuntimeDelta{NodeID: target}, false, nil
	}
	if !hasSnap {
		snap, snapCursor, err := api.ReadNodeRuntime(target)
		if err != nil {
			return RuntimeDelta{NodeID: target, ResyncRequired: true, ResyncReason: "initial_sync"}, false, err
		}
		delta := RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: true, ResyncReason: "initial_sync", NextCursor: snapCursor, Snapshot: &snap}
		return delta, g.CommitDelta(target, gen, delta), nil
	}
	delta, err := api.PollRuntimeDelta(target, cursor)
	if err != nil {
		return delta, false, err
	}
	return delta, g.CommitDelta(target, gen, delta), nil
}
