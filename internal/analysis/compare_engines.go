package analysis

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	ComparisonPlanDefinition         = config.ComparisonPlanDefinition
	ComparisonBlocks                 = config.ComparisonBlocks
	EngineComparisonV1Definition     = "engine-comparison.v1"
	EngineComparisonV2Definition     = "engine-comparison.v2"
	engineComparisonMinBlocks        = 3
	ComparisonPlanRequired           = "comparison_plan_required"
	ComparisonHistoryCancelled       = "comparison_history_cancelled"
	ComparisonHistoryFailed          = "comparison_history_failed"
	ComparisonHistoryIncomplete      = "comparison_history_incomplete"
	ComparisonPlanHashMismatch       = "comparison_plan_hash_mismatch"
	ComparisonPlannedRunMissing      = "planned_run_missing"
	ComparisonHandoffMissing         = "comparison_handoff_missing"
	ComparisonHandoffBroken          = "comparison_handoff_broken"
	ComparisonHandoffSlotMismatch    = "comparison_handoff_slot_mismatch"
	ComparisonServiceIdentityMissing = "comparison_service_identity_missing"
	ComparisonServiceIdentityInvalid = "comparison_service_identity_invalid"
	ComparisonServiceNotReplaced     = "comparison_service_not_replaced"
)

type ComparisonSlot = config.ComparisonSlot

type engineMetricSpec struct {
	name, metricID, crossDisplayMsg string
	higherIsBetter, crossJudged     bool
}

var (
	engineSideScopeKeys = []string{"model", "engine", "generation", "conditions", "execution", "safety"}
	structuralColdCache = map[string]string{"mlx-lm": "formal_server_no_prompt_cache_reuse", "omlx": "formal_server_no_prompt_cache_reuse"}
	engineBlockMetrics  = []engineMetricSpec{
		{"first_content_ms", "L01", "display_only_first_output_token_not_aligned", false, false},
		{"first_body_text_ms", "L09", "", false, true},
		{"e2e_ms", "L03", "display_only_output_length_unmatched", false, false},
		{"output_tokens_per_second", "L04", "display_only_output_length_unmatched", true, false},
		{"client_decode_interval_ms", "L08", "", false, true},
	}
)

func ComparisonSlots(plan map[string]any) ([]ComparisonSlot, error) {
	return config.ComparisonSlots(plan)
}
func IsComparisonPlan(plan map[string]any) bool { return config.IsComparisonPlan(plan) }
func SlotLabel(s ComparisonSlot) map[string]any {
	return map[string]any{"trial_id": s.TrialID, "workload_id": s.WorkloadID, "block": s.Block, "side": s.Side, "bundle_key": s.BundleKey}
}
func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
func appendCompDiag(diags *[]map[string]any, reason string, fields map[string]any) {
	row := map[string]any{"reason": reason}
	for k, v := range fields {
		if v != nil {
			row[k] = v
		}
	}
	if !slices.ContainsFunc(*diags, func(e map[string]any) bool { return deepEqualJSON(e, row) }) {
		*diags = append(*diags, row)
	}
}
func makeCompStop(slot ComparisonSlot, entry map[string]any, reason, detail string, subs []string, runID, errObj any) map[string]any {
	if runID == nil && entry != nil {
		runID = asMap(entry["run"])["run_id"]
	}
	out := SlotLabel(slot)
	out["reason"], out["detail"], out["subsequent_run_ids"] = reason, detail, nonNilStrs(subs)
	if runID != nil {
		out["run_id"] = runID
	}
	if errObj != nil {
		out["error"] = errObj
	}
	return out
}

