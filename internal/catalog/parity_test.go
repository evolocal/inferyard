package catalog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type catalogCase struct {
	Name         string
	HardwareJSON json.RawMessage
	Options      RecommendOptions
}

func hardwareTestCases() []catalogCase {
	return []catalogCase{
		{
			Name: "apple_m3_max_64gb",
			HardwareJSON: json.RawMessage(`{
				"platform":"Darwin","architecture":"arm64","os_version":"15.4","apple_silicon":true,
				"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,
				"models_disk_free_bytes":549755813888,
				"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}
			}`),
		},
		{
			Name: "apple_m2_16gb",
			HardwareJSON: json.RawMessage(`{
				"platform":"Darwin","architecture":"arm64","os_version":"15.2","apple_silicon":true,
				"memory_total_bytes":17179869184,"memory_available_bytes":11811160064,
				"models_disk_free_bytes":107374182400,
				"gpu":{"devices":[{"vendor":"Apple","name":"Apple M2","metal_supported":true}]}
			}`),
		},
		{
			Name: "linux_rtx4090_24gb_64gb_ram",
			HardwareJSON: json.RawMessage(`{
				"platform":"Linux","architecture":"amd64",
				"memory_total_bytes":68719476736,"memory_available_bytes":55834574848,
				"disk_free_bytes":1099511627776,
				"gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 4090","memory_total_bytes":25769803776,"compute_capability":"8.9"}]}
			}`),
		},
		{
			Name: "windows_rtx3060_12gb_32gb_ram",
			HardwareJSON: json.RawMessage(`{
				"platform":"Windows","architecture":"amd64",
				"memory_total_bytes":34359738368,"memory_available_bytes":25769803776,
				"models_disk_free_bytes":536870912000,
				"gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 3060","memory_total_bytes":12884901888,"compute_capability":"8.6"}]}
			}`),
		},
		{
			Name: "linux_amd_radeon_16gb",
			HardwareJSON: json.RawMessage(`{
				"platform":"Linux","architecture":"amd64",
				"memory_total_bytes":68719476736,"memory_available_bytes":53687091200,
				"disk_free_bytes":549755813888,
				"gpu":{"devices":[{"vendor":"AMD","name":"AMD Radeon RX 7800 XT","memory_total_bytes":17179869184,"arch_family":"gfx1101"}]}
			}`),
		},
		{
			Name: "linux_cpu_only_32gb",
			HardwareJSON: json.RawMessage(`{
				"platform":"Linux","architecture":"amd64",
				"memory_total_bytes":34359738368,"memory_available_bytes":27917287424,
				"disk_free_bytes":214748364800,
				"gpu":{"devices":[]}
			}`),
		},
		{
			Name: "linux_rtx4090_fast_compatible_filter",
			HardwareJSON: json.RawMessage(`{
				"hardware":{
					"platform":"Linux","architecture":"amd64",
					"memory_total_bytes":68719476736,"disk_free_bytes":214748364800,
					"gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 4090","memory_total_bytes":25769803776,"compute_capability":"8.9"}]}
				}
			}`),
			Options: RecommendOptions{Intent: "fast", Curation: "verified", OnlyCompatible: true},
		},
		{
			Name: "windows_low_disk_and_old_nvidia_fallback",
			HardwareJSON: json.RawMessage(`{
				"platform":"Windows","architecture":"amd64",
				"memory_total_bytes":68719476736,"disk_free_bytes":10737418240,
				"gpu":{"devices":[{"vendor":"NVIDIA","name":"GTX 1080 Ti","memory_total_bytes":11811160064,"compute_capability":"6.1"}]}
			}`),
		},
		{
			Name: "apple_m3_max_64gb_mlx_filter",
			HardwareJSON: json.RawMessage(`{
				"platform":"Darwin","architecture":"arm64","os_version":"15.4","apple_silicon":true,
				"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,
				"models_disk_free_bytes":549755813888,
				"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}
			}`),
			Options: RecommendOptions{Engine: "mlx-lm", OnlyCompatible: true},
		},
	}
}

