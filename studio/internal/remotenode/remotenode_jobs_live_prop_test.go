package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rt "inferyard/internal/runtime"
	"pgregory.net/rapid"
)

// TestPropJobTerminalStatesImmutable covers INF-696-studio-remotenode-01 (terminal state immutability):
// Once a remote job enters any terminal state (done, failed, cancelled), no subsequent UpsertRemoteJob,
// UpsertRemoteJobsBatch, persistJobRecord, or finalizeCancelledRecord ever changes its persisted state/payload
// or returns a reverted active state; and cancel_requested is strictly monotonic (false -> true only).
func TestPropJobTerminalStatesImmutable(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
	}

	allStates := []string{"queued", "running", "done", "failed", "cancelled"}
	isTerm := func(st string) bool { return st == "done" || st == "failed" || st == "cancelled" }

	seq := 0
	rapid.Check(t, func(r *rapid.T) {
		seq++
		ctx := context.Background()

		jobID := fmt.Sprintf("job-sm-%d", seq)
		var (
			exists          bool
			terminal        bool
			termState       string
			termJSON        string
			cancelRequested bool
		)

		steps := rapid.IntRange(2, 10).Draw(r, "steps")
		for step := 0; step < steps; step++ {
			act := rapid.IntRange(0, 4).Draw(r, fmt.Sprintf("act_%d", step))
			nextState := rapid.SampledFrom(allStates).Draw(r, fmt.Sprintf("st_%d", step))
			nextCancel := rapid.Bool().Draw(r, fmt.Sprintf("cxl_%d", step))
			rec := map[string]any{
				"job_id":           jobID,
				"task_id":          jobID,
				"state":            nextState,
				"status":           nextState,
				"cancel_requested": nextCancel,
				"marker":           fmt.Sprintf("step-%d", step),
			}
			rawJSON, _ := json.Marshal(rec)

			switch act {
			case 0:
				// Direct agentDB.UpsertRemoteJob
				err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
					return db.UpsertRemoteJob(ctx, jobID, nextState, nextCancel, string(rawJSON))
				})
				if err != nil {
					r.Fatalf("UpsertRemoteJob: %v", err)
				}
				if !exists {
					exists = true
					cancelRequested = nextCancel
					if isTerm(nextState) {
						terminal, termState, termJSON = true, nextState, string(rawJSON)
					}
				} else if !terminal {
					cancelRequested = cancelRequested || nextCancel
					if isTerm(nextState) {
						terminal, termState, termJSON = true, nextState, string(rawJSON)
					}
				}

			case 1:
				// Direct agentDB.UpsertRemoteJobsBatch
				err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
					return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{
						JobID:           jobID,
						State:           nextState,
						CancelRequested: nextCancel,
						JobJSON:         string(rawJSON),
					}})
				})
				if err != nil {
					r.Fatalf("UpsertRemoteJobsBatch: %v", err)
				}
				if !exists {
					exists = true
					cancelRequested = nextCancel
					if isTerm(nextState) {
						terminal, termState, termJSON = true, nextState, string(rawJSON)
					}
				} else if !terminal {
					cancelRequested = cancelRequested || nextCancel
					if isTerm(nextState) {
						terminal, termState, termJSON = true, nextState, string(rawJSON)
					}
				}

			case 2:
				// MarkRemoteJobCancelRequested
				if exists {
					if err := jm.markJobCancelRequested(jobID); err != nil {
						r.Fatalf("markJobCancelRequested: %v", err)
					}
					cancelRequested = true
				}

			case 3:
				// JobManager.persistJobRecord
				snap := jm.persistJobRecord(jobID, rec)
				if !exists {
					exists = true
					cancelRequested = nextCancel
					if isTerm(nextState) {
						terminal, termState = true, nextState
						if row, ok := jm.getJobRow(jobID); ok {
							termJSON = row.JobJSON
						}
					}
				} else if !terminal {
					cancelRequested = cancelRequested || nextCancel
					if isTerm(nextState) {
						terminal, termState = true, nextState
						if row, ok := jm.getJobRow(jobID); ok {
							termJSON = row.JobJSON
						}
					}
				} else if normalizedJobState(snap) != termState {
					r.Fatalf("persistJobRecord returned state=%q after terminal state=%q", normalizedJobState(snap), termState)
				}

			default:
				// JobManager.finalizeCancelledRecord(force, timedOut)
				if exists {
					force := rapid.Bool().Draw(r, fmt.Sprintf("force_%d", step))
					timedOut := rapid.Bool().Draw(r, fmt.Sprintf("to_%d", step))
					snap := jm.finalizeCancelledRecord(jobID, force, timedOut)
					if !terminal {
						terminal, termState, cancelRequested = true, "cancelled", true
						if row, ok := jm.getJobRow(jobID); ok {
							termJSON = row.JobJSON
						}
					}
					if normalizedJobState(snap) != termState {
						r.Fatalf("finalizeCancelledRecord mutated terminal state %q -> %q", termState, normalizedJobState(snap))
					}
				}
			}

			if exists {
				row, ok := jm.getJobRow(jobID)
				if !ok {
					r.Fatalf("step %d: job %s disappeared from DB", step, jobID)
				}
				if cancelRequested && !row.CancelRequested {
					r.Fatalf("step %d: cancel_requested regressed from true to false", step)
				}
				if terminal {
					if row.State != termState {
						r.Fatalf("step %d: terminal state mutated from %q to %q", step, termState, row.State)
					}
					if row.JobJSON != termJSON {
						r.Fatalf("step %d: terminal job_json mutated:\nwant: %s\ngot:  %s", step, termJSON, row.JobJSON)
					}
				}
			}
		}
	})
}

