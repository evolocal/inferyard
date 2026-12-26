package analysis

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func TestDistributionAndRequestTiming(t *testing.T) {
	empty := Distribution(nil)
	if empty["min"] != nil || empty["p50"] != nil || empty["p95"] != nil || empty["p95_reason"] != "insufficient_samples" {
		t.Fatalf("empty dist must preserve null: %#v", empty)
	}
	vals25 := make([]float64, 25)
	for i := range vals25 {
		vals25[i] = float64(i + 1)
	}
	d25 := Distribution(vals25, 2)
	if d25["min"] != 1.0 || d25["p50"] != 13.0 || d25["p95"] != 24.0 || d25["p95_exploratory"] != true || d25["excluded"] != 2 {
		t.Fatalf("unexpected d25: %#v", d25)
	}

	row := map[string]any{
		"execution_state": "completed", "t_send_ns": int64(1_000_000), "t_first_content_ns": int64(11_000_000), "t_first_answer_ns": int64(21_000_000),
		"t_terminal_ns": int64(101_000_000), "completion_tokens": int64(50),
		"token_source": "endpoint.usage", "token_scope": "completion_tokens",
		"arrival_capture":       map[string]any{"streaming": true},
		"block_arrivals":        []map[string]any{{"monotonic_ns": int64(11_000_000)}, {"monotonic_ns": int64(11_000_000)}, {"monotonic_ns": int64(21_000_000)}},
		"engine_build_verified": true,
		"engine_timings": []map[string]any{{
			"definition": timing.Definition, "final": true, "speculative": false,
			"prompt_n": int64(100), "prompt_ms": 200.0, "predicted_n": int64(50), "predicted_ms": 500.0, "cache_n": int64(0),
		}},
	}
	tm := RequestTiming(row)
	if asMap(tm["L01"])["value"] != 10.0 || asMap(tm["L02"])["value"] != 20.0 || asMap(tm["L03"])["value"] != 100.0 ||
		asMap(tm["L04"])["value"] != 500.0 || asMap(tm["L06"])["value"] != 500.0 || asMap(tm["L07"])["value"] != 98.0 {
		t.Fatalf("unexpected timing metrics: %#v", tm)
	}
	// Missing fields remain explicit nil, never 0.
	miss := RequestTiming(map[string]any{"t_send_ns": int64(10), "t_terminal_ns": int64(20)})
	if asMap(miss["L01"])["value"] != nil || asMap(miss["L04"])["value"] != nil || asMap(miss["L05"])["reason"] != "evidence_missing" {
		t.Fatalf("missing timing must stay nil: %#v", miss)
	}
}

