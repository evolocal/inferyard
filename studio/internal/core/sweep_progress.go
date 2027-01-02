package core

import (
	"math"
	"strings"
	"time"
)

const (
	SweepStageStartingService = "starting_service"
	SweepStageWaitingReady    = "waiting_ready"
	SweepStageSmoke           = "smoke"
	SweepStageBenchmark       = "benchmark"
	SweepStageReporting       = "reporting"
)

type SweepItemLiveProgress struct {
	ItemIndex            int    `json:"item_index"`
	Stage                string `json:"stage"`
	TaskID               string `json:"task_id,omitempty"`
	RunID                string `json:"run_id,omitempty"`
	Phase                string `json:"phase,omitempty"`
	CompletedCases       int64  `json:"completed_cases"`
	TotalCases           *int64 `json:"total_cases,omitempty"`
	CurrentCaseID        string  `json:"current_case_id,omitempty"`
	CurrentCaseStartedAt *string `json:"current_case_started_at,omitempty"`
	CurrentCaseElapsedMS *int64  `json:"current_case_elapsed_ms,omitempty"`
	ElapsedMS            int64  `json:"elapsed_ms"`
	EstimatedRemainingMS *int64 `json:"estimated_remaining_ms,omitempty"`
	CanSkipCurrentCase   bool   `json:"can_skip_current_case,omitempty"`
}

type SweepLiveProgress struct {
	SweepID              string                 `json:"sweep_id"`
	CompletedItems       int                    `json:"completed_items"`
	FinishedItems        int                    `json:"finished_items"`
	TotalItems           int                    `json:"total_items"`
	RemainingItems       int                    `json:"remaining_items"`
	ActiveItem           *SweepItemLiveProgress `json:"active_item,omitempty"`
	OverallFraction      float64                `json:"overall_fraction"`
	ElapsedMS            int64                  `json:"elapsed_ms"`
	EstimatedRemainingMS *int64                 `json:"estimated_remaining_ms,omitempty"`
}

func sweepActiveTaskID(rec SweepRecord, it SweepItem) (taskID, stage string) {
	if it.Status != SweepItemRunning {
		return "", ""
	}
	if strings.TrimSpace(it.TaskID) != "" {
		return strings.TrimSpace(it.TaskID), SweepStageBenchmark
	}
	if rec.SmokeEnabled && !it.SmokePassed && strings.TrimSpace(it.SmokeTaskID) != "" {
		return strings.TrimSpace(it.SmokeTaskID), SweepStageSmoke
	}
	if strings.TrimSpace(it.ServiceID) != "" {
		return "", SweepStageWaitingReady
	}
	return "", SweepStageStartingService
}

func BuildSweepItemLiveProgress(rec SweepRecord, it SweepItem, detail *RunTaskDetail, at time.Time) *SweepItemLiveProgress {
	if it.Status != SweepItemRunning {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	taskID, stage := sweepActiveTaskID(rec, it)
	prog := &SweepItemLiveProgress{
		ItemIndex: it.Index,
		Stage:     stage,
		TaskID:    taskID,
		RunID:     pickStr(stage == SweepStageSmoke, it.SmokeRunID, it.RunID),
	}
	if start, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(it.StartedAt)); err == nil && !at.Before(start) {
		prog.ElapsedMS = at.Sub(start).Milliseconds()
	}
	if detail == nil || (taskID != "" && detail.Task.TaskId != taskID) {
		return prog
	}
	if rid := str(detail.Task.RunId); rid != "" {
		prog.RunID = rid
	}
	if terminal(detail.Task.State) && (stage == SweepStageBenchmark || stage == SweepStageSmoke) {
		prog.Stage = SweepStageReporting
	}
	if detail.Progress != nil {
		prog.Phase = str(detail.Progress.Phase)
		prog.CompletedCases = detail.Progress.Done
		prog.TotalCases = cloneValPtr(detail.Progress.Total)
		prog.CanSkipCurrentCase = detail.Progress.CanSkipCurrentCase
		est := EstimateRunTiming(detail.Task, detail.Progress, at)
		prog.CurrentCaseID = est.CurrentCaseID
		prog.CurrentCaseStartedAt = cloneValPtr(est.CurrentCaseStartedAt)
		prog.CurrentCaseElapsedMS = est.CurrentCaseElapsedMS
		prog.EstimatedRemainingMS = est.EstimatedRemainingMS
		if prog.ElapsedMS == 0 && est.ElapsedMS > 0 {
			prog.ElapsedMS = est.ElapsedMS
		}
	}
	return prog
}

