package community

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
	"inferyard/internal/store"
)

func i64p(v int64) *int64     { return &v }
func f64p(v float64) *float64 { return &v }

type agentFixtureOpts struct {
	runID           string
	scenarioID      string
	scenarioVersion string
	driverExitCode  int
	noTurns         bool
	cancelled       bool
	timedOut        bool
	errorCategory   *string
	httpStatus      int
	toolCalls       int
	verifPassed     bool
	zeroPass        bool
	allPass         bool
}

func writeAgentRunDirFixture(t *testing.T, runDir string) {
	t.Helper()
	writeAgentRunFixture(t, runDir, agentFixtureOpts{runID: "agent-comm-01", toolCalls: 1, verifPassed: true})
}

func writeAgentRunFixture(t *testing.T, runDir string, cfg agentFixtureOpts) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	runID := cfg.runID
	if runID == "" {
		runID = "agent-comm-01"
	}
	scenarioID := cfg.scenarioID
	if scenarioID == "" {
		scenarioID = agentbench.ScenarioIDRadixKVv2
	}
	scenarioVersion := cfg.scenarioVersion
	if scenarioVersion == "" {
		scenarioVersion = "2.0.0"
	}
	runDoc := map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         runID,
		"suite":          agentbench.SuiteID,
		"profile":        agentbench.ProfileID,
		"started_at":     "2026-04-01T00:00:00Z",
		"finished_at":    "2026-04-01T00:02:00Z",
		"wall_time_s":    120.0,
		"model":          map[string]any{"display_name": "Qwen3-32B-Q4_K_M", "served_model": "qwen3-32b"},
		"engine":         map[string]any{"adapter": "llama-cpp", "release": "b5000", "base_url": "http://127.0.0.1:18080/v1"},
		"agent":          map[string]any{"id": "dima", "display_name": "Dima", "version": "0.1.0", "protocol_mode": "native_responses", "protocol_modes_observed": []string{"native_responses"}},
		"scenario": map[string]any{
			"id":                         scenarioID,
			"version":                    scenarioVersion,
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
		"execution": map[string]any{"driver_exit_code": cfg.driverExitCode, "timed_out": cfg.timedOut, "cancelled": cfg.cancelled},
	}
	httpStatus := cfg.httpStatus
	if httpStatus == 0 {
		httpStatus = 200
	}
	turns := []proxy.TurnRecord{
		{
			TurnIndex:          0,
			PrimaryIndex:       0,
			Role:               proxy.TurnRolePrimary,
			APIEndpoint:        "/v1/responses",
			ProtocolMode:       proxy.ProtocolModeNativeResponses,
			HTTPStatus:         httpStatus,
			TTFTMS:             f64p(11000.0),
			TotalMS:            f64p(18000.0),
			PromptTokens:       i64p(136000),
			CompletionTokens:   i64p(300),
			ClientDecodeTPS:    f64p(42.5),
			EngineTimings:      &proxy.EngineTimings{PromptN: i64p(136000), PromptMS: f64p(10500.0), PromptPerSecond: f64p(12952.4), PredictedN: i64p(300), PredictedPerSecond: f64p(42.5)},
			ToolCallsCount:     cfg.toolCalls,
			ToolCallsValidJSON: cfg.toolCalls,
			ErrorCategory:      cfg.errorCategory,
		},
		{
			TurnIndex:          1,
			PrimaryIndex:       1,
			Role:               proxy.TurnRolePrimary,
			APIEndpoint:        "/v1/responses",
			ProtocolMode:       proxy.ProtocolModeNativeResponses,
			HTTPStatus:         httpStatus,
			TTFTMS:             f64p(210.0),
			TotalMS:            f64p(6100.0),
			PromptTokens:       i64p(160000),
			CachedTokens:       i64p(136000),
			CompletionTokens:   i64p(240),
			ClientDecodeTPS:    f64p(40.0),
			CommonPrefixRatio:  f64p(0.96),
			ToolCallsCount:     cfg.toolCalls,
			ToolCallsValidJSON: cfg.toolCalls,
			ErrorCategory:      cfg.errorCategory,
		},
	}
	if cfg.noTurns {
		turns = nil
	}
	verif := agentbench.VerificationResult{
		Passed:      cfg.verifPassed,
		PassedCount: 3,
		TotalCount:  4,
		Score:       0.75,
		Assertions: []agentbench.AssertionResult{
			{ID: "a1", Passed: true, Message: "ok"},
			{ID: "a2", Passed: true, Message: "ok"},
			{ID: "a3", Passed: true, Message: "ok"},
			{ID: "a4", Passed: false, Message: "assertion failed"},
		},
	}
	if cfg.allPass {
		verif = agentbench.VerificationResult{
			Passed:      true,
			PassedCount: 4,
			TotalCount:  4,
			Score:       1.0,
			Assertions: []agentbench.AssertionResult{
				{ID: "a1", Passed: true, Message: "ok"},
				{ID: "a2", Passed: true, Message: "ok"},
				{ID: "a3", Passed: true, Message: "ok"},
				{ID: "a4", Passed: true, Message: "ok"},
			},
		}
	} else if cfg.zeroPass {
		verif = agentbench.VerificationResult{
			Passed:      false,
			PassedCount: 0,
			TotalCount:  4,
			Score:       0,
			Assertions: []agentbench.AssertionResult{
				{ID: "a1", Passed: false, Message: "failed"},
				{ID: "a2", Passed: false, Message: "failed"},
				{ID: "a3", Passed: false, Message: "failed"},
				{ID: "a4", Passed: false, Message: "failed"},
			},
		}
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
	var tb []byte
	for _, tr := range turns {
		line, _ := json.Marshal(tr)
		tb = append(tb, line...)
		tb = append(tb, '\n')
	}
	if err := os.WriteFile(filepath.Join(runDir, "turns.jsonl"), tb, 0o600); err != nil {
		t.Fatalf("write turns.jsonl: %v", err)
	}
	writeJSON("verification.json", verif)
	if err := os.WriteFile(filepath.Join(runDir, "telemetry.jsonl"),
		[]byte(`{"metric_name":"service_rss","value":4294967296}`+"\n"+`{"metric_name":"service_gpu_memory","value":8589934592}`+"\n"), 0o600); err != nil {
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
		"run_id":                  runID,
		"sealed":                  true,
		"sealed_at":               "2026-04-01T00:02:01Z",
		"files":                   files,
	})
}

