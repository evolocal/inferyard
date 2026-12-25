package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
)

func TestRunParamsParseComposeTiersAndShadowing(t *testing.T) {
	req := StandaloneStartRequest{
		ContextSize: 16384, GPULayers: ptr(24), Threads: ptr(6),
		ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-np", "4", "--temp", "0.2"},
	}
	p := ParseRunParams("llama-cpp", req)
	if p.FlashAttn != "on" || p.KVCacheType != "q8_0" || p.ParallelSlots != "4" || !slices.Equal(p.ExtraArgs, []string{"--temp", "0.2"}) {
		t.Fatalf("ParseRunParams mismatch: %+v", p)
	}
	memTier := p.WithTier("llama-cpp", RunParamsTierMemory)
	if memTier.FlashAttn != "on" || memTier.KVCacheType != "q8_0" || memTier.ParallelSlots != "" {
		t.Fatalf("WithTier memory mismatch: %+v", memTier)
	}
	if InferRunParamsTier("llama-cpp", RunParams{}.WithTier("llama-cpp", RunParamsTierThroughput)) != RunParamsTierThroughput {
		t.Fatal("expected InferRunParamsTier throughput")
	}
	if InferRunParamsTier("vllm", RunParams{}.WithTier("vllm", RunParamsTierMemory)) != RunParamsTierMemory {
		t.Fatal("expected vllm memory tier")
	}
	if InferRunParamsTier("omlx", RunParams{}.WithTier("omlx", RunParamsTierThroughput)) != RunParamsTierThroughput {
		t.Fatal("expected omlx throughput tier")
	}
	dropped := RunParams{ExtraArgs: []string{"--kv-bits", "8", "--seed", "1"}}.DropShadowedFlags("mlx-lm", RunParamMLXKVBits)
	if !slices.Equal(dropped.ExtraArgs, []string{"--seed", "1"}) {
		t.Fatalf("DropShadowedFlags mismatch: %v", dropped.ExtraArgs)
	}
}

func TestRunQueueExecuteCancelAndExclusivitySQLite(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	bin, err := os.Executable()
	must(t, err)

	cfgDir := filepath.Join(ws, "bound", "b1")
	writeTestCandidate(t, cfgDir, bin, []string{"--port", "18081", "--host", "127.0.0.1"})
	raw, err := os.ReadFile(filepath.Join(cfgDir, "candidate.toml"))
	must(t, err)
	patched := strings.Replace(string(raw), `root = "results"`, `root = "`+filepath.ToSlash(filepath.Join(ws, "results"))+`"`, 1)
	cfgPath := filepath.Join(cfgDir, "config.toml")
	mustWriteFile(t, cfgPath, []byte(patched), 0o600)

	t.Cleanup(SetTestExecuteSingleRun(func(_ context.Context, opts iyruntime.SingleRunOptions) iyruntime.RunResult {
		return iyruntime.RunResult{ExitCode: 0, Status: "complete", Completeness: "complete"}
	}))

	tasks, apiErr := s.StartRuns(StartRunsRequest{ConfigPaths: []string{cfgPath}, AllowSingleBundle: ptr(true)})
	if apiErr != nil || len(tasks) != 1 {
		t.Fatalf("StartRuns: tasks=%+v err=%+v", tasks, apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		detail, err := s.RunDetail(tasks[0].TaskId)
		return err == nil && detail.Task.State == "done"
	})

	s.recordRunExclusivityWithEvidence("run-1", ExclusivityExclusive, nil)
	s.recordRunExclusivityWithEvidence("run-2", ExclusivityExternal, &ExclusivityEvidence{Source: "probe", Port: 8080, Clients: []string{"curl"}})
	s.recordReportExclusivity("rep-1", []string{"run-1", "run-2"})
	if got := s.ReportExclusivity("rep-1"); got != ExclusivityExternal {
		t.Fatalf("expected external exclusivity, got %q", got)
	}
	if mergeExclusivityStatus(ExclusivityExclusive, ExclusivityExclusive) != ExclusivityExclusive ||
		mergeExclusivityStatus(ExclusivityExclusive, ExclusivityExternal) != ExclusivityExternal {
		t.Fatal("mergeExclusivityStatus mismatch")
	}

	outside := t.TempDir()
	symChild := filepath.Join(ws, "candidates", "evil-link")
	requireSymlink(t, outside, symChild)
	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", symChild); ok {
		t.Fatal("expected symlink child rejected by safeWorkspaceDirectChildDir")
	}
}

