package catalog

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCategoryScoresSchemaAndSemanticValidation(t *testing.T) {
	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	makeEntry := func(cats any) map[string]any {
		entry := map[string]any{
			"engine": "llama-cpp", "backends": []string{"metal"},
			"suite": "zh-os-ops", "bundle_version": "1.0.0", "scorer_version": "phase2.v3",
			"passed": 23, "total": 30, "pass_rate": 0.7667,
			"speed_tps": 66.98, "speed_metric": "decode_tps",
			"peak_mem_bytes": 1024, "hardware_label": "Apple M5 Pro 64GB",
		}
		if cats != nil {
			entry["category_scores"] = cats
		}
		return entry
	}
	parse := func(cats any) ([]RawEvidence, error) {
		raw, err := json.Marshal(map[string]any{
			"catalog":  catDoc,
			"evidence": map[string]any{artID: []any{makeEntry(cats)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, evMap, err := ParseBundle(raw)
		return evMap[artID], err
	}

	validCats := map[string]any{
		"os_windows": map[string]any{"passed": 6, "total": 10, "pass_rate": 0.6},
		"os_linux":   map[string]any{"passed": 8, "total": 10, "pass_rate": 0.8},
		"os_macos":   map[string]any{"passed": 9, "total": 10, "pass_rate": 0.9},
	}
	evs, err := parse(validCats)
	if err != nil || len(evs) != 1 {
		t.Fatalf("expected valid category_scores accepted, got evs=%+v err=%v", evs, err)
	}
	want := map[string]CategoryScore{
		"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
		"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
		"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
	}
	if !reflect.DeepEqual(evs[0].CategoryScores, want) {
		t.Fatalf("decoded category_scores = %+v, want %+v", evs[0].CategoryScores, want)
	}

	tooMany := map[string]any{}
	for i := range 17 {
		tooMany[fmt.Sprintf("cat_%02d", i)] = map[string]any{"passed": 1, "total": 2, "pass_rate": 0.5}
	}
	invalidCases := map[string]any{
		"empty-object":      map[string]any{},
		"invalid-key-upper": map[string]any{"OS_Windows": map[string]any{"passed": 6, "total": 10, "pass_rate": 0.6}},
		"invalid-key-dash":  map[string]any{"os-windows": map[string]any{"passed": 6, "total": 10, "pass_rate": 0.6}},
		"passed-gt-total":   map[string]any{"os_windows": map[string]any{"passed": 11, "total": 10, "pass_rate": 1.0}},
		"total-zero":        map[string]any{"os_windows": map[string]any{"passed": 0, "total": 0, "pass_rate": 0.0}},
		"rate-gt-one":       map[string]any{"os_windows": map[string]any{"passed": 6, "total": 10, "pass_rate": 1.2}},
		"extra-inner-field": map[string]any{"os_windows": map[string]any{"passed": 6, "total": 10, "pass_rate": 0.6, "extra": 1}},
		"too-many-keys":     tooMany,
	}
	for name, bad := range invalidCases {
		t.Run(name, func(t *testing.T) {
			if _, err := parse(bad); err == nil {
				t.Fatalf("expected ParseBundle to reject invalid category_scores case %s", name)
			}
		})
	}
}

func TestImportEvidenceExtractsCategoryScoresForStudioAndMatrix(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	fixedNow := func() time.Time { return time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) }

	// 1. Studio report with zh-os-ops three-OS categories (and one invalid category ignored).
	studioPath := filepath.Join(tmp, "studio-os-ops.json")
	writeTestJSON(t, studioPath, map[string]any{
		"kind": "studio-report.v1",
		"runs": []any{
			map[string]any{
				"source": map[string]any{"run_id": "run-os-ops-1", "path": filepath.Join(tmp, "r1")},
				"model":  "Qwen4-Fable5.gguf",
				"facets": map[string]any{"bundle_label": "zh-os-ops · 1.0.0", "reasoning_mode": "on"},
				"profile": map[string]any{
					"title":   "Apple M5 Pro 64GB",
					"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
					"machine": map[string]any{"cpu": "Apple M5 Pro"},
				},
				"dashboard": map[string]any{
					"quality":                map[string]any{"numerator": 23, "denominator": 30, "excluded": 0, "complete": true},
					"throughput":             map[string]any{"decode_tokens_per_second": 66.98, "output_tokens_per_second": 56.56},
					"sampled_peak_rss_bytes": 35880370176,
					"categories": []any{
						map[string]any{"id": "os_windows", "rate": map[string]any{"numerator": 6, "denominator": 10}},
						map[string]any{"id": "os_linux", "rate": map[string]any{"numerator": 8, "denominator": 10}},
						map[string]any{"id": "os_macos", "rate": map[string]any{"numerator": 9, "denominator": 10}},
						map[string]any{"id": "Invalid-Key", "rate": map[string]any{"numerator": 1, "denominator": 2}},
					},
				},
			},
		},
	})
	res, err := ImportEvidence(studioPath, ImportEvidenceOptions{
		ModelsDir:  goModels,
		ArtifactID: "model-qwen3-4b-q4km",
		Now:        fixedNow,
	})
	if err != nil || len(res.Imported) != 1 || len(res.Rejected) != 0 {
		t.Fatalf("ImportEvidence studio os-ops failed: res=%+v err=%v", res, err)
	}

	// 2. Matrix summary + companion studio.json extracting category_scores.
	matrixDir := filepath.Join(tmp, "matrix")
	if err := os.MkdirAll(filepath.Join(matrixDir, "report"), 0o755); err != nil {
		t.Fatal(err)
	}
	trialRunPath := filepath.Join(matrixDir, "runs", "trial-os-ops")
	writeTestJSON(t, filepath.Join(matrixDir, "report", "studio.json"), map[string]any{
		"runs": []any{
			map[string]any{
				"source":  map[string]any{"path": trialRunPath},
				"profile": map[string]any{"engine": map[string]any{"family": "llama-cpp", "backend": "cuda"}},
				"facets":  map[string]any{"bundle_label": "zh-os-ops · 1.0.0"},
				"dashboard": map[string]any{
					"categories": []any{
						map[string]any{"id": "os_windows", "rate": map[string]any{"numerator": 7, "denominator": 10}},
						map[string]any{"id": "os_linux", "rate": map[string]any{"numerator": 2, "denominator": 3}},
					},
				},
			},
		},
	})
	summaryPath := filepath.Join(matrixDir, "matrix-summary.json")
	writeTestJSON(t, summaryPath, map[string]any{
		"run_id":        "matrix-os-ops-01",
		"node":          "RTX 5090",
		"suite":         "zh-os-ops",
		"studio_report": filepath.Join(matrixDir, "report", "studio.json"),
		"trials": []any{
			map[string]any{
				"model": "model-smollm2-135m", "engine_family": "llama-cpp", "backend": "cuda",
				"status": "done", "passed": 9, "total": 13, "decode_tps": 91.2,
				"peak_rss_bytes": 2 * GiB, "run_path": trialRunPath,
			},
		},
	})
	if mRes, err := ImportEvidence(summaryPath, ImportEvidenceOptions{ModelsDir: goModels, Now: fixedNow}); err != nil || len(mRes.Imported) != 1 {
		t.Fatalf("ImportEvidence matrix os-ops failed: res=%+v err=%v", mRes, err)
	}

	ver, err := VerifyModelsDir(goModels)
	if err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after os-ops imports: err=%v errors=%v", err, ver.Errors)
	}
	_, evMap, err := LoadFromDir(goModels)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	qwenCS := evMap["model-qwen3-4b-q4km"][0].CategoryScores
	if len(qwenCS) != 3 || qwenCS["os_windows"].Passed != 6 || qwenCS["os_linux"].Passed != 8 || qwenCS["os_macos"].Passed != 9 {
		t.Fatalf("unexpected studio imported category_scores: %+v", qwenCS)
	}
	smolCS := evMap["model-smollm2-135m"][0].CategoryScores
	if len(smolCS) != 2 || smolCS["os_windows"].PassRate != 0.7 || math.Abs(smolCS["os_linux"].PassRate-0.6667) > 1e-9 {
		t.Fatalf("unexpected matrix imported category_scores: %+v", smolCS)
	}
}

func TestBuildBundlePreservesRepoBackfilledOSOpsCategoryScores(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	built, err := BuildCatalogBundle(repoModelsDir, BuildBundleOptions{})
	if err != nil {
		t.Fatalf("BuildCatalogBundle: %v", err)
	}
	_, evMap, err := ParseBundle(built.Raw)
	if err != nil {
		t.Fatalf("ParseBundle(built.Raw): %v", err)
	}
	entries := evMap["model-qwen4-35b-a3b-fable5-coding-q4km"]
	var found *RawEvidence
	for i := range entries {
		if entries[i].Suite == "zh-os-ops" {
			found = &entries[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("missing zh-os-ops evidence entry for model-qwen4-35b-a3b-fable5-coding-q4km")
	}
	want := map[string]CategoryScore{
		"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
		"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
		"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
	}
	if !reflect.DeepEqual(found.CategoryScores, want) {
		t.Fatalf("round-tripped bundle category_scores = %+v, want %+v", found.CategoryScores, want)
	}
}
