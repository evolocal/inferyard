package evidence

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

type testRedactor struct {
	mu      sync.Mutex
	secrets []string
	changed bool
}

func (r *testRedactor) HasSecrets() bool { return len(r.secrets) > 0 }
func (r *testRedactor) Changed() bool    { r.mu.Lock(); defer r.mu.Unlock(); return r.changed }
func (r *testRedactor) Text(s string) string {
	out := s
	for _, sec := range r.secrets {
		if sec != "" && strings.Contains(out, sec) {
			r.mu.Lock()
			r.changed = true
			r.mu.Unlock()
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}
func (r *testRedactor) Clean(v any) any {
	switch val := v.(type) {
	case string:
		return r.Text(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[r.Text(k)] = r.Clean(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = r.Clean(item)
		}
		return out
	case []string:
		out := make([]string, len(val))
		for i, item := range val {
			out[i] = r.Text(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(val))
		for i, item := range val {
			out[i] = r.Clean(item).(map[string]any)
		}
		return out
	default:
		return v
	}
}
func (r *testRedactor) ContainsSecret(v any) bool {
	if len(r.secrets) == 0 {
		return false
	}
	probe := &testRedactor{secrets: r.secrets}
	_ = probe.Clean(v)
	return probe.changed
}

func minimalJournalOpts(root, runID string) TrialJournalOptions {
	zeroHash := strings.Repeat("a", 64)
	return TrialJournalOptions{
		OutputRoot: root, RunID: runID, SkipSyncForTesting: true,
		RunMeta: map[string]any{
			"schema_version": SchemaVersion, "run_id": runID, "experiment_id": "exp-unit",
			"trial_id": "trial-unit", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan:      map[string]any{"schema_version": SchemaVersion, "plan_sha256": zeroHash, "experiment": map[string]any{"experiment_id": "exp-unit"}},
		Selection: map[string]any{"schema_version": SchemaVersion, "run_id": runID, "trial_id": "trial-unit", "case_ids": []string{"case-0"}, "scorer_sha256": zeroHash},
		Config: map[string]any{
			"schema_version": SchemaVersion, "engine": map[string]any{"adapter": "prism_llama_server_v1"},
			"model": map[string]any{"display_name": "unit-model"}, "generation": map[string]any{"max_tokens": int64(16), "temperature": 0.0},
		},
		Bundle: map[string]any{"schema_version": SchemaVersion, "cases": []any{map[string]any{"case_id": "case-0"}}},
	}
}

func generateV2Run(t *testing.T, root, runID string, withDerived bool) string {
	t.Helper()
	zeroHash := strings.Repeat("0", 64)
	rawTOML, err := os.ReadFile(filepath.Join(repoRootDir(t), "internal", "config", "testdata", "valid.toml"))
	if err != nil {
		t.Fatalf("read valid.toml: %v", err)
	}
	cfg := map[string]any{
		"schema_version": SchemaVersion,
		"device":         map[string]any{"id": "LAB-LOCAL-001", "client_position": "same_host_native"},
		"model":          map[string]any{"display_name": "go-evidence-fixture", "repo": "fixture/local", "revision": "v1", "local_path": "fixture.gguf", "packing": "fixture", "template_path": "fixture.jinja", "template_sha256": zeroHash},
		"engine":         map[string]any{"adapter": "prism_llama_server_v1", "release": "fixture", "binary_path": "fixture-server", "binary_sha256": zeroHash, "runtime_library_manifest": "fixture-libraries.json", "startup_args": []any{}, "backend": "cpu"},
		"endpoint":       map[string]any{"url": "http://127.0.0.1:8080", "server_pid": int64(12345), "process_start_ticks": int64(67890), "api_key_env": "LAB_BENCH_FIXTURE_TOKEN"},
		"bundle":         map[string]any{"path": "bundle.json", "version": "v1"},
		"generation":     map[string]any{"temperature": 0.7, "top_p": 0.8, "top_k": int64(20), "min_p": 0.0, "presence_penalty": 1.5, "repeat_penalty": 1.0, "seed": int64(42), "seed_support": "supported", "max_tokens": int64(512), "reasoning_mode": "off", "stop": []any{}},
		"conditions":     map[string]any{"context_size": int64(4096), "threads": int64(6), "threads_batch": int64(6), "slots": int64(1), "cache_policy": "disabled", "ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance", "model_loaded": true, "background_load": "fixture"},
		"output":         map[string]any{"root": root},
	}
	bundle := map[string]any{
		"schema_version": SchemaVersion, "bundle_id": "fixture-bundle-v1", "version": "v1", "language": "zh-CN",
		"cases": []any{
			map[string]any{"case_id": "case-0", "category": "instruction", "prompt": "prompt-0", "reference_answer": "ans-0"},
			map[string]any{"case_id": "case-1", "category": "instruction", "prompt": "prompt-1", "reference_answer": "ans-1"},
		},
	}
	expID, trialID := "single-"+strings.Repeat("a", 32), "trial-1"
	plan := map[string]any{
		"schema_version": SchemaVersion, "plan_sha256": strings.Repeat("b", 64),
		"experiment": map[string]any{"experiment_id": expID, "definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1"}},
		"trials":     []any{map[string]any{"trial_id": trialID, "case_order": []any{"case-0", "case-1"}}},
	}
	runMeta := map[string]any{
		"kind": "run", "execution_mode": "single", "origin": "measured", "schema_version": SchemaVersion,
		"run_id": runID, "experiment_id": expID, "trial_id": trialID, "plan_sha256": plan["plan_sha256"],
		"parent_run_id": nil, "relation": "initial", "tool_version": "0.1.0", "tool_source_sha256": strings.Repeat("c", 64),
		"definition_versions": plan["experiment"].(map[string]any)["definition_versions"], "resumed_case_ids": []any{}, "diagnostic": false,
	}
	selection := map[string]any{"schema_version": SchemaVersion, "run_id": runID, "trial_id": trialID, "case_ids": []any{"case-0", "case-1"}, "scorer_sha256": strings.Repeat("d", 64), "parent_events_sha256": nil}
	j, err := OpenTrialJournal(TrialJournalOptions{
		SkipSyncForTesting: true, OutputRoot: root, RunID: runID,
		RunMeta: runMeta, Plan: plan, Selection: selection, Config: cfg, Bundle: bundle,
		ConfigSourceBytes: rawTOML, ConfigSourceMediaType: "application/toml",
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal(%s): %v", runID, err)
	}
	defer func() { _ = j.Close() }()

	for _, o := range []struct {
		kind, stage string
		payload     map[string]any
	}{
		{"environment", "start", map[string]any{"platform": "Linux", "ac_online": true}},
		{"environment", "end", map[string]any{"platform": "Linux", "ac_online": true}},
		{"service_properties", "post_idle", map[string]any{"build_info": PrismBuild, "total_slots": 1}},
		{"identity", "post_probe", map[string]any{"verification": "verified", "source": "fixture"}},
		{"token_budgets", "prepare", map[string]any{
			"definition": TokenBudgetDefinition,
			"entries": []any{
				map[string]any{"phase": "formal", "case_id": "case-0", "budget": map[string]any{"input_tokens": 12, "output_budget": 16}},
				map[string]any{"phase": "formal", "case_id": "case-1", "budget": map[string]any{"input_tokens": 14, "output_budget": 16}},
			},
		}},
	} {
		if err := j.Observe(o.kind, o.stage, "", o.payload); err != nil {
			t.Fatalf("Observe(%s/%s): %v", o.kind, o.stage, err)
		}
	}
	var cursor int64 = 1_000_000_000
	timings := timing.CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 12, "predicted_n": 3, "prompt_ms": 10.0, "predicted_ms": 20.0}, true)
	for idx, rc := range bundle["cases"].([]any) {
		c := rc.(map[string]any)
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{"model": "go-evidence-fixture", "messages": []any{map[string]any{"role": "user", "content": c["prompt"]}}, "stream": true, "generation": cfg["generation"]}
		if err := j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body}); err != nil {
			t.Fatalf("PrepareRequest: %v", err)
		}
		start, end := cursor, cursor+1_000_000_000
		cursor = end + 1_000_000_000
		ans := c["reference_answer"].(string)
		scoreDoc := map[string]any{"schema_version": SchemaVersion, "category": "instruction", "quality_state": "pass", "passed": true, "scorer_version": "phase2.v3", "scorer_sha256": strings.Repeat("d", 64), "case_id": c["case_id"]}
		for _, ev := range []map[string]any{
			{"event_type": "request_started", "phase": "formal", "request_id": reqID, "monotonic_ns": start - 1, "data": map[string]any{"case_id": c["case_id"], "plan_index": idx, "attempt": 1, "body": body}},
			{"event_type": "arrival_capture", "phase": "formal", "request_id": reqID, "monotonic_ns": start, "data": map[string]any{"streaming": true, "source": "decoded_delta"}},
			{"event_type": "http_response", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 1, "data": map[string]any{"status_code": 200}},
			{"event_type": "block_arrived", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2, "data": map[string]any{"index": 1, "channel": "content"}},
			{"event_type": "content", "phase": "formal", "request_id": reqID, "monotonic_ns": start + 2, "data": map[string]any{"text": ans}},
			{"event_type": "usage", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 3, "data": map[string]any{"completion_tokens": 3, "prompt_tokens": 12, "source": "endpoint.usage", "scope": "completion_tokens"}},
			{"event_type": "finish", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 2, "data": map[string]any{"raw_finish_reason": "stop"}},
			{"event_type": "engine_timings", "phase": "formal", "request_id": reqID, "monotonic_ns": end - 1, "data": timings},
			{"event_type": "protocol_end", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{}},
			{"event_type": "request_finished", "phase": "formal", "request_id": reqID, "monotonic_ns": end, "data": map[string]any{
				"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false, "error_category": nil, "protocol_complete": true,
				"t_send_ns": start, "t_first_content_ns": start + 2, "t_first_answer_ns": start + 2, "t_terminal_ns": end,
				"content": ans, "reasoning": "", "completion_tokens": 3, "token_source": "endpoint.usage", "token_scope": "completion_tokens",
			}},
			{"event_type": "score", "phase": "scoring", "request_id": reqID, "monotonic_ns": end + 1, "data": scoreDoc},
			{"event_type": "idle_observed", "phase": "formal", "request_id": reqID, "monotonic_ns": end + 2, "data": map[string]any{"state": "idle", "source": "/slots:is_processing"}},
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
	if err := j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cursor + 1_000_000_000, "data": map[string]any{"reason": "plan_finished"}}); err != nil {
		t.Fatalf("run_stopped: %v", err)
	}
	if withDerived {
		_ = os.WriteFile(filepath.Join(j.Dir(), "summary.json"), []byte("{\"derived\":true}\n"), 0o600)
	}
	if _, err := j.Seal(TrialSealOptions{}); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return j.Dir()
}

func TestV2TrialEvidenceEndToEndAndSinglePass(t *testing.T) {
	tmp := t.TempDir()
	runDir := generateV2Run(t, tmp, "v2-e2e", true)

	if lims, err := VerifyManifest(runDir); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest = (%v, %v)", lims, err)
	}
	ev, err := LoadTrialEvidence(runDir, LoadOptions{})
	if err != nil || ev.LayoutVersion() != LayoutVersionV2 || !ev.Sealed() || ev.RunID() != "v2-e2e" {
		t.Fatalf("LoadTrialEvidence = (%+v, %v)", ev, err)
	}
	runDoc, _ := ev.Input("run")
	selDoc, _ := ev.Input("selection")
	cfgDoc, _ := ev.Input("config")
	bundleDoc, _ := ev.Input("bundle")
	if src, err := ev.ConfigurationSource(); err != nil || src.MediaType != "application/toml" || len(src.Data) == 0 {
		t.Fatalf("ConfigurationSource = (%+v, %v)", src, err)
	}
	events, _, err := ev.Events()
	if err != nil || len(events) == 0 {
		t.Fatalf("Events = (%d, %v)", len(events), err)
	}
	if _, _, err := ev.MemorySamples(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ev.CheckedJSONL("environment.jsonl"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ev.CheckedJSONL("schedule.jsonl"); err != nil {
		t.Fatal(err)
	}
	if err := VerifyMessageSnapshotsWithEvents(ev, events); err != nil {
		t.Fatalf("VerifyMessageSnapshotsWithEvents: %v", err)
	}
	if ids, err := ev.PreparedRequestIDs(); err != nil || len(ids) != 2 {
		t.Fatalf("PreparedRequestIDs = (%v, %v)", ids, err)
	}
	if caps, err := ev.BoundCapabilities(); err != nil || !caps.Verified() {
		t.Fatalf("BoundCapabilities = (%+v, %v)", caps, err)
	}
	if _, _, err := ReadTokenBudgets(ev, cfgDoc, []string{"case-0", "case-1"}, "run"); err != nil {
		t.Fatalf("ReadTokenBudgets: %v", err)
	}

	// Verify references for input, observation, request, log, and standalone file.
	inRef, _ := ev.InputDocumentRef("run")
	obsRef, _ := ev.ObservationRef("service_properties", "", "")
	logRef, _ := ev.LogRef("events.jsonl")
	fileRef, _ := FileReference(runDir, "inputs.json")
	var reqRef map[string]any
	for _, e := range events {
		if e["event_type"] == "request_started" {
			reqRef, err = ev.RequestRef(e)
			if err != nil {
				t.Fatalf("RequestRef: %v", err)
			}
			break
		}
	}
	for _, ref := range []map[string]any{inRef, obsRef, reqRef, logRef, fileRef} {
		if err := VerifyReference(runDir, ref, ev); err != nil {
			t.Fatalf("VerifyReference(%v): %v", ref, err)
		}
	}

	// Single-pass guarantee: each original file read & hashed exactly once, rawCache drained.
	reads := ev.Reads()
	for name := range mapAt(ev.Manifest(), "files") {
		if isDerivedManifestName(name) {
			continue
		}
		if reads.diskReadCount[name] != 1 || reads.hashCount[name] != 1 {
			t.Fatalf("file %s read=%d hash=%d, want 1/1", name, reads.diskReadCount[name], reads.hashCount[name])
		}
	}
	if reads.rawCacheBytes != 0 || len(reads.rawCache) != 0 {
		t.Fatalf("rawCache not drained: entries=%d bytes=%d", len(reads.rawCache), reads.rawCacheBytes)
	}

	// ReduceEvents + ServiceDrain
	casesMap := map[string]map[string]any{}
	for _, rc := range bundleDoc["cases"].([]any) {
		m := rc.(map[string]any)
		casesMap[strAt(m, "case_id")] = m
	}
	ledger, err := ReduceEvents(events, ReduceOptions{Run: runDoc, Selection: selDoc, Cases: casesMap})
	if err != nil || len(ledger.Requests) != 2 || ledger.StopReason != "plan_finished" {
		t.Fatalf("ReduceEvents = (%+v, %v)", ledger, err)
	}
	if proof := ServiceDrain(events, true, false, nil); proof == nil || proof["completion_scope"] != "engine_idle" {
		t.Fatalf("ServiceDrain = %v", proof)
	}

	// Damaged derived summary.json tolerated; tampered original rejected.
	_ = os.WriteFile(filepath.Join(runDir, "summary.json"), []byte(`{"tampered":true}`+"\n"), 0o600)
	if lims, err := VerifyManifest(runDir); err != nil || len(lims) != 1 || lims[0] != "derived_evidence_damaged:summary.json" {
		t.Fatalf("damaged summary = (%v, %v)", lims, err)
	}
	_ = os.WriteFile(filepath.Join(runDir, "memory.jsonl.gz"), []byte("tampered"), 0o600)
	if _, err := LoadTrialEvidence(runDir, LoadOptions{}); !IsEvidenceCode(err, "original_evidence_hash_mismatch") {
		t.Fatalf("tampered memory got %v", err)
	}
}

func TestIntegrityLayoutSymlinkAndReferenceNegatives(t *testing.T) {
	tmp := t.TempDir()

	// Symlink escape & path traversal rejected.
	outside := filepath.Join(t.TempDir(), "secret.json")
	_ = os.WriteFile(outside, []byte(`{}`), 0o600)
	linkDir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(linkDir, "escape.json")); err == nil {
		if _, err := LocalFile(linkDir, "escape.json"); !IsEvidenceCode(err, "unsafe_evidence_symlink") {
			t.Fatalf("symlink escape got %v", err)
		}
	}
	for _, bad := range []string{"", "../x", "a/../b", "/etc/passwd", `a\b`, "C:foo"} {
		if _, err := LocalFile(linkDir, bad); !IsEvidenceCode(err, "unsafe_evidence_path") {
			t.Fatalf("LocalFile(%q) got %v", bad, err)
		}
	}

	// Legacy v1 run.json and requests.jsonl rejected with *UnsupportedFormatError; mixed layout rejected.
	v1Dir := filepath.Join(tmp, "v1-only")
	_ = os.MkdirAll(v1Dir, 0o700)
	_ = os.WriteFile(filepath.Join(v1Dir, "run.json"), []byte(`{"schema_version":3}`+"\n"), 0o600)
	var ufe *UnsupportedFormatError
	if _, err := LoadTrialEvidence(v1Dir, LoadOptions{AllowUnsealed: true}); !errors.As(err, &ufe) {
		t.Fatalf("v1 run.json got %v, want *UnsupportedFormatError", err)
	}
	_ = os.WriteFile(filepath.Join(v1Dir, "observations.jsonl"), nil, 0o600)
	if _, err := LoadTrialEvidence(v1Dir, LoadOptions{AllowUnsealed: true}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("mixed v1+observations got %v", err)
	}
	mixV2 := generateV2Run(t, tmp, "mixed-v2", false)
	_ = os.WriteFile(filepath.Join(mixV2, "run.json"), []byte(`{"schema_version":3}`+"\n"), 0o600)
	if _, err := LoadTrialEvidence(mixV2, LoadOptions{}); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("mixed v2+run.json got %v", err)
	}
	reqDir := generateV2Run(t, tmp, "legacy-req", false)
	_ = os.WriteFile(filepath.Join(reqDir, "requests.jsonl"), []byte("{}\n"), 0o600)
	if _, err := LoadTrialEvidence(reqDir, LoadOptions{}); !errors.As(err, &ufe) {
		t.Fatalf("requests.jsonl got %v", err)
	}

	// Truncated sealed .jsonl.gz rejected.
	truncDir := generateV2Run(t, tmp, "trunc-v2", false)
	rc, _, _ := OpenLog(truncDir, "events.jsonl")
	rawEv, _ := io.ReadAll(rc)
	_ = rc.Close()
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(append(rawEv, []byte(`{"partial":1`)...))
	_ = gzw.Close()
	_ = os.WriteFile(filepath.Join(truncDir, "events.jsonl.gz"), gzBuf.Bytes(), 0o600)
	manObj, _ := ReadJSONObject(filepath.Join(truncDir, "manifest.json"))
	manObj["files"].(map[string]any)["events.jsonl.gz"] = map[string]any{"sha256": SHA256Bytes(gzBuf.Bytes()), "bytes": int64(gzBuf.Len()), "derived": false}
	newMan, _ := canonicaljson.MarshalCompact(manObj)
	_ = os.WriteFile(filepath.Join(truncDir, "manifest.json"), newMan, 0o600)
	if evTrunc, err := LoadTrialEvidence(truncDir, LoadOptions{}); err != nil {
		t.Fatal(err)
	} else if _, _, err := evTrunc.Events(); !IsEvidenceCode(err, "sealed_jsonl_truncated") {
		t.Fatalf("truncated sealed events got %v", err)
	}

	// Manifest identity mismatch, bad VerifyReference cases, unsealed handling, presentation seal.
	refDir := generateV2Run(t, tmp, "ref-neg", false)
	ev, err := LoadTrialEvidence(refDir, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := ev.InputDocumentRef("run")
	badC := deepCopyMap(ref)
	badC["path"] = "events.jsonl"
	if err := VerifyReference(refDir, badC, ev); !IsEvidenceCode(err, "evidence_reference_member_container_mismatch") {
		t.Fatalf("bad container got %v", err)
	}
	badM := deepCopyMap(ref)
	badM["member"].(map[string]any)["sha256"] = strings.Repeat("f", 64)
	if err := VerifyReference(refDir, badM, ev); !IsEvidenceCode(err, "evidence_reference_member_mismatch") {
		t.Fatalf("bad member got %v", err)
	}
	badH := deepCopyMap(ref)
	badH["sha256"] = strings.Repeat("e", 64)
	if err := VerifyReference(refDir, badH, ev); !IsEvidenceCode(err, "evidence_reference_hash_mismatch") {
		t.Fatalf("bad hash got %v", err)
	}
	if evProj, _ := LoadTrialEvidence(refDir, LoadOptions{Projection: true}); !IsEvidenceCode(VerifyReference(refDir, ref, evProj), "invalid_evidence_reference") {
		t.Fatal("expected projection rejected in VerifyReference")
	}
	manPath := filepath.Join(refDir, "manifest.json")
	manObj, _ = ReadJSONObject(manPath)
	manObj["trial_id"] = "tampered-trial"
	newMan, _ = canonicaljson.MarshalCompact(manObj)
	_ = os.WriteFile(manPath, newMan, 0o600)
	if _, err := LoadTrialEvidence(refDir, LoadOptions{}); !IsEvidenceCode(err, "manifest_identity_mismatch") {
		t.Fatalf("manifest identity mismatch got %v", err)
	}
	_ = os.Remove(manPath)
	if _, err := LoadTrialEvidence(refDir, LoadOptions{}); !IsEvidenceCode(err, "manifest_missing_unsealed_run") {
		t.Fatalf("unsealed strict got %v", err)
	}
	if evU, err := LoadTrialEvidence(refDir, LoadOptions{AllowUnsealed: true}); err != nil || evU.Sealed() {
		t.Fatalf("unsealed allowed got (%+v, %v)", evU, err)
	}

	// Presentation seal valid & tampered.
	presDir := filepath.Join(tmp, "pres")
	_ = os.MkdirAll(presDir, 0o700)
	_ = os.WriteFile(filepath.Join(presDir, "a.json"), []byte("{}\n"), 0o600)
	seal, _ := canonicaljson.MarshalCompact(map[string]any{"definition": presentationSealDef, "files": map[string]any{"a.json": SHA256Bytes([]byte("{}\n"))}})
	_ = os.WriteFile(filepath.Join(presDir, presentationSealFile), seal, 0o600)
	if err := CheckPresentationSeal(presDir, []string{"a.json"}); err != nil {
		t.Fatalf("CheckPresentationSeal valid: %v", err)
	}
	_ = os.WriteFile(filepath.Join(presDir, "a.json"), []byte("{\"x\":1}\n"), 0o600)
	if !IsEvidenceCode(CheckPresentationSeal(presDir, []string{"a.json"}), "presentation_bytes_changed") {
		t.Fatal("expected presentation_bytes_changed")
	}

	// Studio pinned fixture, DirtyState future schema & RunStatus precedence.
	fixtureRun := filepath.Join(repoRootDir(t), "internal", "evidence", "testdata", "run")
	if _, err := LoadTrialEvidence(fixtureRun, LoadOptions{}); !IsEvidenceCode(err, "incomplete_layout_manifest") {
		t.Fatalf("testdata/run strict got %v", err)
	}
	if sr, err := ReadRun(fixtureRun, ""); err != nil || sr.State != Sealed || sr.ID != "fixture-run" {
		t.Fatalf("ReadRun(testdata/run) = (%+v, %v)", sr, err)
	}
	if idx := Index(filepath.Dir(fixtureRun)); idx.Error != nil || len(idx.Runs) != 1 {
		t.Fatalf("Index(testdata) = %+v", idx)
	}
	if recs, cur, err := Tail(filepath.Join(fixtureRun, "events.jsonl"), Cursor{}); err != nil || len(recs) < 1 || cur.Seq < 1 {
		t.Fatalf("Tail(testdata/run) = (%d, %+v, %v)", len(recs), cur, err)
	}

	hostPath := filepath.Join(tmp, "host.json")
	_ = os.WriteFile(hostPath, []byte(`{"schema_version":99,"dirty":true,"run_id":"r1","kind":"run"}`), 0o600)
	if st, err := ReadDirtyState(hostPath); err == nil || st != nil {
		t.Fatalf("future schema dirty state = (%+v, %v), want error", st, err)
	}
	if RunStatus(true, "complete", "user_cancelled", true) != "dirty" || RunStatus(false, "incomplete", "user_cancelled", false) != "cancelled" || RunStatus(true, "complete", "plan_finished", false) != "complete" {
		t.Fatal("RunStatus precedence mismatch")
	}
}

func TestValuesEqualTypedSlices(t *testing.T) {
	if !ValuesEqual([]int64{0, 1, 2}, []int64{0, 1, 2}) || !ValuesEqual([]int64{0, 1}, []any{int64(0), 1}) || !ValuesEqual([]int{1, 2}, []float64{1.0, 2.0}) {
		t.Fatal("expected equal numeric typed slices")
	}
	if ValuesEqual([]int64{0, 1}, []int64{0, 2}) || ValuesEqual([]int64{0}, []int64{0, 1}) {
		t.Fatal("expected distinct numeric typed slices not equal")
	}
	a := map[string]any{"online_cpus": []int64{0, 1, 2, 3}, "policies": []map[string]any{{"id": "policy0"}}}
	b := map[string]any{"online_cpus": []any{int64(0), int64(1), int64(2), int64(3)}, "policies": []any{map[string]any{"id": "policy0"}}}
	if !ValuesEqual(a, b) {
		t.Fatal("expected nested typed slice maps equal")
	}
}

func TestAtomicBytesNoOverwriteConcurrentRace(t *testing.T) {
	dir := t.TempDir()
	const rounds = 200
	const contenders = 8

	for r := range rounds {
		target := filepath.Join(dir, fmt.Sprintf("immutable-%d.json", r))
		start := make(chan struct{})
		var successes atomic.Int32
		var winner atomic.Int32
		winner.Store(-1)
		errCh := make(chan error, contenders)
		var wg sync.WaitGroup
		for g := range contenders {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				data := []byte(fmt.Sprintf(`{"writer":%d}`, id))
				err := AtomicBytesWithOverwrite(target, data, false)
				if err == nil {
					successes.Add(1)
					winner.Store(int32(id))
					return
				}
				if !IsEvidenceCode(err, "atomic_write_failed") {
					errCh <- fmt.Errorf("round %d writer %d: unexpected error %v", r, id, err)
				}
			}(g)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		if got := successes.Load(); got != 1 {
			t.Fatalf("round %d: got %d successes, want exactly 1", r, got)
		}
		raw, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("round %d: read winner file: %v", r, err)
		}
		want := fmt.Sprintf(`{"writer":%d}`, winner.Load())
		if string(raw) != want {
			t.Fatalf("round %d: content=%q want %q", r, string(raw), want)
		}
	}

	// Verify overwrite=false rejects existing file, overwrite=true replaces it, and no .tmp leaks exist.
	existing := filepath.Join(dir, "immutable-0.json")
	orig, err := os.ReadFile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if err := AtomicBytesWithOverwrite(existing, []byte(`{"overwrite":false}`), false); !IsEvidenceCode(err, "atomic_write_failed") {
		t.Fatalf("AtomicBytesWithOverwrite(existing, false) = %v, want atomic_write_failed", err)
	}
	if after, err := os.ReadFile(existing); err != nil || !bytes.Equal(after, orig) {
		t.Fatalf("existing file changed after rejected overwrite=false: %q vs %q err=%v", after, orig, err)
	}
	if err := AtomicBytes(existing, []byte(`{"overwrite":true}`)); err != nil {
		t.Fatalf("AtomicBytes overwrite=true: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("leaked temporary file: %s", e.Name())
		}
	}

	// Also exercise the hardlink fallback helper under contention.
	linkDir := t.TempDir()
	for r := range 40 {
		target := filepath.Join(linkDir, fmt.Sprintf("link-%d.json", r))
		start := make(chan struct{})
		var successes atomic.Int32
		var wg sync.WaitGroup
		for g := range contenders {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				tmp := filepath.Join(linkDir, fmt.Sprintf(".%d-%d.tmp", r, id))
				if err := os.WriteFile(tmp, []byte(fmt.Sprintf(`{"w":%d}`, id)), 0o600); err != nil {
					t.Errorf("write tmp: %v", err)
					return
				}
				<-start
				if err := linkPublishNoReplace(tmp, target); err == nil {
					successes.Add(1)
				} else {
					_ = os.Remove(tmp)
				}
			}(g)
		}
		close(start)
		wg.Wait()
		if got := successes.Load(); got != 1 {
			t.Fatalf("linkPublishNoReplace round %d: got %d successes, want 1", r, got)
		}
	}
}

