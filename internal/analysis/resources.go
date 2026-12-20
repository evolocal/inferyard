package analysis

import (
	"math"
	"slices"

	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

var CacheLimitations = []string{
	"includes_probe_and_warmup_history_not_independent_cases",
	"no_os_cache_or_causal_speedup_claim",
	"counts_are_engine_reported_not_retokenized_text",
}

func SummarizeWindows(protocol map[string]any, caseOrder []string, startNS int64, requests []map[string]any) (map[string]any, error) {
	wSec, _ := strictFiniteFloat(protocol["window_seconds"])
	dSec, _ := strictFiniteFloat(protocol["duration_seconds"])
	width, dur := int64(wSec*1e9), int64(dSec*1e9)
	if width <= 0 || dur <= 0 || len(caseOrder) == 0 {
		return nil, evidence.NewEvidenceError("invalid_duration_window")
	}
	if hasDupStrings(caseOrder) {
		return nil, evidence.NewEvidenceError("duplicate_duration_probe")
	}
	caseSet, reqIDs := map[string]bool{}, map[any]bool{}
	for _, cid := range caseOrder {
		caseSet[cid] = true
	}
	for _, r := range requests {
		if reqIDs[r["request_id"]] {
			return nil, evidence.NewEvidenceError("duplicate_duration_attempt")
		}
		reqIDs[r["request_id"]] = true
		if !caseSet[asString(r["case_id"])] {
			return nil, evidence.NewEvidenceError("unknown_duration_probe")
		}
	}
	minComp, _ := strictInt(protocol["min_completed_per_case_per_window"])
	windows, baseline, idx := []map[string]any{}, map[string]any{}, 0
	for left := startNS; left < startNS+dur; left += width {
		right, groups := min(left+width, startNS+dur), make([]map[string]any, 0, len(caseOrder))
		for _, cid := range caseOrder {
			cands, rows, failed, validExec, cross, execStates := 0, 0, 0, 0, 0, map[string]any{}
			var durs []any
			for _, r := range requests {
				tSend, okS := strictInt(r["t_send_ns"])
				if asString(r["case_id"]) != cid || !okS || tSend < left || tSend >= right {
					continue
				}
				cands++
				st := asString(r["execution_state"])
				prev, _ := execStates[st].(int)
				execStates[st] = prev + 1
				if st == "failed" {
					failed, validExec = failed+1, validExec+1
				} else if st == "completed" {
					validExec++
				}
				if tTerm, okT := strictInt(r["t_terminal_ns"]); okT && tSend <= tTerm {
					rows++
					if st == "completed" {
						durs = append(durs, tTerm-tSend)
						if tTerm > right {
							cross++
						}
					}
				}
			}
			enough := int64(len(durs)) >= minComp
			var latency, driftRatio, diffNS, missReason any
			if enough {
				latency = pythonMedian(durs)
			}
			if idx == 0 {
				baseline[cid] = latency
			}
			ref := baseline[cid]
			if latency != nil && isTruthy(ref) {
				lf, _ := strictFiniteFloat(latency)
				rf, _ := strictFiniteFloat(ref)
				driftRatio = lf/rf - 1.0
			}
			if latency != nil && ref != nil {
				diffNS = subScalar(latency, ref)
			}
			if !enough {
				missReason = "insufficient_completed_per_case"
			} else if !isTruthy(ref) {
				missReason = "initial_window_baseline_unavailable"
			}
			groups = append(groups, map[string]any{
				"case_id": cid, "started": cands, "completed_in_send_cohort": len(durs),
				"unfinished_or_invalid_timing": cands - rows, "cross_boundary_completed": cross,
				"failed": failed, "valid_executed": validExec, "execution_states": execStates,
				"median_latency_ns": latency, "baseline_latency_ns": ref, "latency_drift_ratio": driftRatio,
				"latency_difference_ns": diffNS, "missing_reason": missReason,
			})
		}
		windows = append(windows, map[string]any{"index": idx, "start_ns": left, "end_ns": right, "full_width": right-left == width, "cases": groups})
		idx++
	}
	return map[string]any{
		"windows": windows, "independent_cases": len(caseOrder),
		"limitations": []string{"repeated_probes_are_not_independent_cases", "send_time_cohorts_include_full_cross_window_latency", "observed_latency_drift_is_not_causal_throttling_evidence"},
	}, nil
}

func DurationSummary(protocol map[string]any, order []string, events, requests []map[string]any) (map[string]any, error) {
	var starts, ends, admissions []map[string]any
	for _, e := range events {
		switch asString(e["event_type"]) {
		case "duration_started":
			starts = append(starts, e)
		case "duration_closed":
			ends = append(ends, e)
		case "request_started":
			if asString(e["phase"]) == "formal" {
				admissions = append(admissions, e)
			}
		}
	}
	if len(starts) > 1 || len(ends) > 1 || ((len(ends) > 0 || len(admissions) > 0) && len(starts) == 0) {
		return nil, evidence.NewEvidenceError("invalid_duration_window_sequence")
	}
	if len(starts) == 0 {
		return map[string]any{"window_completed": false, "reason": "window_not_started", "windows": []map[string]any{}}, nil
	}
	startEv, startData := starts[0], asMap(starts[0]["data"])
	left, _ := strictInt(startData["start_ns"])
	dSec, _ := strictFiniteFloat(protocol["duration_seconds"])
	drainSec, _ := strictFiniteFloat(protocol["drain_timeout_seconds"])
	deadline, drain := left+int64(dSec*1e9), left+int64(dSec*1e9)+int64(drainSec*1e9)
	startMono, _ := strictInt(startEv["monotonic_ns"])
	admDL, _ := strictInt(startData["admission_deadline_ns"])
	drainDL, _ := strictInt(startData["drain_deadline_ns"])
	reqLimit, _ := strictInt(startData["request_limit"])
	maxReq, _ := strictInt(protocol["max_requests"])
	if startMono != left || admDL != deadline || drainDL != drain || reqLimit != maxReq {
		return nil, evidence.NewEvidenceError("duration_window_differs_from_protocol")
	}
	if int64(len(admissions)) > maxReq {
		return nil, evidence.NewEvidenceError("duration_request_limit_exceeded")
	}
	startSeq, _ := strictInt(startEv["seq"])
	for _, e := range admissions {
		seq, _ := strictInt(e["seq"])
		mono, _ := strictInt(e["monotonic_ns"])
		if seq <= startSeq || mono < left || mono >= deadline {
			return nil, evidence.NewEvidenceError("duration_admission_outside_window")
		}
	}
	winSum, err := SummarizeWindows(protocol, order, left, requests)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"admitted_requests": len(admissions), "window_completed": false, "reason": "window_close_missing"}
	for k, v := range startData {
		res[k] = normalizeScalar(v)
	}
	for k, v := range winSum {
		res[k] = v
	}
	wins := asMapSlice(res["windows"])
	res["probe_coverage_complete"] = len(wins) > 0 && !slices.ContainsFunc(wins, func(w map[string]any) bool {
		return slices.ContainsFunc(asMapSlice(w["cases"]), func(c map[string]any) bool { return c["median_latency_ns"] == nil })
	})
	if len(ends) == 0 {
		return res, nil
	}
	endEv, endData := ends[0], asMap(ends[0]["data"])
	endSeq, _ := strictInt(endEv["seq"])
	endMono, _ := strictInt(endEv["monotonic_ns"])
	closedNS, _ := strictInt(endData["closed_ns"])
	retReqs, _ := strictInt(endData["returned_requests"])
	compReqs, _ := strictInt(endData["completed_requests"])
	if endSeq <= startSeq || closedNS != endMono || retReqs > int64(len(admissions)) || compReqs > retReqs ||
		slices.ContainsFunc(admissions, func(e map[string]any) bool { seq, _ := strictInt(e["seq"]); return seq >= endSeq }) {
		return nil, evidence.NewEvidenceError("invalid_duration_close")
	}
	reason := asString(endData["reason"])
	res["reason"], res["closed_ns"] = reason, closedNS
	if reason == "duration_elapsed" {
		keys := make(map[any]bool, len(admissions))
		for _, e := range admissions {
			keys[e["request_id"]] = true
		}
		for _, e := range events {
			if seq, _ := strictInt(e["seq"]); keys[e["request_id"]] && seq >= endSeq {
				return nil, evidence.NewEvidenceError("duration_response_after_close")
			}
		}
		actualComp, allValid := int64(0), true
		for _, r := range requests {
			if st := asString(r["execution_state"]); st == "completed" {
				actualComp++
			} else if st != "failed" {
				allValid = false
			}
		}
		if closedNS < deadline || closedNS > drain || retReqs != int64(len(admissions)) || compReqs != actualComp || !allValid {
			return nil, evidence.NewEvidenceError("duration_success_without_complete_window")
		}
		res["window_completed"] = true
	}
	return res, nil
}

