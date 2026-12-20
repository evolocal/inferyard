package catalog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const BundleMetaDefinition = "catalog-bundle-meta.v1"

// BuildBundleOptions configures BuildCatalogBundle.
type BuildBundleOptions struct {
	OutPath      string
	SHA256Out    string
	MetaOut      string
	SourceCommit string
	Now          func() time.Time
}

// BuildBundleMeta describes catalog-bundle-meta.v1.
type BuildBundleMeta struct {
	SchemaVersion         int    `json:"schema_version"`
	Definition            string `json:"definition"`
	SHA256                string `json:"sha256"`
	Bytes                 int    `json:"bytes"`
	FamilyCount           int    `json:"family_count"`
	EvidenceArtifactCount int    `json:"evidence_artifact_count"`
	GeneratedAt           string `json:"generated_at"`
	SourceCommit          string `json:"source_commit,omitempty"`
}

// BuildBundleResult returns the built bundle bytes, metadata, and written output paths.
type BuildBundleResult struct {
	OutPath   string          `json:"out,omitempty"`
	Raw       []byte          `json:"-"`
	Meta      BuildBundleMeta `json:"meta"`
	SHA256Out string          `json:"sha256_out,omitempty"`
	MetaOut   string          `json:"meta_out,omitempty"`
}

// BuildCatalogBundle validates modelsDir via VerifyModelsDir, builds a deterministic
// 2-space-indented UTF-8 catalog.bundle.json, computes its SHA-256, and writes optional
// bundle, .sha256, and catalog-meta.json outputs.
func BuildCatalogBundle(modelsDir string, opts BuildBundleOptions) (BuildBundleResult, error) {
	dir := strings.TrimSpace(modelsDir)
	if dir == "" {
		dir = FindRepoModelsDir()
	}
	report, err := VerifyModelsDir(dir)
	if err != nil {
		return BuildBundleResult{}, err
	}
	if len(report.Errors) > 0 {
		return BuildBundleResult{}, fmt.Errorf("catalog validation failed:\n%s", strings.Join(report.Errors[:min(len(report.Errors), 20)], "\n"))
	}

	catBytes, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return BuildBundleResult{}, err
	}
	catDoc, err := decodeJSONObjectUseNumber(catBytes)
	if err != nil {
		return BuildBundleResult{}, fmt.Errorf("parse catalog.json: %w", err)
	}
	evMap, err := readRawEvidenceEntriesMap(filepath.Join(dir, "evidence"))
	if err != nil {
		return BuildBundleResult{}, err
	}
	raw, err := marshalIndentedJSON(struct {
		Catalog  map[string]any   `json:"catalog"`
		Evidence map[string][]any `json:"evidence"`
	}{Catalog: catDoc, Evidence: evMap})
	if err != nil {
		return BuildBundleResult{}, fmt.Errorf("encode catalog bundle: %w", err)
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	meta := BuildBundleMeta{
		SchemaVersion:         1,
		Definition:            BundleMetaDefinition,
		SHA256:                sha256Hex(raw),
		Bytes:                 len(raw),
		FamilyCount:           report.FamilyCount,
		EvidenceArtifactCount: len(evMap),
		GeneratedAt:           nowFn().UTC().Format("2006-01-02T15:04:05.000000+00:00"),
		SourceCommit:          strings.TrimSpace(opts.SourceCommit),
	}
	if opts.OutPath != "" {
		if err := writeFileAtomic(opts.OutPath, raw); err != nil {
			return BuildBundleResult{}, fmt.Errorf("write bundle %s: %w", opts.OutPath, err)
		}
	}
	if opts.SHA256Out != "" {
		outName := cacheBundleName
		if opts.OutPath != "" {
			outName = filepath.Base(opts.OutPath)
		}
		if err := writeFileAtomic(opts.SHA256Out, []byte(fmt.Sprintf("%s  %s\n", meta.SHA256, outName))); err != nil {
			return BuildBundleResult{}, fmt.Errorf("write sha256 %s: %w", opts.SHA256Out, err)
		}
	}
	if opts.MetaOut != "" {
		metaBytes, err := marshalIndentedJSON(meta)
		if err != nil {
			return BuildBundleResult{}, fmt.Errorf("encode meta: %w", err)
		}
		if err := writeFileAtomic(opts.MetaOut, metaBytes); err != nil {
			return BuildBundleResult{}, fmt.Errorf("write meta %s: %w", opts.MetaOut, err)
		}
	}
	return BuildBundleResult{
		OutPath: opts.OutPath, Raw: raw, Meta: meta,
		SHA256Out: opts.SHA256Out, MetaOut: opts.MetaOut,
	}, nil
}

func readRawEvidenceEntriesMap(evidenceDir string) (map[string][]any, error) {
	evMap := map[string][]any{}
	entries, err := os.ReadDir(evidenceDir)
	if err != nil {
		if os.IsNotExist(err) {
			return evMap, nil
		}
		return nil, fmt.Errorf("read evidence dir %s: %w", evidenceDir, err)
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(evidenceDir, ent.Name()))
		if err != nil {
			return nil, fmt.Errorf("read evidence file %s: %w", ent.Name(), err)
		}
		doc, err := decodeJSONObjectUseNumber(raw)
		if err != nil {
			return nil, fmt.Errorf("parse evidence file %s: %w", ent.Name(), err)
		}
		artID := asString(doc["artifact_id"])
		rawList, ok := doc["entries"].([]any)
		if artID == "" || !ok {
			continue
		}
		filtered := make([]any, 0, len(rawList))
		for _, item := range rawList {
			if m, ok := item.(map[string]any); ok {
				filtered = append(filtered, m)
			}
		}
		evMap[artID] = filtered
	}
	return evMap, nil
}
