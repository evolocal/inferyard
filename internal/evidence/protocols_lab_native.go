package evidence

import (
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
)

const (
	LabProtocolVersion    = "lab_observation.v1"
	TokenBudgetDefinition = "token-budgets.v2"
	FixedOutputMode       = "strict_fixed_length"
	maxLabResponseBytes   = 2 * 1024 * 1024
)

var (
	labActivePhases   = []string{"accepted_waiting", "preparing", "prefilling", "decoding", "output_draining", "releasing"}
	labEngines        = map[string]string{"ninfer": "ninfer", "kvmem": "gguf"}
	labCapabilityKeys = []string{"lifecycle", "request_cancel", "request_id", "token_budget", "effective_parameters"}
	labCancelErrors   = []string{"instance_mismatch", "duplicate_request_id", "request_not_found", "request_expired", "request_registry_full"}
	labOutcomes       = []string{"completed", "failed", "cancelled"}
	labEndpoints      = []string{"/lab/v1/identity", "/lab/v1/lifecycle", "/health", "/v1/models", "/slots", "/metrics", "/props"}
	localEndpoints    = append(append([]string(nil), labEndpoints...), "/version", "/v1/status", "/metrics/prometheus", "/status", "/api/status", "/v1/models/status")
	labIdentityKeys   = []string{"protocol", "server_instance_id", "engine", "build_id", "model", "template_sha256", "capabilities"}
	labLifecycleKeys  = []string{"protocol", "server_instance_id", "snapshot_seq", "poisoned", "active_total", "stages", "requests"}
	labRequestKeys    = []string{"protocol", "server_instance_id", "snapshot_seq", "request_id", "phase", "cancel_requested", "outcome"}
	labCancelOKKeys   = []string{"protocol", "server_instance_id", "request_id", "disposition"}
	obsBaseKeys       = []string{"mode", "engine", "generation", "request_id_scope", "process_evidence", "native_cancel", "endpoints"}
	obsLocalKeys      = append([]string{"definition", "family"}, obsBaseKeys...)
	receiptKeys       = []string{"run_id", "request_id", "client_request_id", "dirty_token", "completion_scope", "basis", "finish_reason", "missing_reason"}
)

type LabProtocolError struct{ Reason string }

func (e *LabProtocolError) Error() string { return e.Reason }

func parseStrictJSONObject(raw []byte) (map[string]any, bool) {
	if utf8.Valid(raw) {
		if val, err := canonicaljson.ParseStrict(raw); err == nil {
			return asMap(val)
		}
	}
	return nil, false
}

func loadLabStrict(raw []byte, reason string) (map[string]any, error) {
	if len(raw) <= maxLabResponseBytes {
		if m, ok := parseStrictJSONObject(raw); ok {
			return m, nil
		}
	}
	return nil, &LabProtocolError{Reason: reason}
}

