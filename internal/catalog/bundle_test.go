package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"inferyard/internal/embedded"
)

func cloneFamilyWithUniqueIDs(base RawModel, suffix, newTitle string) RawModel {
	out := base
	out.ID = base.ID + "-" + suffix
	out.Title = newTitle
	arts := make([]RawArtifact, len(base.Artifacts))
	for i, art := range base.Artifacts {
		art.ID = art.ID + "-" + suffix
		arts[i] = art
	}
	out.Artifacts = arts
	return out
}

func TestBundleRefreshAndFallback(t *testing.T) {
	repoDir := FindRepoModelsDir()
	if repoDir == "" {
		t.Skip("repo models/ directory not found")
	}
	catA, evA, err := LoadFromDir(repoDir)
	if err != nil {
		t.Fatalf("LoadFromDir failed: %v", err)
	}
	rawA, err := json.Marshal(map[string]any{"catalog": *catA, "evidence": evA})
	if err != nil {
		t.Fatalf("marshal bundle A: %v", err)
	}

	var envB struct {
		Catalog  RawCatalog               `json:"catalog"`
		Evidence map[string][]RawEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(rawA, &envB); err != nil {
		t.Fatalf("unmarshal clone B: %v", err)
	}
	newFam := cloneFamilyWithUniqueIDs(envB.Catalog.Models[0], "hot-b", "Hot Updated Family B")
	envB.Catalog.Models = append(envB.Catalog.Models, newFam)
	rawB, err := json.Marshal(envB)
	if err != nil {
		t.Fatalf("marshal bundle B: %v", err)
	}
	shaB := sha256Hex(rawB)
	etagB := `"` + shaB[:16] + `"`

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("If-None-Match") == etagB {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", etagB)
		_, _ = w.Write(rawB)
	}))
	defer srv.Close()

	tmpRoot := t.TempDir()
	cacheDir := filepath.Join(tmpRoot, "cache")
	bundledPath := filepath.Join(tmpRoot, "packaged", "catalog.bundle.json")
	if err := os.MkdirAll(filepath.Dir(bundledPath), 0o755); err != nil {
		t.Fatalf("mkdir bundled: %v", err)
	}
	if err := os.WriteFile(bundledPath, rawA, 0o644); err != nil {
		t.Fatalf("write bundled A: %v", err)
	}

	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", bundledPath)

	doc1, _, src1, err := LoadBestCatalog()
	if err != nil {
		t.Fatalf("cold start LoadBestCatalog: %v", err)
	}
	if src1 != "bundled" || len(doc1.Models) != len(catA.Models) {
		t.Fatalf("expected bundled A (%d models), got %s (%d models)", len(catA.Models), src1, len(doc1.Models))
	}

	targetURL := srv.URL + "/catalog/v1/catalog.bundle.json"
	res2 := RefreshRemote(context.Background(), targetURL, srv.Client())
	if res2.Status != "updated" || res2.FamilyCount != len(envB.Catalog.Models) {
		t.Fatalf("expected updated B, got %+v", res2)
	}
	doc2, _, src2, err := LoadBestCatalog()
	if err != nil || src2 != "cache" || len(doc2.Models) != len(envB.Catalog.Models) {
		t.Fatalf("expected cache B, got src=%s len=%d err=%v", src2, len(doc2.Models), err)
	}

	res3 := RefreshRemote(context.Background(), targetURL, srv.Client())
	if res3.Status != "not_modified" || hits != 2 {
		t.Fatalf("expected not_modified on hit 2, got %+v hits=%d", res3, hits)
	}

	resMismatch := RefreshRemoteWithOptions(context.Background(), RefreshOptions{
		URL: targetURL, Client: srv.Client(), ExpectedSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
	})
	if resMismatch.Status != "rejected" || resMismatch.Error != "sha256_mismatch" {
		t.Fatalf("expected sha256_mismatch rejection, got %+v", resMismatch)
	}
	resMatch := RefreshRemoteWithOptions(context.Background(), RefreshOptions{
		URL: targetURL, Client: srv.Client(), ExpectedSHA256: shaB,
	})
	if resMatch.Status != "not_modified" {
		t.Fatalf("expected not_modified with matching sha256, got %+v", resMatch)
	}

	if err := os.WriteFile(filepath.Join(cacheDir, cacheBundleName), []byte("{bad-json"), 0o644); err != nil {
		t.Fatalf("corrupt cache: %v", err)
	}
	doc4, _, src4, err := LoadBestCatalog()
	if err != nil || src4 != "bundled" || len(doc4.Models) != len(catA.Models) {
		t.Fatalf("expected fallback to bundled A, got src=%s len=%d err=%v", src4, len(doc4.Models), err)
	}
	if _, valid := readValidCachedETag(cacheDir, targetURL); valid {
		t.Fatalf("corrupted cache must not be treated as valid ETag cache")
	}

	res5 := RefreshRemote(context.Background(), targetURL, srv.Client())
	if res5.Status != "updated" {
		t.Fatalf("expected re-download after corruption, got %+v", res5)
	}
}

