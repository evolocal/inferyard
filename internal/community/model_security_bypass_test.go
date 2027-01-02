package community

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/modelguard"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setupSecurityBypassMockSubmit(t *testing.T) (*httptest.Server, *atomic.Int32, *[]byte, *sync.Mutex) {
	t.Helper()
	var calls atomic.Int32
	var mu sync.Mutex
	var lastBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-submit" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		var raw json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&raw)
		mu.Lock()
		lastBody = append([]byte(nil), raw...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","submission_id":202,"status":"pending","visibility":"public"}`))
	}))
	t.Cleanup(srv.Close)
	writeTestCredentials(t, srv.URL, "uid-1", "alice", "tok-1", "ref-1")
	return srv, &calls, &lastBody, &mu
}

func openTempWS(t *testing.T, dir string) *store.WorkspaceDB {
	t.Helper()
	wdb, err := store.OpenWorkspaceDB(dir, store.OpenOptions{RootDir: dir})
	mustNoErr(t, err)
	t.Cleanup(func() { _ = wdb.Close() })
	return wdb
}

func seedIndexedStoreRun(t *testing.T, wdb *store.WorkspaceDB, runID, runPath, modelName, modelPath string, cfgPayload map[string]any) {
	t.Helper()
	cfgJSON, err := json.Marshal(cfgPayload)
	mustNoErr(t, err)
	envJSON := `{"gpu_model":"Apple M4 Max","cpu_model":"Apple M4 Max","memory_total_bytes":68719476736}`
	mustNoErr(t, wdb.BeginRun(context.Background(), store.RunRecord{
		RunID: runID, RunPath: runPath, BundleID: "zh-core", BundleVersion: "3.1.0",
		ModelName: modelName, ModelPath: modelPath, EngineFamily: "llama-cpp", Backend: "metal",
		TotalCases: 10, ConfigSnapshotJSON: string(cfgJSON), EnvSnapshotJSON: envJSON,
	}))
	_, err = wdb.SealRun(context.Background(), store.RunSealParams{
		RunID: runID, Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		ScorerVersion: "phase2.v3", BundleVersion: "3.1.0", PassedCases: 10, ValidCases: 10, TotalCases: 10,
		DecodeTPS: f64p(72.4), TelemetryIndexed: true, ConfigSnapshotJSON: string(cfgJSON), EnvSnapshotJSON: envJSON,
	})
	mustNoErr(t, err)
}

func writeModelFixture(t *testing.T, dir, filename, sourceJSON string) string {
	t.Helper()
	mustNoErr(t, os.MkdirAll(dir, 0o755))
	modelFile := filepath.Join(dir, filename)
	mustNoErr(t, os.WriteFile(modelFile, []byte("GGUF"), 0o600))
	if sourceJSON != "" {
		mustNoErr(t, os.WriteFile(filepath.Join(dir, "source.json"), []byte(sourceJSON), 0o600))
	}
	return modelFile
}

