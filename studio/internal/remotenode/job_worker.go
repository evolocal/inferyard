package remotenode

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"inferyard/studio/internal/remote"
)

func (m *JobManager) runQueueLoop(doneCh chan struct{}) {
	defer close(doneCh)
	for {
		entry := m.popNextJob()
		if entry == nil {
			return
		}
		m.executeSingleJob(entry)
	}
}

func (m *JobManager) popNextJob() *activeJobEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.queue) > 0 {
		entry := m.queue[0]
		m.queue = m.queue[1:]
		if m.closed {
			m.finishEntryLocked(entry)
			continue
		}
		entry.mu.Lock()
		cancelled := entry.cancelled
		if !cancelled {
			entry.started = true
		}
		entry.mu.Unlock()
		if cancelled {
			m.finishEntryLocked(entry)
			continue
		}
		return entry
	}
	m.running = false
	return nil
}

func (m *JobManager) finishEntryLocked(entry *activeJobEntry) {
	delete(m.active, entry.jobID)
	select {
	case <-entry.done:
	default:
		close(entry.done)
	}
}

func (m *JobManager) executeSingleJob(entry *activeJobEntry) {
	defer func() {
		m.mu.Lock()
		m.finishEntryLocked(entry)
		m.mu.Unlock()
	}()

	jobCtx, cancel := context.WithCancel(context.Background())
	entry.mu.Lock()
	entry.cancel = cancel
	alreadyCancelled := entry.cancelled
	entry.mu.Unlock()
	defer cancel()

	if alreadyCancelled || m.isJobCancelRequested(entry.jobID) {
		m.ensureTerminalJobState(entry.jobID, true, "job cancelled before start")
		return
	}
	jobDir := filepath.Join(m.stateDir, jobsDirName, entry.jobID)
	m.runJobInProcess(jobCtx, jobDir, entry)
	m.ensureTerminalJobState(entry.jobID, jobCtx.Err() != nil, "")
}

func (m *JobManager) runJobInProcess(ctx context.Context, jobDir string, entry *activeJobEntry) {
	rec := m.readNormalizedJob(entry.jobID)
	if rec == nil {
		rec = map[string]any{"job_id": entry.jobID, "task_id": entry.jobID}
	}
	action := strings.ToLower(strings.TrimSpace(stringField(entry.params, "action")))
	switch action {
	case "candidate_run":
		m.runCandidateJob(ctx, jobDir, entry.params, rec)
	case "context_speed":
		m.runContextSpeedJob(ctx, jobDir, entry.params, rec)
	default:
		m.runStandardJob(ctx, jobDir, entry.params, rec)
	}
}

func (m *JobManager) ensureTerminalJobState(jobID string, cancelled bool, errMsg string) {
	rec := m.readNormalizedJob(jobID)
	if rec == nil || !isActiveJobState(normalizedJobState(rec)) {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if cancelled {
		rec["state"] = "cancelled"
		rec["status"] = "cancelled"
		rec["code"] = 130
	} else {
		rec["state"] = "failed"
		rec["status"] = "failed"
		rec["code"] = 4
		msg := strings.TrimSpace(errMsg)
		if msg == "" {
			msg = "job worker exited unexpectedly"
		}
		rec["error"] = map[string]any{
			"code":        "job_failed",
			"message":     msg,
			"limitations": []string{},
		}
	}
	rec["finished_at"] = now
	_ = m.saveJobRecord(jobID, rec)
	m.emitJobEvent(remote.EventJobUpdated, rec)
}
