package evidence

import (
	"inferyard/internal/contracts/canonicaljson"
)

// VerifyLab runs offline verification for local engines, native engines, or lab-patched engines.
func VerifyLab(
	trial *TrialEvidence, config, bundle map[string]any, events []map[string]any, projection bool,
) (bool, map[string]any, error) {
	if IsLocalConfig(config) {
		obs, err := ObservationEvidence(trial, config)
		if err != nil {
			return false, nil, err
		}
		if obs == nil {
			for _, e := range events {
				if e["event_type"] == "request_started" {
					return false, nil, NewEvidenceError("local_engine_observation_missing")
				}
			}
			return false, nil, nil
		}
		if projection {
			return false, nil, NewEvidenceError("local_engine_projection_not_supported")
		}
		if _, err := VerifyNative(trial, config, bundle, events); err != nil {
			return false, nil, err
		}
		if _, err := VerifyLocalQueueEvents(trial, config, events); err != nil {
			return false, nil, err
		}
		return false, obs, nil
	}
	eng, _ := asMap(config["engine"])
	adapter, _ := eng["adapter"].(string)
	if adapter != "kvmem" && adapter != "ninfer" {
		for _, e := range events {
			d, _ := asMap(e["data"])
			_, hasSnap := d["lab_snapshot"]
			if e["event_type"] == "lab_wire" || e["event_type"] == "lab_usage" || hasSnap {
				return false, nil, NewEvidenceError("lab_evidence_requires_lab_engine")
			}
		}
		obs, err := ObservationEvidence(trial, config)
		return false, obs, err
	}
	obs, err := ObservationEvidence(trial, config)
	if err != nil {
		return false, nil, err
	}
	if obs != nil && obs["mode"] == "native" {
		if projection {
			for _, e := range events {
				if e["event_type"] == "idle_observed" {
					return false, nil, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
				}
			}
			return false, obs, nil
		}
		ok, err := VerifyNative(trial, config, bundle, events)
		return ok, obs, err
	}
	starts := map[string]map[string]any{}
	for _, e := range events {
		if e["event_type"] == "request_started" {
			if reqID, ok := e["request_id"].(string); ok {
				starts[reqID] = e
			}
		}
	}
	hasProps, err := trial.HasObservation("service_properties", "", "")
	if err != nil {
		return false, nil, err
	}
	if !hasProps {
		if len(starts) > 0 {
			return false, nil, NewEvidenceError("lab_identity_evidence_missing")
		}
		return false, obs, nil
	}
	propsRaw, err := trial.Observation("service_properties", "", "")
	if err != nil {
		return false, nil, err
	}
	propsBytes, err := canonicaljson.MarshalCompact(propsRaw)
	if err != nil {
		return false, nil, NewEvidenceError("lab_protocol_evidence_invalid")
	}
	props, err := ParseLabIdentity(propsBytes, adapter)
	if err != nil {
		return false, nil, NewEvidenceError("lab_protocol_evidence_invalid")
	}
	modelCfg, _ := asMap(config["model"])
	expectedModel := map[string]any{"kind": modelCfg["kind"], "sha256": modelCfg["sha256"], "bytes": modelCfg["bytes"]}
	capsMap, _ := asMap(props["capabilities"])
	allCaps := true
	for _, v := range capsMap {
		if v != true {
			allCaps = false
		}
	}
	if props["build_id"] != eng["release"] || !ValuesEqual(props["model"], expectedModel) ||
		props["template_sha256"] != modelCfg["template_sha256"] || !allCaps {
		return false, nil, NewEvidenceError("lab_identity_evidence_mismatch")
	}
	verified, err := verifyLabStream(trial, config, bundle, events, starts, props, projection)
	return verified, obs, err
}

