package community

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
	"inferyard/internal/store"
)

type agentFixtureOpts struct {
	runID          string
	driverExitCode int
	noTurns        bool
	cancelled      bool
	timedOut       bool
	errorCategory  *string
	httpStatus     int
	toolCalls      int
	zeroPass       bool
	allPass        bool
}

func writeCustomPartialAgentRunFixture(t *testing.T, runDir string, cfg agentFixtureOpts) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	runID := cfg.runID
	if runID == "" {
		runID = "agent-partial-01"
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
		Passed:      false,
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

func TestProjectStoreRunPreservesNonPerfectAgentInteractionQuality(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "agent-partial-run")
	writeCustomPartialAgentRunFixture(t, runDir, agentFixtureOpts{runID: "agent-partial-01", toolCalls: 1})

	opts := ProjectOptions{
		Visibility:    "public",
		Backend:       "metal",
		HardwareLabel: "Apple M3 Max · 64GB",
	}

	diskSub, err := ProjectRunDir(runDir, opts)
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if diskSub.Passed == nil || *diskSub.Passed != 3 || diskSub.Total == nil || *diskSub.Total != 4 || diskSub.PassRate == nil || *diskSub.PassRate != 0.75 {
		t.Fatalf("disk projection unexpected quality: passed=%v total=%v pass_rate=%v", diskSub.Passed, diskSub.Total, diskSub.PassRate)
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
	if rec.Completeness != "complete" || rec.Status != "completed" || rec.StopReason != agentbench.CompletionStatusTaskFailed {
		t.Fatalf("unexpected store record state for task_failed: completeness=%q status=%q stop_reason=%q", rec.Completeness, rec.Status, rec.StopReason)
	}
	storeSub, err := ProjectStoreRun(context.Background(), wdb, rec.RunID, opts)
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if storeSub.Passed == nil || *storeSub.Passed != *diskSub.Passed ||
		storeSub.Total == nil || *storeSub.Total != *diskSub.Total ||
		storeSub.PassRate == nil || *storeSub.PassRate != *diskSub.PassRate {
		t.Fatalf(
			"ProjectStoreRun erased non-100%% agent-interaction quality: got passed=%v total=%v pass_rate=%v, want disk parity passed=%d total=%d pass_rate=%.2f (store completeness=%q status=%q)",
			storeSub.Passed, storeSub.Total, storeSub.PassRate,
			*diskSub.Passed, *diskSub.Total, *diskSub.PassRate,
			rec.Completeness, rec.Status,
		)
	}
}

func TestProjectAgentInteractionRejectsInterruptedErroredAndZeroPass(t *testing.T) {
	protoErr := "invalid_json"
	cases := []struct {
		name             string
		cfg              agentFixtureOpts
		wantCompleteness string
		wantStatus       string
		wantStop         string
	}{
		{
			name:             "cancelled",
			cfg:              agentFixtureOpts{runID: "agent-cancelled-01", cancelled: true, toolCalls: 1},
			wantCompleteness: "partial",
			wantStatus:       "cancelled",
			wantStop:         agentbench.CompletionStatusCancelled,
		},
		{
			name:             "timeout",
			cfg:              agentFixtureOpts{runID: "agent-timeout-01", timedOut: true, toolCalls: 1},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusTimeout,
		},
		{
			name:             "tool_protocol_error",
			cfg:              agentFixtureOpts{runID: "agent-proto-err-01", errorCategory: &protoErr, toolCalls: 0},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusToolProtocolError,
		},
		{
			name:             "context_overflow",
			cfg:              agentFixtureOpts{runID: "agent-overflow-01", httpStatus: 413, toolCalls: 0},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusContextOverflow,
		},
		{
			name:             "engine_error",
			cfg:              agentFixtureOpts{runID: "agent-engine-err-01", httpStatus: 500, toolCalls: 0},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusEngineError,
		},
		{
			name:             "driver_start_failure",
			cfg:              agentFixtureOpts{runID: "agent-driver-start-fail-01", driverExitCode: -1, noTurns: true},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusTaskFailed,
		},
		{
			name:             "driver_nonzero_exit",
			cfg:              agentFixtureOpts{runID: "agent-driver-exit1-01", driverExitCode: 1, toolCalls: 1},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusTaskFailed,
		},
		{
			name:             "driver_nonzero_exit_all_pass",
			cfg:              agentFixtureOpts{runID: "agent-driver-exit1-allpass-01", driverExitCode: 1, toolCalls: 1, allPass: true},
			wantCompleteness: "partial",
			wantStatus:       "failed",
			wantStop:         agentbench.CompletionStatusCompleted,
		},
		{
			name:             "zero_pass_task_failed",
			cfg:              agentFixtureOpts{runID: "agent-zero-pass-01", driverExitCode: 0, toolCalls: 1, zeroPass: true},
			wantCompleteness: "complete",
			wantStatus:       "completed",
			wantStop:         agentbench.CompletionStatusTaskFailed,
		},
	}

	opts := ProjectOptions{
		Visibility:    "public",
		Backend:       "metal",
		HardwareLabel: "Apple M3 Max · 64GB",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			runDir := filepath.Join(tmp, tc.name)
			writeCustomPartialAgentRunFixture(t, runDir, tc.cfg)

			if _, err := ProjectRunDir(runDir, opts); err == nil || !strings.Contains(err.Error(), "ineligible_agent_outcome") {
				t.Fatalf("ProjectRunDir(%s) = %v, want ineligible_agent_outcome", tc.name, err)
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
			if rec.Completeness != tc.wantCompleteness || rec.Status != tc.wantStatus || rec.StopReason != tc.wantStop {
				t.Fatalf("got completeness=%q status=%q stop_reason=%q, want %s/%s/%s", rec.Completeness, rec.Status, rec.StopReason, tc.wantCompleteness, tc.wantStatus, tc.wantStop)
			}
			if _, err := ProjectStoreRun(context.Background(), wdb, rec.RunID, opts); err == nil || !strings.Contains(err.Error(), "ineligible_agent_outcome") {
				t.Fatalf("ProjectStoreRun(%s) = %v, want ineligible_agent_outcome", tc.name, err)
			}
		})
	}
}
