package analysis

import (
	"fmt"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func buildPropComparisonPlan(rt *rapid.T, bundleKeys []string) (map[string]any, []ComparisonSlot) {
	workloads := make([]any, 0, ComparisonBlocks*len(bundleKeys))
	trials := make([]any, 0, ComparisonBlocks*len(bundleKeys))
	for block := 1; block <= ComparisonBlocks; block++ {
		side := "a"
		if block%2 == 0 {
			side = "b"
		}
		for _, bkey := range bundleKeys {
			wid := fmt.Sprintf("block-%02d-%s-%s", block, side, bkey)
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
		rt.Fatalf("ComparisonSlots(prop plan) failed: %v", err)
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

func TestPropComparisonHistoryRejectionClassificationPartition(t *testing.T) {
	type wantDiagSpec struct {
		runID  string
		reason string
		detail string
	}

	rapid.Check(t, func(rt *rapid.T) {
		bundleKeys := []string{"core"}
		if rapid.Bool().Draw(rt, "twoBundles") {
			bundleKeys = []string{"core", "svg"}
		}
		plan, slots := buildPropComparisonPlan(rt, bundleKeys)

		nRej := rapid.IntRange(1, 8).Draw(rt, "nRej")
		rejections := make([]map[string]any, 0, nRej)
		wantDiags := make([]wantDiagSpec, 0, nRej)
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
			}).Draw(rt, "rejKind")

			rid := fmt.Sprintf("rej-run-%d", i)
			usedRunIDs[rid] = true
			pathVal := fmt.Sprintf("/runs/%s", rid)
			slotIdx := rapid.IntRange(0, len(slots)-1).Draw(rt, "slotIdx")
			slotTID := slots[slotIdx].TrialID

			switch kind {
			case "unplanned_known":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonUnplannedTrial, "error": "extra trial",
				})
				wantUnplannedCount++
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonUnplannedTrial, "unplanned_run_present"})
			case "unplanned_unknown":
				rejections = append(rejections, map[string]any{
					"trial_id": fmt.Sprintf("rogue-%d", i), "run_id": rid, "path": pathVal,
					"reason": ComparisonUnplannedTrial, "error": "rogue trial",
				})
				wantUnplannedCount++
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonUnplannedTrial, "unplanned_run_present"})
			case "dup_default":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonDuplicateAttempt,
				})
				wantDupCount++
				rejectedPlannedSlots[slotTID] = true
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonDuplicateAttempt, "duplicate_trial_attempt"})
			case "dup_run_id":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonDuplicateAttempt, "detail": "duplicate_run_id",
				})
				wantDupCount++
				rejectedPlannedSlots[slotTID] = true
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonDuplicateAttempt, "duplicate_run_id"})
			case "plan_mismatch":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonRunPlanMismatch, "detail": "ignored_custom",
				})
				wantPlanMismatchCount++
				rejectedPlannedSlots[slotTID] = true
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonRunPlanMismatch, ComparisonRunPlanMismatch})
			case "unreadable":
				rejections = append(rejections, map[string]any{
					"trial_id": slotTID, "run_id": rid, "path": pathVal,
					"reason": ComparisonHistoryIdentityError, "error": "corrupt json",
				})
				wantGenericMismatchCount++
				rejectedPlannedSlots[slotTID] = true
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonHistoryIdentityError, "run_unreadable"})
			case "unknown_unreadable":
				rejections = append(rejections, map[string]any{
					"trial_id": fmt.Sprintf("unknown-%d", i), "run_id": rid, "path": pathVal,
					"reason": ComparisonHistoryIdentityError, "detail": "bad_dir",
				})
				wantDiags = append(wantDiags, wantDiagSpec{rid, ComparisonHistoryIdentityError, "bad_dir"})
			}
		}

		runs := make([]map[string]any, 0, len(slots))
		cleanRunIDByTrial := make(map[string]string, len(slots))
		for i, slot := range slots {
			rid := fmt.Sprintf("clean-run-%d", i)
			if !usedRunIDs[rid] {
				runs = append(runs, makePropComparisonRun(plan, slot.TrialID, rid, "clean"))
				cleanRunIDByTrial[slot.TrialID] = rid
			}
		}

		built := BuildEngineComparisonRunSet(plan, slots, runs, rejections, true)
		rs := asMap(built["run_set"])
		unplanned := asMapSlice(rs["unplanned"])
		dups := asMapSlice(rs["duplicates"])
		mismatched := asMapSlice(rs["mismatched"])

		if len(unplanned) != wantUnplannedCount {
			rt.Fatalf("len(unplanned) = %d, want %d", len(unplanned), wantUnplannedCount)
		}
		if len(dups) != wantDupCount {
			rt.Fatalf("len(duplicates) = %d, want %d", len(dups), wantDupCount)
		}
		if len(mismatched) != wantPlanMismatchCount+wantGenericMismatchCount {
			rt.Fatalf("len(mismatched) = %d, want %d", len(mismatched), wantPlanMismatchCount+wantGenericMismatchCount)
		}
		planMismatchSeen := 0
		for _, m := range mismatched {
			if asString(m["detail"]) == ComparisonRunPlanMismatch {
				planMismatchSeen++
			}
		}
		if planMismatchSeen != wantPlanMismatchCount {
			rt.Fatalf("mismatched detail==run_plan_mismatch count = %d, want %d", planMismatchSeen, wantPlanMismatchCount)
		}

		handoffByTrial := map[string]map[string]any{}
		for _, row := range asMapSlice(asMap(built["handoff"])["slots"]) {
			handoffByTrial[asString(row["trial_id"])] = row
		}
		selectedBundleRunIDs := map[string]bool{}
		for _, rawGrp := range asMap(built["bundles"]) {
			grp := asMap(rawGrp)
			for _, sideKey := range []string{"left", "right"} {
				if ids, ok := toAnySlice(grp[sideKey]); ok {
					for _, id := range ids {
						selectedBundleRunIDs[asString(id)] = true
					}
				}
			}
		}
		for _, slot := range slots {
			hRow := handoffByTrial[slot.TrialID]
			cleanRID := cleanRunIDByTrial[slot.TrialID]
			if rejectedPlannedSlots[slot.TrialID] {
				if asString(hRow["status"]) != "not_selected" || hRow["run_id"] != nil {
					rt.Fatalf("rejected slot %q was selected in handoff: %#v", slot.TrialID, hRow)
				}
				if selectedBundleRunIDs[cleanRID] {
					rt.Fatalf("rejected slot %q clean run %q leaked into bundles", slot.TrialID, cleanRID)
				}
			} else {
				if asString(hRow["status"]) == "not_selected" || asString(hRow["run_id"]) != cleanRID {
					rt.Fatalf("unrejected slot %q missing from handoff selection: %#v", slot.TrialID, hRow)
				}
				if !selectedBundleRunIDs[cleanRID] {
					rt.Fatalf("unrejected slot %q clean run %q missing from bundles", slot.TrialID, cleanRID)
				}
			}
		}

		diags := asMapSlice(built["diagnostics"])
		for _, want := range wantDiags {
			matched := slices.ContainsFunc(diags, func(d map[string]any) bool {
				return asString(d["run_id"]) == want.runID &&
					asString(d["reason"]) == want.reason &&
					asString(d["detail"]) == want.detail
			})
			if !matched {
				rt.Fatalf("missing diagnostic for rejection %+v in diags=%#v", want, diags)
			}
		}
		if built["history_stop"] == nil {
			rt.Fatalf("expected non-nil history_stop when rejections=%d", nRej)
		}
	})
}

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

	rapid.Check(t, func(rt *rapid.T) {
		bundleKeys := []string{"core"}
		if rapid.Bool().Draw(rt, "twoBundles") {
			bundleKeys = []string{"core", "svg"}
		}
		plan, slots := buildPropComparisonPlan(rt, bundleKeys)

		states := make([]string, len(slots))
		runs := []map[string]any{}
		rejections := []map[string]any{}
		runIDsByPos := make([][]string, len(slots))

		for pos, slot := range slots {
			st := slotStateGen.Draw(rt, fmt.Sprintf("slot_%d", pos))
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

		addOutsideBatchRej := rapid.Bool().Draw(rt, "outsideBatchRej")
		if addOutsideBatchRej {
			rejections = append(rejections, map[string]any{
				"trial_id": "rogue-outside-plan",
				"run_id":   "rogue-run",
				"reason":   ComparisonUnplannedTrial,
			})
		}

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
			rt.Fatalf("ComparisonHistoryStop error: %v", err)
		}
		if !wantStop {
			if got != nil {
				rt.Fatalf("ComparisonHistoryStop = %#v, want nil (states=%v)", got, states)
			}
			return
		}
		if got == nil {
			rt.Fatalf("ComparisonHistoryStop = nil, want stop at %s (%s/%s) (states=%v)", wantTrialID, wantReason, wantDetail, states)
		}
		if asString(got["trial_id"]) != wantTrialID {
			rt.Fatalf("stop.trial_id = %q, want %q (states=%v)", asString(got["trial_id"]), wantTrialID, states)
		}
		if asString(got["reason"]) != wantReason {
			rt.Fatalf("stop.reason = %q, want %q (states=%v)", asString(got["reason"]), wantReason, states)
		}
		if asString(got["detail"]) != wantDetail {
			rt.Fatalf("stop.detail = %q, want %q (states=%v)", asString(got["detail"]), wantDetail, states)
		}
		gotSubs, _ := got["subsequent_run_ids"].([]string)
		if !slices.Equal(gotSubs, wantSubs) {
			rt.Fatalf("stop.subsequent_run_ids = %v, want %v (states=%v)", gotSubs, wantSubs, states)
		}
	})
}
