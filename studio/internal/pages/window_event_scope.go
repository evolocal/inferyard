package pages

import (
	"context"
	"encoding/json"
	"strings"
	"sync"

	"inferyard/studio/internal/core"
)

type eventWakePending struct {
	events          []core.Event
	nodeSnap        nodeStateSnapshot
	openAdd         bool
	clearRemoteExcl bool
}

type eventWakeCoalescer struct {
	mu        sync.Mutex
	scheduled bool
	pending   eventWakePending
}

func decodeChatUpdatedMeta(raw json.RawMessage) (string, bool) {
	p, ok := decodeEventData[struct {
		SessionID string `json:"session_id"`
		Delta     bool   `json:"delta"`
	}](raw)
	sid := strings.TrimSpace(p.SessionID)
	return sid, ok && p.Delta && sid != ""
}

func mergeChatUpdatedEvent(prev, next core.Event) core.Event {
	prevSID, prevDelta := decodeChatUpdatedMeta(prev.Data)
	nextSID, nextDelta := decodeChatUpdatedMeta(next.Data)
	if prevDelta && nextDelta && prevSID == nextSID {
		return next
	}
	return core.Event{ID: next.ID, Type: "chat.updated", Data: json.RawMessage(`{}`)}
}

func compactWakeEvents(dst, incoming []core.Event) []core.Event {
	for _, ev := range incoming {
		if ev.Type == "chat.updated" {
			merged := false
			for i := len(dst) - 1; i >= 0; i-- {
				if dst[i].Type == "chat.updated" {
					dst[i] = mergeChatUpdatedEvent(dst[i], ev)
					merged = true
					break
				}
			}
			if merged {
				continue
			}
		}
		dst = append(dst, ev)
	}
	return dst
}

func mergeNodeStateSnapshot(prev, next nodeStateSnapshot) nodeStateSnapshot {
	if !next.valid {
		return prev
	}
	if !prev.valid {
		return next
	}
	out := prev
	out.valid = true
	if next.hasNodeState {
		out.hasNodeState = true
		out.selectionNode, out.activeID, out.selectionGen = next.selectionNode, next.activeID, next.selectionGen
		out.snapshots, out.recentServices = next.snapshots, next.recentServices
		out.tunnels, out.gateway, out.tsnetStatus = next.tunnels, next.gateway, next.tsnetStatus
		out.pairingRequests, out.pairing = next.pairingRequests, next.pairing
	}
	if next.hasCatalog {
		out.hasCatalog, out.catalogNodeID, out.catalog = true, next.catalogNodeID, next.catalog
	}
	if next.hasReports {
		out.hasReports, out.unifiedReports = true, next.unifiedReports
	}
	return out
}

func isChatOnlyEvents(events []core.Event) bool {
	if len(events) == 0 {
		return false
	}
	for _, ev := range events {
		if ev.Type != "chat.updated" {
			return false
		}
	}
	return true
}

func (s *viewState) dispatchOnUI(fn func()) {
	if fn == nil {
		return
	}
	if s.updateWindow != nil {
		s.updateWindow(fn)
	} else if s.win != nil {
		s.win.Update(fn)
	} else {
		fn()
	}
}

func (s *viewState) enqueueEventWakeUpdate(ctx context.Context, events []core.Event, nodeSnap nodeStateSnapshot, openAdd, clearRemoteExcl bool) {
	s.eventWake.mu.Lock()
	s.eventWake.pending.events = compactWakeEvents(s.eventWake.pending.events, events)
	s.eventWake.pending.nodeSnap = mergeNodeStateSnapshot(s.eventWake.pending.nodeSnap, nodeSnap)
	s.eventWake.pending.openAdd = s.eventWake.pending.openAdd || openAdd
	s.eventWake.pending.clearRemoteExcl = s.eventWake.pending.clearRemoteExcl || clearRemoteExcl
	shouldPost := !s.eventWake.scheduled
	if shouldPost {
		s.eventWake.scheduled = true
	}
	s.eventWake.mu.Unlock()
	if shouldPost {
		s.dispatchOnUI(func() { s.drainEventWakeOnUI(ctx) })
	}
}

func (s *viewState) drainEventWakeOnUI(ctx context.Context) {
	shouldNotify := false
	for {
		s.eventWake.mu.Lock()
		batch := s.eventWake.pending
		s.eventWake.pending = eventWakePending{}
		if len(batch.events) == 0 && !batch.nodeSnap.valid && !batch.openAdd && !batch.clearRemoteExcl {
			s.eventWake.scheduled = false
			s.eventWake.mu.Unlock()
			break
		}
		s.eventWake.mu.Unlock()
		if ctx != nil && ctx.Err() != nil {
			continue
		}
		if s.applyEventWakeBatchOnUI(batch) {
			shouldNotify = true
		}
	}
	emitIf(shouldNotify, s.notifyAsync)
}

func (s *viewState) applyEventWakeBatchOnUI(batch eventWakePending) bool {
	chatOnly := !batch.nodeSnap.valid && !batch.openAdd && !batch.clearRemoteExcl && isChatOnlyEvents(batch.events)
	prevStreaming, prevSessions := s.chatIsStreaming(), len(s.chat.sessions)
	emitIf(len(batch.events) > 0, func() { s.ingestCoreEvents(batch.events) })
	emitIf(batch.openAdd, func() { s.nodes.addOpen = true })
	emitIf(batch.clearRemoteExcl, func() { s.nodes.remoteReportExclusivities = nil })
	s.applyNodeStateSnapshot(batch.nodeSnap)
	if !chatOnly {
		return true
	}
	if canonicalPageID(s.selected) == "chat" {
		return false
	}
	return s.chatIsStreaming() != prevStreaming || len(s.chat.sessions) != prevSessions
}
