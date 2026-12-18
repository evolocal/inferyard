package evidence

import (
	"slices"

	"inferyard/internal/contracts/canonicaljson"
)

// ObservationStages defines the closed set of valid observation kinds and stages for layout 2.
var ObservationStages = map[string][]string{
	"parent":               {"prepare"},
	"service_binding":      {"prepare"},
	"service_reuse":        {"prepare"},
	"safety_policy":        {"prepare"},
	"token_budgets":        {"prepare"},
	"input_target_check":   {"prepare"},
	"collector":            {"prepare"},
	"observer":             {"prepare"},
	"boundary_observer":    {"prepare"},
	"environment":          {"start", "end"},
	"service_properties":   {"pre_idle", "post_idle"},
	"engine_capabilities":  {"pre_idle"},
	"startup_parameters":   {"pre_idle"},
	"recovery":             {"post_idle"},
	"effective_parameters": {"ordinary", "stream"},
	"identity":             {"post_probe", "finalizing"},
	"native_clean_receipt": {"client_complete"},
	"safety_check":            {"finalizing"},
	"execution_budget":        {"finalizing"},
	"block_intervals_summary": {"finalizing"},
}

// MultiStageObservations lists observation kinds whose slots are distinguished by stage.
var MultiStageObservations = map[string]bool{
	"environment":          true,
	"effective_parameters": true,
}

// ObservationEntry represents one validated observation record from layout 1 or layout 2.
type ObservationEntry struct {
	Seq           int64
	Kind          string
	Stage         string
	Key           string
	ClockID       string
	MonotonicNS   int64
	UTC           string
	Payload       map[string]any
	PayloadSHA256 string
	Raw           map[string]any
}

// ValidateObservationQuery validates (kind, stage, key) query parameters against ObservationStages.
// Empty stage means wildcard; empty key means null.
func ValidateObservationQuery(kind, stage, key string) error {
	stages, ok := ObservationStages[kind]
	if !ok {
		return NewEvidenceError("invalid_observation_query")
	}
	if stage != "" && !slices.Contains(stages, stage) {
		return NewEvidenceError("invalid_observation_query")
	}
	if kind == "native_clean_receipt" {
		if key == "" {
			return NewEvidenceError("invalid_observation_query")
		}
	} else if key != "" {
		return NewEvidenceError("invalid_observation_query")
	}
	return nil
}

var observationRecordKeys = map[string]bool{
	"schema_version": true, "evidence_layout_version": true, "run_id": true,
	"trial_id": true, "seq": true, "kind": true, "stage": true, "key": true,
	"clock_id": true, "monotonic_ns": true, "utc": true,
	"payload": true, "payload_sha256": true,
}

func validateObservationRecord(row map[string]any, full bool) (ObservationEntry, error) {
	return validateObservationRecordWithTrustedIDs(row, full, false)
}

func validateObservationRecordWithTrustedIDs(row map[string]any, full, trustedIDs bool) (ObservationEntry, error) {
	if row == nil || len(row) != len(observationRecordKeys) {
		return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
	}
	for k := range row {
		if !observationRecordKeys[k] {
			return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
		}
	}
	sv, svOk := asInt64(row["schema_version"])
	lv, lvOk := asInt64(row["evidence_layout_version"])
	seq, seqOk := asPosInt(row["seq"])
	mono, monoOk := asNonNegInt(row["monotonic_ns"])
	kind, kindOk := row["kind"].(string)
	stage, stageOk := row["stage"].(string)
	clockID, clockOk := row["clock_id"].(string)
	utc, utcOk := row["utc"].(string)
	payload, payOk := asMap(row["payload"])
	payHash, hashOk := row["payload_sha256"].(string)
	stages, validKind := ObservationStages[kind]
	idsOK := trustedIDs || (isIdentifier(row["run_id"]) && isIdentifier(row["trial_id"]) && isIdentifier(clockID))
	if !svOk || sv != SchemaVersion || !lvOk || lv != LayoutVersionV2 || !idsOK ||
		!seqOk || !kindOk || !validKind || !stageOk || !slices.Contains(stages, stage) ||
		!clockOk || !monoOk || !utcOk || utc == "" ||
		!payOk || !hashOk || !isHex(payHash, 64) {
		return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
	}
	var keyStr string
	if kind == "native_clean_receipt" {
		ks, ok := row["key"].(string)
		if !ok || !isIdentifier(ks) {
			return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
		}
		keyStr = ks
	} else if row["key"] != nil {
		return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
	}
	if full {
		gotDigest, err := canonicaljson.Digest(payload, true)
		if err != nil || gotDigest != payHash {
			return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
		}
		if kind == "native_clean_receipt" {
			if payload["request_id"] != keyStr || payload["run_id"] != row["run_id"] {
				return ObservationEntry{}, NewEvidenceError("invalid_observation_record")
			}
		} else if kind == "block_intervals_summary" {
			if err := validateBlockIntervalsSummaryPayload(payload); err != nil {
				return ObservationEntry{}, err
			}
		}
	}
	return ObservationEntry{
		Seq: seq, Kind: kind, Stage: stage, Key: keyStr,
		ClockID: clockID, MonotonicNS: mono, UTC: utc,
		Payload: payload, PayloadSHA256: payHash, Raw: row,
	}, nil
}

