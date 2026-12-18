package evidence

import (
	"slices"

	"inferyard/internal/contracts/canonicaljson"
)

// AppendObservation appends an observation record to observations.jsonl.
// For single-stage kinds, stage is inferred automatically; for multi-stage kinds, callers
// may pass a wrapper map {"stage": ..., "key": ..., "payload": {...}} or call Observe.
func (j *TrialJournal) AppendObservation(kind string, payload map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()

	stage, key, inner, err := j.resolveObservationArgsLocked(kind, payload)
	if err != nil {
		return err
	}
	return j.observeLocked(kind, stage, key, inner)
}

// Observe appends an observation record with explicit stage and optional key to observations.jsonl.
func (j *TrialJournal) Observe(kind, stage, key string, payload map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.observeLocked(kind, stage, key, payload)
}

// HasObservation reports whether an observation slot matching (kind, stage, key) has been written.
func (j *TrialJournal) HasObservation(kind, stage, key string) (bool, error) {
	if err := ValidateObservationQuery(kind, stage, key); err != nil {
		return false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if stage == "" && MultiStageObservations[kind] {
		for saved := range j.obsSlots {
			if saved.kind == kind && saved.key == key {
				return true, nil
			}
		}
		return false, nil
	}
	slotStage := ""
	if MultiStageObservations[kind] {
		slotStage = stage
	}
	savedStage, ok := j.obsSlots[observationSlot{kind: kind, stage: slotStage, key: key}]
	return ok && (stage == "" || savedStage == stage), nil
}

// PrepareRequest appends one prepared request snapshot to request-bodies.jsonl and fsyncs immediately.
func (j *TrialJournal) PrepareRequest(record map[string]any) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	if record == nil {
		return NewEvidenceError("invalid_prepared_request")
	}
	reqID, _ := record["request_id"].(string)
	phase, _ := record["phase"].(string)
	body, bodyOk := asMap(record["body"])
	if !bodyOk {
		return NewEvidenceError("invalid_prepared_request")
	}
	var ordinal int64
	if rawOrd, exists := record["ordinal"]; exists && rawOrd != nil {
		ord, ok := asPosInt(rawOrd)
		if !ok {
			return NewEvidenceError("invalid_prepared_request")
		}
		ordinal = ord
	} else {
		ordinal = j.preparedOrdinal + 1
	}
	if rid, exists := record["run_id"]; exists && rid != nil && rid != j.runID {
		return NewEvidenceError("invalid_prepared_request")
	}
	if tid, exists := record["trial_id"]; exists && tid != nil && tid != j.trialID {
		return NewEvidenceError("invalid_prepared_request")
	}

	cleanedBody := cleanMap(j.redactor, body)
	bodySHA, err := canonicaljson.Digest(cleanedBody, true)
	if err != nil {
		return NewEvidenceError("invalid_prepared_request")
	}
	row := map[string]any{
		"schema_version":          SchemaVersion,
		"evidence_layout_version": LayoutVersionV2,
		"run_id":                  j.runID,
		"trial_id":                j.trialID,
		"request_id":              reqID,
		"phase":                   phase,
		"ordinal":                 ordinal,
		"body":                    cleanedBody,
		"body_sha256":             bodySHA,
	}
	if _, err := validatePreparedRequestRecord(row); err != nil {
		return err
	}
	if _, dup := j.preparedRequests[reqID]; dup || ordinal <= j.preparedOrdinal {
		return NewEvidenceError("duplicate_or_misordered_prepared_request")
	}
	msgDigest, err := canonicaljson.Digest(cleanedBody["messages"], true)
	if err != nil {
		return NewEvidenceError("invalid_prepared_request")
	}
	raw, err := canonicaljson.MarshalCompact(row)
	if err != nil {
		return NewEvidenceError("invalid_prepared_request")
	}
	if err := j.appendEncodedLocked("request-bodies.jsonl", raw, true); err != nil {
		return err
	}
	j.preparedRequests[reqID] = preparedRequestState{
		phase: phase, ordinal: ordinal, messagesSHA256: msgDigest,
	}
	j.preparedOrdinal = ordinal
	return nil
}