func verifyLabStream(
	trial *TrialEvidence, config, bundle map[string]any, events []map[string]any,
	starts map[string]map[string]any, props map[string]any, projection bool,
) (bool, error) {
	instance, _ := props["server_instance_id"].(string)
	tracker, err := NewLabObservationTracker(instance)
	if err != nil {
		return false, NewEvidenceError("lab_protocol_evidence_invalid")
	}
	cases := bundleCasesMap(bundle)
	var manifestFiles map[string]any
	if trial.manifest != nil {
		manifestFiles, _ = asMap(trial.manifest["files"])
	}
	bodies := map[string]map[string]any{}
	usage := map[string]map[string]any{}
	released := map[string]bool{}
	seenIDs := map[string]bool{}
	planFinished := false

	for _, ev := range events {
		reqID, _ := ev["request_id"].(string)
		kind, _ := ev["event_type"].(string)
		data, _ := asMap(ev["data"])
		switch kind {
		case "request_started":
			body, err := VerifySealedRequest(trial, ev, manifestFiles, "lab_request_unsealed")
			if err != nil {
				return false, err
			}
			rid, _ := body["lab_request_id"].(string)
			if seenIDs[rid] || body["lab_server_instance_id"] != instance {
				return false, NewEvidenceError("lab_request_binding_mismatch")
			}
			seenIDs[rid] = true
			prompt, err := ExpectedPrompt(config, cases, ev)
			if err != nil {
				return false, NewEvidenceError("lab_protocol_evidence_invalid")
			}
			evBody, _ := asMap(data["body"])
			stream, _ := evBody["stream"].(bool)
			expected, err := RequestBodyForAdapter(config, prompt, stream)
			if err != nil {
				return false, NewEvidenceError("lab_protocol_evidence_invalid")
			}
			expected["lab_request_id"] = rid
			expected["lab_server_instance_id"] = instance
			if _, hasCP := body["cache_policy"]; hasCP {
				gen, _ := asMap(config["generation"])
				expected["cache_policy"] = "disabled"
				expected["reasoning_mode"] = gen["reasoning_mode"]
			}
			if !ValuesEqual(body, expected) {
				return false, NewEvidenceError("lab_request_differs_from_plan")
			}
			bodies[reqID] = body
		case "lab_wire":
			if data["request_id"] != bodies[reqID]["lab_request_id"] || data["server_instance_id"] != instance {
				return false, NewEvidenceError("lab_wire_binding_mismatch")
			}
		case "lab_usage":
			usage[reqID] = data
		case "idle_observed":
			snap, ok := asMap(data["lab_snapshot"])
			if !ok {
				return false, NewEvidenceError("lab_idle_snapshot_missing")
			}
			life, _ := asMap(snap["lifecycle"])
			if err := tracker.AcceptLifecycle(life); err != nil {
				return false, NewEvidenceError("lab_protocol_evidence_invalid")
			}
			if snap["request"] != nil {
				reqSnap, _ := asMap(snap["request"])
				if err := tracker.AcceptRequest(reqSnap); err != nil {
					return false, NewEvidenceError("lab_protocol_evidence_invalid")
				}
				b, hasBody := bodies[reqID]
				if !hasBody || reqSnap["request_id"] != b["lab_request_id"] {
					return false, NewEvidenceError("lab_release_binding_mismatch")
				}
				if data["state"] == "idle" {
					released[reqID] = true
				}
			}
		case "run_stopped":
			if data["reason"] == "plan_finished" {
				planFinished = true
			}
		}
	}
	if planFinished {
		if len(released) != len(starts) {
			return false, NewEvidenceError("lab_finished_without_release_evidence")
		}
		for k := range starts {
			if !released[k] {
				return false, NewEvidenceError("lab_finished_without_release_evidence")
			}
		}
	}
	if !projection {
		if err := verifyLabParameters(trial, config, props, events, bodies, usage, manifestFiles); err != nil {
			return false, err
		}
	}
	return ObservationSealed(trial, "service_properties", "", "", manifestFiles)
}
