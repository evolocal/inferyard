package pages

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"pgregory.net/rapid"
)

type chatAutoFollowMachine struct {
	s         *viewState
	tt        *ui.Tester
	sc        *ui.ScrollState
	streaming bool
	sessionID string
	seq       uint64
	contentH  float32
	heightSig *ui.Signal[float32]
}

func (m *chatAutoFollowMachine) init(_ *rapid.T) {
	m.s = readyState("chat")
	m.sessionID = "s-1"
	m.s.chat.activeSessionID = m.sessionID
	m.s.chat.lastTrackSessionID = m.sessionID
	m.s.chat.autoFollow = true
	m.s.chat.sessions = []core.ChatSession{
		{ID: "s-1", Messages: []core.ChatMessage{{ID: "m-1", Role: "assistant"}}},
		{ID: "s-2"},
		{ID: "s-3"},
	}
	m.sc = m.s.chat.scrollState()
	m.contentH = 800
	m.heightSig = ui.NewSignal(m.contentH)
	m.tt = renderThemed(func() {
		ui.ScrollView().Style(style.Width(200), style.Height(200)).TrackScroll(m.sc).Children(func() {
			ui.Box().Style(style.Width(200), style.Height(m.heightSig.Get()))
		})
	}, 220, 220)
	m.sc.ScrollTo(0, 600)
	m.tt.Frame()
	m.s.chat.lastScrollY = ui.Untrack(m.sc.Y)
	m.s.chat.lastScrollMaxY = ui.Untrack(m.sc.MaxY)
}

func (m *chatAutoFollowMachine) ScrollUp(rt *rapid.T) {
	curMax := ui.Untrack(m.sc.MaxY)
	if curMax <= 20 {
		return
	}
	targetY := float32(rapid.IntRange(0, int(curMax)-10).Draw(rt, "upY"))
	if targetY >= m.s.chat.lastScrollY-2 {
		m.sc.ScrollTo(0, curMax)
		m.tt.Frame()
		m.s.chat.lastScrollY = ui.Untrack(m.sc.Y)
		targetY = max(float32(0), m.s.chat.lastScrollY-float32(rapid.IntRange(5, 80).Draw(rt, "deltaUp")))
	}
	m.sc.ScrollTo(0, targetY)
	m.tt.Frame()
	m.s.chatTrackScroll(m.streaming, ui.Untrack(m.sc.Y), ui.Untrack(m.sc.MaxY))
	if m.s.chat.autoFollow {
		rt.Fatalf("upward scroll to %.1f (max %.1f) failed to disengage autoFollow", targetY, curMax)
	}
	if !m.s.chat.followSettleUntil.IsZero() {
		rt.Fatalf("upward scroll failed to clear followSettleUntil")
	}
}

func (m *chatAutoFollowMachine) ScrollToBottom(rt *rapid.T) {
	curMax := ui.Untrack(m.sc.MaxY)
	wasBelow := m.s.chat.lastScrollY < curMax-2
	m.sc.ScrollTo(0, curMax)
	m.tt.Frame()
	m.s.chatTrackScroll(m.streaming, ui.Untrack(m.sc.Y), ui.Untrack(m.sc.MaxY))
	if m.streaming && wasBelow && !m.s.chat.autoFollow {
		rt.Fatalf("scrolling back to bottom while streaming failed to re-enable autoFollow")
	}
}

func (m *chatAutoFollowMachine) StreamSnapshot(rt *rapid.T) {
	wasActiveStreaming := m.s.chat.streamingMsgID != "" && m.s.chat.streamingSessionID == m.s.chat.activeSessionID
	wasAutoFollow := m.s.chat.autoFollow
	m.streaming = true
	m.seq++
	m.contentH += float32(rapid.IntRange(20, 80).Draw(rt, "growH"))
	m.heightSig.Set(m.contentH)
	m.tt.Frame()
	m.s.applyChatSnapshot(core.ChatSnapshot{
		Seq: m.seq,
		Sessions: []core.ChatSession{
			{ID: "s-1", Messages: []core.ChatMessage{{ID: "m-1", Role: "assistant", Status: core.ChatStatusStreaming}}},
			{ID: "s-2", Messages: []core.ChatMessage{{ID: "m-1", Role: "assistant", Status: core.ChatStatusStreaming}}},
			{ID: "s-3", Messages: []core.ChatMessage{{ID: "m-1", Role: "assistant", Status: core.ChatStatusStreaming}}},
		},
		StreamingSessionID: m.sessionID,
		StreamingMessageID: "m-1",
	})
	if wasActiveStreaming && !wasAutoFollow && m.s.chat.autoFollow {
		rt.Fatalf("applyChatSnapshot re-enabled autoFollow while already streaming and disengaged")
	}
}