// AppendEvent validates and appends an event to events.jsonl, immediately fsyncing on
// request_started, request_finished, score, and run_stopped, and emits trial_event.
func (j *TrialJournal) AppendEvent(event map[string]any) error {
	j.mu.Lock()
	if err := j.ensureWritableLocked(); err != nil {
		j.mu.Unlock()
		return err
	}
	if event == nil {
		j.mu.Unlock()
		return NewEvidenceError("invalid_event")
	}
	evType, _ := event["event_type"].(string)
	phase, _ := event["phase"].(string)
	reqID := event["request_id"]
	data, dataOk := asMap(event["data"])
	if !dataOk {
		j.mu.Unlock()
		return NewEvidenceError("invalid_event")
	}
	if evType == "request_started" {
		reqStr, _ := reqID.(string)
		body, _ := asMap(data["body"])
		if err := j.checkPreparedStartLocked(phase, reqStr, body); err != nil {
			j.mu.Unlock()
			return err
		}
	}
	seq := j.eventSeq + 1
	if rawSeq, exists := event["seq"]; exists && rawSeq != nil {
		gotSeq, ok := asPosInt(rawSeq)
		if !ok || gotSeq != seq {
			j.mu.Unlock()
			return NewEvidenceError("invalid_event_sequence")
		}
	}
	var mono int64
	if rawMono, exists := event["monotonic_ns"]; exists && rawMono != nil {
		gotMono, ok := asNonNegInt(rawMono)
		if !ok {
			j.mu.Unlock()
			return NewEvidenceError("invalid_event")
		}
		mono = gotMono
	} else {
		mono = j.monotonicNSLocked()
	}
	utcStr, _ := event["utc"].(string)
	if utcStr == "" {
		utcStr = formatUTC(j.nowFn())
	}
	evData := data
	liveActive := j.liveEvents.Active()
	if liveActive {
		evData = deepCopyMap(data)
	}
	row := map[string]any{
		"schema_version": SchemaVersion, "run_id": j.runID,
		"experiment_id": j.experimentID, "trial_id": j.trialID,
		"seq": seq, "phase": phase, "request_id": reqID,
		"monotonic_ns": mono, "clock_id": j.clockID,
		"utc": utcStr, "event_type": evType, "data": evData,
	}
	for _, key := range []string{"run_id", "experiment_id", "trial_id", "clock_id"} {
		if v, exists := event[key]; exists && v != nil && v != row[key] {
			j.mu.Unlock()
			return NewEvidenceError("event_trial_identity_mismatch")
		}
	}
	if sv, exists := event["schema_version"]; exists && sv != nil {
		if got, ok := asInt64(sv); !ok || got != SchemaVersion {
			j.mu.Unlock()
			return NewEvidenceError("invalid_event")
		}
	}
	cleaned := cleanMap(j.redactor, row)
	if err := validateEventDocumentWithTrustedIDs(cleaned, j.idsTrusted); err != nil {
		j.mu.Unlock()
		return err
	}
	raw, err := canonicaljson.MarshalCompact(cleaned)
	if err != nil {
		j.mu.Unlock()
		return NewEvidenceError("invalid_event")
	}
	if err := j.appendEncodedLocked("events.jsonl", raw, immediateSyncEvents[evType]); err != nil {
		j.mu.Unlock()
		return err
	}
	j.eventSeq = seq
	runID := j.runID
	live := j.liveEvents
	j.mu.Unlock()

	if liveActive {
		live.emitPrebuilt("trial_event", map[string]any{
			"kind":   "trial_event",
			"run_id": runID,
			"row":    cleaned,
		})
	}
	return nil
}

// AppendMemory appends a resource/memory/sensor sample to memory.jsonl and emits memory_sample.
func (j *TrialJournal) AppendMemory(sample map[string]any) error {
	j.mu.Lock()
	if err := j.ensureWritableLocked(); err != nil {
		j.mu.Unlock()
		return err
	}
	if sample == nil {
		j.mu.Unlock()
		return NewEvidenceError("invalid_sample")
	}
	seq := j.memorySeq + 1
	liveActive := j.liveEvents.Active()
	var row map[string]any
	if liveActive {
		row = deepCopyMap(sample)
	} else {
		row = make(map[string]any, len(sample)+7)
		for k, v := range sample {
			row[k] = v
		}
	}
	row["schema_version"] = SchemaVersion
	row["run_id"] = j.runID
	row["experiment_id"] = j.experimentID
	row["trial_id"] = j.trialID
	row["seq"] = seq
	row["clock_id"] = j.clockID
	row["utc"] = formatUTC(j.nowFn())

	cleaned := cleanMap(j.redactor, row)
	if err := validateMemorySampleWithTrustedIDs(cleaned, j.idsTrusted); err != nil {
		j.mu.Unlock()
		return err
	}
	raw, err := canonicaljson.MarshalCompact(cleaned)
	if err != nil {
		j.mu.Unlock()
		return NewEvidenceError("invalid_sample")
	}
	if err := j.appendEncodedLocked("memory.jsonl", raw, false); err != nil {
		j.mu.Unlock()
		return err
	}
	j.memorySeq = seq
	runID := j.runID
	live := j.liveEvents
	j.mu.Unlock()

	if liveActive {
		live.emitPrebuilt("memory_sample", map[string]any{
			"kind":   "memory_sample",
			"run_id": runID,
			"row":    cleaned,
		})
	}
	return nil
}