func BuildSweepLiveProgress(rec SweepRecord, activeDetail *RunTaskDetail, at time.Time) SweepLiveProgress {
	if at.IsZero() {
		at = time.Now()
	}
	out := SweepLiveProgress{SweepID: rec.ID, TotalItems: len(rec.Items)}
	if start, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.CreatedAt)); err == nil && !at.Before(start) {
		end := at
		if rec.State != SweepStateRunning {
			if upd, uErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(rec.UpdatedAt)); uErr == nil && !upd.Before(start) {
				end = upd
			}
		}
		out.ElapsedMS = end.Sub(start).Milliseconds()
	}
	var finishedDurSumMS float64
	var finishedDurCount, pendingCount int
	for _, it := range rec.Items {
		switch it.Status {
		case SweepItemDone:
			out.CompletedItems++
			out.FinishedItems++
		case SweepItemFailed, SweepItemSmokeBlocked, SweepItemExcluded, SweepItemSkipped:
			out.FinishedItems++
		case SweepItemRunning:
			out.RemainingItems++
			if out.ActiveItem == nil {
				out.ActiveItem = BuildSweepItemLiveProgress(rec, it, activeDetail, at)
			}
		case SweepItemPending:
			out.RemainingItems++
			pendingCount++
		}
		if it.Status == SweepItemDone || it.Status == SweepItemFailed || it.Status == SweepItemSmokeBlocked {
			if st, e1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(it.StartedAt)); e1 == nil {
				if fin, e2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(it.FinishedAt)); e2 == nil && fin.After(st) {
					finishedDurSumMS += float64(fin.Sub(st).Milliseconds())
					finishedDurCount++
				}
			}
		}
	}
	var itemFrac float64
	if out.ActiveItem != nil && out.ActiveItem.TotalCases != nil && *out.ActiveItem.TotalCases > 0 {
		itemFrac = max(0, min(1, float64(out.ActiveItem.CompletedCases)/float64(*out.ActiveItem.TotalCases)))
	}
	if out.TotalItems > 0 {
		out.OverallFraction = max(0, min(1, (float64(out.FinishedItems)+itemFrac)/float64(out.TotalItems)))
	}
	tbRemBlocks, tbActive := applySweepTiebreakLiveProgress(rec, activeDetail, at, &out)
	if rec.State != SweepStateRunning {
		if out.RemainingItems == 0 {
			out.EstimatedRemainingMS = ptr(int64(0))
		}
		return out
	}
	if tbRemBlocks > 0 {
		if tbActive {
			pendingCount += max(0, tbRemBlocks-1)
		} else {
			pendingCount += tbRemBlocks
		}
	}
	var avgItemMS float64
	if finishedDurCount > 0 {
		avgItemMS = finishedDurSumMS / float64(finishedDurCount)
	}
	var activeRemMS, activeTotalEstMS float64
	hasActiveRem := false
	if out.ActiveItem != nil {
		if out.ActiveItem.EstimatedRemainingMS != nil {
			activeRemMS = float64(*out.ActiveItem.EstimatedRemainingMS)
			hasActiveRem = true
			activeTotalEstMS = float64(out.ActiveItem.ElapsedMS) + activeRemMS
		} else if finishedDurCount > 0 {
			if tbActive {
				activeRemMS = avgItemMS
			} else {
				activeRemMS = max(0, avgItemMS-float64(out.ActiveItem.ElapsedMS))
			}
			hasActiveRem = true
		}
	}
	switch {
	case out.RemainingItems == 0:
		out.EstimatedRemainingMS = ptr(int64(0))
	case finishedDurCount > 0:
		totalRem := float64(pendingCount) * avgItemMS
		if hasActiveRem {
			totalRem += activeRemMS
		}
		out.EstimatedRemainingMS = ptr(max(int64(0), int64(math.Round(totalRem))))
	case hasActiveRem:
		totalRem := activeRemMS
		if pendingCount > 0 && activeTotalEstMS > 0 {
			totalRem += float64(pendingCount) * activeTotalEstMS
		}
		out.EstimatedRemainingMS = ptr(max(int64(0), int64(math.Round(totalRem))))
	}
	return out
}

func (s *Service) lookupSweepTaskDetail(nodeID, taskID string) *RunTaskDetail {
	if s == nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	if isLocalNode(nodeID) {
		if d, err := s.RunDetail(taskID); err == nil {
			return &d
		}
		return nil
	}
	if d, err := s.NodeRunDetail(nodeID, taskID); err == nil {
		return &d
	}
	return nil
}

func (s *Service) attachSweepLiveProgress(rec *SweepRecord) {
	if s == nil || rec == nil || rec.State != SweepStateRunning {
		return
	}
	nowAt := time.Now()
	for i := range rec.Items {
		if rec.Items[i].Status != SweepItemRunning {
			continue
		}
		taskID, _ := sweepActiveTaskID(*rec, rec.Items[i])
		detail := s.lookupSweepTaskDetail(rec.NodeID, taskID)
		rec.Items[i].LiveProgress = BuildSweepItemLiveProgress(*rec, rec.Items[i], detail, nowAt)
	}
}

func (s *Service) SweepProgressForRecord(rec SweepRecord) SweepLiveProgress {
	var detail *RunTaskDetail
	if rec.State == SweepStateRunning {
		for _, it := range rec.Items {
			if it.Status == SweepItemRunning {
				taskID, _ := sweepActiveTaskID(rec, it)
				detail = s.lookupSweepTaskDetail(rec.NodeID, taskID)
				break
			}
		}
		if detail == nil && rec.Tiebreak != nil && rec.Tiebreak.State == SweepTiebreakRunning && strings.TrimSpace(rec.Tiebreak.ActiveTaskID) != "" {
			detail = s.lookupSweepTaskDetail(rec.NodeID, strings.TrimSpace(rec.Tiebreak.ActiveTaskID))
		}
	}
	return BuildSweepLiveProgress(rec, detail, time.Now())
}

func (s *Service) SweepLiveProgress(id string) (SweepLiveProgress, *ApiError) {
	rec, err := s.LoadSweep(id)
	if err != nil {
		return SweepLiveProgress{}, err
	}
	return s.SweepProgressForRecord(rec), nil
}
