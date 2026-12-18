package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"time"
)

const (
	liveProgressInterval      = 50 * time.Millisecond
	fallbackDiscoveryInterval = 25 * time.Millisecond
	fallbackTailInterval      = 200 * time.Millisecond
	fallbackStreamedInterval  = 3 * time.Second
)

func lightweightRunProgress(p *RunProgress) RunProgress {
	if p == nil {
		return RunProgress{}
	}
	out := RunProgress{
		Phase:         cloneValPtr(p.Phase),
		Total:         cloneValPtr(p.Total),
		Done:          p.Done,
		CurrentCaseId: cloneValPtr(p.CurrentCaseId),
		LastSeq:       p.LastSeq,
	}
	if len(p.Cases) > 0 {
		out.Cases = make([]CaseProgress, len(p.Cases))
		for i, c := range p.Cases {
			c.Prompt = nil
			c.ReferenceAnswer = nil
			c.Response = nil
			out.Cases[i] = c
		}
	}
	return out
}

func readDirNames(root string) map[string]bool {
	out := map[string]bool{}
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			out[entry.Name()] = true
		}
	}
	return out
}

func discoverBatchSubRun(candidate string) (evidence.Run, bool) {
	batchPath := filepath.Join(candidate, "batch.json")
	if _, err := os.Lstat(batchPath); err != nil {
		return evidence.Run{}, false
	}
	if _, err := evidence.ReadRegularJSONObject(batchPath); err != nil {
		return evidence.Run{}, false
	}
	subEntries, err := os.ReadDir(filepath.Join(candidate, "runs"))
	if err != nil {
		return evidence.Run{}, false
	}
	for _, sub := range subEntries {
		if !sub.IsDir() {
			continue
		}
		if run, err := evidence.ReadRun(filepath.Join(candidate, "runs", sub.Name()), candidate); err == nil {
			return run, true
		}
	}
	return evidence.Run{}, false
}

func discoverNewRunOutsideLock(root string, beforeNames map[string]bool) (evidence.Run, bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return evidence.Run{}, false
	}
	for _, entry := range entries {
		if beforeNames[entry.Name()] || !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(root, entry.Name())
		if run, err := evidence.ReadRun(candidate, ""); err == nil {
			return run, true
		}
		if run, ok := discoverBatchSubRun(candidate); ok {
			return run, true
		}
	}
	return evidence.Run{}, false
}

func recordFromRawRow(raw json.RawMessage) (evidence.Record, bool) {
	var rec evidence.Record
	if len(raw) == 0 || json.Unmarshal(raw, &rec) != nil || rec.Seq <= 0 {
		return evidence.Record{}, false
	}
	rec.Raw = append(json.RawMessage(nil), raw...)
	return rec, true
}

type liveRunMonitor struct {
	s               *Service
	t               *runEntry
	cancel          context.CancelFunc
	inbox           *liveEventInbox
	beforeNames     map[string]bool
	curInterval     time.Duration
	ticker          *time.Ticker
	flushTimer      *time.Timer
	flushCh         <-chan time.Time
	agg             *aggregate
	ec, mc          evidence.Cursor
	lastEventSeq    int64
	lastMemSeq      int64
	streamedEvents  bool
	streamedMemory  bool
	pending         bool
	tailErr         error
	lastProgress    time.Time
	lastResources   time.Time
	resourcePending []ResourceSample
}

func newLiveRunMonitor(s *Service, t *runEntry, cancel context.CancelFunc, inbox *liveEventInbox) *liveRunMonitor {
	return &liveRunMonitor{
		s:           s,
		t:           t,
		cancel:      cancel,
		inbox:       inbox,
		beforeNames: readDirNames(t.root),
		curInterval: fallbackDiscoveryInterval,
		ticker:      time.NewTicker(fallbackDiscoveryInterval),
	}
}

func (m *liveRunMonitor) close() {
	m.ticker.Stop()
	if m.flushTimer != nil {
		m.flushTimer.Stop()
	}
}

func (m *liveRunMonitor) bindRun(runPath, runID string, inputs json.RawMessage) {
	if m.agg != nil {
		return
	}
	m.agg = newAggregate(inputs)
	m.s.mu.Lock()
	m.t.Task.RunPath, m.t.Task.RunId = ptr(runPath), ptr(runID)
	if m.t.Task.State != "cancelling" {
		m.t.Task.State = "running"
	}
	m.t.Progress = clone(&m.agg.Progress)
	m.s.state(m.t)
	m.s.mu.Unlock()
	if m.curInterval != fallbackTailInterval {
		m.curInterval = fallbackTailInterval
		m.ticker.Reset(m.curInterval)
	}
}

func (m *liveRunMonitor) ensureRunBound() {
	if m.agg != nil {
		return
	}
	if newRun, ok := discoverNewRunOutsideLock(m.t.root, m.beforeNames); ok {
		m.bindRun(newRun.Path, newRun.ID, newRun.Inputs)
	}
}