func sampleReadableAgentResult(runID string, tier int64) inferyard.AgentInteractionResult {
	sha := strings.Repeat("a", 64)
	prefillSrc := agentbench.PrefillSourceEngine
	return inferyard.AgentInteractionResult{
		SchemaVersion:  agentbench.SchemaVersion,
		Kind:           agentbench.ResultKind,
		ReadState:      agentbench.ReadStateReadable,
		Profile:        agentbench.ProfileID,
		Suite:          agentbench.SuiteID,
		RunID:          runID,
		StartedAt:      "2026-12-25T01:00:00Z",
		FinishedAt:     "2026-12-25T01:02:00Z",
		ManifestSHA256: &sha,
		Sealed:         true,
		Model:          &agentbench.ModelInfo{DisplayName: "Qwen3.5-35B-A3B", ServedModel: "qwen3.5"},
		Engine:         &agentbench.EngineInfo{Adapter: "mlx-lm", Release: "0.24.0", BaseURL: "http://127.0.0.1:48857"},
		Agent: &agentbench.AgentInfo{
			ID: "dima", DisplayName: "Dima", Version: "0.14.2",
			ProtocolMode: proxy.ProtocolModeNativeChat, ProtocolModesObserved: []proxy.ProtocolMode{proxy.ProtocolModeNativeChat},
		},
		Scenario: &agentbench.ScenarioInfo{
			ID: agentbench.DefaultScenarioID, Version: "1.0.0", ContextTier: tier,
			TargetStartTokens: 131072, TargetMaxTokens: 196608, SweetSpotMinPeakTokens: 155648,
		},
		Calibration: &agentbench.CalibrationResult{
			Source: agentbench.CalibrationSourceTokenize, SampleBytes: 4096, BytesPerToken: 4.0,
		},
		Metrics: &agentbench.CommunityAgentMetrics{
			AgentID: "dima", AgentVersion: "0.14.2", ProtocolMode: proxy.ProtocolModeNativeChat,
			ScenarioID: agentbench.DefaultScenarioID, ContextTier: tier,
			ActualContextMinTokens: ptr(int64(132000)), ActualContextMedianTokens: ptr(int64(156000)), ActualContextMaxTokens: ptr(int64(182000)),
			SweetSpotReached: true, ColdPrefillTPS: ptr(1120.5), ColdTTFTS: ptr(118.2), PrefillSource: &prefillSrc,
			WarmTTFTP50MS: ptr(410.0), WarmTTFTP95MS: ptr(790.0), CacheHitRate: ptr(0.94),
			AgentPrefixStability: ptr(0.98), DecodeTPSMedian: ptr(55.4),
			DecodeCurve: []agentbench.DecodeCurvePoint{
				{Bucket: "128K-160K", MinTokens: 131072, MaxTokens: 163840, Turns: 4, DecodeTPSMedian: ptr(58.0), WarmTTFTMedianMS: ptr(390.0)},
			},
			PrimaryTurns: 6, TotalToolCalls: 11, ValidToolCallRate: ptr(1.0),
			CompletionStatus: agentbench.CompletionStatusCompleted,
			WallTimeS: ptr(120.0), ModelTimeS: ptr(110.0), AgentOverheadS: ptr(10.0),
		},
		TurnsSummary: &agentbench.TurnsSummary{TotalRequests: 6, PrimaryTurns: 6},
		Verification: &agentbench.VerificationResult{
			Passed: true, PassedCount: 2, TotalCount: 2, Score: 1.0,
			Assertions: []agentbench.AssertionResult{
				{ID: "tests-pass", Passed: true, Message: "ok"},
				{ID: "patch-applied", Passed: true, Message: "ok"},
			},
		},
		Resources: &agentbench.ResourceSummary{SamplesCount: 10, PeakRSSBytes: ptr(int64(16 << 30))},
		Execution: &agentbench.ExecutionSummary{DriverExitCode: 0},
	}
}

