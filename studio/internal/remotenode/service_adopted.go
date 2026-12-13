package remotenode

import (
	"context"
	"strings"
	"time"

	"inferyard/studio/internal/remote"
)

func (m *ServiceManager) ensureAdoptedWatchers(records []ServiceRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for _, rec := range records {
		if (rec.Status != "starting" && rec.Status != "running") || m.managed[rec.ServiceID] != nil || m.adopted[rec.ServiceID] != nil {
			continue
		}
		watchCtx, cancel := context.WithCancel(context.Background())
		m.adopted[rec.ServiceID] = cancel
		m.probeWG.Add(1)
		go func(r ServiceRecord) {
			defer m.probeWG.Done()
			defer m.removeAdoptedWatcher(r.ServiceID)
			m.watchAdoptedService(watchCtx, r)
		}(rec)
	}
}

func (m *ServiceManager) removeAdoptedWatcher(serviceID string) {
	m.mu.Lock()
	delete(m.adopted, serviceID)
	m.mu.Unlock()
}

func remainingAdoptedReadyTimeout(rec ServiceRecord) time.Duration {
	total := defaultReadyTimeout
	if rec.ReadyTimeout > 0 {
		total = time.Duration(rec.ReadyTimeout * float64(time.Second))
	}
	if rec.StartedAt == "" {
		return max(50*time.Millisecond, total)
	}
	startedAt, err := time.Parse(time.RFC3339Nano, rec.StartedAt)
	if err != nil {
		startedAt, err = time.Parse(time.RFC3339, rec.StartedAt)
	}
	if err != nil {
		return max(50*time.Millisecond, total)
	}
	elapsed := max(time.Duration(0), time.Since(startedAt))
	return max(50*time.Millisecond, total-elapsed)
}

func adoptedPreloadFailureError(reason string) (string, bool) {
	detail, ok := strings.CutPrefix(reason, preloadFailureReasonPrefix)
	if !ok {
		return "", false
	}
	cleaned := sanitizeDiagnosticLine("model_preload_failed: "+detail, 512)
	if cleaned == "" {
		cleaned = "model_preload_failed"
	}
	return cleaned, true
}

func (m *ServiceManager) watchAdoptedService(ctx context.Context, rec ServiceRecord) {
	isAlive := func() bool { return m.receipts.isLiveIdentity(rec.PID, rec.StartTicks) }
	if rec.Status == "starting" {
		rem := remainingAdoptedReadyTimeout(rec)
		ready, served, reason := waitForServiceReady(ctx, rec.Port, isAlive, rem, defaultProbeInterval)
		if ctx.Err() != nil {
			return
		}
		if !ready {
			timedOut := reason == "timeout"
			preloadErr, preloadFailed := adoptedPreloadFailureError(reason)
			if timedOut || preloadFailed {
				_ = m.receipts.terminateVerifiedProcess(context.Background(), rec.PID, rec.StartTicks, 2*time.Second)
			}
			m.markAdoptedExited(rec.ServiceID, timedOut, preloadErr)
			return
		}
		m.markAdoptedRunning(ctx, rec.ServiceID, served)
	}
	m.sampleAdoptedRunningLoop(ctx, rec, isAlive)
}

func (m *ServiceManager) sampleAdoptedRunningLoop(ctx context.Context, rec ServiceRecord, isAlive func() bool) {
	var lastPushed *int64
	if rec.MemoryBytes != nil {
		v := *rec.MemoryBytes
		lastPushed = &v
	}
	for sleepWithContext(ctx, defaultMemoryInterval) {
		if !isAlive() {
			m.markAdoptedExited(rec.ServiceID, false, "")
			return
		}
		m.refreshAdoptedSample(ctx, rec.ServiceID, &lastPushed)
	}
}

func (m *ServiceManager) refreshAdoptedSample(ctx context.Context, serviceID string, lastPushed **int64) {
	path, cur, err := m.receipts.readServiceReceipt(serviceID)
	if err != nil || cur.Status != "running" {
		return
	}
	changed := false
	if cur.ServedModel == "" {
		if served := probeServedModelOnce(ctx, cur.Port, memoryCmdTimeout); served != "" {
			cur.ServedModel = served
			changed = true
		}
	}
	if mem := sampleServiceTreeMemoryBytes(ctx, m.receipts.ops, cur.PID, cur.StartTicks, true); mem != nil {
		v := *mem
		cur.MemoryBytes = &v
		if *lastPushed == nil || absInt64(v-**lastPushed) >= memoryDeltaThreshold {
			pushed := v
			*lastPushed = &pushed
			changed = true
		}
	}
	if changed && writeAtomicPrivateJSON(path, cur) == nil {
		m.emitServiceEvent(remote.EventServiceUpdated, cur)
	}
}

func (m *ServiceManager) markAdoptedRunning(ctx context.Context, serviceID, served string) {
	path, rec, err := m.receipts.readServiceReceipt(serviceID)
	if err != nil || rec.Status != "starting" {
		return
	}
	rec.Status, rec.State = "running", "running"
	if served != "" {
		rec.ServedModel = served
	}
	if mem := sampleServiceTreeMemoryBytes(ctx, m.receipts.ops, rec.PID, rec.StartTicks, true); mem != nil {
		rec.MemoryBytes = mem
	}
	if writeAtomicPrivateJSON(path, rec) == nil {
		m.emitServiceEvent(remote.EventServiceUpdated, rec)
	}
}

func (m *ServiceManager) markAdoptedExited(serviceID string, timedOut bool, failureErr string) {
	path, rec, err := m.receipts.readServiceReceipt(serviceID)
	if err != nil || rec.Status == "stopped" || rec.Status == "exited" {
		return
	}
	wasRunning := rec.Status == "running"
	now := time.Now().UTC().Format(time.RFC3339)
	rec.Status, rec.State, rec.Crashed = "exited", "exited", true
	rec.FinishedAt = &now
	if timedOut {
		rec.Error = "startup_timeout"
	} else if failureErr != "" {
		rec.Error = failureErr
	} else if rec.Error == "" {
		if wasRunning {
			rec.Error = "engine_exited"
		} else {
			rec.Error = "engine_start_failed"
		}
	}
	rec.LogTail = sanitizedLogTail(rec.LogPath, 8)
	if writeAtomicPrivateJSON(path, rec) == nil {
		m.emitServiceEvent(remote.EventServiceExited, rec)
	}
}