func TestQualityObservationsThroughputAndFirstBody(t *testing.T) {
	sha := strings.Repeat("a", 64)
	validScore := func(cat, state string) map[string]any {
		return map[string]any{
			"schema_version": SchemaVersion, "category": cat, "scorer_id": "s", "scorer_version": "1", "scorer_sha256": sha,
			"quality_state": state, "format_ok": true, "content_ok": true, "json_parse_ok": nil, "schema_ok": nil,
			"rule_results": []map[string]any{}, "field_results": []map[string]any{}, "constraint_results": []map[string]any{},
			"expected_label": nil, "predicted_label": nil, "explanation": "ok", "reason": nil,
		}
	}
	if err := ValidateScoreDocument(validScore("math", "pass")); err != nil {
		t.Fatalf("valid score rejected: %v", err)
	}
	badScore := validScore("performance", "pass")
	if err := ValidateScoreDocument(badScore); err == nil {
		t.Fatal("expected performance/pass score error")
	}
	cases := []map[string]any{{"case_id": "m1", "category": "math"}, {"case_id": "q1", "category": "qa"}}
	reqs := []map[string]any{
		{"case_id": "m1", "request_id": "r1", "category": "math", "execution_state": "completed", "quality_state": "pass",
			"score": validScore("math", "pass"), "t_send_ns": int64(0), "t_terminal_ns": int64(1_000_000_000),
			"completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
			"arrival_capture": map[string]any{"streaming": true},
			"block_arrivals":  []map[string]any{{"monotonic_ns": int64(1_000_000)}, {"monotonic_ns": int64(1_000_000)}, {"monotonic_ns": int64(6_000_000)}}},
		{"case_id": "q1", "request_id": "r2", "category": "qa", "execution_state": "completed", "quality_state": "fail",
			"score": validScore("qa", "fail"), "t_send_ns": int64(1_000_000_000), "t_terminal_ns": int64(2_000_000_000),
			"completion_tokens": int64(30), "token_source": "endpoint.usage", "token_scope": "completion_tokens"},
	}
	q, err := SummarizeQuality(cases, reqs, true)
	if err != nil || asMap(q["Q07"])["value"] != 1.0 || asMap(q["Q06"])["value"] != 0.0 {
		t.Fatalf("SummarizeQuality unexpected: err=%v q=%#v", err, q)
	}
	run := map[string]any{"run_id": "run-1", "trial_id": "t1", "definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v1", "comparison": "phase2.v1"}}
	obs, err := BuildObservations(run, "w1", cases, reqs, nil, true, false)
	if err != nil || len(obs) == 0 {
		t.Fatalf("BuildObservations err=%v n=%d", err, len(obs))
	}
	tp, err := ThroughputObservations(ThroughputInput{Run: run, WorkloadID: "w1", Complete: true, Thresholds: map[string]any{"e2e_latency_ms_max": 2000.0}}, reqs)
	if err != nil || len(tp) != 3 || tp[0]["value"] != 1.0 || tp[1]["value"] != 25.0 || tp[2]["value"] != 0.5 {
		t.Fatalf("ThroughputObservations unexpected: err=%v tp=%#v", err, tp)
	}
	itl, err := InterTokenObservations(run, "w1", reqs, nil, true)
	if err != nil || len(itl) != 4 || !slices.Contains(itl[0]["limitations"].([]string), "arrival_timestamps_batched") {
		t.Fatalf("InterTokenObservations unexpected: err=%v itl=%#v", err, itl)
	}
	// FirstBodyTimes skips empty <think></think> wrapper.
	fb := FirstBodyTimes([]map[string]any{
		{"event_type": "content", "request_id": "r1", "monotonic_ns": int64(10), "data": map[string]any{"text": "<think>"}},
		{"event_type": "content", "request_id": "r1", "monotonic_ns": int64(20), "data": map[string]any{"text": "</think>\n"}},
		{"event_type": "content", "request_id": "r1", "monotonic_ns": int64(30), "data": map[string]any{"text": "hello"}},
	})
	if fb["r1"] != 30 {
		t.Fatalf("FirstBodyTimes = %v, want 30", fb)
	}
}