func (m *chatAutoFollowMachine) SwitchSession(rt *rapid.T) {
	next := rapid.SampledFrom([]string{"s-1", "s-2", "s-3"}).Draw(rt, "nextSess")
	changed := next != m.s.chat.lastTrackSessionID
	m.sessionID = next
	m.s.chat.activeSessionID = next
	staleSettle := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if changed {
		m.s.chat.followSettleUntil = staleSettle
		m.s.chat.lastScrollY = 123
		m.s.chat.lastScrollMaxY = 456
	}
	savedScroll := m.s.chat.scroll
	m.s.chat.scroll = ui.NewScrollState()
	stageTT := renderThemed(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			m.s.chatMessagesStage()
		})
	}, 420, 320)
	stageTT.Frame()
	stageTT.Close()
	if changed {
		if m.s.chat.lastTrackSessionID != next || m.s.chat.lastScrollY != 0 || m.s.chat.lastScrollMaxY != 0 || m.s.chat.followSettleUntil.Equal(staleSettle) {
			rt.Fatalf("session switch failed to reset scroll/settle fields: track=%q y=%.1f maxY=%.1f settle=%v",
				m.s.chat.lastTrackSessionID, m.s.chat.lastScrollY, m.s.chat.lastScrollMaxY, m.s.chat.followSettleUntil)
		}
		if !m.s.chat.autoFollow && !m.s.chat.followSettleUntil.IsZero() {
			rt.Fatalf("session switch with disengaged autoFollow kept non-zero settle=%v", m.s.chat.followSettleUntil)
		}
	}
	m.s.chat.scroll = savedScroll
	m.s.chat.lastScrollY = ui.Untrack(m.sc.Y)
	m.s.chat.lastScrollMaxY = ui.Untrack(m.sc.MaxY)
}

func (m *chatAutoFollowMachine) Check(rt *rapid.T) {
	if !m.s.chat.autoFollow && !m.s.chat.followSettleUntil.IsZero() {
		if m.s.chat.lastTrackSessionID == m.s.chat.activeSessionID && m.s.chat.lastScrollY < m.s.chat.lastScrollMaxY-1 {
			rt.Fatalf("disengaged autoFollow retained followSettleUntil=%v", m.s.chat.followSettleUntil)
		}
	}
}

func TestPropChatAutoFollowUpwardScrollDisengageStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &chatAutoFollowMachine{}
		m.init(rt)
		defer m.tt.Close()
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

type notifTimerMachine struct {
	s        *viewState
	now      time.Time
	prevElap map[string]time.Duration
}

func (m *notifTimerMachine) init(_ *rapid.T) {
	m.s = readyState("overview")
	m.now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m.prevElap = map[string]time.Duration{}
}

func (m *notifTimerMachine) Push(rt *rapid.T) {
	kind := rapid.SampledFrom([]design.StateKind{design.StateSuccess, design.StateInfo, design.StateWarning, design.StateDanger}).Draw(rt, "kind")
	needsDec := rapid.Bool().Draw(rt, "needsDec")
	customMs := rapid.SampledFrom([]int{0, 1000, 3000, 6000}).Draw(rt, "customMs")
	m.s.pushNotification(studioNotification{
		Title:            "Notice",
		Kind:             kind,
		NeedsDecision:    needsDec,
		CreatedAt:        m.now,
		AutoDismissAfter: time.Duration(customMs) * time.Millisecond,
	})
}