func TestProjectAgentInteractionRunContractAndTamperRejection(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "agent-run")
	writeAgentRunDirFixture(t, runDir)

	opts := ProjectOptions{
		Visibility:    "public",
		Backend:       "metal",
		HardwareLabel: "Apple M3 Max · 64GB",
	}
	sub, err := ProjectRunDir(runDir, opts)
	if err != nil {
		t.Fatalf("ProjectRunDir(agent-interaction): %v", err)
	}
	if sub.Suite != "agent-interaction" || sub.BundleVersion != "2.0.0" || sub.ScorerVersion != "phase2.v3" {
		t.Fatalf("unexpected suite identity: %+v", sub)
	}
	if sub.AgentID == nil || *sub.AgentID != "dima" || sub.AgentMetrics == nil || sub.AgentMetrics.AgentID != "dima" {
		t.Fatalf("unexpected agent_id / agent_metrics: id=%v metrics=%+v", sub.AgentID, sub.AgentMetrics)
	}
	if sub.Passed == nil || *sub.Passed != 3 || sub.Total == nil || *sub.Total != 4 || sub.PassRate == nil || *sub.PassRate != 0.75 {
		t.Fatalf("unexpected quality mapping: passed=%v total=%v rate=%v", sub.Passed, sub.Total, sub.PassRate)
	}
	if sub.SpeedMetric != "decode_tps" || sub.SpeedTPS == nil || sub.DecodeTPS == nil || *sub.SpeedTPS != *sub.DecodeTPS {
		t.Fatalf("unexpected speed mapping: metric=%q speed=%v decode=%v", sub.SpeedMetric, sub.SpeedTPS, sub.DecodeTPS)
	}
	if sub.ContextSize == nil || *sub.ContextSize != agentbench.Tier200K {
		t.Fatalf("unexpected context_size: %v", sub.ContextSize)
	}
	if sub.PeakMemBytes == nil || *sub.PeakMemBytes != 4294967296 || sub.PeakGPUMemBytes == nil || *sub.PeakGPUMemBytes != 8589934592 {
		t.Fatalf("unexpected memory peaks: rss=%v vram=%v", sub.PeakMemBytes, sub.PeakGPUMemBytes)
	}
	if sub.LatencyP50Ms == nil || sub.LatencyP95Ms == nil || *sub.LatencyP95Ms < *sub.LatencyP50Ms {
		t.Fatalf("unexpected latency p50/p95: %v / %v", sub.LatencyP50Ms, sub.LatencyP95Ms)
	}

	raw, err := json.Marshal(sub)
	if err != nil {
		t.Fatalf("marshal submission: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal wire: %v", err)
	}
	if wire["agent_id"] != "dima" {
		t.Fatalf("wire agent_id mismatch: %v", wire["agent_id"])
	}
	amWire, ok := wire["agent_metrics"].(map[string]any)
	if !ok || amWire["agent_id"] != "dima" || amWire["scenario_id"] != agentbench.ScenarioIDRadixKVv2 {
		t.Fatalf("wire agent_metrics invalid: %#v", wire["agent_metrics"])
	}

	wdb, err := store.OpenWorkspaceDB(filepath.Join(tmp, "ws"), store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer wdb.Close()
	rec, err := analysis.BackfillAgentInteractionToStore(context.Background(), wdb, runDir, "")
	if err != nil {
		t.Fatalf("BackfillAgentInteractionToStore: %v", err)
	}
	storeSub, err := ProjectStoreRun(context.Background(), wdb, rec.RunID, opts)
	if err != nil {
		t.Fatalf("ProjectStoreRun(agent-interaction): %v", err)
	}
	if storeSub.Suite != "agent-interaction" || storeSub.BundleVersion != "2.0.0" || storeSub.AgentID == nil || *storeSub.AgentID != "dima" || storeSub.AgentMetrics == nil || storeSub.AgentMetrics.ScenarioID != agentbench.ScenarioIDRadixKVv2 {
		t.Fatalf("store projection missing agent fields: %+v", storeSub)
	}

	if err := os.WriteFile(filepath.Join(runDir, "turns.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := ProjectAgentInteractionRun(runDir, opts); err == nil {
		t.Fatalf("expected fail-closed error on tampered agent run")
	}

	for _, tc := range []struct {
		name       string
		runID      string
		scenarioID string
		version    string
	}{
		{name: "retired_v1_run", runID: "agent-comm-v1", scenarioID: "agent-repo-debug-v1", version: "1.0.0"},
		{name: "spoofed_v2_version_with_v1_scenario", runID: "agent-comm-spoof-ver", scenarioID: "agent-repo-debug-v1", version: "2.0.0"},
		{name: "v1_version_with_v2_scenario", runID: "agent-comm-v1-ver", scenarioID: agentbench.ScenarioIDRadixKVv2, version: "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badDir := filepath.Join(tmp, tc.name)
			writeAgentRunFixture(t, badDir, agentFixtureOpts{
				runID:           tc.runID,
				scenarioID:      tc.scenarioID,
				scenarioVersion: tc.version,
				toolCalls:       1,
				verifPassed:     true,
			})
			if _, err := ProjectRunDir(badDir, opts); err == nil {
				t.Fatalf("ProjectRunDir(%s) unexpectedly accepted retired/v1 run", tc.name)
			}
			badRec, err := analysis.BackfillAgentInteractionToStore(context.Background(), wdb, badDir, "")
			if err != nil {
				t.Fatalf("BackfillAgentInteractionToStore(%s): %v", tc.name, err)
			}
			if _, err := ProjectStoreRun(context.Background(), wdb, badRec.RunID, opts); err == nil {
				t.Fatalf("ProjectStoreRun(%s) unexpectedly accepted retired/v1 run", tc.name)
			}
		})
	}
}

