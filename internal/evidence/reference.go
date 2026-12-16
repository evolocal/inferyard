package evidence

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

var (
	snapshotRunIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	windowsReserved = map[string]bool{
		"CON": true, "PRN": true, "AUX": true, "NUL": true,
		"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
		"COM6": true, "COM7": true, "COM8": true, "COM9": true,
		"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
		"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	}
)

func isWindowsReservedName(name string) bool {
	stem := name
	if idx := strings.IndexByte(stem, '.'); idx >= 0 {
		stem = stem[:idx]
	}
	return windowsReserved[strings.ToUpper(stem)]
}

func validateEvidenceMember(member map[string]any) error {
	if member == nil {
		return NewEvidenceError("invalid_evidence_reference")
	}
	kind, _ := member["kind"].(string)
	switch kind {
	case "input":
		name, _ := member["name"].(string)
		if len(member) != 3 || !slices.Contains(InputKinds, name) || !isHex(member["sha256"], 64) {
			return NewEvidenceError("invalid_evidence_reference")
		}
	case "observation":
		if _, ok := asPosInt(member["seq"]); len(member) != 3 || !ok || !isHex(member["sha256"], 64) {
			return NewEvidenceError("invalid_evidence_reference")
		}
	case "request":
		if len(member) != 3 || !isIdentifier(member["request_id"]) || !isHex(member["sha256"], 64) {
			return NewEvidenceError("invalid_evidence_reference")
		}
	default:
		return NewEvidenceError("invalid_evidence_reference")
	}
	return nil
}

func validateEvidenceReferenceShape(ref map[string]any) error {
	if ref == nil {
		return NewEvidenceError("invalid_evidence_reference")
	}
	for k := range ref {
		if k != "path" && k != "sha256" && k != "member" {
			return NewEvidenceError("invalid_evidence_reference")
		}
	}
	if !isLabel(ref["path"]) || !isHex(ref["sha256"], 64) {
		return NewEvidenceError("invalid_evidence_reference")
	}
	if err := ValidateArtifactReference(ref, "evidence_reference.path"); err != nil {
		return NewEvidenceError("invalid_evidence_reference")
	}
	if rawMember, hasMember := ref["member"]; hasMember {
		member, ok := asMap(rawMember)
		if !ok {
			return NewEvidenceError("invalid_evidence_reference")
		}
		if err := validateEvidenceMember(member); err != nil {
			return err
		}
	}
	return nil
}

// VerifyReference verifies both v1 physical file refs and v2 container+member refs.
func VerifyReference(root string, ref map[string]any, trial *TrialEvidence) error {
	if err := validateEvidenceReferenceShape(ref); err != nil {
		return err
	}
	resolvedRoot, err := resolveExistingBase(root)
	if err != nil {
		return NewEvidenceError("invalid_evidence_reference")
	}
	relPath := ref["path"].(string)
	targetPath, err := LocalFile(resolvedRoot, relPath)
	if err != nil {
		return err
	}
	if trial != nil && (trial.root != resolvedRoot || trial.projection) {
		return NewEvidenceError("invalid_evidence_reference")
	}
	rawMember, hasMember := ref["member"]
	if !hasMember {
		var digest string
		if trial != nil {
			if rel, rErr := filepath.Rel(trial.root, targetPath); rErr == nil {
				digest = trial.reads.hashes[filepath.ToSlash(rel)]
			}
		}
		if digest == "" {
			var hErr error
			digest, _, hErr = SHA256File(targetPath)
			if hErr != nil {
				return NewEvidenceError("evidence_reference_missing")
			}
		}
		if digest != ref["sha256"] {
			return NewEvidenceError("evidence_reference_hash_mismatch")
		}
		return nil
	}
	member, _ := asMap(rawMember)
	kind, _ := member["kind"].(string)
	expectedContainer := map[string]string{
		"input":       "inputs.json",
		"observation": "observations.jsonl",
		"request":     "request-bodies.jsonl",
	}[kind]
	if CanonicalLogName(filepath.Base(targetPath)) != expectedContainer {
		return NewEvidenceError("evidence_reference_member_container_mismatch")
	}
	parentDir := filepath.Dir(targetPath)
	ev := trial
	if ev != nil && (ev.root != parentDir || ev.projection) {
		return NewEvidenceError("invalid_evidence_reference")
	}
	if ev == nil {
		ev, err = LoadTrialEvidence(parentDir, LoadOptions{AllowUnsealed: true})
		if err != nil {
			return err
		}
	}
	if ev.root != parentDir || ev.projection {
		return NewEvidenceError("invalid_evidence_reference")
	}
	if ev.layoutVersion != LayoutVersionV2 {
		return NewEvidenceError("evidence_reference_member_container_mismatch")
	}
	var actual map[string]any
	switch kind {
	case "input":
		actual, err = ev.InputDocumentRef(member["name"].(string))
		if err != nil {
			return err
		}
	case "observation":
		if err := ev.observations.Scan(); err != nil {
			return err
		}
		seq, _ := asPosInt(member["seq"])
		if int(seq) <= len(ev.observations.records) {
			row := ev.observations.records[seq-1]
			actual, err = ev.ObservationRef(row.Kind, row.Stage, row.Key)
			if err != nil {
				return err
			}
		}
	case "request":
		if err := ev.prepared.Scan(); err != nil {
			return err
		}
		reqID := member["request_id"].(string)
		if entry, exists := ev.prepared.entries[reqID]; exists {
			runDoc, rErr := ev.Run()
			if rErr != nil {
				return rErr
			}
			event := map[string]any{
				"run_id":     runDoc["run_id"],
				"trial_id":   runDoc["trial_id"],
				"request_id": reqID,
				"phase":      entry.phase,
			}
			actual, err = ev.RequestRef(event)
			if err != nil {
				return err
			}
		}
	}
	if actual == nil || !ValuesEqual(actual["member"], member) {
		return NewEvidenceError("evidence_reference_member_mismatch")
	}
	if actual["path"] != filepath.Base(targetPath) {
		return NewEvidenceError("evidence_reference_member_container_mismatch")
	}
	if actual["sha256"] != ref["sha256"] {
		return NewEvidenceError("evidence_reference_hash_mismatch")
	}
	return nil
}

// FileReference builds a byte-for-byte physical reference under root.
func FileReference(root, relPath string) (map[string]any, error) {
	p, err := LocalFile(root, relPath)
	if err != nil {
		return nil, err
	}
	digest, _, err := SHA256File(p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": relPath, "sha256": digest}, nil
}

// MessagesSHA256 computes canonical SHA-256 (with trailing LF) over a messages list.
func MessagesSHA256(messages any) (string, error) {
	return canonicaljson.Digest(messages, true)
}

// VerifyMessageSnapshots verifies that every request_started event matches its persisted request snapshot.
func VerifyMessageSnapshots(trial *TrialEvidence) error {
	events, _, err := trial.Events()
	if err != nil {
		return err
	}
	return VerifyMessageSnapshotsWithEvents(trial, events)
}

// VerifyMessageSnapshotsWithEvents verifies request_started events against trial's prepared request snapshots.
func VerifyMessageSnapshotsWithEvents(trial *TrialEvidence, events []map[string]any) error {
	for _, event := range events {
		if event["event_type"] != "request_started" {
			continue
		}
		data, _ := asMap(event["data"])
		body, _ := asMap(data["body"])
		_, hasHash := body["messages_sha256"]
		if !hasHash && trial.layoutVersion == LayoutVersionV1 {
			continue
		}
		snapshot, err := trial.RequestBody(event)
		if err != nil {
			return err
		}
		if trial.layoutVersion == LayoutVersionV1 {
			msgs, ok := snapshot["messages"]
			if !ok || validateMessagesValue(msgs) != nil {
				return NewEvidenceError("request_snapshot_messages_invalid")
			}
		}
		expected, _ := body["messages_sha256"].(string)
		if expected == "" {
			expected, err = MessagesSHA256(body["messages"])
			if err != nil {
				return NewEvidenceError("request_messages_hash_mismatch")
			}
		}
		actual, err := MessagesSHA256(snapshot["messages"])
		if err != nil || actual != expected {
			return NewEvidenceError("request_messages_hash_mismatch")
		}
	}
	return nil
}

// SnapshotFilename computes the legacy v1 request snapshot filename.
func SnapshotFilename(runID, phase string, ordinal int) (string, error) {
	if !snapshotRunIDRe.MatchString(runID) || (phase != "probe" && phase != "warmup" && phase != "formal") || ordinal <= 0 {
		return "", NewEvidenceError("invalid_request_snapshot_identity")
	}
	name := fmt.Sprintf("%s__%06d__%s.request.json", runID, ordinal, phase)
	if isWindowsReservedName(name) {
		return "", NewEvidenceError("invalid_request_snapshot_identity")
	}
	if len(name) > 255 {
		return "", NewEvidenceError("request_snapshot_filename_too_long")
	}
	return name, nil
}

// SnapshotNameForEvent resolves the legacy v1 request snapshot filename from an event.
func SnapshotNameForEvent(event map[string]any) (string, error) {
	reqID, _ := event["request_id"].(string)
	runID, _ := event["run_id"].(string)
	phase, _ := event["phase"].(string)
	for _, sep := range []string{":", "-"} {
		prefix := runID + sep + phase + sep
		if strings.HasPrefix(reqID, prefix) {
			numStr := reqID[len(prefix):]
			if len(numStr) > 0 && numStr[0] >= '1' && numStr[0] <= '9' {
				if ord, err := strconv.Atoi(numStr); err == nil && strconv.Itoa(ord) == numStr {
					return SnapshotFilename(runID, phase, ord)
				}
			}
		}
	}
	return "unbound-" + SHA256Bytes([]byte(reqID)) + ".request.json", nil
}
