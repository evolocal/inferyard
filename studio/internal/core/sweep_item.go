package core

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const sweepShutdownStopTimeout = 6 * time.Second

type sweepItemOutcome int

const (
	sweepItemNext sweepItemOutcome = iota
	sweepItemCancelled
	sweepItemAbort
)

func failSweepItem(it *SweepItem, apiErr *ApiError) {
	it.Status, it.Error, it.FinishedAt = SweepItemFailed, apiErr, now()
}

func redactLogTail(lines []string) []string {
	return extractCleanTailLines(strings.Join(lines, "\n"), len(lines))
}

func upgradeExclusivity(current, next string) string {
	if next == "" {
		return current
	}
	if current == "" {
		return next
	}
	return mergeExclusivityStatus(current, next)
}

func (s *Service) persistSweepItem(rec *SweepRecord, it *SweepItem) bool {
	if apiErr := s.saveSweepItem(rec, it); apiErr != nil {
		log.Printf("sweep %s: save item %d failed: %s", rec.ID, it.Index, apiErr.Code)
		return false
	}
	payload := map[string]any{"id": rec.ID, "state": rec.State}
	if label := sweepNotificationLabel(rec); label != "" {
		payload["label"] = label
	}
	_ = s.Bus.Publish("sweep.updated", payload)
	return true
}

func (s *Service) persistItemOutcome(rec *SweepRecord, it *SweepItem, outcome sweepItemOutcome) sweepItemOutcome {
	if !s.persistSweepItem(rec, it) {
		return sweepItemAbort
	}
	return outcome
}

func (s *Service) persistOutcome(rec *SweepRecord, outcome sweepItemOutcome) sweepItemOutcome {
	if !s.persistSweep(rec) {
		return sweepItemAbort
	}
	return outcome
}

type sweepRunSlot struct {
	taskID  string
	runID   *string
	runPath *string
}

func (s *Service) runSweepItem(ctx context.Context, t sweepTarget, rec *SweepRecord, i int) (outcome sweepItemOutcome) {
	it := &rec.Items[i]
	if rec.SmokeEnabled {
		if done, out := s.prepareSmokeResume(ctx, t, rec, it); done {
			return out
		}
	} else {
		if it.Status == SweepItemRunning && it.RunPath != "" {
			complete, apiErr := t.RunComplete(it.RunPath)
			if ctx.Err() != nil {
				return sweepItemCancelled
			}
			if apiErr != nil {
				log.Printf("sweep %s: item %d completeness unknown: %s", rec.ID, it.Index, apiErr.Code)
				return sweepItemAbort
			}
			if complete {
				return s.finishSweepReport(ctx, t, rec, it)
			}
		}
		resetSweepItemFullRun(it)
	}
	it.Status = SweepItemRunning
	if it.StartedAt == "" {
		it.StartedAt = now()
	}
	if !s.persistSweepItem(rec, it) {
		return sweepItemAbort
	}
	svc, command, apiErr := t.StartService(ctx, rec.ID, it.Request)
	if apiErr != nil {
		if ctx.Err() != nil {
			return sweepItemCancelled
		}
		failSweepItem(it, apiErr)
		return s.persistItemOutcome(rec, it, sweepItemNext)
	}
	it.Command, it.ServiceID = command, svc.ServiceID
	defer func() {
		if !s.stopSweepService(t, rec, it, svc.ServiceID) {
			outcome = sweepItemAbort
		}
	}()
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	if !s.persistSweepItem(rec, it) {
		return sweepItemAbort
	}
	ready, apiErr := t.WaitReady(ctx, svc.ServiceID)
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	if apiErr != nil {
		it.LogTail = redactLogTail(t.LogTail(svc.ServiceID))
		failSweepItem(it, apiErr)
		return s.persistItemOutcome(rec, it, sweepItemNext)
	}
	if rec.SmokeEnabled && !it.SmokePassed {
		passed, out := s.runSweepSmokeStage(ctx, t, rec, it, ready)
		if !passed {
			return out
		}
	}
	bundle := cmp.Or(strings.TrimSpace(rec.Bundle), SweepBundle)
	taskID, apiErr := t.StartRun(ctx, rec.ID, ready, it.Request, bundle, rec.ReasoningMode)
	if apiErr != nil {
		if ctx.Err() != nil {
			return sweepItemCancelled
		}
		failSweepItem(it, apiErr)
		return s.persistItemOutcome(rec, it, sweepItemNext)
	}
	it.TaskID = taskID
	slot := sweepRunSlot{taskID: taskID, runID: &it.RunID, runPath: &it.RunPath}
	if !s.persistSweepItem(rec, it) {
		t.CancelRun(taskID)
		final, _ := s.awaitSweepRunTerminal(t, taskID)
		s.noteSweepRunTask(rec, it, slot, final)
		return sweepItemAbort
	}
	task, result := s.waitSweepRunSlot(ctx, t, rec, it, slot)
	if result != sweepItemNext {
		return result
	}
	if task.State != "done" || task.Error != nil || task.Exit == nil || task.Exit.ExitCode != 0 || str(task.Exit.Completeness) != "complete" || it.RunPath == "" {
		failure := task.Error
		if failure == nil {
			failure = IncompleteRunError(task)
		}
		it.LogTail = redactLogTail(t.LogTail(svc.ServiceID))
		failSweepItem(it, failure)
		return s.persistItemOutcome(rec, it, sweepItemNext)
	}
	return s.finishSweepReport(ctx, t, rec, it)
}

