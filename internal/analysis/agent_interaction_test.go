package analysis

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
	"inferyard/internal/store"
)

func writeSealedAgentRunFixture(t *testing.T, runDir string) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	runDoc := map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         "agent-run-001",
		"suite":          agentbench.SuiteID,
		"profile":        agentbench.ProfileID,
		"started_at":     "2026-04-01T00:00:00Z",
		"finished_at":    "2026-04-01T00:02:00Z",
		"wall_time_s":    120.0,
		"model":          map[string]any{"display_name": "Qwen3-32B", "served_model": "qwen3-32b"},
		"engine":         map[string]any{"adapter": "llama-cpp", "release": "b5000", "base_url": "http://127.0.0.1:18080/v1"},
		"agent":          map[string]any{"id": "dima", "display_name": "Dima", "version": "0.1.0", "protocol_mode": "native_responses", "protocol_modes_observed": []string{"native_responses"}},
		"scenario": map[string]any{
			"id":                         agentbench.DefaultScenarioID,
			"version":                    "2.0.0",
			"context_tier":               agentbench.Tier200K,
			"target_start_tokens":        131072,
			"target_max_tokens":          196608,
			"sweet_spot_min_peak_tokens": 155648,
		},
		"calibration": map[string]any{
			"source":                     agentbench.CalibrationSourceTokenize,
			"sample_bytes":               4096,
			"sample_tokens":              1024,
			"bytes_per_token":            4.0,
			"driver_base_overhead_bytes": 1024,
			"seed_prompt_bytes":          524288,
		},
		"execution": map[string]any{
			"driver_exit_code": 0,
			"timed_out":        false,
			"cancelled":        false,
		},
	}
	turns := []proxy.TurnRecord{
		{
			TurnIndex:          0,
			PrimaryIndex:       0,
			Role:               proxy.TurnRolePrimary,
			APIEndpoint:        "/v1/responses",
			ProtocolMode:       proxy.ProtocolModeNativeResponses,
			HTTPStatus:         200,
			TTFTMS:             float64Ptr(12000.0),
			TotalMS:            float64Ptr(18000.0),
			PromptTokens:       int64Ptr(140000),
			CompletionTokens:   int64Ptr(300),
			ClientDecodeTPS:    float64Ptr(42.5),
			EngineTimings:      &proxy.EngineTimings{PromptN: int64Ptr(140000), PromptMS: float64Ptr(11500.0), PromptPerSecond: float64Ptr(12173.9), PredictedN: int64Ptr(300), PredictedPerSecond: float64Ptr(42.5)},
			ToolCallsCount:     1,
			ToolCallsValidJSON: 1,
		},
		{
			TurnIndex:          1,
			PrimaryIndex:       1,
			Role:               proxy.TurnRolePrimary,
			APIEndpoint:        "/v1/responses",
			ProtocolMode:       proxy.ProtocolModeNativeResponses,
			HTTPStatus:         200,
			TTFTMS:             float64Ptr(180.0),
			TotalMS:            float64Ptr(5200.0),
			PromptTokens:       int64Ptr(160000),
			CachedTokens:       int64Ptr(140000),
			CompletionTokens:   int64Ptr(250),
			ClientDecodeTPS:    float64Ptr(40.0),
			CommonPrefixRatio:  float64Ptr(0.95),
			ToolCallsCount:     1,
			ToolCallsValidJSON: 1,
		},
	}
	verif := agentbench.VerificationResult{
		Passed:      true,
		PassedCount: 3,
		TotalCount:  3,
		Score:       1.0,
		Assertions: []agentbench.AssertionResult{
			{ID: "a1", Passed: true, Message: "ok"},
			{ID: "a2", Passed: true, Message: "ok"},
			{ID: "a3", Passed: true, Message: "ok"},
		},
	}

	writeJSON := func(name string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(runDir, name), raw, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	writeJSON("run.json", runDoc)
	var turnsBuf []byte
	for _, tr := range turns {
		line, err := json.Marshal(tr)
		if err != nil {
			t.Fatalf("marshal turn: %v", err)
		}
		turnsBuf = append(turnsBuf, line...)
		turnsBuf = append(turnsBuf, '\n')
	}
	if err := os.WriteFile(filepath.Join(runDir, "turns.jsonl"), turnsBuf, 0o600); err != nil {
		t.Fatalf("write turns.jsonl: %v", err)
	}
	writeJSON("verification.json", verif)
	telemetry := `{"metric_name":"service_rss","value":4294967296}` + "\n" +
		`{"metric_name":"service_gpu_memory","value":8589934592}` + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "telemetry.jsonl"), []byte(telemetry), 0o600); err != nil {
		t.Fatalf("write telemetry.jsonl: %v", err)
	}

	files := map[string]map[string]any{}
	for _, name := range []string{"run.json", "turns.jsonl", "verification.json", "telemetry.jsonl"} {
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, name))
		if err != nil {
			t.Fatalf("hash %s: %v", name, err)
		}
		files[name] = map[string]any{"sha256": sha, "bytes": sz}
	}
	writeJSON("manifest.json", map[string]any{
		"schema_version":          agentbench.SchemaVersion,
		"evidence_layout_version": 1,
		"kind":                    agentbench.ManifestKind,
		"run_id":                  "agent-run-001",
		"sealed":                  true,
		"sealed_at":               "2026-04-01T00:02:01Z",
		"files":                   files,
	})
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