// TestPropJobCancelPrecedesDone covers INF-696-studio-remotenode-01 (cancellation precedence):
// If ctx is cancelled or cancelRequested is true when a worker finishes (even with ExitCode==0),
// the final state is always "cancelled" (never "done") in runStandardJob, finalizeSpeedResults,
// and finalizeCandidateReport.
func TestPropJobCancelPrecedesDone(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
	}

	// Pre-create one valid sealed run for fast finalizeCandidateReport checks.
	sealedRunDir := writeMinimalSealedRunForExport(t, filepath.Join(stateDir, "jobs", "seed-cand", "results"), "20261220T000010Z-cand")

	seq := 0
	rapid.Check(t, func(r *rapid.T) {
		seq++

		// 1. runStandardJob cancellation precedence over ExitCode in {0, 1, 130}.
		stdID := fmt.Sprintf("job-std-%d", seq)
		stdDir := filepath.Join(stateDir, jobsDirName, stdID)
		if err := os.MkdirAll(stdDir, 0o700); err != nil {
			r.Fatalf("mkdir stdDir: %v", err)
		}
		if err := savePreparedCommandRequest(stdDir, preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(stdDir, "results")}); err != nil {
			r.Fatalf("savePreparedCommandRequest: %v", err)
		}
		stdRec := map[string]any{"job_id": stdID, "task_id": stdID, "state": "running", "status": "running", "queued": false}
		if err := jm.saveJobRecord(stdID, stdRec); err != nil {
			r.Fatalf("saveJobRecord: %v", err)
		}
		exitCode := rapid.SampledFrom([]int{0, 1, 130}).Draw(r, "exitCode")
		ctxCancelled := rapid.Bool().Draw(r, "ctxCancelled")
		markCancelled := rapid.Bool().Draw(r, "markCancelled")
		if markCancelled {
			_ = jm.markJobCancelRequested(stdID)
		}
		runCtx, cancelRun := context.WithCancel(context.Background())
		if ctxCancelled {
			cancelRun()
		} else {
			defer cancelRun()
		}
		jm.execStandardFn = func(context.Context, preparedCommandRequest) rt.RunResult {
			return rt.RunResult{ExitCode: exitCode, Status: "completed"}
		}
		jm.runStandardJob(runCtx, stdDir, map[string]any{}, stdRec)
		gotStd := jm.readNormalizedJob(stdID)
		wantStdState := "failed"
		switch {
		case exitCode == 130 || ctxCancelled || markCancelled:
			wantStdState = "cancelled"
		case exitCode == 0:
			wantStdState = "done"
		}
		if gotStd == nil || normalizedJobState(gotStd) != wantStdState {
			r.Fatalf("runStandardJob(exit=%d ctxCxl=%v markCxl=%v) got state=%v, want %q",
				exitCode, ctxCancelled, markCancelled, gotStd["state"], wantStdState)
		}

		// 2. finalizeSpeedResults cancellation precedence when ExitCode == 0.
		if ctxCancelled || markCancelled {
			spdID := fmt.Sprintf("job-spd-%d", seq)
			spdDir := filepath.Join(stateDir, jobsDirName, spdID)
			spdRec := map[string]any{"job_id": spdID, "task_id": spdID, "state": "running", "status": "running", "context_speed": map[string]any{"stage": "measuring"}}
			if err := jm.saveJobRecord(spdID, spdRec); err != nil {
				r.Fatalf("saveJobRecord(speed): %v", err)
			}
			if markCancelled {
				_ = jm.markJobCancelRequested(spdID)
			}
			st := &speedRunState{jobID: spdID, jobDir: spdDir, opsDir: filepath.Join(spdDir, "ops"), batchDir: filepath.Join(spdDir, "results"), record: spdRec}
			if err := jm.finalizeSpeedResults(runCtx, st, rt.RunResult{ExitCode: 0, Status: "completed"}, 5); err != nil {
				r.Fatalf("finalizeSpeedResults: %v", err)
			}
			gotSpd := jm.readNormalizedJob(spdID)
			if gotSpd == nil || normalizedJobState(gotSpd) != "cancelled" {
				r.Fatalf("finalizeSpeedResults(exit=0 ctxCxl=%v markCxl=%v) got state=%v, want cancelled", ctxCancelled, markCancelled, gotSpd["state"])
			}
		}

		// 3. finalizeCandidateReport cancellation precedence (bounded to first 8 draws for speed).
		if seq <= 8 {
			candID := fmt.Sprintf("job-cand-%d", seq)
			candDir := filepath.Join(stateDir, jobsDirName, candID)
			candRec := map[string]any{"job_id": candID, "task_id": candID, "state": "running", "status": "running"}
			if err := jm.saveJobRecord(candID, candRec); err != nil {
				r.Fatalf("saveJobRecord(cand): %v", err)
			}
			if markCancelled {
				_ = jm.markJobCancelRequested(candID)
			}
			cst := &candidateRunState{
				jobID:         candID,
				jobDir:        candDir,
				opsDir:        filepath.Join(candDir, "ops"),
				resultsRoot:   filepath.Join(candDir, "results"),
				stopWatch:     func() {},
				record:        candRec,
				completedRuns: []string{sealedRunDir},
			}
			if err := jm.finalizeCandidateReport(context.Background(), cst); err != nil {
				r.Fatalf("finalizeCandidateReport: %v", err)
			}
			gotCand := jm.readNormalizedJob(candID)
			wantCand := "done"
			if markCancelled {
				wantCand = "cancelled"
			}
			if gotCand == nil || normalizedJobState(gotCand) != wantCand {
				r.Fatalf("finalizeCandidateReport(markCxl=%v) got state=%v, want %q", markCancelled, gotCand["state"], wantCand)
			}
		}
	})
}

