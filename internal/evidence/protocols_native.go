package evidence

import (
	"encoding/json"
	"errors"
)

var (
	observationEndpointPaths = []string{
		"/lab/v1/identity", "/lab/v1/lifecycle", "/health", "/v1/models", "/slots", "/metrics", "/props",
	}
	localEndpointPaths = map[string]bool{
		"/lab/v1/identity": true, "/lab/v1/lifecycle": true, "/health": true, "/v1/models": true,
		"/slots": true, "/metrics": true, "/props": true, "/version": true, "/v1/status": true,
		"/metrics/prometheus": true, "/status": true, "/api/status": true, "/v1/models/status": true,
	}
	wireUsageKeys = []string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens", "usage_missing_reasons"}
	zeroHex32     = "00000000000000000000000000000000"
)

// CleanReceiptName returns the legacy v1 filename for a native clean receipt.
func CleanReceiptName(key string) string {
	return "client-http-clean-" + SHA256Bytes([]byte(key)) + ".json"
}

// VerifySealedRequest verifies that event's prepared request container is sealed and returns its body.
func VerifySealedRequest(trial *TrialEvidence, event map[string]any, manifestFiles map[string]any, unsealedReason string) (map[string]any, error) {
	if manifestFiles != nil {
		ref, err := trial.RequestRef(event)
		if err != nil {
			return nil, err
		}
		p, _ := ref["path"].(string)
		if _, ok := manifestFiles[p]; !ok {
			return nil, NewEvidenceError(unsealedReason)
		}
	}
	return trial.RequestBody(event)
}

// VerifyCleanReceipts validates native_clean_receipt observations against completed requests.
func VerifyCleanReceipts(
	trial *TrialEvidence, events []map[string]any, clientIDs map[string]string, allowPending bool,
) error {
	var manifestFiles map[string]any
	if trial.manifest != nil {
		manifestFiles, _ = asMap(trial.manifest["files"])
	}
	completed := map[string]map[string]any{}
	for _, e := range events {
		if e["event_type"] == "request_finished" {
			data, _ := asMap(e["data"])
			if data["execution_state"] == "completed" {
				if reqID, ok := e["request_id"].(string); ok {
					completed[reqID] = e
				}
			}
		}
	}
	keys, err := trial.ObservationKeys("native_clean_receipt", "client_complete")
	if err != nil {
		return err
	}
	actual := map[string]bool{}
	for _, k := range keys {
		actual[k] = true
		if _, ok := completed[k]; !ok {
			return NewEvidenceError("native_clean_receipt_inventory_mismatch")
		}
	}
	for reqID, ev := range completed {
		if !actual[reqID] {
			if trial.layoutVersion == LayoutVersionV1 || allowPending {
				continue
			}
			return NewEvidenceError("native_clean_receipt_missing")
		}
		if manifestFiles != nil {
			sealed, err := ObservationSealed(trial, "native_clean_receipt", "client_complete", reqID, manifestFiles)
			if err != nil {
				return err
			}
			if !sealed {
				return NewEvidenceError("native_clean_receipt_unsealed")
			}
		}
		receipt, err := trial.Observation("native_clean_receipt", "client_complete", reqID)
		if err != nil {
			return err
		}
		if receipt == nil {
			return NewEvidenceError("native_clean_receipt_binding_mismatch")
		}
		data, _ := asMap(ev["data"])
		cid, hasCID := clientIDs[reqID]
		if !hasCID {
			return NewEvidenceError("native_clean_receipt_binding_mismatch")
		}
		expected := map[string]any{
			"run_id":            ev["run_id"],
			"request_id":        reqID,
			"client_request_id": cid,
			"dirty_token":       receipt["dirty_token"],
			"completion_scope":  "client_http",
			"basis":             "validated_http_response_and_closed_context",
			"finish_reason":     expectedCleanReceiptFinishReason(data, receipt),
			"missing_reason":    "native_lifecycle_unavailable",
		}
		if !ValuesEqual(receipt, expected) || !isHex(receipt["dirty_token"], 32) {
			return NewEvidenceError("native_clean_receipt_binding_mismatch")
		}
	}
	return nil
}