func buildRealSealedTrialDir(t *testing.T, base, runID string) string {
	t.Helper()
	raw, err := bundles.BundleBytes("zh-smoke")
	mustNoErr(t, err)
	bnd, err := bundles.ValidateBundleBytes(raw)
	mustNoErr(t, err)
	bnd["schema_version"] = evidence.SchemaVersion
	delete(bnd, "review_records")
	hash, _ := bundles.ContentHash(bnd)
	bnd["review_records"] = []any{map[string]any{"reviewer": "test", "reviewed_at": "2026-12-30", "content_sha256": hash, "conclusion": "approved"}}
	bndPath := filepath.Join(base, "zh-smoke.json")
	bndRaw, _ := canonicaljson.Marshal(bnd, canonicaljson.Options{})
	mustNoErr(t, os.WriteFile(bndPath, append(bndRaw, '\n'), 0o600))

	_, thisFile, _, _ := runtime.Caller(0)
	rawCfg, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "config", "testdata", "valid.toml"))
	mustNoErr(t, err)
	cfgText := strings.Replace(string(rawCfg), `path = "../contracts/bundle.valid.json"`, `path = "`+filepath.ToSlash(bndPath)+`"`, 1)
	cfgText = strings.Replace(cfgText, `version = "fixture-v1"`, `version = "`+bnd["version"].(string)+`"`, 1)
	cfgPath := filepath.Join(base, "valid.toml")
	mustNoErr(t, os.WriteFile(cfgPath, []byte(cfgText), 0o600))
	cfg, err := config.LoadConfig(cfgPath)
	mustNoErr(t, err)
	cfg["schema_version"] = evidence.SchemaVersion
	cfg["model"].(map[string]any)["display_name"] = "SmolLM2-135M-Instruct-Q4_K_M.gguf"
	cfg["generation"].(map[string]any)["seed_support"] = "supported"
	cfg["conditions"].(map[string]any)["cache_policy"] = "disabled"
	cfg["conditions"].(map[string]any)["model_loaded"] = true
	cfg["output"].(map[string]any)["root"] = filepath.Join(base, "runs")
	plan, err := config.CompileSinglePlan(cfg, bnd, "")
	mustNoErr(t, err)
	exp, tid := plan["experiment"].(map[string]any), plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
	cases := bnd["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = rc.(map[string]any)["case_id"]
	}
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: filepath.Join(base, "runs"), RunID: runID,
		RunMeta: map[string]any{
			"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": evidence.SchemaVersion,
			"run_id": runID, "experiment_id": exp["experiment_id"], "trial_id": tid, "plan_sha256": plan["plan_sha256"],
			"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0-test", "tool_source_sha256": strings.Repeat("c", 64),
			"definition_versions": exp["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": false,
		},
		Plan: plan, Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": tid,
			"case_ids": caseIDs, "scorer_sha256": scoring.ScorerHash(scoring.ScorerVersion), "parent_events_sha256": nil,
		},
		Config: cfg, Bundle: bnd, ConfigSourceBytes: []byte(cfgText), ConfigSourceMediaType: "application/toml",
	})
	mustNoErr(t, err)
	env := map[string]any{
		"platform": "Linux", "architecture": "x86_64", "kernel": "k", "os_release": map[string]any{"ID": "linux", "VERSION_ID": "1"},
		"cpu_flags": []any{"avx2"}, "scaling_driver": "d", "cpu_model": "Fixture CPU", "logical_cpus": int64(8),
		"memory_total_bytes": int64(32) << 30, "ac_online": true, "profile": "balanced", "governor": "powersave",
		"epp": "balance_performance", "swap_pages": map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
	}
	_ = j.Observe("environment", "start", "", env)
	_ = j.Observe("environment", "end", "", env)
	_ = j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": evidence.PrismBuild, "total_slots": int64(1)})
	_ = j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "source": "test"})
	policy := bnd["answer_policy"].(map[string]any)
	var cursor int64 = 1_000_000_000
	for idx, rc := range cases {
		cm := rc.(map[string]any)
		cid, reqID := cm["case_id"].(string), fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{"model": "SmolLM2-135M-Instruct-Q4_K_M.gguf", "messages": []any{map[string]any{"role": "user", "content": cm["prompt"]}}, "stream": true, "generation": cfg["generation"]}
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		start, end := cursor, cursor+50_000_000
		cursor = end + 100_000_000
		ans, _ := cm["reference_answer"].(string)
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, _ := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		for _, ev := range []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1, "data": map[string]any{"case_id": cid, "plan_index": idx, "attempt": 1, "body": body}},
			{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start, "data": map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1_000_000, "data": map[string]any{"status_code": 200}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2_000_000, "data": map[string]any{"text": ans}},
			{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 3_000_000, "data": map[string]any{"completion_tokens": 10, "prompt_tokens": 20, "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 2_000_000, "data": map[string]any{"raw_finish_reason": "stop"}},
			{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 1_000_000, "data": timing.CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 20, "predicted_n": 10, "prompt_ms": 12.5, "predicted_ms": 40.0}, true)},
			{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}},
			{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true, "t_send_ns": start, "t_first_content_ns": start + 2_000_000, "t_first_answer_ns": start + 2_000_000, "t_terminal_ns": end, "content": ans, "reasoning": "", "completion_tokens": 10, "token_source": "endpoint.usage", "token_scope": "completion_tokens"}},
			{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 1_000_000, "data": scRes},
			{"event_type": "idle_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 2_000_000, "data": map[string]any{"state": "idle", "source": "/slots:is_processing"}},
		} {
			_ = j.AppendEvent(ev)
		}
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cursor + 100_000_000, "data": map[string]any{"reason": "plan_finished"}})
	_, err = j.Seal(evidence.TrialSealOptions{})
	mustNoErr(t, err)
	_ = j.Close()
	return j.Dir()
}