func TestAnalyzeAndBackfillAgentInteractionRun(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run")
	writeSealedAgentRunFixture(t, runDir)

	res, err := AnalyzeAgentInteractionRun(runDir)
	if err != nil {
		t.Fatalf("AnalyzeAgentInteractionRun: %v", err)
	}
	if res.ReadState != agentbench.ReadStateReadable || !res.Sealed || res.Metrics == nil {
		t.Fatalf("unexpected result state: %+v", res)
	}

	wdb, err := store.OpenWorkspaceDB(filepath.Join(tmp, "ws"), store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer wdb.Close()

	rec, err := BackfillAgentInteractionToStore(context.Background(), wdb, runDir, "batch-1")
	if err != nil {
		t.Fatalf("BackfillAgentInteractionToStore: %v", err)
	}
	if !rec.Sealed || !rec.IsAgentBench || rec.AgentID != "dima" || rec.BundleID != agentbench.SuiteID || rec.BundleVersion != "2.0.0" {
		t.Fatalf("unexpected backfilled run record: %+v", rec)
	}
	if rec.PassedCases != 3 || rec.TotalCases != 3 || rec.PassRate == nil || *rec.PassRate != 1.0 {
		t.Fatalf("unexpected quality counts: passed=%d total=%d rate=%v", rec.PassedCases, rec.TotalCases, rec.PassRate)
	}
	if rec.PeakMemoryBytes == nil || *rec.PeakMemoryBytes != 4294967296 {
		t.Fatalf("expected PeakMemoryBytes=4294967296, got %v", rec.PeakMemoryBytes)
	}

	rec2, err := BackfillAgentInteractionToStore(context.Background(), wdb, runDir, "batch-1")
	if err != nil || rec2.RunID != rec.RunID {
		t.Fatalf("idempotent backfill failed: %+v, %v", rec2, err)
	}

	if err := os.WriteFile(filepath.Join(runDir, "verification.json"), []byte(`{"passed":false}`), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := AnalyzeAgentInteractionRun(runDir); err == nil {
		t.Fatalf("expected fail-closed error on tampered verification.json")
	}
}

func TestBackfillAgentInteractionPersistsOverrides(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run-ov")
	writeSealedAgentRunFixture(t, runDir)

	mPath := filepath.Join(runDir, "manifest.json")
	rawM, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatal(err)
	}
	var mDoc map[string]any
	if err := json.Unmarshal(rawM, &mDoc); err != nil {
		t.Fatal(err)
	}
	mDoc["security_override"] = true
	mDoc["memory_override"] = true
	updated, err := json.Marshal(mDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := AnalyzeAgentInteractionRun(runDir)
	if err != nil {
		t.Fatalf("AnalyzeAgentInteractionRun: %v", err)
	}
	if !res.SecurityOverride || !res.MemoryOverride {
		t.Fatalf("expected Result overrides true, got sec=%v mem=%v", res.SecurityOverride, res.MemoryOverride)
	}

	wdb, err := store.OpenWorkspaceDB(filepath.Join(tmp, "ws"), store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := BackfillAgentInteractionToStore(context.Background(), wdb, runDir, "")
	if err != nil {
		t.Fatalf("BackfillAgentInteractionToStore: %v", err)
	}
	stored, found, err := wdb.GetRun(context.Background(), rec.RunID)
	if err != nil || !found {
		t.Fatalf("GetRun: found=%v err=%v", found, err)
	}
	if !rec.MemoryOverride || !stored.MemoryOverride {
		t.Fatalf("expected MemoryOverride persisted, got rec=%v stored=%v", rec.MemoryOverride, stored.MemoryOverride)
	}
	if !strings.Contains(stored.ConfigSnapshotJSON, `"security_override":true`) || !strings.Contains(stored.ConfigSnapshotJSON, `"memory_override":true`) {
		t.Fatalf("expected ConfigSnapshotJSON to persist overrides, got %s", stored.ConfigSnapshotJSON)
	}
}

func TestDetectTrialOverridesInspectsSidecarsAndSourceJSON(t *testing.T) {
	tmp := t.TempDir()
	cleanDir := filepath.Join(tmp, "clean")
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if sec, mem := detectTrialOverrides(&TrialData{Config: dict{"model": dict{"display_name": "safe"}}}, cleanDir); sec || mem {
		t.Fatalf("clean dir triggered overrides: sec=%v mem=%v", sec, mem)
	}

	for _, name := range []string{"preparation.json", "candidate.json"} {
		dir := filepath.Join(tmp, "sidecar-"+name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"security":{"override":true},"launch_config":{"memory_override":true}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		sec, mem := detectTrialOverrides(&TrialData{}, dir)
		if !sec || !mem {
			t.Fatalf("%s: expected sec=true mem=true, got sec=%v mem=%v", name, sec, mem)
		}
	}

	modelDir := filepath.Join(tmp, "model-dir")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	modelFile := filepath.Join(modelDir, "m.gguf")
	if err := os.WriteFile(modelFile, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, "source.json"), []byte(`{"security_override":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	td := &TrialData{Config: dict{"model": dict{"local_path": modelFile}}}
	if sec, mem := detectTrialOverrides(td, cleanDir); !sec || mem {
		t.Fatalf("source.json override: got sec=%v mem=%v, want true/false", sec, mem)
	}
}
