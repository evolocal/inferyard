package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"testing"

	"inferyard/internal/analysis"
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
	bdoc["bundle_id"], bdoc["version"] = "fixture-bundle-v1", "fixture-v1"
	delete(bdoc, "review_records")
	if cases, ok := bdoc["cases"].([]any); ok && len(cases) > 4 {
		bdoc["cases"] = cases[:4]
	}
	contentHash, err := bundles.ContentHash(bdoc)
	if err != nil {
		t.Fatal(err)
	}
	bdoc["review_records"] = []any{
		map[string]any{"reviewer": "fixture", "reviewed_at": "2026-12-08", "content_sha256": contentHash, "conclusion": "approved"},
	}
	bndRaw, _ := canonicaljson.MarshalCompact(bdoc)
	_ = os.WriteFile(filepath.Join(srcDir, "bundle.json"), bndRaw, 0o644)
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
	_ = os.WriteFile(filepath.Join(srcDir, "config.toml"), []byte(cfgText), 0o644)
	cfgSHA := evidence.SHA256Bytes([]byte(cfgText))

	workloads := []any{
		map[string]any{
			"workload_id": "wl-a", "purpose": "quality",
			"config": map[string]any{"path": "config.toml", "sha256": cfgSHA},
			"bundle": map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats": repeats, "timeout_seconds": int64(180),
			"overhead_budget_seconds": int64(10), "input_target_tokens": nil, "output_budget_tokens": int64(512),
		},
	}
	if twoWorkloads {
		workloads = append(workloads, map[string]any{
			"workload_id": "wl-b", "purpose": "quality",
			"config": map[string]any{"path": "config.toml", "sha256": cfgSHA},
			"bundle": map[string]any{"path": "bundle.json", "sha256": bndSHA},
			"protocol": map[string]any{"kind": "fixed", "case_ids": caseIDs},
			"repeats": int64(1), "timeout_seconds": int64(180),
			"overhead_budget_seconds": int64(10), "input_target_tokens": nil, "output_budget_tokens": int64(512),
		})
	}
	exp := map[string]any{
		"schema_version": int64(3), "experiment_id": "exp-batch-unit", "name": "Batch Unit Test",
		"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1"},
		"execution":           map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed", "seed": nil, "service_transition": "operator_verified"},
		"comparison":          map[string]any{"mode": "model", "factor": nil},
		"budget":              map[string]any{"max_requests": int64(100), "max_wall_seconds": int64(50000), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads":           workloads,
	}
	expBytes, _ := canonicaljson.MarshalCompact(exp)
	expPath := filepath.Join(srcDir, "experiment.json")
	_ = os.WriteFile(expPath, expBytes, 0o644)
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	if _, err := config.WritePlan(expPath, planDir, ""); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	return planDir
}

