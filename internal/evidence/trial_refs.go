package evidence

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

func (t *TrialEvidence) legacyRequestName(event map[string]any) (string, error) {
	name, err := SnapshotNameForEvent(event)
	if err != nil {
		return "", err
	}
	exists, err := t.Exists(name)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", NewEvidenceError("request_snapshot_missing")
	}
	if t.manifest != nil {
		files, _ := asMap(t.manifest["files"])
		if _, ok := files[name]; !ok {
			return "", NewEvidenceError("request_snapshot_unsealed")
		}
	}
	return name, nil
}

// RequestBody loads the verified prepared request body matching a request_started event.
func (t *TrialEvidence) RequestBody(event map[string]any) (map[string]any, error) {
	if t.layoutVersion == LayoutVersionV2 {
		rec, err := t.prepared.Row(event)
		if err != nil {
			return nil, err
		}
		return rec.Body, nil
	}
	if err := t.checkIdentity(event); err != nil {
		return nil, err
	}
	name, err := t.legacyRequestName(event)
	if err != nil {
		return nil, err
	}
	body, err := t.reads.CheckedJSONObject(name)
	if err != nil {
		return nil, err
	}
	if err := t.checkSealed(name); err != nil {
		return nil, err
	}
	return body, nil
}

// PreparedRequest returns the verified prepared request record by request ID (v1 or v2).
func (t *TrialEvidence) PreparedRequest(reqID string) (*PreparedRequestRecord, error) {
	if t.layoutVersion == LayoutVersionV2 {
		return t.prepared.RecordByID(reqID)
	}
	runDoc, err := t.Run()
	if err != nil {
		return nil, err
	}
	runID, _ := runDoc["run_id"].(string)
	for _, phase := range []string{"probe", "warmup", "formal"} {
		ev := map[string]any{"request_id": reqID, "run_id": runID, "phase": phase}
		name, err := SnapshotNameForEvent(ev)
		if err != nil {
			continue
		}
		ok, err := t.Exists(name)
		if err != nil || !ok {
			continue
		}
		body, err := t.reads.CheckedJSONObject(name)
		if err != nil {
			return nil, err
		}
		if err := t.checkSealed(name); err != nil {
			return nil, err
		}
		sha, err := canonicaljson.Digest(body, true)
		if err != nil {
			return nil, NewEvidenceError("invalid_prepared_request")
		}
		return &PreparedRequestRecord{RequestID: reqID, Phase: phase, Body: body, BodySHA256: sha}, nil
	}
	return nil, NewEvidenceError("request_snapshot_missing")
}