func checkLabIDs(inst, wantInst, reqID, wantReq string) error {
	if wantInst != "" && inst != wantInst {
		return &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	if wantReq != "" && reqID != wantReq {
		return &LabProtocolError{Reason: "lab_request_mismatch"}
	}
	return nil
}

// --- Lab Protocol Validation & Tracker ---

func validateLabIdentityMap(data map[string]any, expectedEngine string) error {
	modelKind, validEng := labEngines[expectedEngine]
	buildID, model, caps := strAt(data, "build_id"), mapAt(data, "model"), mapAt(data, "capabilities")
	if !validEng || !hasExactKeys(data, labIdentityKeys) || data["protocol"] != LabProtocolVersion || data["engine"] != expectedEngine ||
		!isHex(data["server_instance_id"], 32) || len(buildID) < 1 || len(buildID) > 128 ||
		slices.ContainsFunc([]byte(buildID), func(b byte) bool { return b < 0x20 || b > 0x7E }) ||
		len(model) != 3 || model["kind"] != modelKind || !isHex(model["sha256"], 64) || !isPos(model["bytes"]) ||
		(data["template_sha256"] != nil && !isHex(data["template_sha256"], 64)) || !hasExactKeys(caps, labCapabilityKeys) ||
		slices.ContainsFunc(labCapabilityKeys, func(k string) bool { return !isBool(caps[k]) }) {
		return &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	return nil
}

func ParseLabIdentity(raw []byte, expectedEngine string) (map[string]any, error) {
	data, err := loadLabStrict(raw, "lab_invalid_identity")
	if err != nil {
		return nil, err
	}
	return data, validateLabIdentityMap(data, expectedEngine)
}

func validateLabLifecycleMap(data map[string]any, expectedInstance string) (int64, bool, error) {
	inv := &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	activeTotal, atOk := asNonNegInt(data["active_total"])
	poisoned, pOk := data["poisoned"].(bool)
	stages := mapAt(data, "stages")
	reqs, rOk := asSlice(data["requests"])
	if !hasExactKeys(data, labLifecycleKeys) || data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) ||
		!isPos(data["snapshot_seq"]) || !pOk || !atOk || !hasExactKeys(stages, labActivePhases) || !rOk || len(reqs) > 16 || activeTotal != int64(len(reqs)) {
		return 0, false, inv
	}
	seen, tally := map[string]bool{}, map[string]int64{}
	for _, raw := range reqs {
		r, ok := asMap(raw)
		rid, ph := strAt(r, "request_id"), strAt(r, "phase")
		if !ok || len(r) != 3 || !isHex(rid, 32) || seen[rid] || !slices.Contains(labActivePhases, ph) || !isBool(r["cancel_requested"]) {
			return 0, false, inv
		}
		seen[rid], tally[ph] = true, tally[ph]+1
	}
	for _, p := range labActivePhases {
		if v, ok := asNonNegInt(stages[p]); !ok || v != tally[p] {
			return 0, false, inv
		}
	}
	return activeTotal, poisoned, checkLabIDs(strAt(data, "server_instance_id"), expectedInstance, "", "")
}

func validateLabRequestMap(data map[string]any, expectedInstance, expectedRequest string) error {
	ph := strAt(data, "phase")
	if !hasExactKeys(data, labRequestKeys) || data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) ||
		!isHex(data["request_id"], 32) || !isPos(data["snapshot_seq"]) || !isBool(data["cancel_requested"]) ||
		(ph == "released" && !slices.Contains(labOutcomes, strAt(data, "outcome"))) ||
		(ph != "released" && (!slices.Contains(labActivePhases, ph) || data["outcome"] != nil)) {
		return &LabProtocolError{Reason: "lab_invalid_request"}
	}
	return checkLabIDs(strAt(data, "server_instance_id"), expectedInstance, strAt(data, "request_id"), expectedRequest)
}

func validateLabCancelMap(data map[string]any, expectedInstance, expectedRequest string) (bool, error) {
	if len(data) == 2 && data["protocol"] == LabProtocolVersion && slices.Contains(labCancelErrors, strAt(data, "error")) {
		return true, nil
	}
	disp := strAt(data, "disposition")
	if !hasExactKeys(data, labCancelOKKeys) || data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) ||
		!isHex(data["request_id"], 32) || (disp != "accepted" && disp != "already_released") {
		return false, &LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	return false, checkLabIDs(strAt(data, "server_instance_id"), expectedInstance, strAt(data, "request_id"), expectedRequest)
}

func isLabIdleMap(snapshot map[string]any) bool {
	active, poisoned, err := validateLabLifecycleMap(snapshot, "")
	return err == nil && active == 0 && !poisoned
}

type labSeq struct {
	n    int64
	snap map[string]any
}
type labReq struct {
	rank   int
	cancel bool
}
type LabObservationTracker struct {
	instanceID string
	seq        map[string]labSeq
	req        map[string]labReq
}

