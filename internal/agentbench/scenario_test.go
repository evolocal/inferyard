package agentbench

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestScenarioDefinitionLoadedFromJSONDrivesMaterialization(t *testing.T) {
	def, err := LoadScenarioDefinition("")
	if err != nil {
		t.Fatalf("LoadScenarioDefinition default: %v", err)
	}
	if def.ID != DefaultScenarioID || def.Version != BundleVersion || def.Seed != 20261224 || len(def.Defects) != 3 || len(def.FillerModules) != 4 {
		t.Fatalf("unexpected embedded scenario definition: %+v", def)
	}
	if strings.TrimSpace(def.PredictsWorkload["en"]) == "" || strings.TrimSpace(def.PredictsWorkload["zh-Hans"]) == "" {
		t.Fatalf("embedded scenario missing bilingual predicts_workload: %+v", def.PredictsWorkload)
	}

	customCatalog := `{
		"schema_version": 1,
		"scenarios": [{
			"id": "custom-repo-debug-v2",
			"file": "agent-scenarios/custom-repo-debug-v2.json",
			"version": "2.3.4",
			"default": true,
			"display_name": {"en": "Custom Debug", "zh-Hans": "自定义排障"},
			"description": {"en": "Driven by JSON", "zh-Hans": "由 JSON 驱动"},
			"predicts_workload": {"en": "Multi-turn repo debugging workflow", "zh-Hans": "多轮仓库排障工作负载"},
			"default_context_tier": 131072,
			"supported_context_tiers": [131072]
		}]
	}`
	customDef := `{
		"schema_version": 1,
		"id": "custom-repo-debug-v2",
		"version": "2.3.4",
		"seed": 99887766,
		"default_context_tier": 131072,
		"supported_context_tiers": [131072],
		"display_name": {"en": "Custom Debug", "zh-Hans": "自定义排障"},
		"description": {"en": "Driven by JSON", "zh-Hans": "由 JSON 驱动"},
		"predicts_workload": {"en": "Multi-turn repo debugging workflow", "zh-Hans": "多轮仓库排障工作负载"},
		"defects": [
			{"id": "BUG-01", "file": "config/limits.json", "symbol": "max_retries", "symptom": "custom-symptom-sentinel", "expected_fix": "custom-fix-sentinel"}
		],
		"workspace_files": [
			{"path": "README.md", "role": "guide", "required_intact": true},
			{"path": "config/limits.json", "role": "defect_target", "defect_id": "BUG-01"}
		],
		"filler_modules": [
			{"path": "docs/custom_archive_01.md", "module": "custom-audit-mod", "target_tokens": 1024, "defect_hint": "BUG-01"}
		],
		"assertions": [
			{"id": "bug01_limits_fixed", "target": "config/limits.json", "description": "fixed"}
		]
	}`

	origFS := scenarioFS
	t.Cleanup(func() { scenarioFS = origFS })
	scenarioFS = fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json":            &fstest.MapFile{Data: []byte(customCatalog)},
		"benchmarks/agent-scenarios/custom-repo-debug-v2.json": &fstest.MapFile{Data: []byte(customDef)},
	}

	resolvedID, err := ValidateScenarioID("")
	if err != nil || resolvedID != "custom-repo-debug-v2" {
		t.Fatalf("ValidateScenarioID default from JSON = (%q, %v), want (custom-repo-debug-v2, nil)", resolvedID, err)
	}
	if _, err := ValidateScenarioID("nonexistent"); err == nil {
		t.Fatal("expected error for unknown scenario id")
	}

	ws := filepath.Join(t.TempDir(), "ws")
	tier, _ := LookupTierSpec(Tier128K)
	cal := CalibrationResult{BytesPerToken: 3.2, SeedPromptBytes: 4096}
	mat, err := MaterializeScenario(ws, "custom-repo-debug-v2", tier, cal, codexBaseOverheadBytes)
	if err != nil {
		t.Fatalf("MaterializeScenario from JSON: %v", err)
	}
	if mat.ScenarioID != "custom-repo-debug-v2" || mat.ScenarioVersion != "2.3.4" {
		t.Fatalf("scenario metadata not driven by JSON: id=%q version=%q", mat.ScenarioID, mat.ScenarioVersion)
	}
	if !slices.Equal(mat.ArchiveFiles, []string{"docs/custom_archive_01.md"}) {
		t.Fatalf("archive files not driven by JSON filler_modules: %v", mat.ArchiveFiles)
	}
	if !strings.Contains(mat.InitialPrompt, "custom-fix-sentinel") || !strings.Contains(mat.InitialPrompt, "2.3.4") {
		t.Fatalf("initial prompt not driven by JSON definition:\n%s", mat.InitialPrompt)
	}
	rawArchive, err := os.ReadFile(filepath.Join(ws, "docs", "custom_archive_01.md"))
	if err != nil {
		t.Fatalf("read custom archive: %v", err)
	}
	if !strings.Contains(string(rawArchive), "custom-symptom-sentinel") || !strings.Contains(string(rawArchive), "custom-audit-mod") {
		t.Fatalf("archive content not driven by JSON definition:\n%s", string(rawArchive))
	}

	badFS := fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json": &fstest.MapFile{Data: []byte(customCatalog)},
		"benchmarks/agent-scenarios/custom-repo-debug-v2.json": &fstest.MapFile{Data: []byte(`{"schema_version":1,"id":"wrong-id","version":"2.3.4","seed":1}`)},
	}
	if _, err := LoadScenarioDefinitionFromFS(badFS, "custom-repo-debug-v2"); err == nil {
		t.Fatal("expected validation failure for mismatched id / incomplete definition")
	}

	missingWorkloadFS := fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json": &fstest.MapFile{Data: []byte(`{"schema_version":1,"scenarios":[{"id":"s1","file":"agent-scenarios/s1.json","version":"1.0.0","default":true,"display_name":{"en":"S","zh-Hans":"S"},"description":{"en":"D","zh-Hans":"D"},"default_context_tier":131072,"supported_context_tiers":[131072]}]}`)},
	}
	if _, err := LoadScenarioCatalogFromFS(missingWorkloadFS); err == nil || !strings.Contains(err.Error(), "predicts_workload") {
		t.Fatalf("expected predicts_workload error for scenario catalog, got %v", err)
	}
}
