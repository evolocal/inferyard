package runtime

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
)

func TestPropBatchStateSelectionInterruptedAndContiguousSlice(t *testing.T) {
	reqStates := []string{"completed", "not_executed", "invalid", "cancelled", "failed"}
	stopReasons := []string{"", "plan_finished", "user_cancelled", "trial_wall_budget_exhausted", "safety_tripped"}
	workloads := []string{"A", "B", "C"}

	rapid.Check(t, func(rt *rapid.T) {
		nTrials := rapid.IntRange(2, 10).Draw(rt, "nTrials")
		planTrials := make([]any, nTrials)
		wids := make([]string, nTrials)
		repCount := map[string]int64{}
		for i := 0; i < nTrials; i++ {
			w := rapid.SampledFrom(workloads).Draw(rt, fmt.Sprintf("wid_%d", i))
			wids[i] = w
			planTrials[i] = map[string]any{
				"trial_id":             fmt.Sprintf("t-%d", i),
				"workload_id":          w,
				"repeat_index":         repCount[w],
				"total_budget_seconds": float64(10),
			}
			repCount[w]++
		}
		plan := map[string]any{
			"experiment": map[string]any{
				"budget": map[string]any{"max_wall_seconds": float64(10000)},
			},
			"trials": planTrials,
		}

		pendingIdx := rapid.IntRange(0, nTrials-1).Draw(rt, "pendingIdx")
		pendingTrial := planTrials[pendingIdx].(map[string]any)
		isResume := rapid.Bool().Draw(rt, "isResume")
		freshProcess := rapid.Bool().Draw(rt, "freshProcess")
		selected := selectWorkloadTrials(plan, pendingTrial, wids[pendingIdx], isResume, freshProcess)

		wantEnd := pendingIdx + 1
		if !isResume && !freshProcess {
			for wantEnd < nTrials && wids[wantEnd] == wids[pendingIdx] {
				wantEnd++
			}
		}
		if len(selected) != wantEnd-pendingIdx {
			rt.Fatalf("selectWorkloadTrials(idx=%d wid=%s resume=%v fresh=%v wids=%v) len=%d, want %d",
				pendingIdx, wids[pendingIdx], isResume, freshProcess, wids, len(selected), wantEnd-pendingIdx)
		}
		for k, st := range selected {
			wantTID := fmt.Sprintf("t-%d", pendingIdx+k)
			if asString(st["trial_id"]) != wantTID {
				rt.Fatalf("selectWorkloadTrials[%d]=%q, want contiguous %q (wids=%v)", k, st["trial_id"], wantTID, wids)
			}
		}

		hasDur := rapid.Bool().Draw(rt, "hasDur")
		durComplete := rapid.Bool().Draw(rt, "durComplete")
		stopReason := rapid.SampledFrom(stopReasons).Draw(rt, "stopReason")
		nReqs := rapid.IntRange(1, 4).Draw(rt, "nReqs")
		reqs := make([]map[string]any, nReqs)
		hasNotExec := false
		hasInvOrCancel := false
		for i := 0; i < nReqs; i++ {
			st := rapid.SampledFrom(reqStates).Draw(rt, fmt.Sprintf("reqState_%d", i))
			reqs[i] = map[string]any{"case_id": fmt.Sprintf("c%d", i), "execution_state": st}
			if st == "not_executed" {
				hasNotExec = true
			}
			if st == "invalid" || st == "cancelled" {
				hasInvOrCancel = true
			}
		}

		summary := map[string]any{"stop_reason": stopReason}
		if hasDur {
			summary["duration"] = map[string]any{"window_completed": durComplete}
		}
		targetRun := &analysis.BatchRun{
			Path: "/tmp/batch/runs/run-target",
			Trial: &analysis.TrialData{
				Run:      map[string]any{"run_id": "run-target", "trial_id": fmt.Sprintf("t-%d", pendingIdx)},
				Summary:  summary,
				Requests: reqs,
			},
		}

		wantInterrupted := !hasDur && (hasInvOrCancel || (stopReason != "" && stopReason != "plan_finished"))

		runs := make([]*analysis.BatchRun, 0, pendingIdx+1)
		for i := 0; i < pendingIdx; i++ {
			runs = append(runs, &analysis.BatchRun{
				Path: fmt.Sprintf("/tmp/batch/runs/run-%d", i),
				Trial: &analysis.TrialData{
					Run:      map[string]any{"run_id": fmt.Sprintf("run-%d", i), "trial_id": fmt.Sprintf("t-%d", i)},
					Summary:  map[string]any{"stop_reason": "plan_finished"},
					Requests: []map[string]any{{"case_id": "c0", "execution_state": "completed"}},
				},
			})
		}
		runs = append(runs, targetRun)

		gotPending, gotInt := nextPendingTrial(plan, runs)
		needsAttention := (hasDur && !durComplete) || hasNotExec || wantInterrupted
		if needsAttention {
			if gotPending == nil || asString(gotPending["trial_id"]) != fmt.Sprintf("t-%d", pendingIdx) || gotInt != targetRun {
				rt.Fatalf("nextPendingTrial missed unfinished trial %d: pending=%v int=%v", pendingIdx, gotPending, gotInt)
			}
			dec, err := NextTrialSelection(plan, PlanHistory{Runs: runs}, HandoffOptions{})
			if err != nil {
				rt.Fatalf("NextTrialSelection err=%v", err)
			}
			if hasDur {
				if dec.State != "duration_requires_new_window" {
					rt.Fatalf("duration unfinished got state=%q, want duration_requires_new_window", dec.State)
				}
			} else {
				wantState := "interrupted"
				if hasNotExec {
					wantState = "resume_required"
				}
				if dec.State != wantState || dec.ExitCode != 3 {
					rt.Fatalf("NextTrialSelection(hasNotExec=%v wantInt=%v) got (%q, %d), want (%q, 3)",
						hasNotExec, wantInterrupted, dec.State, dec.ExitCode, wantState)
				}
			}
		} else if pendingIdx+1 < nTrials {
			if gotPending == nil || asString(gotPending["trial_id"]) != fmt.Sprintf("t-%d", pendingIdx+1) || gotInt != nil {
				rt.Fatalf("nextPendingTrial did not advance to t-%d: pending=%v int=%v", pendingIdx+1, gotPending, gotInt)
			}
		} else if gotPending != nil || gotInt != nil {
			rt.Fatalf("all trials completed yet nextPendingTrial returned pending=%v int=%v", gotPending, gotInt)
		}
	})
}

