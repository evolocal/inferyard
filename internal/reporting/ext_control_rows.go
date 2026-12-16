package reporting

import (
	"context"
	"sort"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func verifyControlRows(
	ctx context.Context,
	root string,
	packet map[string]any,
	verifiedTrials map[string]*VerifiedTrialRecord,
) error {
	spec := asMap(packet["spec"])
	guard := asMap(packet["guard"])
	if spec == nil || guard == nil {
		return evidence.NewEvidenceError("extension_packet_fields_invalid")
	}
	planPath, err := evidence.LocalFile(root, "measurement-plan.json")
	if err != nil {
		return err
	}
	trialPlan, err := evidence.ReadJSONObject(planPath)
	if err != nil {
		return err
	}
	if err := validateControlPlan(trialPlan); err != nil {
		return err
	}
	if trialPlan["plan_sha256"] != spec["trial_plan_sha256"] {
		return evidence.NewEvidenceError("total_control_saved_plan_mismatch")
	}
	samples, truncated, err := evidence.ReadLogJSONL(root, "guardian.jsonl", true)
	if err != nil {
		return err
	}
	if truncated || !evidence.ValuesEqual(samples, guard["samples"]) {
		return evidence.NewEvidenceError("total_control_guard_raw_samples_mismatch")
	}
	children, err := readChildEvidenceList(root)
	if err != nil {
		return err
	}
	expectedChildren := []map[string]any{}
	arms, ok := strictMapSlice(packet["rows"])
	if !ok {
		return evidence.NewEvidenceError("extension_packet_fields_invalid")
	}
	for _, arm := range arms {
		if err := ctx.Err(); err != nil {
			return err
		}
		var rows []map[string]any
		var armConfig, armBundle map[string]any
		if arm["mode"] == "on" {
			trialRel, ok := arm["trial_path"].(string)
			if !ok {
				return evidence.NewEvidenceError("total_control_trial_manifest_mismatch")
			}
			armPath, err := evidence.LocalFile(root, trialRel)
			if err != nil {
				return err
			}
			manifestPath, err := evidence.LocalFile(armPath, "manifest.json")
			if err != nil {
				return err
			}
			gotSHA, _, shaErr := evidence.SHA256File(manifestPath)
			if shaErr != nil || gotSHA != arm["trial_manifest_sha256"] {
				return evidence.NewEvidenceError("total_control_trial_manifest_mismatch")
			}
			data, err := analysis.ReadTrial(armPath, analysis.ReadTrialOptions{AllowUnsealed: true})
			if err != nil {
				return err
			}
			if !evidence.ValuesEqual(data.Plan, trialPlan) {
				return evidence.NewEvidenceError("total_control_trial_source_or_plan_mismatch")
			}
			if verifiedTrials != nil {
				verifiedTrials[trialRel] = &VerifiedTrialRecord{Data: data}
			}
			rows, armConfig, armBundle = data.Requests, data.Config, data.Bundle
			expectedChildren = append(expectedChildren, map[string]any{
				"path": trialRel, "manifest_sha256": arm["trial_manifest_sha256"],
			})
		} else {
			baseRel, ok := arm["baseline_path"].(string)
			if !ok {
				return evidence.NewEvidenceError("total_control_baseline_binding_mismatch")
			}
			basePath, err := evidence.LocalFile(root, baseRel)
			if err != nil {
				return err
			}
			base, err := evidence.ReadJSONObject(basePath)
			if err != nil {
				return err
			}
			snaps := asMap(base["snapshots"])
			if base["definition"] != "trial_control_baseline.v1" || snaps == nil ||
				!evidence.ValuesEqual(snaps["plan.json"], trialPlan) ||
				!evidence.ValuesEqual(base["clock_id"], guard["clock_id"]) {
				return evidence.NewEvidenceError("total_control_baseline_binding_mismatch")
			}
			rawEvents, evOk := strictMapSlice(base["events"])
			if !evOk {
				return evidence.NewEvidenceError("total_control_baseline_raw_requests_mismatch")
			}
			rows, err = formalRequestsFromEvents(rawEvents)
			if err != nil || !evidence.ValuesEqual(rows, base["requests"]) {
				return evidence.NewEvidenceError("total_control_baseline_raw_requests_mismatch")
			}
			armConfig = asMap(snaps["config.frozen.json"])
			armBundle = asMap(snaps["bundle.json"])
		}
		cfgDig, err1 := canonicalDigest(armConfig)
		bndDig, err2 := canonicalDigest(armBundle)
		if err1 != nil || err2 != nil || cfgDig != spec["config_sha256"] || bndDig != spec["bundle_sha256"] {
			return evidence.NewEvidenceError("total_control_arm_frozen_inputs_mismatch")
		}
		beginNS, okB := strictInt(arm["begin_ns"])
		afterNS, okA := strictInt(arm["after_close_ns"])
		for _, r := range rows {
			tSend, okS := strictInt(r["t_send_ns"])
			tTerm, okT := strictInt(r["t_terminal_ns"])
			if !okB || !okA || !okS || !okT || !(beginNS <= tSend && tSend < tTerm && tTerm <= afterNS) {
				return evidence.NewEvidenceError("total_control_request_clock_outside_arm")
			}
		}
		if !evidence.ValuesEqual(projectedArmRequests(rows), arm["requests"]) {
			return evidence.NewEvidenceError("total_control_arm_requests_do_not_replay")
		}
	}
	sort.Slice(children, func(i, j int) bool { return asString(children[i]["path"]) < asString(children[j]["path"]) })
	sort.Slice(expectedChildren, func(i, j int) bool { return asString(expectedChildren[i]["path"]) < asString(expectedChildren[j]["path"]) })
	if !evidence.ValuesEqual(children, expectedChildren) {
		return evidence.NewEvidenceError("total_control_child_inventory_mismatch")
	}
	return nil
}

func validateControlPlan(trialPlan map[string]any) error {
	if err := evidence.RequireCore(trialPlan, "plan"); err != nil {
		return err
	}
	exp := asMap(trialPlan["experiment"])
	trials, okTrials := strictMapSlice(trialPlan["trials"])
	workloads, okWork := strictMapSlice(asMap(exp)["workloads"])
	if !isExtHex64(trialPlan["plan_sha256"]) || exp == nil || !okTrials || len(trials) == 0 || !okWork || len(workloads) == 0 {
		return &evidence.ContractError{Field: "plan", Reason: "invalid plan contract"}
	}
	computed, err := config.PlanHash(trialPlan)
	if err != nil || computed != trialPlan["plan_sha256"] {
		return &evidence.ContractError{Field: "plan.plan_sha256", Reason: "content hash mismatch"}
	}
	return nil
}

func formalRequestsFromEvents(events []map[string]any) ([]map[string]any, error) {
	starts := map[string]map[string]any{}
	for _, ev := range events {
		if ev["phase"] == "formal" && ev["event_type"] == "request_started" {
			reqID, ok := ev["request_id"].(string)
			data := asMap(ev["data"])
			if !ok || data == nil {
				return nil, evidence.NewEvidenceError("total_control_baseline_raw_requests_mismatch")
			}
			starts[reqID] = data
		}
	}
	out := []map[string]any{}
	for _, ev := range events {
		if ev["phase"] == "formal" && ev["event_type"] == "request_finished" {
			reqID, ok := ev["request_id"].(string)
			data := asMap(ev["data"])
			startData, hasStart := starts[reqID]
			if !ok || data == nil || !hasStart {
				return nil, evidence.NewEvidenceError("total_control_baseline_raw_requests_mismatch")
			}
			row := deepCopyMap(data)
			row["case_id"] = startData["case_id"]
			out = append(out, row)
		}
	}
	return out, nil
}

func projectedArmRequests(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		r := OverheadRequestProjection(row, false, false, false)
		out = append(out, map[string]any{
			"case_id":       r["case_id"],
			"state":         r["execution_state"],
			"duration_ns":   r["duration_ns"],
			"output_sha256": r["output_identity"],
		})
	}
	return out
}