// TestPropBatchJobsAtomicSaveAndQueuedStateTransition covers INF-696-studio-remotenode-02:
// prepareBatchStandardJobs sets item 0 to queued iff queued==true and every item i>0 to queued,
// persists all rows atomically via saveJobRecordsBatch, transitions queued jobs to running in runStandardJob,
// and leaves zero job directories and zero DB rows behind on any item failure.
func TestPropBatchJobsAtomicSaveAndQueuedStateTransition(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	jobsRoot := filepath.Join(stateDir, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		t.Fatalf("mkdir jobsRoot: %v", err)
	}
	jm := &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)}

	seq := 0
	rapid.Check(t, func(r *rapid.T) {
		seq++
		n := rapid.IntRange(1, 6).Draw(r, "batchSize")
		initialQueued := rapid.Bool().Draw(r, "initialQueued")
		failMode := rapid.IntRange(0, 3).Draw(r, "failMode") // 0=ok, 1=dupID, 2=invalidParams, 3=sqlAbort

		items := make([]map[string]any, n)
		batchIDs := make([]string, n)
		for i := range n {
			id := fmt.Sprintf("bjob-%d-%d", seq, i)
			batchIDs[i] = id
			items[i] = map[string]any{
				"job_id":   id,
				"action":   "resume",
				"from_run": filepath.Join(stateDir, fmt.Sprintf("run-%d-%d", seq, i)),
			}
		}

		failIdx := rapid.IntRange(0, n-1).Draw(r, "failIdx")
		triggerName := ""
		switch failMode {
		case 1:
			if n == 1 {
				// Invalid traversal job_id fails allocateJobDir.
				items[0]["job_id"] = "../bad-id"
			} else {
				// Duplicate job_id at failIdx (must be > 0 to collide with item 0).
				if failIdx == 0 {
					failIdx = n - 1
				}
				items[failIdx]["job_id"] = batchIDs[0]
			}
		case 2:
			// Missing config_path on non-resume action fails prepareSingleStandardJob.
			items[failIdx] = map[string]any{"job_id": batchIDs[failIdx], "action": "start"}
		case 3:
			// SQL trigger aborts UpsertRemoteJobsBatch on item failIdx to prove transaction rollback.
			triggerName = fmt.Sprintf("fail_batch_%d", seq)
			targetID := batchIDs[failIdx]
			err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
				_, execErr := db.db.Writer.ExecContext(context.Background(), fmt.Sprintf(`
					CREATE TRIGGER %s BEFORE INSERT ON remote_jobs
					WHEN NEW.job_id = '%s'
					BEGIN
						SELECT RAISE(ABORT, 'injected batch rollback');
					END;
				`, triggerName, targetID))
				return execErr
			})
			if err != nil {
				r.Fatalf("create trigger: %v", err)
			}
			defer func() {
				_ = withAgentDB(ref, stateDir, true, func(db *agentDB) error {
					_, _ = db.db.Writer.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS "+triggerName+";")
					return nil
				})
			}()
		}

		resp, rpcErr := jm.prepareBatchStandardJobs(context.Background(), jobsRoot, items, nil, initialQueued)

		if failMode != 0 {
			if rpcErr == nil {
				r.Fatalf("failMode=%d unexpectedly succeeded", failMode)
			}
			for _, id := range batchIDs {
				if exists, err := jm.hasJob(id); err != nil || exists {
					r.Fatalf("failMode=%d left DB row %s behind (exists=%v err=%v)", failMode, id, exists, err)
				}
				if _, err := os.Stat(filepath.Join(jobsRoot, id)); !os.IsNotExist(err) {
					r.Fatalf("failMode=%d left jobDir %s behind (stat err=%v)", failMode, id, err)
				}
			}
			return
		}

		if rpcErr != nil {
			r.Fatalf("prepareBatchStandardJobs failed unexpectedly: %+v", rpcErr)
		}
		if !resp.Batch || len(resp.Jobs) != n {
			r.Fatalf("unexpected batch response: batch=%v len=%d want=%d", resp.Batch, len(resp.Jobs), n)
		}
		for i, item := range resp.Jobs {
			wantQueued := initialQueued || i > 0
			wantState := "running"
			if wantQueued {
				wantState = "queued"
			}
			if item.Record["state"] != wantState || item.Record["status"] != wantState || item.Record["queued"] != wantQueued {
				r.Fatalf("item %d: got state=%v status=%v queued=%v, want state=%q queued=%v",
					i, item.Record["state"], item.Record["status"], item.Record["queued"], wantState, wantQueued)
			}
			persisted := jm.readNormalizedJob(item.JobID)
			if persisted == nil || persisted["state"] != wantState {
				r.Fatalf("item %d not atomically persisted with state=%q: %#v", i, wantState, persisted)
			}
		}

		// Verify a queued item transitions queued -> running -> done in runStandardJob.
		if n > 1 || initialQueued {
			qIdx := n - 1
			qItem := resp.Jobs[qIdx]
			var sawRunning bool
			jm.execStandardFn = func(context.Context, preparedCommandRequest) rt.RunResult {
				cur := jm.readNormalizedJob(qItem.JobID)
				sawRunning = cur != nil && cur["state"] == "running" && cur["queued"] == false
				return rt.RunResult{ExitCode: 0, Status: "completed"}
			}
			jm.runStandardJob(context.Background(), filepath.Join(jobsRoot, qItem.JobID), qItem.Params, qItem.Record)
			if !sawRunning {
				r.Fatalf("queued batch job %s did not transition to running before worker execution", qItem.JobID)
			}
			final := jm.readNormalizedJob(qItem.JobID)
			if final == nil || final["state"] != "done" {
				r.Fatalf("batch job %s did not finish as done: %#v", qItem.JobID, final)
			}
		}
	})
}

