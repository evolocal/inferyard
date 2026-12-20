package core

import "strings"

type transferProgressLine struct {
	Event           string   `json:"event"`
	Stage           string   `json:"stage"`
	DownloadedBytes *int64   `json:"downloaded_bytes"`
	TotalBytes      *int64   `json:"total_bytes"`
	BytesPerSecond  *float64 `json:"bytes_per_second"`
	Step            *int     `json:"step,omitempty"`
	StepTotal       *int     `json:"step_total,omitempty"`
	Percent         *float64 `json:"percent,omitempty"`
	Detail          *string  `json:"detail,omitempty"`
}

func (s *Service) applyTransferProgress(d *downloadEntry, ev transferProgressLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.Task.State != "downloading" {
		return
	}
	prev := d.Task
	if d.Task.Kind == "polystrata" || d.Task.Kind == ManagedStrataInstallMode {
		resetStagedTransferProgress(&d.Task, ev)
	}
	mergeTransferBytes(&d.Task, ev)
	mergeTransferSteps(&d.Task, ev)
	if d.Task.FileName == nil {
		if name := detectPartFileName(d.Task.OutDir); name != "" {
			d.Task.FileName = ptr(name)
		}
	}
	advanceDownloadProgress(&d.Task, prev)
	s.Bus.Publish("download.progress", downloadProgressPayload(d.Task))
}

// resetStagedTransferProgress drops stale per-phase fields before a staged install merges ev.
func resetStagedTransferProgress(task *DownloadTask, ev transferProgressLine) {
	stageChanged := ev.Stage != "" && ev.Stage != task.Stage
	stepChanged := ev.Step != nil && (task.Step == nil || *ev.Step != *task.Step)
	if stageChanged || stepChanged {
		resetOnPhaseChange(task, ev)
		return
	}
	resetWithinPhase(task, ev)
}

func resetWithinPhase(task *DownloadTask, ev transferProgressLine) {
	if ev.TotalBytes == nil {
		task.TotalBytes = nil
		if ev.DownloadedBytes == nil || *ev.DownloadedBytes == 0 {
			task.BytesPerSecond = nil
		}
	}
	stepHeader := ev.Detail != nil && strings.HasPrefix(strings.TrimSpace(*ev.Detail), "Step ")
	if ev.Percent == nil && (stepHeader || (ev.Stage == "downloading_model" && ev.TotalBytes == nil)) {
		task.Percent = nil
	}
}

func resetOnPhaseChange(task *DownloadTask, ev transferProgressLine) {
	if ev.Percent == nil {
		task.Percent = nil
	}
	if ev.TotalBytes == nil {
		task.TotalBytes = nil
	}
	if ev.Detail == nil {
		task.Detail = nil
	}
	if ev.BytesPerSecond == nil {
		task.BytesPerSecond = nil
	}
}

func isTransferStage(stage string) bool {
	return stage == "downloading" || stage == "downloading_runtime" || stage == "downloading_model"
}

func mergeTransferBytes(task *DownloadTask, ev transferProgressLine) {
	if ev.Stage != "" {
		task.Stage = ev.Stage
	}
	if ev.DownloadedBytes != nil {
		task.DownloadedBytes = *ev.DownloadedBytes
	}
	if ev.TotalBytes != nil {
		task.TotalBytes = ptr(*ev.TotalBytes)
	}
	if ev.BytesPerSecond != nil {
		task.BytesPerSecond = ptr(*ev.BytesPerSecond)
	} else if ev.Stage != "" && !isTransferStage(ev.Stage) {
		task.BytesPerSecond = nil
	}
	if ev.DownloadedBytes != nil || ev.TotalBytes != nil || ev.BytesPerSecond != nil || ev.Percent != nil {
		task.ProgressReason = nil
	}
}

func mergeTransferSteps(task *DownloadTask, ev transferProgressLine) {
	if ev.Step != nil {
		task.Step = ptr(*ev.Step)
	}
	if ev.StepTotal != nil {
		task.StepTotal = ptr(*ev.StepTotal)
	}
	if ev.Percent != nil {
		task.Percent = ptr(*ev.Percent)
	}
	if ev.Detail != nil {
		if detail := strings.TrimSpace(*ev.Detail); detail != "" {
			task.Detail = ptr(detail)
		}
	}
}

func downloadProgressPayload(task DownloadTask) map[string]any {
	payload := map[string]any{
		"task_id": task.TaskId, "stage": task.Stage, "downloaded_bytes": task.DownloadedBytes,
		"total_bytes": task.TotalBytes, "bytes_per_second": task.BytesPerSecond, "utc": now(),
	}
	if task.Step != nil {
		payload["step"] = *task.Step
	}
	if task.StepTotal != nil {
		payload["step_total"] = *task.StepTotal
	}
	if task.Percent != nil {
		payload["percent"] = *task.Percent
	}
	if task.OverallPercent != nil {
		payload["overall_percent"] = *task.OverallPercent
	}
	if task.StageStartedAt != "" {
		payload["stage_started_at"] = task.StageStartedAt
	}
	if task.Detail != nil {
		payload["detail"] = *task.Detail
	}
	return payload
}
