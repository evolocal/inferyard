package analysis

import (
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func buildPropComparisonPlan(t *rapid.T, bundleKeys []string) (map[string]any, []ComparisonSlot) {
	workloads := make([]any, 0, ComparisonBlocks*len(bundleKeys))
	trials := make([]any, 0, ComparisonBlocks*len(bundleKeys))
	for block := 1; block <= ComparisonBlocks; block++ {
		side := comparisonSlotSide(block)
		for _, bkey := range bundleKeys {
			wid := comparisonSlotID(block, side, bkey)
			tid := "trial-" + wid
			workloads = append(workloads, map[string]any{
				"workload_id": wid,
				"repeats":     int64(1),
				"protocol":    map[string]any{"kind": "fixed"},
			})
			trials = append(trials, map[string]any{
				"trial_id":                 tid,
				"workload_id":              wid,
				"repeat_index":             int64(0),
				"requires_service_handoff": true,
			})
		}
	}
	plan := map[string]any{
		"plan_sha256": "plan-sha-prop",
		"experiment": map[string]any{
			"experiment_id":       "exp-prop",
			"definition_versions": map[string]any{"scoring": "phase2.v3"},
			"comparison":          map[string]any{"mode": "engine", "factor": nil},
			"workloads":           workloads,
		},
		"trials": trials,
	}
	slots, err := ComparisonSlots(plan)
	if err != nil {
		t.Fatalf("ComparisonSlots(prop plan) failed: %v", err)
	}
	return plan, slots
}

func makePropComparisonRun(plan map[string]any, trialID, runID, state string) map[string]any {
	exp := asMap(plan["experiment"])
	summary := map[string]any{
		"stop_reason":       "plan_finished",
		"scope_complete":    true,
		"evidence_complete": true,
	}
	reqState := "completed"
	switch state {
	case "cancelled":
		summary["stop_reason"] = "user_cancelled"
		reqState = "cancelled"
	case "failed":
		summary["stop_reason"] = "request_failed"
		reqState = "failed"
	case "incomplete":
		summary["scope_complete"] = false
	}
	return map[string]any{
		"path": "/runs/" + runID,
		"run": map[string]any{
			"trial_id":            trialID,
			"run_id":              runID,
			"plan_sha256":         plan["plan_sha256"],
			"experiment_id":       exp["experiment_id"],
			"definition_versions": exp["definition_versions"],
		},
		"summary": summary,
		"requests": []any{
			map[string]any{"request_id": "r1", "execution_state": reqState},
		},
	}
}

// TestPropComparisonHistoryRejectionClassificationPartition verifies INF-CORE-f5c64d8d-01:
// classifyRunSetRejections, extraRunSetRejections, selectSlotAttempts, and
// BuildEngineComparisonRunSet partition rejections into exact buckets (unplanned,
// duplicates, mismatched with detail="run_plan_mismatch"), block rejected slots
// from selection, and preserve exact reason tags in extraRunSetRejections.
func TestPropComparisonHistoryRejectionClassificationPartition(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bundleKeys := []string{"core"}
		if rapid.Bool().Draw(t, "twoBundles") {
			bundleKeys = []string{"core", "svg"}
		}
		plan, slots := buildPropComparisonPlan(t, bundleKeys)

		nRej := rapid.IntRange(1, 8).Draw(t, "nRej")
		rejections := make([]map[string]any, 0, nRej)
		wantUnplannedCount := 0
		wantDupCount := 0
		wantPlanMismatchCount := 0
		wantGenericMismatchCount := 0
		rejectedPlannedSlots := map[string]bool{}
		usedRunIDs := map[string]bool{}

		for i := range nRej {
			kind := rapid.SampledFrom([]string{
				"unplanned_known",
				"unplanned_unknown",
				"dup_default",
				"dup_run_id",
				"plan_mismatch",
				"unreadable",
				"unknown_unreadable",
			}).Draw(t, "rejKind")

			rid := fmt.Sprintf("rej-run-%d", i)
			usedRunIDs[rid] = true
			pathVal := fmt.Sprintf("/runs/%s", rid)
			slotIdx := rapid.IntRange(0, len(slots)-1).Draw(t, "slotIdx")
			slotTID := slots[slotIdx].TrialID

			switch kind {
			case "unplanned_known":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonUnplannedTrial, "error": "extra trial",
				})
				wantUnplannedCount++
			case "unplanned_unknown":
				rejections = append(rejections, map[string]any{
					"trial_id": fmt.Sprintf("rogue-%d", i), "run_id": rid, "path": pathVal,
					"reason": ComparisonUnplannedTrial, "error": "rogue trial",
				})
				wantUnplannedCount++
			case "dup_default":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonDuplicateAttempt,
				})
				wantDupCount++
				rejectedPlannedSlots[slotTID] = true
			case "dup_run_id":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonDuplicateAttempt, "detail": "duplicate_run_id",
				})
				wantDupCount++
				rejectedPlannedSlots[slotTID] = true
			case "plan_mismatch":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonRunPlanMismatch, "detail": "ignored_custom",
				})
				wantPlanMismatchCount++
				rejectedPlannedSlots[slotTID] = true
			case "unreadable":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonHistoryIdentityError, "error": "corrupt json",
				})
				wantGenericMismatchCount++
				rejectedPlannedSlots[slotTID] = true
			case "unknown_unreadable":
				rejections = append(rejections, map[string]any{
					"trial_id": fmt.Sprintf("unknown-%d", i), "run_id": rid, "path": pathVal,
					"reason": ComparisonHistoryIdentityError, "detail": "bad_dir",
				})
			}
		}

		// Provide one clean valid run for every slot (including rejected slots) to confirm
		// rejected slots are never selected by selectSlotAttempts.
		runs := make([]map[string]any, 0, len(slots))
		for i, slot := range slots {
			rid := fmt.Sprintf("clean-run-%d", i)
			if !usedRunIDs[rid] {
				runs = append(runs, makePropComparisonRun(plan, slot.TrialID, rid, "clean"))
			}
		}

		// Exercise classifyRunSetRejections + selectSlotAttempts directly and via BuildEngineComparisonRunSet.
		bySlot := make(map[string]ComparisonSlot, len(slots))
		expectedTrials := make([]string, len(slots))
		for i, s := range slots {
			bySlot[s.TrialID] = s
			expectedTrials[i] = s.TrialID
		}
		rs := map[string]any{
			"expected_trials": expectedTrials, "observed_runs": []map[string]any{},
			"missing": []map[string]any{}, "unplanned": []map[string]any{},
			"mismatched": []map[string]any{}, "duplicates": []map[string]any{},
		}
		state := &runSetState{
			runSet: rs, seen: map[string]map[string]any{},
			rejected: map[string]bool{}, duplicatePaths: map[runSetDupKey]bool{},
		}
		diags := []map[string]any{}
		byTrial := classifyRunSetRuns(plan, bySlot, runs, state)
		classifyRunSetRejections(bySlot, rejections, state, &diags)
		selected := selectSlotAttempts(slots, byTrial, state, nil)

		unplanned := rs["unplanned"].([]map[string]any)
		dups := rs["duplicates"].([]map[string]any)
		mismatched := rs["mismatched"].([]map[string]any)

		if len(unplanned) != wantUnplannedCount {
			t.Fatalf("len(unplanned) = %d, want %d", len(unplanned), wantUnplannedCount)
		}
		if len(dups) != wantDupCount {
			t.Fatalf("len(duplicates) = %d, want %d", len(dups), wantDupCount)
		}
		if len(mismatched) != wantPlanMismatchCount+wantGenericMismatchCount {
			t.Fatalf("len(mismatched) = %d, want %d", len(mismatched), wantPlanMismatchCount+wantGenericMismatchCount)
		}
		planMismatchSeen := 0
		for _, m := range mismatched {
			if asString(m["detail"]) == ComparisonRunPlanMismatch {
				planMismatchSeen++
			}
		}
		if planMismatchSeen != wantPlanMismatchCount {
			t.Fatalf("mismatched detail==run_plan_mismatch count = %d, want %d", planMismatchSeen, wantPlanMismatchCount)
		}

		for tid := range rejectedPlannedSlots {
			if !state.rejected[tid] {
				t.Fatalf("planned rejected slot %q missing from state.rejected", tid)
			}
			if _, ok := selected[tid]; ok {
				t.Fatalf("rejected slot %q was erroneously returned by selectSlotAttempts", tid)
			}
		}

		// Verify extraRunSetRejections preserves exact reason tags.
		extra := extraRunSetRejections(rs)
		var extraPlanMismatch, extraIdentityErr, extraUnplanned, extraDupRunID int
		for _, row := range extra {
			switch asString(row["reason"]) {
			case ComparisonRunPlanMismatch:
				extraPlanMismatch++
			case ComparisonHistoryIdentityError:
				extraIdentityErr++
			case ComparisonUnplannedTrial:
				extraUnplanned++
			case ComparisonDuplicateAttempt:
				if asString(row["detail"]) != "duplicate_run_id" {
					t.Fatalf("extraRunSetRejections emitted duplicate without duplicate_run_id: %#v", row)
				}
				extraDupRunID++
			default:
				t.Fatalf("unexpected extraRunSetRejections reason: %#v", row)
			}
		}
		if extraPlanMismatch != wantPlanMismatchCount || extraIdentityErr != wantGenericMismatchCount || extraUnplanned != wantUnplannedCount {
			t.Fatalf(
				"extraRunSetRejections counts mismatch: planMismatch=%d/%d identityErr=%d/%d unplanned=%d/%d",
				extraPlanMismatch, wantPlanMismatchCount,
				extraIdentityErr, wantGenericMismatchCount,
				extraUnplanned, wantUnplannedCount,
			)
		}

		// Smoke-check full BuildEngineComparisonRunSet produces identical bucket counts.
		built := BuildEngineComparisonRunSet(plan, slots, runs, rejections, true)
		builtRS := asMap(built["run_set"])
		if len(builtRS["unplanned"].([]map[string]any)) != wantUnplannedCount ||
			len(builtRS["duplicates"].([]map[string]any)) != wantDupCount ||
			len(builtRS["mismatched"].([]map[string]any)) != wantPlanMismatchCount+wantGenericMismatchCount {
			t.Fatalf("BuildEngineComparisonRunSet bucket counts diverged: %#v", builtRS)
		}
	})
}