func ComparisonHistoryStop(plan map[string]any, runs, rejections []map[string]any) (map[string]any, error) {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return nil, err
	}
	byTrial, rejByTrial, planned := map[string][]map[string]any{}, map[string][]map[string]any{}, map[string]bool{}
	for _, s := range slots {
		planned[s.TrialID] = true
	}
	for _, e := range runs {
		k := fmtScalarStr(asMap(e["run"])["trial_id"])
		byTrial[k] = append(byTrial[k], e)
	}
	for _, r := range rejections {
		if r["trial_id"] != nil {
			k := fmtScalarStr(r["trial_id"])
			rejByTrial[k] = append(rejByTrial[k], r)
		}
	}
	laterIDs := func(pos int) []string {
		out := []string{}
		for _, s := range slots[pos+1:] {
			for _, e := range byTrial[s.TrialID] {
				out = append(out, fmtScalarStr(asMap(e["run"])["run_id"]))
			}
		}
		return out
	}
	rejKey := func(r map[string]any) string {
		prefix := "1"
		if asString(r["reason"]) == ComparisonDuplicateAttempt {
			prefix = "2"
		}
		s := func(v any) string {
			if isTruthy(v) {
				return fmtScalarStr(v)
			}
			return ""
		}
		return prefix + "\x00" + s(r["detail"]) + "\x00" + s(r["run_id"]) + "\x00" + s(r["path"])
	}
	for pos, slot := range slots {
		if rejs := rejByTrial[slot.TrialID]; len(rejs) > 0 {
			chosen := slices.MinFunc(rejs, func(a, b map[string]any) int {
				if ka, kb := rejKey(a), rejKey(b); ka < kb {
					return -1
				} else if ka > kb {
					return 1
				}
				return 0
			})
			det := asString(chosen["detail"])
			if det == "" {
				det = asString(asMap(chosen["error"])["reason"])
				if det == "" {
					det = asString(chosen["reason"])
				}
			}
			errOut := chosen["error"]
			if errOut == nil {
				errOut = map[string]any{"reason": det}
			}
			return makeCompStop(slot, nil, ComparisonHistoryIdentityError, det, laterIDs(pos), chosen["run_id"], errOut), nil
		}
		if attempts := byTrial[slot.TrialID]; len(attempts) > 0 {
			later := laterIDs(pos)
			if len(attempts) != 1 {
				return makeCompStop(slot, attempts[0], ComparisonHistoryIdentityError, "duplicate_trial_attempt", later, nil, nil), nil
			}
			sum, stopR := asMap(attempts[0]["summary"]), asString(asMap(attempts[0]["summary"])["stop_reason"])
			hasCancel, hasFail, hasNonComp := false, false, false
			for _, r := range asMapSlice(attempts[0]["requests"]) {
				switch asString(r["execution_state"]) {
				case "cancelled":
					hasCancel, hasNonComp = true, true
				case "failed", "invalid", "not_executed":
					hasFail, hasNonComp = true, true
				case "completed":
				default:
					hasNonComp = true
				}
			}
			if stopR == "user_cancelled" || hasCancel {
				return makeCompStop(slot, attempts[0], ComparisonHistoryCancelled, "user_cancelled", later, nil, nil), nil
			}
			if stopR != "plan_finished" || hasFail {
				det := stopR
				if det == "plan_finished" {
					det = "failed_request"
				}
				return makeCompStop(slot, attempts[0], ComparisonHistoryFailed, det, later, nil, nil), nil
			}
			if hasNonComp || !isTruthy(sum["scope_complete"]) || !isTruthy(sum["evidence_complete"]) {
				return makeCompStop(slot, attempts[0], ComparisonHistoryIncomplete, "incomplete_success", later, nil, nil), nil
			}
			continue
		}
		if later := laterIDs(pos); len(later) > 0 {
			return makeCompStop(slot, nil, ComparisonHistoryIdentityError, "subsequent_run_present", later, nil, nil), nil
		}
	}
	for _, rej := range rejections {
		if tid, ok := rej["trial_id"].(string); ok && planned[tid] && asString(rej["reason"]) != ComparisonUnplannedTrial {
			continue
		}
		errVal := rej["error"]
		if errVal == nil {
			r := rej["detail"]
			if !isTruthy(r) {
				r = rej["reason"]
			}
			if !isTruthy(r) {
				r = "rejection_outside_planned_slots"
			}
			errVal = map[string]any{"reason": r}
		}
		out := map[string]any{"reason": ComparisonHistoryIdentityError, "detail": "rejection_outside_planned_slots", "subsequent_run_ids": []string{}, "error": errVal}
		for _, k := range []string{"trial_id", "run_id"} {
			if rej[k] != nil {
				out[k] = rej[k]
			}
		}
		return out, nil
	}
	return nil, nil
}

