package analysis

import (
	"compress/gzip"
	"context"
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
