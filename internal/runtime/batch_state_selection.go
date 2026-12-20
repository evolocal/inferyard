package runtime

import (
	"path/filepath"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

// HandoffOptions captures operator handoff and resume inputs for NextTrialSelection.
type HandoffOptions struct {
	Resume             bool
	FromRun            string
	WorkloadID         string
	EndpointURL        string
	ServerPID          *int
	APIKeyEnv          string
	ServiceBindingPath string
	HandoffNote        string
	Workloads          map[string]*config.LoadedConfig
}

// NextTrialDecision is the domain decision of one fixed-plan batch step, matching batch_runner.py.
type NextTrialDecision struct {
	ExitCode               int
	State                  string
	Trial                  map[string]any
	SelectedTrials         []map[string]any
	WorkloadID             string
	SameWorkload           bool
	FreshProcess           bool
	PreviousRun            *analysis.BatchRun
	InterruptedRun         *analysis.BatchRun
	ResumeCaseIDs          []string
	ComparisonStop         map[string]any
	NextTrialPayload       map[string]any
	RemainingBudgetSeconds float64
}

var requiredHandoffFlags = []string{"--workload", "--endpoint-url", "--server-pid", "--handoff-note"}

// NextTrialSelection evaluates batch stop conditions, resume eligibility, handoff requirements,
// selected workload trials, and remaining wall budget matching runtime/batch_runner.py.
func NextTrialSelection(plan map[string]any, history PlanHistory, handoff HandoffOptions) (NextTrialDecision, error) {
	if history.ComparisonStop != nil {
		return NextTrialDecision{
			ExitCode:       3,
			State:          "comparison_history_stopped",
			ComparisonStop: history.ComparisonStop,
		}, nil
	}
	if capacityScanStopped(plan, history.Runs) {
		return NextTrialDecision{
			ExitCode: 3,
			State:    "capacity_scan_stopped",
		}, nil
	}
	pending, interrupted := nextPendingTrial(plan, history.Runs)
	if interrupted != nil && hasSummaryDuration(interrupted) {
		return NextTrialDecision{
			ExitCode:         3,
			State:            "duration_requires_new_window",
			Trial:            pending,
			InterruptedRun:   interrupted,
			NextTrialPayload: pending,
		}, nil
	}

	isResume := handoff.Resume || handoff.FromRun != ""
	var resumeCases []string
	if isResume {
		source, err := resolveResumeSource(history, handoff.FromRun)
		if err != nil {
			return NextTrialDecision{}, err
		}
		if pending == nil || interrupted == nil ||
			asString(source.Trial.Run["run_id"]) != asString(interrupted.Trial.Run["run_id"]) {
			return NextTrialDecision{}, &evidence.PreflightError{Code: "resume_requires_latest_unfinished_run"}
		}
		resumeCases, err = analysis.ResumeSelection(source.Trial)
		if err != nil {
			return NextTrialDecision{}, err
		}
	} else {
		if pending == nil {
			rem, err := RemainingBudget(plan, history)
			if err != nil {
				return NextTrialDecision{}, err
			}
			return NextTrialDecision{
				ExitCode:               0,
				State:                  "finished",
				RemainingBudgetSeconds: rem,
			}, nil
		}
		if interrupted != nil {
			state := "resume_required"
			if !hasNotExecutedRequest(interrupted) {
				state = "interrupted"
			}
			return NextTrialDecision{
				ExitCode:       3,
				State:          state,
				Trial:          pending,
				InterruptedRun: interrupted,
				NextTrialPayload: map[string]any{
					"trial_id": pending["trial_id"],
					"from_run": interrupted.Path,
				},
			}, nil
		}
	}

	workloadID := asString(pending["workload_id"])
	if handoff.WorkloadID != "" && handoff.WorkloadID != workloadID {
		return NextTrialDecision{}, &evidence.PreflightError{Code: "workload_is_not_next_in_frozen_plan"}
	}
	if (handoff.EndpointURL == "") != (handoff.ServerPID == nil) {
		return NextTrialDecision{}, &evidence.PreflightError{Code: "service_binding_requires_endpoint_and_pid"}
	}

	var previous *analysis.BatchRun
	if len(history.Runs) > 0 {
		previous = history.Runs[len(history.Runs)-1]
	}
	sameWorkload := isSameWorkload(plan, previous, workloadID)
	freshProcess := workloadRequiresFreshProcess(handoff.Workloads, previous, sameWorkload, workloadID)

	if previous != nil && (!sameWorkload || freshProcess) {
		if handoff.WorkloadID == "" || handoff.HandoffNote == "" || handoff.ServerPID == nil || handoff.EndpointURL == "" {
			return NextTrialDecision{
				ExitCode:     3,
				State:        "awaiting_handoff",
				Trial:        pending,
				WorkloadID:   workloadID,
				SameWorkload: sameWorkload,
				FreshProcess: freshProcess,
				PreviousRun:  previous,
				NextTrialPayload: map[string]any{
					"trial_id":    pending["trial_id"],
					"workload_id": workloadID,
					"required":    append([]string{}, requiredHandoffFlags...),
				},
			}, nil
		}
	}

	selected := selectWorkloadTrials(plan, pending, workloadID, isResume, freshProcess)
	rem, err := RemainingBudget(plan, history)
	if err != nil {
		return NextTrialDecision{}, err
	}
	if rem <= 0 {
		return NextTrialDecision{
			ExitCode:               3,
			State:                  "budget_exhausted",
			Trial:                  pending,
			SelectedTrials:         selected,
			WorkloadID:             workloadID,
			SameWorkload:           sameWorkload,
			FreshProcess:           freshProcess,
			PreviousRun:            previous,
			NextTrialPayload:       pending,
			RemainingBudgetSeconds: 0,
		}, nil
	}
	return NextTrialDecision{
		ExitCode:               0,
		State:                  "ready",
		Trial:                  pending,
		SelectedTrials:         selected,
		WorkloadID:             workloadID,
		SameWorkload:           sameWorkload,
		FreshProcess:           freshProcess,
		PreviousRun:            previous,
		InterruptedRun:         interrupted,
		ResumeCaseIDs:          resumeCases,
		RemainingBudgetSeconds: rem,
	}, nil
}

func nextPendingTrial(plan map[string]any, runs []*analysis.BatchRun) (map[string]any, *analysis.BatchRun) {
	for _, trial := range asMapSlice(plan["trials"]) {
		tid := asString(trial["trial_id"])
		var latest *analysis.BatchRun
		for _, r := range runs {
			if r != nil && r.Trial != nil && asString(r.Trial.Run["trial_id"]) == tid {
				latest = r
			}
		}
		if latest == nil {
			return trial, nil
		}
		if isIncompleteDuration(latest) || hasNotExecutedRequest(latest) || hasInterruptedTrial(latest) {
			return trial, latest
		}
	}
	return nil, nil
}

func capacityScanStopped(plan map[string]any, runs []*analysis.BatchRun) bool {
	if asString(asMap(plan["experiment"])["capacity_stop"]) != "first_failed_request" {
		return false
	}
	for _, r := range runs {
		if r == nil || r.Trial == nil {
			continue
		}
		if asString(r.Trial.Summary["stop_reason"]) != "plan_finished" {
			return true
		}
		for _, req := range r.Trial.Requests {
			if asString(req["execution_state"]) != "completed" {
				return true
			}
		}
	}
	return false
}

func hasSummaryDuration(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil || r.Trial.Summary == nil {
		return false
	}
	_, exists := r.Trial.Summary["duration"]
	return exists
}

func isIncompleteDuration(r *analysis.BatchRun) bool {
	if !hasSummaryDuration(r) {
		return false
	}
	dur := asMap(r.Trial.Summary["duration"])
	return dur == nil || !asBool(dur["window_completed"])
}

func hasNotExecutedRequest(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil {
		return false
	}
	for _, req := range r.Trial.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			return true
		}
	}
	return false
}

