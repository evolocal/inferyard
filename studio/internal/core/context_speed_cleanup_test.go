package core

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	iyruntime "inferyard/internal/runtime"
)

func TestExecuteContextSpeedCleansOpsPersistsResultAndReadsAfterRawRemoval(t *testing.T) {
	s, ws, results := newNoCLISpeedService(t)
	taskID := "speedtask1234"
	opsDir := filepath.Join(ws, "context-speed-operations", taskID)
	batchDir := filepath.Join(results, "context-speed-"+taskID)
	recordRoot := filepath.Join(ws, "logs", "context-speed-tasks")

	// Prepare a valid frozen plan in a staging dir so we know exact plan SHA and trial IDs.
	stageBatch := filepath.Join(t.TempDir(), "stage-batch")
	planSHA, trialIDs := writeSyntheticSpeedBatch(t, stageBatch, 5)
	planRaw, err := os.ReadFile(filepath.Join(stageBatch, "frozen-plan", "plan.json"))
	must(t, err)
	planPath := filepath.Join(opsDir, "plans", "selected", "plan.json")
	mustWriteFile(t, planPath, planRaw, 0o600)
	mustMkdir(t, filepath.Join(opsDir, "candidates", "selected"), filepath.Join(opsDir, "bound", "selected"))

	t.Cleanup(SetTestExecuteBatchRun(func(_ context.Context, opts iyruntime.BatchRunOptions) iyruntime.RunResult {
		must(t, os.CopyFS(opts.OutputRoot, os.DirFS(stageBatch)))
		return iyruntime.RunResult{ExitCode: 0, Status: "finished", Completeness: "complete", Limitations: []string{}}
	}))

	entry := &runEntry{
		Task: RunTask{
			TaskId: taskID, Kind: "context_speed", State: "starting", CreatedAt: now(),
			ContextSpeed: &ContextSpeedTask{
				Model: "fixture-model", Engine: "fixture-engine", Context: 65536, Stage: "queued",
				Operations: opsDir,
				Plan:       &SpeedPlanRef{Path: planPath, SHA256: planSHA, TrialIDs: trialIDs, MaxWallSeconds: 600},
				Batch:      &SpeedBatchRef{Path: batchDir, Runs: nil},
			},
		},
		root: batchDir, recordRoot: recordRoot,
	}
	must(t, saveSpeedTask(recordRoot, entry.Task))
	s.mu.Lock()
	s.runs = append(s.runs, entry)
	s.mu.Unlock()

	s.executeContextSpeed(entry)

	if entry.Task.State != "done" || entry.Task.Error != nil {
		t.Fatalf("expected context speed task done without error, got state=%q err=%+v", entry.Task.State, entry.Task.Error)
	}
	mustNotExist(t, opsDir)
	mustExist(t, filepath.Join(ws, "workspace.db"))
	if persisted, ok := s.loadPersistedSpeedResultFromDB(ws, taskID, entry.Task.ContextSpeed); !ok || persisted.ReadState != "readable" {
		t.Fatalf("expected context speed result persisted in workspace.db, got ok=%v res=%+v", ok, persisted)
	}

	// History scan must not mistake <taskID>.result.json for a task record.
	rows, apiErr := s.ContextSpeedHistory()
	mustAPI(t, apiErr)
	if len(rows) != 1 || rows[0].TaskId != taskID || rows[0].State != "done" || rows[0].Error != nil {
		t.Fatalf("expected single valid task row in history, got %+v", rows)
	}

	// Reading while raw batch exists succeeds.
	liveRes, apiErr := s.ReadContextSpeed(context.Background(), taskID)
	mustAPI(t, apiErr)
	if liveRes.ReadState != "readable" || liveRes.Summary == nil || liveRes.Execution.Counts.Completed != 5 {
		t.Fatalf("unexpected live speed result: %+v", liveRes)
	}

	// Remove raw batch and clear in-memory caches/runs to simulate post-prune restart.
	must(t, os.RemoveAll(batchDir))
	mustNotExist(t, batchDir)
	s.caches.clearAll()
	s.mu.Lock()
	s.runs = nil
	s.mu.Unlock()

	rowsAfter, apiErr := s.ContextSpeedHistory()
	mustAPI(t, apiErr)
	if len(rowsAfter) != 1 || rowsAfter[0].TaskId != taskID || rowsAfter[0].State != "done" {
		t.Fatalf("expected persisted task row after raw removal, got %+v", rowsAfter)
	}

	fallbackRes, apiErr := s.ReadContextSpeed(context.Background(), taskID)
	mustAPI(t, apiErr)
	if fallbackRes.ReadState != "readable" || fallbackRes.Summary == nil ||
		fallbackRes.Execution.Counts.Completed != 5 || len(fallbackRes.Samples) != 5 ||
		fallbackRes.Metadata.Model.DisplayName != liveRes.Metadata.Model.DisplayName ||
		fallbackRes.Summary.Columns.Decode.Median != liveRes.Summary.Columns.Decode.Median {
		t.Fatalf("fallback persisted result mismatch: got %+v want %+v", fallbackRes, liveRes)
	}
}