func BuildEngineComparisonRunSet(plan map[string]any, slots []ComparisonSlot, runs, rejections []map[string]any, planHashOK bool) map[string]any {
	diags, exp := []map[string]any{}, asMap(plan["experiment"])
	if !planHashOK {
		appendCompDiag(&diags, ComparisonPlanHashMismatch, map[string]any{"detail": "batch_plan_mismatch"})
	}
	expectedTrials, bySlot, posByTrial := make([]string, len(slots)), make(map[string]ComparisonSlot, len(slots)), make(map[string]int, len(slots))
	for i, s := range slots {
		expectedTrials[i], bySlot[s.TrialID], posByTrial[s.TrialID] = s.TrialID, s, i
	}
	observed, missing, unplanned, mismatched, duplicates := []map[string]any{}, []map[string]any{}, []map[string]any{}, []map[string]any{}, []map[string]any{}
	type dupKey struct {
		hasID     bool
		rid, path string
	}
	seen, rejected, dupPaths, byTrial := map[string]map[string]any{}, map[string]bool{}, map[dupKey]bool{}, map[string][]map[string]any{}
	recDup := func(tid, rid, p any, det string) {
		rsStr, ok := rid.(string)
		k := dupKey{ok, rsStr, fmtScalarStr(p)}
		if !dupPaths[k] {
			dupPaths[k] = true
			duplicates = append(duplicates, map[string]any{"trial_id": tid, "run_id": rid, "path": fmtScalarStr(p), "detail": det})
		}
	}
	regID := func(entry map[string]any) {
		rid, ok := asMap(entry["run"])["run_id"].(string)
		if !ok {
			return
		}
		if prev, exists := seen[rid]; exists {
			for _, it := range []map[string]any{prev, entry} {
				ir := asMap(it["run"])
				recDup(ir["trial_id"], rid, it["path"], "duplicate_run_id")
				rejected[fmtScalarStr(ir["trial_id"])] = true
			}
			return
		}
		seen[rid] = entry
	}
	for _, entry := range runs {
		run, tid := asMap(entry["run"]), fmtScalarStr(asMap(entry["run"])["trial_id"])
		slot, hasSlot := bySlot[tid]
		lbl := map[string]any{"trial_id": run["trial_id"], "run_id": run["run_id"], "path": fmtScalarStr(entry["path"]), "workload_id": nil, "block": nil, "side": nil, "bundle_key": nil}
		if hasSlot {
			lbl["workload_id"], lbl["block"], lbl["side"], lbl["bundle_key"] = slot.WorkloadID, slot.Block, slot.Side, slot.BundleKey
		}
		observed = append(observed, lbl)
		if isTruthy(entry["identity_error"]) {
			m := shallowCopyMap(lbl)
			m["detail"], m["error"] = entry["identity_error"], entry["identity_error_detail"]
			mismatched, rejected[tid] = append(mismatched, m), true
			regID(entry)
			continue
		}
		if !hasSlot {
			unplanned = append(unplanned, map[string]any{"trial_id": run["trial_id"], "run_id": run["run_id"], "path": fmtScalarStr(entry["path"])})
			regID(entry)
			continue
		}
		planMismatch := !deepEqualJSON(run["plan_sha256"], plan["plan_sha256"]) || !deepEqualJSON(run["experiment_id"], exp["experiment_id"]) || !deepEqualJSON(run["definition_versions"], exp["definition_versions"])
		ridStr, okRID := run["run_id"].(string)
		dup := okRID && seen[ridStr] != nil
		regID(entry)
		if planMismatch {
			mismatched, rejected[tid] = append(mismatched, map[string]any{"trial_id": run["trial_id"], "run_id": run["run_id"], "path": fmtScalarStr(entry["path"]), "detail": ComparisonRunPlanMismatch}), true
		} else if !dup {
			byTrial[tid] = append(byTrial[tid], entry)
		}
	}
	for _, rej := range rejections {
		tid, reason := rej["trial_id"], asString(rej["reason"])
		tidStr, okT := tid.(string)
		slot, hasSlot := bySlot[tidStr]
		hasSlot = okT && hasSlot
		regID(map[string]any{"run": map[string]any{"trial_id": tid, "run_id": rej["run_id"]}, "path": rej["path"]})
		if reason == ComparisonUnplannedTrial {
			unplanned = append(unplanned, map[string]any{"trial_id": tid, "run_id": rej["run_id"], "path": rej["path"], "detail": "unplanned_run_present", "error": rej["error"]})
			continue
		}
		if !hasSlot {
			canon := ComparisonHistoryIdentityError
			if rejectionClassifications[reason] {
				canon = reason
			}
			appendCompDiag(&diags, canon, map[string]any{"trial_id": tid, "run_id": rej["run_id"], "path": rej["path"], "detail": rej["detail"], "error": rej["error"]})
			continue
		}
		rejected[slot.TrialID] = true
		obsRow := SlotLabel(slot)
		obsRow["run_id"], obsRow["path"] = rej["run_id"], rej["path"]
		observed = append(observed, obsRow)
		if reason == ComparisonDuplicateAttempt {
			det := asString(rej["detail"])
			if det == "" {
				det = "duplicate_trial_attempt"
			}
			recDup(slot.TrialID, rej["run_id"], rej["path"], det)
		} else {
			det := rej["detail"]
			if reason == ComparisonRunPlanMismatch {
				det = ComparisonRunPlanMismatch
			} else if !isTruthy(det) {
				det = "run_unreadable"
			}
			mismatched = append(mismatched, map[string]any{"trial_id": slot.TrialID, "run_id": rej["run_id"], "path": rej["path"], "detail": det, "error": rej["error"]})
		}
	}

	allRej := slices.Clone(rejections)
	addDiagAndRej := func(rows []map[string]any, reasonFn func(map[string]any) string, defaultDet string, addRejFn func(map[string]any) bool) {
		for _, r := range rows {
			reason, det := reasonFn(r), r["detail"]
			if !isTruthy(det) && defaultDet != "" {
				det = defaultDet
			}
			appendCompDiag(&diags, reason, map[string]any{"trial_id": r["trial_id"], "run_id": r["run_id"], "detail": det, "error": r["error"]})
			if addRejFn == nil || addRejFn(r) {
				cp := shallowCopyMap(r)
				cp["reason"] = reason
				allRej = append(allRej, cp)
			}
		}
	}
	addDiagAndRej(unplanned, func(map[string]any) string { return ComparisonUnplannedTrial }, "unplanned_run_present", nil)
	addDiagAndRej(mismatched, func(r map[string]any) string {
		if asString(r["detail"]) == ComparisonRunPlanMismatch {
			return ComparisonRunPlanMismatch
		}
		return ComparisonHistoryIdentityError
	}, "", nil)
	addDiagAndRej(duplicates, func(map[string]any) string { return ComparisonDuplicateAttempt }, "", func(r map[string]any) bool { return asString(r["detail"]) == "duplicate_run_id" })

	histStop, _ := ComparisonHistoryStop(plan, runs, allRej)
	stopIdx, hasStop := -1, false
	if histStop != nil && histStop["trial_id"] != nil {
		stopIdx, hasStop = posByTrial[asString(histStop["trial_id"])]
	}
	selected := map[string]map[string]any{}
	for i, slot := range slots {
		if rejected[slot.TrialID] {
			continue
		}
		if attempts := byTrial[slot.TrialID]; len(attempts) == 0 {
			if !hasStop || i <= stopIdx {
				missing = append(missing, SlotLabel(slot))
				appendCompDiag(&diags, ComparisonPlannedRunMissing, map[string]any{"trial_id": slot.TrialID, "workload_id": slot.WorkloadID})
			}
		} else if len(attempts) != 1 {
			rids := make([]any, len(attempts))
			for j, e := range attempts {
				rids[j] = asMap(e["run"])["run_id"]
			}
			duplicates = append(duplicates, map[string]any{"trial_id": slot.TrialID, "run_ids": rids, "detail": "multiple_attempts"})
			appendCompDiag(&diags, ComparisonDuplicateAttempt, map[string]any{"trial_id": slot.TrialID, "detail": "multiple_attempts"})
		} else {
			selected[slot.TrialID] = attempts[0]
		}
	}

	type svcKey struct{ pid, ticks int64 }
	seenSvc, handoff, handoffBlockers := map[svcKey]string{}, make([]map[string]any, 0, len(slots)), []map[string]any{}
	for pos, slot := range slots {
		entry, status := selected[slot.TrialID], "not_selected"
		var reason, prevVal, runID any
		if entry != nil {
			runID = asMap(entry["run"])["run_id"]
			svc := asMap(pathGet(entry, "identity.local_engine.binding.service"))
			pid, okP := strictInt(svc["pid"])
			ticks, okT := strictInt(svc["start_ticks"])
			if svc == nil || !okP || !okT {
				r := ComparisonServiceIdentityInvalid
				if entry["identity"] == nil {
					r = ComparisonServiceIdentityMissing
				}
				appendCompDiag(&diags, r, map[string]any{"trial_id": slot.TrialID, "run_id": runID, "workload_id": slot.WorkloadID})
			} else if prev, ok := seenSvc[svcKey{pid, ticks}]; ok {
				appendCompDiag(&diags, ComparisonServiceNotReplaced, map[string]any{"trial_id": slot.TrialID, "run_id": runID, "detail": "same_process_as:" + prev})
			} else {
				seenSvc[svcKey{pid, ticks}] = slot.TrialID
			}
			binding := asMap(entry["service_binding"])
			switch {
			case binding == nil:
				status, reason = ComparisonHandoffMissing, "sealed_service_binding_absent"
			case func() bool { _, ok := binding["previous_run_id"]; return !ok }():
				status, reason = ComparisonHandoffMissing, "previous_run_id_absent"
			default:
				prevVal, status = binding["previous_run_id"], "ok"
				if pos == 0 {
					if prevVal != nil {
						status, reason = ComparisonHandoffSlotMismatch, "first_slot_has_predecessor"
					}
				} else if pred := selected[slots[pos-1].TrialID]; pred == nil {
					status = "not_checked"
				} else if prevVal == nil {
					status, reason = ComparisonHandoffMissing, "expected_predecessor_absent"
				} else if !deepEqualJSON(prevVal, asMap(pred["run"])["run_id"]) {
					status, reason = ComparisonHandoffBroken, "predecessor_is_not_previous_slot"
				}
			}
		}
		if reason != nil {
			appendCompDiag(&diags, status, map[string]any{"trial_id": slot.TrialID, "run_id": runID, "detail": reason})
		}
		hRow := SlotLabel(slot)
		hRow["run_id"], hRow["previous_run_id"], hRow["status"] = runID, prevVal, status
		handoff = append(handoff, hRow)
		if status != "ok" && status != "not_checked" && status != "not_selected" {
			handoffBlockers = append(handoffBlockers, hRow)
		}
	}
	if histStop != nil {
		appendCompDiag(&diags, fmt.Sprint(histStop["reason"]), map[string]any{"trial_id": histStop["trial_id"], "run_id": histStop["run_id"], "detail": histStop["detail"], "error": histStop["error"]})
	}

	workloads := map[string]map[string]any{}
	for _, item := range asMapSlice(exp["workloads"]) {
		workloads[asString(item["workload_id"])] = item
	}
	type kb struct {
		k   string
		blk int
	}
	groups, bOrder, byKB, blkCnt := map[string]any{}, []string{}, map[kb]any{}, 0
	for _, s := range slots {
		blkCnt = max(blkCnt, s.Block)
		if _, ok := groups[s.BundleKey]; !ok {
			bOrder = append(bOrder, s.BundleKey)
			groups[s.BundleKey] = map[string]any{"bundle_sha256": asMap(workloads[s.WorkloadID]["bundle"])["sha256"], "left": []any{}, "right": []any{}, "blocks": []map[string]any{}}
		}
		if entry := selected[s.TrialID]; entry != nil {
			rid, grp, sk := asMap(entry["run"])["run_id"], asMap(groups[s.BundleKey]), "right"
			if s.Side == "a" {
				sk = "left"
			}
			grp[sk] = append(grp[sk].([]any), rid)
			if _, ok := byKB[kb{s.BundleKey, s.Block}]; !ok {
				byKB[kb{s.BundleKey, s.Block}] = fmtScalarStr(rid)
			}
		}
	}
	for _, k := range bOrder {
		blks := make([]map[string]any, blkCnt/2)
		for p := 1; p <= blkCnt/2; p++ {
			lb, rb := p*2-1, p*2
			blks[p-1] = map[string]any{"pair": p, "left_block": lb, "right_block": rb, "left_run_id": byKB[kb{k, lb}], "right_run_id": byKB[kb{k, rb}]}
		}
		asMap(groups[k])["blocks"] = blks
	}
	return map[string]any{
		"run_set": map[string]any{"expected_trials": expectedTrials, "observed_runs": observed, "missing": missing, "unplanned": unplanned, "mismatched": mismatched, "duplicates": duplicates},
		"handoff": map[string]any{"slots": handoff, "blockers": handoffBlockers}, "history_stop": histStop, "bundles": groups, "diagnostics": diags,
	}
}