func TestPropResumeSourcePathAliasCanonicalizationBoundary(t *testing.T) {
	base, err := evidence.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatalf("ResolvePath: %v", err)
	}
	realRoot := filepath.Join(base, "real-batch-root")
	aliasRoot := filepath.Join(base, "ALIAS~1")

	evalFn := func(p string) (string, error) {
		clean := filepath.Clean(p)
		if clean == aliasRoot {
			return realRoot, nil
		}
		prefix := aliasRoot + string(filepath.Separator)
		if strings.HasPrefix(clean, prefix) {
			return filepath.Join(realRoot, strings.TrimPrefix(clean, prefix)), nil
		}
		return clean, nil
	}

	rapid.Check(t, func(rt *rapid.T) {
		k := rapid.IntRange(1, 5).Draw(rt, "kRuns")
		runs := make([]*analysis.BatchRun, k)
		runIDs := make([]string, k)
		for i := 0; i < k; i++ {
			rid := fmt.Sprintf("run-%d-%s", i, rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, fmt.Sprintf("rid_%d", i)))
			runIDs[i] = rid
			storeRoot := realRoot
			if rapid.Bool().Draw(rt, fmt.Sprintf("storeViaAlias_%d", i)) {
				storeRoot = aliasRoot
			}
			runs[i] = &analysis.BatchRun{
				Path: filepath.Join(storeRoot, "runs", rid),
				Trial: &analysis.TrialData{
					Run: map[string]any{"run_id": rid},
				},
			}
		}

		histRoot := realRoot
		if rapid.Bool().Draw(rt, "histRootAlias") {
			histRoot = aliasRoot
		}
		history := PlanHistory{Root: histRoot, Runs: runs}

		targetIdx := rapid.IntRange(0, k-1).Draw(rt, "targetIdx")
		fromKind := rapid.SampledFrom([]string{
			"canonical_match", "alias_match", "missing_in_runs", "outside_root", "nested_subdir", "empty",
		}).Draw(rt, "fromKind")

		var fromRun string
		var wantRun *analysis.BatchRun
		switch fromKind {
		case "canonical_match":
			fromRun = filepath.Join(realRoot, "runs", runIDs[targetIdx])
			wantRun = runs[targetIdx]
		case "alias_match":
			fromRun = filepath.Join(aliasRoot, "runs", runIDs[targetIdx])
			wantRun = runs[targetIdx]
		case "missing_in_runs":
			fromRun = filepath.Join(realRoot, "runs", "nonexistent-run")
		case "outside_root":
			fromRun = filepath.Join(base, "other-batch", "runs", runIDs[targetIdx])
		case "nested_subdir":
			fromRun = filepath.Join(realRoot, "runs", runIDs[targetIdx], "nested")
		case "empty":
			fromRun = ""
		}

		got, err := resolveResumeSourceWithEval(history, fromRun, evalFn)
		if wantRun != nil {
			if err != nil || got != wantRun {
				rt.Fatalf("fromKind=%s fromRun=%q: got (%v, %v), want %v", fromKind, fromRun, got, err, wantRun)
			}
			gotAlias, err1 := resolveResumeSourceWithEval(history, filepath.Join(aliasRoot, "runs", runIDs[targetIdx]), evalFn)
			gotReal, err2 := resolveResumeSourceWithEval(history, filepath.Join(realRoot, "runs", runIDs[targetIdx]), evalFn)
			if err1 != nil || err2 != nil || gotAlias != wantRun || gotReal != wantRun {
				rt.Fatalf("alias vs canonical parity failed: alias=(%v,%v) real=(%v,%v)", gotAlias, err1, gotReal, err2)
			}
			return
		}
		var evErr *evidence.EvidenceError
		if !errors.As(err, &evErr) || evErr.Code != "resume_source_not_in_batch" {
			rt.Fatalf("fromKind=%s fromRun=%q: got (%v, %v), want EvidenceError(resume_source_not_in_batch)", fromKind, fromRun, got, err)
		}
	})
}