func TestTokenTargetRepetitionWindowsCacheGPUAndBackfill(t *testing.T) {
	if got := EnvironmentGPUSummary(map[string]any{"backend": "cuda", "devices": []any{map[string]any{"name": "RTX 4090"}, map[string]any{"name": "RTX 4090"}}}); got != "2x RTX 4090" {
		t.Fatalf("EnvironmentGPUSummary = %q", got)
	}
	if got := EnvironmentGPUSummary(map[string]any{"backend": "not_used", "devices": []any{map[string]any{"name": "X"}}}); got != "" {
		t.Fatalf("ignored backend returned %q", got)
	}
	sha := strings.Repeat("b", 64)
	counts, err := BindTokenCounts([]string{"c1"}, map[string]any{
		"definition": TokenBudgetsDefinition,
		"entries": []map[string]any{{
			"phase": "formal", "case_id": "c1",
			"budget": map[string]any{"verification": "verified", "source": TokenSource, "input_tokens": int64(1000), "output_budget": int64(256), "template_prompt_sha256": sha},
		}},
	}, 256)
	if err != nil || counts["c1"]["actual_input_tokens"] != int64(1000) {
		t.Fatalf("BindTokenCounts err=%v counts=%#v", err, counts)
	}
	chk := CheckInputTarget(map[string]any{"input_target_tokens": int64(1005), "input_tolerance_tokens": int64(10)}, []string{"c1"}, counts)
	if chk["status"] != "matched" {
		t.Fatalf("CheckInputTarget = %#v", chk)
	}
	win, err := SummarizeWindows(map[string]any{"window_seconds": 1.0, "duration_seconds": 2.0, "min_completed_per_case_per_window": int64(1)}, []string{"c1"}, 0, []map[string]any{
		{"request_id": "r1", "case_id": "c1", "execution_state": "completed", "t_send_ns": int64(100), "t_terminal_ns": int64(200)},
		{"request_id": "r2", "case_id": "c1", "execution_state": "completed", "t_send_ns": int64(1_100_000_000), "t_terminal_ns": int64(1_100_000_200)},
	})
	if err != nil || len(asMapSlice(win["windows"])) != 2 {
		t.Fatalf("SummarizeWindows err=%v win=%#v", err, win)
	}
	plan := map[string]any{
		"plan_sha256": sha,
		"experiment":  map[string]any{"workloads": []map[string]any{{"workload_id": "w1", "repeats": int64(2), "protocol": map[string]any{"kind": "fixed", "case_ids": []string{"c1"}}}}},
		"trials":      []map[string]any{{"trial_id": "t1", "workload_id": "w1", "case_order": []string{"c1"}}, {"trial_id": "t2", "workload_id": "w1", "case_order": []string{"c1"}}},
	}
	mkTD := func(rid, tid string, durNS int64) *TrialData {
		return &TrialData{
			Run:      map[string]any{"run_id": rid, "trial_id": tid, "plan_sha256": sha, "relation": "initial"},
			Summary:  map[string]any{"completeness": "complete", "counts": map[string]any{}},
			Requests: []map[string]any{{"case_id": "c1", "category": "math", "execution_state": "completed", "quality_state": "pass", "t_send_ns": int64(0), "t_terminal_ns": durNS}},
		}
	}
	rep, err := ComputeRepetitionMetrics(plan, []*TrialData{mkTD("r1", "t1", 10_000_000), mkTD("r2", "t2", 20_000_000)})
	if err != nil || len(rep) != 1 || asMap(rep[0]["S03"])["value"] != 1.0 || asMap(rep[0]["S04"])["range_ms"] != 10.0 {
		t.Fatalf("ComputeRepetitionMetrics err=%v rep=%#v", err, rep)
	}
	prog, err := PlanProgress(plan, []*TrialData{mkTD("r1", "t1", 10_000_000)})
	if err != nil || prog[0]["status"] != "complete" || prog[1]["status"] != "not_started" {
		t.Fatalf("PlanProgress err=%v prog=%#v", err, prog)
	}
	if _, err := ResumeSelection(&TrialData{Requests: []map[string]any{{"case_id": "c1", "execution_state": "completed"}}}); err == nil {
		t.Fatal("expected ResumeSelection error when nothing unexecuted")
	}

	// Real sealed_run ReadTrial + VerifyRun + BackfillTrialToStore + CompactPlanMeta roundtrip.
	fixtureDir := filepath.Join("..", "reporting", "testdata", "sealed_run")
	ver, err := VerifyRun(fixtureDir)
	if err != nil || ver.ExitCode != 0 || ver.Status != "verified" {
		t.Fatalf("VerifyRun err=%v ver=%#v", err, ver)
	}
	td, err := ReadTrial(fixtureDir, ReadTrialOptions{})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	rec, err := BackfillTrialToStore(context.Background(), wdb, td, fixtureDir, "")
	if err != nil || !rec.Sealed || !rec.TelemetryIndexed || rec.PeakMemoryBytes == nil || *rec.PeakMemoryBytes <= 0 {
		t.Fatalf("BackfillTrialToStore err=%v rec=%+v", err, rec)
	}
	if meta := ParseCompactPlanMeta(MarshalCompactPlanMeta(td.Plan)); len(meta.Trials) == 0 {
		t.Fatalf("CompactPlanMeta roundtrip empty: %+v", meta)
	}
	if RunDirSignatureMTime(fixtureDir) == 0 {
		t.Fatal("expected positive RunDirSignatureMTime")
	}
}