func (m *liveRunMonitor) applyResourceMap(seq int64, row object) {
	prevPhase := str(m.agg.Progress.Phase)
	pts := m.agg.resourceMap(seq, row)
	if str(m.agg.Progress.Phase) != prevPhase {
		m.pending = true
	}
	if len(pts) == 0 {
		return
	}
	m.s.mu.Lock()
	m.t.Resources = appendResources(m.t.Resources, pts)
	m.s.mu.Unlock()
	m.resourcePending = appendResources(m.resourcePending, pts)
}

func (m *liveRunMonitor) applyResourceRows(rows []evidence.Record) {
	prevPhase := str(m.agg.Progress.Phase)
	pts := m.agg.resources(rows)
	if str(m.agg.Progress.Phase) != prevPhase {
		m.pending = true
	}
	if len(pts) == 0 {
		return
	}
	m.s.mu.Lock()
	m.t.Resources = appendResources(m.t.Resources, pts)
	m.s.mu.Unlock()
	m.resourcePending = appendResources(m.resourcePending, pts)
}

func (m *liveRunMonitor) scheduleDeferredFlush() {
	wait := max(liveProgressInterval-time.Since(m.lastProgress), time.Millisecond)
	if m.flushTimer == nil {
		m.flushTimer = time.NewTimer(wait)
	} else {
		m.flushTimer.Reset(wait)
	}
	m.flushCh = m.flushTimer.C
}

func (m *liveRunMonitor) shouldPublishProgress(force bool) bool {
	if !m.pending {
		return false
	}
	if force || m.lastProgress.IsZero() || time.Since(m.lastProgress) >= liveProgressInterval {
		m.pending = false
		m.lastProgress = time.Now()
		if m.flushTimer != nil {
			m.flushTimer.Stop()
			m.flushCh = nil
		}
		return true
	}
	if m.flushCh == nil {
		m.scheduleDeferredFlush()
	}
	return false
}

func (m *liveRunMonitor) takePendingResources(force bool) []ResourceSample {
	if len(m.resourcePending) == 0 {
		return nil
	}
	if !force && !m.lastResources.IsZero() && time.Since(m.lastResources) < time.Second {
		return nil
	}
	out := m.resourcePending
	m.resourcePending = nil
	m.lastResources = time.Now()
	return out
}

func (m *liveRunMonitor) flushUpdates(force bool) {
	if m.agg == nil {
		return
	}
	progSnap := clone(&m.agg.Progress)
	publishProg := m.shouldPublishProgress(force)
	publishRes := m.takePendingResources(force)
	m.s.mu.Lock()
	m.t.Progress = progSnap
	taskID, runID := m.t.Task.TaskId, cloneValPtr(m.t.Task.RunId)
	m.s.mu.Unlock()
	if publishProg {
		_ = m.s.Bus.Publish("run.progress", map[string]any{"task_id": taskID, "run_id": runID, "progress": lightweightRunProgress(progSnap)})
	}
	if len(publishRes) > 0 {
		_ = m.s.Bus.Publish("run.resources", map[string]any{"task_id": taskID, "points": publishRes})
	}
}

func (m *liveRunMonitor) handleRunCreated(ev liveInboxEvent) {
	if m.agg != nil || ev.RunPath == "" {
		return
	}
	if run, err := evidence.ReadRun(ev.RunPath, ""); err == nil {
		m.bindRun(ev.RunPath, cmp.Or(ev.RunID, run.ID), run.Inputs)
	}
}

func (m *liveRunMonitor) maybeSlowStreamedTicker() {
	if m.streamedEvents && m.streamedMemory && m.curInterval != fallbackStreamedInterval {
		m.curInterval = fallbackStreamedInterval
		m.ticker.Reset(m.curInterval)
	}
}

func (m *liveRunMonitor) handleTrialEvent(ev liveInboxEvent) {
	m.ensureRunBound()
	if m.agg == nil {
		return
	}
	if ev.rowMap != nil {
		var seq int64
		if s := integer(ev.rowMap["seq"]); s != nil {
			seq = *s
		}
		phase := str(text(ev.rowMap["phase"]))
		evType := str(text(ev.rowMap["event_type"]))
		if seq > 0 {
			if seq > m.lastEventSeq {
				m.lastEventSeq, m.streamedEvents, m.pending = seq, true, true
				m.maybeSlowStreamedTicker()
				m.agg.eventMap(seq, phase, evType, ev.rowMap)
			}
			return
		}
		if evType == "content" || evType == "reasoning" {
			m.pending = true
			m.agg.eventMap(0, phase, evType, ev.rowMap)
		}
		return
	}
	if rec, ok := recordFromRawRow(ev.Row); ok && rec.Seq > m.lastEventSeq {
		m.lastEventSeq, m.streamedEvents, m.pending = rec.Seq, true, true
		m.maybeSlowStreamedTicker()
		m.agg.events([]evidence.Record{rec})
	}
}

