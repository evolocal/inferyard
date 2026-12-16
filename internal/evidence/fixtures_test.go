package evidence

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
)

func repoRootDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func buildRealV2FixtureInputs(t *testing.T, outRoot, runID string) (map[string]any, map[string]any, map[string]any, map[string]any, map[string]any, []byte) {
	t.Helper()
	zeroHash := strings.Repeat("0", 64)
	cfgPath := filepath.Join(repoRootDir(t), "internal", "config", "testdata", "valid.toml")
	rawTOML, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read valid.toml: %v", err)
	}
	cfg := map[string]any{
		"schema_version": SchemaVersion,
		"device":         map[string]any{"id": "LAB-LOCAL-001", "client_position": "same_host_native"},
		"model": map[string]any{
			"display_name": "go-evidence-fixture", "repo": "fixture/local", "revision": "fixture-v1",
			"local_path": "fixture.gguf", "packing": "fixture", "template_path": "fixture.jinja",
			"template_sha256": zeroHash,
		},
		"engine": map[string]any{
			"adapter": "prism_llama_server_v1", "release": "fixture", "binary_path": "fixture-server",
			"binary_sha256": zeroHash, "runtime_library_manifest": "fixture-libraries.json",
			"startup_args": []any{}, "backend": "cpu",
		},
		"endpoint": map[string]any{
			"url": "http://127.0.0.1:8080", "server_pid": int64(12345),
			"process_start_ticks": int64(67890), "api_key_env": "LAB_BENCH_FIXTURE_TOKEN",
		},
		"bundle": map[string]any{"path": "bundle.json", "version": "fixture-v1"},
		"generation": map[string]any{
			"temperature": 0.7, "top_p": 0.8, "top_k": int64(20), "min_p": 0.0,
			"presence_penalty": 1.5, "repeat_penalty": 1.0, "seed": int64(42),
			"seed_support": "supported", "max_tokens": int64(512), "reasoning_mode": "off", "stop": []any{},
		},
		"conditions": map[string]any{
			"context_size": int64(4096), "threads": int64(6), "threads_batch": int64(6), "slots": int64(1),
			"cache_policy": "disabled", "ac_online": true, "profile": "balanced",
			"governor": "powersave", "epp": "balance_performance", "model_loaded": true,
			"background_load": "synthetic fixture",
		},
		"output": map[string]any{"root": outRoot},
	}
	bundle := map[string]any{
		"schema_version": SchemaVersion,
		"bundle_id":      "fixture-bundle-v1",
		"version":        "fixture-v1",
		"language":       "zh-CN",
		"answer_policy": map[string]any{
			"instruction_newlines":  "crlf_to_lf",
			"strip_line_edges":      true,
			"ignore_empty_lines":    true,
			"unicode_normalization": "none",
			"reasoning":             "separate_channel_excluded_content_unchanged",
		},
		"cases": []any{
			map[string]any{"case_id": "case-0", "category": "instruction", "prompt": "请输出一行测试响应。", "reference_answer": "测试通过。"},
			map[string]any{"case_id": "case-1", "category": "instruction", "prompt": "请输出一行测试响应。", "reference_answer": "测试通过。"},
		},
	}
	expID := "single-" + strings.Repeat("a", 32)
	trialID := "trial-1"
	plan := map[string]any{
		"schema_version": SchemaVersion,
		"plan_sha256":    strings.Repeat("b", 64),
		"experiment": map[string]any{
			"experiment_id": expID,
			"definition_versions": map[string]any{
				"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1",
			},
		},
		"trials": []any{
			map[string]any{"trial_id": trialID, "case_order": []any{"case-0", "case-1"}},
		},
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": SchemaVersion,
		"run_id": runID, "experiment_id": expID, "trial_id": trialID,
		"plan_sha256": plan["plan_sha256"], "parent_run_id": nil, "relation": "initial",
		"tool_version": "0.1.0", "tool_source_sha256": strings.Repeat("c", 64),
		"definition_versions": plan["experiment"].(map[string]any)["definition_versions"],
		"resumed_case_ids":    []any{}, "diagnostic": false,
	}
	selection := map[string]any{
		"schema_version": SchemaVersion, "run_id": runID, "trial_id": trialID,
		"case_ids": []any{"case-0", "case-1"}, "scorer_sha256": strings.Repeat("d", 64),
		"parent_events_sha256": nil,
	}
	return runMeta, plan, selection, cfg, bundle, rawTOML
}