func TestReadTrialAndVerifyRunRejectCorruptRequestBodies(t *testing.T) {
	fixture := filepath.Join("..", "reporting", "testdata", "sealed_run")
	prepareRun := func(t *testing.T, reqBodies []byte, dropManifest, dropReqBodies bool) string {
		t.Helper()
		dir := t.TempDir()
		entries, err := os.ReadDir(fixture)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(fixture, e.Name()))
			if err != nil {
				t.Fatalf("ReadFile %s: %v", e.Name(), err)
			}
			if err := os.WriteFile(filepath.Join(dir, e.Name()), raw, 0o600); err != nil {
				t.Fatalf("WriteFile %s: %v", e.Name(), err)
			}
		}
		man, err := evidence.ReadJSONObject(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatalf("ReadJSONObject manifest: %v", err)
		}
		files := asMap(man["files"])
		writeLog := func(logical string, payload []byte) {
			phys, ok := evidence.HasManifestFile(files, logical)
			if !ok {
				t.Fatalf("manifest missing %s", logical)
			}
			out := payload
			if strings.HasSuffix(phys, ".gz") {
				var b strings.Builder
				gz := gzip.NewWriter(&b)
				if _, err := gz.Write(payload); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
				out = []byte(b.String())
			}
			if err := os.WriteFile(filepath.Join(dir, phys), out, 0o600); err != nil {
				t.Fatal(err)
			}
			files[phys] = map[string]any{
				"sha256":  evidence.SHA256Bytes(out),
				"bytes":   int64(len(out)),
				"derived": false,
			}
		}
		// Zero request_started events ensures request-bodies.jsonl isn't visited by VerifyMessageSnapshotsWithEvents.
		writeLog("events.jsonl", nil)
		writeLog("memory.jsonl", nil)
		if dropReqBodies {
			if phys, ok := evidence.HasManifestFile(files, "request-bodies.jsonl"); ok {
				_ = os.Remove(filepath.Join(dir, phys))
			}
		} else {
			writeLog("request-bodies.jsonl", reqBodies)
		}
		if dropManifest {
			if err := os.Remove(filepath.Join(dir, "manifest.json")); err != nil {
				t.Fatal(err)
			}
		} else {
			manRaw, err := canonicaljson.MarshalCompact(man)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manRaw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	for name, payload := range map[string][]byte{
		"non_json_garbage":   []byte("{COMPLETELY_CORRUPT_NOT_JSON\n"),
		"invalid_record_obj": []byte(`{"bad":"prepared_request"}` + "\n"),
	} {
		t.Run("sealed_"+name, func(t *testing.T) {
			dir := prepareRun(t, payload, false, false)
			if _, err := ReadTrial(dir, ReadTrialOptions{}); !evidence.IsEvidenceCode(err, "invalid_prepared_request") {
				t.Fatalf("ReadTrial = %v, want invalid_prepared_request", err)
			}
			if res, err := VerifyRun(dir); !evidence.IsEvidenceCode(err, "invalid_prepared_request") || res.Status == "verified" {
				t.Fatalf("VerifyRun = (%+v, %v), want invalid_prepared_request", res, err)
			}
		})
	}

	t.Run("sealed_valid_empty_request_bodies", func(t *testing.T) {
		dir := prepareRun(t, nil, false, false)
		res, err := VerifyRun(dir)
		if err != nil || res.ExitCode != 0 || res.Status != "verified" {
			t.Fatalf("VerifyRun(empty valid request-bodies) = (%+v, %v), want verified", res, err)
		}
	})

	t.Run("unsealed_missing_request_bodies_allowed", func(t *testing.T) {
		dir := prepareRun(t, nil, true, true)
		res, err := VerifyRun(dir)
		if err != nil || res.Status != "partial" {
			t.Fatalf("VerifyRun(unsealed missing request-bodies) = (%+v, %v), want partial/nil", res, err)
		}
	})
}