// PreparedRequestIDs returns the ordered request IDs stored in request-bodies.jsonl (v2)
// or derived from legacy *.request.json filenames (v1).
func (t *TrialEvidence) PreparedRequestIDs() ([]string, error) {
	if t.layoutVersion == LayoutVersionV2 {
		if err := t.prepared.Scan(); err != nil {
			return nil, err
		}
		return append([]string(nil), t.prepared.order...), nil
	}
	entries, err := os.ReadDir(t.root)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".request.json") {
			ids = append(ids, strings.TrimSuffix(e.Name(), ".request.json"))
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (t *TrialEvidence) reference(name string, member map[string]any) map[string]any {
	phys := t.reads.PhysicalName(name)
	sha, _ := t.reads.FileHash(phys)
	ref := map[string]any{"path": phys, "sha256": sha}
	if member != nil {
		ref["member"] = member
	}
	return ref
}

// InputDocumentRef returns the verifiable evidence reference for a frozen input document.
func (t *TrialEvidence) InputDocumentRef(name string) (map[string]any, error) {
	sha, err := t.InputDigest(name)
	if err != nil {
		return nil, err
	}
	if t.layoutVersion == LayoutVersionV2 {
		return t.reference("inputs.json", map[string]any{"kind": "input", "name": name, "sha256": sha}), nil
	}
	return t.reference(InputFiles[name], nil), nil
}

// ObservationRef returns the verifiable evidence reference for (kind, stage, key), or (nil, nil) if absent.
func (t *TrialEvidence) ObservationRef(kind, stage, key string) (map[string]any, error) {
	if t.layoutVersion == LayoutVersionV2 {
		rec, err := t.observations.Get(kind, stage, key)
		if err != nil || rec == nil {
			return nil, err
		}
		return t.reference("observations.jsonl", map[string]any{
			"kind": "observation", "seq": rec.Seq, "sha256": rec.PayloadSHA256,
		}), nil
	}
	obs, err := t.Observation(kind, stage, key)
	if err != nil || obs == nil {
		return nil, err
	}
	name, err := t.legacyObservationName(kind, stage, key)
	if err != nil {
		return nil, err
	}
	return t.reference(name, nil), nil
}

// RequestRef returns the verifiable evidence reference for a request_started event.
func (t *TrialEvidence) RequestRef(event map[string]any) (map[string]any, error) {
	if t.layoutVersion == LayoutVersionV2 {
		rec, err := t.prepared.Row(event)
		if err != nil {
			return nil, err
		}
		return t.reference("request-bodies.jsonl", map[string]any{
			"kind": "request", "request_id": rec.RequestID, "sha256": rec.BodySHA256,
		}), nil
	}
	if _, err := t.RequestBody(event); err != nil {
		return nil, err
	}
	name, err := t.legacyRequestName(event)
	if err != nil {
		return nil, err
	}
	return t.reference(name, nil), nil
}

// PreparedRequestRef returns the verifiable evidence reference for reqID.
func (t *TrialEvidence) PreparedRequestRef(reqID string) (map[string]any, error) {
	if t.layoutVersion == LayoutVersionV2 {
		rec, err := t.prepared.RecordByID(reqID)
		if err != nil {
			return nil, err
		}
		return t.reference("request-bodies.jsonl", map[string]any{
			"kind": "request", "request_id": rec.RequestID, "sha256": rec.BodySHA256,
		}), nil
	}
	runDoc, err := t.Run()
	if err != nil {
		return nil, err
	}
	runID, _ := runDoc["run_id"].(string)
	for _, phase := range []string{"probe", "warmup", "formal"} {
		ev := map[string]any{"request_id": reqID, "run_id": runID, "trial_id": runDoc["trial_id"], "phase": phase}
		name, err := SnapshotNameForEvent(ev)
		if err != nil {
			continue
		}
		ok, err := t.Exists(name)
		if err != nil || !ok {
			continue
		}
		return t.RequestRef(ev)
	}
	return nil, NewEvidenceError("request_snapshot_missing")
}

// LogRef returns the verifiable evidence reference for a JSONL log file.
func (t *TrialEvidence) LogRef(name string) (map[string]any, error) {
	logical := CanonicalLogName(name)
	if !strings.HasSuffix(logical, ".jsonl") {
		return nil, NewEvidenceError("invalid_log_reference")
	}
	if logical == "request-bodies.jsonl" && t.layoutVersion == LayoutVersionV2 {
		if err := t.prepared.Scan(); err != nil {
			return nil, err
		}
	} else {
		if _, _, err := t.CheckedJSONL(logical); err != nil {
			return nil, err
		}
	}
	return t.reference(logical, nil), nil
}

func (t *TrialEvidence) checkIdentity(row map[string]any) error {
	runDoc, err := t.Run()
	if err != nil {
		return err
	}
	if row["run_id"] != runDoc["run_id"] || row["trial_id"] != runDoc["trial_id"] {
		return NewEvidenceError("evidence_record_identity_mismatch")
	}
	return nil
}

func (t *TrialEvidence) checkSealed(name string) error {
	if t.manifest == nil || t.projection {
		return nil
	}
	files, _ := asMap(t.manifest["files"])
	phys := t.reads.PhysicalName(name)
	info, ok := asMap(files[phys])
	if !ok {
		return NewEvidenceError("original_evidence_unsealed")
	}
	expectedBytes, bOk := asNonNegInt(info["bytes"])
	gotSHA, hasSHA := t.reads.FileHash(phys)
	gotBytes, hasBytes := t.reads.FileSize(phys)
	if !hasSHA || !hasBytes || info["sha256"] != gotSHA || !bOk || expectedBytes != gotBytes {
		return NewEvidenceError("original_evidence_hash_mismatch")
	}
	return nil
}

// ObservationSealed reports whether the logical observation exists in a sealed manifest file.
func (t *TrialEvidence) ObservationSealed(kind, stage, key string) (bool, error) {
	var manifestFiles map[string]any
	if t.manifest != nil {
		manifestFiles, _ = asMap(t.manifest["files"])
	}
	return ObservationSealed(t, kind, stage, key, manifestFiles)
}

// ObservationSealed reports whether the logical observation is sealed in manifestFiles.
func ObservationSealed(trial *TrialEvidence, kind, stage, key string, manifestFiles map[string]any) (bool, error) {
	if manifestFiles == nil || trial == nil {
		return false, nil
	}
	ref, err := trial.ObservationRef(kind, stage, key)
	if err != nil {
		if IsEvidenceCode(err, "original_evidence_unsealed") {
			return false, nil
		}
		return false, err
	}
	if ref == nil {
		return false, nil
	}
	p, _ := ref["path"].(string)
	_, ok := manifestFiles[filepath.ToSlash(p)]
	return ok, nil
}

// BoundCapabilities returns Prism engine build verification and seal status for this trial.
func (t *TrialEvidence) BoundCapabilities() (EngineCapabilities, error) {
	var manifestFiles map[string]any
	if t.manifest != nil {
		manifestFiles, _ = asMap(t.manifest["files"])
	}
	return BoundCapabilities(t.root, manifestFiles, t)
}

// BoundCapabilities evaluates Prism build_info binding against sealed service_properties.
func BoundCapabilities(root string, manifestFiles map[string]any, trial *TrialEvidence) (EngineCapabilities, error) {
	ownReads := trial == nil
	if ownReads {
		var err error
		trial, err = LoadTrialEvidence(root, LoadOptions{AllowUnsealed: true})
		if err != nil {
			return EngineCapabilities{}, err
		}
	}
	props, err := trial.Observation("service_properties", "", "")
	if err != nil {
		if IsEvidenceCode(err, "original_evidence_unsealed") || (ownReads && IsEvidenceCode(err, "original_evidence_hash_mismatch")) {
			return EngineCapabilities{}, nil
		}
		return EngineCapabilities{}, err
	}
	var buildInfo any
	if props != nil {
		buildInfo = props["build_info"]
	}
	prismOK := buildInfo == PrismBuild
	if !prismOK {
		if _, isStr := buildInfo.(string); isStr {
			if cfg, cErr := trial.Config(); cErr == nil && cfg != nil {
				if eng, ok := asMap(cfg["engine"]); ok && eng["adapter"] == "prism_llama_server_v1" {
					rel, _ := eng["release"].(string)
					prismOK = MatchesPrismBuild(rel, buildInfo)
				}
			}
		}
	}
	sealed, err := ObservationSealed(trial, "service_properties", "", "", manifestFiles)
	if err != nil {
		return EngineCapabilities{}, err
	}
	return EngineCapabilities{PrismDefinition: prismOK, Sealed: sealed}, nil
}