func hasInterruptedTrial(r *analysis.BatchRun) bool {
	if r == nil || r.Trial == nil || hasSummaryDuration(r) {
		return false
	}
	for _, req := range r.Trial.Requests {
		switch asString(req["execution_state"]) {
		case "invalid", "cancelled":
			return true
		}
	}
	stopReason := asString(r.Trial.Summary["stop_reason"])
	return stopReason != "" && stopReason != "plan_finished"
}

func canonicalResumePath(p string, evalFn func(string) (string, error)) (string, error) {
	resolved, err := evidence.ResolvePath(p)
	if err != nil {
		return "", err
	}
	if evalFn != nil {
		if eval, evalErr := evalFn(resolved); evalErr == nil {
			return filepath.Clean(eval), nil
		}
	}
	return resolved, nil
}

func resolveResumeSource(history PlanHistory, fromRun string) (*analysis.BatchRun, error) {
	return resolveResumeSourceWithEval(history, fromRun, filepath.EvalSymlinks)
}

func resolveResumeSourceWithEval(
	history PlanHistory, fromRun string, evalFn func(string) (string, error),
) (*analysis.BatchRun, error) {
	if fromRun == "" {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	resolvedFrom, err := canonicalResumePath(fromRun, evalFn)
	if err != nil {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	if history.Root != "" {
		resolvedRuns, rErr := canonicalResumePath(evidence.JoinRaw(history.Root, "runs"), evalFn)
		if rErr != nil || filepath.Dir(resolvedFrom) != resolvedRuns {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
	}
	for _, r := range history.Runs {
		if r == nil {
			continue
		}
		rp, rErr := canonicalResumePath(r.Path, evalFn)
		if rErr == nil && rp == resolvedFrom {
			return r, nil
		}
	}
	return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
}

func isSameWorkload(plan map[string]any, previous *analysis.BatchRun, workloadID string) bool {
	if previous == nil || previous.Trial == nil {
		return false
	}
	prevTID := asString(previous.Trial.Run["trial_id"])
	for _, t := range asMapSlice(plan["trials"]) {
		if asString(t["trial_id"]) == prevTID && asString(t["workload_id"]) == workloadID {
			return true
		}
	}
	return false
}

func workloadRequiresFreshProcess(workloads map[string]*config.LoadedConfig, previous *analysis.BatchRun, sameWorkload bool, workloadID string) bool {
	if workloads != nil {
		if loaded := workloads[workloadID]; loaded != nil && loaded.Config != nil {
			return asBool(asMap(loaded.Config["execution"])["require_fresh_process"])
		}
	}
	if sameWorkload && previous != nil && previous.Trial != nil && previous.Trial.Config != nil {
		return asBool(asMap(previous.Trial.Config["execution"])["require_fresh_process"])
	}
	return false
}

func selectWorkloadTrials(plan map[string]any, pending map[string]any, workloadID string, isResume, freshProcess bool) []map[string]any {
	if isResume {
		return []map[string]any{pending}
	}
	pendingID := asString(pending["trial_id"])
	trials := asMapSlice(plan["trials"])
	start := -1
	for i, t := range trials {
		if asString(t["trial_id"]) == pendingID {
			start = i
			break
		}
	}
	if start < 0 {
		return []map[string]any{pending}
	}
	selected := make([]map[string]any, 0)
	for i := start; i < len(trials); i++ {
		t := trials[i]
		if asString(t["workload_id"]) != workloadID {
			break
		}
		selected = append(selected, t)
	}
	if len(selected) == 0 {
		return []map[string]any{pending}
	}
	if freshProcess && len(selected) > 1 {
		selected = selected[:1]
	}
	return selected
}