func TestLoadFromFSAndEmbeddedFallback(t *testing.T) {
	doc, evMap, err := LoadFromFS(embedded.ModelsFS())
	if err != nil {
		t.Fatalf("LoadFromFS(embedded.ModelsFS()): %v", err)
	}
	if doc.SourceKind != "bundled" || len(doc.Models) == 0 || len(evMap) == 0 {
		t.Fatalf("unexpected embedded catalog: source=%q models=%d evidence=%d", doc.SourceKind, len(doc.Models), len(evMap))
	}

	memFS := fstest.MapFS{
		"catalog.json": &fstest.MapFile{Data: mustMarshal(t, doc)},
	}
	docDirect, evDirect, err := LoadFromFS(memFS)
	if err != nil || len(docDirect.Models) != len(doc.Models) || len(evDirect) != 0 {
		t.Fatalf("LoadFromFS direct failed: err=%v models=%d ev=%d", err, len(docDirect.Models), len(evDirect))
	}

	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", filepath.Join(t.TempDir(), "missing.json"))
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	bestDoc, bestEv, src, err := LoadBestCatalog()
	if err != nil || src != "bundled" || len(bestDoc.Models) != len(doc.Models) || len(bestEv) == 0 {
		t.Fatalf("expected embedded priority-4 fallback, got err=%v src=%q models=%d ev=%d", err, src, len(bestDoc.Models), len(bestEv))
	}
}

func TestParseBundleRejectsStaleEvidenceVersions(t *testing.T) {
	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	baseEntry := map[string]any{
		"engine": "llama-cpp", "backends": []string{"cuda"}, "suite": "zh-core",
		"bundle_version": "3.1.0", "scorer_version": "phase2.v3",
		"passed": 95, "total": 120, "pass_rate": 0.792,
		"speed_tps": 28.75, "speed_metric": "decode_tps",
		"peak_mem_bytes": 5808943923, "hardware_label": "MX550 2GB",
	}
	cases := map[string]map[string]any{
		"v2-suite":           {"suite": "zh-core-v2"},
		"missing-bver":       {"bundle_version": ""},
		"v2-bundle-major":    {"bundle_version": "2.0.0"},
		"unsupported-scorer": {"scorer_version": "phase2.v9"},
		"legacy-tool-ver":    {"inferyard_version": "0.0.44"},
	}
	for name, patch := range cases {
		t.Run(name, func(t *testing.T) {
			entry := map[string]any{}
			for k, v := range baseEntry {
				entry[k] = v
			}
			for k, v := range patch {
				entry[k] = v
			}
			raw, _ := json.Marshal(map[string]any{
				"catalog":  catDoc,
				"evidence": map[string]any{artID: []any{entry}},
			})
			if _, _, err := ParseBundle(raw); err == nil {
				t.Fatalf("expected ParseBundle to reject stale evidence case %s", name)
			}
		})
	}
}

