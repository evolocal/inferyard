package runtime

import (
	"path/filepath"
	"slices"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func NextTrialSelection(plan M, history PlanHistory, handoff HandoffOptions) (NextTrialDecision, error) {
	if history.ComparisonStop != nil {
		return NextTrialDecision{ExitCode: 3, State: "comparison_history_stopped", ComparisonStop: history.ComparisonStop}, nil
	}
	if asString(asMap(plan["experiment"])["capacity_stop"]) == "first_failed_request" && slices.ContainsFunc(history.Runs, func(r *analysis.BatchRun) bool {
		return r != nil && r.Trial != nil && (asString(r.Trial.Summary["stop_reason"]) != "plan_finished" || slices.ContainsFunc(r.Trial.Requests, func(req M) bool { return asString(req["execution_state"]) != "completed" }))
	}) {
		return NextTrialDecision{ExitCode: 3, State: "capacity_scan_stopped"}, nil
	}
	pending, interrupted := nextPendingTrial(plan, history.Runs)
	if interrupted != nil && interrupted.Trial != nil && interrupted.Trial.Summary != nil {
		if _, hasDur := interrupted.Trial.Summary["duration"]; hasDur {
			return NextTrialDecision{ExitCode: 3, State: "duration_requires_new_window", Trial: pending, InterruptedRun: interrupted, NextTrialPayload: pending}, nil
		}
	}
	isResume := handoff.Resume || handoff.FromRun != ""
	var resumeCases []string
	if isResume {
		source, err := resolveResumeSource(history, handoff.FromRun)
		if err != nil {
			return NextTrialDecision{}, err
		}
		if pending == nil || interrupted == nil || asString(source.Trial.Run["run_id"]) != asString(interrupted.Trial.Run["run_id"]) {
			return NextTrialDecision{}, preflightErr("resume_requires_latest_unfinished_run")
		}
		if resumeCases, err = analysis.ResumeSelection(source.Trial); err != nil {
			return NextTrialDecision{}, err
		}
	} else if pending == nil {
		rem, err := remainingBudget(plan, history)
		return NextTrialDecision{ExitCode: 0, State: "finished", RemainingBudgetSeconds: rem}, err
	} else if interrupted != nil {
		hasNotExec := slices.ContainsFunc(interrupted.Trial.Requests, func(req M) bool { return asString(req["execution_state"]) == "not_executed" })
		return NextTrialDecision{ExitCode: 3, State: pick(hasNotExec, "resume_required", "interrupted"), Trial: pending, InterruptedRun: interrupted, NextTrialPayload: M{"trial_id": pending["trial_id"], "from_run": interrupted.Path}}, nil
	}
	workloadID := asString(pending["workload_id"])
	switch {
	case handoff.WorkloadID != "" && handoff.WorkloadID != workloadID:
		return NextTrialDecision{}, preflightErr("workload_is_not_next_in_frozen_plan")
	case (handoff.EndpointURL == "") != (handoff.ServerPID == nil):
		return NextTrialDecision{}, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	var previous *analysis.BatchRun
	if n := len(history.Runs); n > 0 {
		previous = history.Runs[n-1]
	}
	sameWorkload := previous != nil && previous.Trial != nil && trialWorkloadID(plan, asString(previous.Trial.Run["trial_id"])) == workloadID
	var execCfg M
	if loaded := handoff.Workloads[workloadID]; loaded != nil && loaded.Config != nil {
		execCfg = asMap(loaded.Config["execution"])
	} else if sameWorkload && previous != nil && previous.Trial != nil {
		execCfg = asMap(previous.Trial.Config["execution"])
	}
	freshProcess := asBool(execCfg["require_fresh_process"])
	dec := NextTrialDecision{Trial: pending, WorkloadID: workloadID, SameWorkload: sameWorkload, FreshProcess: freshProcess, PreviousRun: previous}
	if previous != nil && (!sameWorkload || freshProcess) && (handoff.WorkloadID == "" || handoff.HandoffNote == "" || handoff.ServerPID == nil || handoff.EndpointURL == "") {
		dec.ExitCode, dec.State, dec.NextTrialPayload = 3, "awaiting_handoff", M{"trial_id": pending["trial_id"], "workload_id": workloadID, "required": slices.Clone(requiredHandoffFlags)}
		return dec, nil
	}
	dec.SelectedTrials = selectWorkloadTrials(plan, pending, workloadID, isResume, freshProcess)
	rem, err := remainingBudget(plan, history)
	if err != nil {
		return NextTrialDecision{}, err
	}
	if rem <= 0 {
		dec.ExitCode, dec.State, dec.NextTrialPayload = 3, "budget_exhausted", pending
		return dec, nil
	}
	dec.State, dec.InterruptedRun, dec.ResumeCaseIDs, dec.RemainingBudgetSeconds = "ready", interrupted, resumeCases, rem
	return dec, nil
}

func trialWorkloadID(plan M, trialID string) string {
	return asString(findByKey(asMapSlice(plan["trials"]), "trial_id", trialID)["workload_id"])
}

func nextPendingTrial(plan M, runs []*analysis.BatchRun) (M, *analysis.BatchRun) {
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
		_, hasDur := latest.Trial.Summary["duration"]
		sr := asString(latest.Trial.Summary["stop_reason"])
		if (hasDur && !asBool(asMap(latest.Trial.Summary["duration"])["window_completed"])) ||
			slices.ContainsFunc(latest.Trial.Requests, func(req M) bool {
				s := asString(req["execution_state"])
				return s == "not_executed" || (!hasDur && (s == "invalid" || s == "cancelled"))
			}) || (!hasDur && sr != "" && sr != "plan_finished") {
			return trial, latest
		}
	}
	return nil, nil
}

func resolveResumeSource(history PlanHistory, fromRun string) (*analysis.BatchRun, error) {
	return resolveResumeSourceWithEval(history, fromRun, filepath.EvalSymlinks)
}

func resolveResumeSourceWithEval(history PlanHistory, fromRun string, evalFn func(string) (string, error)) (*analysis.BatchRun, error) {
	canon := func(p string) (string, error) {
		resolved, err := evidence.ResolvePath(p)
		if err == nil && evalFn != nil {
			if eval, eErr := evalFn(resolved); eErr == nil {
				return filepath.Clean(eval), nil
			}
		}
		return resolved, err
	}
	resolvedFrom, err := canon(fromRun)
	if fromRun == "" || err != nil {
		return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
	}
	if history.Root != "" {
		if resolvedRuns, rErr := canon(evidence.JoinRaw(history.Root, "runs")); rErr != nil || filepath.Dir(resolvedFrom) != resolvedRuns {
			return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
		}
	}
	for _, r := range history.Runs {
		if r != nil {
			if rp, rErr := canon(r.Path); rErr == nil && rp == resolvedFrom {
				return r, nil
			}
		}
	}
	return nil, evidence.NewEvidenceError("resume_source_not_in_batch")
}

func selectWorkloadTrials(plan, pending M, workloadID string, isResume, freshProcess bool) []M {
	pendingID, trials := asString(pending["trial_id"]), asMapSlice(plan["trials"])
	start := slices.IndexFunc(trials, func(t M) bool { return asString(t["trial_id"]) == pendingID })
	if isResume || start < 0 {
		return []M{pending}
	}
	var selected []M
	for i := start; i < len(trials) && asString(trials[i]["workload_id"]) == workloadID; i++ {
		selected = append(selected, trials[i])
	}
	return pick(len(selected) == 0, []M{pending}, pick(freshProcess && len(selected) > 1, selected[:1], selected))
}

func requireExecutionSupport(plan M, workloads map[string]*config.LoadedConfig) error {
	exp := asMap(plan["experiment"])
	if !evidence.ValuesEqual(asMap(exp["definition_versions"]), M{"measurement": "phase2.v1", "scoring": scoring.ScorerVersion, "comparison": "phase2.v1"}) {
		return &evidence.ContractError{Field: "experiment.definition_versions", Reason: "unsupported execution definitions"}
	}
	supported := adapters.SupportedAdapters()
	for _, w := range asMapSlice(exp["workloads"]) {
		if loaded := workloads[asString(w["workload_id"])]; loaded == nil || loaded.Config == nil || !slices.Contains(supported, asString(asMap(loaded.Config["engine"])["adapter"])) {
			return &evidence.ContractError{Field: "config.engine.adapter", Reason: "adapter is not implemented"}
		}
	}
	return nil
}

func trialFor(plan M, trialID string) (M, error) {
	if t := findByKey(asMapSlice(plan["trials"]), "trial_id", trialID); t != nil {
		return t, nil
	}
	return nil, evidence.NewEvidenceError("trial_not_in_plan")
}

func validateTrialSelection(plan, trial, bundle M, trialID string, resumeCaseIDs []string, parent *analysis.TrialData) ([]string, error) {
	caseOrder, bundleCases := toStringSlice(trial["case_order"]), casesByID(bundle)
	selected := pick(len(resumeCaseIDs) > 0, append([]string(nil), resumeCaseIDs...), caseOrder)
	ordered := make([]string, 0, len(selected))
	for _, cid := range caseOrder {
		if slices.Contains(selected, cid) {
			ordered = append(ordered, cid)
		}
	}
	switch {
	case len(selected) == 0 || hasDup(selected):
		return nil, evidence.NewEvidenceError("invalid_trial_selection")
	case !slices.Equal(selected, ordered):
		return nil, evidence.NewEvidenceError("selection_changes_frozen_order")
	case slices.ContainsFunc(selected, func(cid string) bool { return bundleCases[cid] == nil }):
		return nil, evidence.NewEvidenceError("selection_case_absent")
	case len(resumeCaseIDs) > 0 && parent == nil:
		return nil, evidence.NewEvidenceError("resume_requires_parent_evidence")
	case parent != nil && asString(parent.Run["plan_sha256"]) != asString(plan["plan_sha256"]):
		return nil, evidence.NewEvidenceError("parent_plan_mismatch")
	}
	if len(resumeCaseIDs) > 0 {
		var unexecuted []string
		for _, req := range parent.Requests {
			if asString(req["execution_state"]) == "not_executed" {
				unexecuted = append(unexecuted, asString(req["case_id"]))
			}
		}
		switch {
		case asString(parent.Run["trial_id"]) != trialID:
			return nil, evidence.NewEvidenceError("resume_trial_mismatch")
		case !slices.Equal(selected, unexecuted):
			return nil, evidence.NewEvidenceError("resume_must_select_all_and_only_unexecuted")
		}
	} else if parent != nil {
		prev, err := trialFor(plan, asString(parent.Run["trial_id"]))
		if err != nil {
			return nil, err
		}
		prevRep, _ := strictInt64(prev["repeat_index"])
		curRep, _ := strictInt64(trial["repeat_index"])
		if asString(prev["workload_id"]) != asString(trial["workload_id"]) || prevRep+1 != curRep {
			return nil, evidence.NewEvidenceError("repeat_parent_mismatch")
		}
	}
	return selected, nil
}