// VerifyCompletedWire finalizes a wire decoder and matches its content, finish_reason, and usage.
func VerifyCompletedWire(
	decoder *GenerationDecoder, event, data, recordedUsage map[string]any,
	invalidReason, terminalReason, usageReason string, catchProtocolErr bool,
) error {
	if decoder == nil {
		return NewEvidenceError(invalidReason)
	}
	mono, _ := asNonNegInt(event["monotonic_ns"])
	result, err := decoder.Finish(mono)
	if err != nil {
		if catchProtocolErr {
			var lpe *LabProtocolError
			if errors.As(err, &lpe) {
				return NewEvidenceError(invalidReason)
			}
		}
		return err
	}
	if !ValuesEqual(result["content"], data["content"]) ||
		!ValuesEqual(result["reasoning"], data["reasoning"]) ||
		!ValuesEqual(result["completion_tokens"], data["completion_tokens"]) ||
		!ValuesEqual(result["finish_reason"], data["raw_finish_reason"]) {
		return NewEvidenceError(terminalReason)
	}
	expectedUsage := map[string]any{}
	for _, f := range wireUsageKeys {
		expectedUsage[f] = result[f]
	}
	if !ValuesEqual(recordedUsage, expectedUsage) {
		return NewEvidenceError(usageReason)
	}
	return nil
}

func validateEndpointRecord(rec map[string]any) bool {
	if rec == nil || !hasExactKeys(rec, []string{"available", "missing_reason", "status_code", "body"}) {
		return false
	}
	if rec["available"] != true && rec["available"] != nil {
		return false
	}
	if rec["missing_reason"] != nil && !isLabel(rec["missing_reason"]) {
		return false
	}
	if rec["status_code"] != nil && !isNonNeg(rec["status_code"]) {
		return false
	}
	if rec["body"] != nil {
		if _, ok := rec["body"].(string); !ok {
			return false
		}
	}
	return true
}

func validateEngineObservationSchema(val map[string]any) error {
	if val == nil {
		return NewEvidenceError("engine_observation_invalid")
	}
	isLocalObs := val["definition"] == LocalObservationDefinition
	if isLocalObs {
		if !hasExactKeys(val, []string{"definition", "family", "mode", "engine", "generation", "endpoints", "request_id_scope", "native_cancel", "process_evidence"}) {
			return NewEvidenceError("engine_observation_invalid")
		}
		fam, _ := val["family"].(string)
		if val["mode"] != "native" || val["engine"] != LocalAdapter || !localFamilies[fam] {
			return NewEvidenceError("engine_observation_invalid")
		}
	} else {
		if !hasExactKeys(val, []string{"mode", "engine", "generation", "endpoints", "request_id_scope", "native_cancel", "process_evidence"}) {
			return NewEvidenceError("engine_observation_invalid")
		}
		if (val["mode"] != "lab" && val["mode"] != "native") || (val["engine"] != "kvmem" && val["engine"] != "ninfer") {
			return NewEvidenceError("engine_observation_invalid")
		}
	}
	if val["generation"] != "/v1/chat/completions" ||
		(val["request_id_scope"] != "engine" && val["request_id_scope"] != "client_only") ||
		!isLabel(val["process_evidence"]) {
		return NewEvidenceError("engine_observation_invalid")
	}
	nc, ncOk := asMap(val["native_cancel"])
	if !ncOk || !hasExactKeys(nc, []string{"value", "missing_reason"}) || nc["value"] != nil || !isLabel(nc["missing_reason"]) {
		return NewEvidenceError("engine_observation_invalid")
	}
	eps, epsOk := asMap(val["endpoints"])
	if !epsOk {
		return NewEvidenceError("engine_observation_invalid")
	}
	if isLocalObs {
		for k, raw := range eps {
			m, ok := asMap(raw)
			if !localEndpointPaths[k] || !ok || !validateEndpointRecord(m) {
				return NewEvidenceError("engine_observation_invalid")
			}
		}
	} else {
		if !hasExactKeys(eps, observationEndpointPaths) {
			return NewEvidenceError("engine_observation_invalid")
		}
		for _, p := range observationEndpointPaths {
			m, ok := asMap(eps[p])
			if !ok || !validateEndpointRecord(m) {
				return NewEvidenceError("engine_observation_invalid")
			}
		}
	}
	return nil
}