// TestPropComparisonHistoryStopStrictFrozenSlotOrder verifies INF-CORE-a6e2c024-01:
// ComparisonHistoryStop evaluates slots strictly in frozen slot order so no later
// gap, duplicate, or failure can preempt an earlier stop, and computes the exact
// ordered subsequent_run_ids list from slots strictly after the stopping slot.
func TestPropComparisonHistoryStopStrictFrozenSlotOrder(t *testing.T) {
	slotStateGen := rapid.SampledFrom([]string{
		"missing",
		"single_clean_complete",
		"cancelled",
		"failed",
		"incomplete",
		"duplicate_attempts",
		"rejected",
	})

	rapid.Check(t, func(t *rapid.T) {
		bundleKeys := []string{"core"}
		if rapid.Bool().Draw(t, "twoBundles") {
			bundleKeys = []string{"core", "svg"}
		}
		plan, slots := buildPropComparisonPlan(t, bundleKeys)

		states := make([]string, len(slots))
		runs := []map[string]any{}
		rejections := []map[string]any{}
		runIDsByPos := make([][]string, len(slots))

		for pos, slot := range slots {
			st := slotStateGen.Draw(t, fmt.Sprintf("slot_%d", pos))
			states[pos] = st
			switch st {
			case "single_clean_complete":
				rid := fmt.Sprintf("r-%02d", pos)
				runs = append(runs, makePropComparisonRun(plan, slot.TrialID, rid, "clean"))
				runIDsByPos[pos] = []string{rid}
			case "cancelled", "failed", "incomplete":
				rid := fmt.Sprintf("r-%02d", pos)
				runs = append(runs, makePropComparisonRun(plan, slot.TrialID, rid, st))
				runIDsByPos[pos] = []string{rid}
			case "duplicate_attempts":
				rid1 := fmt.Sprintf("r-%02d-a", pos)
				rid2 := fmt.Sprintf("r-%02d-b", pos)
				runs = append(runs,
					makePropComparisonRun(plan, slot.TrialID, rid1, "clean"),
					makePropComparisonRun(plan, slot.TrialID, rid2, "clean"),
				)
				runIDsByPos[pos] = []string{rid1, rid2}
			case "rejected":
				rejections = append(rejections, map[string]any{
					"trial_id": slot.TrialID,
					"run_id":   fmt.Sprintf("rej-%02d", pos),
					"path":     fmt.Sprintf("/runs/rej-%02d", pos),
					"reason":   ComparisonHistoryIdentityError,
					"detail":   "run_unreadable",
				})
			}
		}

		addOutsideBatchRej := rapid.Bool().Draw(t, "outsideBatchRej")
		if addOutsideBatchRej {
			rejections = append(rejections, map[string]any{
				"trial_id": "rogue-outside-plan",
				"run_id":   "rogue-run",
				"reason":   ComparisonUnplannedTrial,
			})
		}

		// Compute reference expected earliest stop in strict frozen slot order.
		wantStop := false
		wantTrialID := ""
		wantReason := ""
		wantDetail := ""
		wantSubs := []string{}

		laterFrom := func(pos int) []string {
			out := []string{}
			for j := pos + 1; j < len(slots); j++ {
				out = append(out, runIDsByPos[j]...)
			}
			return out
		}

		for pos, slot := range slots {
			later := laterFrom(pos)
			switch states[pos] {
			case "rejected":
				wantStop = true
				wantTrialID = slot.TrialID
				wantReason = ComparisonHistoryIdentityError
				wantDetail = "run_unreadable"
				wantSubs = later
			case "duplicate_attempts":
				wantStop = true
				wantTrialID = slot.TrialID
				wantReason = ComparisonHistoryIdentityError
				wantDetail = "duplicate_trial_attempt"
				wantSubs = later
			case "cancelled":
				wantStop = true
				wantTrialID = slot.TrialID
				wantReason = ComparisonHistoryCancelled
				wantDetail = "user_cancelled"
				wantSubs = later
			case "failed":
				wantStop = true
				wantTrialID = slot.TrialID
				wantReason = ComparisonHistoryFailed
				wantDetail = "request_failed"
				wantSubs = later
			case "incomplete":
				wantStop = true
				wantTrialID = slot.TrialID
				wantReason = ComparisonHistoryIncomplete
				wantDetail = "incomplete_success"
				wantSubs = later
			case "missing":
				if len(later) > 0 {
					wantStop = true
					wantTrialID = slot.TrialID
					wantReason = ComparisonHistoryIdentityError
					wantDetail = "subsequent_run_present"
					wantSubs = later
				}
			}
			if wantStop {
				break
			}
		}
		if !wantStop && addOutsideBatchRej {
			wantStop = true
			wantTrialID = "rogue-outside-plan"
			wantReason = ComparisonHistoryIdentityError
			wantDetail = "rejection_outside_planned_slots"
			wantSubs = []string{}
		}

		got, err := ComparisonHistoryStop(plan, runs, rejections)
		if err != nil {
			t.Fatalf("ComparisonHistoryStop error: %v", err)
		}
		if !wantStop {
			if got != nil {
				t.Fatalf("ComparisonHistoryStop = %#v, want nil (states=%v)", got, states)
			}
			return
		}
		if got == nil {
			t.Fatalf("ComparisonHistoryStop = nil, want stop at %s (%s/%s) (states=%v)", wantTrialID, wantReason, wantDetail, states)
		}
		if asString(got["trial_id"]) != wantTrialID {
			t.Fatalf("stop.trial_id = %q, want %q (states=%v)", asString(got["trial_id"]), wantTrialID, states)
		}
		if asString(got["reason"]) != wantReason {
			t.Fatalf("stop.reason = %q, want %q (states=%v)", asString(got["reason"]), wantReason, states)
		}
		if asString(got["detail"]) != wantDetail {
			t.Fatalf("stop.detail = %q, want %q (states=%v)", asString(got["detail"]), wantDetail, states)
		}
		gotSubs, _ := got["subsequent_run_ids"].([]string)
		if !slices.Equal(gotSubs, wantSubs) {
			t.Fatalf("stop.subsequent_run_ids = %v, want %v (states=%v)", gotSubs, wantSubs, states)
		}
	})
}
