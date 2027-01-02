package agentbench

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestScenarioDefinitionLoadedFromJSONDrivesMaterialization(t *testing.T) {
	if DefaultScenarioID != ScenarioIDRadixKVv2 || BundleVersion != "2.0.0" {
		t.Fatalf("DefaultScenarioID=%q BundleVersion=%q, want %q / 2.0.0", DefaultScenarioID, BundleVersion, ScenarioIDRadixKVv2)
	}
	cat, err := LoadScenarioCatalogFromFS(scenarioFS)
	if err != nil {
		t.Fatalf("LoadScenarioCatalogFromFS: %v", err)
	}
	if len(cat.Scenarios) != 1 || cat.Scenarios[0].ID != ScenarioIDRadixKVv2 || cat.Scenarios[0].Version != "2.0.0" || !cat.Scenarios[0].Default {
		t.Fatalf("unexpected embedded scenario catalog: %+v", cat)
	}

	def, err := LoadScenarioDefinition("")
	if err != nil {
		t.Fatalf("LoadScenarioDefinition default: %v", err)
	}
	if def.ID != DefaultScenarioID || def.Version != "2.0.0" || len(def.Assertions) != 12 {
		t.Fatalf("unexpected embedded default scenario definition: %+v", def)
	}
	if strings.TrimSpace(def.PredictsWorkload["en"]) == "" || strings.TrimSpace(def.PredictsWorkload["zh-Hans"]) == "" {
		t.Fatalf("embedded default scenario missing bilingual predicts_workload: %+v", def.PredictsWorkload)
	}

	if _, err := LoadScenarioDefinition("agent-repo-debug-v1"); err == nil {
		t.Fatal("expected LoadScenarioDefinition to reject retired agent-repo-debug-v1")
	}
	if _, err := ValidateScenarioID("agent-repo-debug-v1"); err == nil {
		t.Fatal("expected ValidateScenarioID to reject retired agent-repo-debug-v1")
	}
	if _, err := LookupScenario("agent-repo-debug-v1"); err == nil {
		t.Fatal("expected LookupScenario to reject retired agent-repo-debug-v1")
	}
	tier, _ := LookupTierSpec(Tier128K)
	cal := CalibrationResult{BytesPerToken: 3.2, SeedPromptBytes: 4096}
	if _, err := MaterializeScenario(filepath.Join(t.TempDir(), "v1"), "agent-repo-debug-v1", tier, cal, codexBaseOverheadBytes); err == nil {
		t.Fatal("expected MaterializeScenario to reject retired agent-repo-debug-v1")
	}
	if _, _, err := VerifyWorkspaceForScenario(context.Background(), "agent-repo-debug-v1", t.TempDir()); err == nil {
		t.Fatal("expected VerifyWorkspaceForScenario to reject retired agent-repo-debug-v1")
	}

	customCatalog := `{
		"schema_version": 1,
		"scenarios": [{
			"id": "custom-unregistered-v2",
			"file": "agent-scenarios/custom-unregistered-v2.json",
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
		"id": "custom-unregistered-v2",
		"version": "2.3.4",
		"seed": 99887766,
		"default_context_tier": 131072,
		"supported_context_tiers": [131072],
		"display_name": {"en": "Custom Debug", "zh-Hans": "自定义排障"},
		"description": {"en": "Driven by JSON", "zh-Hans": "由 JSON 驱动"},
		"predicts_workload": {"en": "Multi-turn repo debugging workflow", "zh-Hans": "多轮仓库排障工作负载"},
		"workspace_files": [
			{"path": "README.md", "role": "guide", "required_intact": true}
		],
		"assertions": [
			{"id": "l1_module_loads_clean", "target": "src/scheduler.js", "description": "loads"}
		]
	}`

	origFS := scenarioFS
	t.Cleanup(func() { scenarioFS = origFS })
	scenarioFS = fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json":                 &fstest.MapFile{Data: []byte(customCatalog)},
		"benchmarks/agent-scenarios/custom-unregistered-v2.json": &fstest.MapFile{Data: []byte(customDef)},
	}

	loadedCustom, err := LoadScenarioDefinition("")
	if err != nil || loadedCustom.ID != "custom-unregistered-v2" || loadedCustom.Version != "2.3.4" {
		t.Fatalf("LoadScenarioDefinition custom default = (%+v, %v)", loadedCustom, err)
	}
	if _, err := LookupScenario("custom-unregistered-v2"); err == nil {
		t.Fatal("expected LookupScenario to reject unregistered scenario without v1 fallback")
	}
	if _, err := ValidateScenarioID("custom-unregistered-v2"); err == nil {
		t.Fatal("expected ValidateScenarioID to reject unregistered scenario")
	}
	if _, err := MaterializeScenario(filepath.Join(t.TempDir(), "ws"), "custom-unregistered-v2", tier, cal, codexBaseOverheadBytes); err == nil {
		t.Fatal("expected MaterializeScenario to reject unregistered scenario")
	}
	if _, err := ValidateScenarioID("nonexistent"); err == nil {
		t.Fatal("expected error for unknown scenario id")
	}

	badFS := fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json":                 &fstest.MapFile{Data: []byte(customCatalog)},
		"benchmarks/agent-scenarios/custom-unregistered-v2.json": &fstest.MapFile{Data: []byte(`{"schema_version":1,"id":"wrong-id","version":"2.3.4","seed":1}`)},
	}
	if _, err := LoadScenarioDefinitionFromFS(badFS, "custom-unregistered-v2"); err == nil {
		t.Fatal("expected validation failure for mismatched id / incomplete definition")
	}

	missingWorkloadFS := fstest.MapFS{
		"benchmarks/agent-scenarios/catalog.json": &fstest.MapFile{Data: []byte(`{"schema_version":1,"scenarios":[{"id":"s1","file":"agent-scenarios/s1.json","version":"2.0.0","default":true,"display_name":{"en":"S","zh-Hans":"S"},"description":{"en":"D","zh-Hans":"D"},"default_context_tier":131072,"supported_context_tiers":[131072]}]}`)},
	}
	if _, err := LoadScenarioCatalogFromFS(missingWorkloadFS); err == nil || !strings.Contains(err.Error(), "predicts_workload") {
		t.Fatalf("expected predicts_workload error for scenario catalog, got %v", err)
	}
}
