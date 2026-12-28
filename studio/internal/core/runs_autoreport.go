package core

import (
	"context"
	"strings"
	"time"
)

func (s *Service) autoReportCandidateRuns(ctx context.Context, submitted []RunTask) {
	if len(submitted) == 0 {
		return
	}
	order := make([]string, 0, len(submitted))
	pending := make(map[string]bool, len(submitted))
	for _, tk := range submitted {
		if id := strings.TrimSpace(tk.TaskId); id != "" && !pending[id] {
			order = append(order, id)
			pending[id] = true
		}
	}
	if len(order) == 0 {
		return
	}
	wake, unsub, _ := s.Bus.Subscribe()
	defer unsub()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	completed := make(map[string]RunTask, len(order))
	for len(completed) < len(order) {
		for _, tk := range s.RunTasks() {
			if pending[tk.TaskId] && terminal(tk.State) {
				completed[tk.TaskId] = tk
			}
		}
		if len(completed) >= len(order) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}

	paths := make([]string, 0, len(order))
	for _, id := range order {
		tk := completed[id]
		clean := tk.State == "done" && tk.Error == nil && tk.Exit != nil && tk.Exit.ExitCode == 0 && strings.TrimSpace(str(tk.Exit.Completeness)) == "complete" && strings.TrimSpace(str(tk.RunPath)) != ""
		if !clean {
			coreLog().Info("auto_report_skipped", "task_id", id, "state", tk.State)
			return
		}
		paths = append(paths, strings.TrimSpace(str(tk.RunPath)))
	}
	if _, _, apiErr := s.createReportDetailed(ctx, CreateReportRequest{RunPaths: paths}, ReportEventSourceBenchmark); apiErr != nil {
		coreLog().Warn("auto_report_failed", "run_paths", paths, "err_code", apiErr.Code, "err_msg", apiErr.Message)
	}
}
