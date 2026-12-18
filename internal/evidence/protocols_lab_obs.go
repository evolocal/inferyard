package evidence

import (
	"slices"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	// LabProtocolVersion is the frozen lab_observation.v1 wire protocol identifier.
	LabProtocolVersion  = "lab_observation.v1"
	maxLabResponseBytes = 2 * 1024 * 1024
)

var (
	labActivePhases = []string{
		"accepted_waiting", "preparing", "prefilling", "decoding", "output_draining", "releasing",
	}
	labPhaseRank = map[string]int{
		"accepted_waiting": 0, "preparing": 1, "prefilling": 2,
		"decoding": 3, "output_draining": 4, "releasing": 5,
	}
	labRankReleased   = len(labActivePhases)
	labEngines        = map[string]string{"ninfer": "ninfer", "kvmem": "gguf"}
	labCapabilityKeys = []string{"lifecycle", "request_cancel", "request_id", "token_budget", "effective_parameters"}
	labCancelErrors   = []string{"instance_mismatch", "duplicate_request_id", "request_not_found", "request_expired", "request_registry_full"}
	labOutcomes       = []string{"completed", "failed", "cancelled"}
	labUsageCounters  = []string{"prompt_tokens", "completion_tokens", "cached_tokens", "reasoning_tokens"}
)

// LabProtocolError carries a stable machine reason code from lab/wire parsers.
type LabProtocolError struct {
	Reason string
}

func (e *LabProtocolError) Error() string { return e.Reason }

func loadLabStrict(raw []byte, reason string, maxBytes int) (any, error) {
	if len(raw) > maxBytes || !utf8.Valid(raw) {
		return nil, &LabProtocolError{Reason: reason}
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, &LabProtocolError{Reason: reason}
	}
	return val, nil
}