func TestPreparedRequestsErrorRecordedInCheckInputErrors(t *testing.T) {
	root := t.TempDir()
	j, err := OpenTrialJournal(minimalJournalOpts(root, "corrupt-prep-ev"))
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	runDir := j.Dir()
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Unsealed run with missing optional request-bodies.jsonl remains valid.
	if err := os.Remove(filepath.Join(runDir, "request-bodies.jsonl")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	evMissing, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(missing request-bodies): %v", err)
	}
	if ids, err := evMissing.PreparedRequestIDs(); err != nil || len(ids) != 0 {
		t.Fatalf("PreparedRequestIDs(missing) = (%v, %v), want empty/nil", ids, err)
	}
	if err := evMissing.CheckInputErrors(); err != nil {
		t.Fatalf("CheckInputErrors(missing) = %v, want nil", err)
	}

	// Corrupt request-bodies.jsonl records invalid_prepared_request and surfaces via CheckInputErrors.
	if err := os.WriteFile(filepath.Join(runDir, "request-bodies.jsonl"), []byte("{CORRUPT_NOT_JSON\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evCorrupt, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(corrupt): %v", err)
	}
	if _, err := evCorrupt.PreparedRequestIDs(); !IsEvidenceCode(err, "invalid_prepared_request") {
		t.Fatalf("PreparedRequestIDs(corrupt) = %v, want invalid_prepared_request", err)
	}
	if err := evCorrupt.CheckInputErrors(); !IsEvidenceCode(err, "invalid_prepared_request") {
		t.Fatalf("CheckInputErrors(corrupt) = %v, want invalid_prepared_request", err)
	}
	// Repeated scan returns sticky error without re-reading disk.
	readsBefore := evCorrupt.Reads().diskReadCount["request-bodies.jsonl"]
	if _, err := evCorrupt.PreparedRequestIDs(); !IsEvidenceCode(err, "invalid_prepared_request") {
		t.Fatalf("second PreparedRequestIDs(corrupt) = %v, want invalid_prepared_request", err)
	}
	if got := evCorrupt.Reads().diskReadCount["request-bodies.jsonl"]; got != readsBefore {
		t.Fatalf("sticky error re-read disk: before=%d after=%d", readsBefore, got)
	}
}