func (j *TrialJournal) resolveObservationArgsLocked(
	kind string, payload map[string]any,
) (string, string, map[string]any, error) {
	stages, valid := ObservationStages[kind]
	if !valid || payload == nil {
		return "", "", nil, NewEvidenceError("invalid_observation_record")
	}
	if stageStr, hasStage := payload["stage"].(string); hasStage {
		if inner, hasInner := asMap(payload["payload"]); hasInner {
			wrapperOnly := true
			for k := range payload {
				if k != "stage" && k != "key" && k != "payload" {
					wrapperOnly = false
					break
				}
			}
			if wrapperOnly {
				keyStr, _ := payload["key"].(string)
				return stageStr, keyStr, inner, nil
			}
		}
	}
	if kind == "service_properties" {
		if ObservesBeforeIdle(j.adapter) {
			return "pre_idle", "", payload, nil
		}
		return "post_idle", "", payload, nil
	}
	if kind == "native_clean_receipt" {
		keyStr, _ := payload["request_id"].(string)
		return "client_complete", keyStr, payload, nil
	}
	if len(stages) == 1 {
		return stages[0], "", payload, nil
	}
	if MultiStageObservations[kind] {
		for _, candidate := range stages {
			if _, used := j.obsSlots[observationSlot{kind: kind, stage: candidate}]; !used {
				return candidate, "", payload, nil
			}
		}
	}
	return stages[0], "", payload, nil
}

func (j *TrialJournal) observeLocked(kind, stage, key string, payload map[string]any) error {
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	if payload == nil {
		return NewEvidenceError("invalid_observation_record")
	}
	stages, validKind := ObservationStages[kind]
	if !validKind || !slices.Contains(stages, stage) {
		return NewEvidenceError("invalid_observation_record")
	}
	cleaned := cleanMap(j.redactor, payload)
	payloadSHA, err := canonicaljson.Digest(cleaned, true)
	if err != nil {
		return NewEvidenceError("invalid_observation_record")
	}
	var keyVal any
	if key != "" {
		keyVal = key
	}
	seq := j.obsSeq + 1
	row := map[string]any{
		"schema_version":          SchemaVersion,
		"evidence_layout_version": LayoutVersionV2,
		"run_id":                  j.runID,
		"trial_id":                j.trialID,
		"seq":                     seq,
		"kind":                    kind,
		"stage":                   stage,
		"key":                     keyVal,
		"clock_id":                j.clockID,
		"monotonic_ns":            j.monotonicNSLocked(),
		"utc":                     formatUTC(j.nowFn()),
		"payload":                 cleaned,
		"payload_sha256":          payloadSHA,
	}
	if _, err := validateObservationRecordWithTrustedIDs(row, true, j.idsTrusted); err != nil {
		return err
	}
	if kind == "service_properties" {
		wantStage := "post_idle"
		if ObservesBeforeIdle(j.adapter) {
			wantStage = "pre_idle"
		}
		if stage != wantStage {
			return NewEvidenceError("service_properties_stage_mismatch")
		}
	}
	slotStage := ""
	if MultiStageObservations[kind] {
		slotStage = stage
	}
	slot := observationSlot{kind: kind, stage: slotStage, key: key}
	if _, dup := j.obsSlots[slot]; dup {
		return NewEvidenceError("duplicate_observation_slot")
	}
	raw, err := canonicaljson.MarshalCompact(row)
	if err != nil {
		return NewEvidenceError("invalid_observation_record")
	}
	if err := j.appendEncodedLocked("observations.jsonl", raw, false); err != nil {
		return err
	}
	j.obsSlots[slot] = stage
	j.obsSeq = seq
	return nil
}

func (j *TrialJournal) checkPreparedStartLocked(phase, reqID string, body map[string]any) error {
	prepared, ok := j.preparedRequests[reqID]
	if !ok {
		return NewEvidenceError("request_snapshot_missing")
	}
	if prepared.phase != phase {
		return NewEvidenceError("request_body_identity_mismatch")
	}
	var msgHash string
	if body != nil {
		if rawHash, ok := body["messages_sha256"].(string); ok {
			msgHash = rawHash
		} else if msgs, hasMsgs := body["messages"]; hasMsgs {
			cleanedMsgs := cleanValue(j.redactor, msgs)
			h, err := canonicaljson.Digest(cleanedMsgs, true)
			if err != nil {
				return NewEvidenceError("request_messages_hash_mismatch")
			}
			msgHash = h
		}
	}
	if prepared.messagesSHA256 != msgHash {
		return NewEvidenceError("request_messages_hash_mismatch")
	}
	return nil
}