func (m *liveRunMonitor) handleMemorySample(ev liveInboxEvent) {
	m.ensureRunBound()
	if m.agg == nil {
		return
	}
	if ev.rowMap != nil {
		var seq int64
		if s := integer(ev.rowMap["seq"]); s != nil {
			seq = *s
		}
		if seq > m.lastMemSeq {
			m.lastMemSeq, m.streamedMemory = seq, true
			m.maybeSlowStreamedTicker()
			m.applyResourceMap(seq, ev.rowMap)
		}
		return
	}
	if rec, ok := recordFromRawRow(ev.Row); ok && rec.Seq > m.lastMemSeq {
		m.lastMemSeq, m.streamedMemory = rec.Seq, true
		m.maybeSlowStreamedTicker()
		m.applyResourceRows([]evidence.Record{rec})
	}
}

func (m *liveRunMonitor) processLive(force bool) {
	evs := m.inbox.drain()
	if len(evs) == 0 && !force {
		return
	}
	for _, ev := range evs {
		switch ev.Kind {
		case inferyard.LiveEventRunCreated:
			m.handleRunCreated(ev)
		case inferyard.LiveEventTrialEvent:
			m.handleTrialEvent(ev)
		case inferyard.LiveEventMemorySample:
			m.handleMemorySample(ev)
		}
	}
	m.flushUpdates(force)
}

func (m *liveRunMonitor) tailRows(dir, name string, cursor *evidence.Cursor, lastSeq *int64) ([]evidence.Record, bool) {
	rows, c, e := evidence.Tail(filepath.Join(dir, name), *cursor)
	if os.IsNotExist(e) {
		rows, c, e = evidence.TailLog(dir, name, *cursor)
	}
	if e != nil && !os.IsNotExist(e) {
		m.tailErr = e
		m.cancel()
		return nil, false
	}
	*cursor = c
	filtered := rows[:0]
	for _, r := range rows {
		if r.Seq > *lastSeq {
			*lastSeq = r.Seq
			filtered = append(filtered, r)
		}
	}
	return filtered, true
}

func (m *liveRunMonitor) pollFallback(force bool) {
	m.ensureRunBound()
	if m.agg == nil {
		return
	}
	m.s.mu.Lock()
	path := str(m.t.Task.RunPath)
	m.s.mu.Unlock()
	if path == "" {
		return
	}
	if !m.streamedEvents {
		rows, ok := m.tailRows(path, "events.jsonl", &m.ec, &m.lastEventSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			m.agg.events(rows)
			m.pending = true
		}
	}
	if !m.streamedMemory {
		rows, ok := m.tailRows(path, "memory.jsonl", &m.mc, &m.lastMemSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			m.applyResourceRows(rows)
		}
	}
	m.flushUpdates(force)
}

func (m *liveRunMonitor) waitForDone(ctx context.Context, done <-chan runExecResult, exclusivity *runExclusivityTracker) runExecResult {
	for {
		select {
		case <-m.inbox.wake:
			m.processLive(false)
		case <-m.flushCh:
			m.flushCh = nil
			m.flushUpdates(true)
		case <-m.ticker.C:
			m.processLive(false)
			if m.agg == nil || !m.streamedEvents || !m.streamedMemory {
				m.pollFallback(false)
			}
			exclusivity.poll(ctx, m.t)
		case outcome := <-done:
			m.processLive(false)
			m.pollFallback(true)
			m.flushUpdates(true)
			return outcome
		}
	}
}

func (s *Service) attachRunCancel(t *runEntry, cancel context.CancelFunc) {
	s.mu.Lock()
	t.cancel = cancel
	if t.Task.State == "cancelling" {
		cancel()
	}
	s.mu.Unlock()
}

func (s *Service) setRunCommandActive(t *runEntry, active bool) {
	s.mu.Lock()
	t.commandActive = active
	s.mu.Unlock()
}

func (s *Service) executeStandardRun(t *runEntry) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.attachRunCancel(t, cancel)
	if t.local != nil {
		defer s.cleanupCancelledCandidate(ctx, t)
		if failure := s.prepareCandidateRun(ctx, t); failure != nil {
			s.cleanupManagedRunDirs(t)
			s.finishCandidatePreparation(t, ctx, failure)
			return
		}
	}

	inbox := newLiveEventInbox()
	emitter := newInboxLiveEmitter(inbox)
	mon := newLiveRunMonitor(s, t, cancel, inbox)
	defer mon.close()

	exclusivity := s.startRunExclusivity(ctx, t)
	s.setRunCommandActive(t, true)
	done := make(chan runExecResult, 1)
	go func() {
		done <- s.executeRunInProcess(ctx, t, emitter)
	}()

	outcome := mon.waitForDone(ctx, done, exclusivity)
	exclusivity.finish(t)
	if t.local != nil {
		s.cleanupManagedRunDirs(t)
	}
	s.finalizeStandardRun(ctx, t, mon.agg, mon.tailErr, outcome)
}
