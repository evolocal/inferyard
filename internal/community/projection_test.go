package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
)

func TestProjectRunStudioJSONMetricsCategoriesAndModelBinding(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(tmp, "auth.json"))
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	runDir := filepath.Join(tmp, "run-01")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "SmolLM2 135M Instruct",
		bundleLabel: "zh-os-ops-v1 · 1.0.0",
		complete:    true,
		passed:      23,
		total:       30,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"run": map[string]any{"payload": map[string]any{"definition_versions": map[string]any{"scoring": "phase2.v2"}}},
				"config": map[string]any{
					"payload": map[string]any{
						"generation": map[string]any{"reasoning_mode": "on"},
						"model": map[string]any{
							"display_name": "SmolLM2 135M Instruct",
							"local_path":   "/Users/alice/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M.gguf",
							"repo":         "local",
						},
					},
				},
			},
		},
		eventsLines: []map[string]any{{"event_type": "score", "data": map[string]any{"scorer_version": "phase2.v1"}}},
		dashExtra: map[string]any{
			"throughput":                    map[string]any{"decode_tokens_per_second": 72.4, "output_tokens_per_second": 60.5},
			"latency":                       map[string]any{"p50": 812.5, "p95": 1500.25},
			"sampled_peak_gpu_memory_bytes": 6_442_450_944,
			"categories": []any{
				map[string]any{"id": "os_windows", "rate": map[string]any{"numerator": 6, "denominator": 10}},
				map[string]any{"id": "os_linux", "rate": map[string]any{"numerator": 8, "denominator": 10}},
				map[string]any{"id": "os_macos", "rate": map[string]any{"numerator": 9, "denominator": 10}},
			},
		},
		runExtra: map[string]any{"context_size": 8192},
	})

	payload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "anonymous", Note: "AC power"})
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if payload.SchemaVersion != SubmissionSchemaVersion || payload.ArtifactID != "model-smollm2-135m" || payload.BindingConfidence != "catalog_matched" {
		t.Fatalf("unexpected binding: %+v", payload)
	}
	if payload.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" || strings.Contains(payload.ModelSourceRef, "/Users/") {
		t.Fatalf("unsafe model_source_ref: %q", payload.ModelSourceRef)
	}
	if payload.Suite != "zh-os-ops" || payload.BundleVersion != "1.0.0" || payload.ScorerVersion != "phase2.v2" || payload.ReasoningMode != "on" {
		t.Fatalf("unexpected metadata: %+v", payload)
	}
	if payload.SpeedMetric != "decode_tps" || *payload.SpeedTPS != 72.4 || *payload.OutputTPS != 60.5 ||
		*payload.PeakGPUMemBytes != 6_442_450_944 || *payload.LatencyP50Ms != 812.5 || *payload.LatencyP95Ms != 1500.25 || *payload.ContextSize != 8192 {
		t.Fatalf("unexpected metrics: %+v", payload)
	}
	wantCats := map[string]CategoryScore{
		"os_windows": {Passed: 6, Total: 10, PassRate: 0.6},
		"os_linux":   {Passed: 8, Total: 10, PassRate: 0.8},
		"os_macos":   {Passed: 9, Total: 10, PassRate: 0.9},
	}
	if !reflect.DeepEqual(payload.CategoryScores, wantCats) {
		t.Fatalf("CategoryScores=%+v want %+v", payload.CategoryScores, wantCats)
	}
	preview, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{}, true, nil)
	if err != nil || preview.Status != "previewed" || preview.Submission.ArtifactID != "model-smollm2-135m" {
		t.Fatalf("dry-run preview failed: %+v err=%v", preview, err)
	}

	// Absent optional metrics serialize as JSON null.
	bare := filepath.Join(tmp, "run-bare")
	writeTestSealedRun(t, bare, testSealedRunOpts{complete: true})
	res, err := SubmitRunDir(context.Background(), bare, ProjectOptions{}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir bare: %v", err)
	}
	raw, _ := json.Marshal(res.Submission)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, k := range []string{"peak_gpu_mem_bytes", "output_tps", "latency_p50_ms", "latency_p95_ms", "context_size"} {
		if v, ok := doc[k]; !ok || v != nil {
			t.Fatalf("%s = %v (present=%v), want null", k, v, ok)
		}
	}
}

