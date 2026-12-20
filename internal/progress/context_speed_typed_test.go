package progress

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	iyruntime "inferyard/internal/runtime"
)

func TestInspectWorkspaceTypedContextSpeedPhases(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws-cs")
	initTestWorkspace(t, ws, "zh-context-speed")
	prepPath := filepath.Join(ws, "preparation.json")
	prep, err := readPreparation(prepPath, "community_init.v1")
	if err != nil {
		t.Fatalf("readPreparation: %v", err)
	}
	prep["default_bundles"] = []any{"zh-context-speed"}
	writeJSONFile(t, prepPath, prep)

	writeJSONFile(t, filepath.Join(ws, "preflight", "device-1", "device-preflight.json"), map[string]any{
		"kind":           "device_preflight.v1",
		"hardware":       map[string]any{"platform": "Darwin"},
		"recommendation": map[string]any{"status": "recommended"},
	})
	candPath := filepath.Join(ws, "candidates", "zh-context-speed-1", "candidate.toml")
	writeTextFile(t, candPath, "# candidate\n")
	writeJSONFile(t, filepath.Join(ws, "candidates", "zh-context-speed-1", "preparation.json"), map[string]any{
		"kind":           "config_candidate.v1",
		"schema_version": 3,
		"bundle":         filepath.Join(ws, "bundles", "zh-context-speed.json"),
		"candidate":      candPath,
	})
	cfgPath := filepath.Join(ws, "bound", "zh-context-speed-1", "config.toml")
	writeTextFile(t, cfgPath, "# bound\n")
	writeJSONFile(t, filepath.Join(ws, "bound", "zh-context-speed-1", "preparation.json"), map[string]any{
		"kind":           "config_binding.v1",
		"schema_version": 3,
		"candidate":      candPath,
		"config":         cfgPath,
	})

	// 1. Bound with no plan or batch -> plan_missing / freeze_plan.
	wp, err := InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws})
	if err != nil {
		t.Fatalf("InspectWorkspaceTyped(plan_missing): %v", err)
	}
	if wp.NextAction != "freeze_plan" || wp.DefaultScopeComplete {
		t.Fatalf("unexpected plan_missing header: next_action=%q complete=%v", wp.NextAction, wp.DefaultScopeComplete)
	}
	if len(wp.Bundles) != 1 || wp.Bundles[0].Phase != "plan_missing" || wp.Bundles[0].NextAction != "freeze_plan" {
		t.Fatalf("unexpected plan_missing bundle: %+v", wp.Bundles)
	}

	// Stage a valid context-speed.v1 frozen plan.
	rawBundle, err := bundles.BundleBytes("zh-context-speed")
	if err != nil {
		t.Fatalf("BundleBytes: %v", err)
	}
	bundleDoc, err := bundles.ValidateBundleBytes(rawBundle)
	if err != nil {
		t.Fatalf("ValidateBundleBytes: %v", err)
	}
	cfg := loadValidProgressConfig(t, filepath.Join(ws, "bundles", "zh-context-speed.json"), config.ContextSpeedBundleVersion)
	cfg["schema_version"] = evidence.SchemaVersion
	cfg["bundle"].(map[string]any)["path"] = "b.json"
	cfg["generation"] = config.ContextSpeedGeneration()
	cfg["conditions"].(map[string]any)["context_size"] = int64(65536)
	cfg["conditions"].(map[string]any)["cache_policy"] = "disabled"
	cfg["engine"].(map[string]any)["startup_args"] = []any{
		"-m", "/models/m.gguf", "-c", "65536", "-np", "1", "--reasoning", "off",
		"--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0",
	}
	stg := filepath.Join(ws, "_tmp_cs")
	if err := os.MkdirAll(stg, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgBytes, err := canonicaljson.MarshalCompact(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bndBytes, err := canonicaljson.MarshalCompact(bundleDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stg, "c.json"), cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stg, "b.json"), bndBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	exp := map[string]any{
		"schema_version": int64(3),
		"experiment_id":  "exp-cs-typed",
		"name":           "Context Speed 64k",
		"profile":        config.ContextSpeedProfile,
		"definition_versions": map[string]any{
			"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1",
		},
		"execution": map[string]any{
			"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed",
			"seed": nil, "service_transition": "operator_verified",
		},
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests": int64(5), "max_wall_seconds": int64(10000),
			"min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
		"workloads": []any{
			map[string]any{
				"workload_id":             "wl-cs-64k",
				"purpose":                 "performance",
				"config":                  map[string]any{"path": "c.json", "sha256": evidence.SHA256Bytes(cfgBytes)},
				"bundle":                  map[string]any{"path": "b.json", "sha256": evidence.SHA256Bytes(bndBytes)},
				"protocol":                map[string]any{"kind": "fixed", "case_ids": []any{"context-speed-64k"}},
				"repeats":                 int64(5),
				"timeout_seconds":         int64(180),
				"overhead_budget_seconds": int64(0),
				"input_target_tokens":     nil,
				"output_budget_tokens":    int64(256),
				"output_mode":             config.FixedOutputMode,
			},
		},
	}
	expFile := filepath.Join(stg, "e.json")
	writeJSONFile(t, expFile, exp)
	planDir := filepath.Join(ws, "results", "speed-plan-1")
	if _, err := config.WritePlan(expFile, planDir, filepath.Join(ws, "bound", "zh-context-speed-1")); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}

	// 2. Frozen plan present with no batch -> run_missing / run.
	wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws})
	if err != nil {
		t.Fatalf("InspectWorkspaceTyped(run_missing): %v", err)
	}
	if wp.NextAction != "run" || len(wp.Bundles) != 1 || wp.Bundles[0].Phase != "run_missing" || wp.Bundles[0].NextAction != "run" {
		t.Fatalf("unexpected run_missing progress: header=%q bundles=%+v", wp.NextAction, wp.Bundles)
	}

	// 3. Context-speed batch present -> results_available / speed_results.
	batchDir := filepath.Join(ws, "results", "speed-batch-1")
	if _, err := iyruntime.OpenOrCreateBatchStateWithOptions(iyruntime.BatchOpenOptions{
		PlanDir:        planDir,
		OutputRoot:     batchDir,
		SourceIdentity: strings.Repeat("2", 64),
	}); err != nil {
		t.Fatalf("OpenOrCreateBatchStateWithOptions: %v", err)
	}
	wp, err = InspectWorkspaceTyped(t.Context(), InspectOptions{Workspace: ws})
	if err != nil {
		t.Fatalf("InspectWorkspaceTyped(results_available): %v", err)
	}
	if wp.NextAction != "speed_results" || wp.DefaultScopeComplete {
		t.Fatalf("unexpected results_available header: next_action=%q complete=%v", wp.NextAction, wp.DefaultScopeComplete)
	}
	if len(wp.Bundles) != 1 || wp.Bundles[0].Phase != "results_available" || wp.Bundles[0].NextAction != "speed_results" {
		t.Fatalf("unexpected results_available bundle: %+v", wp.Bundles)
	}
}
