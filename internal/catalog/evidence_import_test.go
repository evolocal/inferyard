package catalog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func copyRepoCatalogToTemp(t *testing.T, repoModelsDir, dstDir string) string {
	t.Helper()
	modelsDir := filepath.Join(dstDir, "models")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repoModelsDir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelsDir, "catalog.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return modelsDir
}

func stripMeasuredAtFromEvidence(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read evidence %s: %v", path, err)
	}
	doc, err := decodeJSONObjectUseNumber(raw)
	if err != nil {
		t.Fatalf("decode evidence %s: %v", path, err)
	}
	for _, entry := range mapSlice(doc["entries"]) {
		if asString(entry["measured_at"]) == "" {
			t.Fatalf("expected non-empty measured_at in %s", path)
		}
		delete(entry, "measured_at")
	}
	return doc
}

func TestImportEvidenceMatrixSummaryAndCompanion(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()

	// Cross-machine matrix-summary with Windows remote paths + sibling report/studio.json + matrix-plan.json.
	nodeDir := filepath.Join(tmp, "win-node")
	if err := os.MkdirAll(filepath.Join(nodeDir, "report"), 0o755); err != nil {
		t.Fatal(err)
	}
	remoteOK := `D:\inferyard\run1\runs\trial-ok`
	remoteSlow := `D:\inferyard\run1\runs\trial-slow`
	writeTestJSON(t, filepath.Join(nodeDir, "matrix-plan.json"), map[string]any{"reasoning_mode": "on"})
	writeTestJSON(t, filepath.Join(nodeDir, "report", "studio.json"), map[string]any{
		"runs": []any{
			map[string]any{
				"source":       map[string]any{"path": remoteOK},
				"profile":      map[string]any{"engine": map[string]any{"family": "llama-cpp", "backend": "cuda"}},
				"facets":       map[string]any{"bundle_label": "zh-core · 3.1.0"},
				"context_size": 8192,
				"dashboard": map[string]any{
					"latency":                       map[string]any{"p50": 812.346, "p95": nil},
					"throughput":                    map[string]any{"output_tokens_per_second": 70.126},
					"sampled_peak_gpu_memory_bytes": 6 * GiB,
				},
			},
			map[string]any{
				"source":  map[string]any{"path": remoteSlow},
				"profile": map[string]any{"engine": map[string]any{"family": "llama-cpp", "backend": "cuda"}},
				"facets":  map[string]any{"bundle_label": "zh-core · 3.1.0"},
			},
		},
	})

	// Local trial dir with inputs.json (layout_version 2) + events.jsonl scorer_version fallback.
	localRun := filepath.Join(nodeDir, "trials", "t-local")
	if err := os.MkdirAll(localRun, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(localRun, "inputs.json"), map[string]any{
		"layout_version": 2,
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"engine":     map[string]any{"adapter": "prism_llama_server_v1", "backend": "rocm"},
				"generation": map[string]any{"reasoning_mode": "off"},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})
	if err := os.WriteFile(
		filepath.Join(localRun, "events.jsonl"),
		[]byte(`{"event_type":"request_scored","data":{"scorer_version":"phase2.v3"}}`+"\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	summaryPath := filepath.Join(nodeDir, "matrix-summary.json")
	writeTestJSON(t, summaryPath, map[string]any{
		"run_id":        "cross-machine-01",
		"node":          "Win RTX 5090",
		"suite":         "zh-core",
		"studio_report": `D:\inferyard\run1\report\studio.json`,
		"trials": []any{
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done",
				"passed": 96, "total": 120, "decode_tps": 88.456, "peak_rss_bytes": 4 * GiB,
				"below_speed_floor": false, "run_path": remoteOK,
			},
			map[string]any{
				"model": "model-smollm2-135m", "engine": "llama.cpp", "status": "done",
				"passed": 55, "total": 120, "decode_tokens_per_second": 210.2, "peak_mem_bytes": 512 * (1 << 20),
				"run_path": localRun,
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done",
				"passed": 80, "total": 120, "decode_tps": 5.0, "below_speed_floor": true, "run_path": remoteSlow,
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done",
				"passed": nil, "total": 120, "decode_tps": 50.0, "backend": "cuda",
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done",
				"passed": 80, "total": 120, "decode_tps": 55.0,
			},
			map[string]any{
				"model": "model-nonexistent-999b", "engine_family": "llama-cpp", "backend": "cuda", "status": "done",
				"passed": 80, "total": 120, "decode_tps": 55.0,
			},
		},
	})

	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	fixedNow := func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	goRes, err := ImportEvidence(summaryPath, ImportEvidenceOptions{ModelsDir: goModels, Now: fixedNow})
	if err != nil {
		t.Fatalf("ImportEvidence: %v", err)
	}

	wantImported := []string{"model-qwen3-4b-q4km", "model-smollm2-135m"}
	if !reflect.DeepEqual(goRes.Imported, wantImported) {
		t.Fatalf("imported = %v, want %v", goRes.Imported, wantImported)
	}
	if len(goRes.Rejected) != 4 {
		t.Fatalf("expected 4 rejected trials, got %+v", goRes.Rejected)
	}

	qwenDoc := stripMeasuredAtFromEvidence(t, filepath.Join(goModels, "evidence", "model-qwen3-4b-q4km.json"))
	qwenEntries := mapSlice(qwenDoc["entries"])
	if len(qwenEntries) != 1 || asString(qwenEntries[0]["engine"]) != "llama-cpp" || !reflect.DeepEqual(qwenEntries[0]["backends"], []any{"cuda"}) {
		t.Fatalf("unexpected qwen evidence entries: %#v", qwenEntries)
	}
	assertReportMetrics(t, qwenEntries[0], map[string]string{
		"peak_gpu_mem_bytes": "6442450944", "decode_tps": "88.46", "output_tps": "70.13",
		"latency_p50_ms": "812.35", "latency_p95_ms": "", "context_size": "8192",
	})
	smolDoc := stripMeasuredAtFromEvidence(t, filepath.Join(goModels, "evidence", "model-smollm2-135m.json"))
	smolEntries := mapSlice(smolDoc["entries"])
	if len(smolEntries) != 1 || !reflect.DeepEqual(smolEntries[0]["backends"], []any{"hip"}) || asString(smolEntries[0]["scorer_version"]) != "phase2.v3" {
		t.Fatalf("unexpected smollm evidence entries: %#v", smolEntries)
	}
	if smolEntries[0]["reasoning_mode"] != "off" || qwenEntries[0]["reasoning_mode"] != "on" {
		t.Error("actual run settings should take priority over the plan")
	}
	assertReportMetrics(t, smolEntries[0], map[string]string{
		"peak_gpu_mem_bytes": "", "decode_tps": "210.2", "output_tps": "",
		"latency_p50_ms": "", "latency_p95_ms": "", "context_size": "",
	})

	ver, err := VerifyModelsDir(goModels)
	if err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after import failed: err=%v errors=%v", err, ver.Errors)
	}

	// Replace the matching run and keep independent records for each backend and reasoning mode.
	writeTestJSON(t, summaryPath, map[string]any{
		"run_id": "cross-machine-02", "node": "Mac Studio", "suite": "zh-core",
		"trials": []any{
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "backend": "cuda",
				"status": "done", "passed": 100, "total": 120, "decode_tps": 99.5,
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "backend": "metal",
				"status": "done", "passed": 98, "total": 120, "decode_tps": 72.0,
			},
			map[string]any{
				"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "backend": "cuda", "reasoning_mode": "off",
				"status": "done", "passed": 120, "total": 120, "decode_tps": 192.0,
			},
		},
	})
	if _, err := ImportEvidence(summaryPath, ImportEvidenceOptions{ModelsDir: goModels, Now: fixedNow}); err != nil {
		t.Fatalf("second ImportEvidence: %v", err)
	}
	updatedDoc := stripMeasuredAtFromEvidence(t, filepath.Join(goModels, "evidence", "model-qwen3-4b-q4km.json"))
	entries := mapSlice(updatedDoc["entries"])
	if len(entries) != 3 || entries[0]["reasoning_mode"] != "on" || entries[2]["reasoning_mode"] != "off" {
		t.Fatalf("expected the on and off runs to coexist: %+v", entries)
	}
	if p := optInt64(entries[0]["passed"]); p == nil || *p != 100 {
		t.Fatalf("expected updated cuda entry passed=100, got %v", entries[0]["passed"])
	}
}

