package core

import (
	"cmp"
	"context"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
)

type sweepTiebreakOutcomeErr struct {
	outcome sweepItemOutcome
	apiErr  *ApiError
}

func (e *sweepTiebreakOutcomeErr) Error() string {
	if e.apiErr != nil {
		return e.apiErr.Code
	}
	return "sweep_tiebreak_interrupted"
}

func (s *Service) runSweepTiebreakBlock(ctx context.Context, t sweepTarget, rec *SweepRecord, it SweepItem, metric string) (obs tuning.ABBATiebreakBlockObservation, retErr error) {
	svc, _, err := s.startSweepServiceWithMemoryWait(ctx, t, rec.ID, it.Request)
	if err != nil {
		if ctx.Err() != nil {
			return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemCancelled}
		}
		if !t.Online() || err.Code == "dirty_service_requires_bound_recovery" {
			return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemAbort, apiErr: err}
		}
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemNext, apiErr: err}
	}
	defer func() {
		if !s.stopSweepTiebreakService(t, rec.ID, svc.ServiceID) && retErr == nil {
			retErr = &sweepTiebreakOutcomeErr{outcome: sweepItemAbort}
		}
	}()
	if ctx.Err() != nil {
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemCancelled}
	}
	ready, err := t.WaitReady(ctx, svc.ServiceID)
	if ctx.Err() != nil {
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemCancelled}
	}
	if err != nil {
		return obs, &sweepTiebreakOutcomeErr{outcome: pick(!t.Online(), sweepItemAbort, sweepItemNext), apiErr: err}
	}
	bundle := cmp.Or(strings.TrimSpace(rec.Bundle), SweepBundle)
	taskID, err := t.StartRun(ctx, rec.ID, ready, it.Request, bundle, rec.ReasoningMode)
	if err != nil {
		if ctx.Err() != nil {
			return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemCancelled}
		}
		return obs, &sweepTiebreakOutcomeErr{outcome: pick(!t.Online(), sweepItemAbort, sweepItemNext), apiErr: err}
	}
	rec.Tiebreak.ActiveTaskID = taskID
	if !s.persistSweep(rec) {
		t.CancelRun(taskID)
		_, _ = s.awaitSweepRunTerminal(t, taskID)
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemAbort}
	}
	task, runID, runPath, outcome := s.waitSweepTiebreakRun(ctx, t, rec, taskID)
	if outcome != sweepItemNext {
		return obs, &sweepTiebreakOutcomeErr{outcome: outcome}
	}
	if task.State != "done" || task.Error != nil || task.Exit == nil || task.Exit.ExitCode != 0 || str(task.Exit.Completeness) != "complete" || runPath == "" {
		stageErr := cmp.Or(task.Error, IncompleteRunError(task))
		if !t.Online() || (stageErr != nil && stageErr.Code == "dirty_service_requires_bound_recovery") {
			return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemAbort, apiErr: stageErr}
		}
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemNext, apiErr: stageErr}
	}
	rep, repErr := t.Report(ctx, runPath)
	if ctx.Err() != nil {
		return obs, &sweepTiebreakOutcomeErr{outcome: sweepItemCancelled}
	}
	if repErr != nil {
		return obs, &sweepTiebreakOutcomeErr{outcome: pick(!t.Online(), sweepItemAbort, sweepItemNext), apiErr: repErr}
	}

	probeItem := SweepItem{SweepPlanItem: it.SweepPlanItem, RunID: cmp.Or(runID, rep.RunID), RunPath: runPath, ReportPath: rep.ReportPath, Exclusivity: rep.Exclusivity}
	s.collectSweepItemTuningWithReport(rec, &probeItem, &rep)
	caseSpeeds, caseQuals := readSweepBlockCaseEvidence(runPath, metric)
	obs = tuning.ABBATiebreakBlockObservation{
		RunID: probeItem.RunID, RunPath: runPath, ReportPath: rep.ReportPath,
		SpeedTPS: SweepSpeedTPS(&rep.Metrics, metric), Passed: cloneValPtr(rep.Metrics.Passed), Total: cloneValPtr(rep.Metrics.Valid),
		PeakMemory: cloneValPtr(rep.Metrics.PeakMemoryBytes),
		NoiseStatus: probeItem.NoiseStatus, NoiseReasons: slices.Clone(probeItem.NoiseReasons),
		ParamMismatch: probeItem.ParamMismatchCount, CaseSpeeds: caseSpeeds, CaseQualities: caseQuals,
	}
	rec.Tiebreak.CompletedBlocks++
	rec.Tiebreak.ActiveTaskID, rec.Tiebreak.ActiveRunID = "", ""
	_ = s.persistSweep(rec)
	return obs, nil
}

func (s *Service) waitSweepTiebreakRun(ctx context.Context, t sweepTarget, rec *SweepRecord, taskID string) (RunTask, string, string, sweepItemOutcome) {
	var outTask RunTask
	var outRes sweepItemOutcome
	var runID, runPath string
	if s.pollUntil(ctx, 50*time.Millisecond, func() bool {
		task, ok := t.RunTask(taskID)
		if !ok {
			outTask, outRes = RunTask{State: "failed", Error: Err("run_incomplete")}, sweepItemNext
			return true
		}
		if id := str(task.RunId); id != "" {
			runID = id
			rec.Tiebreak.ActiveRunID = id
		}
		if p := str(task.RunPath); p != "" && p != runPath {
			runPath = p
			if !s.persistSweep(rec) {
				t.CancelRun(taskID)
				_, _ = s.awaitSweepRunTerminal(t, taskID)
				outTask, outRes = task, sweepItemAbort
				return true
			}
		}
		if terminal(task.State) {
			outTask, outRes = task, pick(ctx.Err() != nil && task.State == "cancelled", sweepItemCancelled, sweepItemNext)
			return true
		}
		return false
	}) {
		return outTask, runID, runPath, outRes
	}
	t.CancelRun(taskID)
	final, stopped := s.awaitSweepRunTerminal(t, taskID)
	if !stopped {
		return final, runID, runPath, sweepItemAbort
	}
	return final, runID, runPath, sweepItemCancelled
}

