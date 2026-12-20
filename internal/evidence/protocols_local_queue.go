package evidence

import (
	"slices"
	"strings"
)

var localQueueSnapshotKeys = []string{
	"definition", "family", "served_model", "binding", "source",
	"raw_metrics", "observation", "client_uncertain", "missing_reason",
}

func checkLocalEndpoint(ep map[string]any, rawMetrics any, matchBody bool) error {
	sc, scOk := asInt64(ep["status_code"])
	if ep == nil || ep["available"] != true || !scOk || sc != 200 || ep["missing_reason"] != nil ||
		(matchBody && ep["body"] != rawMetrics) {
		return NewEvidenceError("local_engine_queue_source_mismatch")
	}
	return nil
}

func verifyLocalBoundService(trial *TrialEvidence, config map[string]any) (map[string]any, error) {
	identity, err := trial.Observation("identity", "", "")
	if err != nil || identity == nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	localID, lOk := asMap(identity["local_engine"])
	files, fOk := asSlice(identity["files"])
	if !lOk || !fOk {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	if _, err := ValidateFrozenLocalIdentity(config, localID, files); err != nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	binding, _ := asMap(localID["binding"])
	svc, err := ValidateLocalBinding(binding, config)
	if err != nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	capObs, err := trial.Observation("engine_capabilities", "", "")
	if err != nil || capObs == nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	eng, _ := asMap(config["engine"])
	family, _ := eng["family"].(string)
	served, _ := eng["served_model"].(string)
	if capObs["definition"] != LocalObservationDefinition || capObs["family"] != family || capObs["mode"] != "native" {
		return nil, NewEvidenceError("local_engine_capability_binding_mismatch")
	}
	eps, _ := asMap(capObs["endpoints"])
	modelsEP, _ := asMap(eps["/v1/models"])
	modelsBody, _ := modelsEP["body"].(string)
	if err := verifyLocalModelsBody(modelsBody, served, family); err != nil {
		return nil, err
	}
	props, err := trial.Observation("service_properties", "", "")
	if err != nil || props == nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	verEP, _ := asMap(eps[localVersionPaths[family]])
	verBody, _ := verEP["body"].(string)
	payload, err := parseLocalJSONBody(verBody)
	if err != nil {
		return nil, err
	}
	var health map[string]any
	if isEvidenceRuntimeConfigFamily(family) || family == "omlx" {
		hEP, _ := asMap(eps["/health"])
		hBody, _ := hEP["body"].(string)
		health, err = parseLocalJSONBody(hBody)
		if err != nil {
			return nil, err
		}
	}
	var expectedPID *int64
	if family == "omlx" {
		pid, _ := asInt64(svc["pid"])
		expectedPID = &pid
	}
	verified, err := ParseLocalService(family, payload, config, health, expectedPID)
	if err != nil {
		return nil, err
	}
	if family == "omlx" {
		hEP, _ := asMap(eps["/health"])
		msEP, _ := asMap(eps["/v1/models/status"])
		if err := checkLocalEndpoint(hEP, nil, false); err != nil {
			return nil, err
		}
		if err := checkLocalEndpoint(msEP, nil, false); err != nil {
			return nil, err
		}
		modelCfg, _ := asMap(config["model"])
		lp, _ := modelCfg["local_path"].(string)
		msBody, _ := msEP["body"].(string)
		if err := verifyOMLXModelsStatus(msBody, served, lp); err != nil {
			return nil, err
		}
		if _, err := VerifyLocalQueue("omlx", served, nil, payload); err != nil {
			return nil, err
		}
	}
	if !ValuesEqual(props, map[string]any{"service": verified, "observation": capObs}) {
		return nil, NewEvidenceError("local_engine_service_evidence_mismatch")
	}
	return svc, nil
}

func verifyLocalSnapshot(data, config, binding map[string]any) (bool, bool, error) {
	if data["scope"] != "native_endpoints" || data["missing_reason"] != "native_lifecycle_unavailable" {
		return false, false, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
	}
	signals, _ := asMap(data["signals"])
	snapshot, ok := asMap(signals["queue_snapshot"])
	if !ok {
		return false, false, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	eng, _ := asMap(config["engine"])
	family, _ := eng["family"].(string)
	allowedSources := []string{"/metrics"}
	if family == "omlx" {
		allowedSources = []string{"/api/status"}
	} else if isEvidenceRuntimeConfigFamily(family) {
		allowedSources = []string{"/metrics/prometheus", "/status"}
	}
	src, _ := snapshot["source"].(string)
	uncertain, uOk := snapshot["client_uncertain"].(bool)
	if !hasExactKeys(snapshot, localQueueSnapshotKeys) || snapshot["definition"] != "local-engine-queue.v1" ||
		snapshot["family"] != family || snapshot["served_model"] != eng["served_model"] ||
		!ValuesEqual(snapshot["binding"], binding) || !slices.Contains(allowedSources, src) || !uOk {
		return false, false, NewEvidenceError("local_engine_queue_binding_mismatch")
	}
	if snapshot["observation"] == nil {
		if snapshot["missing_reason"] != "local_engine_queue_unverified" || !uncertain {
			return false, false, NewEvidenceError("local_engine_queue_missing_reason")
		}
		return false, true, nil
	}
	if snapshot["missing_reason"] != nil {
		return false, false, NewEvidenceError("local_engine_queue_missing_reason")
	}
	observed, ok := asMap(snapshot["observation"])
	if !ok {
		return false, false, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	served, _ := snapshot["served_model"].(string)
	var parsed map[string]any
	var err error
	if isEvidenceRuntimeConfigFamily(family) {
		ep, _ := asMap(signals[src])
		if err := checkLocalEndpoint(ep, snapshot["raw_metrics"], src == "/metrics/prometheus"); err != nil {
			return false, false, err
		}
		if src == "/metrics/prometheus" {
			rm, _ := snapshot["raw_metrics"].(string)
			parsed, err = VerifyLocalQueue(family, served, &rm, nil)
		} else {
			prom, pOk := asMap(signals["/metrics/prometheus"])
			mr, mrOk := prom["missing_reason"].(string)
			if !pOk || prom["available"] != nil || prom["body"] != nil || !mrOk || strings.TrimSpace(mr) == "" || snapshot["raw_metrics"] != nil {
				return false, false, NewEvidenceError("local_engine_queue_source_mismatch")
			}
			epBody, _ := ep["body"].(string)
			stObj, pErr := parseLocalJSONBody(epBody)
			if pErr != nil {
				return false, false, pErr
			}
			parsed, err = VerifyLocalQueue(family, served, nil, stObj)
		}
	} else if family == "omlx" {
		ep, _ := asMap(signals["/api/status"])
		if err := checkLocalEndpoint(ep, nil, false); err != nil {
			return false, false, err
		}
		if snapshot["raw_metrics"] != nil {
			return false, false, NewEvidenceError("local_engine_queue_source_mismatch")
		}
		epBody, _ := ep["body"].(string)
		stObj, pErr := parseLocalJSONBody(epBody)
		if pErr != nil {
			return false, false, pErr
		}
		parsed, err = VerifyLocalQueue(family, served, nil, stObj)
	} else {
		rm, rmOk := snapshot["raw_metrics"].(string)
		if !rmOk {
			return false, false, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		parsed, err = VerifyLocalQueue(family, served, &rm, observed)
		if err == nil {
			ep, _ := asMap(signals["/metrics"])
			err = checkLocalEndpoint(ep, snapshot["raw_metrics"], true)
		}
	}
	if err != nil {
		return false, false, err
	}
	if !ValuesEqual(parsed, observed) {
		return false, false, NewEvidenceError("local_engine_queue_reconstruction_mismatch")
	}
	idle := parsed["idle"] == true
	return idle && !uncertain, uncertain, nil
}

// VerifyLocalQueueEvents replays local engine queue admission and clean receipt invariants offline.
func VerifyLocalQueueEvents(trial *TrialEvidence, config map[string]any, events []map[string]any) (bool, error) {
	eng, _ := asMap(config["engine"])
	if eng["adapter"] != LocalAdapter {
		return false, NewEvidenceError("local_engine_profile_required")
	}
	binding, err := verifyLocalBoundService(trial, config)
	if err != nil {
		return false, err
	}
	receiptKeys, err := trial.ObservationKeys("native_clean_receipt", "client_complete")
	if err != nil {
		return false, err
	}
	receipts := map[string]bool{}
	for _, k := range receiptKeys {
		receipts[k] = true
	}
	var ready, poisoned, finished bool
	var active, last string
	completed := map[string]bool{}
	postReady := map[string]bool{}
	for _, ev := range events {
		kind, _ := ev["event_type"].(string)
		key, _ := ev["request_id"].(string)
		hasKey := ev["request_id"] != nil
		data, _ := asMap(ev["data"])
		switch kind {
		case "native_observed":
			obsReady, uncertain, err := verifyLocalSnapshot(data, config, binding)
			if err != nil {
				return false, err
			}
			if (poisoned || active != "") && !uncertain {
				return false, NewEvidenceError("local_engine_uncertainty_erased")
			}
			poisoned = poisoned || uncertain
			if !hasKey {
				ready = obsReady
			} else if key != last || active != "" {
				return false, NewEvidenceError("local_engine_queue_request_mismatch")
			} else if obsReady {
				if !completed[key] {
					return false, NewEvidenceError("local_engine_failed_request_cleaned")
				}
				postReady[key] = true
				ready = true
			}
		case "request_started":
			if !ready || poisoned || active != "" {
				return false, NewEvidenceError("local_engine_request_without_queue_admission")
			}
			if last != "" && (!postReady[last] || !receipts[last]) {
				return false, NewEvidenceError("local_engine_request_before_clean_receipt")
			}
			ready = false
			active = key
		case "request_finished":
			if active != key {
				return false, NewEvidenceError("local_engine_queue_request_mismatch")
			}
			active = ""
			last = key
			if data["execution_state"] == "completed" {
				completed[key] = true
			} else {
				poisoned = true
			}
		case "idle_observed", "lab_wire":
			return false, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
		case "run_stopped":
			if data["reason"] == "plan_finished" {
				finished = true
			}
		}
	}
	if len(receipts) != len(postReady) {
		return false, NewEvidenceError("local_engine_queue_receipt_mismatch")
	}
	for k := range receipts {
		if !postReady[k] {
			return false, NewEvidenceError("local_engine_queue_receipt_mismatch")
		}
	}
	if finished {
		if active != "" || len(completed) != len(postReady) {
			return false, NewEvidenceError("local_engine_queue_receipt_mismatch")
		}
		for k := range completed {
			if !postReady[k] {
				return false, NewEvidenceError("local_engine_queue_receipt_mismatch")
			}
		}
	}
	return false, nil
}