// ObservationEvidence loads and verifies engine_capabilities against config and manifest.
func ObservationEvidence(trial *TrialEvidence, config map[string]any) (map[string]any, error) {
	val, err := trial.Observation("engine_capabilities", "", "")
	if err != nil {
		if IsEvidenceCode(err, "original_evidence_unsealed") {
			return nil, NewEvidenceError("engine_observation_manifest_mismatch")
		}
		return nil, err
	}
	if val == nil {
		if trial.layoutVersion == LayoutVersionV2 && trial.manifest != nil && trial.manifest["engine_observation"] != nil {
			return nil, NewEvidenceError("engine_observation_manifest_mismatch")
		}
		return nil, nil
	}
	if err := validateEngineObservationSchema(val); err != nil {
		return nil, err
	}
	eng, _ := asMap(config["engine"])
	if val["engine"] != eng["adapter"] || (val["mode"] != "lab" && val["mode"] != "native") {
		return nil, NewEvidenceError("engine_observation_binding_mismatch")
	}
	if IsLocalConfig(config) && (val["definition"] != LocalObservationDefinition || val["family"] != eng["family"]) {
		return nil, NewEvidenceError("engine_observation_binding_mismatch")
	}
	if trial.manifest != nil {
		files, _ := asMap(trial.manifest["files"])
		sealed, sErr := ObservationSealed(trial, "engine_capabilities", "", "", files)
		if sErr != nil {
			return nil, sErr
		}
		if !sealed || !ValuesEqual(trial.manifest["engine_observation"], val) {
			return nil, NewEvidenceError("engine_observation_manifest_mismatch")
		}
	}
	if val["mode"] == "native" {
		nc, _ := asMap(val["native_cancel"])
		if val["request_id_scope"] != "client_only" || nc["value"] != nil {
			return nil, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
		}
		if eng["observation_mode"] == "lab_required" {
			return nil, NewEvidenceError("required_lab_observation_missing")
		}
	}
	eps, _ := asMap(val["endpoints"])
	for _, raw := range eps {
		rec, _ := asMap(raw)
		if rec["available"] == true {
			sc, scOk := asInt64(rec["status_code"])
			_, bodyIsStr := rec["body"].(string)
			if !scOk || sc != 200 || rec["missing_reason"] != nil || !bodyIsStr {
				return nil, NewEvidenceError("native_endpoint_evidence_invalid")
			}
		} else if rec["available"] != nil || !isLabel(rec["missing_reason"]) {
			return nil, NewEvidenceError("native_missing_reason_required")
		}
	}
	return val, nil
}

