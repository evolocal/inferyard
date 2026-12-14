package core

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestReadContextSpeedPureGoPartialNotCached(t *testing.T) {
	s, _, results := newNoCLISpeedService(t)
	batchDir := filepath.Join(results, "speed-partial")
	writeSyntheticSpeedBatch(t, batchDir, 2)
	taskID := findDiscoveredSpeedTaskID(t, s, batchDir)

	res, apiErr := s.ReadContextSpeed(context.Background(), taskID)
	mustAPI(t, apiErr)
	if res.Measurement.Status != "incomplete" || res.Summary != nil ||
		res.Execution.Counts.Completed != 2 || res.Execution.Counts.NotExecuted != 3 {
		t.Fatalf("unexpected partial result: %+v", res)
	}
	s.caches.mu.Lock()
	_, cached := s.caches.speedResults[batchDir]
	s.caches.mu.Unlock()
	if cached {
		t.Fatal("partial context-speed result must not be cached")
	}
	mustWriteFile(t, filepath.Join(batchDir, "runs", "speed-run-0", "events.jsonl"), []byte("corrupt\n"), 0o600)
	_, apiErr = s.ReadContextSpeed(context.Background(), taskID)
	if apiErr == nil || apiErr.Code != "cli_error" || !slices.Contains(apiErr.Limitations, "context_speed_evidence_invalid") {
		t.Fatalf("expected cli_error/context_speed_evidence_invalid, got %+v", apiErr)
	}
}

func TestReadContextSpeedPureGoCancellationAndPlanMismatch(t *testing.T) {
	s, ws, results := newNoCLISpeedService(t)
	batchDir := filepath.Join(results, "speed-cancel")
	_, trialIDs := writeSyntheticSpeedBatch(t, batchDir, 5)
	taskID := findDiscoveredSpeedTaskID(t, s, batchDir)

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, apiErr := s.ReadContextSpeed(cancelledCtx, taskID); apiErr == nil || apiErr.Code != "cancelled" {
		t.Fatalf("expected cancelled on cold read, got %+v", apiErr)
	}
	_, apiErr := s.ReadContextSpeed(context.Background(), taskID)
	mustAPI(t, apiErr)
	if _, apiErr := s.ReadContextSpeed(cancelledCtx, taskID); apiErr == nil || apiErr.Code != "cancelled" {
		t.Fatalf("expected cancelled on warm read, got %+v", apiErr)
	}
	must(t, saveSpeedTask(filepath.Join(ws, "logs", "context-speed-tasks"), RunTask{
		TaskId: "mismatch-plan-task", Kind: "context_speed", State: "done", CreatedAt: now(),
		ContextSpeed: &ContextSpeedTask{
			Stage: "done",
			Plan:  &SpeedPlanRef{Path: filepath.Join(batchDir, "frozen-plan", "plan.json"), SHA256: synthHex("f"), TrialIDs: trialIDs, MaxWallSeconds: 600},
			Batch: &SpeedBatchRef{Path: batchDir},
		},
	}))
	if _, apiErr := s.ReadContextSpeed(context.Background(), "mismatch-plan-task"); apiErr == nil || apiErr.Code != "plan_identity_mismatch" {
		t.Fatalf("expected plan_identity_mismatch, got %+v", apiErr)
	}
}