// Observations manages single-pass validation and slot indexing over layout-2 observations.jsonl.
type Observations struct {
	evidence *TrialEvidence
	scanned  bool
	records  []ObservationEntry
	index    map[[2]string]map[string]ObservationEntry
	tails    []string
}

func newObservations(ev *TrialEvidence) *Observations {
	return &Observations{
		evidence: ev,
		index:    map[[2]string]map[string]ObservationEntry{},
	}
}

// Scan reads and verifies observations.jsonl once, enforcing monotonic seq and slot uniqueness.
func (o *Observations) Scan() error {
	if o.scanned {
		return nil
	}
	if o.evidence.manifest == nil {
		exists, err := o.evidence.Exists("observations.jsonl")
		if err != nil {
			return err
		}
		if !exists {
			o.scanned = true
			o.records = []ObservationEntry{}
			return nil
		}
	}
	rows, tails, err := o.evidence.CheckedJSONL("observations.jsonl")
	if err != nil {
		return err
	}
	o.tails = tails
	o.evidence.containerTails["observations.jsonl"] = append([]string(nil), tails...)
	type slotKey struct{ kind, stage, key string }
	slots := map[slotKey]bool{}
	records := make([]ObservationEntry, 0, len(rows))
	for idx, row := range rows {
		expectedSeq := int64(idx + 1)
		entry, err := validateObservationRecord(row, !o.evidence.projection)
		if err != nil {
			return err
		}
		if err := o.evidence.checkIdentity(row); err != nil {
			return err
		}
		if entry.Seq != expectedSeq {
			return NewEvidenceError("observation_sequence_mismatch")
		}
		if entry.Kind == "service_properties" {
			cfg, err := o.evidence.Config()
			if err != nil {
				return err
			}
			eng, _ := asMap(cfg["engine"])
			adapter, _ := eng["adapter"].(string)
			wantStage := "post_idle"
			if ObservesBeforeIdle(adapter) {
				wantStage = "pre_idle"
			}
			if entry.Stage != wantStage {
				return NewEvidenceError("service_properties_stage_mismatch")
			}
		}
		slotStage := ""
		if MultiStageObservations[entry.Kind] {
			slotStage = entry.Stage
		}
		slot := slotKey{kind: entry.Kind, stage: slotStage, key: entry.Key}
		if slots[slot] {
			return NewEvidenceError("duplicate_observation_slot")
		}
		slots[slot] = true
		records = append(records, entry)
		idxKey := [2]string{entry.Kind, entry.Key}
		if o.index[idxKey] == nil {
			o.index[idxKey] = map[string]ObservationEntry{}
		}
		o.index[idxKey][entry.Stage] = entry
	}
	if err := o.evidence.checkSealed("observations.jsonl"); err != nil {
		return err
	}
	o.records = records
	o.scanned = true
	return nil
}

// Get retrieves one observation record by (kind, stage, key). Returns (nil, nil) if absent.
func (o *Observations) Get(kind, stage, key string) (*ObservationEntry, error) {
	if err := ValidateObservationQuery(kind, stage, key); err != nil {
		return nil, err
	}
	if err := o.Scan(); err != nil {
		return nil, err
	}
	group := o.index[[2]string{kind, key}]
	var matches []ObservationEntry
	if stage == "" {
		for _, rec := range group {
			matches = append(matches, rec)
		}
	} else if rec, ok := group[stage]; ok {
		matches = append(matches, rec)
	}
	if len(matches) > 1 {
		return nil, NewEvidenceError("ambiguous_observation_query")
	}
	if len(matches) == 0 {
		return nil, nil
	}
	rec := matches[0]
	if o.evidence.projection {
		if _, err := validateObservationRecord(rec.Raw, true); err != nil {
			return nil, err
		}
	}
	return &rec, nil
}

// Records returns all scanned observation entries in sequence order.
func (o *Observations) Records() ([]ObservationEntry, error) {
	if err := o.Scan(); err != nil {
		return nil, err
	}
	return append([]ObservationEntry(nil), o.records...), nil
}