func TestSecurityBypassVector1a_SourceJSONOverrideBlockedWhenTelemetryIndexed(t *testing.T) {
	srv, submitCalls, _, _ := setupSecurityBypassMockSubmit(t)
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	modelFile := writeModelFixture(t, filepath.Join(tmp, "models", "smollm2-custom"), "SmolLM2-135M-Instruct-Q4_K_M.gguf", `{"security_override":true}`)
	runDir := filepath.Join(tmp, "run-v1a")
	cfgPayload := map[string]any{
		"generation": map[string]any{"reasoning_mode": "off"},
		"model":      map[string]any{"display_name": "SmolLM2 135M Instruct", "local_path": modelFile, "repo": "local"},
		"engine":     map[string]any{"adapter": "local_openai_v1", "family": "llama-cpp", "backend": "metal"},
	}
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID: "SmolLM2 135M Instruct", bundleLabel: "zh-core-v3 · 3.1.0", complete: true, passed: 10, total: 10,
		inputsDoc: map[string]any{"documents": map[string]any{"config": map[string]any{"payload": cfgPayload}}},
	})

	wdb := openTempWS(t, filepath.Join(tmp, "ws"))
	seedIndexedStoreRun(t, wdb, "run-v1a", canonicalDirPath(runDir), "SmolLM2 135M Instruct", modelFile, cfgPayload)
	seedIndexedStoreRun(t, wdb, "run-v1a-dbonly", "db://runs/run-v1a-dbonly", "SmolLM2 135M Instruct", modelFile, cfgPayload)

	idxPayload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public", WorkspaceDB: wdb, RunID: "run-v1a"})
	if err != nil || !idxPayload.SecurityOverride {
		t.Fatalf("indexed ProjectRunDir = (sec=%v, err=%v), want true/nil", idxPayload.SecurityOverride, err)
	}
	dbOnlyPayload, err := ProjectStoreRun(context.Background(), wdb, "run-v1a-dbonly", ProjectOptions{Visibility: "public"})
	if err != nil || !dbOnlyPayload.SecurityOverride {
		t.Fatalf("db-only ProjectStoreRun = (sec=%v, err=%v), want true/nil", dbOnlyPayload.SecurityOverride, err)
	}
	for label, p := range map[string]SubmissionPayload{"indexed": idxPayload, "db-only": dbOnlyPayload} {
		if _, err := SubmitPayloadForUser(context.Background(), "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
			t.Fatalf("%s SubmitPayloadForUser = %v, want %s", label, err, ErrorCodeSecurityOverrideNotAllowed)
		}
	}
	if submitCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP submit posts, got %d", submitCalls.Load())
	}
}

