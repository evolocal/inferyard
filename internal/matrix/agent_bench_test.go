package matrix

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
)

func i64p(v int64) *int64     { return &v }
func f64p(v float64) *float64 { return &v }
func strp(v string) *string   { return &v }

func sampleAgentBenchResult() *agentbench.Result {
	sha := strings.Repeat("a", 64)
	return &agentbench.Result{
		SchemaVersion:  agentbench.SchemaVersion,
		Kind:           agentbench.ResultKind,
		ReadState:      agentbench.ReadStateReadable,
		Profile:        agentbench.ProfileID,
		Suite:          agentbench.SuiteID,
		RunID:          "ab-trial-01",
		StartedAt:      "2026-04-01T00:00:00Z",
		FinishedAt:     "2026-04-01T00:02:00Z",
		ManifestSHA256: &sha,
		Sealed:         true,
		Model:          &agentbench.ModelInfo{DisplayName: "Qwen3-32B", ServedModel: "qwen3-32b"},
		Engine:         &agentbench.EngineInfo{Adapter: "llama-cpp", Release: "b5000", BaseURL: "http://127.0.0.1:18080/v1"},
		Agent:          &agentbench.AgentInfo{ID: "dima", DisplayName: "Dima", Version: "0.1.0", ProtocolMode: proxy.ProtocolModeNativeResponses, ProtocolModesObserved: []proxy.ProtocolMode{proxy.ProtocolModeNativeResponses}},
		Scenario: &agentbench.ScenarioInfo{
			ID:                     agentbench.DefaultScenarioID,
			Version:                "1.0.0",
			ContextTier:            agentbench.Tier200K,
			TargetStartTokens:      131072,
			TargetMaxTokens:        196608,
			SweetSpotMinPeakTokens: 155648,
		},
		Metrics: &agentbench.CommunityAgentMetrics{
			AgentID:                   "dima",
			AgentVersion:              "0.1.0",
			ProtocolMode:              proxy.ProtocolModeNativeResponses,
			ScenarioID:                agentbench.DefaultScenarioID,
			ContextTier:               agentbench.Tier200K,
			ActualContextMinTokens:    i64p(132000),
			ActualContextMedianTokens: i64p(150000),
			ActualContextMaxTokens:    i64p(168000),
			SweetSpotReached:          true,
			ColdPrefillTPS:            f64p(1850.5),
			ColdTTFTS:                 f64p(71.3),
			PrefillSource:             strp(agentbench.PrefillSourceEngine),
			WarmTTFTP50MS:             f64p(210.0),
			WarmTTFTP95MS:             f64p(420.0),
			IncrementalPrefillTPS:     f64p(2100.0),
			CacheHitRate:              f64p(0.91),
			AgentPrefixStability:      f64p(0.97),
			DecodeTPSMedian:           f64p(44.2),
			DecodeCurve:               []agentbench.DecodeCurvePoint{},
			PrimaryTurns:              6,
			TotalToolCalls:            8,
			ValidToolCallRate:         f64p(1.0),
			ProtocolErrors:            0,
			CompactionCount:           0,
			CompletionStatus:          agentbench.CompletionStatusCompleted,
			WallTimeS:                 f64p(120.0),
			ModelTimeS:                f64p(108.0),
			AgentOverheadS:            f64p(12.0),
		},
		Verification: &agentbench.VerificationResult{
			Passed:      true,
			PassedCount: 4,
			TotalCount:  4,
			Score:       1.0,
			Assertions:  []agentbench.AssertionResult{{ID: "a1", Passed: true, Message: "ok"}},
		},
		Resources: &agentbench.ResourceSummary{
			SamplesCount: 10,
			PeakRSSBytes: i64p(4 * GiB),
		},
		Execution: &agentbench.ExecutionSummary{DriverExitCode: 0},
	}
}

