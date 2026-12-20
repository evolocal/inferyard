package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
)

func TestAggregateCompareRFC3339(t *testing.T) {
	if got := compareRFC3339("2026-12-20T01:00:00.5Z", "2026-12-20T01:00:00Z"); got <= 0 {
		t.Fatalf("expected fractional second timestamp to sort newer, got %d", got)
	}
	if got := compareRFC3339("2026-12-20T02:00:00+02:00", "2026-12-20T01:00:00Z"); got >= 0 {
		t.Fatalf("expected +02:00 instant (00:00Z) to sort older than 01:00Z, got %d", got)
	}
	if got := compareRFC3339("2026-12-20T01:00:00+00:00", "2026-12-20T01:00:00Z"); got != 0 {
		t.Fatalf("expected equal instants to compare 0, got %d", got)
	}
	if got := compareRFC3339("", "2026-12-20T01:00:00Z"); got >= 0 {
		t.Fatalf("expected empty timestamp to sort older than valid RFC3339, got %d", got)
	}
	if got := compareRFC3339("b-invalid", "a-invalid"); got <= 0 {
		t.Fatalf("expected unparseable timestamps to fall back to string compare, got %d", got)
	}
}

func TestAggregateMarkResumableCachedSkipsAnomalousTrial(t *testing.T) {
	plan := []string{"t1", "t2"}
	cases := []struct {
		name string
		runs []cachedRunScan
	}{
		{
			name: "duplicate_root",
			runs: []cachedRunScan{
				{id: "r1a", trialID: "t1", relation: "initial", planTrialIDs: plan},
				{id: "r1b", trialID: "t1", relation: "initial", planTrialIDs: plan},
				{id: "r2", trialID: "t2", relation: "initial", planTrialIDs: plan, resumableByEvents: true},
			},
		},
		{
			name: "missing_root",
			runs: []cachedRunScan{
				{id: "r1-orphan", trialID: "t1", relation: "resume", parentRunID: "missing", planTrialIDs: plan},
				{id: "r2", trialID: "t2", relation: "initial", planTrialIDs: plan, resumableByEvents: true},
			},
		},
		{
			name: "cycle",
			runs: []cachedRunScan{
				{id: "r1a", trialID: "t1", relation: "initial", parentRunID: "r1b", planTrialIDs: plan},
				{id: "r1b", trialID: "t1", relation: "resume", parentRunID: "r1a", planTrialIDs: plan},
				{id: "r2", trialID: "t2", relation: "initial", planTrialIDs: plan, resumableByEvents: true},
			},
		},
		{
			name: "branching_child",
			runs: []cachedRunScan{
				{id: "r1a", trialID: "t1", relation: "initial", planTrialIDs: plan},
				{id: "r1b", trialID: "t1", relation: "resume", parentRunID: "r1a", planTrialIDs: plan},
				{id: "r1c", trialID: "t1", relation: "resume", parentRunID: "r1a", planTrialIDs: plan},
				{id: "r2", trialID: "t2", relation: "initial", planTrialIDs: plan, resumableByEvents: true},
			},
		},
		{
			name: "disconnected_orphan",
			runs: []cachedRunScan{
				{id: "r1a", trialID: "t1", relation: "initial", planTrialIDs: plan},
				{id: "r1b", trialID: "t1", relation: "resume", parentRunID: "unknown", planTrialIDs: plan},
				{id: "r2", trialID: "t2", relation: "initial", planTrialIDs: plan, resumableByEvents: true},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			summaries := make([]RunSummary, len(tc.runs))
			for i, r := range tc.runs {
				summaries[i] = RunSummary{RunId: r.id}
			}
			markResumableCached(summaries, tc.runs)
			last := len(summaries) - 1
			if !summaries[last].Resumable {
				t.Fatalf("expected valid trial t2 (%s) to be marked resumable despite anomalous t1", summaries[last].RunId)
			}
			for i := 0; i < last; i++ {
				if summaries[i].Resumable {
					t.Fatalf("did not expect anomalous run %s to be marked resumable", summaries[i].RunId)
				}
			}
		})
	}
}

func TestAggregateScanCanonicalizesDBRunPaths(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	realResults := filepath.Join(base, "real-results")
	mustMkdir(t, ws, realResults)
	linkResults := filepath.Join(ws, "results")
	if err := os.Symlink(realResults, linkResults); err != nil {
		t.Fatalf("symlink results: %v", err)
	}
	liveRunDir := filepath.Join(realResults, "live-run")
	copySealedRunFixture(t, liveRunDir)

	s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host-state.json"), ws)
	wdb := s.workspaceDBForWrite()
	if wdb == nil {
		t.Fatal("expected workspace.db opened")
	}
	_, sigs, _, valid := s.lookupCachedRunScan(liveRunDir, "")
	if !valid {
		t.Fatal("expected valid run fixture sigs")
	}
	mtime := runScanSigsMaxMTime(sigs)
	// Store the live run and a deleted run using the non-canonical symlink path.
	must(t, wdb.UpsertRun(ctx, store.RunRecord{
		RunID:         "live-db-id",
		RunPath:       filepath.Join(linkResults, "live-run"),
		Status:        "completed",
		Sealed:        sigs.manifestSig.exists,
		SourceMTimeNS: mtime,
		StartedAt:     "2026-12-20T01:00:00Z",
	}))
	must(t, wdb.UpsertRun(ctx, store.RunRecord{
		RunID:         "deleted-db-id",
		RunPath:       filepath.Join(linkResults, "deleted-run"),
		Status:        "completed",
		Sealed:        true,
		SourceMTimeNS: 12345,
		StartedAt:     "2026-12-19T01:00:00Z",
	}))

	h, apiErr := s.scan(s.userSettings())
	mustAPI(t, apiErr)
	if len(h.StandaloneRuns) != 1 || h.StandaloneRuns[0].RunId != "live-db-id" {
		t.Fatalf("expected symlink DB run cache hit with RunID live-db-id, got %+v", h.StandaloneRuns)
	}
	rows, err := wdb.ListRuns(ctx, store.RunListOptions{})
	must(t, err)
	if len(rows) != 1 || rows[0].RunID != "live-db-id" {
		t.Fatalf("expected deleted symlink DB row pruned and live row preserved, got %+v", rows)
	}
}