func ObserveCache(records []map[string]any, state string, buildVerified, requested bool) map[string]any {
	var final []map[string]any
	for _, r := range records {
		if asBool(r["final"]) {
			final = append(final, r)
		}
	}
	var rec map[string]any
	if len(final) == 1 {
		rec = final[0]
	}
	specBool, okSpec := rec["speculative"].(bool)
	reason := ""
	switch {
	case state != "completed":
		reason = "request_not_completed"
	case !buildVerified:
		reason = "engine_build_unverified"
	case len(final) == 0:
		reason = "final_engine_timings_missing"
	case len(final) != 1:
		reason = "ambiguous_engine_timings"
	case asString(rec["definition"]) != timing.Definition:
		reason = "engine_timing_definition_unknown"
	case isTruthy(rec["missing_reason"]):
		reason = asString(rec["missing_reason"])
	case !okSpec || specBool:
		reason = "speculative_timing_scope_unverified"
	case !IsNonNegInt(rec["cache_n"], math.MaxInt64) || !IsNonNegInt(rec["prompt_n"], math.MaxInt64):
		reason = "invalid_engine_counts"
	}
	var cached, processed, reuseObs, polCons any
	if reason == "" {
		c, _ := strictInt(rec["cache_n"])
		p, _ := strictInt(rec["prompt_n"])
		cached, processed, reuseObs, polCons = c, p, c > 0, requested || c == 0
	}
	return map[string]any{
		"requested_reuse": requested, "cached_prompt_tokens": cached, "processed_prompt_tokens": processed,
		"reuse_observed": reuseObs, "policy_consistent": polCons, "missing_reason": strOrNil(reason), "source": timing.Definition,
	}
}