func TestProjectRunDirDelegatesToBuildStudioReportIncludingCompressedRun(t *testing.T) {
	base := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(base, "empty-cache"))

	raw, err := bundles.BundleBytes("zh-smoke")
	if err != nil {
		t.Fatal(err)
	}
	bnd, err := bundles.ValidateBundleBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	bnd["schema_version"] = evidence.SchemaVersion
	delete(bnd, "review_records")
	hash, err := bundles.ContentHash(bnd)
	if err != nil {
		t.Fatal(err)
	}
	bnd["review_records"] = []any{
		map[string]any{"reviewer": "fixture", "reviewed_at": "2026-12-11", "content_sha256": hash, "conclusion": "approved"},
	}
	bndPath := filepath.Join(base, "zh-smoke.json")
	bndRaw, err := canonicaljson.Marshal(bnd, canonicaljson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bndPath, append(bndRaw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	_, thisFile, _, _ := runtime.Caller(0)
	rawCfg, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "config", "testdata", "valid.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(rawCfg), `path = "../contracts/bundle.valid.json"`, `path = "`+filepath.ToSlash(bndPath)+`"`, 1)
	cfgText = strings.Replace(cfgText, `version = "fixture-v1"`, `version = "`+bnd["version"].(string)+`"`, 1)
	cfgPath := filepath.Join(base, "valid.toml")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg["schema_version"] = evidence.SchemaVersion
	cfg["model"].(map[string]any)["display_name"] = "SmolLM2-135M-Instruct-Q4_K_M.gguf"
	cfg["generation"].(map[string]any)["seed_support"] = "supported"
	cfg["conditions"].(map[string]any)["cache_policy"] = "disabled"
	cfg["conditions"].(map[string]any)["model_loaded"] = true
	cfg["output"].(map[string]any)["root"] = filepath.Join(base, "runs")
	plan, err := config.CompileSinglePlan(cfg, bnd, "")
	if err != nil {
		t.Fatal(err)
	}
	exp := plan["experiment"].(map[string]any)
	tid := plan["trials"].([]any)[0].(map[string]any)["trial_id"].(string)
	cases := bnd["cases"].([]any)
	caseIDs := make([]any, len(cases))
	for i, rc := range cases {
		caseIDs[i] = rc.(map[string]any)["case_id"]
	}
	runID := "smoke-report-fallback"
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
	if err != nil {
		t.Fatal(err)
	}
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
		cid := cm["case_id"].(string)
		reqID := fmt.Sprintf("%s:formal:%d", runID, idx+1)
		body := map[string]any{"model": "SmolLM2-135M-Instruct-Q4_K_M.gguf", "messages": []any{map[string]any{"role": "user", "content": cm["prompt"]}}, "stream": true, "generation": cfg["generation"]}
		_ = j.PrepareRequest(map[string]any{"request_id": reqID, "phase": "formal", "ordinal": idx + 1, "body": body})
		start, end := cursor, cursor+50_000_000
		cursor = end + 100_000_000
		ans, _ := cm["reference_answer"].(string)
		caseRaw, _ := canonicaljson.MarshalCompact(cm)
		scRes, err := scoring.ScoreCaseBytes(caseRaw, ans, policy, scoring.ScorerVersion, "stop")
		if err != nil {
			t.Fatal(err)
		}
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
			if err := j.AppendEvent(ev); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = j.AppendEvent(map[string]any{"event_type": "run_stopped", "phase": "finalizing", "request_id": nil, "monotonic_ns": cursor + 100_000_000, "data": map[string]any{"reason": "plan_finished"}})
	if _, err := j.Seal(evidence.TrialSealOptions{}); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	runDir := j.Dir()

	// No report/studio.json present -> ProjectRunDir delegates directly to reporting.BuildStudioReport.
	payload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir(BuildStudioReport fallback): %v", err)
	}
	if payload.Suite != "zh-smoke" || payload.ArtifactID != "model-smollm2-135m" || payload.BindingConfidence != "catalog_matched" {
		t.Fatalf("unexpected delegated projection: %+v", payload)
	}
	if payload.Total == nil || *payload.Total < 1 || payload.Passed == nil {
		t.Fatalf("expected quality counts from BuildStudioReport: passed=%v total=%v", payload.Passed, payload.Total)
	}

	// Compress top-level JSONL (if not already compressed by Seal) and re-seal manifest preserving layout metadata.
	if err := evidence.CompressTopLevelJSONL(runDir); err != nil {
		t.Fatalf("CompressTopLevelJSONL: %v", err)
	}
	manPath := filepath.Join(runDir, "manifest.json")
	origManRaw, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	origManVal, err := canonicaljson.ParseStrict(origManRaw)
	if err != nil {
		t.Fatal(err)
	}
	manDoc := origManVal.(map[string]any)
	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]any{}
	for _, ent := range entries {
		if ent.IsDir() || ent.Name() == "manifest.json" {
			continue
		}
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[ent.Name()] = map[string]any{"sha256": sha, "bytes": sz, "derived": false}
	}
	manDoc["files"] = files
	manRaw, _ := canonicaljson.Marshal(manDoc, canonicaljson.Options{})
	if err := os.WriteFile(manPath, append(manRaw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProjectRunDir(runDir, ProjectOptions{}); err != nil {
		t.Fatalf("ProjectRunDir(compressed): %v", err)
	}

	// Tampering compressed events.jsonl.gz must fail VerifyManifestAndHash.
	evGZ := filepath.Join(runDir, "events.jsonl.gz")
	rawGZ, err := os.ReadFile(evGZ)
	if err != nil {
		t.Fatal(err)
	}
	rawGZ[len(rawGZ)-1] ^= 0x01
	_ = os.WriteFile(evGZ, rawGZ, 0o600)
	if _, err := VerifyManifestAndHash(runDir); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected original_evidence_hash_mismatch on tampered gz, got %v", err)
	}
}