// TestPropLiveTailBoundsMonotonicSeqSelectionMergeAndTruncation covers INF-696-studio-remotenode-06:
// Bounded caps for cpuPrevious (<=64), appendRollingResources (<=64 sources, <=600/source),
// scoreTargets (<=64), and coalesce queue (<=4096 with memory_sample evicted first);
// strictly non-decreasing last_seq; late loadInputSelection merge preserving early rows and remapping
// t.requests / t.scoreTargets indices; and readJSONLLinesOffset offset reset on negative offset or truncation.
func TestPropLiveTailBoundsMonotonicSeqSelectionMergeAndTruncation(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		runDir := filepath.Join(baseDir, fmt.Sprintf("run-%d", seq))
		if err := os.MkdirAll(runDir, 0o700); err != nil {
			r.Fatalf("mkdir runDir: %v", err)
		}
		tailer := newLiveRunTailer(runDir)

		// (a) >64 distinct CPU resource source keys stay capped at maxLiveSources (64).
		numSources := rapid.IntRange(65, 110).Draw(r, "numSources")
		for i := range numSources {
			tailer.parseSingleResource(map[string]any{
				"metric_name":      "service_cpu_ticks",
				"capture":          "periodic",
				"collector":        "prop",
				"source":           fmt.Sprintf("src-%d", i),
				"clock_id":         "mono",
				"unit":             "ticks",
				"semantics":        "counter",
				"read_started_ns":  int64(1000 + i*10),
				"read_finished_ns": int64(1005 + i*10),
				"value":            int64(i * 5),
			})
			if len(tailer.cpuPrevious) > maxLiveSources {
				r.Fatalf("cpuPrevious exceeded cap at i=%d: %d > %d", i, len(tailer.cpuPrevious), maxLiveSources)
			}
		}

		// appendRollingResources caps distinct sources at 64 and points per source at liveResourceWindow (600).
		extraPts := rapid.IntRange(1, 30).Draw(r, "extraPts")
		pts := make([]map[string]any, 0, numSources+liveResourceWindow+extraPts)
		for i := range numSources {
			pts = append(pts, map[string]any{
				"source": map[string]any{
					"metric": "service_rss", "collector": "prop", "name": fmt.Sprintf("rss-%d", i),
					"clock_id": "mono", "unit": "bytes", "semantics": "instant",
				},
			})
		}
		for i := range liveResourceWindow + extraPts {
			pts = append(pts, map[string]any{
				"source": map[string]any{
					"metric": "service_rss", "collector": "prop", "name": "hot-src",
					"clock_id": "mono", "unit": "bytes", "semantics": "instant",
				},
				"seq": i,
			})
		}
		rolled := appendRollingResources(nil, pts)
		perSrc := make(map[liveSourceKey]int)
		for _, pt := range rolled {
			src, _ := pt["source"].(map[string]any)
			perSrc[makeLiveSourceKey(src)]++
		}
		if len(perSrc) > maxLiveSources {
			r.Fatalf("appendRollingResources distinct sources = %d > %d", len(perSrc), maxLiveSources)
		}
		for k, cnt := range perSrc {
			if cnt > liveResourceWindow {
				r.Fatalf("appendRollingResources source %v count = %d > %d", k, cnt, liveResourceWindow)
			}
		}

		// (b) >64 pending scoreTargets stay capped at maxLivePendingScoreTargets (64).
		numScoreTargets := rapid.IntRange(65, 110).Draw(r, "numScoreTargets")
		scoreTailer := newLiveRunTailer(runDir)
		for i := range numScoreTargets {
			scoreTailer.recordScoreTarget(fmt.Sprintf("sreq-%d", i), i)
			if len(scoreTailer.scoreTargets) > maxLivePendingScoreTargets {
				r.Fatalf("scoreTargets exceeded cap: %d > %d", len(scoreTailer.scoreTargets), maxLivePendingScoreTargets)
			}
		}

		// (c) >4096 queuedLiveEvent mixes stay bounded <=4096 and evict memory_sample before trial_event/run_created.
		var q []queuedLiveEvent
		q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "run_created", payload: map[string]any{"run_path": runDir}})
		numEvents := rapid.IntRange(40, 80).Draw(r, "numEvents")
		for i := range numEvents {
			q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "trial_event", payload: map[string]any{"i": i}})
		}
		numMem := rapid.IntRange(maxLiveCoalesceQueue, maxLiveCoalesceQueue+300).Draw(r, "numMem")
		for i := range numMem {
			q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "memory_sample", payload: map[string]any{"i": i}})
		}
		// Add additional trial_events after queue is saturated -> must evict memory_sample, NOT run_created or earlier trial_event.
		extraEv := rapid.IntRange(5, 25).Draw(r, "extraEv")
		for i := range extraEv {
			q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "trial_event", payload: map[string]any{"extra": i}})
		}
		if len(q) > maxLiveCoalesceQueue {
			r.Fatalf("coalesce queue len = %d > %d", len(q), maxLiveCoalesceQueue)
		}
		runCreatedCount, trialEventCount := 0, 0
		for _, item := range q {
			switch item.eventType {
			case "run_created":
				runCreatedCount++
			case "trial_event":
				trialEventCount++
			}
		}
		if runCreatedCount != 1 {
			r.Fatalf("run_created was evicted from coalesce queue: count=%d", runCreatedCount)
		}
		if trialEventCount != numEvents+extraEv {
			r.Fatalf("trial_event was evicted while memory_sample was available: got %d, want %d", trialEventCount, numEvents+extraEv)
		}

		// (d) Out-of-order seqs keep progress.last_seq strictly non-decreasing.
		seqTailer := newLiveRunTailer(runDir)
		seqs := rapid.SliceOfN(rapid.IntRange(-5, 200), 1, 20).Draw(r, "seqs")
		maxSeen := 0
		for _, s := range seqs {
			seqTailer.applyEvents([]map[string]any{{"seq": int64(s), "phase": "formal"}})
			if s > maxSeen {
				maxSeen = s
			}
			gotSeq, _ := seqTailer.progress["last_seq"].(int)
			if gotSeq != maxSeen {
				r.Fatalf("last_seq = %d, want monotonic max %d (seqs=%v)", gotSeq, maxSeen, seqs)
			}
		}

		// (e) Early request_started / request_finished followed by late loadInputSelection
		// with duplicate & extra case_ids preserves early rows, deduplicates case_ids, and remaps indices accurately.
		mergeTailer := newLiveRunTailer(runDir)
		mergeTailer.applyEvents([]map[string]any{
			{
				"seq": int64(1), "phase": "formal", "request_id": "req-fin",
				"utc": "2026-12-20T00:00:00Z", "event_type": "request_started",
				"data": map[string]any{"case_id": "c-mid"},
			},
			{
				"seq": int64(2), "phase": "formal", "request_id": "req-fin",
				"utc": "2026-12-20T00:00:01Z", "event_type": "request_finished",
				"data": map[string]any{"execution_state": "completed", "content": "ok"},
			},
			{
				"seq": int64(3), "phase": "formal", "request_id": "req-active",
				"utc": "2026-12-20T00:00:02Z", "event_type": "request_started",
				"data": map[string]any{"case_id": "c-extra"},
			},
		})
		selIDs := rapid.SliceOfN(rapid.SampledFrom([]string{"c-a", "c-b", "c-mid", "c-z", ""}), 2, 10).Draw(r, "selIDs")
		anySel := make([]any, len(selIDs))
		uniqSel := map[string]bool{}
		for i, id := range selIDs {
			anySel[i] = id
			if id != "" {
				uniqSel[id] = true
			}
		}
		mergeTailer.loadInputSelection(map[string]any{"case_ids": anySel})
		if gotTotal, _ := mergeTailer.progress["total"].(int); gotTotal != len(uniqSel) {
			r.Fatalf("loadInputSelection total = %d, want unique selection len %d", gotTotal, len(uniqSel))
		}
		cases := mergeTailer.progress["cases"].([]map[string]any)
		seenCase := map[string]bool{}
		for _, c := range cases {
			cid := stringField(c, "case_id")
			if seenCase[cid] {
				r.Fatalf("duplicate case_id %q after loadInputSelection", cid)
			}
			seenCase[cid] = true
		}
		if !seenCase["c-mid"] || !seenCase["c-extra"] {
			r.Fatalf("early rows lost after late loadInputSelection: cases=%v", seenCase)
		}
		if activeIdx, ok := mergeTailer.requests["req-active"]; !ok || activeIdx < 0 || activeIdx >= len(cases) || stringField(cases[activeIdx], "case_id") != "c-extra" {
			r.Fatalf("t.requests[req-active] not remapped to c-extra: idx=%d ok=%v", activeIdx, ok)
		}
		if scoreIdx, ok := mergeTailer.scoreTargets["req-fin"]; !ok || scoreIdx < 0 || scoreIdx >= len(cases) || stringField(cases[scoreIdx], "case_id") != "c-mid" {
			r.Fatalf("t.scoreTargets[req-fin] not remapped to c-mid: idx=%d ok=%v", scoreIdx, ok)
		}

		// (f) readJSONLLinesOffset resets offset to 0 on negative offset or file truncation.
		evPath := filepath.Join(runDir, "events.jsonl")
		nLines := rapid.IntRange(1, 5).Draw(r, "nLines")
		var buf strings.Builder
		for i := 1; i <= nLines; i++ {
			fmt.Fprintf(&buf, "{\"seq\":%d}\n", i)
		}
		content := buf.String()
		if err := os.WriteFile(evPath, []byte(content), 0o600); err != nil {
			r.Fatalf("write events.jsonl: %v", err)
		}
		negOff := rapid.Int64Range(-1000, -1).Draw(r, "negOff")
		rowsNeg, offNeg := readJSONLLinesOffset(runDir, "events.jsonl", negOff)
		if len(rowsNeg) != nLines || offNeg != int64(len(content)) {
			r.Fatalf("negative offset %d did not reset: rows=%d off=%d want (%d, %d)", negOff, len(rowsNeg), offNeg, nLines, len(content))
		}
		// Truncation: pass offset > file size.
		bigOff := int64(len(content)) + rapid.Int64Range(1, 500).Draw(r, "bigDelta")
		rowsTrunc, offTrunc := readJSONLLinesOffset(runDir, "events.jsonl", bigOff)
		if len(rowsTrunc) != nLines || offTrunc != int64(len(content)) {
			r.Fatalf("truncated file (offset=%d > size=%d) did not reset: rows=%d off=%d", bigOff, len(content), len(rowsTrunc), offTrunc)
		}
	})
}