func CacheSeries(events []map[string]any, cfg map[string]any, requests []map[string]any, buildVerified bool) map[string]any {
	var starts []map[string]any
	ends, timings := map[string]map[string]any{}, map[string][]map[string]any{}
	for _, ev := range events {
		switch asString(ev["event_type"]) {
		case "request_started":
			starts = append(starts, ev)
		case "request_finished":
			ends[asString(ev["request_id"])] = asMap(ev["data"])
		case "engine_timings":
			timings[asString(ev["request_id"])] = append(timings[asString(ev["request_id"])], asMap(ev["data"]))
		}
	}
	enabled := asString(asMap(cfg["conditions"])["cache_policy"]) == "enabled"
	rows := make([]map[string]any, 0, len(starts)+len(requests))
	for i, ev := range starts {
		rid, st := asString(ev["request_id"]), "unfinished"
		if end := ends[rid]; end != nil && end["execution_state"] != nil {
			st = asString(end["execution_state"])
		}
		row := ObserveCache(timings[rid], st, buildVerified, enabled && i != 0)
		row["ordinal"], row["request_id"], row["phase"], row["case_id"], row["execution_state"] = i+1, ev["request_id"], ev["phase"], asMap(ev["data"])["case_id"], st
		rows = append(rows, row)
	}
	for _, req := range requests {
		if asString(req["execution_state"]) != "not_executed" {
			continue
		}
		row := ObserveCache(nil, "not_executed", buildVerified, enabled)
		row["ordinal"], row["request_id"], row["phase"], row["case_id"], row["execution_state"] = nil, req["request_id"], "formal", req["case_id"], "not_executed"
		rows = append(rows, row)
	}
	knownCnt, anyIncons := 0, false
	for _, r := range rows {
		if r["missing_reason"] == nil {
			knownCnt++
		}
		if b, ok := r["policy_consistent"].(bool); ok && !b {
			anyIncons = true
		}
	}
	var consistent, initNoReuse any
	if anyIncons {
		consistent = false
	} else if len(rows) > 0 && knownCnt == len(rows) {
		consistent = true
	}
	if len(starts) > 0 && rows[0]["missing_reason"] == nil {
		c, _ := strictInt(rows[0]["cached_prompt_tokens"])
		initNoReuse = c == 0
	}
	return map[string]any{
		"definition": "observed_prefix_reuse_sequence.v1", "rows": rows, "planned_formal_requests": len(requests),
		"started_requests": len(starts), "observed_requests": knownCnt, "missing_requests": len(rows) - knownCnt,
		"policy_consistent": consistent, "initial_no_reuse_observed": initNoReuse,
		"comparison_eligible": false, "limitations": slices.Clone(CacheLimitations),
	}
}