func sealBatchRunFixture(t *testing.T, state *BatchState, trial map[string]any, runID string, elapsedSeconds float64, complete bool, interruptLast ...bool) string {
	t.Helper()
	wid := asString(trial["workload_id"])
	loaded := state.Workloads[wid]
	cfgCopy, _ := deepCopyAny(loaded.Config).(map[string]any)
	bndCopy, _ := deepCopyAny(loaded.Bundle).(map[string]any)
	caseIDs := toStringSlice(trial["case_order"])
	cfgSHA, _ := canonicaljson.Digest(cfgCopy, true)
	bndSHA, _ := canonicaljson.Digest(bndCopy, true)
	exp := asMap(state.Plan["experiment"])
	intLast := len(interruptLast) > 0 && interruptLast[0]

	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: state.RunsDir, RunID: runID,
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
		Config: cfgCopy, Bundle: bndCopy,
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	_ = j.Observe("service_binding", "prepare", "", map[string]any{
		"schema_version": int64(evidence.SchemaVersion), "source": "frozen_configuration",
		"previous_endpoint": cfgCopy["endpoint"], "effective_endpoint": cfgCopy["endpoint"],
	})
	var mono int64 = 1_000_000_000
	if complete || intLast {
		for idx, cid := range caseIDs {
			reqID := runID + ":formal:" + cid
			body := map[string]any{
				"model": "fixture-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}},
				"stream": true, "generation": map[string]any{"max_tokens": int64(512), "temperature": 0.0},
			}
			_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "body": body})
			msgSHA, _ := canonicaljson.Digest(body["messages"], true)
			startNS, endNS := mono+100, mono+150
			mono = endNS + 10
			_ = j.AppendEvent(map[string]any{
				"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": startNS,
				"data": map[string]any{
					"case_id": cid, "plan_index": int64(idx), "attempt": int64(1),
					"body": map[string]any{"model": "fixture-model", "stream": true, "generation": map[string]any{"max_tokens": int64(512), "temperature": 0.0}, "messages_sha256": msgSHA},
				},
			})
			if !intLast || idx < len(caseIDs)-1 {
				_ = j.AppendEvent(map[string]any{
					"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": mono,
					"data": map[string]any{
						"execution_state": "completed", "budget_exhausted": false, "protocol_complete": true,
						"raw_finish_reason": "stop", "error_category": nil,
						"completion_tokens": int64(4), "token_source": "usage", "token_scope": "completion",
						"t_send_ns": startNS, "t_first_content_ns": startNS + 10,
						"t_first_answer_ns": startNS + 10, "t_terminal_ns": endNS, "content": "ok", "reasoning": "",
					},
				})
			}
		}
	}
	reason := "plan_finished"
	if !complete || intLast {
		reason = "user_cancelled"
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": mono + 100, "data": map[string]any{"reason": reason}})
	if elapsedSeconds >= 0 {
		_ = j.Observe("execution_budget", "finalizing", "", map[string]any{"run_id": runID, "elapsed_seconds": elapsedSeconds})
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
	_ = os.WriteFile(filepath.Join(nonEmpty, "junk.txt"), []byte("x"), 0o644)
	if _, err := OpenOrCreateBatchState(planDir, nonEmpty, ""); !evidence.IsEvidenceCode(err, "new_batch_requires_empty_output_directory") {
		t.Fatalf("expected new_batch_requires_empty_output_directory, got %v", err)
	}

	state, err := OpenOrCreateBatchState(planDir, outRoot, "")
	if err != nil {
		t.Fatalf("OpenOrCreateBatchState create: %v", err)
	}
	reopened, err := OpenOrCreateBatchState(planDir, outRoot, "")
	if err != nil || reopened.PlanSHA256 != state.PlanSHA256 {
		t.Fatalf("OpenOrCreateBatchState reopen failed: err=%v", err)
	}
	if _, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{PlanDir: planDir, OutputRoot: outRoot, Diagnostic: true}); !evidence.IsEvidenceCode(err, "batch_identity_or_tool_changed") {
		t.Fatalf("expected batch_identity_or_tool_changed, got %v", err)
	}
	if _, err := OpenOrCreateBatchState(writeTestFrozenPlan(t, 1, false, false), outRoot, ""); !evidence.IsEvidenceCode(err, "batch_plan_mismatch") {
		t.Fatalf("expected batch_plan_mismatch, got %v", err)
	}

	sealBatchRunFixture(t, state, asMapSlice(state.Plan["trials"])[0], "run-001", 125.5, true)
	hist, err := LoadPlanHistory(reopened)
	if err != nil || len(hist.Runs) != 1 {
		t.Fatalf("LoadPlanHistory: len=%d err=%v", len(hist.Runs), err)
	}
	if rem, err := RemainingBudget(reopened.Plan, hist); err != nil || rem != 50000-125.5 {
		t.Fatalf("RemainingBudget = %v err=%v, want %v", rem, err, 50000-125.5)
	}
}