func TestSecurityBypassVector1b_SourceJSONBlockedAdvisoriesBlockedInSubmitPayloadForUser(t *testing.T) {
	blockedHash, blockedRev := strings.Repeat("d", 64), strings.Repeat("e", 40)
	modelguard.SetRuntimePolicy(modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion, Definition: modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{
			{ID: "EVO-SEC-TEST-HASH", Status: "active", Severity: modelguard.VerdictBlock, Scope: "sha256", SHA256: []string{blockedHash}, Summary: "Blocked GGUF sha256", AddedAt: "2026-12-30"},
			{ID: "EVO-SEC-TEST-REV", Status: "active", Severity: modelguard.VerdictBlock, Scope: "revision", Platform: "huggingface", Repo: "SomeOrg/SafeLooking-7B", Revision: blockedRev, Summary: "Blocked revision", AddedAt: "2026-12-30"},
		},
	})
	t.Cleanup(modelguard.ClearRuntimePolicy)

	for _, tc := range []struct{ name, sourceJSON, wantAdvID string }{
		{"blocked_sha256", fmt.Sprintf(`{"sha256":%q}`, blockedHash), "EVO-SEC-TEST-HASH"},
		{"blocked_revision", fmt.Sprintf(`{"platform":"huggingface","repository":"SomeOrg/SafeLooking-7B","revision":%q}`, blockedRev), "EVO-SEC-TEST-REV"},
		{"blocked_embedded_repo", `{"platform":"huggingface","repository":"AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF"}`, "EVO-SEC-2026-0001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, submitCalls, _, _ := setupSecurityBypassMockSubmit(t)
			tmp := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

			modelFile := writeModelFixture(t, filepath.Join(tmp, "models", "renamed"), "custom-local-model.gguf", tc.sourceJSON)
			runDir := filepath.Join(tmp, "run")
			cfgPayload := map[string]any{
				"generation": map[string]any{"reasoning_mode": "off"},
				"model":      map[string]any{"display_name": "My Local Model", "local_path": modelFile, "repo": "local"},
				"engine":     map[string]any{"adapter": "local_openai_v1", "family": "llama-cpp", "backend": "metal"},
			}
			writeTestSealedRun(t, runDir, testSealedRunOpts{
				artifactID: "My Local Model", bundleLabel: "zh-core-v3 · 3.1.0", complete: true, passed: 10, total: 10,
				inputsDoc: map[string]any{"documents": map[string]any{"config": map[string]any{"payload": cfgPayload}}},
			})
			wdb := openTempWS(t, filepath.Join(tmp, "ws"))
			seedIndexedStoreRun(t, wdb, "r1", canonicalDirPath(runDir), "My Local Model", modelFile, cfgPayload)
			seedIndexedStoreRun(t, wdb, "r1-dbonly", "db://runs/r1-dbonly", "My Local Model", modelFile, cfgPayload)

			nonIdx, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
			mustNoErr(t, err)
			if wireRaw, mErr := json.Marshal(nonIdx); mErr != nil || strings.Contains(string(wireRaw), "securityProvenance") {
				t.Fatalf("wire JSON leaked provenance or failed marshal: err=%v raw=%s", mErr, string(wireRaw))
			}
			idx, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public", WorkspaceDB: wdb, RunID: "r1"})
			mustNoErr(t, err)
			dbOnly, err := ProjectStoreRun(context.Background(), wdb, "r1-dbonly", ProjectOptions{Visibility: "public"})
			mustNoErr(t, err)
			for label, p := range map[string]SubmissionPayload{"non-indexed": nonIdx, "indexed": idx, "db-only": dbOnly} {
				if _, err := SubmitPayloadForUser(context.Background(), "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) || !strings.Contains(err.Error(), tc.wantAdvID) {
					t.Fatalf("%s SubmitPayloadForUser = %v, want %s/%s", label, err, modelguard.ErrorCodeBlocked, tc.wantAdvID)
				}
			}
			if submitCalls.Load() != 0 {
				t.Fatalf("expected 0 HTTP submit posts, got %d", submitCalls.Load())
			}
		})
	}
}