func (m *notifTimerMachine) Advance(rt *rapid.T) {
	dtMs := rapid.IntRange(0, 8000).Draw(rt, "dtMs")
	paused := rapid.Bool().Draw(rt, "paused")
	maxVis := rapid.IntRange(1, 3).Draw(rt, "maxVis")
	m.now = m.now.Add(time.Duration(dtMs) * time.Millisecond)

	nc := m.s.notifications()
	screenBefore := nc.screenItems()
	visBefore := screenBefore
	var hidBefore []*studioNotification
	if len(visBefore) > maxVis {
		hidBefore, visBefore = visBefore[maxVis:], visBefore[:maxVis]
	}
	hidSnap := map[string]time.Duration{}
	for _, it := range hidBefore {
		if it.screenLastTick.IsZero() {
			hidSnap[it.ID] = it.screenElapsed
		}
	}

	nextWake := nc.advanceScreenTimers(m.now, maxVis, paused)

	screenAfter := nc.screenItems()
	stillHidden := map[string]bool{}
	if len(screenAfter) > maxVis {
		for _, it := range screenAfter[maxVis:] {
			stillHidden[it.ID] = true
		}
	}
	for _, it := range hidBefore {
		if prev, ok := hidSnap[it.ID]; ok && it.screenElapsed != prev {
			rt.Fatalf("hidden notification %s accumulated elapsed off-screen: %v -> %v", it.ID, prev, it.screenElapsed)
		}
		if stillHidden[it.ID] && !it.screenLastTick.IsZero() {
			rt.Fatalf("still-hidden notification %s kept non-zero screenLastTick", it.ID)
		}
	}

	if paused {
		if nextWake != 0 {
			rt.Fatalf("paused advance returned nextWake=%v, want 0", nextWake)
		}
		for _, it := range visBefore {
			if !it.VisibleOnScreen {
				rt.Fatalf("visible notification %s expired while paused", it.ID)
			}
			if rem := it.screenDuration() - it.screenElapsed; rem <= 0 {
				rt.Fatalf("paused visible notification %s has non-positive remaining %v", it.ID, rem)
			}
		}
	} else {
		remItems := nc.screenItems()
		if len(remItems) > maxVis {
			remItems = remItems[:maxVis]
		}
		var wantWake time.Duration
		for _, it := range remItems {
			rem := it.screenDuration() - it.screenElapsed
			if rem > 0 && (wantWake == 0 || rem < wantWake) {
				wantWake = rem
			}
		}
		if nextWake != wantWake {
			rt.Fatalf("nextWake=%v want=%v (remaining=%d)", nextWake, wantWake, len(remItems))
		}
	}

	for _, it := range nc.items {
		if prev, ok := m.prevElap[it.ID]; ok && !paused && it.screenElapsed < prev {
			rt.Fatalf("screenElapsed regressed for %s: %v -> %v", it.ID, prev, it.screenElapsed)
		}
		m.prevElap[it.ID] = it.screenElapsed
	}
}

func (m *notifTimerMachine) Dismiss(rt *rapid.T) {
	items := m.s.notifications().items
	if len(items) == 0 {
		return
	}
	idx := rapid.IntRange(0, len(items)-1).Draw(rt, "dismissIdx")
	m.s.dismissNotification(items[idx].ID)
}

func (m *notifTimerMachine) Clear(rt *rapid.T) {
	screenOnly := rapid.Bool().Draw(rt, "screenOnly")
	m.s.clearNotifications(screenOnly)
}

func (m *notifTimerMachine) Check(rt *rapid.T) {
	for _, it := range m.s.notifications().items {
		if it.screenElapsed < 0 {
			rt.Fatalf("negative screenElapsed %v for %s", it.screenElapsed, it.ID)
		}
		if it.screenDuration() <= 0 {
			rt.Fatalf("non-positive screenDuration %v for %s", it.screenDuration(), it.ID)
		}
	}
}

func TestPropNotificationScreenTimerStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &notifTimerMachine{}
		m.init(rt)
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