func TestAggregateScanSortsRunsByRFC3339Instant(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	results := filepath.Join(ws, "results")
	mustMkdir(t, results)
	s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host-state.json"), ws)
	wdb := s.workspaceDBForWrite()
	if wdb == nil {
		t.Fatal("expected workspace.db opened")
	}
	for _, row := range []store.RunRecord{
		{RunID: "base-z", RunPath: "db://base-z", Status: "completed", StartedAt: "2026-12-20T01:00:00Z"},
		{RunID: "frac-z", RunPath: "db://frac-z", Status: "completed", StartedAt: "2026-12-20T01:00:00.5Z"},
		{RunID: "offset-older", RunPath: "db://offset-older", Status: "completed", StartedAt: "2026-12-20T02:00:00+02:00"},
	} {
		must(t, wdb.UpsertRun(context.Background(), row))
	}
	h, apiErr := s.scan(s.userSettings())
	mustAPI(t, apiErr)
	if len(h.StandaloneRuns) != 3 {
		t.Fatalf("expected 3 DB-only standalone runs, got %d", len(h.StandaloneRuns))
	}
	want := []string{"frac-z", "base-z", "offset-older"}
	for i, id := range want {
		if got := h.StandaloneRuns[i].RunId; got != id {
			t.Fatalf("standalone[%d].RunId = %q, want %q (all=%+v)", i, got, id, h.StandaloneRuns)
		}
	}
}

func TestContextSpeedExecutePreservesExecutionPhaseOnFailureAndCancel(t *testing.T) {
	cases := []struct {
		name      string
		execFn    func(opts iyruntime.BatchRunOptions) iyruntime.RunResult
		wantState string
		wantStage string
	}{
		{
			name: "failed_in_measuring",
			execFn: func(_ iyruntime.BatchRunOptions) iyruntime.RunResult {
				return iyruntime.RunResult{ExitCode: 1, Status: "failed"}
			},
			wantState: "failed",
			wantStage: "measuring",
		},
		{
			name: "cancelled_in_measuring",
			execFn: func(_ iyruntime.BatchRunOptions) iyruntime.RunResult {
				return iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "cancelled"}
			},
			wantState: "cancelled",
			wantStage: "measuring",
		},
		{
			name: "failed_in_reading",
			execFn: func(opts iyruntime.BatchRunOptions) iyruntime.RunResult {
				mustWriteFile(t, filepath.Join(opts.OutputRoot, "batch.json"), []byte("{bad-json"), 0o600)
				return iyruntime.RunResult{ExitCode: 0, Status: "finished", Completeness: "complete"}
			},
			wantState: "failed",
			wantStage: "reading",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, ws, results := newNoCLISpeedService(t)
			taskID := "cs-" + tc.name
			opsDir := filepath.Join(ws, "context-speed-operations", taskID)
			batchDir := filepath.Join(results, "context-speed-"+taskID)
			recordRoot := filepath.Join(ws, "logs", "context-speed-tasks")

			stageBatch := filepath.Join(t.TempDir(), "stage-batch")
			planSHA, trialIDs := writeSyntheticSpeedBatch(t, stageBatch, 5)
			planRaw, err := os.ReadFile(filepath.Join(stageBatch, "frozen-plan", "plan.json"))
			must(t, err)
			planPath := filepath.Join(opsDir, "plans", "selected", "plan.json")
			mustWriteFile(t, planPath, planRaw, 0o600)
			mustMkdir(t, filepath.Join(opsDir, "candidates", "selected"), filepath.Join(opsDir, "bound", "selected"))

			t.Cleanup(SetTestExecuteBatchRun(func(_ context.Context, opts iyruntime.BatchRunOptions) iyruntime.RunResult {
				return tc.execFn(opts)
			}))

			entry := &runEntry{
				Task: RunTask{
					TaskId: taskID, Kind: "context_speed", State: "starting", CreatedAt: now(),
					ContextSpeed: &ContextSpeedTask{
						Model: "fixture-model", Engine: "fixture-engine", Context: 65536, Stage: "queued",
						Operations: opsDir,
						Plan:       &SpeedPlanRef{Path: planPath, SHA256: planSHA, TrialIDs: trialIDs, MaxWallSeconds: 60},
						Batch:      &SpeedBatchRef{Path: batchDir},
					},
				},
				root: batchDir, recordRoot: recordRoot,
			}
			must(t, saveSpeedTask(recordRoot, entry.Task))
			s.mu.Lock()
			s.runs = append(s.runs, entry)
			s.mu.Unlock()

			s.executeContextSpeed(entry)

			if entry.Task.State != tc.wantState {
				t.Fatalf("State = %q, want %q (err=%+v)", entry.Task.State, tc.wantState, entry.Task.Error)
			}
			if entry.Task.ContextSpeed.Stage != tc.wantStage {
				t.Fatalf("ContextSpeed.Stage = %q, want %q", entry.Task.ContextSpeed.Stage, tc.wantStage)
			}
		})
	}
}