func validAgentBenchPlan() map[string]any {
	return map[string]any{
		"schema_version": SchemaVersion,
		"run_id":         "agent-mx-01",
		"node":           "mac-studio",
		"suite":          agentbench.SuiteID,
		"agent_id":       "dima",
		"scenario_id":    agentbench.DefaultScenarioID,
		"reasoning_mode": "off",
		"repeats":        1,
		"groups": []any{
			map[string]any{
				"id": "g1",
				"engines": []any{
					map[string]any{"name": "llama", "path": "/opt/llama-server", "family": "llama-cpp"},
					map[string]any{"name": "splash", "path": "/opt/splash", "family": "splash"},
					map[string]any{"name": "mlx", "path": "/opt/mlx_lm.server", "family": "mlx-lm"},
				},
				"models":        []any{map[string]any{"name": "Qwen3", "path": "/models/qwen3.gguf"}},
				"context_sizes": []any{131072, 204800},
				"variants":      []any{map[string]any{"label": "default", "args": []any{}}},
			},
		},
	}
}

func TestAgentBenchPlanValidationAndExpansion(t *testing.T) {
	plan, err := CheckPlan(validAgentBenchPlan())
	if err != nil {
		t.Fatalf("CheckPlan valid agent-interaction plan: %v", err)
	}
	trials, err := Expand(plan)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if len(trials) != 6 {
		t.Fatalf("expected 6 expanded trials, got %d", len(trials))
	}
	for _, tr := range trials {
		if tr.AgentID != "dima" || tr.ScenarioID != agentbench.DefaultScenarioID || tr.Repeats != 1 {
			t.Fatalf("unexpected agent trial metadata: %+v", tr)
		}
	}

	badCtx := validAgentBenchPlan()
	badCtx["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{65536}
	if _, err := CheckPlan(badCtx); err == nil || !strings.Contains(err.Error(), "context_unsupported") {
		t.Fatalf("expected context_unsupported for 65536, got %v", err)
	}

	badSmoke := validAgentBenchPlan()
	badSmoke["smoke"] = map[string]any{"suite": agentbench.SuiteID, "min_pass_rate": 0.5}
	if _, err := CheckPlan(badSmoke); err == nil || !strings.Contains(err.Error(), "smoke_agent_bench_unsupported") {
		t.Fatalf("expected smoke_agent_bench_unsupported, got %v", err)
	}
}

func TestExtractAgentBenchMetricsAndReport(t *testing.T) {
	res := sampleAgentBenchResult()
	metrics, ok, reason := ExtractAgentBenchMetrics(res)
	if !ok || reason != "" {
		t.Fatalf("ExtractAgentBenchMetrics failed: ok=%v reason=%q", ok, reason)
	}
	if metrics["passed"] != int64(4) || metrics["total"] != int64(4) {
		t.Fatalf("unexpected passed/total: %+v", metrics)
	}
	if metrics["agent_id"] != "dima" || metrics["scenario_id"] != agentbench.DefaultScenarioID || metrics["context_tier"] != agentbench.Tier200K {
		t.Fatalf("unexpected agent metadata in metrics: %+v", metrics)
	}
	if _, isMap := metrics["agent_metrics"].(map[string]any); !isMap {
		t.Fatalf("expected agent_metrics map, got %T", metrics["agent_metrics"])
	}

	reportDir := filepath.Join(t.TempDir(), "report", "agent-interaction", "trial-1")
	if err := WriteAgentBenchTrialReport(reportDir, "trial-1", res); err != nil {
		t.Fatalf("WriteAgentBenchTrialReport: %v", err)
	}
	rawRes, err := os.ReadFile(filepath.Join(reportDir, "agent-interaction-result.json"))
	if err != nil {
		t.Fatalf("read result json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(rawRes, &parsed); err != nil || parsed["kind"] != agentbench.ResultKind {
		t.Fatalf("invalid result json: err=%v kind=%v", err, parsed["kind"])
	}
	md, err := os.ReadFile(filepath.Join(reportDir, "summary.md"))
	if err != nil || !strings.Contains(string(md), "Agent 交互摘要") || !strings.Contains(string(md), "dima") {
		t.Fatalf("unexpected summary.md: err=%v content=%q", err, string(md))
	}

	partial := sampleAgentBenchResult()
	partial.Metrics.CompletionStatus = agentbench.CompletionStatusTaskFailed
	partial.Verification.Passed = false
	partial.Verification.PassedCount = 10
	partial.Verification.TotalCount = 12
	if _, ok, reason := ExtractAgentBenchMetrics(partial); !ok || reason != "" {
		t.Fatalf("task_failed with exit 0 should be complete: ok=%v reason=%q", ok, reason)
	}
	partial.Execution.DriverExitCode = 1
	if _, ok, _ := ExtractAgentBenchMetrics(partial); ok {
		t.Fatal("task_failed with nonzero exit code must be incomplete")
	}
	timedOut := sampleAgentBenchResult()
	timedOut.Metrics.CompletionStatus = agentbench.CompletionStatusTimeout
	timedOut.Execution.TimedOut = true
	if _, ok, reason := ExtractAgentBenchMetrics(timedOut); ok || reason != agentbench.CompletionStatusTimeout {
		t.Fatalf("timeout run must be incomplete: ok=%v reason=%q", ok, reason)
	}
}

func TestRunMatrixAgentBenchSummarySchemaValid(t *testing.T) {
	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "out")
	planPath := filepath.Join(tmp, "plan.json")
	plan := map[string]any{
		"schema_version": SchemaVersion,
		"run_id":         "agent-mx-e2e",
		"node":           "test-node",
		"suite":          agentbench.SuiteID,
		"agent_id":       "codex",
		"scenario_id":    agentbench.DefaultScenarioID,
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "splash", "path": "/opt/splash", "family": "splash"}},
				"models":        []any{map[string]any{"name": "Qwen3", "path": "/models/qwen3"}},
				"context_sizes": []any{204800},
			},
		},
	}
	rawPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	if err := os.WriteFile(planPath, rawPlan, 0o600); err != nil {
		t.Fatalf("write plan: %v", err)
	}
	settle := time.Duration(0)
	res := sampleAgentBenchResult()
	res.Agent.ID = "codex"
	res.Metrics.AgentID = "codex"

	code, summary, err := RunMatrix(context.Background(), planPath, outDir, MatrixDeps{
		SettleDuration: &settle,
		Probes: &Probes{
			AvailableRAM: func(context.Context) int64 { return 64 * GiB },
			HostDirty:    func(context.Context) bool { return false },
			ProcessNames: func(context.Context) map[string]struct{} { return nil },
		},
		RunTrial: func(_ context.Context, _ string, params map[string]any) (TrialOutcome, error) {
			if params["agent_id"] != "codex" {
				t.Errorf("expected agent_id=codex, got %v", params["agent_id"])
			}
			repDir := asString(params["agent_bench_report_dir"])
			if repDir == "" || !strings.Contains(filepath.ToSlash(repDir), "/report/agent-interaction/") {
				t.Errorf("unexpected agent_bench_report_dir: %q", repDir)
			}
			return finalizeAgentBenchTrial("splash", filepath.Join(outDir, "trials", "run"), repDir, "g1--e0m0--c204800--default", nil, res)
		},
	})
	if err != nil || code != ExitComplete {
		t.Fatalf("RunMatrix failed: code=%d err=%v summary=%+v", code, err, summary)
	}
	if err := ValidateSummaryDocument(summary); err != nil {
		t.Fatalf("matrix_summary schema validation failed: %v", err)
	}
	rows, _ := asSliceOfMaps(summary["trials"])
	if len(rows) != 1 || rows[0]["agent_id"] != "codex" || rows[0]["context_tier"] != int64(204800) {
		t.Fatalf("unexpected summary trial row: %+v", rows)
	}
	repJSON := filepath.Join(outDir, "report", "agent-interaction", "g1--e0m0--c204800--default", "agent-interaction-result.json")
	if _, err := os.Stat(repJSON); err != nil {
		t.Fatalf("expected agent-interaction-result.json at %s: %v", repJSON, err)
	}
}