func (s *Service) finishSweepReport(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) sweepItemOutcome {
	result, apiErr := t.Report(ctx, it.RunPath)
	if ctx.Err() != nil {
		return sweepItemCancelled
	}
	it.ReportPath = result.ReportPath
	if it.RunID == "" {
		it.RunID = result.RunID
	}
	it.Exclusivity = upgradeExclusivity(it.Exclusivity, result.Exclusivity)
	if apiErr != nil {
		failSweepItem(it, apiErr)
		return s.persistOutcome(rec, sweepItemNext)
	}
	metrics := result.Metrics
	it.Metrics, it.Status, it.FinishedAt = &metrics, SweepItemDone, now()
	s.collectSweepItemTuningWithReport(rec, it, &result)
	s.refreshSweepPairedFlips(rec)
	return s.persistOutcome(rec, sweepItemNext)
}

func appendUniqueString(dst []string, val string) []string {
	if val != "" && !slices.Contains(dst, val) {
		return append(dst, val)
	}
	return dst
}

func resetSweepItemFullRun(it *SweepItem) {
	it.PriorTaskIDs = appendUniqueString(it.PriorTaskIDs, it.TaskID)
	it.PriorRunIDs = appendUniqueString(it.PriorRunIDs, it.RunID)
	it.PriorRunPaths = appendUniqueString(it.PriorRunPaths, it.RunPath)
	it.Error, it.LogTail, it.Metrics = nil, nil, nil
	it.Command, it.ServiceID, it.TaskID, it.RunID, it.RunPath, it.ReportPath, it.Exclusivity = nil, "", "", "", "", "", ""
	resetSweepItemTuning(it)
}

func (s *Service) noteSweepRunTask(rec *SweepRecord, it *SweepItem, slot sweepRunSlot, task RunTask) bool {
	if id := str(task.RunId); id != "" && slot.runID != nil {
		*slot.runID = id
	}
	it.Exclusivity = upgradeExclusivity(it.Exclusivity, task.Exclusivity)
	if path := str(task.RunPath); path != "" && slot.runPath != nil && path != *slot.runPath {
		*slot.runPath = path
		return s.persistSweepItem(rec, it)
	}
	return true
}

