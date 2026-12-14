package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateCatalogRawNegativeCases(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	baseBytes := mustReadFile(t, filepath.Join(modelsDir, "catalog.json"))
	cloneCatalog := func(t *testing.T) map[string]any {
		t.Helper()
		doc, err := decodeRawJSONObject(baseBytes, "catalog.json")
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	findFirstHFArtifact := func(doc map[string]any) map[string]any {
		for _, fam := range mapSlice(doc["models"]) {
			for _, art := range mapSlice(fam["artifacts"]) {
				if hf := asMap(asMap(art["sources"])["hf"]); len(hf) > 0 {
					return art
				}
			}
		}
		t.Fatal("no hf artifact found in catalog")
		return nil
	}

	t.Run("derived fields stripped cleanly", func(t *testing.T) {
		doc := cloneCatalog(t)
		doc["_source_kind"] = "bundled"
		fam := doc["models"].([]any)[0].(map[string]any)
		fam["curation_tier"] = "verified"
		art := fam["artifacts"].([]any)[0].(map[string]any)
		art["curation_tier"] = "verified"
		art["evidence"] = []any{}
		if errs := ValidateCatalogRaw(doc, nil); len(errs) != 0 {
			t.Fatalf("expected derived fields to strip cleanly, got %v", errs)
		}
	})

	t.Run("bad revision rejected", func(t *testing.T) {
		doc := cloneCatalog(t)
		art := findFirstHFArtifact(doc)
		art["sources"].(map[string]any)["hf"].(map[string]any)["revision"] = "main"
		errs := ValidateCatalogRaw(doc, nil)
		assertContainsError(t, errs, "revision must be 40-char lowercase hex")
	})

	t.Run("untrusted host rejected", func(t *testing.T) {
		doc := cloneCatalog(t)
		art := findFirstHFArtifact(doc)
		art["sources"].(map[string]any)["hf"].(map[string]any)["repo"] = "https://evil.example/org/model"
		errs := ValidateCatalogRaw(doc, nil)
		assertContainsError(t, errs, "untrusted host")
	})

	t.Run("duplicate family id rejected", func(t *testing.T) {
		doc := cloneCatalog(t)
		models := doc["models"].([]any)
		dup := mustCloneMap(t, models[0].(map[string]any))
		dup["artifacts"].([]any)[0].(map[string]any)["id"] = "unique-art-for-dup-fam"
		doc["models"] = append(models, dup)
		errs := ValidateCatalogRaw(doc, nil)
		assertContainsError(t, errs, "duplicate family id:")
	})

	t.Run("duplicate artifact id rejected", func(t *testing.T) {
		doc := cloneCatalog(t)
		fam := doc["models"].([]any)[0].(map[string]any)
		arts := fam["artifacts"].([]any)
		fam["artifacts"] = append(arts, mustCloneMap(t, arts[0].(map[string]any)))
		errs := ValidateCatalogRaw(doc, nil)
		assertContainsError(t, errs, "duplicate artifact id:")
	})

	t.Run("bad evidence schema and stale inferyard_version rejected", func(t *testing.T) {
		doc := cloneCatalog(t)
		artID := doc["models"].([]any)[0].(map[string]any)["artifacts"].([]any)[0].(map[string]any)["id"].(string)
		badEv := map[string]map[string]any{
			artID: {
				"schema_version": 1,
				"definition":     "model-evidence.v1",
				"artifact_id":    artID,
				"entries": []any{
					map[string]any{
						"engine": "invalid-engine", "backends": []any{"cuda"},
						"suite": "zh-core", "bundle_version": "3.1.0", "scorer_version": "phase2.v3",
						"passed": 10, "total": 10, "pass_rate": 1.5,
						"speed_tps": 10.0, "speed_metric": "decode_tps",
						"peak_mem_bytes": 1024, "hardware_label": "GPU",
						"inferyard_version": "0.0.44",
					},
				},
			},
			"unknown-artifact-id": {
				"schema_version": 1, "definition": "model-evidence.v1",
				"artifact_id": "unknown-artifact-id", "entries": []any{},
			},
		}
		errs := ValidateCatalogRaw(doc, badEv)
		assertContainsError(t, errs, "evidence references unknown artifact_id: unknown-artifact-id")
		assertContainsError(t, errs, "legacy inferyard_version field not allowed")
		assertContainsError(t, errs, "schema error")
	})

	t.Run("BuildCatalogBundle refuses invalid models dir", func(t *testing.T) {
		badDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(badDir, "catalog.json"), []byte(`{"schema_version":1,"definition":"model-catalog.v1","models":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := BuildCatalogBundle(badDir, BuildBundleOptions{}); err == nil {
			t.Fatal("expected BuildCatalogBundle to reject empty models catalog")
		}
	})
}

func assertContainsError(t *testing.T, errs []string, substr string) {
	t.Helper()
	for _, e := range errs {
		if strings.Contains(e, substr) {
			return
		}
	}
	t.Fatalf("expected error containing %q, got %v", substr, errs)
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustCloneMap(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	doc, err := decodeRawJSONObject(mustMarshal(t, m), "clone")
	if err != nil {
		t.Fatal(err)
	}
	return doc
}
