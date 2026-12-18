package evidence

import (
	"encoding/base64"
	"errors"

	"inferyard/internal/contracts/canonicaljson"
)

// ValidateInputsContainer validates layout-2 inputs.json envelope structure and member hashes.
func ValidateInputsContainer(inputs map[string]any) error {
	allowedKeys := map[string]bool{
		"schema_version": true, "evidence_layout_version": true, "run_id": true,
		"documents": true, "configuration_source": true, "configuration_source_missing_reason": true,
	}
	if inputs == nil || len(inputs) != len(allowedKeys) {
		return NewEvidenceError("invalid_inputs_container")
	}
	for k := range inputs {
		if !allowedKeys[k] {
			return NewEvidenceError("invalid_inputs_container")
		}
	}
	sv, svOk := asInt64(inputs["schema_version"])
	lv, lvOk := asInt64(inputs["evidence_layout_version"])
	runID, idOk := inputs["run_id"].(string)
	docs, docsOk := asMap(inputs["documents"])
	if !svOk || sv != SchemaVersion || !lvOk || lv != LayoutVersionV2 || !idOk || !isIdentifier(runID) || !docsOk || len(docs) != len(InputKinds) {
		return NewEvidenceError("invalid_inputs_container")
	}
	for _, kind := range InputKinds {
		member, ok := asMap(docs[kind])
		if !ok || len(member) != 2 {
			return NewEvidenceError("invalid_inputs_container")
		}
		payload, pOk := asMap(member["payload"])
		sha, sOk := member["sha256"].(string)
		if !pOk || !sOk || !isHex(sha, 64) {
			return NewEvidenceError("invalid_inputs_container")
		}
		if err := RequireCore(payload, "run.input"); err != nil {
			var ufe *UnsupportedFormatError
			if errors.As(err, &ufe) {
				return err
			}
			return NewEvidenceError("invalid_inputs_container")
		}
		got, err := canonicaljson.Digest(payload, true)
		if err != nil || got != sha {
			return NewEvidenceError("invalid_inputs_container")
		}
	}
	runDoc, _ := asMap(docs["run"].(map[string]any)["payload"])
	selDoc, _ := asMap(docs["selection"].(map[string]any)["payload"])
	if runDoc["run_id"] != runID || selDoc["run_id"] != runID || selDoc["trial_id"] != runDoc["trial_id"] {
		return NewEvidenceError("invalid_inputs_container")
	}
	for _, k := range []string{"config", "bundle"} {
		docSHA := docs[k].(map[string]any)["sha256"]
		if selDoc[k+"_sha256"] != docSHA {
			return NewEvidenceError("invalid_inputs_container")
		}
	}
	srcRaw := inputs["configuration_source"]
	missReason := inputs["configuration_source_missing_reason"]
	if (srcRaw == nil) != (missReason != nil) {
		return NewEvidenceError("invalid_inputs_container")
	}
	if missReason != nil && !isLabel(missReason) {
		return NewEvidenceError("invalid_inputs_container")
	}
	if srcRaw != nil {
		src, ok := asMap(srcRaw)
		if !ok || len(src) != 5 {
			return NewEvidenceError("invalid_inputs_container")
		}
		mt, _ := src["media_type"].(string)
		enc, _ := src["encoding"].(string)
		content, cOk := src["content"].(string)
		sha, sOk := src["sha256"].(string)
		byteLen, bOk := asNonNegInt(src["bytes"])
		if (mt != "application/json" && mt != "application/toml") || enc != "base64" || !cOk || !sOk || !isHex(sha, 64) || !bOk {
			return NewEvidenceError("invalid_inputs_container")
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(content)
		if err != nil || int64(len(decoded)) != byteLen || SHA256Bytes(decoded) != sha {
			return NewEvidenceError("invalid_inputs_container")
		}
	}
	return nil
}

// ConfigurationSource returns the original persisted config input bytes.
func (t *TrialEvidence) ConfigurationSource() (*ConfigurationSource, error) {
	if t.inputs["configuration_source"] == nil {
		reason, _ := t.inputs["configuration_source_missing_reason"].(string)
		return &ConfigurationSource{MissingReason: reason}, nil
	}
	src, _ := asMap(t.inputs["configuration_source"])
	mt, _ := src["media_type"].(string)
	content, _ := src["content"].(string)
	raw, err := base64.StdEncoding.Strict().DecodeString(content)
	if err != nil {
		return nil, NewEvidenceError("invalid_inputs_container")
	}
	return &ConfigurationSource{MediaType: mt, Data: raw}, nil
}
