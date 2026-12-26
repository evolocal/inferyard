package agentbench

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

func TestAnalyzeRunMathNullabilityAndTamperRejection(t *testing.T) {
	sch := compileAgentResultSchema(t)
	runDir := t.TempDir()
	tier, _ := LookupTierSpec(Tier200K)

	runMeta := runMetadataDoc{
		SchemaVersion: SchemaVersion,
		RunID:         "agent-dima-test-001",
		Suite:         SuiteID,
		Profile:       ProfileID,
		StartedAt:     "2026-12-25T00:00:00Z",
		FinishedAt:    "2026-12-25T00:01:00Z",
		WallTimeS:     60.0,
		Model:         ModelInfo{DisplayName: "Qwen3-32B", ServedModel: "qwen3-32b"},
		Engine:        EngineInfo{Adapter: "local_openai_v1", Release: "llama.cpp-b5000", BaseURL: "http://127.0.0.1:8080/v1"},
		Agent: AgentInfo{
			ID:                    "dima",
			DisplayName:           "Dima",
			Version:               "dimcode 0.1.0-alpha.39",
			BinarySHA256:          stringPtr(strings.Repeat("a", 64)),
			ProtocolMode:          proxy.ProtocolModeNativeChat,
			ProtocolModesObserved: []proxy.ProtocolMode{proxy.ProtocolModeNativeChat},
		},
		Scenario: ScenarioInfo{
			ID:                     DefaultScenarioID,
			Version:                BundleVersion,
			ContextTier:            tier.ContextTier,
			TargetStartTokens:      tier.TargetStart,
			TargetMaxTokens:        tier.TargetMax,
			SweetSpotMinPeakTokens: tier.SweetSpotMinPeak,
		},
		Calibration: CalibrationResult{
			Source:                  CalibrationSourceTokenize,
			SampleBytes:             4096,
			SampleTokens:            int64Ptr(1280),
			BytesPerToken:           3.2,
			DriverBaseOverheadBytes: dimaBaseOverheadBytes,
			SeedPromptBytes:         354000,
		},
		Execution: ExecutionSummary{DriverExitCode: 0},
	}

	turns := []proxy.TurnRecord{
		{
			TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary,
			APIEndpoint: "/v1/chat/completions", ProtocolMode: proxy.ProtocolModeNativeChat,
			HTTPStatus: 200, RequestToolsCount: 27,
			PromptTokens: int64Ptr(120000), CachedTokens: int64Ptr(0), NewPromptTokens: int64Ptr(120000),
			CompletionTokens: int64Ptr(120), TTFTMS: float64Ptr(15000), FirstAnswerMS: float64Ptr(15500),
			GenerationMS: float64Ptr(3000), TotalMS: float64Ptr(18000), ClientDecodeTPS: float64Ptr(39.6),
			EngineTimings: &proxy.EngineTimings{
				PromptN: int64Ptr(120000), PromptMS: float64Ptr(14800), PromptPerSecond: float64Ptr(8108.1),
				PredictedN: int64Ptr(120), PredictedMS: float64Ptr(2900), PredictedPerSecond: float64Ptr(41.3),
			},
			ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
		{
			TurnIndex: 2, PrimaryIndex: 0, Role: proxy.TurnRoleAuxiliary,
			APIEndpoint: "/v1/chat/completions", ProtocolMode: proxy.ProtocolModeNativeChat,
			HTTPStatus: 200, RequestToolsCount: 0,
			PromptTokens: int64Ptr(180), CompletionTokens: int64Ptr(6),
			TTFTMS: float64Ptr(40), TotalMS: float64Ptr(100),
		},
		{
			TurnIndex: 3, PrimaryIndex: 2, Role: proxy.TurnRolePrimary,
			APIEndpoint: "/v1/chat/completions", ProtocolMode: proxy.ProtocolModeNativeChat,
			HTTPStatus: 200, RequestToolsCount: 27, CommonPrefixRatio: float64Ptr(0.99),
			PromptTokens: int64Ptr(140000), CachedTokens: int64Ptr(120000), NewPromptTokens: int64Ptr(20000),
			CompletionTokens: int64Ptr(100), TTFTMS: float64Ptr(1200), FirstAnswerMS: float64Ptr(1300),
			GenerationMS: float64Ptr(2600), TotalMS: float64Ptr(3800), ClientDecodeTPS: float64Ptr(38.0),
			ToolCallsCount: 2, ToolCallsValidJSON: 2,
		},
		{
			TurnIndex: 4, PrimaryIndex: 3, Role: proxy.TurnRolePrimary,
			APIEndpoint: "/v1/chat/completions", ProtocolMode: proxy.ProtocolModeNativeChat,
			HTTPStatus: 200, RequestToolsCount: 27, CommonPrefixRatio: float64Ptr(0.97),
			PromptTokens: int64Ptr(170000), CachedTokens: int64Ptr(140000), NewPromptTokens: int64Ptr(30000),
			CompletionTokens: int64Ptr(80), TTFTMS: float64Ptr(1800), FirstAnswerMS: float64Ptr(1900),
			GenerationMS: float64Ptr(2400), TotalMS: float64Ptr(4200), ClientDecodeTPS: float64Ptr(32.9),
			ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
		{
			TurnIndex: 5, PrimaryIndex: 0, Role: proxy.TurnRoleCompaction,
			APIEndpoint: "/v1/chat/completions", ProtocolMode: proxy.ProtocolModeNativeChat,
			HTTPStatus: 200, RequestToolsCount: 27,
			PromptTokens: int64Ptr(90000), CompletionTokens: int64Ptr(60),
			TTFTMS: float64Ptr(500), TotalMS: float64Ptr(1500),
		},
	}

	verif := VerificationResult{
		Passed:      true,
		PassedCount: 5,
		TotalCount:  5,
		Score:       1.0,
		Assertions:  []AssertionResult{{ID: "bug01_limits_fixed", Passed: true, Message: "ok"}},
		DiffSHA256:  stringPtr(strings.Repeat("b", 64)),
		DiffBytes:   42,
	}

	writeSealedFixture(t, runDir, runMeta, turns, verif, []map[string]any{
		{"metric_name": "service_rss", "value": 1024 * 1024 * 1024},
		{"metric_name": "service_rss", "value": 2 * 1024 * 1024 * 1024},
		{"metric_name": "service_gpu_memory", "value": 8 * 1024 * 1024 * 1024},
		{"metric_name": "system_mem_available", "value": 16 * 1024 * 1024 * 1024},
	})

	res, err := AnalyzeRun(runDir)
	if err != nil {
		t.Fatalf("AnalyzeRun failed: %v", err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	validateAgainstSchema(t, sch, raw)

	m := res.Metrics
	if m.PrimaryTurns != 3 || m.CompactionCount != 1 || res.TurnsSummary.AuxiliaryTurns != 1 {
		t.Fatalf("unexpected turn counts: primary=%d compact=%d aux=%d", m.PrimaryTurns, m.CompactionCount, res.TurnsSummary.AuxiliaryTurns)
	}
	if !m.SweetSpotReached {
		t.Fatalf("expected sweet_spot_reached=true (max=%v >= %d)", m.ActualContextMaxTokens, tier.SweetSpotMinPeak)
	}
	if m.PrefillSource == nil || *m.PrefillSource != PrefillSourceEngine || m.ColdPrefillTPS == nil || *m.ColdPrefillTPS != 8108.1 {
		t.Fatalf("unexpected cold prefill: tps=%v source=%v", m.ColdPrefillTPS, m.PrefillSource)
	}
	if m.CacheHitRate == nil || *m.CacheHitRate < 0.83 || *m.CacheHitRate > 0.85 {
		t.Fatalf("unexpected cache_hit_rate: %v", m.CacheHitRate)
	}
	if m.AgentPrefixStability == nil || *m.AgentPrefixStability < 0.97 || *m.AgentPrefixStability > 0.99 {
		t.Fatalf("unexpected agent_prefix_stability: %v", m.AgentPrefixStability)
	}
	if len(m.DecodeCurve) != 3 || m.DecodeCurve[0].Bucket != "96k" || m.DecodeCurve[1].Bucket != "128k" || m.DecodeCurve[2].Bucket != "160k" {
		t.Fatalf("unexpected decode curve: %+v", m.DecodeCurve)
	}
	if m.DecodeCurve[0].WarmTTFTMedianMS != nil {
		t.Fatalf("expected nil warm_ttft_median_ms for Turn-1-only bucket, got %v", *m.DecodeCurve[0].WarmTTFTMedianMS)
	}
	if res.Resources.PeakRSSBytes == nil || *res.Resources.PeakRSSBytes != 2*1024*1024*1024 {
		t.Fatalf("unexpected peak_rss_bytes: %+v", res.Resources)
	}

	cm := res.ToCommunityMetrics()
	cmRaw, err := json.Marshal(cm)
	if err != nil {
		t.Fatalf("marshal CommunityAgentMetrics: %v", err)
	}
	var cmMap map[string]any
	if err := json.Unmarshal(cmRaw, &cmMap); err != nil {
		t.Fatalf("unmarshal CommunityAgentMetrics: %v", err)
	}
	expectedKeys := []string{
		"agent_id", "agent_version", "protocol_mode", "scenario_id", "context_tier",
		"actual_context_min_tokens", "actual_context_median_tokens", "actual_context_max_tokens",
		"sweet_spot_reached", "cold_prefill_tps", "cold_ttft_s", "prefill_source",
		"warm_ttft_p50_ms", "warm_ttft_p95_ms", "incremental_prefill_tps",
		"cache_hit_rate", "agent_prefix_stability", "decode_tps_median", "decode_curve",
		"primary_turns", "total_tool_calls", "valid_tool_call_rate", "protocol_errors",
		"compaction_count", "completion_status", "wall_time_s", "model_time_s", "agent_overhead_s",
	}
	if len(cmMap) != len(expectedKeys) {
		t.Fatalf("CommunityAgentMetrics key count = %d, want %d", len(cmMap), len(expectedKeys))
	}
	for _, k := range expectedKeys {
		if _, ok := cmMap[k]; !ok {
			t.Fatalf("CommunityAgentMetrics missing key %q", k)
		}
	}

	turnsPath := filepath.Join(runDir, "turns.jsonl")
	orig, _ := os.ReadFile(turnsPath)
	if err := os.WriteFile(turnsPath, append(orig, []byte(" ")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRun(runDir); err == nil {
		t.Fatal("expected AnalyzeRun to fail closed on tampered turns.jsonl")
	}
}

func TestAnalyzeRunPreservesNullForMissingMetrics(t *testing.T) {
	sch := compileAgentResultSchema(t)
	runDir := t.TempDir()
	tier, _ := LookupTierSpec(Tier128K)

	runMeta := runMetadataDoc{
		SchemaVersion: SchemaVersion,
		RunID:         "agent-codex-null-001",
		Suite:         SuiteID,
		Profile:       ProfileID,
		StartedAt:     "2026-12-25T00:00:00Z",
		FinishedAt:    "2026-12-25T00:00:05Z",
		WallTimeS:     5.0,
		Model:         ModelInfo{DisplayName: "test-model", ServedModel: "test-model"},
		Engine:        EngineInfo{Adapter: "local_openai_v1", Release: "v1", BaseURL: "http://127.0.0.1:8080/v1"},
		Agent: AgentInfo{
			ID:                    "codex",
			DisplayName:           "Codex",
			Version:               "codex-cli 0.180.0",
			ProtocolMode:          proxy.ProtocolModeResponsesToChatBridge,
			ProtocolModesObserved: []proxy.ProtocolMode{proxy.ProtocolModeResponsesToChatBridge},
		},
		Scenario: ScenarioInfo{
			ID:                     DefaultScenarioID,
			Version:                BundleVersion,
			ContextTier:            tier.ContextTier,
			TargetStartTokens:      tier.TargetStart,
			TargetMaxTokens:        tier.TargetMax,
			SweetSpotMinPeakTokens: tier.SweetSpotMinPeak,
		},
		Calibration: CalibrationResult{
			Source:                  CalibrationSourceHeuristic,
			SampleBytes:             4096,
			BytesPerToken:           3.2,
			DriverBaseOverheadBytes: codexBaseOverheadBytes,
			SeedPromptBytes:         0,
		},
		Execution: ExecutionSummary{DriverExitCode: 1, ErrorMessage: stringPtr("failed")},
	}

	verif := VerificationResult{Passed: false, PassedCount: 1, TotalCount: 5, Score: 0.2, Assertions: []AssertionResult{}}
	writeSealedFixture(t, runDir, runMeta, nil, verif, nil)

	res, err := AnalyzeRun(runDir)
	if err != nil {
		t.Fatalf("AnalyzeRun failed: %v", err)
	}
	raw, _ := json.Marshal(res)
	validateAgainstSchema(t, sch, raw)

	m := res.Metrics
	if m.ColdPrefillTPS != nil || m.ColdTTFTS != nil || m.PrefillSource != nil ||
		m.WarmTTFTP50MS != nil || m.WarmTTFTP95MS != nil || m.CacheHitRate != nil ||
		m.AgentPrefixStability != nil || m.DecodeTPSMedian != nil || m.ValidToolCallRate != nil {
		t.Fatalf("expected all unmeasured metrics to remain nil, got %+v", m)
	}
	if m.CompletionStatus != CompletionStatusTaskFailed {
		t.Fatalf("completion_status = %q, want %q", m.CompletionStatus, CompletionStatusTaskFailed)
	}
}

func writeSealedFixture(
	t *testing.T,
	runDir string,
	runMeta runMetadataDoc,
	turns []proxy.TurnRecord,
	verif VerificationResult,
	telemetry []map[string]any,
) {
	t.Helper()
	if err := writeIndentedJSON(filepath.Join(runDir, "run.json"), runMeta); err != nil {
		t.Fatal(err)
	}
	var turnsBuf bytes.Buffer
	for _, tr := range turns {
		b, err := json.Marshal(tr)
		if err != nil {
			t.Fatal(err)
		}
		turnsBuf.Write(b)
		turnsBuf.WriteByte('\n')
	}
	if err := evidence.AtomicBytes(filepath.Join(runDir, "turns.jsonl"), turnsBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := writeIndentedJSON(filepath.Join(runDir, "verification.json"), verif); err != nil {
		t.Fatal(err)
	}
	if err := evidence.AtomicBytes(filepath.Join(runDir, "workspace.diff"), []byte("")); err != nil {
		t.Fatal(err)
	}
	var telBuf bytes.Buffer
	for _, row := range telemetry {
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		telBuf.Write(b)
		telBuf.WriteByte('\n')
	}
	if err := evidence.AtomicBytes(filepath.Join(runDir, "telemetry.jsonl"), telBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := sealRunManifest(runDir, runMeta.RunID, []string{"run.json", "turns.jsonl", "verification.json", "workspace.diff", "telemetry.jsonl"}); err != nil {
		t.Fatal(err)
	}
}

func TestComputeColdPrefillRequiresHTTP200(t *testing.T) {
	ttft := 200.0
	promptTok := int64(2000)
	for _, status := range []int{0, 400, 500, 503} {
		turns := []proxy.TurnRecord{{
			TurnIndex:    1,
			HTTPStatus:   status,
			TTFTMS:       &ttft,
			PromptTokens: &promptTok,
		}}
		tps, ttftS, src := computeColdPrefill(turns)
		if tps != nil || ttftS != nil || src != nil {
			t.Fatalf("HTTP %d Turn 1: got tps=%v ttft=%v src=%v, want all nil", status, tps, ttftS, src)
		}
	}

	okTurns := []proxy.TurnRecord{{
		TurnIndex:    1,
		HTTPStatus:   200,
		TTFTMS:       &ttft,
		PromptTokens: &promptTok,
	}}
	tps, ttftS, src := computeColdPrefill(okTurns)
	if tps == nil || *tps != 10000.0 || ttftS == nil || *ttftS != 0.2 || src == nil || *src != PrefillSourceClientTTFT {
		t.Fatalf("HTTP 200 Turn 1: got tps=%v ttft=%v src=%v", tps, ttftS, src)
	}
}

func TestReadTelemetrySummaryFailsClosedAndValidatesValues(t *testing.T) {
	badCases := []struct {
		name    string
		content string
	}{
		{
			name:    "truncated_json_line",
			content: "{\"metric_name\":\"service_rss\",\"value\":1048576}\n{\"metric_name\":\"service_rss\",\"value\":999999999\n",
		},
		{
			name:    "non_json_line",
			content: "{\"metric_name\":\"service_rss\",\"value\":1048576}\nnot json at all\n",
		},
		{
			name:    "json_null_line",
			content: "null\n",
		},
		{
			name:    "non_numeric_value",
			content: "{\"metric_name\":\"service_rss\",\"value\":1048576}\n{\"metric_name\":\"service_rss\",\"value\":\"garbage\"}\n",
		},
		{
			name:    "negative_value",
			content: "{\"metric_name\":\"service_rss\",\"value\":-1}\n",
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "telemetry.jsonl"), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			summary, err := readTelemetrySummary(dir)
			if err == nil {
				t.Fatalf("%s: expected error, got nil (summary=%+v)", tc.name, summary)
			}
			if summary.SamplesCount != 0 {
				t.Fatalf("%s: expected zero summary on error, got %+v", tc.name, summary)
			}
		})
	}

	// Valid numeric rows plus legitimate missing-sensor null rows from live_sampler.
	okDir := t.TempDir()
	okContent := strings.Join([]string{
		`{"metric_name":"service_rss","value":1048576}`,
		`{"metric_name":"service_gpu_memory","value":null,"missing_reason":"sensor_unavailable"}`,
		`{"metric_name":"service_rss","value":2097152}`,
		`{"metric_name":"system_mem_available","value":8388608}`,
		``,
	}, "\n")
	if err := os.WriteFile(filepath.Join(okDir, "telemetry.jsonl"), []byte(okContent), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, err := readTelemetrySummary(okDir)
	if err != nil {
		t.Fatalf("valid telemetry.jsonl failed: %v", err)
	}
	if summary.SamplesCount != 3 ||
		summary.PeakRSSBytes == nil || *summary.PeakRSSBytes != 2097152 ||
		summary.PeakVRAMBytes != nil ||
		summary.MinMemAvailableBytes == nil || *summary.MinMemAvailableBytes != 8388608 {
		t.Fatalf("unexpected valid telemetry summary: %+v", summary)
	}

	// Missing telemetry.jsonl remains optional.
	emptySummary, err := readTelemetrySummary(t.TempDir())
	if err != nil || emptySummary.SamplesCount != 0 {
		t.Fatalf("missing telemetry.jsonl: summary=%+v err=%v", emptySummary, err)
	}
}