func TestParseBundleAcceptsAllBenchmarkCatalogSuites(t *testing.T) {
	repoDir := FindRepoModelsDir()
	if repoDir == "" {
		t.Skip("repo models/ directory not found")
	}
	repoRoot := filepath.Dir(repoDir)
	benchCatalogBytes, err := os.ReadFile(filepath.Join(repoRoot, "benchmarks", "catalog.json"))
	if err != nil {
		t.Fatalf("read benchmarks/catalog.json: %v", err)
	}
	var benchCatalog struct {
		Bundles []struct {
			Name string `json:"name"`
			File string `json:"file"`
		} `json:"bundles"`
	}
	if err := json.Unmarshal(benchCatalogBytes, &benchCatalog); err != nil {
		t.Fatalf("parse benchmarks/catalog.json: %v", err)
	}
	catDoc, _, err := LoadFromDir(repoDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID

	majors := SupportedSuiteMajors()
	if len(majors) != len(benchCatalog.Bundles)+1 {
		t.Fatalf("SupportedSuiteMajors drift: got %d entries, expected %d (benchmarks/catalog.json %d + agent-interaction)", len(majors), len(benchCatalog.Bundles)+1, len(benchCatalog.Bundles))
	}
	if majors["agent-interaction"] != "2" {
		t.Fatalf("expected agent-interaction major 2, got %q", majors["agent-interaction"])
	}
	if _, hasLegacy := majors["zh-context-speed"]; hasLegacy {
		t.Fatalf("legacy zh-context-speed must not exist in SupportedSuiteMajors")
	}
	agentEntry := map[string]any{
		"engine": "llama-cpp", "backends": []string{"metal"},
		"suite": "agent-interaction", "bundle_version": "1.0.0", "scorer_version": "phase2.v3",
		"passed": 12, "total": 12, "pass_rate": 1.0,
		"speed_tps": 42.0, "speed_metric": "decode_tps",
		"peak_mem_bytes": 1024, "hardware_label": "Apple M4",
	}
	rawAgentV1, _ := json.Marshal(map[string]any{
		"catalog":  catDoc,
		"evidence": map[string]any{artID: []any{agentEntry}},
	})
	if _, _, err := ParseBundle(rawAgentV1); err == nil {
		t.Fatal("expected ParseBundle to reject retired agent-interaction@1.0.0")
	}
	agentEntry["bundle_version"] = "2.0.0"
	agentEntry["agent_id"] = "dima"
	agentEntry["agent_metrics"] = map[string]any{
		"agent_id": "dima", "agent_version": "0.1.0", "protocol_mode": "native_chat",
		"scenario_id": "agent-radix-kv-v2", "context_tier": 204800, "sweet_spot_reached": true,
		"primary_turns": 6, "total_tool_calls": 10, "protocol_errors": 0, "compaction_count": 0,
		"completion_status": "completed",
	}
	rawAgentV2, _ := json.Marshal(map[string]any{
		"catalog":  catDoc,
		"evidence": map[string]any{artID: []any{agentEntry}},
	})
	if _, evMap, err := ParseBundle(rawAgentV2); err != nil || len(evMap[artID]) != 1 {
		t.Fatalf("expected ParseBundle to accept agent-interaction@2.0.0, err=%v", err)
	}
	agentEntry["agent_metrics"].(map[string]any)["scenario_id"] = "agent-repo-debug-v1"
	rawAgentSpoofed, _ := json.Marshal(map[string]any{
		"catalog":  catDoc,
		"evidence": map[string]any{artID: []any{agentEntry}},
	})
	if _, _, err := ParseBundle(rawAgentSpoofed); err == nil {
		t.Fatal("expected ParseBundle to reject spoofed v2 entry with retired scenario agent-repo-debug-v1")
	}
	agentEntry["agent_metrics"].(map[string]any)["scenario_id"] = "agent-radix-kv-v2"
	agentEntry["bundle_version"] = "3.0.0"
	rawAgentV3, _ := json.Marshal(map[string]any{
		"catalog":  catDoc,
		"evidence": map[string]any{artID: []any{agentEntry}},
	})
	if _, _, err := ParseBundle(rawAgentV3); err == nil {
		t.Fatal("expected ParseBundle to reject agent-interaction@3.0.0")
	}
	for _, b := range benchCatalog.Bundles {
		bundleBytes, err := os.ReadFile(filepath.Join(repoRoot, "benchmarks", b.File))
		if err != nil {
			t.Fatalf("read bundle %s: %v", b.File, err)
		}
		var bDoc struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(bundleBytes, &bDoc); err != nil || bDoc.Version == "" {
			t.Fatalf("parse version for %s: %v", b.Name, err)
		}
		entry := map[string]any{
			"engine": "llama-cpp", "backends": []string{"metal"},
			"suite": b.Name, "bundle_version": bDoc.Version, "scorer_version": "phase2.v3",
			"passed": 10, "total": 10, "pass_rate": 1.0,
			"speed_tps": 42.0, "speed_metric": "decode_tps",
			"peak_mem_bytes": 1024, "hardware_label": "Apple M4",
		}
		raw, _ := json.Marshal(map[string]any{
			"catalog":  catDoc,
			"evidence": map[string]any{artID: []any{entry}},
		})
		if _, evMap, err := ParseBundle(raw); err != nil || len(evMap[artID]) != 1 {
			t.Fatalf("expected ParseBundle to accept suite %s@%s, err=%v", b.Name, bDoc.Version, err)
		}
	}
}

func TestParseBundleAcceptsSplashEngineEvidence(t *testing.T) {
	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	raw, _ := json.Marshal(map[string]any{
		"catalog": catDoc,
		"evidence": map[string]any{artID: []any{map[string]any{
			"engine": "splash", "backends": []string{"metal"}, "suite": "zh-core",
			"bundle_version": "3.1.0", "scorer_version": "phase2.v3",
			"passed": 118, "total": 120, "pass_rate": 0.9833,
			"speed_tps": 217.47, "speed_metric": "decode_tps", "reasoning_mode": "on",
			"peak_mem_bytes": 3490283520, "hardware_label": "Apple M5 Pro 64GB",
		}}},
	})
	if _, evMap, err := ParseBundle(raw); err != nil || len(evMap[artID]) != 1 {
		t.Fatalf("ParseBundle rejected splash evidence: err=%v entries=%d", err, len(evMap[artID]))
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuildCatalogBundleStopsOnBundleWriteError(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	dir := t.TempDir()
	badOut := filepath.Join(dir, "bundle.json")
	if err := os.Mkdir(badOut, 0o755); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(dir, "catalog-meta.json")
	shaPath := filepath.Join(dir, "checksums")
	if err := os.WriteFile(metaPath, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildCatalogBundle(modelsDir, BuildBundleOptions{OutPath: badOut, MetaOut: metaPath, SHA256Out: shaPath}); err == nil {
		t.Fatal("expected error writing bundle to existing directory")
	}
	if got, err := os.ReadFile(metaPath); err != nil || string(got) != "original\n" {
		t.Fatalf("meta file modified after bundle write failure: got=%q err=%v", string(got), err)
	}
	if _, err := os.Stat(shaPath); !os.IsNotExist(err) {
		t.Fatalf("checksum file must not be written after bundle write failure: err=%v", err)
	}
}

func TestModelEvidenceSchemaExtensionsAndDiskParity(t *testing.T) {
	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	entries := []any{
		map[string]any{
			"engine": "polystrata", "backends": []string{"vulkan", "sycl"}, "suite": "agent-interaction",
			"bundle_version": "2.0.0", "scorer_version": "phase2.v3", "reasoning_mode": "on",
			"passed": 12, "total": 12, "pass_rate": 1.0,
			"speed_tps": 55.2, "speed_metric": "decode_tps",
			"peak_mem_bytes": 16 * GiB, "hardware_label": "Intel Arc B580 12GB",
			"agent_id": "pi",
			"agent_metrics": map[string]any{
				"agent_id": "pi", "agent_version": "1.0.0", "protocol_mode": "native_chat",
				"scenario_id": "agent-radix-kv-v2", "context_tier": 131072, "sweet_spot_reached": true,
				"primary_turns": 6, "total_tool_calls": 14, "protocol_errors": 0, "compaction_count": 0,
				"completion_status": "completed", "cold_prefill_tps": 1200.5, "cache_hit_rate": 0.92,
			},
			"hardware_spec": map[string]any{
				"vendor": "intel", "accelerator": "gpu", "chip_family": "Intel ARC B580", "ram_gb": 32, "vram_gb": 12,
			},
		},
	}
	raw, _ := json.Marshal(map[string]any{
		"catalog":  catDoc,
		"evidence": map[string]any{artID: entries},
	})
	_, evMap, err := ParseBundle(raw)
	if err != nil || len(evMap[artID]) != 1 {
		t.Fatalf("ParseBundle rejected extended evidence entry: err=%v len=%d", err, len(evMap[artID]))
	}
	got := evMap[artID][0]
	if got.Engine != "polystrata" || got.AgentID != "pi" || got.HardwareSpec == nil || got.HardwareSpec.Vendor != "intel" || got.AgentMetrics == nil {
		t.Fatalf("extended evidence fields lost during unmarshal: %+v", got)
	}

	if modelsDir := FindRepoModelsDir(); modelsDir != "" {
		diskSchemaPath := filepath.Join(filepath.Dir(modelsDir), "schemas", "model_evidence.schema.json")
		diskBytes, err := os.ReadFile(diskSchemaPath)
		if err != nil {
			t.Fatalf("read %s: %v", diskSchemaPath, err)
		}
		if string(diskBytes) != modelEvidenceSchemaJSON {
			t.Fatalf("schemas/model_evidence.schema.json differs from modelEvidenceSchemaJSON")
		}
	}
}

func TestParseBundleEnforcesAgentInteractionOutcomeEligibility(t *testing.T) {
	catDoc, _, err := LoadEmbedded()
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	artID := catDoc.Models[0].Artifacts[0].ID
	makeRaw := func(status string, passed, total int, passRate float64, includeMetrics bool) []byte {
		entry := map[string]any{
			"engine": "llama-cpp", "backends": []string{"metal"},
			"suite": "agent-interaction", "bundle_version": "2.0.0", "scorer_version": "phase2.v3",
			"passed": passed, "total": total, "pass_rate": passRate,
			"speed_tps": 42.0, "speed_metric": "decode_tps",
			"peak_mem_bytes": 1024, "hardware_label": "Apple M4", "agent_id": "dima",
		}
		if includeMetrics {
			entry["agent_metrics"] = map[string]any{
				"agent_id": "dima", "agent_version": "0.1.0", "protocol_mode": "native_chat",
				"scenario_id": "agent-radix-kv-v2", "context_tier": 204800, "sweet_spot_reached": true,
				"primary_turns": 6, "total_tool_calls": 10, "protocol_errors": 0, "compaction_count": 0,
				"completion_status": status,
			}
		}
		raw, _ := json.Marshal(map[string]any{"catalog": catDoc, "evidence": map[string]any{artID: []any{entry}}})
		return raw
	}
	cases := []struct {
		name           string
		status         string
		passed, total  int
		passRate       float64
		includeMetrics bool
		wantOK         bool
	}{
		{"completed_12_of_12", "completed", 12, 12, 1.0, true, true},
		{"partial_10_of_12", "task_failed", 10, 12, 0.8333, true, true},
		{"zero_pass_task_failed", "task_failed", 0, 12, 0.0, true, false},
		{"timeout", "timeout", 6, 12, 0.5, true, false},
		{"cancelled", "cancelled", 6, 12, 0.5, true, false},
		{"tool_protocol_error", "tool_protocol_error", 0, 12, 0.0, true, false},
		{"context_overflow", "context_overflow", 4, 12, 0.3333, true, false},
		{"engine_error", "engine_error", 0, 12, 0.0, true, false},
		{"missing_agent_metrics", "", 12, 12, 1.0, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseBundle(makeRaw(tc.status, tc.passed, tc.total, tc.passRate, tc.includeMetrics))
			if tc.wantOK && err != nil {
				t.Fatalf("expected ParseBundle to accept %s, got err=%v", tc.name, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("expected ParseBundle to reject %s", tc.name)
			}
		})
	}
}