// VerifyNative reconstructs native/local wire streams and verifies clean receipts offline.
func VerifyNative(
	trial *TrialEvidence, config, bundle map[string]any, events []map[string]any,
) (bool, error) {
	cases := bundleCasesMap(bundle)
	decoders := map[string]*GenerationDecoder{}
	osOpsCases := map[string]map[string]any{}
	usages := map[string]map[string]any{}
	clientIDs := map[string]string{}
	seenIDs := map[string]string{}
	var manifestFiles map[string]any
	if trial.manifest != nil {
		manifestFiles, _ = asMap(trial.manifest["files"])
	}
	for _, ev := range events {
		reqID, _ := ev["request_id"].(string)
		kind, _ := ev["event_type"].(string)
		data, _ := asMap(ev["data"])
		mono, _ := asNonNegInt(ev["monotonic_ns"])
		switch kind {
		case "request_started":
			body, err := VerifySealedRequest(trial, ev, manifestFiles, "native_request_unsealed")
			if err != nil {
				return false, err
			}
			prompt, err := ExpectedPrompt(config, cases, ev)
			if err != nil {
				return false, err
			}
			evBody, _ := asMap(data["body"])
			stream, _ := evBody["stream"].(bool)
			cid, _ := data["case_id"].(string)
			if caseDoc := cases[cid]; isOSOpsCaseDoc(caseDoc) {
				if err := verifyOSOpsNativeRequestBody(config, body, prompt, stream); err != nil {
					return false, err
				}
				osOpsCases[reqID] = caseDoc
				continue
			}
			expected, err := RequestBodyForAdapter(config, prompt, stream)
			if err != nil {
				return false, err
			}
			if !ValuesEqual(body, expected) {
				return false, NewEvidenceError("native_request_differs_from_plan")
			}
			dec, err := NewGenerationDecoder(zeroHex32, zeroHex32, stream, mono, true)
			if err != nil {
				return false, NewEvidenceError("native_completed_invalid_wire")
			}
			decoders[reqID] = dec
		case "native_wire":
			cid, _ := data["client_request_id"].(string)
			if _, isOSOps := osOpsCases[reqID]; isOSOps {
				if owner, seen := seenIDs[cid]; seen && owner != reqID {
					return false, NewEvidenceError("native_client_id_reused")
				}
				seenIDs[cid] = reqID
				clientIDs[reqID] = cid
				continue
			}
			dec, started := decoders[reqID]
			if !started {
				return false, NewEvidenceError("native_wire_without_start")
			}
			if prev, has := clientIDs[reqID]; !has {
				if _, used := seenIDs[cid]; used {
					return false, NewEvidenceError("native_client_id_reused")
				}
				seenIDs[cid] = reqID
				clientIDs[reqID] = cid
			} else if prev != cid {
				return false, NewEvidenceError("native_wire_client_id_changed")
			}
			if dec != nil {
				txt, _ := data["text"].(string)
				if err := dec.Feed([]byte(txt), mono); err != nil {
					decoders[reqID] = nil
				}
			}
		case "lab_usage":
			usages[reqID] = data
		case "request_finished":
			if data["execution_state"] == "completed" {
				if caseDoc, isOSOps := osOpsCases[reqID]; isOSOps {
					if err := verifyOSOpsEpisodeFinished(caseDoc, data); err != nil {
						return false, err
					}
					continue
				}
				if err := VerifyCompletedWire(
					decoders[reqID], ev, data, usages[reqID],
					"native_completed_invalid_wire", "native_wire_terminal_mismatch", "native_usage_evidence_mismatch", true,
				); err != nil {
					return false, err
				}
			}
		case "idle_observed", "lab_wire":
			return false, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
		}
	}
	if err := VerifyCleanReceipts(trial, events, clientIDs, IsLocalConfig(config)); err != nil {
		return false, err
	}
	return false, nil
}

func isOSOpsCaseDoc(caseDoc map[string]any) bool {
	if caseDoc == nil {
		return false
	}
	cat, _ := caseDoc["category"].(string)
	return cat == "os_windows" || cat == "os_linux" || cat == "os_macos"
}

func verifyOSOpsNativeRequestBody(config, body map[string]any, prompt string, stream bool) error {
	expected, err := RequestBodyForAdapter(config, prompt, stream)
	if err != nil {
		return err
	}
	for _, key := range []string{"model", "stream", "temperature", "max_tokens"} {
		if !ValuesEqual(body[key], expected[key]) {
			return NewEvidenceError("native_request_differs_from_plan")
		}
	}
	tools, ok := asSlice(body["tools"])
	if !ok || len(tools) == 0 {
		return NewEvidenceError("native_request_differs_from_plan")
	}
	msgs, ok := asSlice(body["messages"])
	if !ok || len(msgs) == 0 {
		return NewEvidenceError("native_request_differs_from_plan")
	}
	lastMsg, _ := asMap(msgs[len(msgs)-1])
	if lastMsg["role"] != "user" || lastMsg["content"] != prompt {
		return NewEvidenceError("native_request_differs_from_plan")
	}
	return nil
}

func expectedCleanReceiptFinishReason(data, receipt map[string]any) any {
	if data["raw_finish_reason"] == "stop" && receipt["finish_reason"] == "tool_calls" {
		if osOpsSnapshotStopReason(data["content"]) == "max_turns" {
			return "tool_calls"
		}
	}
	return data["raw_finish_reason"]
}

func osOpsSnapshotStopReason(content any) string {
	raw, ok := content.(string)
	if !ok || raw == "" {
		return ""
	}
	var snap struct {
		Kind       string `json:"kind"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil || snap.Kind != "osenv_episode.v1" {
		return ""
	}
	return snap.StopReason
}

func verifyOSOpsEpisodeFinished(caseDoc, data map[string]any) error {
	raw, _ := data["content"].(string)
	var snap struct {
		Kind    string `json:"kind"`
		Session *struct {
			CaseID string `json:"case_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil ||
		snap.Kind != "osenv_episode.v1" ||
		snap.Session == nil ||
		snap.Session.CaseID != caseDoc["case_id"] {
		return NewEvidenceError("native_wire_terminal_mismatch")
	}
	return nil
}