func TestAgentBenchValidationPersistenceAndHistory(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// Request normalization & validation.
	norm, apiErr := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "dima"})
	if apiErr != nil || norm.Context != inferyard.DefaultAgentInteractionTier || norm.Scenario != agentbench.DefaultScenarioID || norm.ReasoningMode != "off" || norm.Repeats != 1 {
		t.Fatalf("normalizeAgentBenchRequest defaults mismatch: %+v err=%+v", norm, apiErr)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "unknown-cli"}); err == nil || err.Code != "agent_driver_unsupported" {
		t.Fatalf("expected agent_driver_unsupported, got %+v", err)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "codex", Context: 65536}); err == nil || err.Code != "context_unsupported" {
		t.Fatalf("expected context_unsupported for legacy 64K tier, got %+v", err)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "dima", ReasoningMode: "on"}); err == nil || err.Code != "invalid_reasoning_mode" {
		t.Fatalf("expected invalid_reasoning_mode for reasoning_mode=on, got %+v", err)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "dima", ReasoningMode: "auto"}); err == nil || err.Code != "invalid_reasoning_mode" {
		t.Fatalf("expected invalid_reasoning_mode for unsupported reasoning_mode, got %+v", err)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "dima", Repeats: 2}); err == nil || err.Code != "invalid_repeats" {
		t.Fatalf("expected invalid_repeats for repeats=2, got %+v", err)
	}
	if _, err := normalizeAgentBenchRequest(StartAgentBenchRequest{Model: "m1", Engine: "mlx-lm", AgentID: "dima", Repeats: -1}); err == nil || err.Code != "invalid_repeats" {
		t.Fatalf("expected invalid_repeats for repeats=-1, got %+v", err)
	}

	// Driver detection hook.
	t.Cleanup(SetTestDetectAgentDrivers(func(context.Context) []agentbench.DriverInfo {
		return []agentbench.DriverInfo{
			{ID: "dima", DisplayName: "Dima", Available: true, Version: "0.14.2"},
			{ID: "codex", DisplayName: "Codex", Available: false, DetectError: "not found"},
		}
	}))
	drvs := s.DetectAgentDrivers(context.Background())
	if len(drvs) != 2 || !drvs[0].Available || drvs[1].Available {
		t.Fatalf("DetectAgentDrivers mismatch: %+v", drvs)
	}

	// Seed SQLite task AND a disk task under logs/agent-bench-tasks/*.json.
	dbTask := RunTask{
		TaskId: "db-agent-1", Kind: "agent_bench", State: "done", CreatedAt: "2026-12-25T01:02:00Z",
		AgentBench: &AgentBenchTask{
			Model: "m1", DisplayModel: "Qwen3.5-35B-A3B", Engine: "mlx-lm", DisplayEngine: "mlx-lm",
			AgentID: "dima", AgentVersion: "0.14.2", Scenario: agentbench.DefaultScenarioID,
			Context: inferyard.AgentInteractionTier200K, Stage: "done",
		},
	}
	must(t, s.saveAgentBenchTaskDB(ws, dbTask))
	diskTask := agentBenchTaskWire{Version: 1, Task: RunTask{
		TaskId: "disk-agent-2", Kind: "agent_bench", State: "done", CreatedAt: "2026-12-25T01:01:00Z",
		AgentBench: &AgentBenchTask{
			Model: "m2", Engine: "llama-cpp", AgentID: "codex", Scenario: agentbench.DefaultScenarioID,
			Context: inferyard.AgentInteractionTier128K, Stage: "done",
		},
	}}
	rawDisk, _ := json.Marshal(diskTask)
	mustWriteFile(t, filepath.Join(ws, "logs", "agent-bench-tasks", "disk-agent-2.json"), rawDisk, 0o600)
	// Sidecar *.result.json files in logs/agent-bench-tasks must be ignored as task records.
	rawSidecar, _ := json.Marshal(sampleReadableAgentResult("disk-agent-2", agentbench.Tier128K))
	mustWriteFile(t, filepath.Join(ws, "logs", "agent-bench-tasks", "disk-agent-2.result.json"), rawSidecar, 0o600)

	hist, apiErr := s.AgentBenchHistory()
	if apiErr != nil || len(hist) != 2 || hist[0].TaskId != "db-agent-1" || hist[1].TaskId != "disk-agent-2" {
		t.Fatalf("AgentBenchHistory mismatch: %+v err=%+v", hist, apiErr)
	}

	// Save & load persisted AgentInteractionResult from workspace.db.
	res := sampleReadableAgentResult("db-agent-1", agentbench.Tier200K)
	must(t, s.saveAgentBenchResultDB(ws, "db-agent-1", res))
	loaded, readErr := s.ReadAgentBench(context.Background(), "db-agent-1")
	if readErr != nil || loaded.RunID != "db-agent-1" || loaded.Metrics == nil || loaded.Metrics.AgentID != "dima" {
		t.Fatalf("ReadAgentBench mismatch: res=%+v err=%+v", loaded, readErr)
	}

	// Engine display normalization must never surface "unknown".
	for _, tc := range []struct {
		adapter, release, want string
	}{
		{"llama-cpp", "unknown", "llama.cpp"},
		{"llama-cpp", "UNKNOWN", "llama.cpp"},
		{"llama-cpp", "", "llama.cpp"},
		{"llama-cpp", "b8512", "llama.cpp · b8512"},
		{"llama-cpp", "llama.cpp · b8512", "llama.cpp · b8512"},
		{"llama.cpp · b8512", "b8512", "llama.cpp · b8512"},
		{"mlx-lm", "0.24.0", "mlx-lm · 0.24.0"},
		{"unknown", "unknown", ""},
	} {
		if got := FormatAgentBenchEngineDisplay(tc.adapter, tc.release); got != tc.want {
			t.Fatalf("FormatAgentBenchEngineDisplay(%q, %q) = %q, want %q", tc.adapter, tc.release, got, tc.want)
		}
	}

	// Auto-discovery of sealed agent-interaction run on disk with Release="unknown".
	sealedDir := filepath.Join(ws, "results", "agent-bench-discovered")
	mustWriteFile(t, filepath.Join(sealedDir, "manifest.json"), []byte(`{"kind":"`+agentbench.ManifestKind+`","sealed":true}`), 0o600)
	t.Cleanup(SetTestAnalyzeAgentBench(func(dir string) (*agentbench.Result, error) {
		r := sampleReadableAgentResult("discovered-1", agentbench.Tier200K)
		r.Engine = &agentbench.EngineInfo{Adapter: "llama-cpp", Release: "unknown"}
		return &r, nil
	}))
	hist2, apiErr := s.AgentBenchHistory()
	if apiErr != nil {
		t.Fatalf("AgentBenchHistory after discovery: %+v", apiErr)
	}
	idx := slices.IndexFunc(hist2, func(r RunTask) bool { return r.TaskId == "discovered-1" })
	if idx < 0 || hist2[idx].AgentBench == nil || hist2[idx].AgentBench.DisplayEngine != "llama.cpp" || hist2[idx].EngineName != "llama.cpp" || hist2[idx].AgentBench.PassedAssertions != 2 || hist2[idx].AgentBench.TotalAssertions != 2 {
		t.Fatalf("discovered agent bench row mismatch: %+v", hist2)
	}
}