func TestBackfillTrialToStoreReplacesOrphanCasesAndRejectsNonFiniteJSONAndBundleErrors(t *testing.T) {
	ctx := context.Background()
	wdb, err := store.OpenWorkspaceDB(t.TempDir(), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	// 1. Backfill must atomically replace stale orphan run_cases before sealing RunDigest.
	runID := "run-orphan-replace"
	if err := wdb.BeginRun(ctx, store.RunRecord{RunID: runID, ModelName: "m", EngineName: "e"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRunCases(ctx, []store.RunCaseRecord{
		{RunID: runID, Ord: 0, CaseID: "c0", ExecutionState: "completed", ResponseText: "stale-0"},
		{RunID: runID, Ord: 1, CaseID: "c1-stale", ExecutionState: "completed", ResponseText: "stale-1"},
		{RunID: runID, Ord: 2, CaseID: "c2-stale", ExecutionState: "completed", ResponseText: "stale-2"},
	}); err != nil {
		t.Fatal(err)
	}
	td := &TrialData{
		Root:           t.TempDir(),
		ManifestSealed: true,
		Run:            map[string]any{"run_id": runID, "trial_id": "t1", "kind": "run"},
		Plan:           map[string]any{},
		Selection:      map[string]any{"case_ids": []string{"c0"}},
		Config:         map[string]any{"engine": map[string]any{"adapter": "e"}, "model": map[string]any{"display_name": "m"}},
		Bundle:         map[string]any{"bundle_id": "b1", "cases": []map[string]any{{"case_id": "c0"}}},
		Requests: []map[string]any{{
			"case_id": "c0", "request_id": "r0", "category": "qa",
			"execution_state": "completed", "quality_state": "pass", "content": "fresh",
		}},
		Summary: map[string]any{"completeness": "complete", "stop_reason": "plan_finished"},
	}
	rec, err := BackfillTrialToStore(ctx, wdb, td, td.Root, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	storedCases, err := wdb.ListRunCases(ctx, runID, store.Budget{})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Sealed || len(storedCases) != 1 || storedCases[0].CaseID != "c0" || storedCases[0].ResponseText != "fresh" {
		t.Fatalf("stale orphan cases not replaced: rec=%+v cases=%+v", rec, storedCases)
	}
	gotRun, found, err := wdb.GetRun(ctx, runID)
	if err != nil || !found {
		t.Fatalf("GetRun: found=%v err=%v", found, err)
	}
	wantDigest, err := store.ComputeRunDigest(gotRun, storedCases)
	if err != nil || gotRun.RunDigest != wantDigest {
		t.Fatalf("RunDigest mismatch: got=%q want=%q err=%v", gotRun.RunDigest, wantDigest, err)
	}

	// 2. Empty Requests also wipes stale orphan cases on an unsealed run.
	runEmpty := "run-orphan-empty"
	if err := wdb.BeginRun(ctx, store.RunRecord{RunID: runEmpty, ModelName: "m", EngineName: "e"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRunCases(ctx, []store.RunCaseRecord{
		{RunID: runEmpty, Ord: 0, CaseID: "stale-a", ExecutionState: "completed"},
		{RunID: runEmpty, Ord: 1, CaseID: "stale-b", ExecutionState: "completed"},
	}); err != nil {
		t.Fatal(err)
	}
	tdEmpty := &TrialData{
		Root:           t.TempDir(),
		ManifestSealed: true,
		Run:            map[string]any{"run_id": runEmpty, "trial_id": "t2", "kind": "run"},
		Plan:           map[string]any{},
		Selection:      map[string]any{"case_ids": []string{}},
		Config:         map[string]any{"engine": map[string]any{"adapter": "e"}, "model": map[string]any{"display_name": "m"}},
		Bundle:         map[string]any{"bundle_id": "b1", "cases": []map[string]any{}},
		Requests:       nil,
		Summary:        map[string]any{"completeness": "incomplete", "stop_reason": "user_cancelled"},
	}
	if _, err := BackfillTrialToStore(ctx, wdb, tdEmpty, tdEmpty.Root, ""); err != nil {
		t.Fatalf("BackfillTrialToStore(empty cases): %v", err)
	}
	if afterEmpty, err := wdb.ListRunCases(ctx, runEmpty, store.Budget{}); err != nil || len(afterEmpty) != 0 {
		t.Fatalf("expected 0 cases after empty backfill, got %+v err=%v", afterEmpty, err)
	}

	// 3. Non-finite floats in Bundle, Config, Summary, Plan, Case score, or Telemetry fail cleanly before sealing.
	mkBaseTD := func(id string) *TrialData {
		return &TrialData{
			Root:           t.TempDir(),
			ManifestSealed: true,
			Run:            map[string]any{"run_id": id, "trial_id": "t-" + id, "kind": "run"},
			Plan:           map[string]any{},
			Selection:      map[string]any{"case_ids": []string{"c0"}},
			Config:         map[string]any{"engine": map[string]any{"adapter": "e"}, "model": map[string]any{"display_name": "m"}},
			Bundle:         map[string]any{"bundle_id": "b1", "cases": []map[string]any{}},
			Summary:        map[string]any{"completeness": "complete", "stop_reason": "plan_finished"},
		}
	}
	badCases := map[string]func(*TrialData){
		"bundle_nan":    func(x *TrialData) { x.Bundle["bad"] = math.NaN() },
		"config_inf":    func(x *TrialData) { x.Config["bad"] = math.Inf(1) },
		"summary_nan":   func(x *TrialData) { x.Summary["bad"] = math.NaN() },
		"plan_nan":      func(x *TrialData) { x.Plan["bad"] = math.NaN() },
		"case_score":    func(x *TrialData) { x.Requests = []map[string]any{{"case_id": "c0", "score": map[string]any{"x": math.NaN()}}} },
		"telemetry_nan": func(x *TrialData) { x.Samples = []map[string]any{{"metric_name": "cpu_pct", "value": math.NaN()}} },
	}
	for name, mutate := range badCases {
		t.Run(name, func(t *testing.T) {
			id := "run-bad-" + name
			badTD := mkBaseTD(id)
			mutate(badTD)
			if recBad, err := BackfillTrialToStore(ctx, wdb, badTD, badTD.Root, ""); err == nil || recBad.Sealed {
				t.Fatalf("expected marshal error for %s, got rec=%+v err=%v", name, recBad, err)
			}
			if _, found, err := wdb.GetRun(ctx, id); err != nil || found {
				t.Fatalf("failed backfill %s must not write run row: found=%v err=%v", name, found, err)
			}
		})
	}

	// 4. UpsertBundle failure is returned instead of silently sealing with empty BundleSHA256.
	closedDB, err := store.OpenWorkspaceDB(t.TempDir(), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = closedDB.Close()
	if _, err := BackfillTrialToStore(ctx, closedDB, mkBaseTD("run-closed-db"), t.TempDir(), ""); err == nil {
		t.Fatal("expected error from BackfillTrialToStore on closed DB")
	}
}

func TestThroughputGoodputAndMetricsRejectExtremeInputs(t *testing.T) {
	// 1. strictFiniteFloat / floatOf never leak NaN or Inf.
	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), float32(math.NaN()), float32(math.Inf(-1)), json.Number("NaN"), json.Number("Inf"), json.Number("1e400")} {
		if f, ok := strictFiniteFloat(bad); ok || f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			t.Fatalf("strictFiniteFloat(%v) = (%v, %v), want (0, false)", bad, f, ok)
		}
		if f := floatOf(bad); f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			t.Fatalf("floatOf(%v) = %v, want 0", bad, f)
		}
	}

	// 2. ThroughputObservations N02 keeps null + explicit missing_reason on missing/invalid/non-finite thresholds.
	run := map[string]any{
		"run_id": "run-1", "trial_id": "t1",
		"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v1", "comparison": "phase2.v1"},
	}
	reqs := []map[string]any{{
		"case_id": "m1", "request_id": "r1", "category": "math",
		"execution_state": "completed", "quality_state": "pass",
		"t_send_ns": int64(0), "t_terminal_ns": int64(50_000_000),
		"completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}}
	for _, tc := range []struct {
		name   string
		thresh map[string]any
		reason string
	}{
		{"nil_map", nil, "thresholds_not_preregistered"},
		{"empty_map", map[string]any{}, "thresholds_not_preregistered"},
		{"nil_value", map[string]any{"e2e_latency_ms_max": nil}, "thresholds_not_preregistered"},
		{"nan_value", map[string]any{"e2e_latency_ms_max": math.NaN()}, "invalid_goodput_threshold"},
		{"inf_value", map[string]any{"e2e_latency_ms_max": math.Inf(1)}, "invalid_goodput_threshold"},
		{"string_value", map[string]any{"e2e_latency_ms_max": "5000"}, "invalid_goodput_threshold"},
		{"zero_value", map[string]any{"e2e_latency_ms_max": 0.0}, "invalid_goodput_threshold"},
		{"negative_value", map[string]any{"e2e_latency_ms_max": -10.0}, "invalid_goodput_threshold"},
	} {
		items, err := ThroughputObservations(ThroughputInput{Run: run, WorkloadID: "w1", Complete: true, Thresholds: tc.thresh}, reqs)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		n02 := items[2]
		if n02["metric_id"] != "N02" || n02["status"] != "missing" || n02["value"] != nil || n02["missing_reason"] != tc.reason {
			t.Fatalf("%s: got N02=%#v, want missing/nil/%q", tc.name, n02, tc.reason)
		}
	}
	// Missing t_send_ns with present t_terminal_ns must not panic and reports no_formal_requests.
	if items, err := ThroughputObservations(ThroughputInput{Run: run, WorkloadID: "w1", Complete: true, Thresholds: map[string]any{"e2e_latency_ms_max": 2000.0}}, []map[string]any{
		{"case_id": "m1", "request_id": "r1", "execution_state": "completed", "t_terminal_ns": int64(50_000_000)},
	}); err != nil || items[0]["missing_reason"] != "no_formal_requests" || items[2]["value"] != nil {
		t.Fatalf("missing t_send_ns unexpected: (%#v, %v)", items, err)
	}

	// 3. Distribution filters NaN/Inf, counts them as excluded, and stays valid canonical JSON.
	dNaN := Distribution([]float64{10.0, math.NaN(), math.Inf(1), math.Inf(-1), 20.0})
	if dNaN["sample_count"] != 2 || dNaN["excluded"] != 3 || dNaN["min"] != 10.0 || dNaN["p50"] != 10.0 || dNaN["max"] != 20.0 {
		t.Fatalf("Distribution(NaN/Inf) = %#v", dNaN)
	}
	if _, err := canonicaljson.MarshalCompact(dNaN); err != nil {
		t.Fatalf("Distribution canonicaljson failed: %v", err)
	}
	dAllBad := Distribution([]float64{math.NaN(), math.Inf(1)})
	if dAllBad["sample_count"] != 0 || dAllBad["excluded"] != 2 || dAllBad["min"] != nil || dAllBad["p50"] != nil || dAllBad["max"] != nil {
		t.Fatalf("Distribution(all non-finite) = %#v", dAllBad)
	}

	// 4. RequestTiming rejects corrupt precomputed block_intervals and missing/non-monotonic block_arrivals.
	tmPre := RequestTiming(map[string]any{
		"t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000),
		"arrival_capture": map[string]any{"streaming": true},
		"block_intervals": map[string]any{"count": int64(5), "min_ms": math.NaN(), "p50_ms": nil, "max_ms": "corrupt"},
	})
	l05Pre := asMap(tmPre["L05"])
	distPre := asMap(l05Pre["distribution"])
	if l05Pre["reason"] != "invalid_timing" || distPre["sample_count"] != 0 || distPre["min"] != nil || distPre["p50"] != nil || distPre["max"] != nil {
		t.Fatalf("corrupt block_intervals must stay nil/invalid_timing: %#v", l05Pre)
	}
	for _, badArr := range [][]map[string]any{
		{{"monotonic_ns": int64(50_000_000)}, {"monotonic_ns": nil}},
		{{"monotonic_ns": int64(50_000_000)}, {"monotonic_ns": int64(10_000_000)}},
		{{"monotonic_ns": int64(-1)}, {"monotonic_ns": int64(10_000_000)}},
	} {
		tmArr := RequestTiming(map[string]any{
			"t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000),
			"arrival_capture": map[string]any{"streaming": true},
			"block_arrivals":  badArr,
		})
		l05Arr := asMap(tmArr["L05"])
		distArr := asMap(l05Arr["distribution"])
		if l05Arr["reason"] != "invalid_timing" || len(l05Arr["intervals"].([]any)) != 0 || distArr["sample_count"] != 0 || distArr["min"] != nil {
			t.Fatalf("invalid block_arrivals %#v must not fabricate latency: %#v", badArr, l05Arr)
		}
	}
	// Corrupt pooled block_intervals_summary in InterTokenObservations stays null + invalid_timing.
	itlBad, err := InterTokenObservations(run, "w1", reqs, nil, true, map[string]any{
		"interval_count": int64(5), "min_ms": math.NaN(), "p50_ms": nil, "max_ms": "bad",
	})
	if err != nil || len(itlBad) != 4 || itlBad[0]["value"] != nil || itlBad[0]["missing_reason"] != "invalid_timing" {
		t.Fatalf("InterTokenObservations(corrupt pooled) = (%#v, %v)", itlBad, err)
	}

	// 5. pythonMedian filters non-finite inputs instead of treating NaN as 0.0.
	if got := pythonMedian([]any{math.NaN(), 100.0}); got != 100.0 {
		t.Fatalf("pythonMedian([NaN, 100]) = %v, want 100.0", got)
	}
	if got := pythonMedian([]any{math.NaN(), 100.0, 200.0}); got != 150.0 {
		t.Fatalf("pythonMedian([NaN, 100, 200]) = %v, want 150.0", got)
	}
	if got := pythonMedian([]any{math.NaN(), math.Inf(1), math.Inf(-1)}); got != nil {
		t.Fatalf("pythonMedian(all non-finite) = %v, want nil", got)
	}
	if got := pythonMedian([]any{1e308, 1e308}); got != 1e308 {
		t.Fatalf("pythonMedian([1e308, 1e308]) = %v, want 1e308", got)
	}

	// 6. SummarizeWindows guards against non-finite, <=0, overflow, and excessive window counts.
	for _, tc := range []struct {
		name    string
		proto   map[string]any
		startNS int64
	}{
		{"width_overflow", map[string]any{"window_seconds": 1e12, "duration_seconds": 10.0, "min_completed_per_case_per_window": int64(1)}, 1000},
		{"dur_overflow", map[string]any{"window_seconds": 10.0, "duration_seconds": 1e12, "min_completed_per_case_per_window": int64(1)}, 1000},
		{"nan_width", map[string]any{"window_seconds": math.NaN(), "duration_seconds": 10.0}, 0},
		{"inf_dur", map[string]any{"window_seconds": 1.0, "duration_seconds": math.Inf(1)}, 0},
		{"start_overflow", map[string]any{"window_seconds": 1.0, "duration_seconds": 10.0}, math.MaxInt64 - 100},
		{"negative_start", map[string]any{"window_seconds": 1.0, "duration_seconds": 10.0}, -1},
		{"too_many_windows", map[string]any{"window_seconds": 1e-6, "duration_seconds": 10.0}, 0},
	} {
		if res, err := SummarizeWindows(tc.proto, []string{"c1"}, tc.startNS, nil); !evidence.IsEvidenceCode(err, "invalid_duration_window") {
			t.Fatalf("SummarizeWindows(%s) = (%#v, %v), want invalid_duration_window", tc.name, res, err)
		}
	}
	// Large valid width (> dur) terminates in a single non-negative window without int64 wrap.
	resOne, err := SummarizeWindows(map[string]any{"window_seconds": 5e9, "duration_seconds": 10.0, "min_completed_per_case_per_window": int64(1)}, []string{"c1"}, 1000, nil)
	if err != nil {
		t.Fatalf("SummarizeWindows(valid large width): %v", err)
	}
	wins := asMapSlice(resOne["windows"])
	if len(wins) != 1 || wins[0]["start_ns"] != int64(1000) || wins[0]["end_ns"] != int64(10_000_001_000) || wins[0]["full_width"] != false {
		t.Fatalf("unexpected single large-width window: %#v", wins)
	}
}
