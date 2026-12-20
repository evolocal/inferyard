package remotenode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	_ "inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func writeMinimalSealedRunForExport(t *testing.T, root, runID string) string {
	t.Helper()
	bndRaw, err := bundles.BundleBytes("zh-svg-pelican")
	if err != nil {
		t.Fatalf("BundleBytes zh-svg-pelican: %v", err)
	}
	bnd, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatalf("ValidateBundleBytes: %v", err)
	}
	stageDir := t.TempDir()
	bndPath := filepath.Join(stageDir, "zh-svg-pelican.json")
	if err := os.WriteFile(bndPath, bndRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	tplPath := filepath.Join(stageDir, "tpl.jinja")
	tplBytes := []byte("{{ messages }}")
	if err := os.WriteFile(tplPath, tplBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := config.ConfigDefaults()
	gen := cloneMapShallow(config.ContextSpeedGeneration())
	gen["max_tokens"] = int64(128)
	gen["seed_support"] = "supported"
	gen["reasoning_mode"] = "off"
	execCfg := cloneMapShallow(defaults["execution"])
	outCfg := cloneMapShallow(defaults["output"])
	outCfg["root"] = root
	rawCfg := map[string]any{
		"schema_version": evidence.SchemaVersion,
		"device":         map[string]any{"id": "LAB-TEST-1", "client_position": "same_host_native"},
		"model": map[string]any{
			"display_name": "Export-Test-Model", "repo": "local", "revision": "v1",
			"local_path": filepath.Join(stageDir, "m.gguf"), "packing": "Q4_K_M",
			"template_path": tplPath, "template_sha256": evidence.SHA256Bytes(tplBytes),
		},
		"engine": map[string]any{
			"adapter": "prism_llama_server_v1", "release": "test-1", "backend": "cpu",
			"binary_path": filepath.Join(stageDir, "llama-server"), "binary_sha256": strings.Repeat("a", 64),
			"runtime_library_manifest": filepath.Join(stageDir, "libs.json"), "startup_args": []any{"-c", "4096"},
		},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:48857", "server_pid": int64(1), "process_start_ticks": int64(1)},
		"bundle":     map[string]any{"path": bndPath, "version": bnd["version"]},
		"generation": gen,
		"conditions": map[string]any{
			"context_size": int64(4096), "threads": int64(4), "threads_batch": int64(4), "slots": int64(1),
			"cache_policy": "disabled", "ac_online": true, "profile": "balanced",
			"governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "idle",
		},
		"execution": execCfg,
		"telemetry": cloneMapShallow(defaults["telemetry"]),
		"evidence":  cloneMapShallow(defaults["evidence"]),
		"output":    outCfg,
	}
	cfg, err := config.NormalizeConfig(rawCfg, stageDir)
	if err != nil {
		t.Fatalf("NormalizeConfig: %v", err)
	}
	plan, err := config.CompileSinglePlan(cfg, bnd, "")
	if err != nil {
		t.Fatalf("CompileSinglePlan: %v", err)
	}
	exp := plan["experiment"].(map[string]any)
	tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
	cm := bnd["cases"].([]any)[0].(map[string]any)
	cid := cm["case_id"].(string)
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured",
		"schema_version": evidence.SchemaVersion, "run_id": runID,
		"experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": plan["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test",
		"tool_source_sha256": strings.Repeat("c", 64), "definition_versions": exp["definition_versions"],
		"resumed_case_ids": []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": tid,
		"case_ids": []any{cid}, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion), "parent_events_sha256": nil,
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: root, RunID: runID, RunMeta: runMeta, Plan: plan, Selection: selection, Config: cfg, Bundle: bnd,
		ConfigSourceBytes: []byte("# test\n"), ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	defer func() { _ = j.Close() }()

	env := map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "test", "cpu_model": "Test CPU",
		"logical_cpus": int64(8), "memory_total_bytes": int64(16) << 30, "ac_online": true,
		"profile": "balanced", "governor": "powersave", "epp": "balance_performance",
	}
	_ = j.Observe("environment", "start", "", env)
	_ = j.Observe("environment", "end", "", env)
	_ = j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)})
	_ = j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified"})

	reqID := runID + ":formal:1"
	ans := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`
	body := map[string]any{
		"model": "Export-Test-Model", "messages": []any{map[string]any{"role": "user", "content": cm["prompt"]}},
		"stream": true, "generation": cfg["generation"],
	}
	_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": 1, "body": body})
	timings := timing.CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 16, "predicted_n": 24, "prompt_ms": 10.0, "predicted_ms": 200.0}, true)
	caseRaw, _ := canonicaljson.MarshalCompact(cm)
	scRes, err := scoring.ScoreCaseBytes(caseRaw, ans, bnd["answer_policy"].(map[string]any), scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatalf("ScoreCaseBytes: %v", err)
	}
	for _, ev := range []map[string]any{
		{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(999_999_999), "data": map[string]any{"case_id": cid, "plan_index": 0, "attempt": 1, "body": body}},
		{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_000_000_000), "data": map[string]any{"streaming": true, "source": "decoded_delta"}},
		{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_001_000_000), "data": map[string]any{"status_code": 200}},
		{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_002_000_000), "data": map[string]any{"index": 1, "channel": "content"}},
		{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_002_000_000), "data": map[string]any{"text": ans}},
		{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_047_000_000), "data": map[string]any{"completion_tokens": 24, "prompt_tokens": 16, "source": "endpoint.usage", "scope": "completion_tokens"}},
		{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_048_000_000), "data": map[string]any{"raw_finish_reason": "stop"}},
		{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_049_000_000), "data": timings},
		{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_050_000_000), "data": map[string]any{}},
		{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_050_000_000), "data": map[string]any{
			"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
			"error_category": nil, "protocol_complete": true,
			"t_send_ns": int64(1_000_000_000), "t_first_content_ns": int64(1_002_000_000),
			"t_first_answer_ns": int64(1_002_000_000), "t_terminal_ns": int64(1_050_000_000),
			"content": ans, "reasoning": "", "completion_tokens": 24, "token_source": "endpoint.usage", "token_scope": "completion_tokens",
		}},
		{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": int64(1_051_000_000), "data": scRes},
		{"event_type": "idle_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": int64(1_052_000_000), "data": map[string]any{"state": "idle", "source": "/slots:is_processing"}},
		{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": int64(1_100_000_000), "data": map[string]any{"reason": "plan_finished"}},
	} {
		if err := j.AppendEvent(ev); err != nil {
			t.Fatalf("AppendEvent(%v): %v", ev["event_type"], err)
		}
	}
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return j.Dir()
}

func TestReportExportCleansEphemeralExportDirAndPreservesPersistent(t *testing.T) {
	stateDir := t.TempDir()
	runsRoot := filepath.Join(stateDir, "jobs", "job-exp", "results")
	runDir := writeMinimalSealedRunForExport(t, runsRoot, "20261216T000000Z-export")
	reportsRoot := filepath.Join(stateDir, "reports")

	// 1. Export without explicit `out`: returns inline report and cleans up reports/export-*.
	inlineOut, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           stateDir,
		runPaths:           []string{runDir},
		allowedInputRoots:  []string{stateDir},
		allowedOutputRoots: []string{reportsRoot},
	})
	if rpcErr != nil {
		t.Fatalf("inline exportReportDirect failed: %+v", rpcErr)
	}
	if inlineOut["verified_from_raw"] != true || inlineOut["report"] == nil {
		t.Fatalf("expected verified inline report, got %+v", inlineOut)
	}
	if _, hasPath := inlineOut["path"]; hasPath {
		t.Fatalf("ephemeral inline export must omit deleted path, got %q", inlineOut["path"])
	}
	if entries, err := os.ReadDir(reportsRoot); err == nil {
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "export-") {
				t.Fatalf("ephemeral export directory leaked: %s", ent.Name())
			}
		}
	}

	// 2. Export with explicit `out` (persistent report-<jobID>): directory is preserved.
	persistentDir := filepath.Join(reportsRoot, "report-job-exp")
	persistedOut, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           stateDir,
		runPaths:           []string{runDir},
		out:                persistentDir,
		allowedInputRoots:  []string{stateDir},
		allowedOutputRoots: []string{reportsRoot},
	})
	if rpcErr != nil {
		t.Fatalf("persistent exportReportDirect failed: %+v", rpcErr)
	}
	persistedPath, _ := persistedOut["path"].(string)
	wantFile := filepath.Join(persistentDir, "studio.json")
	gotInfo, gotErr := os.Stat(persistedPath)
	wantInfo, wantErr := os.Stat(wantFile)
	if persistedOut["report"] == nil || gotErr != nil || wantErr != nil || !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("expected persisted report payload and valid path %q, got path=%q err=%v", wantFile, persistedPath, gotErr)
	}

	// 3. Reading existing persistent report without `out`: returns report and preserves report-<jobID>.
	readOut, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           stateDir,
		reportPath:         persistentDir,
		allowedInputRoots:  []string{stateDir},
		allowedOutputRoots: []string{reportsRoot},
	})
	if rpcErr != nil {
		t.Fatalf("read existing report failed: %+v", rpcErr)
	}
	if readOut["report"] == nil {
		t.Fatalf("expected existing report payload, got %+v", readOut)
	}
	if _, err := os.Stat(filepath.Join(persistentDir, "studio.json")); err != nil {
		t.Fatalf("persistent studio.json must remain intact after read: %v", err)
	}
}