func TestNextTrialSelectionHandoffStopsResumeAndABBA(t *testing.T) {
	// Contiguous workload slicing across interleaved ABBA order, resume, and freshProcess.
	abbaPlan := map[string]any{"trials": []any{
		map[string]any{"trial_id": "a0", "workload_id": "A", "repeat_index": int64(0)},
		map[string]any{"trial_id": "b0", "workload_id": "B", "repeat_index": int64(0)},
		map[string]any{"trial_id": "b1", "workload_id": "B", "repeat_index": int64(1)},
		map[string]any{"trial_id": "a1", "workload_id": "A", "repeat_index": int64(1)},
	}}
	abbaTrials := asMapSlice(abbaPlan["trials"])
	if got := selectWorkloadTrials(abbaPlan, abbaTrials[0], "A", false, false); len(got) != 1 || got[0]["trial_id"] != "a0" {
		t.Fatalf("ABBA a0 = %+v", got)
	}
	if got := selectWorkloadTrials(abbaPlan, abbaTrials[1], "B", false, false); len(got) != 2 || got[0]["trial_id"] != "b0" || got[1]["trial_id"] != "b1" {
		t.Fatalf("ABBA b0..b1 = %+v", got)
	}
	if got := selectWorkloadTrials(abbaPlan, abbaTrials[1], "B", true, false); len(got) != 1 || got[0]["trial_id"] != "b0" {
		t.Fatalf("ABBA resume b0 = %+v", got)
	}
	if got := selectWorkloadTrials(abbaPlan, abbaTrials[1], "B", false, true); len(got) != 1 || got[0]["trial_id"] != "b0" {
		t.Fatalf("ABBA fresh b0 = %+v", got)
	}

	planDir := writeTestFrozenPlan(t, 1, true, false)
	state, err := OpenOrCreateBatchState(planDir, filepath.Join(t.TempDir(), "batch-sel"), "")
	if err != nil {
		t.Fatal(err)
	}
	trials := asMapSlice(state.Plan["trials"])

	hist, _ := LoadPlanHistory(state)
	dec, err := NextTrialSelection(state.Plan, hist, HandoffOptions{Workloads: state.Workloads})
	if err != nil || dec.State != "ready" || dec.ExitCode != 0 || dec.WorkloadID != "wl-a" {
		t.Fatalf("fresh selection = %+v err=%v", dec, err)
	}

	sealBatchRunFixture(t, state, trials[0], "run-wla-1", 40.0, true)
	hist, _ = LoadPlanHistory(state)
	if dec, err = NextTrialSelection(state.Plan, hist, HandoffOptions{Workloads: state.Workloads}); err != nil || dec.State != "awaiting_handoff" || dec.ExitCode != 3 {
		t.Fatalf("expected awaiting_handoff exit 3, got %+v err=%v", dec, err)
	}
	pid := 4321
	if dec, err = NextTrialSelection(state.Plan, hist, HandoffOptions{WorkloadID: "wl-b", EndpointURL: "http://127.0.0.1:8080", ServerPID: &pid, HandoffNote: "switched", Workloads: state.Workloads}); err != nil || dec.State != "ready" || dec.WorkloadID != "wl-b" {
		t.Fatalf("handoff with flags failed: %+v err=%v", dec, err)
	}

	interruptedDir := sealBatchRunFixture(t, state, trials[1], "run-wlb-part", 10.0, false)
	hist, _ = LoadPlanHistory(state)
	if dec, err = NextTrialSelection(state.Plan, hist, HandoffOptions{Workloads: state.Workloads}); err != nil || dec.State != "resume_required" || dec.ExitCode != 3 {
		t.Fatalf("expected resume_required, got %+v err=%v", dec, err)
	}
	if dec, err = NextTrialSelection(state.Plan, hist, HandoffOptions{Resume: true, FromRun: interruptedDir, Workloads: state.Workloads}); err != nil || dec.State != "ready" || len(dec.ResumeCaseIDs) == 0 {
		t.Fatalf("expected ready resume selection, got %+v err=%v", dec, err)
	}

	if d, _ := NextTrialSelection(state.Plan, PlanHistory{ComparisonStop: map[string]any{"reason": "comparison_history_failed"}}, HandoffOptions{}); d.State != "comparison_history_stopped" || d.ExitCode != 3 {
		t.Fatalf("expected comparison_history_stopped, got %+v", d)
	}
	capPlan, _ := deepCopyAny(state.Plan).(map[string]any)
	asMap(capPlan["experiment"])["capacity_stop"] = "first_failed_request"
	if d, _ := NextTrialSelection(capPlan, hist, HandoffOptions{}); d.State != "capacity_scan_stopped" || d.ExitCode != 3 {
		t.Fatalf("expected capacity_scan_stopped, got %+v", d)
	}
	durHist := PlanHistory{Runs: []*analysis.BatchRun{{
		Path: interruptedDir,
		Trial: &analysis.TrialData{
			Run:     map[string]any{"trial_id": trials[0]["trial_id"], "run_id": "run-dur-1"},
			Summary: map[string]any{"stop_reason": "duration_window_interrupted", "duration": map[string]any{"window_completed": false}},
		},
	}}}
	if d, _ := NextTrialSelection(state.Plan, durHist, HandoffOptions{}); d.State != "duration_requires_new_window" || d.ExitCode != 3 {
		t.Fatalf("expected duration_requires_new_window, got %+v", d)
	}
}