func TestImportEvidenceStudioReportAndErrors(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()

	studioReport := filepath.Join(tmp, "studio.json")
	writeTestJSON(t, studioReport, map[string]any{
		"kind": "studio-report.v1",
		"runs": []any{
			map[string]any{
				"source": map[string]any{"run_id": "run-studio-01", "path": filepath.Join(tmp, "trials", "t1")},
				"model":  "Qwen3-4B-Q4_K_M.gguf",
				"facets": map[string]any{"bundle_label": "zh-core-v3 · 3.0.0"},
				"profile": map[string]any{
					"title":   "AMD ROCm Node",
					"engine":  map[string]any{"adapter": "llama_cpp_b11146_v1", "backend": "hip"},
					"machine": map[string]any{"cpu": "AMD Ryzen 9"},
				},
				"context_size": 4096,
				"dashboard": map[string]any{
					"categories":                    []any{map[string]any{"id": "coding", "rate": map[string]any{"numerator": 16, "denominator": 20}}},
					"quality":                       map[string]any{"numerator": 96, "denominator": 120, "excluded": 0, "complete": true},
					"throughput":                    map[string]any{"output_tokens_per_second": 112.4, "decode_tokens_per_second": 128.6},
					"latency":                       map[string]any{"p50": 640.5, "p95": 990.25},
					"sampled_peak_rss_bytes":        4 * GiB,
					"sampled_peak_gpu_memory_bytes": nil,
				},
			},
		},
	})

	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	goRes, err := ImportEvidence(studioReport, ImportEvidenceOptions{
		ModelsDir:  goModels,
		ArtifactID: "model-qwen3-4b-q4km",
	})
	if err != nil {
		t.Fatalf("ImportEvidence studio: %v", err)
	}
	if !reflect.DeepEqual(goRes.Imported, []string{"model-qwen3-4b-q4km"}) || len(goRes.Rejected) != 0 {
		t.Fatalf("unexpected studio import result: %+v", goRes)
	}
	goDoc := stripMeasuredAtFromEvidence(t, filepath.Join(goModels, "evidence", "model-qwen3-4b-q4km.json"))
	entries := mapSlice(goDoc["entries"])
	if len(entries) != 1 || asString(entries[0]["engine"]) != "llama-cpp" || !reflect.DeepEqual(entries[0]["backends"], []any{"hip"}) {
		t.Fatalf("unexpected studio evidence entry: %#v", entries)
	}
	assertReportMetrics(t, entries[0], map[string]string{
		"coding_passed": "16", "coding_total": "20",
		"peak_gpu_mem_bytes": "", "decode_tps": "128.6", "output_tps": "112.4",
		"latency_p50_ms": "640.5", "latency_p95_ms": "990.25", "context_size": "4096",
	})
	if ver, err := VerifyModelsDir(goModels); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir studio import: err=%v errors=%v", err, ver.Errors)
	}

	// Missing reportPath returns ContractError("report", ...).
	_, err = ImportEvidence("", ImportEvidenceOptions{ModelsDir: goModels})
	var ce *evidence.ContractError
	if !errors.As(err, &ce) || ce.Field != "report" || !strings.Contains(ce.Reason, "--report") {
		t.Fatalf("expected ContractError(report), got %v", err)
	}

	// Unrecognized report format returns rejected without crashing.
	badReport := filepath.Join(tmp, "unknown.json")
	writeTestJSON(t, badReport, map[string]any{"hello": "world"})
	badRes, err := ImportEvidence(badReport, ImportEvidenceOptions{ModelsDir: goModels})
	if err != nil {
		t.Fatalf("ImportEvidence unknown format: %v", err)
	}
	if len(badRes.Imported) != 0 || len(badRes.Rejected) != 1 || badRes.Rejected[0].Reason != "unrecognized_report_format" {
		t.Fatalf("unexpected unrecognized format result: %+v", badRes)
	}
}