// TestPropDrainTimeoutClampAndHasJobFailClosed covers INF-696-studio-remotenode-07:
// parseDrainTimeout always returns a non-negative duration clamped to maxDrainTimeoutSeconds
// (falling back to defaultJobDrainTimeout on NaN/negative/non-numeric and clamping +Inf/huge floats),
// and JobManager.hasJob / allocateJobDir fail closed on corrupt DB errors instead of allocating duplicates.
func TestPropDrainTimeoutClampAndHasJobFailClosed(t *testing.T) {
	maxDur := time.Duration(maxDrainTimeoutSeconds) * time.Second

	rapid.Check(t, func(r *rapid.T) {
		kind := rapid.IntRange(0, 7).Draw(r, "kind")
		var raw any
		var want time.Duration

		switch kind {
		case 0:
			raw = math.NaN()
			want = defaultJobDrainTimeout
		case 1:
			raw = math.Inf(-1)
			want = defaultJobDrainTimeout
		case 2:
			raw = math.Inf(1)
			want = maxDur
		case 3:
			f := -rapid.Float64Range(0.001, 1e12).Draw(r, "negFloat")
			raw = f
			want = defaultJobDrainTimeout
		case 4:
			f := rapid.Float64Range(0, 86400).Draw(r, "validSec")
			raw = f
			want = time.Duration(f * float64(time.Second))
		case 5:
			// Huge floats >= maxDrainTimeoutSeconds must clamp without int64 overflow.
			exp := rapid.IntRange(10, 25).Draw(r, "exp")
			f := math.Pow(10, float64(exp))
			raw = f
			want = maxDur
		case 6:
			raw = json.Number(fmt.Sprintf("%.3f", rapid.Float64Range(0, 600).Draw(r, "jNum")))
			parsed, _ := raw.(json.Number).Float64()
			want = time.Duration(parsed * float64(time.Second))
		default:
			raw = rapid.SampledFrom([]any{nil, "", "not-a-number", "30s", true, []any{1}}).Draw(r, "nonNum")
			want = defaultJobDrainTimeout
		}

		got := parseDrainTimeout(raw)
		if got < 0 || got > maxDur {
			r.Fatalf("parseDrainTimeout(%#v) = %v out of [0, %v]", raw, got, maxDur)
		}
		if got != want {
			r.Fatalf("parseDrainTimeout(%#v) = %v, want %v", raw, got, want)
		}
	})

	// Fail-closed DB error propagation for hasJob and allocateJobDir on corrupt remote-agent.db.
	corruptState := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptState, AgentDBFileName), []byte("not-a-sqlite-db"), 0o600); err != nil {
		t.Fatalf("write corrupt db: %v", err)
	}
	jobsRoot := filepath.Join(corruptState, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		t.Fatalf("mkdir jobsRoot: %v", err)
	}
	jm := &JobManager{stateDir: corruptState, active: make(map[string]*activeJobEntry)}

	rapid.Check(t, func(r *rapid.T) {
		jobID := rapid.StringMatching(`job-[a-z0-9]{4,12}`).Draw(r, "jobID")
		exists, err := jm.hasJob(jobID)
		if err == nil || exists {
			r.Fatalf("hasJob(%q) on corrupt DB = (exists=%v, err=%v), want (false, non-nil error)", jobID, exists, err)
		}
		_, _, rpcErr := jm.allocateJobDir(jobsRoot, map[string]any{"job_id": jobID}, map[string]struct{}{})
		if rpcErr == nil || rpcErr.Code != "operation_failed" {
			r.Fatalf("allocateJobDir(%q) on corrupt DB = %+v, want operation_failed", jobID, rpcErr)
		}
		if _, statErr := os.Stat(filepath.Join(jobsRoot, jobID)); !os.IsNotExist(statErr) {
			r.Fatalf("allocateJobDir created dir %s despite DB error", jobID)
		}
	})
}