func generateRealV2Run(t *testing.T, root, runID string, withDerived bool) string {
	t.Helper()
	runMeta, plan, selection, cfg, bundle, rawTOML := buildRealV2FixtureInputs(t, root, runID)
	j, err := OpenTrialJournal(TrialJournalOptions{
		OutputRoot:            root,
		RunID:                 runID,
		RunMeta:               runMeta,
		Plan:                  plan,
		Selection:             selection,
		Config:                cfg,
		Bundle:                bundle,
		ConfigSourceBytes:     rawTOML,
		ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	defer func() { _ = j.Close() }()

	envPayload := map[string]any{"platform": "Linux", "ac_online": true, "profile": "balanced"}
	if err := j.Observe("environment", "start", "", envPayload); err != nil {
		t.Fatalf("Observe env start: %v", err)
	}
	if err := j.Observe("environment", "end", "", envPayload); err != nil {
		t.Fatalf("Observe env end: %v", err)
	}
	if err := j.Observe("service_properties", "post_idle", "", map[string]any{"build_info": PrismBuild, "total_slots": 1}); err != nil {
		t.Fatalf("Observe service_properties: %v", err)
	}
	if err := j.Observe("identity", "post_probe", "", map[string]any{"verification": "verified", "source": "fixture"}); err != nil {
		t.Fatalf("Observe identity: %v", err)
	}
	if err := j.Observe("token_budgets", "prepare", "", map[string]any{
		"definition": "token-budgets.v2",
		"entries": []any{
			map[string]any{"phase": "formal", "case_id": "case-0", "budget": map[string]any{"input_tokens": 12, "output_budget": 16}},
			map[string]any{"phase": "formal", "case_id": "case-1", "budget": map[string]any{"input_tokens": 14, "output_budget": 16}},
		},
	}); err != nil {
		t.Fatalf("Observe token_budgets: %v", err)
	}

	var cursor int64 = 1_000_000_000
	timings := timing.CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 12, "predicted_n": 3, "prompt_ms": 10.0, "predicted_ms": 20.0}, true)
	for idx, rc := range bundle["cases"].([]any) {
		c := rc.(map[string]any)
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{
			"model":      cfg["model"].(map[string]any)["display_name"],
			"messages":   []any{map[string]any{"role": "user", "content": c["prompt"]}},
			"stream":     true,
			"generation": cfg["generation"],
		}
		if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body}); err != nil {
			t.Fatalf("PrepareRequest(%s): %v", reqID, err)
		}
		start, end := cursor, cursor+1_000_000_000
		cursor = end + 1_000_000_000
		ans := c["reference_answer"].(string)
		scoreDoc := map[string]any{
			"schema_version": SchemaVersion, "category": "instruction", "quality_state": "pass",
			"passed": true, "scorer_version": "phase2.v3", "scorer_sha256": strings.Repeat("d", 64),
			"case_id": c["case_id"],
		}
		for _, ev := range []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1,
				"data": map[string]any{"case_id": c["case_id"], "plan_index": idx, "attempt": 1, "body": body}},
			{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start,
				"data": map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1,
				"data": map[string]any{"status_code": 200}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2,
				"data": map[string]any{"index": 1, "channel": "content"}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2,
				"data": map[string]any{"text": ans}},
			{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 3,
				"data": map[string]any{"completion_tokens": 3, "prompt_tokens": 12, "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 2,
				"data": map[string]any{"raw_finish_reason": "stop"}},
			{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 1, "data": timings},
			{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}},
			{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end,
				"data": map[string]any{
					"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
					"error_category": nil, "protocol_complete": true,
					"t_send_ns": start, "t_first_content_ns": start + 2, "t_first_answer_ns": start + 2, "t_terminal_ns": end,
					"content": ans, "reasoning": "", "completion_tokens": 3,
					"token_source": "endpoint.usage", "token_scope": "completion_tokens",
				}},
			{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 1, "data": scoreDoc},
			{"event_type": "idle_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 2,
				"data": map[string]any{"state": "idle", "source": "/slots:is_processing"}},
		} {
			if err := j.AppendEvent(ev); err != nil {
				t.Fatalf("AppendEvent(%s): %v", ev["event_type"], err)
			}
		}
		if err := j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": reqID, "metric_name": "system_mem_available", "value": int64(8) << 30,
			"unit": "bytes", "source": "fixture", "read_started_ns": start + 10, "read_finished_ns": start + 11,
			"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
		}); err != nil {
			t.Fatalf("AppendMemory: %v", err)
		}
	}
	if err := j.AppendEvent(map[string]any{
		"event_type": "run_stopped", "phase": "finalizing", "request_id": nil,
		"monotonic_ns": cursor + 1_000_000_000, "data": map[string]any{"reason": "plan_finished"},
	}); err != nil {
		t.Fatalf("run_stopped: %v", err)
	}
	if withDerived {
		if err := os.WriteFile(filepath.Join(j.Dir(), "summary.json"), []byte("{\"derived\":true}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.Seal(TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return j.Dir()
}

func generateRealV1RunFromV2(t *testing.T, v2Dir, v1Dir string) string {
	t.Helper()
	ev, err := LoadTrialEvidence(v2Dir, LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(v2): %v", err)
	}
	if err := os.MkdirAll(v1Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCanonical := func(name string, v any) {
		raw, err := canonicaljson.MarshalCompact(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(v1Dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range InputKinds {
		doc, err := ev.Input(kind)
		if err != nil {
			t.Fatalf("v2 Input(%s): %v", kind, err)
		}
		writeCanonical(InputFiles[kind], doc)
	}
	for _, copyName := range []string{"events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"} {
		rc, _, err := OpenLog(v2Dir, copyName)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(v1Dir, copyName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, spec := range []struct{ kind, stage, file string }{
		{"environment", "start", "environment.start.json"},
		{"environment", "end", "environment.end.json"},
		{"service_properties", "post_idle", "service.props.json"},
		{"identity", "post_probe", "identity.json"},
		{"token_budgets", "prepare", "token-budgets.v2.json"},
	} {
		obs, err := ev.Observation(spec.kind, spec.stage, "")
		if err != nil || obs == nil {
			t.Fatalf("v2 Observation(%s, %s): %v", spec.kind, spec.stage, err)
		}
		writeCanonical(spec.file, obs)
	}
	if src, err := ev.ConfigurationSource(); err == nil && src != nil && len(src.Data) > 0 {
		if err := os.WriteFile(filepath.Join(v1Dir, "config.input.toml"), src.Data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reqIDs, err := ev.PreparedRequestIDs()
	if err != nil {
		t.Fatal(err)
	}
	runDoc, _ := ev.Run()
	runID := runDoc["run_id"].(string)
	for i, reqID := range reqIDs {
		rec, err := ev.PreparedRequest(reqID)
		if err != nil {
			t.Fatal(err)
		}
		snapName, err := SnapshotFilename(runID, rec.Phase, i+1)
		if err != nil {
			t.Fatal(err)
		}
		writeCanonical(snapName, rec.Body)
	}
	entries, err := os.ReadDir(v1Dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]any{}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "manifest.json" {
			continue
		}
		sha, sz, err := SHA256File(filepath.Join(v1Dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = map[string]any{"sha256": sha, "bytes": sz, "derived": false}
	}
	manifest := map[string]any{
		"schema_version": SchemaVersion,
		"run_id":         runID,
		"sealed":         true,
		"files":          files,
		"kind":           runDoc["kind"],
		"execution_mode": runDoc["execution_mode"],
		"origin":         runDoc["origin"],
		"experiment_id":  runDoc["experiment_id"],
		"trial_id":       runDoc["trial_id"],
	}
	writeCanonical("manifest.json", manifest)
	return v1Dir
}
