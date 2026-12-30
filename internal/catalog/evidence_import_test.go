package catalog

import (
	"encoding/json"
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

func writeTestJSON(t *testing.T, dst string, val any) {
	t.Helper()
	raw, err := marshalIndentedJSON(val)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertReportMetrics(t *testing.T, entry map[string]any, want map[string]string) {
	t.Helper()
	for key, w := range want {
		v, ok := entry[key]
		if w == "" {
			if ok {
				t.Fatalf("%s must stay absent, got %v", key, v)
			}
			continue
		}
		if !ok || fmt.Sprint(v) != w {
			t.Fatalf("%s = %v (present=%v), want %s", key, v, ok, w)
		}
	}
}

func TestImportEvidenceMatrixStudioAndCategoryScores(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	nodeDir := filepath.Join(tmp, "win-node")
	_ = os.MkdirAll(filepath.Join(nodeDir, "report"), 0o755)
	remoteOK := `D:\inferyard\run1\runs\trial-ok`
	writeTestJSON(t, filepath.Join(nodeDir, "matrix-plan.json"), map[string]any{"reasoning_mode": "on"})
	writeTestJSON(t, filepath.Join(nodeDir, "report", "studio.json"), map[string]any{
		"runs": []any{map[string]any{
			"source": map[string]any{"path": remoteOK}, "context_size": 8192,
			"profile": map[string]any{"engine": map[string]any{"family": "llama-cpp", "backend": "cuda"}},
			"facets":  map[string]any{"bundle_label": "zh-core · 3.1.0"},
			"dashboard": map[string]any{
				"latency": map[string]any{"p50": 812.346}, "throughput": map[string]any{"output_tokens_per_second": 70.126},
				"sampled_peak_gpu_memory_bytes": 6 * GiB,
				"categories": []any{
					map[string]any{"id": "os_windows", "rate": map[string]any{"numerator": 7, "denominator": 10}},
					map[string]any{"id": "Invalid-Key", "rate": map[string]any{"numerator": 1, "denominator": 2}},
				},
			},
		}},
	})

	localRun := filepath.Join(nodeDir, "trials", "t-local")
	_ = os.MkdirAll(localRun, 0o755)
	writeTestJSON(t, filepath.Join(localRun, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"engine":     map[string]any{"adapter": "prism_llama_server_v1", "backend": "rocm"},
				"generation": map[string]any{"reasoning_mode": "off"},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})
	_ = os.WriteFile(filepath.Join(localRun, "events.jsonl"), []byte(`{"event_type":"request_scored","data":{"scorer_version":"phase2.v3"}}`+"\n"), 0o644)

	summaryPath := filepath.Join(nodeDir, "matrix-summary.json")
	writeTestJSON(t, summaryPath, map[string]any{
		"run_id": "cm-01", "node": "Win RTX 5090", "suite": "zh-core",
		"studio_report": `D:\inferyard\run1\report\studio.json`,
		"trials": []any{
			map[string]any{"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done", "passed": 96, "total": 120, "decode_tps": 88.456, "peak_rss_bytes": 4 * GiB, "run_path": remoteOK},
			map[string]any{"model": "model-smollm2-135m", "engine": "llama.cpp", "status": "done", "passed": 55, "total": 120, "decode_tokens_per_second": 210.2, "peak_mem_bytes": 512 * (1 << 20), "run_path": localRun},
			map[string]any{"model": "model-qwen3-4b-q4km", "engine_family": "llama-cpp", "status": "done", "passed": 80, "total": 120, "decode_tps": 5.0, "below_speed_floor": true},
			map[string]any{"model": "model-nonexistent-999b", "engine_family": "llama-cpp", "backend": "cuda", "status": "done", "passed": 80, "total": 120, "decode_tps": 55.0},
		},
	})

	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	fixedNow := func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	res, err := ImportEvidence(summaryPath, ImportEvidenceOptions{ModelsDir: goModels, Now: fixedNow})
	if err != nil || !reflect.DeepEqual(res.Imported, []string{"model-qwen3-4b-q4km", "model-smollm2-135m"}) || len(res.Rejected) != 2 {
		t.Fatalf("ImportEvidence matrix: res=%+v err=%v", res, err)
	}
	rawQwen, _ := os.ReadFile(filepath.Join(goModels, "evidence", "model-qwen3-4b-q4km.json"))
	qwenDoc, _ := decodeJSONObjectUseNumber(rawQwen)
	qwenEntry := mapSlice(qwenDoc["entries"])[0]
	assertReportMetrics(t, qwenEntry, map[string]string{
		"peak_gpu_mem_bytes": "6442450944", "decode_tps": "88.46", "output_tps": "70.13",
		"latency_p50_ms": "812.35", "latency_p95_ms": "", "context_size": "8192", "reasoning_mode": "on",
	})
	if cats := asMap(qwenEntry["category_scores"]); len(cats) != 1 || cats["os_windows"] == nil {
		t.Fatalf("unexpected category_scores: %#v", cats)
	}

	studioPath := filepath.Join(tmp, "studio.json")
	writeTestJSON(t, studioPath, map[string]any{
		"runs": []any{map[string]any{
			"source": map[string]any{"run_id": "studio-01", "path": filepath.Join(tmp, "missing")},
			"model":  "Qwen3-4B.gguf", "context_size": 4096,
			"facets":  map[string]any{"bundle_label": "zh-core-v3 · 3.0.0"},
			"profile": map[string]any{"title": "AMD Node", "engine": map[string]any{"adapter": "llama_cpp_b11146_v1", "backend": "hip"}},
			"dashboard": map[string]any{
				"categories":             []any{map[string]any{"id": "coding", "rate": map[string]any{"numerator": 16, "denominator": 20}}},
				"quality":                map[string]any{"numerator": 96, "denominator": 120, "complete": true},
				"throughput":             map[string]any{"output_tokens_per_second": 112.4, "decode_tokens_per_second": 128.6},
				"latency":                map[string]any{"p50": 640.5, "p95": 990.25},
				"sampled_peak_rss_bytes": 4 * GiB,
			},
		}},
	})
	if sRes, err := ImportEvidence(studioPath, ImportEvidenceOptions{ModelsDir: goModels, ArtifactID: "model-qwen3-4b-q4km", Now: fixedNow}); err != nil || len(sRes.Imported) != 1 {
		t.Fatalf("ImportEvidence studio: res=%+v err=%v", sRes, err)
	}
	if ver, err := VerifyModelsDir(goModels); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after imports: err=%v errors=%v", err, ver.Errors)
	}

	var ce *evidence.ContractError
	if _, err := ImportEvidence("", ImportEvidenceOptions{ModelsDir: goModels}); !errors.As(err, &ce) || ce.Field != "report" {
		t.Fatalf("expected ContractError(report), got %v", err)
	}
}

func TestImportEvidenceSplashStudioRun(t *testing.T) {
	repoModelsDir := FindRepoModelsDir()
	if repoModelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestJSON(t, filepath.Join(runDir, "inputs.json"), map[string]any{
		"documents": map[string]any{
			"config": map[string]any{"payload": map[string]any{
				"engine":     map[string]any{"adapter": "local_openai_v1", "backend": "metal", "family": "splash"},
				"generation": map[string]any{"reasoning_mode": "on"},
				"conditions": map[string]any{"context_size": 8192},
			}},
			"bundle": map[string]any{"payload": map[string]any{"bundle_id": "zh-core-v3", "version": "3.1.0"}},
		},
	})
	studioPath := filepath.Join(tmp, "studio.json")
	writeTestJSON(t, studioPath, map[string]any{
		"runs": []any{map[string]any{
			"source":       map[string]any{"run_id": "splash-run-01", "path": runDir},
			"model":        "Qwen4-35B-A3B",
			"context_size": 8192,
			"facets":       map[string]any{"bundle_label": "zh-core-v3 · 3.1.0"},
			"profile": map[string]any{
				"title":  "Qwen4-35B-A3B",
				"engine": map[string]any{"family": "splash", "adapter": "local_openai_v1", "backend": "metal"},
			},
			"dashboard": map[string]any{
				"quality":                map[string]any{"numerator": 118, "denominator": 120, "complete": true},
				"throughput":             map[string]any{"decode_tokens_per_second": 217.46889278817514, "output_tokens_per_second": 189.59349862327008},
				"latency":                map[string]any{"p50": 665.084916, "p95": 6020.8935},
				"sampled_peak_rss_bytes": 3490283520,
			},
		}},
	})
	goModels := copyRepoCatalogToTemp(t, repoModelsDir, filepath.Join(tmp, "go"))
	fixedNow := func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }
	res, err := ImportEvidence(studioPath, ImportEvidenceOptions{ModelsDir: goModels, ArtifactID: "model-qwen4-35b-a3b-ud-iq4xs", Now: fixedNow})
	if err != nil || !reflect.DeepEqual(res.Imported, []string{"model-qwen4-35b-a3b-ud-iq4xs"}) || len(res.Rejected) != 0 {
		t.Fatalf("ImportEvidence splash: res=%+v err=%v", res, err)
	}
	rawDoc, _ := os.ReadFile(filepath.Join(goModels, "evidence", "model-qwen4-35b-a3b-ud-iq4xs.json"))
	doc, _ := decodeJSONObjectUseNumber(rawDoc)
	var splash map[string]any
	for _, entry := range mapSlice(doc["entries"]) {
		if asString(entry["engine"]) == "splash" {
			splash = entry
		}
	}
	if splash == nil {
		t.Fatal("imported evidence missing splash entry")
	}
	assertReportMetrics(t, splash, map[string]string{
		"engine": "splash", "reasoning_mode": "on", "source_run_id": "splash-run-01",
		"peak_mem_bytes": "3490283520", "context_size": "8192",
	})
	if ver, err := VerifyModelsDir(goModels); err != nil || len(ver.Errors) != 0 {
		t.Fatalf("VerifyModelsDir after splash import: err=%v errors=%v", err, ver.Errors)
	}
}