type blockReqMetricSet [5]any

func extractBlockReqMetrics(row map[string]any) blockReqMetricSet {
	tokens, _ := strictInt(row["completion_tokens"])
	sendNS, _ := strictInt(row["t_send_ns"])
	termNS, _ := strictInt(row["t_terminal_ns"])
	e2e := float64(termNS-sendNS) / 1e6
	out := blockReqMetricSet{2: e2e}
	var ttftF float64
	hasTTFT := false
	if firstNS, ok := strictInt(row["t_first_content_ns"]); row["t_first_content_ns"] != nil && ok {
		ttftF, hasTTFT, out[0] = float64(firstNS-sendNS)/1e6, true, float64(firstNS-sendNS)/1e6
	}
	if bodyNS, ok := strictInt(row["t_first_body_ns"]); row["t_first_body_ns"] != nil && ok {
		out[1] = float64(bodyNS-sendNS) / 1e6
	}
	if e2e > 0 {
		out[3] = float64(tokens) / (e2e / 1e3)
	}
	if hasTTFT && tokens > 1 {
		out[4] = (e2e - ttftF) / float64(tokens-1)
	}
	return out
}

func ComparePairedBlocks(blocks []*TrialData) (map[string]any, error) {
	if len(blocks) == 0 {
		return nil, &EvidenceError{Code: "engine_comparison_requires_two_families"}
	}
	ordered, blockers := slices.Clone(blocks), []string{}
	var left, right []*TrialData
	f0 := asMap(ordered[0].Config["engine"])["family"]
	for i, d := range ordered {
		fi := asMap(d.Config["engine"])["family"]
		if i > 0 && deepEqualJSON(fi, asMap(ordered[i-1].Config["engine"])["family"]) {
			blockers = append(blockers, "blocks_not_interleaved")
		}
		if deepEqualJSON(fi, f0) {
			left = append(left, d)
		} else {
			right = append(right, d)
		}
	}
	if len(left) == 0 || len(right) == 0 {
		return nil, &EvidenceError{Code: "engine_comparison_requires_two_families"}
	}
	if len(left) != len(right) || len(left) < engineComparisonMinBlocks {
		blockers = append(blockers, "insufficient_blocks")
	}
	sideScope := func(td *TrialData) map[string]any {
		cfgPart := make(map[string]any, len(engineSideScopeKeys))
		for _, k := range engineSideScopeKeys {
			cfgPart[k] = td.Config[k]
		}
		return map[string]any{"config": cfgPart, "bundle_sha256": td.Selection["bundle_sha256"], "case_ids": td.Selection["case_ids"]}
	}
	for _, side := range [][]*TrialData{left, right} {
		if len(side) > 1 {
			first := sideScope(side[0])
			if slices.ContainsFunc(side[1:], func(d *TrialData) bool { return !deepEqualJSON(sideScope(d), first) }) {
				blockers = append(blockers, "side_configuration_changed")
			}
		}
	}
	seenSvc, anyUnk, anyDup := map[string]bool{}, false, false
	for _, d := range ordered {
		svc := asMap(pathGet(d.ComparisonMap(), "identity.local_engine.binding.service"))
		pid, okP := strictInt(svc["pid"])
		raw, err := canonicaljson.MarshalCompact([]any{pid, svc["start_ticks"]})
		if svc == nil || !okP || svc["start_ticks"] == nil || err != nil {
			anyUnk = true
			continue
		}
		anyDup, seenSvc[string(raw)] = anyDup || seenSvc[string(raw)], true
	}
	if anyUnk {
		blockers = append(blockers, "block_service_unknown")
	} else if anyDup {
		blockers = append(blockers, "block_service_not_replaced")
	}

	famL, famR := asString(asMap(left[0].Config["engine"])["family"]), asString(asMap(right[0].Config["engine"])["family"])
	families, crossFormat := [2]string{famL, famR}, isCrossFormatPair(famL, famR)
	var conditions any
	pairCnt := min(len(left), len(right))
	blockRows, mismatches := make([]map[string]any, 0, pairCnt), []map[string]any{}
	cacheEv := map[string]map[string]struct{}{"left": {}, "right": {}}

	for i := range pairCnt {
		a, b := left[i], right[i]
		ident, err := CompareTrials(a, b, CompareTrialsOptions{Mode: "engine"})
		if err != nil {
			return nil, err
		}
		if conditions == nil {
			conditions = ident["conditions"]
		}
		for _, blk := range stringSlice(ident["blockers"]) {
			if blk != engineComparisonPending {
				blockers = append(blockers, blk)
			}
		}
		rightByIdx := map[int64]map[string]any{}
		for _, r := range b.Requests {
			if idx, ok := strictInt(r["plan_index"]); ok {
				rightByIdx[idx] = r
			}
		}
		pairs, excluded, unmatched := [][2]blockReqMetricSet{}, map[string]any{}, 0
		incExcl := func(k string) { prev, _ := excluded[k].(int); excluded[k] = prev + 1 }
		for _, ra := range a.Requests {
			idx, okI := strictInt(ra["plan_index"])
			rb := rightByIdx[idx]
			if !okI || rb == nil || !deepEqualJSON(rb["case_id"], ra["case_id"]) {
				blockers = append(blockers, "request_order_differs")
				continue
			}
			if asString(ra["execution_state"]) != "completed" || asString(rb["execution_state"]) != "completed" {
				incExcl("not_completed")
				continue
			}
			pA, okPA := strictInt(asMap(ra["usage_detail"])["prompt_tokens"])
			pB, okPB := strictInt(asMap(rb["usage_detail"])["prompt_tokens"])
			if !okPA || !okPB {
				blockers = append(blockers, "prompt_tokens_unobserved")
			} else if pA != pB {
				blockers, mismatches = append(blockers, "prompt_tokens_differ"), append(mismatches, map[string]any{"case_id": ra["case_id"], "prompt_tokens": []any{pA, pB}})
			}
			for _, side := range []struct {
				name string
				td   *TrialData
				row  map[string]any
			}{{"left", a, ra}, {"right", b, rb}} {
				cached, hasC := strictInt(asMap(side.row["usage_detail"])["cached_tokens"])
				if structural := structuralColdCache[asString(asMap(side.td.Config["engine"])["family"])]; !hasC && structural != "" {
					cacheEv[side.name][structural] = struct{}{}
				} else if !hasC {
					blockers = append(blockers, side.name+".cold_cache_unverified")
				} else if cached > 0 {
					blockers = append(blockers, side.name+".cache_hit_observed")
				} else {
					cacheEv[side.name]["observed_zero_cached_tokens"] = struct{}{}
				}
			}
			if ra["completion_tokens"] == nil || rb["completion_tokens"] == nil {
				incExcl("output_tokens_unobserved")
				continue
			}
			if !deepEqualJSON(ra["completion_tokens"], rb["completion_tokens"]) {
				if !crossFormat {
					incExcl("output_tokens_differ")
					continue
				}
				unmatched++
			}
			pairs = append(pairs, [2]blockReqMetricSet{extractBlockReqMetrics(ra), extractBlockReqMetrics(rb)})
		}
		medians := make(map[string]any, len(engineBlockMetrics))
		for mi, sp := range engineBlockMetrics {
			var ls, rs []any
			for _, p := range pairs {
				if p[0][mi] != nil && p[1][mi] != nil {
					ls, rs = append(ls, p[0][mi]), append(rs, p[1][mi])
				}
			}
			var lm, rm, d any
			if len(ls) > 0 {
				lm, rm = pythonMedian(ls), pythonMedian(rs)
				d = subScalar(rm, lm)
			}
			medians[sp.name] = map[string]any{"left": lm, "right": rm, "difference": d}
		}
		row := map[string]any{"block": i + 1, "run_ids": []any{a.Run["run_id"], b.Run["run_id"]}, "paired_requests": len(pairs), "excluded": excluded, "medians": medians}
		if crossFormat {
			row["output_length_unmatched"] = unmatched
		}
		blockRows = append(blockRows, row)
		if len(pairs) == 0 {
			blockers = append(blockers, "block_without_paired_requests")
		}
	}
	blockers = dedupeStrings(blockers)
	keys := slices.Clone(engineTuningKeys)
	if famL == "mlx-lm" || famR == "mlx-lm" {
		keys = append(keys, mlxTuningKeys...)
	}
	tL, err1 := observeEngineTuningForTrial(left[0], keys)
	tR, err2 := observeEngineTuningForTrial(right[0], keys)
	if err1 != nil {
		return nil, err1
	}
	if err2 != nil {
		return nil, err2
	}
	tuningRows, allSame := make([]map[string]any, len(keys)), true
	for i, k := range keys {
		st := "different"
		if tL[k]["value"] == nil || tR[k]["value"] == nil {
			st = "unknown"
		} else if asString(tL[k]["verification"]) != "mismatch" && asString(tR[k]["verification"]) != "mismatch" && deepEqualJSON(tL[k]["value"], tR[k]["value"]) {
			st = "same"
		}
		allSame, tuningRows[i] = allSame && st == "same", map[string]any{"key": k, "left": tL[k], "right": tR[k], "status": st}
	}
	scope := "product_configuration"
	if crossFormat {
		scope = "engine_and_model_format"
	} else if allSame {
		scope = "engine_implementation"
	}
	eligible := len(blockers) == 0
	if conditions == nil {
		conditions = []map[string]any{}
	}
	blockOrder := make([]any, len(ordered))
	for i, d := range ordered {
		blockOrder[i] = d.Run["run_id"]
	}
	verdicts := make(map[string]any, len(engineBlockMetrics))
	for _, sp := range engineBlockMetrics {
		v := sp.crossDisplayMsg
		if !crossFormat || sp.crossJudged {
			v = "not_eligible"
			if eligible {
				v = "no_clear_difference"
				pos, neg, bad := false, false, len(blockRows) == 0
				for _, r := range blockRows {
					d := asMap(asMap(r["medians"])[sp.name])["difference"]
					if f, ok := strictFiniteFloat(d); d == nil || !ok || f == 0 {
						bad = true
						break
					} else if f > 0 {
						pos = true
					} else {
						neg = true
					}
				}
				if !bad && pos != neg {
					if pos == sp.higherIsBetter {
						v = families[1]
					} else {
						v = families[0]
					}
				}
			}
		}
		verdicts[sp.name] = map[string]any{"metric_id": sp.metricID, "higher_is_better": sp.higherIsBetter, "verdict": v}
	}
	startupVerif, hasMismatch := summarizeStartupVerification(ordered)
	lims := []string{"client_timings_include_measurement_overhead", "effective_parameters_not_verified_native", "engine_reported_timings_not_used_for_verdict"}
	if hasMismatch {
		lims = append(lims, "startup_parameters_mismatch")
	}
	if scope != "engine_implementation" {
		lims = append(lims, "engine_defaults_not_controlled")
	}
	if crossFormat {
		lims = append(lims, "model_format_differs_not_attributable_to_engine", "decode_interval_not_matched_by_output_length", "first_content_token_not_aligned_across_formats")
	}
	res := map[string]any{
		"definition": EngineComparisonV1Definition, "families": []string{famL, famR}, "difference_direction": "right_minus_left",
		"block_order": blockOrder, "conditions": conditions, "tuning": tuningRows, "scope": scope,
		"cache_evidence": map[string]any{"left": sortedKeys(cacheEv["left"]), "right": sortedKeys(cacheEv["right"])},
		"blocks":         blockRows, "prompt_token_mismatches": mismatches, "verdicts": verdicts, "eligible": eligible, "blockers": blockers, "limitations": lims,
	}
	if startupVerif != nil {
		res["startup_parameters_verification"] = startupVerif
	}
	return res, nil
}

