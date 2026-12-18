package evidence

import (
	"bytes"
	"os"
	"sort"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
)

const (
	presentationSealDef  = "presentation-seal.v1"
	presentationSealFile = "artifact-manifest.json"
)

var (
	manifestSchemaOnce sync.Once
	manifestSchema     *jsonschema.Schema
	manifestSchemaErr  error
)

func compiledManifestSchema() (*jsonschema.Schema, error) {
	manifestSchemaOnce.Do(func() {
		manifestSchema, manifestSchemaErr = schemas.Compile("manifest")
	})
	return manifestSchema, manifestSchemaErr
}

type observedFile struct {
	Bytes  int64
	SHA256 string
}

// VerifyManifestFiles verifies physical files declared in manifest against disk.
// When skipDerived is false, damaged derived files (summary.json, report.html) are
// tolerated as derived_evidence_damaged:<name> limitations; original mismatches error.
func VerifyManifestFiles(root string, manifest map[string]any, skipDerived bool) ([]string, error) {
	return verifyManifestFilesWithReads(root, manifest, skipDerived, nil, nil)
}

func verifyManifestFilesObserved(
	root string, manifest map[string]any, skipDerived bool, observed map[string]observedFile,
) ([]string, error) {
	return verifyManifestFilesWithReads(root, manifest, skipDerived, observed, nil)
}

func verifyManifestFilesWithReads(
	root string, manifest map[string]any, skipDerived bool, observed map[string]observedFile, reads *TrialReads,
) ([]string, error) {
	if manifest == nil {
		return nil, NewEvidenceError("invalid_manifest")
	}
	sealed, ok := manifest["sealed"].(bool)
	files, filesOk := asMap(manifest["files"])
	if !ok || !sealed || !filesOk {
		return nil, NewEvidenceError("invalid_manifest")
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var limitations []string
	for _, name := range names {
		info, ok := asMap(files[name])
		expectedBytes, bytesOk := asNonNegInt(info["bytes"])
		if name == "manifest.json" || !ok || !bytesOk {
			return nil, NewEvidenceError("invalid_manifest_entry")
		}
		path, err := LocalFile(root, name)
		if err != nil {
			return nil, err
		}
		isDerived := name == "summary.json" || name == "report.html"
		if skipDerived && (isDerived || info["derived"] == true) {
			continue
		}
		expectedSHA, _ := info["sha256"].(string)
		valid := verifyOneManifestFile(name, path, expectedBytes, expectedSHA, isDerived, observed, reads)
		if !valid {
			if isDerived {
				limitations = append(limitations, "derived_evidence_damaged:"+name)
			} else {
				return nil, NewEvidenceError("original_evidence_hash_mismatch")
			}
		}
	}
	return limitations, nil
}

func verifyOneManifestFile(
	name, path string, expectedBytes int64, expectedSHA string, isDerived bool,
	observed map[string]observedFile, reads *TrialReads,
) bool {
	if reads != nil {
		if gotSHA, cached := reads.hashes[name]; cached {
			return reads.sizes[name] == expectedBytes && gotSHA == expectedSHA
		}
	}
	if obs, cached := observed[name]; cached {
		return obs.Bytes == expectedBytes && obs.SHA256 == expectedSHA
	}
	st, sErr := os.Lstat(path)
	if sErr != nil || !st.Mode().IsRegular() || st.Size() != expectedBytes {
		return false
	}
	if reads != nil && !isDerived && reads.canCacheRaw(name, st.Size()) {
		reads.recordDiskRead(name)
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return false
		}
		reads.recordHash(name)
		gotSHA := SHA256Bytes(raw)
		gotBytes := int64(len(raw))
		if gotBytes != expectedBytes || gotSHA != expectedSHA {
			return false
		}
		reads.stashVerified(name, gotSHA, gotBytes, raw)
		return true
	}
	if reads != nil {
		reads.recordDiskRead(name)
	}
	gotSHA, gotBytes, hErr := SHA256File(path)
	if hErr != nil {
		return false
	}
	if reads != nil {
		reads.recordHash(name)
	}
	if gotBytes != expectedBytes || gotSHA != expectedSHA {
		return false
	}
	if reads != nil {
		reads.stashVerified(name, gotSHA, gotBytes, nil)
	}
	return true
}

