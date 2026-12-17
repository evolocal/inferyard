package core

import (
	"context"
	"log"
	"math"
)

const (
	SweepSmokeBundle               = "zh-smoke"
	SweepDefaultSmokeMinPassRate   = 0.75
	SweepSmokeReasonRunFailed      = "smoke_run_failed"
	SweepSmokeReasonQualityMissing = "smoke_quality_missing"
	SweepSmokeReasonBelowThreshold = "smoke_below_threshold"
)

func normalizeSmokeConfig(enabled bool, minPassRate float64) (float64, *ApiError) {
	if !enabled {
		return 0, nil
	}
	if math.IsNaN(minPassRate) || math.IsInf(minPassRate, 0) || minPassRate < 0 || minPassRate > 1 {
		return 0, Err("invalid_input")
	}
	if minPassRate == 0 {
		return SweepDefaultSmokeMinPassRate, nil
	}
	return minPassRate, nil
}

func effectiveSmokeMinPassRate(rec SweepRecord) float64 {
	if rec.SmokeMinPassRate > 0 {
		return rec.SmokeMinPassRate
	}
	return SweepDefaultSmokeMinPassRate
}

func evaluateSweepSmoke(metrics *ReportCompareMetrics, minPassRate float64) (bool, string) {
	if metrics == nil || metrics.Passed == nil || metrics.Valid == nil || *metrics.Valid <= 0 ||
		(metrics.QualityComplete != nil && !*metrics.QualityComplete) {
		return false, SweepSmokeReasonQualityMissing
	}
	if minPassRate <= 0 {
		minPassRate = SweepDefaultSmokeMinPassRate
	}
	if float64(*metrics.Passed)/float64(*metrics.Valid) < minPassRate {
		return false, SweepSmokeReasonBelowThreshold
	}
	return true, ""
}

func blockSweepItemSmoke(it *SweepItem, reason string, apiErr *ApiError) {
	it.Status = SweepItemSmokeBlocked
	it.SmokePassed = false
	it.SmokeReason = reason
	it.Error = apiErr
	it.FinishedAt = now()
}

func resetSweepItemSmokeRun(it *SweepItem) {
	it.PriorTaskIDs = appendUniqueString(it.PriorTaskIDs, it.SmokeTaskID)
	it.PriorRunIDs = appendUniqueString(it.PriorRunIDs, it.SmokeRunID)
	it.PriorRunPaths = appendUniqueString(it.PriorRunPaths, it.SmokeRunPath)
	it.SmokeTaskID, it.SmokeRunID, it.SmokeRunPath, it.SmokeReportPath = "", "", "", ""
	it.SmokeMetrics, it.SmokePassed, it.SmokeReason = nil, false, ""
}

func isSweepFatalTargetError(t sweepTarget, apiErr *ApiError) bool {
	return !t.Online() || (apiErr != nil && apiErr.Code == "dirty_service_requires_bound_recovery")
}

// prepareSmokeResume handles interrupted-item recovery when rec.SmokeEnabled is true.
// It returns done=true if the item has already reached a terminal or abort/cancel outcome
// without needing to start a service.
func (s *Service) prepareSmokeResume(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) (done bool, outcome sweepItemOutcome) {
	if !rec.SmokeEnabled {
		return false, sweepItemNext
	}
	if it.Status == SweepItemRunning && it.SmokePassed {
		if it.RunPath != "" {
			complete, apiErr := t.RunComplete(it.RunPath)
			if ctx.Err() != nil {
				return true, sweepItemCancelled
			}
			if apiErr != nil {
				log.Printf("sweep %s: item %d completeness unknown: %s", rec.ID, it.Index, apiErr.Code)
				return true, sweepItemAbort
			}
			if complete {
				return true, s.finishSweepReport(ctx, t, rec, it)
			}
		}
		resetSweepItemFullRun(it)
		return false, sweepItemNext
	}
	if it.Status == SweepItemRunning && !it.SmokePassed && it.SmokeRunPath != "" {
		complete, apiErr := t.RunComplete(it.SmokeRunPath)
		if ctx.Err() != nil {
			return true, sweepItemCancelled
		}
		if apiErr != nil {
			log.Printf("sweep %s: item %d smoke completeness unknown: %s", rec.ID, it.Index, apiErr.Code)
			return true, sweepItemAbort
		}
		if complete {
			passed, out := s.finishSweepSmokeReport(ctx, t, rec, it)
			if !passed {
				return true, out
			}
			resetSweepItemFullRun(it)
			if !s.persistSweep(rec) {
				return true, sweepItemAbort
			}
			return false, sweepItemNext
		}
	}
	resetSweepItemSmokeRun(it)
	resetSweepItemFullRun(it)
	return false, sweepItemNext
}