func (s *Service) waitSweepRunSlot(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, slot sweepRunSlot) (RunTask, sweepItemOutcome) {
	wake, unsub := s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		task, ok := t.RunTask(slot.taskID)
		if !ok {
			return RunTask{State: "failed", Error: Err("run_incomplete")}, sweepItemNext
		}
		if !s.noteSweepRunTask(rec, it, slot, task) {
			t.CancelRun(slot.taskID)
			s.awaitSweepRunTerminal(t, slot.taskID)
			return task, sweepItemAbort
		}
		if terminal(task.State) {
			if ctx.Err() != nil && task.State == "cancelled" {
				return task, sweepItemCancelled
			}
			return task, sweepItemNext
		}
		select {
		case <-ctx.Done():
			t.CancelRun(slot.taskID)
			final, stopped := s.awaitSweepRunTerminal(t, slot.taskID)
			s.noteSweepRunTask(rec, it, slot, final)
			if !stopped {
				failSweepItem(it, Err("run_stop_timeout"))
				s.persistSweepItem(rec, it)
				return final, sweepItemAbort
			}
			return final, sweepItemCancelled
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) awaitSweepRunTerminal(t sweepTarget, taskID string) (RunTask, bool) {
	wake, unsub := s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.Now().Add(sweepStopTimeout)
	for {
		task, ok := t.RunTask(taskID)
		if !ok || terminal(task.State) {
			return task, true
		}
		if time.Now().After(deadline) {
			log.Printf("sweep: run %s did not stop within %s", taskID, sweepStopTimeout)
			return task, false
		}
		select {
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) stopSweepService(t sweepTarget, rec *SweepRecord, it *SweepItem, serviceID string) bool {
	timeout := sweepStopTimeout
	closing := s.Closing()
	if closing {
		timeout = sweepShutdownStopTimeout
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if !closing && s.ctx != nil {
		var timerMu sync.Mutex
		var shutdownTimer *time.Timer
		stopWatch := context.AfterFunc(s.ctx, func() {
			timerMu.Lock()
			if stopCtx.Err() == nil {
				shutdownTimer = time.AfterFunc(sweepShutdownStopTimeout, cancel)
			}
			timerMu.Unlock()
		})
		defer func() {
			stopWatch()
			timerMu.Lock()
			if shutdownTimer != nil {
				shutdownTimer.Stop()
			}
			timerMu.Unlock()
		}()
	}
	apiErr := t.StopService(stopCtx, rec.ID, serviceID)
	if apiErr == nil {
		return true
	}
	log.Printf("sweep %s: stop %s failed: %s", rec.ID, serviceID, apiErr.Code)
	if it.Status != SweepItemFailed {
		failSweepItem(it, apiErr)
	}
	s.persistSweepItem(rec, it)
	return false
}

func (s *Service) backfillSweepQualityComplete(rec *SweepRecord) {
	for i := range rec.Items {
		it := &rec.Items[i]
		if it.Metrics == nil || it.Metrics.QualityComplete != nil || strings.TrimSpace(it.ReportPath) == "" {
			continue
		}
		meta, apiErr := s.reportMeta(it.ReportPath)
		if apiErr != nil || len(meta.evidenceRuns) == 0 {
			continue
		}
		var matched *ReportRun
		if id := strings.TrimSpace(it.RunID); id != "" {
			for j := range meta.evidenceRuns {
				if meta.evidenceRuns[j].Source.RunID == id {
					matched = &meta.evidenceRuns[j]
					break
				}
			}
		} else if len(meta.evidenceRuns) == 1 {
			matched = &meta.evidenceRuns[0]
		}
		if matched == nil {
			continue
		}
		complete := matched.Dashboard.Quality.Complete
		it.Metrics.QualityComplete = &complete
		if !complete {
			it.Metrics.Rate = nil
		} else if it.Metrics.Rate == nil && it.Metrics.Passed != nil && it.Metrics.Valid != nil && *it.Metrics.Valid > 0 {
			it.Metrics.Rate = ptr(float64(*it.Metrics.Passed) / float64(*it.Metrics.Valid))
		}
	}
}