func hasExactKeys(m map[string]any, keys []string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

// ParseLabIdentity parses and validates /lab/v1/identity payload bytes.
func ParseLabIdentity(raw []byte, expectedEngine string) (map[string]any, error) {
	modelKind, validEng := labEngines[expectedEngine]
	if !validEng {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	val, err := loadLabStrict(raw, "lab_invalid_identity", maxLabResponseBytes)
	if err != nil {
		return nil, err
	}
	data, ok := asMap(val)
	if !ok || !hasExactKeys(data, []string{"protocol", "server_instance_id", "engine", "build_id", "model", "template_sha256", "capabilities"}) {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	if data["protocol"] != LabProtocolVersion || data["engine"] != expectedEngine || !isHex(data["server_instance_id"], 32) {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	bid, ok := data["build_id"].(string)
	if !ok || len(bid) < 1 || len(bid) > 128 {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	for i := 0; i < len(bid); i++ {
		if bid[i] < 0x20 || bid[i] > 0x7E {
			return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
		}
	}
	model, ok := asMap(data["model"])
	if !ok || !hasExactKeys(model, []string{"kind", "sha256", "bytes"}) ||
		model["kind"] != modelKind || !isHex(model["sha256"], 64) {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	if _, ok := asPosInt(model["bytes"]); !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	if data["template_sha256"] != nil && !isHex(data["template_sha256"], 64) {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	caps, ok := asMap(data["capabilities"])
	if !ok || !hasExactKeys(caps, labCapabilityKeys) {
		return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
	}
	for _, v := range caps {
		if _, isBool := v.(bool); !isBool {
			return nil, &LabProtocolError{Reason: "lab_invalid_identity"}
		}
	}
	return data, nil
}

func validateLabLifecycleMap(data map[string]any, expectedInstance string) (map[string]any, error) {
	if data == nil || !hasExactKeys(data, []string{"protocol", "server_instance_id", "snapshot_seq", "poisoned", "active_total", "stages", "requests"}) {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	if data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	if _, ok := asPosInt(data["snapshot_seq"]); !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	if _, ok := data["poisoned"].(bool); !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	activeTotal, ok := asNonNegInt(data["active_total"])
	if !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	stages, ok := asMap(data["stages"])
	if !ok || !hasExactKeys(stages, labActivePhases) {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	for _, p := range labActivePhases {
		if _, ok := asNonNegInt(stages[p]); !ok {
			return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
		}
	}
	reqs, ok := asSlice(data["requests"])
	if !ok || len(reqs) > 16 {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	seen := map[string]bool{}
	tally := map[string]int64{}
	for _, raw := range reqs {
		item, ok := asMap(raw)
		if !ok || !hasExactKeys(item, []string{"request_id", "phase", "cancel_requested"}) {
			return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
		}
		rid, _ := item["request_id"].(string)
		ph, _ := item["phase"].(string)
		if !isHex(rid, 32) || seen[rid] || !slices.Contains(labActivePhases, ph) {
			return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
		}
		if _, isBool := item["cancel_requested"].(bool); !isBool {
			return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
		}
		seen[rid] = true
		tally[ph]++
	}
	if activeTotal != int64(len(reqs)) {
		return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
	}
	for _, p := range labActivePhases {
		v, _ := asNonNegInt(stages[p])
		if v != tally[p] {
			return nil, &LabProtocolError{Reason: "lab_invalid_lifecycle"}
		}
	}
	if expectedInstance != "" && data["server_instance_id"] != expectedInstance {
		return nil, &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	return data, nil
}

func validateLabRequestMap(data map[string]any, expectedInstance, expectedRequest string) (map[string]any, error) {
	if data == nil || !hasExactKeys(data, []string{"protocol", "server_instance_id", "snapshot_seq", "request_id", "phase", "cancel_requested", "outcome"}) {
		return nil, &LabProtocolError{Reason: "lab_invalid_request"}
	}
	if data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) || !isHex(data["request_id"], 32) {
		return nil, &LabProtocolError{Reason: "lab_invalid_request"}
	}
	if _, ok := asPosInt(data["snapshot_seq"]); !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_request"}
	}
	if _, ok := data["cancel_requested"].(bool); !ok {
		return nil, &LabProtocolError{Reason: "lab_invalid_request"}
	}
	phase, _ := data["phase"].(string)
	if phase == "released" {
		outcome, _ := data["outcome"].(string)
		if !slices.Contains(labOutcomes, outcome) {
			return nil, &LabProtocolError{Reason: "lab_invalid_request"}
		}
	} else {
		if !slices.Contains(labActivePhases, phase) || data["outcome"] != nil {
			return nil, &LabProtocolError{Reason: "lab_invalid_request"}
		}
	}
	if expectedInstance != "" && data["server_instance_id"] != expectedInstance {
		return nil, &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	if expectedRequest != "" && data["request_id"] != expectedRequest {
		return nil, &LabProtocolError{Reason: "lab_request_mismatch"}
	}
	return data, nil
}

func validateLabCancelMap(data map[string]any, expectedInstance, expectedRequest string) (map[string]any, error) {
	if data == nil {
		return nil, &LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	if hasExactKeys(data, []string{"protocol", "error"}) {
		errCode, _ := data["error"].(string)
		if data["protocol"] != LabProtocolVersion || !slices.Contains(labCancelErrors, errCode) {
			return nil, &LabProtocolError{Reason: "lab_invalid_cancel"}
		}
		return data, nil
	}
	if !hasExactKeys(data, []string{"protocol", "server_instance_id", "request_id", "disposition"}) {
		return nil, &LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	disp, _ := data["disposition"].(string)
	if data["protocol"] != LabProtocolVersion || !isHex(data["server_instance_id"], 32) || !isHex(data["request_id"], 32) ||
		(disp != "accepted" && disp != "already_released") {
		return nil, &LabProtocolError{Reason: "lab_invalid_cancel"}
	}
	if expectedInstance != "" && data["server_instance_id"] != expectedInstance {
		return nil, &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	if expectedRequest != "" && data["request_id"] != expectedRequest {
		return nil, &LabProtocolError{Reason: "lab_request_mismatch"}
	}
	return data, nil
}

func isLabIdleMap(snapshot map[string]any) bool {
	data, err := validateLabLifecycleMap(snapshot, "")
	if err != nil {
		return false
	}
	at, _ := asNonNegInt(data["active_total"])
	return at == 0 && data["poisoned"] == false
}

// LabObservationTracker enforces non-regressing lifecycle and request sequence numbers.
type LabObservationTracker struct {
	instanceID string
	hasLife    bool
	lifeSeq    int64
	lifeData   map[string]any
	requests   map[string]struct {
		seq  int64
		data map[string]any
	}
	states map[string]struct {
		rank   int
		cancel bool
	}
}

// NewLabObservationTracker creates a monotonic tracker for server_instance_id.
func NewLabObservationTracker(instanceID string) (*LabObservationTracker, error) {
	if !isHex(instanceID, 32) {
		return nil, &LabProtocolError{Reason: "lab_instance_mismatch"}
	}
	return &LabObservationTracker{
		instanceID: instanceID,
		requests:   map[string]struct{ seq int64; data map[string]any }{},
		states:     map[string]struct{ rank int; cancel bool }{},
	}, nil
}

func (t *LabObservationTracker) AcceptLifecycle(snapshot map[string]any) error {
	data, err := validateLabLifecycleMap(snapshot, t.instanceID)
	if err != nil {
		return err
	}
	seq, _ := asPosInt(data["snapshot_seq"])
	updated := true
	if t.hasLife {
		if seq < t.lifeSeq || (seq == t.lifeSeq && !ValuesEqual(data, t.lifeData)) {
			return &LabProtocolError{Reason: "lab_observation_regressed"}
		}
		updated = seq != t.lifeSeq
	}
	reqs, _ := asSlice(data["requests"])
	for _, raw := range reqs {
		item, _ := asMap(raw)
		rid, _ := item["request_id"].(string)
		ph, _ := item["phase"].(string)
		cancel, _ := item["cancel_requested"].(bool)
		if err := t.advance(rid, labPhaseRank[ph], cancel); err != nil {
			return err
		}
	}
	if updated {
		t.hasLife, t.lifeSeq, t.lifeData = true, seq, deepCopyMap(data)
	}
	return nil
}

func (t *LabObservationTracker) AcceptRequest(snapshot map[string]any) error {
	data, err := validateLabRequestMap(snapshot, t.instanceID, "")
	if err != nil {
		return err
	}
	rid, _ := data["request_id"].(string)
	seq, _ := asPosInt(data["snapshot_seq"])
	updated := true
	if prev, ok := t.requests[rid]; ok {
		if seq < prev.seq || (seq == prev.seq && !ValuesEqual(data, prev.data)) {
			return &LabProtocolError{Reason: "lab_observation_regressed"}
		}
		updated = seq != prev.seq
	}
	ph, _ := data["phase"].(string)
	rank := labRankReleased
	if ph != "released" {
		rank = labPhaseRank[ph]
	}
	cancel, _ := data["cancel_requested"].(bool)
	if err := t.advance(rid, rank, cancel); err != nil {
		return err
	}
	if updated {
		t.requests[rid] = struct{ seq int64; data map[string]any }{seq: seq, data: deepCopyMap(data)}
	}
	return nil
}

func (t *LabObservationTracker) advance(reqID string, rank int, cancel bool) error {
	prev, ok := t.states[reqID]
	if !ok {
		t.states[reqID] = struct{ rank int; cancel bool }{rank: rank, cancel: cancel}
		return nil
	}
	if rank < prev.rank || (prev.cancel && !cancel) {
		return &LabProtocolError{Reason: "lab_observation_regressed"}
	}
	t.states[reqID] = struct{ rank int; cancel bool }{rank: rank, cancel: cancel}
	return nil
}