func TestVerifyManifestRejectsEmptyIncompleteAndMixedAndPresentationSealDuplicates(t *testing.T) {
	// 1. Empty files:{} manifest with corrupt unsealed events.jsonl must be rejected.
	emptyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyDir, "events.jsonl"), []byte("CORRUPT GARBAGE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyManifest := `{"schema_version":3,"evidence_layout_version":2,"run_id":"run-empty","sealed":true,"files":{}}`
	if err := os.WriteFile(filepath.Join(emptyDir, "manifest.json"), []byte(emptyManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if lims, err := VerifyManifest(emptyDir); !IsEvidenceCode(err, "invalid_manifest") {
		t.Fatalf("VerifyManifest(empty files) = (%v, %v), want invalid_manifest", lims, err)
	}

	// 2. Partial manifest missing required layout-v2 BaseFiles must be rejected.
	partialDir := t.TempDir()
	inputsBytes := []byte(`{"schema_version":3}` + "\n")
	if err := os.WriteFile(filepath.Join(partialDir, "inputs.json"), inputsBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialDir, "events.jsonl"), []byte("CORRUPT UNSEALED\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	partialManifest, err := canonicaljson.MarshalCompact(map[string]any{
		"schema_version": 3, "evidence_layout_version": 2, "run_id": "run-partial", "sealed": true,
		"files": map[string]any{
			"inputs.json": map[string]any{"sha256": SHA256Bytes(inputsBytes), "bytes": int64(len(inputsBytes)), "derived": false},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialDir, "manifest.json"), partialManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if lims, err := VerifyManifest(partialDir); !IsEvidenceCode(err, "incomplete_layout_manifest") {
		t.Fatalf("VerifyManifest(incomplete files) = (%v, %v), want incomplete_layout_manifest", lims, err)
	}

	// 3. Valid sealed run with a rogue unsealed events.jsonl beside events.jsonl.gz must be rejected.
	mixedDir := generateV2Run(t, t.TempDir(), "verify-mixed", false)
	if err := os.WriteFile(filepath.Join(mixedDir, "events.jsonl"), []byte("ROGUE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lims, err := VerifyManifest(mixedDir); !IsEvidenceCode(err, "mixed_evidence_layout") {
		t.Fatalf("VerifyManifest(mixed plain+gz) = (%v, %v), want mixed_evidence_layout", lims, err)
	}

	// 4. CheckPresentationSeal rejects duplicate names and ensures every saved file is verified.
	sealDir := t.TempDir()
	aPath := filepath.Join(sealDir, "a.html")
	bPath := filepath.Join(sealDir, "b.html")
	if err := os.WriteFile(aPath, []byte("original-a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("original-b"), 0o600); err != nil {
		t.Fatal(err)
	}
	sealBytes, err := canonicaljson.MarshalCompact(map[string]any{
		"definition": presentationSealDef,
		"files": map[string]any{
			"a.html": SHA256Bytes([]byte("original-a")),
			"b.html": SHA256Bytes([]byte("original-b")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sealDir, presentationSealFile), sealBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckPresentationSeal(sealDir, []string{"a.html", "b.html"}); err != nil {
		t.Fatalf("CheckPresentationSeal(intact): %v", err)
	}
	if err := os.WriteFile(bPath, []byte("TAMPERED-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckPresentationSeal(sealDir, []string{"a.html", "b.html"}); !IsEvidenceCode(err, "presentation_bytes_changed") {
		t.Fatalf("CheckPresentationSeal(normal tampered) = %v, want presentation_bytes_changed", err)
	}
	if err := CheckPresentationSeal(sealDir, []string{"a.html", "a.html"}); !IsEvidenceCode(err, "presentation_seal_invalid") {
		t.Fatalf("CheckPresentationSeal(duplicate names) = %v, want presentation_seal_invalid", err)
	}
	if err := CheckPresentationSeal(sealDir, []string{"a.html"}); !IsEvidenceCode(err, "presentation_seal_invalid") {
		t.Fatalf("CheckPresentationSeal(subset names) = %v, want presentation_seal_invalid", err)
	}
}

func TestTrialEvidenceJSONLSurfacesCorruptErrorsAndPreservesUnsealedMissing(t *testing.T) {
	root := t.TempDir()
	j, err := OpenTrialJournal(minimalJournalOpts(root, "jsonl-corrupt-1"))
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	runDir := j.Dir()
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 1. Unsealed missing optional JSONL remains valid and empty.
	if err := os.Remove(filepath.Join(runDir, "events.jsonl")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	evMissing, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(missing): %v", err)
	}
	if recs, tails, err := evMissing.JSONL("events.jsonl"); err != nil || len(recs) != 0 || len(tails) != 0 {
		t.Fatalf("JSONL(unsealed missing) = (%v, %v, %v), want empty/nil/nil", recs, tails, err)
	}

	// 2. Unsealed truncated trailing line preserves parsed records and tail diagnostic without error.
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte("{\"ok\":1}\n{\"partial\":"), 0o600); err != nil {
		t.Fatal(err)
	}
	evTail, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(tail): %v", err)
	}
	if recs, tails, err := evTail.JSONL("events.jsonl"); err != nil || len(recs) != 1 || len(tails) != 1 {
		t.Fatalf("JSONL(unsealed tail) = (len=%d, tails=%v, err=%v), want 1/1/nil", len(recs), tails, err)
	}

	// 3. Corrupt JSONL line must return corrupt_jsonl_evidence on both initial and cached reads.
	if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), []byte("{\"ok\":1}\n{BROKEN_JSON\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evCorrupt, err := LoadTrialEvidence(runDir, LoadOptions{AllowUnsealed: true})
	if err != nil {
		t.Fatalf("LoadTrialEvidence(corrupt): %v", err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		recs, tails, err := evCorrupt.JSONL("events.jsonl")
		if !IsEvidenceCode(err, "corrupt_jsonl_evidence") || recs != nil || tails != nil {
			t.Fatalf("JSONL(corrupt) attempt %d = (%v, %v, %v), want corrupt_jsonl_evidence", attempt, recs, tails, err)
		}
	}
	if _, _, err := evCorrupt.CheckedJSONL("events.jsonl"); !IsEvidenceCode(err, "corrupt_jsonl_evidence") {
		t.Fatalf("CheckedJSONL(corrupt) = %v, want corrupt_jsonl_evidence", err)
	}
}