func TestRecommendationHardwareMatrix(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	for _, tc := range hardwareTestCases() {
		t.Run(tc.Name, func(t *testing.T) {
			got, err := BuildRecommendationSnapshot(modelsDir, tc.HardwareJSON, tc.Options)
			if err != nil {
				t.Fatalf("BuildRecommendationSnapshot(%s): %v", tc.Name, err)
			}
			if tc.Name == "linux_rtx4090_fast_compatible_filter" {
				if got.Stats.ArtifactCount == 0 || got.Stats.FamilyCount != 0 || got.Spotlight.Primary != nil {
					t.Fatalf("off-only CUDA results passed the verified filter: %+v", got.Stats)
				}
				return
			}
			if got.Stats.FamilyCount == 0 || got.Stats.ArtifactCount == 0 {
				t.Fatalf("[%s] expected non-zero catalog stats: %+v", tc.Name, got.Stats)
			}
			for _, fam := range got.Families {
				if tc.Options.OnlyCompatible && fam.BestVariant.Fit.Level == FitIncompatible {
					t.Errorf("[%s] incompatible family %s returned with OnlyCompatible=true", tc.Name, fam.ID)
				}
				if tc.Options.Curation == "verified" && fam.CurationTier != "verified" {
					t.Errorf("[%s] family %s has curation_tier=%q, want verified", tc.Name, fam.ID, fam.CurationTier)
				}
				if tc.Options.Engine != "" && fam.BestVariant.Engine != tc.Options.Engine {
					t.Errorf("[%s] family %s engine=%q, want %q", tc.Name, fam.ID, fam.BestVariant.Engine, tc.Options.Engine)
				}
			}
			if tc.Name == "apple_m3_max_64gb_mlx_filter" && len(got.Families) == 0 {
				t.Errorf("[%s] expected at least one compatible mlx-lm recommendation on 64GB M3 Max", tc.Name)
			}
		})
	}
}

func TestVerifyPendingAndBuildBundle(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}

	t.Run("verify repo models dir cleanly", func(t *testing.T) {
		got, err := VerifyModelsDir(modelsDir)
		if err != nil {
			t.Fatalf("VerifyModelsDir: %v", err)
		}
		if len(got.Errors) != 0 || got.FamilyCount == 0 {
			t.Fatalf("unexpected verify report: %+v", got)
		}
	})

	t.Run("pending across platforms and suites", func(t *testing.T) {
		allCore, err := ListPending(modelsDir, "", "zh-core")
		if err != nil {
			t.Fatalf("ListPending(all, zh-core): %v", err)
		}
		if allCore.Count != len(allCore.Pending) || allCore.Suite != "zh-core" {
			t.Fatalf("inconsistent pending report: %+v", allCore)
		}
		for _, tc := range []struct {
			platform string
			suite    string
		}{
			{"Darwin", "zh-core"},
			{"Windows", "zh-core"},
			{"Linux", "zh-core"},
			{"Windows", "zh-smoke"},
		} {
			got, err := ListPending(modelsDir, tc.platform, tc.suite)
			if err != nil {
				t.Fatalf("ListPending(%q, %q): %v", tc.platform, tc.suite, err)
			}
			if got.Count != len(got.Pending) || got.Suite != tc.suite {
				t.Fatalf("pending(%q,%q) mismatch: %+v", tc.platform, tc.suite, got)
			}
		}
	})

	t.Run("build_catalog_bundle deterministic JSON and SHA-256", func(t *testing.T) {
		tmp := t.TempDir()
		goOut := filepath.Join(tmp, "catalog.bundle.json")
		goSHA := filepath.Join(tmp, "catalog.bundle.json.sha256")
		goMeta := filepath.Join(tmp, "catalog-meta.json")
		res, err := BuildCatalogBundle(modelsDir, BuildBundleOptions{
			OutPath: goOut, SHA256Out: goSHA, MetaOut: goMeta, SourceCommit: "abc1234",
		})
		if err != nil {
			t.Fatalf("BuildCatalogBundle: %v", err)
		}
		raw, err := os.ReadFile(goOut)
		if err != nil {
			t.Fatal(err)
		}
		wantSHA := sha256Hex(raw)
		if res.Meta.SHA256 != wantSHA || res.Meta.SourceCommit != "abc1234" {
			t.Fatalf("unexpected meta: %+v (want sha=%s)", res.Meta, wantSHA)
		}
		shaText := strings.TrimSpace(string(mustReadFile(t, goSHA)))
		if !strings.HasPrefix(shaText, wantSHA+"  ") {
			t.Fatalf("unexpected .sha256 content: %q", shaText)
		}
		var metaDoc BuildBundleMeta
		if err := json.Unmarshal(mustReadFile(t, goMeta), &metaDoc); err != nil {
			t.Fatal(err)
		}
		if metaDoc.SHA256 != wantSHA || metaDoc.SourceCommit != "abc1234" || metaDoc.Bytes != len(raw) {
			t.Fatalf("meta file mismatch: %+v", metaDoc)
		}
		// Second build is byte-identical.
		out2 := filepath.Join(tmp, "catalog2.bundle.json")
		if _, err := BuildCatalogBundle(modelsDir, BuildBundleOptions{OutPath: out2, SourceCommit: "abc1234"}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, mustReadFile(t, out2)) {
			t.Fatal("BuildCatalogBundle output is not deterministic")
		}
	})
}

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
