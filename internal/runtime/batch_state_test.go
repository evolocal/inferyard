package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func repoRootForTest(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(filepath.Dir(wd))
}

func writeTestFrozenPlan(t *testing.T, repeats int64, twoWorkloads bool, freshProcess bool) string {
	t.Helper()
	srcDir := t.TempDir()
	root := repoRootForTest(t)

	smokeBytes, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatal(err)
	}
	bdoc, err := bundles.ValidateBundleBytes(smokeBytes)
	if err != nil {
		t.Fatal(err)
	}
	bdoc["bundle_id"] = "fixture-bundle-v1"
	bdoc["version"] = "fixture-v1"
	delete(bdoc, "review_records")
	if cases, ok := bdoc["cases"].([]any); ok && len(cases) > 4 {
		bdoc["cases"] = cases[:4]
	}
	contentHash, err := bundles.ContentHash(bdoc)
	if err != nil {
		t.Fatal(err)
	}
	bdoc["review_records"] = []any{
		map[string]any{
			"reviewer":       "fixture",
			"reviewed_at":    "2026-12-08",
			"content_sha256": contentHash,
			"conclusion":     "approved",
		},
	}
	bndRaw, err := canonicaljson.MarshalCompact(bdoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "bundle.json"), bndRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	bndSHA := evidence.SHA256Bytes(bndRaw)
	var caseIDs []any
	for _, rc := range asMapSlice(bdoc["cases"]) {
		caseIDs = append(caseIDs, rc["case_id"])
	}

	cfgRaw, err := os.ReadFile(filepath.Join(root, "internal", "config", "testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(cfgRaw), `path = "../contracts/bundle.valid.json"`, `path = "bundle.json"`, 1)
	if freshProcess {
		cfgText += "\n[execution]\nrequire_fresh_process = true\n"
	}
	if err := os.WriteFile(filepath.Join(srcDir, "config.toml"), []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgSHA := evidence.SHA256Bytes([]byte(cfgText))

	workloads := []any{
		map[string]any{
			"workload_id": "wl-a", "purpose": "quality",
			"config":   map[string]any{"path": "config.toml", "sha256": cfgSHA},
			"bundle":   map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats":  repeats, "timeout_seconds": int64(180),
			"overhead_budget_seconds": int64(10), "input_target_tokens": nil,
			"output_budget_tokens": int64(512),
		},
	}
	if twoWorkloads {
		workloads = append(workloads, map[string]any{
			"workload_id": "wl-b", "purpose": "quality",
			"config":   map[string]any{"path": "config.toml", "sha256": cfgSHA},
			"bundle":   map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats":  int64(1), "timeout_seconds": int64(180),
			"overhead_budget_seconds": int64(10), "input_target_tokens": nil,
			"output_budget_tokens": int64(512),
		})
	}
	exp := map[string]any{
		"schema_version": int64(3),
		"experiment_id":  "exp-batch-unit",
		"name":           "Batch Unit Test",
		"definition_versions": map[string]any{
			"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1",
		},
		"execution": map[string]any{
			"concurrency": int64(1), "automatic_retries": int64(0),
			"order": "fixed", "seed": nil, "service_transition": "operator_verified",
		},
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests": int64(100), "max_wall_seconds": int64(50000),
			"min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
		"workloads": workloads,
	}
	expBytes, err := canonicaljson.MarshalCompact(exp)
	if err != nil {
		t.Fatal(err)
	}
	expPath := filepath.Join(srcDir, "experiment.json")
	if err := os.WriteFile(expPath, expBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	if _, err := config.WritePlan(expPath, planDir, ""); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	return planDir
}

func sealBatchRunFixture(t *testing.T, state *BatchState, trial map[string]any, runID string, elapsedSeconds float64, complete bool) string {
	t.Helper()
	wid := asString(trial["workload_id"])
	loaded := state.Workloads[wid]
	cfgCopy, _ := deepCopyAny(loaded.Config).(map[string]any)
	bndCopy, _ := deepCopyAny(loaded.Bundle).(map[string]any)
	caseIDs := toStringSlice(trial["case_order"])
	cfgSHA, _ := canonicaljson.Digest(cfgCopy, true)
	bndSHA, _ := canonicaljson.Digest(bndCopy, true)
	exp := asMap(state.Plan["experiment"])

	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: state.RunsDir,
		RunID:      runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "kind": "run",
			"execution_mode": "experiment", "origin": "measured",
			"experiment_id": exp["experiment_id"], "trial_id": trial["trial_id"],
			"plan_sha256": state.PlanSHA256, "parent_run_id": nil, "relation": "initial",
			"tool_version": "0.0.50", "tool_source_sha256": state.SourceID,
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{},
			"diagnostic": state.Diagnostic,
		},
		Plan: state.Plan,
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": trial["trial_id"],
			"case_ids": caseIDs, "scorer_sha256": strings.Repeat("b", 64), "config_sha256": cfgSHA,
			"bundle_sha256": bndSHA, "parent_events_sha256": nil,
		},
		Config: cfgCopy,
		Bundle: bndCopy,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	if err := j.Observe("service_binding", "prepare", "", map[string]any{
		"schema_version":     int64(evidence.SchemaVersion),
		"source":             "frozen_configuration",
		"previous_endpoint":  cfgCopy["endpoint"],
		"effective_endpoint": cfgCopy["endpoint"],
	}); err != nil {
		t.Fatal(err)
	}
	var mono int64 = 1_000_000_000
	if complete {
		for idx, cid := range caseIDs {
			reqID := runID + ":formal:" + cid
			body := map[string]any{
				"model":      "fixture-model",
				"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
				"stream":     true,
				"generation": map[string]any{"max_tokens": int64(512), "temperature": 0.0},
			}
			if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "body": body}); err != nil {
				t.Fatal(err)
			}
			msgSHA, _ := canonicaljson.Digest(body["messages"], true)
			startNS := mono + 100
			endNS := startNS + 50
			mono = endNS + 10
			if err := j.AppendEvent(map[string]any{
				"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": startNS,
				"data": map[string]any{
					"case_id": cid, "plan_index": int64(idx), "attempt": int64(1),
					"body": map[string]any{
						"model": "fixture-model", "stream": true,
						"generation":      map[string]any{"max_tokens": int64(512), "temperature": 0.0},
						"messages_sha256": msgSHA,
					},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := j.AppendEvent(map[string]any{
				"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": mono,
				"data": map[string]any{
					"execution_state": "completed", "budget_exhausted": false, "protocol_complete": true,
					"raw_finish_reason": "stop", "error_category": nil,
					"completion_tokens": int64(4), "token_source": "usage", "token_scope": "completion",
					"t_send_ns": startNS, "t_first_content_ns": startNS + 10,
					"t_first_answer_ns": startNS + 10, "t_terminal_ns": endNS,
					"content": "ok", "reasoning": "",
				},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	reason := "plan_finished"
	if !complete {
		reason = "user_cancelled"
	}
	if err := j.AppendEvent(map[string]any{
		"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": mono + 100,
		"data": map[string]any{"reason": reason},
	}); err != nil {
		t.Fatal(err)
	}
	if elapsedSeconds >= 0 {
		if err := j.Observe("execution_budget", "finalizing", "", map[string]any{
			"run_id": runID, "elapsed_seconds": elapsedSeconds,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	_ = j.Close()
	return j.Dir()
}

func TestBatchStateCreateReopenRecordAndHistory(t *testing.T) {
	planDir := writeTestFrozenPlan(t, 2, true, false)
	outRoot := filepath.Join(t.TempDir(), "batch-out")

	if _, err := OpenOrCreateBatchState("", outRoot, ""); !evidence.IsEvidenceCode(err, "batch_source_plan_required") {
		t.Fatalf("expected batch_source_plan_required, got %v", err)
	}
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "junk.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenOrCreateBatchState(planDir, nonEmpty, ""); !evidence.IsEvidenceCode(err, "new_batch_requires_empty_output_directory") {
		t.Fatalf("expected new_batch_requires_empty_output_directory, got %v", err)
	}

	state, err := OpenOrCreateBatchState(planDir, outRoot, "")
	if err != nil {
		t.Fatalf("OpenOrCreateBatchState create: %v", err)
	}
	reopened, err := OpenOrCreateBatchState(planDir, outRoot, "")
	if err != nil {
		t.Fatalf("OpenOrCreateBatchState reopen: %v", err)
	}
	if reopened.PlanSHA256 != state.PlanSHA256 {
		t.Fatalf("reopened plan sha mismatch")
	}
	if _, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
		PlanDir: planDir, OutputRoot: outRoot, Diagnostic: true,
	}); !evidence.IsEvidenceCode(err, "batch_identity_or_tool_changed") {
		t.Fatalf("expected batch_identity_or_tool_changed on diagnostic mismatch, got %v", err)
	}
	otherPlan := writeTestFrozenPlan(t, 1, false, false)
	if _, err := OpenOrCreateBatchState(otherPlan, outRoot, ""); !evidence.IsEvidenceCode(err, "batch_plan_mismatch") {
		t.Fatalf("expected batch_plan_mismatch, got %v", err)
	}

	trials := asMapSlice(state.Plan["trials"])
	sealBatchRunFixture(t, state, trials[0], "run-001", 125.5, true)
	hist, err := LoadPlanHistory(reopened)
	if err != nil {
		t.Fatalf("LoadPlanHistory: %v", err)
	}
	if len(hist.Runs) != 1 {
		t.Fatalf("expected 1 run in history, got %d", len(hist.Runs))
	}
	rem, err := RemainingBudget(reopened.Plan, hist)
	if err != nil {
		t.Fatalf("RemainingBudget: %v", err)
	}
	if rem != 50000-125.5 {
		t.Fatalf("RemainingBudget = %v, want %v", rem, 50000-125.5)
	}
}