// TestPropUpgradeAndDownloadMutualExclusion covers INF-SBE-7d8509a6-02:
// rapid state-machine verifying strict mutual exclusion between tryBeginUpgrade and
// downloadsPreparing / active downloadTask records / jobsPreparing / active jobs,
// rejection of beginDownloadStart & handleDownloadStart while upgrading, and non-negative counters.
func TestPropUpgradeAndDownloadMutualExclusion(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		stateDir := t.TempDir()
		dm := newDownloadManager(stateDir, nil, nil, nil, "", nil)
		jm := &JobManager{stateDir: stateDir, active: make(map[string]*activeJobEntry)}
		agent := &Agent{
			creds:     &Credentials{StateDir: stateDir},
			downloads: dm,
			jobs:      jm,
		}

		dlPreparing := 0
		jobPreparing := 0
		upgrading := false
		activeDownloads := map[string]bool{}
		activeJobs := map[string]bool{}

		hasAnyActive := func() bool {
			return dlPreparing > 0 || jobPreparing > 0 || len(activeDownloads) > 0 || len(activeJobs) > 0
		}

		steps := rapid.IntRange(6, 30).Draw(r, "steps")
		for step := 0; step < steps; step++ {
			act := rapid.IntRange(0, 8).Draw(r, fmt.Sprintf("act_%d", step))
			switch act {
			case 0:
				// beginDownloadStart
				rpcErr := agent.beginDownloadStart()
				if upgrading {
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: beginDownloadStart during upgrade returned %+v, want upgrade_in_progress", step, rpcErr)
					}
				} else {
					if rpcErr != nil {
						r.Fatalf("step %d: beginDownloadStart when idle failed: %+v", step, rpcErr)
					}
					dlPreparing++
				}

			case 1:
				// endDownloadStart (including redundant calls at 0)
				agent.endDownloadStart()
				if dlPreparing > 0 {
					dlPreparing--
				}

			case 2:
				// Insert an active downloadTask (FinishedAt == nil)
				id := fmt.Sprintf("dl-%d", step)
				st := rapid.SampledFrom([]string{"queued", "downloading", "preparing"}).Draw(r, fmt.Sprintf("dlSt_%d", step))
				dm.mu.Lock()
				dm.downloads[id] = &downloadTask{record: DownloadRecord{TaskID: id, State: st, FinishedAt: nil}}
				dm.mu.Unlock()
				activeDownloads[id] = true

			case 3:
				// Complete an active downloadTask (set FinishedAt != nil)
				for id := range activeDownloads {
					now := time.Now().UTC().Format(time.RFC3339)
					doneState := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(r, fmt.Sprintf("dlDone_%d", step))
					dm.mu.Lock()
					if tk := dm.downloads[id]; tk != nil {
						tk.mu.Lock()
						tk.record.State = doneState
						tk.record.FinishedAt = &now
						tk.mu.Unlock()
					}
					dm.mu.Unlock()
					delete(activeDownloads, id)
					break
				}

			case 4:
				// beginJobStart / endJobStart
				if rapid.Bool().Draw(r, fmt.Sprintf("jobBegin_%d", step)) {
					rpcErr := agent.beginJobStart()
					if upgrading {
						if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
							r.Fatalf("step %d: beginJobStart during upgrade returned %+v", step, rpcErr)
						}
					} else {
						if rpcErr != nil {
							r.Fatalf("step %d: beginJobStart failed: %+v", step, rpcErr)
						}
						jobPreparing++
					}
				} else {
					agent.endJobStart()
					if jobPreparing > 0 {
						jobPreparing--
					}
				}

			case 5:
				// Toggle an in-memory active job
				if len(activeJobs) == 0 || rapid.Bool().Draw(r, fmt.Sprintf("addJob_%d", step)) {
					id := fmt.Sprintf("j-%d", step)
					jm.mu.Lock()
					jm.active[id] = &activeJobEntry{jobID: id}
					jm.mu.Unlock()
					activeJobs[id] = true
				} else {
					for id := range activeJobs {
						jm.mu.Lock()
						delete(jm.active, id)
						jm.mu.Unlock()
						delete(activeJobs, id)
						break
					}
				}

			case 6:
				// tryBeginUpgrade
				rpcErr := agent.tryBeginUpgrade()
				switch {
				case hasAnyActive():
					if rpcErr == nil || rpcErr.Code != "run_active" {
						r.Fatalf("step %d: tryBeginUpgrade while active (dlPrep=%d activeDL=%d jobPrep=%d activeJobs=%d) = %+v, want run_active",
							step, dlPreparing, len(activeDownloads), jobPreparing, len(activeJobs), rpcErr)
					}
				case upgrading:
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: tryBeginUpgrade while upgrading = %+v, want upgrade_in_progress", step, rpcErr)
					}
				default:
					if rpcErr != nil {
						r.Fatalf("step %d: tryBeginUpgrade when idle failed: %+v", step, rpcErr)
					}
					upgrading = true
				}

			case 7:
				// endUpgrade
				agent.endUpgrade()
				upgrading = false

			default:
				// handleDownloadStart while upgrading MUST fail with upgrade_in_progress and leave downloadsPreparing unchanged.
				if upgrading {
					_, rpcErr := agent.handleDownloadStart(json.RawMessage(`{}`))
					if rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
						r.Fatalf("step %d: handleDownloadStart during upgrade = %+v, want upgrade_in_progress", step, rpcErr)
					}
				}
			}

			// Verify non-negative counter and state synchronization invariants.
			agent.upgradeMu.Lock()
			gotDLPrep := agent.downloadsPreparing
			gotJobPrep := agent.jobsPreparing
			gotUpgrading := agent.upgrading
			agent.upgradeMu.Unlock()
			if gotDLPrep < 0 || gotDLPrep != dlPreparing {
				r.Fatalf("step %d: downloadsPreparing=%d, want %d", step, gotDLPrep, dlPreparing)
			}
			if gotJobPrep < 0 || gotJobPrep != jobPreparing {
				r.Fatalf("step %d: jobsPreparing=%d, want %d", step, gotJobPrep, jobPreparing)
			}
			if gotUpgrading != upgrading {
				r.Fatalf("step %d: upgrading=%v, want %v", step, gotUpgrading, upgrading)
			}
		}
	})
}