func TestNextTrialSelectionFreshProcessBindServiceAndInterrupted(t *testing.T) {
	// Fresh process handoff + BindService.
	state, err := OpenOrCreateBatchState(writeTestFrozenPlan(t, 2, false, true), filepath.Join(t.TempDir(), "batch-fresh"), "")
	if err != nil {
		t.Fatal(err)
	}
	sealBatchRunFixture(t, state, asMapSlice(state.Plan["trials"])[0], "run-fresh-1", 20.0, true)
	hist, _ := LoadPlanHistory(state)
	if dec, _ := NextTrialSelection(state.Plan, hist, HandoffOptions{Workloads: state.Workloads}); dec.State != "awaiting_handoff" || !dec.FreshProcess {
		t.Fatalf("expected awaiting_handoff fresh_process, got %+v", dec)
	}
	pid := 9999
	if dec, _ := NextTrialSelection(state.Plan, hist, HandoffOptions{WorkloadID: "wl-a", EndpointURL: "http://127.0.0.1:8081", ServerPID: &pid, HandoffNote: "restarted", Workloads: state.Workloads}); dec.State != "ready" || len(dec.SelectedTrials) != 1 {
		t.Fatalf("expected 1 trial when fresh_process=true, got %+v", dec)
	}
	bound, binding, err := BindService(context.Background(), state.Workloads["wl-a"], ServiceBindOptions{
		EndpointURL: "http://127.0.0.1:9099", ServerPID: &pid, ProcessStartTicks: func(int) (int64, error) { return 77777, nil },
	})
	if err != nil || binding["source"] != "operator_binding" || asMap(bound.Config["endpoint"])["process_start_ticks"] != int64(77777) {
		t.Fatalf("BindService unexpected: binding=%#v err=%v", binding, err)
	}
	if _, _, err := BindService(context.Background(), state.Workloads["wl-a"], ServiceBindOptions{EndpointURL: "http://127.0.0.1:9099"}); err == nil {
		t.Fatal("expected service_binding_requires_endpoint_and_pid")
	}

	// Interrupted last request in sealed trial -> execution_state="invalid", NextTrialSelection -> "interrupted".
	stInt, err := OpenOrCreateBatchState(writeTestFrozenPlan(t, 1, false, false), filepath.Join(t.TempDir(), "batch-int"), "")
	if err != nil {
		t.Fatal(err)
	}
	t0 := asMapSlice(stInt.Plan["trials"])[0]
	tid := asString(t0["trial_id"])
	sealBatchRunFixture(t, stInt, t0, "run-last-interrupted", -1, false, true)
	histInt, err := LoadPlanHistory(stInt)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := NextTrialSelection(stInt.Plan, histInt, HandoffOptions{Workloads: stInt.Workloads})
	if err != nil || dec.ExitCode != 3 || dec.State != "interrupted" || dec.InterruptedRun == nil {
		t.Fatalf("expected exit 3 interrupted, got %+v err=%v", dec, err)
	}
	reqs := histInt.Runs[0].Trial.Requests
	if reqs[len(reqs)-1]["execution_state"] != "invalid" {
		t.Fatalf("expected invalid last request, got %+v", reqs[len(reqs)-1])
	}

	makeHist := func(stopReason string, rows ...map[string]any) PlanHistory {
		return PlanHistory{Runs: []*analysis.BatchRun{{
			Path: histInt.Runs[0].Path,
			Trial: &analysis.TrialData{
				Run: map[string]any{"trial_id": tid, "run_id": "run-syn"}, Summary: map[string]any{"stop_reason": stopReason}, Requests: rows,
			},
		}}}
	}
	for _, tc := range []struct {
		name     string
		hist     PlanHistory
		wantCode int
		wantSt   string
	}{
		{"invalid_even_if_plan_finished", makeHist("plan_finished", map[string]any{"execution_state": "completed"}, map[string]any{"execution_state": "invalid", "error_category": "tool_interrupted"}), 3, "interrupted"},
		{"cancelled_without_not_executed", makeHist("user_cancelled", map[string]any{"execution_state": "completed"}, map[string]any{"execution_state": "cancelled"}), 3, "interrupted"},
		{"invalid_with_not_executed_is_resume_required", makeHist("user_cancelled", map[string]any{"execution_state": "invalid"}, map[string]any{"execution_state": "not_executed"}), 3, "resume_required"},
		{"permanent_failed_requests_finish", makeHist("plan_finished", map[string]any{"execution_state": "completed"}, map[string]any{"execution_state": "failed", "error_category": "context_length"}), 0, "finished"},
		{"abnormal_stop_without_invalid_row", makeHist("user_cancelled", map[string]any{"execution_state": "completed"}), 3, "interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextTrialSelection(stInt.Plan, tc.hist, HandoffOptions{Workloads: stInt.Workloads})
			if err != nil || got.ExitCode != tc.wantCode || got.State != tc.wantSt {
				t.Fatalf("got (%d,%q,err=%v), want (%d,%q)", got.ExitCode, got.State, err, tc.wantCode, tc.wantSt)
			}
		})
	}
}