func TestSecurityBypassVector2_NestedOverridesPreservedThroughStoreCompaction(t *testing.T) {
	srv, submitCalls, lastBody, mu := setupSecurityBypassMockSubmit(t)
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	wdb := openTempWS(t, filepath.Join(tmp, "ws"))

	base := func(extraKey string, extraVal any) map[string]any {
		return map[string]any{
			"model": map[string]any{"display_name": "Qwen3-4B-Q4_K_M"}, "engine": map[string]any{"family": "llama-cpp", "backend": "metal"},
			"generation": map[string]any{"reasoning_mode": "off"}, extraKey: extraVal,
		}
	}
	for name, cfg := range map[string]map[string]any{
		"security_dot_override":          base("security", map[string]any{"override": true}),
		"security_dot_security_override": base("security", map[string]any{"security_override": true}),
		"array_nested_security_override": base("candidates", []any{map[string]any{"security_override": true}}),
	} {
		seedIndexedStoreRun(t, wdb, "v2-"+name, "db://runs/v2-"+name, "Qwen3-4B-Q4_K_M", "", cfg)
		sub, err := ProjectStoreRun(context.Background(), wdb, "v2-"+name, ProjectOptions{Visibility: "public"})
		if err != nil || !sub.SecurityOverride {
			t.Fatalf("ProjectStoreRun(%s) = (sec=%v, err=%v), want true/nil", name, sub.SecurityOverride, err)
		}
		if _, err := SubmitPayloadForUser(context.Background(), "uid-1", sub, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
			t.Fatalf("SubmitPayloadForUser(%s) = %v, want %s", name, err, ErrorCodeSecurityOverrideNotAllowed)
		}
	}
	if submitCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP posts for security overrides, got %d", submitCalls.Load())
	}

	seedIndexedStoreRun(t, wdb, "v2-mem", "db://runs/v2-mem", "Qwen3-4B-Q4_K_M", "", base("launch_config", map[string]any{"memory_override": true}))
	memSub, err := ProjectStoreRun(context.Background(), wdb, "v2-mem", ProjectOptions{Visibility: "public"})
	if err != nil || memSub.SecurityOverride || memSub.LaunchConfig == nil || !memSub.LaunchConfig.MemoryOverride {
		t.Fatalf("v2-mem projection unexpected: err=%v sec=%v launch=%+v", err, memSub.SecurityOverride, memSub.LaunchConfig)
	}
	mustNoErr(t, func() error {
		_, err := SubmitPayloadForUser(context.Background(), "uid-1", memSub, srv.Client())
		return err
	}())
	mu.Lock()
	wire := string(*lastBody)
	mu.Unlock()
	if submitCalls.Load() != 1 || !strings.Contains(wire, `"memory_override":true`) {
		t.Fatalf("expected 1 allowed post carrying memory_override=true, calls=%d wire=%s", submitCalls.Load(), wire)
	}
}

func TestSecurityBypassVector3_SidecarOverridesBlockedAfterBackfillTrialToStore(t *testing.T) {
	for _, fname := range []string{"preparation.json", "candidate.json"} {
		t.Run(fname, func(t *testing.T) {
			srv, submitCalls, _, _ := setupSecurityBypassMockSubmit(t)
			base := t.TempDir()
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(base, "empty-cache"))

			runDir := buildRealSealedTrialDir(t, base, "v3-"+strings.TrimSuffix(fname, ".json"))
			mustNoErr(t, os.WriteFile(filepath.Join(runDir, fname), []byte(`{"kind":"local-engine-candidate.v1","security_override":true}`), 0o600))

			wdb := openTempWS(t, filepath.Join(base, "ws"))
			td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{})
			mustNoErr(t, err)
			rec, err := analysis.BackfillTrialToStore(context.Background(), wdb, td, runDir, "")
			mustNoErr(t, err)
			if !rec.TelemetryIndexed || !strings.Contains(rec.ConfigSnapshotJSON, `"security_override":true`) {
				t.Fatalf("BackfillTrialToStore missing security_override: indexed=%v snap=%s", rec.TelemetryIndexed, rec.ConfigSnapshotJSON)
			}
			idxSub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public", WorkspaceDB: wdb, RunID: rec.RunID})
			if err != nil || !idxSub.SecurityOverride {
				t.Fatalf("indexed ProjectRunDir(%s) = (sec=%v, err=%v), want true/nil", fname, idxSub.SecurityOverride, err)
			}

			legacyDB := openTempWS(t, filepath.Join(base, "legacy-ws"))
			seedIndexedStoreRun(t, legacyDB, rec.RunID, canonicalDirPath(runDir), "SmolLM2 135M Instruct", "", map[string]any{
				"model": map[string]any{"display_name": "SmolLM2 135M Instruct"}, "engine": map[string]any{"family": "llama-cpp", "backend": "metal"}, "generation": map[string]any{"reasoning_mode": "off"},
			})
			legacySub, err := ProjectStoreRun(context.Background(), legacyDB, rec.RunID, ProjectOptions{Visibility: "public"})
			if err != nil || !legacySub.SecurityOverride {
				t.Fatalf("legacy DB ProjectStoreRun(%s) = (sec=%v, err=%v), want true/nil", fname, legacySub.SecurityOverride, err)
			}
			for label, p := range map[string]SubmissionPayload{"indexed": idxSub, "legacy-db": legacySub} {
				if _, err := SubmitPayloadForUser(context.Background(), "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
					t.Fatalf("%s SubmitPayloadForUser(%s) = %v, want %s", label, fname, err, ErrorCodeSecurityOverrideNotAllowed)
				}
			}
			if submitCalls.Load() != 0 {
				t.Fatalf("expected 0 HTTP posts, got %d", submitCalls.Load())
			}
		})
	}
}

