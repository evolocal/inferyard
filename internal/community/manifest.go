package community

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
)

type manifestFileEntry struct {
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
	Derived bool   `json:"derived"`
}

type manifestDoc struct {
	SchemaVersion *int                         `json:"schema_version"`
	Sealed        bool                         `json:"sealed"`
	Files         map[string]manifestFileEntry `json:"files"`
}

func isWithinDir(targetReal, rootReal string) bool {
	rel, err := filepath.Rel(rootReal, targetReal)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func isSafeLeafName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsRune(name, '\x00') || strings.ContainsAny(name, `/\:`) {
		return false
	}
	if filepath.IsAbs(name) || filepath.Base(name) != name {
		return false
	}
	return true
}

func readSafeManifestBytes(runDir string) (string, []byte, error) {
	if strings.TrimSpace(runDir) == "" {
		return "", nil, fmt.Errorf("missing_run_dir")
	}
	rootReal, err := filepath.EvalSymlinks(runDir)
	if err != nil {
		return "", nil, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	manifestPath := filepath.Join(runDir, "manifest.json")
	if _, err := os.Lstat(manifestPath); err != nil {
		return "", nil, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	manifestReal, err := filepath.EvalSymlinks(manifestPath)
	if err != nil {
		return "", nil, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	if !isWithinDir(manifestReal, rootReal) {
		return "", nil, fmt.Errorf("unsafe_evidence_symlink: manifest.json")
	}
	info, err := os.Stat(manifestReal)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	raw, err := os.ReadFile(manifestReal)
	if err != nil {
		return "", nil, fmt.Errorf("run_not_sealed_missing_manifest")
	}
	return rootReal, raw, nil
}

func parseManifestDoc(raw []byte) (manifestDoc, error) {
	if _, err := canonicaljson.ParseStrict(raw); err != nil {
		return manifestDoc{}, fmt.Errorf("run_not_sealed")
	}
	var m manifestDoc
	if err := json.Unmarshal(raw, &m); err != nil {
		return manifestDoc{}, fmt.Errorf("run_not_sealed")
	}
	if m.SchemaVersion != nil && *m.SchemaVersion != 3 {
		return manifestDoc{}, fmt.Errorf("unsupported_manifest_schema_version: %d", *m.SchemaVersion)
	}
	if !m.Sealed {
		return manifestDoc{}, fmt.Errorf("run_not_sealed")
	}
	return m, nil
}

// ManifestSHA256 checks a local run directory has a sealed manifest.json and returns its SHA-256 hex.
func ManifestSHA256(runDir string) (string, error) {
	_, raw, err := readSafeManifestBytes(runDir)
	if err != nil {
		return "", err
	}
	if _, err := parseManifestDoc(raw); err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func hashRegularFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func verifyManifestEntry(runDir, rootReal, name string, info manifestFileEntry) error {
	if name == "manifest.json" || !isSafeLeafName(name) || info.Bytes < 0 {
		return fmt.Errorf("invalid_manifest_entry: %s", name)
	}
	candidate := filepath.Join(runDir, name)
	_, lstatErr := os.Lstat(candidate)
	if info.Derived {
		if lstatErr != nil {
			return nil
		}
		realPath, err := filepath.EvalSymlinks(candidate)
		if err != nil || !isWithinDir(realPath, rootReal) {
			return fmt.Errorf("unsafe_evidence_symlink: %s", name)
		}
		return nil
	}
	if lstatErr != nil {
		return fmt.Errorf("original_evidence_missing: %s", name)
	}
	realPath, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return fmt.Errorf("original_evidence_missing: %s", name)
	}
	if !isWithinDir(realPath, rootReal) {
		return fmt.Errorf("unsafe_evidence_symlink: %s", name)
	}
	st, err := os.Stat(realPath)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("original_evidence_missing: %s", name)
	}
	n, gotHash, err := hashRegularFile(realPath)
	if err != nil {
		return fmt.Errorf("original_evidence_missing: %s", name)
	}
	if n != info.Bytes || gotHash != strings.ToLower(strings.TrimSpace(info.SHA256)) {
		return fmt.Errorf("original_evidence_hash_mismatch: %s", name)
	}
	return nil
}

// VerifyManifestAndHash verifies sealed manifest.json plus every original evidence file hash before submission.
func VerifyManifestAndHash(runDir string) (string, error) {
	rootReal, raw, err := readSafeManifestBytes(runDir)
	if err != nil {
		return "", err
	}
	m, err := parseManifestDoc(raw)
	if err != nil {
		return "", err
	}
	if len(m.Files) == 0 {
		return "", fmt.Errorf("run_not_sealed")
	}
	if _, hasLegacy := m.Files["requests.jsonl"]; hasLegacy {
		return "", fmt.Errorf("unsupported_format: requests.jsonl")
	}
	if _, hasLegacyGZ := m.Files["requests.jsonl.gz"]; hasLegacyGZ {
		return "", fmt.Errorf("unsupported_format: requests.jsonl.gz")
	}
	for name, info := range m.Files {
		if err := verifyManifestEntry(runDir, rootReal, name, info); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