func NewLabObservationTracker(instanceID string) (*LabObservationTracker, error) {
	if !isHex(instanceID, 32) {
		return nil, &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	return &LabObservationTracker{instanceID, map[string]labSeq{}, map[string]labReq{}}, nil
}

func (t *LabObservationTracker) checkSeq(key string, seq int64, data map[string]any) error {
	if prev, ok := t.seq[key]; ok {
		if seq < prev.n || (seq == prev.n && !ValuesEqual(data, prev.snap)) {
			return &LabProtocolError{Reason: "lab_observation_regressed"}
		}
		if seq == prev.n {
			return nil
		}
	}
	t.seq[key] = labSeq{seq, deepCopyMap(data)}
	return nil
}

func (t *LabObservationTracker) checkReq(reqID string, rank int, cancel bool) error {
	if prev, ok := t.req[reqID]; ok && (rank < prev.rank || (prev.cancel && !cancel)) {
		return &LabProtocolError{Reason: "lab_observation_regressed"}
	}
	t.req[reqID] = labReq{rank, cancel}
	return nil
}

func (t *LabObservationTracker) AcceptLifecycle(snapshot map[string]any) error {
	if _, _, err := validateLabLifecycleMap(snapshot, t.instanceID); err != nil {
		return err
	}
	seq, _ := asPosInt(snapshot["snapshot_seq"])
	if err := t.checkSeq("", seq, snapshot); err != nil {
		return err
	}
	reqs, _ := asSlice(snapshot["requests"])
	for _, raw := range reqs {
		r, _ := asMap(raw)
		if err := t.checkReq(strAt(r, "request_id"), slices.Index(labActivePhases, strAt(r, "phase")), r["cancel_requested"].(bool)); err != nil {
			return err
		}
	}
	return nil
}

func (t *LabObservationTracker) AcceptRequest(snapshot map[string]any) error {
	if err := validateLabRequestMap(snapshot, t.instanceID, ""); err != nil {
		return err
	}
	rid, ph := strAt(snapshot, "request_id"), strAt(snapshot, "phase")
	seq, _ := asPosInt(snapshot["snapshot_seq"])
	rank := map[bool]int{false: slices.Index(labActivePhases, ph), true: len(labActivePhases)}[ph == "released"]
	if err := t.checkSeq(rid, seq, snapshot); err != nil {
		return err
	}
	return t.checkReq(rid, rank, snapshot["cancel_requested"].(bool))
}

// --- Lab Parameters & Token Budgets ---

func ParseLabParameterResponse(raw []byte, binding map[string]any, keys []string, requestID string) (map[string]any, error) {
	m, err := loadLabStrict(raw, "lab_parameter_contract_invalid")
	if err != nil || !hasExactKeys(m, append([]string{"protocol", "server_instance_id"}, keys...)) || m["protocol"] != LabProtocolVersion {
		return nil, &PreflightError{Code: "lab_parameter_contract_invalid"}
	}
	if err := checkLabIDs(strAt(m, "server_instance_id"), strAt(binding, "server_instance_id"), strAt(m, "request_id"), requestID); err != nil {
		return nil, &PreflightError{Code: err.Error()}
	}
	return m, nil
}

func asBudgetNonNegInt(v any) (int64, bool) {
	if n, ok := asNonNegInt(v); ok {
		return n, true
	}
	switch f := v.(type) {
	case float64:
		if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || math.Trunc(f) != f || f >= float64(1<<63) {
			return 0, false
		}
		return int64(f), true
	case float32:
		d := float64(f)
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 || math.Trunc(d) != d || d >= float64(1<<63) {
			return 0, false
		}
		return int64(d), true
	default:
		return 0, false
	}
}

func ValidateLabBudget(val, config map[string]any) error {
	inTok, inOk := asNonNegInt(val["input_tokens"])
	ctxSize, ctxOk := asPosInt(val["context_size"])
	cfgCtx, cfgCtxOk := asBudgetNonNegInt(mapAt(config, "conditions")["context_size"])
	maxTok, maxOk := asBudgetNonNegInt(mapAt(config, "generation")["max_tokens"])
	switch {
	case !inOk || !ctxOk || !isHex(val["template_prompt_sha256"], 64):
		return &PreflightError{Code: "lab_token_budget_invalid"}
	case !cfgCtxOk || ctxSize != cfgCtx || val["template_sha256"] != mapAt(config, "model")["template_sha256"]:
		return &PreflightError{Code: "lab_token_budget_binding_mismatch"}
	case !maxOk:
		return &PreflightError{Code: "context_budget_invalid"}
	case inTok > ctxSize || maxTok > ctxSize-inTok:
		return &PreflightError{Code: "context_budget_exceeded"}
	}
	return nil
}

func EffectiveLabEvidence(val, config map[string]any) map[string]any {
	gen, valGen := mapAt(config, "generation"), mapAt(val, "generation")
	params := make(map[string]any, len(gen))
	for k, req := range gen {
		params[k] = map[string]any{"requested": req, "effective": valGen[k], "source": "/lab/v1/requests/ID/parameters", "verification": "verified"}
	}
	return map[string]any{
		"parameters": params, "template_count_matches_usage": true, "lab_parameters": val,
		"stop": map[string]any{"value": gen["stop"], "source": "lab_parameters"}, "reasoning": map[string]any{"value": gen["reasoning_mode"], "source": "lab_parameters"},
		"cache": map[string]any{"value": "disabled", "source": "lab_parameters"},
	}
}

type TokenBudgetTarget struct{ Phase, CaseID string }

func PlannedTokenBudgetInputs(config map[string]any, selected []string, kind string) []TokenBudgetTarget {
	if kind == "check" {
		return []TokenBudgetTarget{{Phase: "probe"}}
	}
	var out []TokenBudgetTarget
	if wc, ok := asInt64(mapAt(config, "execution")["warmup_count"]); ok && wc > 0 {
		out = append(out, TokenBudgetTarget{Phase: "warmup"})
	}
	for _, cid := range selected {
		out = append(out, TokenBudgetTarget{Phase: "formal", CaseID: cid})
	}
	return out
}

func parseTokenBudgets(value any) ([]TokenBudgetTarget, map[string]any, error) {
	if err := RequireVersion(value, "definition", []any{TokenBudgetDefinition}, "token-budgets"); err != nil {
		return nil, nil, err
	}
	m, _ := asMap(value)
	rawEntries, ok := asSlice(m["entries"])
	if len(m) != 2 || !ok {
		return nil, nil, NewEvidenceError("token_budget_definition_invalid")
	}
	seen, targets := map[TokenBudgetTarget]bool{}, make([]TokenBudgetTarget, 0, len(rawEntries))
	var probe map[string]any
	for _, raw := range rawEntries {
		e, eOk := asMap(raw)
		phase, cid, budget := strAt(e, "phase"), strAt(e, "case_id"), mapAt(e, "budget")
		if !eOk || len(e) != 3 || budget == nil || (phase != "probe" && phase != "warmup" && phase != "formal") || (phase == "formal") == (e["case_id"] == nil || cid == "") {
			return nil, nil, NewEvidenceError("token_budget_entry_invalid")
		}
		key := TokenBudgetTarget{phase, cid}
		if seen[key] {
			return nil, nil, NewEvidenceError("token_budget_inventory_mismatch")
		}
		seen[key], targets = true, append(targets, key)
		if phase == "probe" {
			probe = budget
		}
	}
	return targets, probe, nil
}

func requireSealedObs(trial *TrialEvidence, kind, stage, key, unsealedCode string) error {
	if trial.manifest == nil {
		return nil
	}
	if sealed, err := trial.ObservationSealed(kind, stage, key); err != nil || !sealed {
		return firstErr(err, NewEvidenceError(unsealedCode))
	}
	return nil
}

func readSealedObs(trial *TrialEvidence, kind, stage, unsealedCode string) (map[string]any, error) {
	obs, err := trial.Observation(kind, stage, "")
	if IsEvidenceCode(err, "original_evidence_unsealed") {
		return nil, NewEvidenceError(unsealedCode)
	}
	if err != nil || obs == nil {
		return obs, err
	}
	return obs, requireSealedObs(trial, kind, stage, "", unsealedCode)
}

func ReadTokenBudgets(trial *TrialEvidence, config map[string]any, selected []string, kind string) (string, map[string]any, error) {
	val, err := readSealedObs(trial, "token_budgets", "", "token_budget_evidence_unsealed")
	if err != nil || val == nil {
		return "", nil, err
	}
	observed, _, err := parseTokenBudgets(val)
	if err != nil {
		return "", nil, err
	}
	kind = strOrDefault(kind, "run")
	expected := PlannedTokenBudgetInputs(config, selected, kind)
	if !slices.Equal(observed, expected) && (kind == "check" || !slices.Equal(observed, append([]TokenBudgetTarget{{Phase: "probe"}}, expected...))) {
		return "", nil, NewEvidenceError("token_budget_inventory_mismatch")
	}
	return "token_budgets", val, nil
}

func ProbeTokenBudget(value any) (map[string]any, error) {
	_, probe, err := parseTokenBudgets(value)
	if err == nil && probe == nil {
		err = NewEvidenceError("token_budget_inventory_mismatch")
	}
	return probe, err
}

// --- Request Body, Fixed Output & Prefix Cache Verification ---

func RequestBodyForAdapter(config map[string]any, prompt string, stream bool) (map[string]any, error) {
	eng, gen, model := mapAt(config, "engine"), mapAt(config, "generation"), mapAt(config, "model")
	adapter := strAt(eng, "adapter")
	body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": prompt}}, "stream": stream}
	if stream {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	switch adapter {
	case "prism_llama_server_v1", "llama_cpp_b11146_v1", "kvmem", "ninfer":
		body["model"], body["n"] = model["display_name"], int64(1)
		if adapter == "prism_llama_server_v1" || adapter == "llama_cpp_b11146_v1" {
			body["cache_prompt"] = mapAt(config, "conditions")["cache_policy"] == "enabled"
			body["chat_template_kwargs"] = map[string]any{"enable_thinking": gen["reasoning_mode"] == "on"}
		}
		for k, v := range gen {
			if k != "seed_support" && k != "reasoning_mode" {
				body[k] = deepCopyValue(v)
			}
		}
	case LocalAdapter:
		body["model"], body["temperature"], body["max_tokens"] = eng["served_model"], gen["temperature"], gen["max_tokens"]
		if PromptCacheDisabled(config) {
			body["cache_prompt"] = false
		}
		if mode, exists := gen["reasoning_mode"]; exists {
			if !evidenceUsesReasoningEffort(strAt(eng, "family")) {
				body["chat_template_kwargs"] = map[string]any{"enable_thinking": mode == "on"}
			} else if mode != nil {
				effort := "none"
				if mode == "on" {
					effort = map[bool]string{false: "medium", true: "high"}[strings.Contains(strings.ToLower(strAt(eng, "served_model")+" "+strAt(model, "display_name")+" "+strAt(model, "local_path")), "qwen4-35b-a3b")]
				}
				body["reasoning_effort"] = effort
			}
		}
	default:
		return nil, &ContractError{Field: "config.engine.adapter", Reason: "adapter is not implemented"}
	}
	return body, nil
}

func FixedOutputEnabled(workload map[string]any) bool {
	return workload["output_mode"] == FixedOutputMode
}

func VerifyFixedOutputProbe(effective, response map[string]any, target int64) (map[string]any, error) {
	slots, ok := asSlice(effective["slots"])
	if !ok || len(slots) != 1 {
		return nil, &PreflightError{Code: "strict_output_probe_not_verified"}
	}
	slot0, _ := asMap(slots[0])
	params := mapAt(slot0, "params")
	maxTok, maxOk := asInt64(params["max_tokens"])
	compTok, compOk := asInt64(response["completion_tokens"])
	if params["ignore_eos"] != true || !maxOk || maxTok != target || response["execution_state"] != "completed" ||
		response["raw_finish_reason"] != "length" || !compOk || compTok != target ||
		response["token_source"] != "endpoint.usage" || response["token_scope"] != "completion_tokens" {
		return nil, &PreflightError{Code: "strict_output_probe_not_verified"}
	}
	return map[string]any{"definition": "strict_fixed_output.v1", "target_tokens": target, "ignore_eos": true, "source": "slots.params+probe.usage", "stop_scope": "empty_request_stop_not_exposed_by_slots"}, nil
}

func requirePrismEngine(trial *TrialEvidence, caps *EngineCapabilities, unsealedCode, unverifiedCode string) error {
	if err := requireSealedObs(trial, "service_properties", "", "", unsealedCode); err != nil {
		return err
	}
	if caps == nil {
		bc, err := trial.BoundCapabilities()
		if err != nil {
			return err
		}
		caps = &bc
	}
	if !caps.PrismDefinition {
		return NewEvidenceError(unverifiedCode)
	}
	return nil
}

func verifySealedRequest(trial *TrialEvidence, event map[string]any, unsealedCode string) (map[string]any, error) {
	if mf := mapAt(trial.manifest, "files"); mf != nil {
		if ref, err := trial.RequestRef(event); err != nil || mf[strAt(ref, "path")] == nil {
			return nil, firstErr(err, NewEvidenceError(unsealedCode))
		}
	}
	return trial.RequestBody(event)
}

func collectStartAndFinish(events []map[string]any) ([]map[string]any, map[string]map[string]any) {
	var starts []map[string]any
	ends := map[string]map[string]any{}
	for _, e := range events {
		if e["event_type"] == "request_started" {
			starts = append(starts, e)
		} else if e["event_type"] == "request_finished" && strAt(e, "request_id") != "" {
			ends[strAt(e, "request_id")] = mapAt(e, "data")
		}
	}
	return starts, ends
}

func VerifyFixedOutputExecution(trial *TrialEvidence, workload, config, _ map[string]any, events []map[string]any, caps *EngineCapabilities, _ map[string]map[string]any) error {
	strict := FixedOutputEnabled(workload)
	starts, ends := collectStartAndFinish(events)
	hasFormal, probeID, probeCount := false, map[bool]string{}, map[bool]int{}
	for _, ev := range starts {
		hasFormal = hasFormal || ev["phase"] == "formal"
		if ev["phase"] == "probe" {
			s := mapAt(mapAt(ev, "data"), "body")["stream"] == true
			probeID[s], probeCount[s] = strAt(ev, "request_id"), probeCount[s]+1
		}
		if !strict {
			if body, err := trial.RequestBody(ev); err != nil || body["ignore_eos"] == true {
				return firstErr(err, NewEvidenceError("strict_output_request_without_frozen_mode"))
			}
		} else if body, err := verifySealedRequest(trial, ev, "strict_output_request_unsealed"); err != nil || body["ignore_eos"] != true {
			return firstErr(err, NewEvidenceError("strict_output_request_differs_from_frozen_protocol"))
		}
	}
	if !strict || !hasFormal {
		return nil
	}
	if err := requirePrismEngine(trial, caps, "strict_output_engine_evidence_unsealed", "strict_output_engine_unverified"); err != nil || (probeCount[false]+probeCount[true]) == 0 {
		return err
	}
	target, _ := asInt64(workload["output_budget_tokens"])
	for _, stage := range []string{"ordinary", "stream"} {
		s := stage == "stream"
		if eff, err := readSealedObs(trial, "effective_parameters", stage, "strict_output_probe_evidence_missing"); err != nil || probeCount[s] != 1 || eff == nil {
			return firstErr(err, NewEvidenceError("strict_output_probe_evidence_missing"))
		} else if _, err := VerifyFixedOutputProbe(eff, ends[probeID[s]], target); err != nil {
			return NewEvidenceError("strict_output_probe_evidence_invalid")
		}
	}
	return nil
}

func VerifyCacheExecution(trial *TrialEvidence, workload, config, _ map[string]any, events []map[string]any, caps *EngineCapabilities, _ map[string]map[string]any) error {
	if _, ok := workload["cache_protocol"]; !ok {
		return nil
	}
	if err := ValidateCacheInputs(workload, config); err != nil {
		return err
	}
	starts, ends := collectStartAndFinish(events)
	if len(starts) == 0 {
		return nil
	}
	if err := requirePrismEngine(trial, caps, "cache_protocol_engine_unsealed", "cache_protocol_engine_unverified"); err != nil {
		return err
	}
	hasProbes, probeCount := starts[0]["phase"] == "probe", 0
	if hasProbes {
		probeCount = 2
		if mapAt(mapAt(starts[0], "data"), "body")["stream"] != false {
			return NewEvidenceError("cache_protocol_initial_probe_missing")
		}
		if len(starts) > 1 && ends[strAt(starts[0], "request_id")]["execution_state"] != "completed" {
			return NewEvidenceError("cache_protocol_initial_probe_not_completed")
		}
	}
	warmupCount, _ := asInt64(mapAt(config, "execution")["warmup_count"])
	for idx, ev := range starts {
		ord := idx + 1
		expPhase := map[bool]string{true: "probe", false: map[bool]string{true: "warmup", false: "formal"}[ord <= probeCount+int(warmupCount)]}[ord <= probeCount]
		if ev["phase"] != expPhase || mapAt(mapAt(ev, "data"), "body")["stream"] != !(hasProbes && ord == 1) {
			return NewEvidenceError("cache_protocol_request_sequence_mismatch")
		}
		if expPhase != "formal" && ord < len(starts) && ends[strAt(ev, "request_id")]["execution_state"] != "completed" {
			return NewEvidenceError("cache_protocol_continued_after_unsuccessful_request")
		}
		if body, err := verifySealedRequest(trial, ev, "cache_protocol_request_unsealed"); err != nil {
			return err
		} else if body["cache_prompt"] != CacheRequestValue(config, strAt(ev, "phase"), ord) {
			return NewEvidenceError("cache_protocol_request_policy_mismatch")
		} else if reuse, ok := asInt64(body["n_cache_reuse"]); !ok || reuse != 0 {
			return NewEvidenceError("cache_protocol_request_differs_from_plan")
		}
	}
	return nil
}

// --- Observation Evidence, Native & Lab Verification ---

func observationEvidence(trial *TrialEvidence, config map[string]any) (map[string]any, error) {
	val, err := trial.Observation("engine_capabilities", "", "")
	if IsEvidenceCode(err, "original_evidence_unsealed") || (err == nil && val == nil && trial.manifest["engine_observation"] != nil) {
		return nil, NewEvidenceError("engine_observation_manifest_mismatch")
	}
	if err != nil || val == nil {
		return nil, err
	}
	isLocal := val["definition"] == LocalObservationDefinition
	nc, eps := mapAt(val, "native_cancel"), mapAt(val, "endpoints")
	mode, engName, family, scope := strAt(val, "mode"), strAt(val, "engine"), strAt(val, "family"), strAt(val, "request_id_scope")
	if !hasExactKeys(val, map[bool][]string{false: obsBaseKeys, true: obsLocalKeys}[isLocal]) || val["generation"] != "/v1/chat/completions" ||
		(scope != "engine" && scope != "client_only") || !isLabel(val["process_evidence"]) || len(nc) != 2 || nc["value"] != nil || !isLabel(nc["missing_reason"]) || eps == nil ||
		(isLocal && (mode != "native" || engName != LocalAdapter || !isEvidenceLocalFamily(family))) ||
		(!isLocal && ((mode != "lab" && mode != "native") || (engName != "kvmem" && engName != "ninfer") || !hasExactKeys(eps, labEndpoints))) {
		return nil, NewEvidenceError("engine_observation_invalid")
	}
	eng := mapAt(config, "engine")
	if engName != strAt(eng, "adapter") || (IsLocalConfig(config) && (!isLocal || family != strAt(eng, "family"))) {
		return nil, NewEvidenceError("engine_observation_binding_mismatch")
	}
	if err := requireSealedObs(trial, "engine_capabilities", "", "", "engine_observation_manifest_mismatch"); err != nil || (trial.manifest != nil && !ValuesEqual(trial.manifest["engine_observation"], val)) {
		return nil, firstErr(err, NewEvidenceError("engine_observation_manifest_mismatch"))
	}
	if mode == "native" && scope != "client_only" {
		return nil, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
	}
	if mode == "native" && eng["observation_mode"] == "lab_required" {
		return nil, NewEvidenceError("required_lab_observation_missing")
	}
	for k, raw := range eps {
		ep, ok := asMap(raw)
		if (isLocal && !isAllowedLocalEndpoint(family, k)) || !ok || (ep["available"] != nil && ep["available"] != true) || (ep["status_code"] != nil && !isNonNeg(ep["status_code"])) {
			return nil, NewEvidenceError("engine_observation_invalid")
		}
		if ep["available"] == true {
			if sc, scOk := asInt64(ep["status_code"]); !scOk || sc != 200 || ep["missing_reason"] != nil || ep["body"] == nil {
				return nil, NewEvidenceError("native_endpoint_evidence_invalid")
			}
		} else if !isLabel(ep["missing_reason"]) {
			return nil, NewEvidenceError("native_missing_reason_required")
		}
	}
	return val, nil
}

func isAllowedLocalEndpoint(family, ep string) bool {
	if slices.Contains(localEndpoints, ep) {
		return true
	}
	if proto, ok := engine.ProtocolOf(family); ok {
		for _, declared := range []string{
			proto.VersionPath, proto.Health.Path, proto.Health.StatusEndpoint,
			proto.Queue.PrometheusPath, proto.Queue.StatusFallback,
		} {
			if declared != "" && declared == ep {
				return true
			}
		}
	}
	return false
}

func verifyNative(trial *TrialEvidence, config map[string]any, events []map[string]any) error {
	completed, clientIDs, seenIDs := map[string]map[string]any{}, map[string]string{}, map[string]string{}
	for _, ev := range events {
		reqID, data := strAt(ev, "request_id"), mapAt(ev, "data")
		switch ev["event_type"] {
		case "request_started":
			if _, err := verifySealedRequest(trial, ev, "native_request_unsealed"); err != nil {
				return err
			}
		case "native_wire":
			if cid := strAt(data, "client_request_id"); seenIDs[cid] != "" && seenIDs[cid] != reqID {
				return NewEvidenceError("native_client_id_reused")
			} else {
				seenIDs[cid], clientIDs[reqID] = reqID, cid
			}
		case "request_finished":
			if data["execution_state"] == "completed" {
				completed[reqID] = ev
			}
		case "idle_observed", "lab_wire":
			return NewEvidenceError("native_evidence_cannot_prove_engine_drain")
		}
	}
	keys, err := trial.observationKeys("native_clean_receipt", "client_complete")
	if err != nil {
		return err
	}
	seenReceipts := map[string]string{}
	for _, k := range keys {
		ev := completed[k]
		if ev == nil {
			return NewEvidenceError("native_clean_receipt_inventory_mismatch")
		}
		if err := requireSealedObs(trial, "native_clean_receipt", "client_complete", k, "native_clean_receipt_unsealed"); err != nil {
			return err
		}
		r, err := trial.Observation("native_clean_receipt", "client_complete", k)
		if err != nil {
			return err
		}
		cid := strOrDefault(clientIDs[k], strAt(r, "client_request_id"))
		if !hasExactKeys(r, receiptKeys) || !isHex(r["dirty_token"], 32) || !isHex(cid, 32) || r["run_id"] != ev["run_id"] ||
			r["request_id"] != k || r["client_request_id"] != cid || r["completion_scope"] != "client_http" ||
			r["basis"] != "validated_http_response_and_closed_context" || r["missing_reason"] != "native_lifecycle_unavailable" {
			return NewEvidenceError("native_clean_receipt_binding_mismatch")
		}
		if seenReceipts[cid] != "" && seenReceipts[cid] != k {
			return NewEvidenceError("native_client_id_reused")
		}
		seenReceipts[cid] = k
	}
	if !IsLocalConfig(config) && len(keys) != len(completed) {
		return NewEvidenceError("native_clean_receipt_missing")
	}
	return nil
}

func VerifyLab(trial *TrialEvidence, config, _ map[string]any, events []map[string]any, projection bool) (bool, map[string]any, error) {
	obs, err := observationEvidence(trial, config)
	if err != nil {
		return false, nil, err
	}
	hasType := func(t string) bool {
		return slices.ContainsFunc(events, func(e map[string]any) bool { return e["event_type"] == t })
	}
	if IsLocalConfig(config) {
		switch {
		case obs == nil && hasType("request_started"):
			return false, nil, NewEvidenceError("local_engine_observation_missing")
		case obs == nil:
			return false, nil, nil
		case projection:
			return false, nil, NewEvidenceError("local_engine_projection_not_supported")
		}
		if err := verifyNative(trial, config, events); err != nil {
			return false, nil, err
		}
		_, err = VerifyLocalQueueEvents(trial, config, events)
		return false, obs, err
	}
	eng := mapAt(config, "engine")
	adapter := strAt(eng, "adapter")
	if adapter != "kvmem" && adapter != "ninfer" {
		if slices.ContainsFunc(events, func(e map[string]any) bool {
			return e["event_type"] == "lab_wire" || e["event_type"] == "lab_usage" || mapAt(e, "data")["lab_snapshot"] != nil
		}) {
			return false, nil, NewEvidenceError("lab_evidence_requires_lab_engine")
		}
		return false, obs, nil
	}
	if obs["mode"] == "native" {
		if projection {
			if hasType("idle_observed") {
				return false, nil, NewEvidenceError("native_evidence_cannot_prove_engine_drain")
			}
			return false, obs, nil
		}
		return false, obs, verifyNative(trial, config, events)
	}
	verified, err := verifyLabMeasured(trial, config, eng, adapter, events, projection)
	return verified, obs, err
}

func verifyLabMeasured(trial *TrialEvidence, config, eng map[string]any, adapter string, events []map[string]any, projection bool) (bool, error) {
	props, err := trial.Observation("service_properties", "", "")
	if err != nil || props == nil {
		if err == nil && slices.ContainsFunc(events, func(e map[string]any) bool { return e["event_type"] == "request_started" }) {
			return false, NewEvidenceError("lab_identity_evidence_missing")
		}
		return false, err
	}
	modelCfg, inst := mapAt(config, "model"), strAt(props, "server_instance_id")
	tracker, tErr := NewLabObservationTracker(inst)
	if validateLabIdentityMap(props, adapter) != nil || tErr != nil {
		return false, NewEvidenceError("lab_protocol_evidence_invalid")
	}
	if props["build_id"] != eng["release"] || props["template_sha256"] != modelCfg["template_sha256"] ||
		!ValuesEqual(props["model"], map[string]any{"kind": modelCfg["kind"], "sha256": modelCfg["sha256"], "bytes": modelCfg["bytes"]}) {
		return false, NewEvidenceError("lab_identity_evidence_mismatch")
	}
	labIDs, released, seenIDs := map[string]string{}, map[string]bool{}, map[string]bool{}
	var startIDs []string
	var planFinished, successful bool
	for _, ev := range events {
		reqID, data := strAt(ev, "request_id"), mapAt(ev, "data")
		switch ev["event_type"] {
		case "request_started":
			body, err := verifySealedRequest(trial, ev, "lab_request_unsealed")
			if err != nil {
				return false, err
			}
			rid := strAt(body, "lab_request_id")
			if seenIDs[rid] || body["lab_server_instance_id"] != inst {
				return false, NewEvidenceError("lab_request_binding_mismatch")
			}
			seenIDs[rid], labIDs[reqID], startIDs = true, rid, append(startIDs, reqID)
		case "idle_observed":
			snap := mapAt(data, "lab_snapshot")
			if snap == nil {
				return false, NewEvidenceError("lab_idle_snapshot_missing")
			}
			if tracker.AcceptLifecycle(mapAt(snap, "lifecycle")) != nil {
				return false, NewEvidenceError("lab_protocol_evidence_invalid")
			}
			if snap["request"] != nil {
				reqSnap := mapAt(snap, "request")
				if tracker.AcceptRequest(reqSnap) != nil {
					return false, NewEvidenceError("lab_protocol_evidence_invalid")
				}
				if labIDs[reqID] == "" || reqSnap["request_id"] != labIDs[reqID] {
					return false, NewEvidenceError("lab_release_binding_mismatch")
				}
				released[reqID] = released[reqID] || data["state"] == "idle"
			}
		case "run_stopped":
			planFinished = planFinished || data["reason"] == "plan_finished"
			successful = successful || data["reason"] == "plan_finished" || data["reason"] == "check_only_no_formal_cases"
		}
	}
	if planFinished && slices.ContainsFunc(startIDs, func(id string) bool { return !released[id] }) {
		return false, NewEvidenceError("lab_finished_without_release_evidence")
	}
	if !projection {
		sel, e1 := trial.Input("selection")
		runDoc, e2 := trial.Input("run")
		if err := firstErr(e1, e2); err != nil {
			return false, err
		}
		selected, _ := stringSliceField(sel, "case_ids")
		if _, budgets, err := ReadTokenBudgets(trial, config, selected, strAt(runDoc, "kind")); err != nil || (budgets == nil && successful) {
			return false, firstErr(err, NewEvidenceError("lab_token_budget_evidence_missing"))
		}
	}
	return trial.ObservationSealed("service_properties", "", "")
}