func TestExecuteContextSpeedFailureAndCorruptBatchBehavior(t *testing.T) {
	t.Run("failed execution still removes ops dir", func(t *testing.T) {
		s, ws, results := newNoCLISpeedService(t)
		taskID := "speedfail1234"
		opsDir := filepath.Join(ws, "context-speed-operations", taskID)
		batchDir := filepath.Join(results, "context-speed-"+taskID)
		recordRoot := filepath.Join(ws, "logs", "context-speed-tasks")

		stageBatch := filepath.Join(t.TempDir(), "stage-batch")
		planSHA, trialIDs := writeSyntheticSpeedBatch(t, stageBatch, 5)
		planRaw, err := os.ReadFile(filepath.Join(stageBatch, "frozen-plan", "plan.json"))
		must(t, err)
		planPath := filepath.Join(opsDir, "plans", "selected", "plan.json")
		mustWriteFile(t, planPath, planRaw, 0o600)

		t.Cleanup(SetTestExecuteBatchRun(func(_ context.Context, _ iyruntime.BatchRunOptions) iyruntime.RunResult {
			return iyruntime.RunResult{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"synthetic_failure"}}
		}))

		entry := &runEntry{
			Task: RunTask{
				TaskId: taskID, Kind: "context_speed", State: "starting", CreatedAt: now(),
				ContextSpeed: &ContextSpeedTask{
					Model: "m", Engine: "e", Context: 65536, Stage: "queued",
					Operations: opsDir,
					Plan:       &SpeedPlanRef{Path: planPath, SHA256: planSHA, TrialIDs: trialIDs, MaxWallSeconds: 600},
					Batch:      &SpeedBatchRef{Path: batchDir, Runs: nil},
				},
			},
			root: batchDir, recordRoot: recordRoot,
		}
		must(t, saveSpeedTask(recordRoot, entry.Task))
		s.executeContextSpeed(entry)
		if entry.Task.State != "failed" {
			t.Fatalf("expected failed state, got %q", entry.Task.State)
		}
		mustNotExist(t, opsDir)
	})

	t.Run("failed preparation removes newly created ops dir", func(t *testing.T) {
		s, ws, results := newNoCLISpeedService(t)
		modelPath := filepath.Join(ws, "models", "demo.gguf")
		enginePath := filepath.Join(ws, "engines", "llama-server")
		mustWriteFile(t, modelPath, []byte("gguf"), 0o600)
		mustWriteFile(t, enginePath, []byte("#!/bin/sh\nexit 0\n"), 0o755)
		t.Cleanup(SetTestCreateCandidate(func(_ context.Context, _ preparation.CreateCandidateOptions) (map[string]any, error) {
			return nil, provisioning.NewPrepError("context_unsupported", 2, nil)
		}))

		taskID := "speedprepfail1"
		opsDir := filepath.Join(ws, "context-speed-operations", taskID)
		entry := &runEntry{
			Task: RunTask{
				TaskId: taskID, Kind: "context_speed", State: "starting", CreatedAt: now(),
				ContextSpeed: &ContextSpeedTask{Model: "demo.gguf", Engine: "llama-server", Context: 65536, Stage: "preparing", Operations: opsDir},
			},
			root: filepath.Join(results, "context-speed-"+taskID), recordRoot: filepath.Join(ws, "logs", "context-speed-tasks"),
		}
		failure := s.prepareContextSpeed(context.Background(), entry, StartContextSpeedRequest{
			Model: "demo.gguf", Engine: "llama-server", Context: 65536,
		})
		if failure == nil {
			t.Fatal("expected prepareContextSpeed failure")
		}
		mustNotExist(t, opsDir)
	})

	t.Run("existing corrupted batch does not silently use persisted result", func(t *testing.T) {
		s, ws, results := newNoCLISpeedService(t)
		taskID := "speedcorrupt1"
		batchDir := filepath.Join(results, "context-speed-"+taskID)
		recordRoot := filepath.Join(ws, "logs", "context-speed-tasks")
		planSHA, trialIDs := writeSyntheticSpeedBatch(t, batchDir, 5)

		task := RunTask{
			TaskId: taskID, Kind: "context_speed", State: "done", CreatedAt: now(),
			ContextSpeed: &ContextSpeedTask{
				Stage: "done",
				Plan:  &SpeedPlanRef{Path: filepath.Join(batchDir, "frozen-plan", "plan.json"), SHA256: planSHA, TrialIDs: trialIDs, MaxWallSeconds: 600},
				Batch: &SpeedBatchRef{Path: batchDir},
			},
		}
		must(t, saveSpeedTask(recordRoot, task))
		res, apiErr := s.ReadContextSpeed(context.Background(), taskID)
		mustAPI(t, apiErr)
		must(t, saveSpeedResult(recordRoot, taskID, res))

		// Corrupt raw batch while keeping batchDir on disk, clear memory cache, and verify error surfaces.
		mustWriteFile(t, filepath.Join(batchDir, "runs", "speed-run-0", "events.jsonl"), []byte("corrupt\n"), 0o600)
		s.caches.clearAll()
		_, apiErr = s.ReadContextSpeed(context.Background(), taskID)
		if apiErr == nil || apiErr.Code != "cli_error" || !slices.Contains(apiErr.Limitations, "context_speed_evidence_invalid") {
			t.Fatalf("expected corruption error instead of fallback, got %+v", apiErr)
		}
	})
}