func TestEvidenceSuiteVersionAndCategoryScoreValidation(t *testing.T) {
	for _, tc := range []struct{ label, suite, ver string }{
		{"zh-core · 3.1.0", "zh-core", "3.1.0"},
		{"zh-core-v3 · 3.0.0", "zh-core", "3.0.0"},
		{"zh-os-ops · 1.0.0", "zh-os-ops", "1.0.0"},
		{"zh-core-v2 · 2.0.0", "", "2.0.0"},
		{"unknown-suite", "", ""},
		{"", "", ""},
	} {
		s, v := EvidenceSuiteVersion(tc.label)
		if s != tc.suite || v != tc.ver {
			t.Fatalf("EvidenceSuiteVersion(%q) = (%q, %q), want (%q, %q)", tc.label, s, v, tc.suite, tc.ver)
		}
	}

	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	parseCats := func(cats any) error {
		raw, _ := json.Marshal(map[string]any{
			"catalog": catDoc,
			"evidence": map[string]any{artID: []any{map[string]any{
				"engine": "llama-cpp", "backends": []string{"metal"}, "suite": "zh-os-ops",
				"bundle_version": "1.0.0", "scorer_version": "phase2.v3", "passed": 23, "total": 30,
				"pass_rate": 0.7667, "speed_tps": 66.98, "speed_metric": "decode_tps",
				"peak_mem_bytes": 1024, "hardware_label": "Apple M5", "category_scores": cats,
			}}},
		})
		_, _, err := ParseBundle(raw)
		return err
	}
	if err := parseCats(map[string]any{"os_linux": map[string]any{"passed": 8, "total": 10, "pass_rate": 0.8}}); err != nil {
		t.Fatalf("valid category_scores rejected: %v", err)
	}
	for name, bad := range map[string]any{
		"empty":       map[string]any{},
		"invalid-key": map[string]any{"OS-Win": map[string]any{"passed": 1, "total": 2, "pass_rate": 0.5}},
		"passed-gt":   map[string]any{"os_linux": map[string]any{"passed": 11, "total": 10, "pass_rate": 1.0}},
		"extra-field": map[string]any{"os_linux": map[string]any{"passed": 1, "total": 2, "pass_rate": 0.5, "x": 1}},
	} {
		if err := parseCats(bad); err == nil {
			t.Fatalf("expected invalid category_scores %s to fail", name)
		}
	}

	if repoDir := FindRepoModelsDir(); repoDir != "" {
		outDir := t.TempDir()
		built, err := BuildCatalogBundle(repoDir, BuildBundleOptions{
			OutPath:   filepath.Join(outDir, "catalog.bundle.json"),
			SHA256Out: filepath.Join(outDir, "catalog.bundle.json.sha256"),
			MetaOut:   filepath.Join(outDir, "catalog-meta.json"),
		})
		if err != nil {
			t.Fatalf("BuildCatalogBundle: %v", err)
		}
		if _, evMap, err := ParseBundle(built.Raw); err != nil || len(evMap) == 0 {
			t.Fatalf("ParseBundle(built.Raw): err=%v evLen=%d", err, len(evMap))
		}
		if shaLine, err := os.ReadFile(built.SHA256Out); err != nil || !strings.HasPrefix(string(shaLine), built.Meta.SHA256+"  catalog.bundle.json") {
			t.Fatalf("unexpected sha256 output: %q err=%v", string(shaLine), err)
		}
	}
}