// ValidateManifestDocument validates manifest.json against manifest.schema.json and semantic rules.
func ValidateManifestDocument(manifest map[string]any) error {
	if manifest == nil {
		return &ContractError{Field: "manifest", Reason: "invalid type or non-finite number"}
	}
	if sv, exists := manifest["schema_version"]; exists && !isStrictInt(sv) {
		return &ContractError{Field: "manifest.schema_version", Reason: "invalid type or non-finite number"}
	}
	if lv, exists := manifest["evidence_layout_version"]; exists && !isStrictInt(lv) {
		return &ContractError{Field: "manifest.evidence_layout_version", Reason: "invalid type or non-finite number"}
	}
	files, _ := asMap(manifest["files"])
	for name, rawEntry := range files {
		entry, ok := asMap(rawEntry)
		if !ok {
			continue
		}
		if b, exists := entry["bytes"]; exists && !isStrictInt(b) {
			return &ContractError{Field: "manifest.files.bytes", Reason: "invalid type or non-finite number"}
		}
		if name == "manifest.json" {
			return &ContractError{Field: "manifest.files", Reason: "manifest cannot contain itself"}
		}
		if err := ValidateArtifactReference(map[string]any{"path": name}, "manifest.files"); err != nil {
			return err
		}
		derived, _ := entry["derived"].(bool)
		wantDerived := name == "summary.json" || name == "report.html" || CanonicalLogName(name) == "requests.jsonl"
		if derived != wantDerived {
			return &ContractError{Field: "manifest.files.derived", Reason: "artifact classification is code-owned"}
		}
	}
	identityKeys := []string{"kind", "execution_mode", "origin", "experiment_id", "trial_id"}
	present := 0
	for _, k := range identityKeys {
		if _, ok := manifest[k]; ok {
			present++
		}
	}
	if present > 0 && present < len(identityKeys) {
		return &ContractError{Field: "manifest", Reason: "run identity must be complete when supplied"}
	}
	sch, err := compiledManifestSchema()
	if err != nil {
		return err
	}
	raw, err := canonicaljson.Marshal(manifest, canonicaljson.Options{})
	if err != nil {
		return &ContractError{Field: "manifest", Reason: "invalid type or non-finite number"}
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return &ContractError{Field: "manifest", Reason: "invalid JSON"}
	}
	if err := sch.Validate(doc); err != nil {
		return &ContractError{Field: "manifest", Reason: "schema validation failed"}
	}
	return nil
}

// VerifyManifest validates manifest.json and all sealed files under root.
// When manifest.json does not exist, returns ["manifest_missing_unsealed_run"], nil.
func VerifyManifest(root string) ([]string, error) {
	return verifyManifestWith(root, nil, nil)
}

func verifyManifestWith(root string, preloaded map[string]any, observed map[string]observedFile) ([]string, error) {
	manifestPath, err := LocalFile(root, "manifest.json")
	if err != nil {
		return nil, err
	}
	manifest := preloaded
	if manifest == nil {
		if _, statErr := os.Lstat(manifestPath); os.IsNotExist(statErr) {
			return []string{"manifest_missing_unsealed_run"}, nil
		}
		manifest, err = ReadJSONObject(manifestPath)
		if err != nil {
			return nil, err
		}
	}
	limitations, err := verifyManifestFilesObserved(root, manifest, false, observed)
	if err != nil {
		return nil, err
	}
	if err := RequireCore(manifest, "manifest"); err != nil {
		return nil, err
	}
	if err := ValidateManifestDocument(manifest); err != nil {
		return nil, NewEvidenceError("invalid_manifest")
	}
	files, _ := asMap(manifest["files"])
	if legacyName, hasLegacy := HasManifestFile(files, "requests.jsonl"); hasLegacy {
		return nil, &UnsupportedFormatError{
			Artifact: "run.source", SavedVersion: legacyName,
			SupportedLabels: []string{"events.jsonl"}, Message: "unsupported_format",
		}
	}
	return limitations, nil
}

func checkPresentationSeal(root string, names []string) (map[string][]byte, error) {
	sealPath, err := LocalFile(root, presentationSealFile)
	if err != nil {
		return nil, err
	}
	saved, err := ReadJSONObject(sealPath)
	if err != nil {
		return nil, err
	}
	savedFiles, filesOk := asMap(saved["files"])
	if len(saved) != 2 || saved["definition"] != presentationSealDef || !filesOk || len(savedFiles) != len(names) {
		return nil, NewEvidenceError("presentation_seal_invalid")
	}
	for _, name := range names {
		if _, exists := savedFiles[name]; !exists {
			return nil, NewEvidenceError("presentation_seal_invalid")
		}
	}
	blobs := make(map[string][]byte)
	for _, name := range names {
		p, err := LocalFile(root, name)
		if err != nil {
			return nil, err
		}
		var got string
		if name == "index.json" {
			raw, rErr := os.ReadFile(p)
			if rErr != nil {
				return nil, NewEvidenceError("presentation_bytes_changed")
			}
			blobs[name] = raw
			got = SHA256Bytes(raw)
		} else {
			var hErr error
			got, _, hErr = SHA256File(p)
			if hErr != nil {
				return nil, NewEvidenceError("presentation_bytes_changed")
			}
		}
		if savedFiles[name] != got {
			return nil, NewEvidenceError("presentation_bytes_changed")
		}
	}
	return blobs, nil
}

// CheckPresentationSeal validates artifact-manifest.json when present under root.
func CheckPresentationSeal(root string, names []string) error {
	p, err := LocalFile(root, presentationSealFile)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(p); os.IsNotExist(err) {
		return nil
	}
	_, err = checkPresentationSeal(root, names)
	return err
}
