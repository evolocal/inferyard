package progress

import (
	"path/filepath"
	"testing"
)

func TestInspectWorkspaceRunsExternalResultsAndReports(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	setupBoundSmokeWS := func(t *testing.T) (string, string, string) {
		t.Helper()
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		extRes := filepath.Join(base, "ext-results")
		extRep := filepath.Join(base, "ext-reports")
		initTestWorkspace(t, ws, "zh-smoke")
		writeJSONFile(t, filepath.Join(ws, "preflight", "device-1", "device-preflight.json"), map[string]any{
			"kind":           "device_preflight.v1",
			"hardware":       map[string]any{"platform": "Darwin"},
			"recommendation": map[string]any{"status": "recommended"},
		})
		candPath := filepath.Join(ws, "candidates", "zh-smoke-1", "candidate.toml")
		writeTextFile(t, candPath, "# candidate\n")
		writeJSONFile(t, filepath.Join(ws, "candidates", "zh-smoke-1", "preparation.json"), map[string]any{
			"kind":           "config_candidate.v1",
			"schema_version": 3,
			"bundle":         filepath.Join(ws, "bundles", "zh-smoke.json"),
			"candidate":      candPath,
		})
		cfgPath := filepath.Join(ws, "bound", "zh-smoke-1", "config.toml")
		writeTextFile(t, cfgPath, "# bound\n")
		writeJSONFile(t, filepath.Join(ws, "bound", "zh-smoke-1", "preparation.json"), map[string]any{
			"kind":           "config_binding.v1",
			"schema_version": 3,
			"candidate":      candPath,
			"config":         cfgPath,
		})
		return ws, extRes, extRep
	}

	t.Run("single-partial-unsealed", func(t *testing.T) {
		ws, extRes, extRep := setupBoundSmokeWS(t)
		buildProgressRunFixture(t, ws, extRes, extRep, "single_partial_unsealed")
		doc := inspectWorkspaceOK(t, "single-partial-unsealed", InspectOptions{Workspace: ws})
		b := doc["bundles"].([]map[string]any)[0]
		if b["phase"] != "run_incomplete" || b["blocked_reason"] != "single_run_resume_not_supported" {
			t.Fatalf("unexpected single partial state: %#v", b)
		}
	})

	t.Run("single-unsealed-fallback-no-events", func(t *testing.T) {
		ws, extRes, extRep := setupBoundSmokeWS(t)
		buildProgressRunFixture(t, ws, extRes, extRep, "single_unsealed_no_events")
		doc := inspectWorkspaceOK(t, "single-unsealed-no-events", InspectOptions{Workspace: ws})
		b := doc["bundles"].([]map[string]any)[0]
		runs := b["runs"].([]map[string]any)
		if len(runs) != 1 || runs[0]["sealed"] != false || runs[0]["complete"] != false {
			t.Fatalf("expected 1 unsealed incomplete run, got %#v", runs)
		}
	})

	t.Run("batch-resumable", func(t *testing.T) {
		ws, extRes, extRep := setupBoundSmokeWS(t)
		buildProgressRunFixture(t, ws, extRes, extRep, "batch_resumable")
		doc := inspectWorkspaceOK(t, "batch-resumable", InspectOptions{Workspace: ws})
		b := doc["bundles"].([]map[string]any)[0]
		if b["next_action"] != "resume" || doc["next_action"] != "run" {
			t.Fatalf("expected bundle next_action=resume and top next_action=run, got %v / %v", b["next_action"], doc["next_action"])
		}
	})

	t.Run("batch-trial-pending", func(t *testing.T) {
		ws, extRes, extRep := setupBoundSmokeWS(t)
		buildProgressRunFixture(t, ws, extRes, extRep, "batch_trial_pending")
		doc := inspectWorkspaceOK(t, "batch-trial-pending", InspectOptions{Workspace: ws})
		b := doc["bundles"].([]map[string]any)[0]
		if b["blocked_reason"] != "batch_plan_not_finished" {
			t.Fatalf("expected batch_plan_not_finished, got %v", b["blocked_reason"])
		}
	})

	t.Run("external-results-and-matching-report", func(t *testing.T) {
		ws, extRes, extRep := setupBoundSmokeWS(t)
		buildProgressRunFixture(t, ws, extRes, extRep, "complete_external_and_report")
		before := inspectWorkspaceOK(t, "external-results-before-report", InspectOptions{
			Workspace: ws, Results: extRes,
		})
		if before["next_action"] != "report" || before["default_scope_complete"] != false {
			t.Fatalf("expected next_action=report before report, got %v / %v", before["next_action"], before["default_scope_complete"])
		}
		after := inspectWorkspaceOK(t, "external-results-with-report", InspectOptions{
			Workspace: ws, Results: extRes, Reports: extRep,
		})
		if after["next_action"] != "done" || after["default_scope_complete"] != true {
			t.Fatalf("expected done + complete with matching studio.json, got %v / %v", after["next_action"], after["default_scope_complete"])
		}
	})
}