func TestNonAgentSuiteStrictlyOmitsAgentFields(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer wdb.Close()

	cfgJSON := `{"model":{"display_name":"Qwen3-4B"},"engine":{"adapter":"prism_llama_server_v1","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":8192},"generation":{"reasoning_mode":"off"}}`
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID: "core-run-1", RunPath: "db://runs/core-run-1", BundleID: "zh-core", BundleVersion: "3.0.0",
		ModelName: "Qwen3-4B", EngineName: "prism_llama_server_v1", EngineFamily: "llama-cpp", Backend: "metal",
		ContextSize: 8192, TotalCases: 2, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	dec := 50.0
	if _, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID: "core-run-1", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		ScorerVersion: "phase2.v3", BundleVersion: "3.0.0", PassedCases: 2, ValidCases: 2, TotalCases: 2,
		DecodeTPS: &dec, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	sub, err := ProjectStoreRun(ctx, wdb, "core-run-1", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.AgentID != nil || sub.AgentMetrics != nil {
		t.Fatalf("non-agent suite must have nil AgentID and AgentMetrics: %+v", sub)
	}
	raw, err := json.Marshal(sub)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, hasID := wire["agent_id"]; hasID {
		t.Fatalf("non-agent JSON must omit agent_id, got %s", string(raw))
	}
	if _, hasMetrics := wire["agent_metrics"]; hasMetrics {
		t.Fatalf("non-agent JSON must omit agent_metrics, got %s", string(raw))
	}
}