func (s *Service) runSweepSmokeStage(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem, ready EngineState) (passed bool, outcome sweepItemOutcome) {
	taskID, apiErr := t.StartRun(ctx, rec.ID, ready, it.Request, SweepSmokeBundle, rec.ReasoningMode)
	if apiErr != nil {
		if ctx.Err() != nil {
			return false, sweepItemCancelled
		}
		it.LogTail = redactLogTail(t.LogTail(ready.ServiceID))
		if isSweepFatalTargetError(t, apiErr) {
			failSweepItem(it, apiErr)
		} else {
			blockSweepItemSmoke(it, SweepSmokeReasonRunFailed, apiErr)
		}
		return false, s.persistOutcome(rec, sweepItemNext)
	}
	it.SmokeTaskID = taskID
	target := sweepRunSlot{taskID: taskID, runID: &it.SmokeRunID, runPath: &it.SmokeRunPath}
	if !s.persistSweep(rec) {
		t.CancelRun(taskID)
		final, _ := s.awaitSweepRunTerminal(t, taskID)
		s.noteSweepRunTask(rec, it, target, final)
		return false, sweepItemAbort
	}
	task, result := s.waitSweepRunSlot(ctx, t, rec, it, target)
	if result != sweepItemNext {
		return false, result
	}
	if task.State != "done" || task.Error != nil || task.Exit == nil || task.Exit.ExitCode != 0 || str(task.Exit.Completeness) != "complete" || it.SmokeRunPath == "" {
		failure := task.Error
		if failure == nil {
			failure = IncompleteRunError(task)
		}
		it.LogTail = redactLogTail(t.LogTail(ready.ServiceID))
		if isSweepFatalTargetError(t, failure) {
			failSweepItem(it, failure)
		} else {
			blockSweepItemSmoke(it, SweepSmokeReasonRunFailed, failure)
		}
		return false, s.persistOutcome(rec, sweepItemNext)
	}
	return s.finishSweepSmokeReport(ctx, t, rec, it)
}

func (s *Service) finishSweepSmokeReport(ctx context.Context, t sweepTarget, rec *SweepRecord, it *SweepItem) (passed bool, outcome sweepItemOutcome) {
	result, apiErr := t.Report(ctx, it.SmokeRunPath)
	if ctx.Err() != nil {
		return false, sweepItemCancelled
	}
	it.SmokeReportPath = result.ReportPath
	if it.SmokeRunID == "" {
		it.SmokeRunID = result.RunID
	}
	it.Exclusivity = upgradeExclusivity(it.Exclusivity, result.Exclusivity)
	if apiErr != nil {
		if isSweepFatalTargetError(t, apiErr) {
			failSweepItem(it, apiErr)
		} else {
			blockSweepItemSmoke(it, SweepSmokeReasonQualityMissing, apiErr)
		}
		return false, s.persistOutcome(rec, sweepItemNext)
	}
	metrics := result.Metrics
	it.SmokeMetrics = &metrics
	ok, reason := evaluateSweepSmoke(it.SmokeMetrics, effectiveSmokeMinPassRate(*rec))
	if !ok {
		blockSweepItemSmoke(it, reason, nil)
		return false, s.persistOutcome(rec, sweepItemNext)
	}
	it.SmokePassed = true
	it.SmokeReason = ""
	if !s.persistSweep(rec) {
		return false, sweepItemAbort
	}
	return true, sweepItemNext
}