func (s *Service) stopSweepTiebreakService(t sweepTarget, sweepID, serviceID string) bool {
	closing := s.Closing()
	stopCtx, cancel := context.WithTimeout(context.Background(), pick(closing, sweepShutdownStopTimeout, sweepStopTimeout))
	defer cancel()
	if !closing && s.ctx != nil {
		var mu sync.Mutex
		var timer *time.Timer
		stopWatch := context.AfterFunc(s.ctx, func() {
			mu.Lock()
			if stopCtx.Err() == nil {
				timer = time.AfterFunc(sweepShutdownStopTimeout, cancel)
			}
			mu.Unlock()
		})
		defer func() {
			stopWatch()
			mu.Lock()
			if timer != nil {
				timer.Stop()
			}
			mu.Unlock()
		}()
	}
	return t.StopService(stopCtx, sweepID, serviceID) == nil
}

func readSweepBlockCaseEvidence(runPath, metric string) (map[string]float64, map[string]string) {
	trimmed := strings.TrimSpace(runPath)
	if info, err := os.Stat(trimmed); trimmed == "" || err != nil || !info.IsDir() {
		return nil, nil
	}
	td, err := analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{AllowUnsealed: true})
	if err != nil || td == nil || len(td.Requests) == 0 {
		return nil, nil
	}
	timingKey := pickStr(metric == SweepSpeedOutput, "L04", "L07")
	byCase, quals := map[string][]float64{}, map[string]string{}
	for _, r := range td.Requests {
		cid, _ := r["case_id"].(string)
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		if qs, _ := r["quality_state"].(string); strings.TrimSpace(qs) != "" && qs != "not_applicable" {
			quals[cid] = strings.TrimSpace(qs)
		}
		if st, _ := r["execution_state"].(string); st == "completed" {
			tm := analysis.RequestTiming(r)
			if m, ok := tm[timingKey].(map[string]any); ok {
				if v, ok := m["value"].(float64); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
					byCase[cid] = append(byCase[cid], v)
				}
			}
		}
	}
	var speeds map[string]float64
	if len(byCase) > 0 {
		speeds = make(map[string]float64, len(byCase))
		for cid, vals := range byCase {
			speeds[cid] = tuning.Percentile(vals, 0.50)
		}
	}
	if len(quals) == 0 {
		quals = nil
	}
	return speeds, quals
}

func sweepEntryByIdx(rec SweepRecord, idx int, metric string) (sweepRankEntry, bool) {
	it, ok := rec.ItemByIndex(idx)
	if !ok {
		return sweepRankEntry{}, false
	}
	return sweepEntry(it, metric)
}

func applySweepTiebreakLiveProgress(rec SweepRecord, activeDetail *RunTaskDetail, at time.Time, out *SweepLiveProgress) (int, bool) {
	tb := rec.Tiebreak
	if out == nil || tb == nil || tb.State != SweepTiebreakRunning || tb.TotalBlocks <= 0 {
		return 0, false
	}
	remBlocks := max(0, tb.TotalBlocks-tb.CompletedBlocks)
	out.RemainingItems += remBlocks
	var blockFrac float64
	activated := false
	if out.ActiveItem == nil && tb.ActiveItemIndex != nil {
		prog := &SweepItemLiveProgress{
			ItemIndex: *tb.ActiveItemIndex, Stage: cmp.Or(tb.Stage, SweepStageTiebreakABBA),
			TaskID: strings.TrimSpace(tb.ActiveTaskID), RunID: strings.TrimSpace(tb.ActiveRunID),
		}
		if start, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(tb.StartedAt)); err == nil && !at.Before(start) {
			prog.ElapsedMS = at.Sub(start).Milliseconds()
		}
		if activeDetail != nil && prog.TaskID != "" && activeDetail.Task.TaskId == prog.TaskID && activeDetail.Progress != nil {
			prog.Phase = str(activeDetail.Progress.Phase)
			prog.CompletedCases = activeDetail.Progress.Done
			prog.TotalCases = cloneValPtr(activeDetail.Progress.Total)
			prog.CanSkipCurrentCase = activeDetail.Progress.CanSkipCurrentCase
			if prog.TotalCases != nil && *prog.TotalCases > 0 {
				blockFrac = max(0, min(1, float64(prog.CompletedCases)/float64(*prog.TotalCases)))
			}
			est := EstimateRunTiming(activeDetail.Task, activeDetail.Progress, at)
			prog.CurrentCaseID, prog.CurrentCaseStartedAt, prog.CurrentCaseElapsedMS, prog.EstimatedRemainingMS = est.CurrentCaseID, cloneValPtr(est.CurrentCaseStartedAt), est.CurrentCaseElapsedMS, est.EstimatedRemainingMS
		}
		out.ActiveItem = prog
		activated = true
	}
	totalUnits := float64(out.TotalItems + tb.TotalBlocks)
	if totalUnits > 0 {
		out.OverallFraction = max(0, min(1, (float64(out.FinishedItems+tb.CompletedBlocks)+blockFrac)/totalUnits))
	}
	return remBlocks, activated
}