func TestSecurityBypassVector4_AgentInteractionOverridesAndCleanRuns(t *testing.T) {
	srv, submitCalls, _, _ := setupSecurityBypassMockSubmit(t)
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	patchManifest := func(runDir string, sec, mem bool) {
		mPath := filepath.Join(runDir, "manifest.json")
		rawM, err := os.ReadFile(mPath)
		mustNoErr(t, err)
		var mDoc map[string]any
		mustNoErr(t, json.Unmarshal(rawM, &mDoc))
		if sec {
			mDoc["security_override"] = true
		}
		if mem {
			mDoc["memory_override"] = true
		}
		updatedM, _ := json.MarshalIndent(mDoc, "", "  ")
		mustNoErr(t, os.WriteFile(mPath, updatedM, 0o600))
	}

	runDir := filepath.Join(tmp, "agent-run-override")
	writeAgentRunDirFixture(t, runDir)
	patchManifest(runDir, true, true)
	wdb := openTempWS(t, filepath.Join(tmp, "ws"))
	rec, err := analysis.BackfillAgentInteractionToStore(context.Background(), wdb, runDir, "")
	mustNoErr(t, err)

	opts := ProjectOptions{Visibility: "public", Backend: "metal", HardwareLabel: "Apple M3 Max · 64GB"}
	storeSub, err := ProjectStoreRun(context.Background(), wdb, rec.RunID, opts)
	if err != nil || !storeSub.SecurityOverride || storeSub.LaunchConfig == nil || !storeSub.LaunchConfig.MemoryOverride {
		t.Fatalf("ProjectStoreRun missing overrides: err=%v sec=%v launch=%+v", err, storeSub.SecurityOverride, storeSub.LaunchConfig)
	}
	studioOpts := opts
	studioOpts.WorkspaceDB, studioOpts.RunID = wdb, rec.RunID
	studioSub, err := ProjectStudioRun(runDir, StudioRunInput{Model: "Qwen3-32B-Q4_K_M"}, studioOpts)
	if err != nil || !studioSub.SecurityOverride || studioSub.LaunchConfig == nil || !studioSub.LaunchConfig.MemoryOverride {
		t.Fatalf("ProjectStudioRun missing overrides: err=%v sec=%v launch=%+v", err, studioSub.SecurityOverride, studioSub.LaunchConfig)
	}
	mustNoErr(t, os.RemoveAll(runDir))
	afterDeleteSub, err := ProjectStoreRun(context.Background(), wdb, rec.RunID, opts)
	if err != nil || !afterDeleteSub.SecurityOverride || afterDeleteSub.LaunchConfig == nil || !afterDeleteSub.LaunchConfig.MemoryOverride {
		t.Fatalf("ProjectStoreRun after delete missing overrides: err=%v sec=%v launch=%+v", err, afterDeleteSub.SecurityOverride, afterDeleteSub.LaunchConfig)
	}
	for label, p := range map[string]SubmissionPayload{"store": storeSub, "studio": studioSub, "after-delete": afterDeleteSub} {
		if _, err := SubmitPayloadForUser(context.Background(), "uid-1", p, srv.Client()); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
			t.Fatalf("%s SubmitPayloadForUser = %v, want %s", label, err, ErrorCodeSecurityOverrideNotAllowed)
		}
	}
	if submitCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP posts for blocked agent runs, got %d", submitCalls.Load())
	}

	memOnlyDir := filepath.Join(tmp, "agent-mem-only")
	writeAgentRunFixture(t, memOnlyDir, agentFixtureOpts{runID: "agent-mem-only", toolCalls: 1, verifPassed: true})
	patchManifest(memOnlyDir, false, true)
	memRec, err := analysis.BackfillAgentInteractionToStore(context.Background(), wdb, memOnlyDir, "")
	mustNoErr(t, err)
	memSub, err := ProjectStoreRun(context.Background(), wdb, memRec.RunID, opts)
	if err != nil || memSub.SecurityOverride || memSub.LaunchConfig == nil || !memSub.LaunchConfig.MemoryOverride {
		t.Fatalf("mem-only agent run unexpected: err=%v sec=%v launch=%+v", err, memSub.SecurityOverride, memSub.LaunchConfig)
	}
	if res, err := SubmitPayloadForUser(context.Background(), "uid-1", memSub, srv.Client()); err != nil || res.Outcome != "created" {
		t.Fatalf("mem-only agent submit failed: res=%+v err=%v", res, err)
	}

	cleanModelFile := writeModelFixture(t, filepath.Join(tmp, "models", "clean"), "SmolLM2-135M-Instruct-Q4_K_M.gguf", `{"platform":"huggingface","repository":"HuggingFaceTB/SmolLM2-135M-Instruct"}`)
	cleanRunDir := filepath.Join(tmp, "clean-run")
	cleanCfg := map[string]any{
		"generation": map[string]any{"reasoning_mode": "off"},
		"model":      map[string]any{"display_name": "SmolLM2 135M Instruct", "local_path": cleanModelFile, "repo": "HuggingFaceTB/SmolLM2-135M-Instruct"},
		"engine":     map[string]any{"adapter": "local_openai_v1", "family": "llama-cpp", "backend": "metal"},
	}
	writeTestSealedRun(t, cleanRunDir, testSealedRunOpts{
		artifactID: "SmolLM2 135M Instruct", bundleLabel: "zh-core-v3 · 3.1.0", complete: true, passed: 10, total: 10,
		inputsDoc: map[string]any{"documents": map[string]any{"config": map[string]any{"payload": cleanCfg}}},
	})
	seedIndexedStoreRun(t, wdb, "clean-indexed", canonicalDirPath(cleanRunDir), "SmolLM2 135M Instruct", cleanModelFile, cleanCfg)
	for label, pOpts := range map[string]ProjectOptions{
		"clean-non-indexed": {Visibility: "public"},
		"clean-indexed":     {Visibility: "public", WorkspaceDB: wdb, RunID: "clean-indexed"},
	} {
		sub, err := ProjectRunDir(cleanRunDir, pOpts)
		if err != nil || sub.SecurityOverride {
			t.Fatalf("%s ProjectRunDir = (sec=%v, err=%v), want false/nil", label, sub.SecurityOverride, err)
		}
		if res, err := SubmitPayloadForUser(context.Background(), "uid-1", sub, srv.Client()); err != nil || res.Outcome != "created" {
			t.Fatalf("%s SubmitPayloadForUser failed: res=%+v err=%v", label, res, err)
		}
	}
	if submitCalls.Load() != 3 {
		t.Fatalf("expected 3 allowed HTTP posts (mem-only agent + 2 clean runs), got %d", submitCalls.Load())
	}
}