func TestResolveResumeSourceCanonicalizesAliasAndRejectsOutside(t *testing.T) {
	base := t.TempDir()
	realUser := filepath.Join(base, "real", "runneradmin")
	batchRoot := filepath.Join(realUser, "batch-alias")
	runDir := filepath.Join(batchRoot, "runs", "run-01")
	_ = os.MkdirAll(runDir, 0o755)
	canonRoot, _ := canonicalResumePath(batchRoot, filepath.EvalSymlinks)
	canonRun, _ := canonicalResumePath(runDir, filepath.EvalSymlinks)

	linksDir := filepath.Join(base, "links")
	_ = os.MkdirAll(linksDir, 0o755)
	aliasUser := filepath.Join(linksDir, "profile-alias")
	if err := os.Symlink(realUser, aliasUser); err != nil {
		if stdruntime.GOOS == "windows" {
			if jErr := exec.Command("cmd", "/c", "mklink", "/J", aliasUser, realUser).Run(); jErr != nil {
				t.Fatalf("symlink/junction failed: %v / %v", err, jErr)
			}
		} else {
			t.Fatalf("os.Symlink: %v", err)
		}
	}
	wantRun := &analysis.BatchRun{Path: canonRun, Trial: &analysis.TrialData{Run: map[string]any{"run_id": "run-01", "trial_id": "t1"}}}
	hist := PlanHistory{Root: canonRoot, Runs: []*analysis.BatchRun{wantRun}}

	if got, err := resolveResumeSource(hist, filepath.Join(aliasUser, "batch-alias", "runs", "run-01")); err != nil || got != wantRun {
		t.Fatalf("alias resolveResumeSource failed: got=%+v err=%v", got, err)
	}

	// Non-symlink 8.3 short-path expansion via custom evalFn.
	shortUser := filepath.Join(base, "short-8dot3", "RUNNER_SHORT")
	shortRun := filepath.Join(shortUser, "batch-alias", "runs", "run-01")
	_ = os.MkdirAll(shortRun, 0o755)
	resolvedShort, _ := canonicalResumePath(shortRun, nil)
	resolvedRealUser, _ := canonicalResumePath(realUser, filepath.EvalSymlinks)
	resolvedShortUser := filepath.Dir(filepath.Dir(filepath.Dir(resolvedShort)))
	if _, err := resolveResumeSourceWithEval(hist, shortRun, nil); err == nil {
		t.Fatal("expected unexpanded short path rejected without eval")
	}
	win83Eval := func(p string) (string, error) {
		if p == resolvedShortUser || strings.HasPrefix(p, resolvedShortUser+string(os.PathSeparator)) {
			return resolvedRealUser + p[len(resolvedShortUser):], nil
		}
		return filepath.EvalSymlinks(p)
	}
	if got, err := resolveResumeSourceWithEval(hist, shortRun, win83Eval); err != nil || got != wantRun {
		t.Fatalf("short-path resolveResumeSourceWithEval failed: got=%+v err=%v", got, err)
	}

	// Reject empty, missing, nested, and outside-root paths with resume_source_not_in_batch.
	outsideRun := filepath.Join(base, "other-batch", "runs", "run-01")
	_ = os.MkdirAll(outsideRun, 0o755)
	for _, bad := range []string{"", filepath.Join(canonRoot, "runs", "missing"), filepath.Join(canonRun, "nested"), outsideRun} {
		var evErr *evidence.EvidenceError
		if _, err := resolveResumeSource(hist, bad); !errors.As(err, &evErr) || evErr.Code != "resume_source_not_in_batch" {
			t.Fatalf("bad=%q: expected resume_source_not_in_batch, got %v", bad, err)
		}
	}
}