func TestNormalizeEvidenceEngineStrataPolystrataDistinct(t *testing.T) {
	if normalizeEvidenceEngine("strata") != "strata" || normalizeEvidenceEngine("polystrata") != "strata-poly" {
		t.Fatal("strata and polystrata must remain distinct")
	}
	poly := RecommendedVariant{Engine: "strata-poly", Format: "strata_pack"}
	if _, ok := poly.forEngine("strata", HardwareProfile{}); ok {
		t.Fatal("official strata must not match strata-poly")
	}
	if got, ok := poly.forEngine("polystrata", HardwareProfile{}); !ok || got.Engine != "polystrata" {
		t.Fatalf("polystrata should match strata-poly: ok=%v got=%+v", ok, got)
	}
}

func TestSpeedMetricNormalizationAndUpsertDedupKeys(t *testing.T) {
	sp, metric := extractEvidenceSpeed(map[string]any{"speed_tps": 42.5, "speed_metric": "decode_tokens_per_second"})
	if sp == nil || *sp != 42.5 || metric != "decode_tps" {
		t.Fatalf("decode_tokens_per_second speed_metric = (%v, %q), want (42.5, decode_tps)", sp, metric)
	}
	sp2, metric2 := extractEvidenceSpeed(map[string]any{"speed_tps": 31.0, "speed_metric": "output_tokens_per_second"})
	if sp2 == nil || *sp2 != 31.0 || metric2 != "output_tps" {
		t.Fatalf("output_tokens_per_second speed_metric = (%v, %q), want (31.0, output_tps)", sp2, metric2)
	}

	if b := resolveEvidenceBackend("vulkan", "llama-cpp"); b != "vulkan" {
		t.Fatalf("resolveEvidenceBackend(vulkan) = %q, want vulkan", b)
	}
	if b := resolveEvidenceBackend("sycl", "llama-cpp"); b != "sycl" {
		t.Fatalf("resolveEvidenceBackend(sycl) = %q, want sycl", b)
	}

	fields := map[string]any{}
	addDashboardScores(fields, map[string]any{
		"categories": []any{map[string]any{"id": "coding", "rate": map[string]any{"numerator": 8, "denominator": 10}}},
	})
	if _, hasLegacy := fields["coding_passed"]; hasLegacy {
		t.Fatalf("dead coding_passed must not be emitted: %+v", fields)
	}
	if cats, _ := fields["category_scores"].(map[string]CategoryScore); cats["coding"].Passed != 8 {
		t.Fatalf("expected coding in category_scores, got %+v", fields)
	}

	base := func(hw string, ctx int64, passed int) map[string]any {
		return map[string]any{
			"engine": "llama-cpp", "backends": []string{"metal"}, "suite": "zh-core",
			"reasoning_mode": "on", "hardware_label": hw, "context_size": ctx, "passed": passed,
		}
	}
	entries := upsertEvidenceEntry(nil, base("Apple M5 Pro 64GB", 8192, 100))
	entries = upsertEvidenceEntry(entries, base("Apple M4 Max 128GB", 8192, 105))
	entries = upsertEvidenceEntry(entries, base("Apple M5 Pro 64GB", 65536, 98))
	entries = upsertEvidenceEntry(entries, base("apple m5 pro 64gb", 8192, 110))
	if len(entries) != 3 {
		t.Fatalf("expected 3 distinct entries (hw + context dedup), got %d: %+v", len(entries), entries)
	}
	if fmt.Sprint(entries[0]["passed"]) != "110" {
		t.Fatalf("expected same hw+context to update in place to passed=110, got %+v", entries[0])
	}
}
