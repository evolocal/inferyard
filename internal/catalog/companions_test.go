package catalog

import (
	"strings"
	"testing"
)

func sampleCatalogWithCompanion(comp map[string]any) map[string]any {
	rev := strings.Repeat("a", 40)
	art := map[string]any{
		"id":             "model-demo-ple",
		"title":          map[string]any{"en": "Demo", "zh-Hans": "示例"},
		"summary":        map[string]any{"en": "Demo", "zh-Hans": "示例"},
		"format":         "gguf",
		"quantization":   "Q4_K_M",
		"publisher":      "demo",
		"platform":       "any",
		"download_bytes": 2048,
		"sources": map[string]any{
			"hf": map[string]any{"repo": "demo/model", "revision": rev, "path": "Demo-Q4_K_M.gguf"},
		},
		"profiles": []any{
			map[string]any{
				"engine":              "llama-cpp",
				"min_ram_bytes":       1024,
				"min_disk_bytes":      2048,
				"estimated_mem_bytes": 1024,
				"recommended_context": 8192,
				"quality_rank":        50,
			},
		},
	}
	if comp != nil {
		art["companion_files"] = []any{comp}
	}
	return map[string]any{
		"schema_version": 1,
		"definition":     "model-catalog.v1",
		"models": []any{
			map[string]any{
				"id":            "demo-family",
				"title":         "Demo",
				"publisher":     "demo",
				"architecture":  "qwen4exp",
				"params":        "35B-A3B",
				"max_context":   131072,
				"intents":       []any{"coding"},
				"capabilities":  []any{"moe"},
				"featured_rank": 10,
				"status":        "active",
				"summary":       map[string]any{"en": "Demo", "zh-Hans": "示例"},
				"artifacts":     []any{art},
			},
		},
	}
}

func TestValidateCatalogCompanionFiles(t *testing.T) {
	rev := strings.Repeat("b", 40)
	sha := strings.Repeat("c", 64)
	validComp := map[string]any{
		"role":     "ple",
		"filename": "Demo-PLE-Q8_0.gguf",
		"bytes":    1024,
		"sha256":   sha,
		"sources": map[string]any{
			"hf": map[string]any{"repo": "demo/ple", "revision": rev, "path": "ngram/Demo-PLE-Q8_0.gguf"},
		},
	}
	if errs := ValidateCatalogRaw(sampleCatalogWithCompanion(validComp), nil); len(errs) != 0 {
		t.Fatalf("expected valid companion catalog, got errs: %v", errs)
	}

	// Missing both hf and modelscope sources must fail.
	noSrc := map[string]any{"role": "ple", "filename": "Demo-PLE.gguf", "sources": map[string]any{}}
	if errs := ValidateCatalogRaw(sampleCatalogWithCompanion(noSrc), nil); len(errs) == 0 {
		t.Fatal("expected error for companion without sources")
	}

	// Path traversal filename must fail.
	badName := map[string]any{
		"role":     "ple",
		"filename": "../escape.gguf",
		"sources":  map[string]any{"hf": map[string]any{"repo": "demo/ple", "revision": rev, "path": "ple.gguf"}},
	}
	if errs := ValidateCatalogRaw(sampleCatalogWithCompanion(badName), nil); len(errs) == 0 {
		t.Fatal("expected error for path-traversal companion filename")
	}

	// Filename colliding with primary artifact must fail.
	collide := map[string]any{
		"role":     "ple",
		"filename": "Demo-Q4_K_M.gguf",
		"sources":  map[string]any{"hf": map[string]any{"repo": "demo/ple", "revision": rev, "path": "ple.gguf"}},
	}
	if errs := ValidateCatalogRaw(sampleCatalogWithCompanion(collide), nil); len(errs) == 0 {
		t.Fatal("expected error for companion colliding with primary filename")
	}
}

func TestFindArtifactByIDOrURLAndCompanionHelpers(t *testing.T) {
	rev1 := strings.Repeat("a", 40)
	rev2 := strings.Repeat("b", 40)
	doc := &RawCatalog{
		Models: []RawModel{{
			ID: "fam",
			Artifacts: []RawArtifact{{
				ID:     "model-demo-ple",
				Format: "gguf",
				Sources: RawSources{
					HF:         &RawSource{Repo: "org/repo", Revision: rev1, Path: "Main.gguf"},
					ModelScope: &RawSource{Repo: "org/repo", Revision: rev2, Path: "Main.gguf"},
				},
				CompanionFiles: []RawCompanionFile{{
					Role: "ple",
					Sources: RawCompanionSources{
						HF: &RawSource{Repo: "org/ple", Revision: rev1, Path: "ngram/PLE.gguf"},
					},
				}},
			}},
		}},
	}
	if art, ok := FindArtifactByIDOrURL(doc, "model-demo-ple"); !ok || art.ID != "model-demo-ple" {
		t.Fatalf("FindArtifactByIDOrURL by ID failed: ok=%v art=%+v", ok, art)
	}
	msURL := "https://modelscope.cn/org/repo/blob/" + rev2 + "/Main.gguf"
	if art, ok := FindArtifactByIDOrURL(doc, msURL); !ok || art.ID != "model-demo-ple" {
		t.Fatalf("FindArtifactByIDOrURL by ModelScope URL failed: ok=%v art=%+v", ok, art)
	}
	comp := doc.Models[0].Artifacts[0].CompanionFiles[0]
	if got := CompanionFilename(comp); got != "PLE.gguf" {
		t.Fatalf("CompanionFilename = %q, want PLE.gguf", got)
	}
	hfURL, msCompURL := CompanionURLs(comp)
	if hfURL != "https://huggingface.co/org/ple/blob/"+rev1+"/ngram/PLE.gguf" || msCompURL != "" {
		t.Fatalf("CompanionURLs = (%q, %q)", hfURL, msCompURL)
	}
}
