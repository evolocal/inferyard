package community

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/store"
)

func TestProjectStoreRunPreservesNonPerfectAgentInteractionQuality(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "agent-partial-run")
	writeAgentRunFixture(t, runDir, agentFixtureOpts{runID: "agent-partial-01", toolCalls: 1})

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
			writeAgentRunFixture(t, runDir, tc.cfg)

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