func TestPropLogTailCacheConcurrencyAndNodeSnapshotReconciliation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("models")
		updates := make(chan func(), 32)
		s.updateWindow = func(fn func()) { updates <- fn }
		key := rapid.SampledFrom([]string{"k1", "k2", "k3"}).Draw(rt, "key")
		wantErr := rapid.Bool().Draw(rt, "wantErr")
		nCallers := rapid.IntRange(2, 6).Draw(rt, "nCallers")

		var calls atomic.Int32
		var syncViolations atomic.Int32
		gate := make(chan struct{})
		readFn := func() (string, error) {
			calls.Add(1)
			<-gate
			if wantErr {
				return "", errors.New("tail_err")
			}
			return "tail-line-" + key, nil
		}

		var wg sync.WaitGroup
		for range nCallers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, loaded := s.cachedLogTail(key, readFn)
				if loaded {
					syncViolations.Add(1)
				}
			}()
		}
		wg.Wait()
		close(gate)
		select {
		case fn := <-updates:
			fn()
		case <-time.After(2 * time.Second):
			rt.Fatalf("timed out waiting for async log tail update")
		}
		if syncViolations.Load() != 0 {
			rt.Fatalf("cachedLogTail loaded synchronously on %d callers", syncViolations.Load())
		}
		if calls.Load() != 1 {
			rt.Fatalf("cachedLogTail single-flight violated: read called %d times, want 1", calls.Load())
		}
		if loadedTail, ok := s.peekLoadedLogTail(key); !ok || (!wantErr && loadedTail != "tail-line-"+key) {
			rt.Fatalf("peekLoadedLogTail(%q)=(%q,%v) wantErr=%v", key, loadedTail, ok, wantErr)
		}

		nodeIDs := rapid.SliceOfDistinct(rapid.SampledFrom([]string{"node-a", "node-b", "node-c"}), func(x string) string { return x }).Draw(rt, "nodeIDs")
		snaps := make([]core.NodeSnapshot, len(nodeIDs))
		present := map[string]bool{}
		for i, id := range nodeIDs {
			snaps[i] = core.NodeSnapshot{Record: core.NodeRecord{NodeID: id}}
			present[id] = true
		}
		activeID := rapid.SampledFrom([]string{"", core.LocalNodeID, "node-a", "node-b", "node-z"}).Draw(rt, "activeID")
		rs := readyState("models")
		canonicalActive := core.CanonicalNodeID(activeID)
		rs.nodes.activeID = activeID
		gen := rs.runtimeRead.guard.Switch(canonicalActive)
		wantRemoved := canonicalActive != core.LocalNodeID && !present[canonicalActive]
		rs.applyNodeStateSnapshot(nodeStateSnapshot{
			valid:         true,
			hasNodeState:  true,
			selectionNode: canonicalActive,
			selectionGen:  gen,
			activeID:      canonicalActive,
			snapshots:     snaps,
		})
		if wantRemoved && rs.nodes.activeID != core.LocalNodeID {
			rt.Fatalf("expected fallback to local node when %q removed, got %q", activeID, rs.nodes.activeID)
		}
		if !wantRemoved && rs.nodes.activeID != canonicalActive {
			rt.Fatalf("active node changed unexpectedly: got %q want %q", rs.nodes.activeID, canonicalActive)
		}

		evKinds := []core.Event{
			{Type: "node.pairing_requested"},
			{Type: "remote_report.imported"},
			{Type: "node.job.updated", Data: json.RawMessage(`{"state":"done"}`)},
			{Type: "node.job.updated", Data: json.RawMessage(`{"state":"running"}`)},
			{Type: "node.status"},
			{Type: "other.event"},
		}
		events := rapid.SliceOfN(rapid.SampledFrom(evKinds), 0, 10).Draw(rt, "events")
		perm := rapid.Permutation(events).Draw(rt, "perm")
		a1, a2, a3, a4 := nodeEventsPlan(events)
		b1, b2, b3, b4 := nodeEventsPlan(perm)
		if a1 != b1 || a2 != b2 || a3 != b3 || a4 != b4 {
			rt.Fatalf("nodeEventsPlan not permutation-invariant: (%v,%v,%v,%v) vs (%v,%v,%v,%v)", a1, a2, a3, a4, b1, b2, b3, b4)
		}
	})
}
