package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"inferyard/internal/evidence"
)

const defaultEvidenceScorerVersion = "phase2.v3"

// ImportEvidenceOptions configures ImportEvidence.
type ImportEvidenceOptions struct {
	// ModelsDir overrides the target models/ directory (default: FindRepoModelsDir).
	ModelsDir string
	// ArtifactID optionally overrides artifact_id for matrix trials or single-run Studio reports.
	ArtifactID string
	// Now overrides the UTC timestamp generator for measured_at (defaults to time.Now).
	Now func() time.Time
}

// EvidenceRejection describes one skipped or rejected trial/run during evidence import.
type EvidenceRejection struct {
	ArtifactID string `json:"artifact_id"`
	Reason     string `json:"reason"`
}

// ImportEvidenceResult mirrors the return payload of catalog/evidence_import.py:import_evidence.
type ImportEvidenceResult struct {
	Imported    []string            `json:"imported"`
	Rejected    []EvidenceRejection `json:"rejected"`
	EvidenceDir string              `json:"evidence_dir"`
}

type extractedEvidenceRecord struct {
	artifactID string
	entry      map[string]any
}

var errNotJSONObject = errors.New("expected JSON object")

func decodeJSONObjectUseNumber(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("extra data after JSON object")
		}
		return nil, err
	}
	doc, ok := val.(map[string]any)
	if !ok || doc == nil {
		return nil, errNotJSONObject
	}
	return doc, nil
}

func marshalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func catalogHasArtifact(catalogDoc map[string]any, artifactID string) bool {
	for _, fam := range mapSlice(catalogDoc["models"]) {
		for _, art := range mapSlice(fam["artifacts"]) {
			if asString(art["id"]) == artifactID {
				return true
			}
		}
	}
	return false
}

func anyStringSliceEqual(a, b any) bool {
	toStrings := func(v any) ([]string, bool) {
		switch x := v.(type) {
		case []string:
			return x, true
		case []any:
			out := make([]string, len(x))
			for i, item := range x {
				s, ok := item.(string)
				if !ok {
					return nil, false
				}
				out[i] = s
			}
			return out, true
		default:
			return nil, false
		}
	}
	sa, okA := toStrings(a)
	sb, okB := toStrings(b)
	if !okA || !okB || len(sa) != len(sb) {
		return false
	}
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}

func upsertEvidenceEntry(entries []map[string]any, newEntry map[string]any) []map[string]any {
	for idx, existing := range entries {
		if asString(existing["engine"]) == asString(newEntry["engine"]) &&
			anyStringSliceEqual(existing["backends"], newEntry["backends"]) &&
			asString(existing["suite"]) == asString(newEntry["suite"]) &&
			asString(existing["reasoning_mode"]) == asString(newEntry["reasoning_mode"]) {
			entries[idx] = newEntry
			return entries
		}
	}
	return append(entries, newEntry)
}

// ImportEvidence verifies and imports benchmark evidence from matrix-summary.json or studio.json
// into <modelsDir>/evidence/<artifact_id>.json, matching catalog/evidence_import.py:import_evidence.
func ImportEvidence(reportPath string, opts ImportEvidenceOptions) (ImportEvidenceResult, error) {
	if reportPath == "" {
		return ImportEvidenceResult{}, &evidence.ContractError{
			Field:  "report",
			Reason: "import-evidence requires --report",
		}
	}
	modelsDir := opts.ModelsDir
	if modelsDir == "" {
		modelsDir = FindRepoModelsDir()
	}
	if modelsDir == "" {
		return ImportEvidenceResult{}, fmt.Errorf("model catalog directory not found")
	}

	reportBytes, err := os.ReadFile(reportPath)
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	reportDoc, err := decodeJSONObjectUseNumber(reportBytes)
	if err != nil {
		return ImportEvidenceResult{}, fmt.Errorf("parse report %s: %w", reportPath, err)
	}
	catBytes, err := os.ReadFile(filepath.Join(modelsDir, "catalog.json"))
	if err != nil {
		return ImportEvidenceResult{}, err
	}
	catalogDoc, err := decodeJSONObjectUseNumber(catBytes)
	if err != nil {
		return ImportEvidenceResult{}, fmt.Errorf("parse catalog.json: %w", err)
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	accepted, rejected := extractTrialsFromReport(reportDoc, filepath.Dir(reportPath), opts.ArtifactID, nowFn)

	evDir := filepath.Join(modelsDir, "evidence")
	if err := os.MkdirAll(evDir, 0o755); err != nil {
		return ImportEvidenceResult{}, err
	}
	evSchema, err := compiledEvidenceSchema()
	if err != nil {
		return ImportEvidenceResult{}, err
	}

	imported := []string{}
	if rejected == nil {
		rejected = []EvidenceRejection{}
	}
	for _, item := range accepted {
		aid := item.artifactID
		if !catalogHasArtifact(catalogDoc, aid) {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "unknown_artifact_id"})
			continue
		}
		evFile := filepath.Join(evDir, aid+".json")
		entries := []map[string]any{}
		if info, statErr := os.Stat(evFile); statErr == nil && info.Mode().IsRegular() {
			rawEv, readErr := os.ReadFile(evFile)
			if readErr != nil {
				return ImportEvidenceResult{}, readErr
			}
			existingDoc, parseErr := decodeJSONObjectUseNumber(rawEv)
			if parseErr != nil {
				return ImportEvidenceResult{}, parseErr
			}
			entries = mapSlice(existingDoc["entries"])
		}
		entries = upsertEvidenceEntry(entries, item.entry)
		evDoc := map[string]any{
			"schema_version": 1,
			"definition":     "model-evidence.v1",
			"artifact_id":    aid,
			"entries":        entries,
		}
		normDoc, normErr := normalizeJSONValue(evDoc)
		if normErr != nil || evSchema.Validate(normDoc) != nil {
			rejected = append(rejected, EvidenceRejection{ArtifactID: aid, Reason: "invalid_evidence_schema"})
			continue
		}
		encoded, encErr := marshalIndentedJSON(evDoc)
		if encErr != nil {
			return ImportEvidenceResult{}, encErr
		}
		if err := writeFileAtomic(evFile, encoded); err != nil {
			return ImportEvidenceResult{}, err
		}
		imported = append(imported, aid)
	}
	return ImportEvidenceResult{
		Imported:    imported,
		Rejected:    rejected,
		EvidenceDir: evDir,
	}, nil
}