func writeTestJSON(t *testing.T, dst string, val any) {
	t.Helper()
	raw, err := marshalIndentedJSON(val)
	if err != nil {
		t.Fatalf("marshal %s: %v", dst, err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

// assertReportMetrics checks optional report metrics; an empty want means the key must be absent.
func assertReportMetrics(t *testing.T, entry map[string]any, want map[string]string) {
	t.Helper()
	for key, w := range want {
		v, ok := entry[key]
		if w == "" {
			if ok {
				t.Fatalf("%s must stay absent, got %v in %#v", key, v, entry)
			}
			continue
		}
		if !ok || fmt.Sprint(v) != w {
			t.Fatalf("%s = %v (present=%v), want %s", key, v, ok, w)
		}
	}
}

func TestNormalizeEvidenceEngineKeepsStrataAndPolystrataDistinct(t *testing.T) {
	if got := normalizeEvidenceEngine("strata"); got != "strata" {
		t.Fatalf("normalizeEvidenceEngine(strata) = %q, want strata", got)
	}
	if got := normalizeEvidenceEngine("polystrata"); got != "strata-poly" {
		t.Fatalf("normalizeEvidenceEngine(polystrata) = %q, want strata-poly (must not collapse into strata)", got)
	}
	if got := normalizeEvidenceEngine("strata-poly"); got != "strata-poly" {
		t.Fatalf("normalizeEvidenceEngine(strata-poly) = %q, want strata-poly", got)
	}
	polyVariant := RecommendedVariant{Engine: "strata-poly", Format: "strata_pack"}
	if _, ok := polyVariant.forEngine("strata", HardwareProfile{}); ok {
		t.Fatalf("official strata must not match strata-poly variants")
	}
	if got, ok := polyVariant.forEngine("polystrata", HardwareProfile{}); !ok || got.Engine != "polystrata" {
		t.Fatalf("polystrata should match strata-poly variant, got ok=%v engine=%q", ok, got.Engine)
	}
	pureStrataVariant := RecommendedVariant{Engine: "strata", Format: "strata_pack"}
	if _, ok := pureStrataVariant.forEngine("polystrata", HardwareProfile{}); ok {
		t.Fatalf("polystrata must not claim pure strata variants without PolystrataFamily")
	}
}