func TestQualityRoundingUTF16NotesVisibilityAndHardwareBackfill(t *testing.T) {
	tmp := t.TempDir()
	roundDir := filepath.Join(tmp, "run-round")
	writeTestSealedRun(t, roundDir, testSealedRunOpts{complete: true, passed: 7, total: 13})
	rp, err := ProjectRunDir(roundDir, ProjectOptions{})
	if err != nil || rp.PassRate == nil || *rp.PassRate != 0.538462 {
		t.Fatalf("expected 7/13 pass_rate 0.538462, got %v err=%v", rp.PassRate, err)
	}
	// Visibility validation never coerces invalid visibility even with TruncateNote=true.
	if _, _, err := validateVisibilityAndNote(ProjectOptions{Visibility: "private", Note: "hi", TruncateNote: true}); err == nil {
		t.Fatal("expected invalid visibility rejection")
	}
	if _, err := ProjectRunDir(roundDir, ProjectOptions{Note: strings.Repeat("😀", 141)}); err == nil || !strings.Contains(err.Error(), "280 UTF-16") {
		t.Fatalf("expected 280 UTF-16 error, got %v", err)
	}
	trunc, err := ProjectRunDir(roundDir, ProjectOptions{Note: strings.Repeat("😀", 145), TruncateNote: true})
	if err != nil || !utf8.ValidString(trunc.Note) || len(utf16.Encode([]rune(trunc.Note))) != MaxNoteUnits {
		t.Fatalf("bad UTF-16 truncation: len=%d valid=%v err=%v", len(utf16.Encode([]rune(trunc.Note))), utf8.ValidString(trunc.Note), err)
	}

	// Category score sanitization & incomplete omission + extractQuality bounds.
	num, den, neg, six, zero := int64(7), int64(13), int64(-1), int64(6), int64(0)
	for _, tc := range [][2]*int64{{&neg, &num}, {&den, &six}, {&num, &zero}} {
		if p, tot, r := extractQuality(tc[0], tc[1], true); p != nil || tot != nil || r != nil {
			t.Fatalf("extractQuality should reject out-of-bounds: %v %v %v", p, tot, r)
		}
	}
	sp, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model: "model-qwen3-0.6b-q8", BundleLabel: "zh-os-ops-v1 · 1.0.0", EngineFamily: "llama-cpp", EngineBackend: "metal",
		QualityComplete: true, QualityNumerator: &num, QualityDenominator: &den,
		CategoryScores: map[string]CategoryScore{
			"os_linux": {Passed: 2, Total: 3}, "BAD-KEY": {Passed: 1, Total: 1}, "overflow": {Passed: 5, Total: 4},
		},
	}, ProjectOptions{TruncateNote: true})
	if err != nil || math.Abs(*sp.PassRate-0.538462) > 1e-9 || !reflect.DeepEqual(sp.CategoryScores, map[string]CategoryScore{"os_linux": {Passed: 2, Total: 3, PassRate: 0.6667}}) {
		t.Fatalf("unexpected ProjectStudioRun: %+v err=%v", sp, err)
	}
	if inc, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model: "model-qwen3-0.6b-q8", BundleLabel: "zh-os-ops · 1.0.0", EngineFamily: "llama-cpp", EngineBackend: "metal",
		CategoryScores: map[string]CategoryScore{"os_linux": {Passed: 2, Total: 3}},
	}, ProjectOptions{}); err != nil || len(inc.CategoryScores) != 0 {
		t.Fatalf("incomplete run must omit category_scores: %+v err=%v", inc.CategoryScores, err)
	}
	if _, err := ProjectStudioRun(roundDir, StudioRunInput{Diagnostic: true}, ProjectOptions{}); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible, got %v", err)
	}
	if _, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model: "model-qwen3-0.6b-q8", BundleLabel: "ext:echo-demo · 1.0.0", EngineFamily: "llama-cpp", EngineBackend: "metal",
	}, ProjectOptions{}); err == nil || !strings.Contains(err.Error(), "external_extension_not_submittable") {
		t.Fatalf("expected external_extension_not_submittable for ext suite, got %v", err)
	}
	if _, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model: "model-qwen3-0.6b-q8", BundleLabel: "zh-smoke · 3.1.0", ScorerVersion: "ext:judge@1.0.0", EngineFamily: "llama-cpp", EngineBackend: "metal",
	}, ProjectOptions{}); err == nil || !strings.Contains(err.Error(), "external_extension_not_submittable") {
		t.Fatalf("expected external_extension_not_submittable for ext scorer, got %v", err)
	}

	// Hardware label integrated chip dedup vs discrete GPU + observations.jsonl backfill.
	mem64 := int64(64) << 30
	if got := formatHardwareLabel("Apple M4 Max GPU", "Apple M4 Max", "", &mem64, ""); got != "Apple M4 Max · 64GB" {
		t.Fatalf("integrated dedup = %q", got)
	}
	if got := formatHardwareLabel("NVIDIA GeForce RTX 4090", "Intel Core i9-14900K", "", &mem64, ""); got != "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB" {
		t.Fatalf("discrete GPU = %q", got)
	}
	obsLine, _ := json.Marshal(map[string]any{
		"kind": "environment", "stage": "start",
		"payload": map[string]any{
			"cpu_model": "Intel Core i9-14900K", "memory_total_bytes": mem64,
			"gpu": map[string]any{"backend": "cuda", "devices": []any{map[string]any{"name": "NVIDIA GeForce RTX 4090"}}},
		},
	})
	_ = os.WriteFile(filepath.Join(roundDir, "observations.jsonl"), append(obsLine, '\n'), 0o644)
	backfilled, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model: "SmolLM2 135M Instruct", BundleLabel: "zh-smoke-v3 · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "cuda",
		MachineCPU: "Intel Core i9-14900K", MachineMemoryTotalBytes: &mem64,
	}, ProjectOptions{})
	if err != nil || backfilled.HardwareLabel != "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB" {
		t.Fatalf("hardware backfill = %q err=%v", backfilled.HardwareLabel, err)
	}
}