func emptyCompDoc(plan map[string]any, planPath string, issue map[string]any, planHashOK bool) map[string]any {
	diags := []map[string]any{}
	appendCompDiag(&diags, asString(issue["reason"]), map[string]any{"detail": issue["detail"], "error": issue["error"]})
	if !planHashOK {
		appendCompDiag(&diags, ComparisonPlanHashMismatch, map[string]any{"detail": "batch_plan_mismatch"})
	}
	return map[string]any{
		"definition": EngineComparisonV2Definition, "plan": map[string]any{"path": planPath, "sha256": asMap(plan)["plan_sha256"]},
		"run_set":      map[string]any{"expected_trials": []string{}, "observed_runs": []map[string]any{}, "missing": []map[string]any{}, "unplanned": []map[string]any{}, "mismatched": []map[string]any{}, "duplicates": []map[string]any{}},
		"handoff":      map[string]any{"slots": []map[string]any{}, "blockers": []map[string]any{}},
		"history_stop": nil, "bundles": map[string]any{}, "diagnostics": diags, "eligible": false,
	}
}

func EvaluateEngineComparison(plan map[string]any, runs []map[string]any, planPath string, planHashOK bool, evidenceErrors []map[string]any) map[string]any {
	slots, err := ComparisonSlots(plan)
	if err != nil {
		return emptyCompDoc(plan, planPath, map[string]any{"reason": ComparisonPlanRequired, "detail": err.Error()}, planHashOK)
	}
	parts := BuildEngineComparisonRunSet(plan, slots, runs, evidenceErrors, planHashOK)
	diags := asMapSlice(parts["diagnostics"])
	return map[string]any{
		"definition": EngineComparisonV2Definition, "plan": map[string]any{"path": planPath, "sha256": plan["plan_sha256"]},
		"run_set": parts["run_set"], "handoff": parts["handoff"], "history_stop": parts["history_stop"],
		"bundles": parts["bundles"], "diagnostics": diags, "eligible": len(diags) == 0,
	}
}

func BundleComparisons(document map[string]any, dataByRunID map[string]*TrialData) (map[string]any, error) {
	bundles := asMap(document["bundles"])
	if !asBool(document["eligible"]) {
		bSet, diags := map[string]struct{}{"comparison_overall_blocked": {}}, asMapSlice(document["diagnostics"])
		for _, r := range diags {
			bSet[asString(r["reason"])] = struct{}{}
		}
		blockers, verdicts := sortedKeys(bSet), make(map[string]any, len(engineBlockMetrics))
		for _, sp := range engineBlockMetrics {
			verdicts[sp.name] = map[string]any{"metric_id": sp.metricID, "higher_is_better": sp.higherIsBetter, "verdict": "not_eligible"}
		}
		out := make(map[string]any, len(bundles))
		for k := range bundles {
			out[k] = map[string]any{"definition": EngineComparisonV1Definition, "eligible": false, "blockers": slices.Clone(blockers), "overall_diagnostics": diags, "blocks": []map[string]any{}, "verdicts": deepCopyAny(verdicts)}
		}
		return out, nil
	}
	res := make(map[string]any, len(bundles))
	for k, rawG := range bundles {
		var ordered []*TrialData
		for _, blk := range asMapSlice(asMap(rawG)["blocks"]) {
			for _, idKey := range []string{"left_run_id", "right_run_id"} {
				rid := asString(blk[idKey])
				if rid == "" || dataByRunID[rid] == nil {
					return nil, &EvidenceError{Code: "comparison_bundle_run_missing"}
				}
				ordered = append(ordered, dataByRunID[rid])
			}
		}
		var err error
		if res[k], err = ComparePairedBlocks(ordered); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func DeriveComparisonV2WithRuns(ctx context.Context, planPath, batchRoot string) (map[string]any, []*BatchRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	planFile := planPath
	if info, err := os.Stat(planFile); err == nil && info.IsDir() {
		planFile = evidence.JoinRaw(planFile, "plan.json")
	}
	planDisplay := filepath.Clean(planFile)
	failDoc := func(plan map[string]any, reason, detail string, err error, hashOK bool) (map[string]any, []*BatchRun, error) {
		issue := map[string]any{"reason": reason, "detail": detail}
		if err != nil {
			issue["error"] = map[string]any{"reason": err.Error()}
		}
		return emptyCompDoc(plan, planDisplay, issue, hashOK), nil, nil
	}
	root, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		return failDoc(nil, ComparisonHistoryIdentityError, "batch_envelope_invalid", err, true)
	}
	frozen, err := config.ReadFrozenPlan(planFile)
	if err != nil {
		return failDoc(nil, ComparisonPlanRequired, "plan_unreadable", err, true)
	}
	if _, err := config.ValidateComparisonPlan(frozen.Plan, frozen.Workloads); err != nil {
		return failDoc(frozen.Plan, ComparisonPlanRequired, err.Error(), err, true)
	}
	meta, err := evidence.ReadJSONObject(evidence.JoinRaw(root, "batch.json"))
	if err == nil {
		err = evidence.ValidateBatchEnvelope(meta, "")
	}
	if err != nil {
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_envelope_invalid", err, true)
	}
	planHashOK := deepEqualJSON(meta["plan_sha256"], frozen.Plan["plan_sha256"])
	if !isRegularDirNoSymlink(evidence.JoinRaw(root, "runs")) {
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_runs_invalid", nil, planHashOK)
	}
	hist, err := HistoryDiagnostics(ctx, root, frozen)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return failDoc(frozen.Plan, ComparisonHistoryIdentityError, "batch_history_unreadable", err, planHashOK)
	}
	entries := make([]map[string]any, len(hist.Runs))
	for i, br := range hist.Runs {
		m := br.Trial.RawMap()
		m["path"], m["manifest_sealed"], m["service_drain"] = br.Path, br.Trial.ManifestSealed, br.Trial.ServiceDrain
		if evidence.IsLocalConfig(br.Trial.Config) {
			m["identity"] = nonNilMap(br.Trial.Identity)
		}
		m["service_binding"], m["service_binding_sealed"] = br.ServiceBinding, br.ServiceBindingSealed
		entries[i] = m
	}
	return EvaluateEngineComparison(frozen.Plan, entries, planDisplay, planHashOK, hist.Diagnostics), hist.Runs, nil
}