func TestWindowsPathsManifestSecurityAndPelicanSVGSelection(t *testing.T) {
	tmp := t.TempDir()
	winDir := filepath.Join(tmp, "win-matched")
	writeTestSealedRun(t, winDir, testSealedRunOpts{
		artifactID: "SmolLM2 135M Instruct", complete: true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{"payload": map[string]any{
					"model": map[string]any{"display_name": "SmolLM2 135M Instruct", "local_path": `C:\Users\alice\Models\SmolLM2-135M-Instruct-Q4_K_M.gguf`, "repo": "local"},
				}},
			},
		},
	})
	if m, err := ProjectRunDir(winDir, ProjectOptions{}); err != nil || m.ArtifactID != "model-smollm2-135m" || m.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" {
		t.Fatalf("windows binding failed: %+v err=%v", m, err)
	}
	if got := portableStem("/tmp/.hidden.gguf"); got != ".hidden.gguf" {
		t.Fatalf("portableStem leading-dot = %q", got)
	}

	// Manifest security checks: missing, schema != 3, legacy requests.jsonl, traversal, symlink escape.
	unsealed := filepath.Join(tmp, "unsealed")
	_ = os.MkdirAll(unsealed, 0o755)
	if _, err := ProjectRunDir(unsealed, ProjectOptions{}); err == nil || !strings.Contains(err.Error(), "run_not_sealed_missing_manifest") {
		t.Fatalf("expected missing manifest error, got %v", err)
	}
	for _, tc := range []struct {
		name, file, want string
		ver              int
		derived          bool
	}{
		{"bad-schema", "events.jsonl", "unsupported_manifest_schema_version", 2, false},
		{"legacy-req", "requests.jsonl", "requests.jsonl", 3, true},
		{"traversal", "../outside.txt", "invalid_manifest_entry", 3, false},
	} {
		dir := filepath.Join(tmp, tc.name)
		_ = os.MkdirAll(dir, 0o755)
		if !strings.Contains(tc.file, "..") {
			_ = os.WriteFile(filepath.Join(dir, tc.file), []byte("\n"), 0o644)
		}
		man, _ := json.Marshal(map[string]any{
			"schema_version": tc.ver, "sealed": true,
			"files": map[string]any{tc.file: map[string]any{"sha256": hashBytesHex([]byte("\n")), "bytes": 1, "derived": tc.derived}},
		})
		_ = os.WriteFile(filepath.Join(dir, "manifest.json"), man, 0o644)
		if _, err := VerifyManifestAndHash(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
	if runtime.GOOS != "windows" {
		outside := filepath.Join(tmp, "secret.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0o644)
		symDir := filepath.Join(tmp, "symlink-escape")
		_ = os.MkdirAll(symDir, 0o755)
		_ = os.Symlink(outside, filepath.Join(symDir, "events.jsonl"))
		man, _ := json.Marshal(map[string]any{
			"schema_version": 3, "sealed": true,
			"files": map[string]any{"events.jsonl": map[string]any{"sha256": hashBytesHex([]byte("secret")), "bytes": 6, "derived": false}},
		})
		_ = os.WriteFile(filepath.Join(symDir, "manifest.json"), man, 0o644)
		if _, err := VerifyManifestAndHash(symDir); err == nil || !strings.Contains(err.Error(), "unsafe_evidence_symlink") {
			t.Fatalf("expected unsafe_evidence_symlink, got %v", err)
		}
	}

	// Pelican SVG failure & selection caps.
	pelican := filepath.Join(tmp, "run-pelican")
	writeTestSealedRun(t, pelican, testSealedRunOpts{bundleLabel: "zh-svg-pelican · 1.0.0", complete: true})
	if _, err := SubmitRunDir(context.Background(), pelican, ProjectOptions{}, true, nil); err == nil || !strings.Contains(err.Error(), "svg_outputs_unavailable") {
		t.Fatalf("expected svg_outputs_unavailable, got %v", err)
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg"/>`
	oversized := "<svg>" + strings.Repeat("x", maxSubmissionSVGBytes) + "</svg>"
	in := []analysis.SVGRequestOutput{
		{CaseID: "../escape", Status: "ok", SVG: &svg},
		{CaseID: "missing", Status: "not_found"},
		{CaseID: "big", Status: "ok", SVG: &oversized},
	}
	for i := range maxSubmissionSVGs + 2 {
		in = append(in, analysis.SVGRequestOutput{CaseID: fmt.Sprintf("case-%d", i%(maxSubmissionSVGs+1)), Status: "ok", SVG: &svg})
	}
	if got := selectSubmissionSVGs(in); len(got) != maxSubmissionSVGs || got[0].CaseID != "case-0" {
		t.Fatalf("unexpected selected SVGs: %+v", got)
	}
}
