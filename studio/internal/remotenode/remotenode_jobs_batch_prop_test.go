package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
	"pgregory.net/rapid"
)

func TestPropBatchJobsAtomicSaveAndQueuedStateTransition(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := &agentDBRef{stateDir: stateDir}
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
		failMode := rapid.IntRange(0, 3).Draw(r, "failMode")

		jm.mu.Lock()
		jm.running = initialQueued
		jm.mu.Unlock()
		defer func() {
			jm.mu.Lock()
			jm.running = false
			jm.mu.Unlock()
		}()

		beforeRows := queryDBJobs(ref, stateDir, "")
		beforeDirs, _ := os.ReadDir(jobsRoot)
		beforeDirSet := map[string]bool{}
		for _, d := range beforeDirs {
			beforeDirSet[d.Name()] = true
		}

		runPaths := make([]string, n)
		for i := range n {
			runPaths[i] = filepath.Join(stateDir, fmt.Sprintf("run-%d-%d", seq, i))
		}
		params := map[string]any{
			"action":           "resume",
			"remote_run_paths": runPaths,
		}

		failIdx := rapid.IntRange(0, n-1).Draw(r, "failIdx")
		triggerName := ""
		switch failMode {
		case 1:
			params = map[string]any{
				"action":   "resume",
				"job_id":   "../bad-id",
				"from_run": runPaths[0],
			}
		case 2:
			cfgPaths := make([]string, n)
			for i := range n {
				cfgPaths[i] = filepath.Join(stateDir, fmt.Sprintf("missing-cfg-%d-%d.toml", seq, i))
			}
			params = map[string]any{
				"action":       "start",
				"config_paths": cfgPaths,
			}
		case 3:
			triggerName = fmt.Sprintf("fail_batch_%d", seq)
			threshold := len(beforeRows) + failIdx
			err := withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
				_, execErr := db.db.Writer.ExecContext(ctx, fmt.Sprintf(`
					CREATE TRIGGER %s BEFORE INSERT ON remote_jobs
					WHEN (SELECT COUNT(*) FROM remote_jobs) >= %d
					BEGIN
						SELECT RAISE(ABORT, 'injected batch rollback');
					END;
				`, triggerName, threshold))
				return execErr
			})
			if err != nil {
				r.Fatalf("create trigger: %v", err)
			}
			defer func() {
				_ = withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
					_, _ = db.db.Writer.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+triggerName+";")
					return nil
				})
			}()
		}

		type prepOut struct {
			batch bool
			items []preparedJobItem
		}
		out, rpcErr := catchRPC(func() prepOut {
			b, its := jm.reqPrepareJobs(context.Background(), params)
			return prepOut{batch: b, items: its}
		})

		if failMode != 0 {
			if rpcErr == nil {
				r.Fatalf("failMode=%d unexpectedly succeeded", failMode)
			}
			afterRows := queryDBJobs(ref, stateDir, "")
			if len(afterRows) != len(beforeRows) {
				r.Fatalf("failMode=%d leaked DB rows: before=%d after=%d", failMode, len(beforeRows), len(afterRows))
			}
			afterDirs, _ := os.ReadDir(jobsRoot)
			for _, d := range afterDirs {
				if !beforeDirSet[d.Name()] {
					r.Fatalf("failMode=%d leaked jobDir %s behind", failMode, d.Name())
				}
			}
			return
		}

		if rpcErr != nil {
			r.Fatalf("reqPrepareJobs failed unexpectedly: %+v", rpcErr)
		}
		if !out.batch || len(out.items) != n {
			r.Fatalf("unexpected batch response: batch=%v len=%d want=%d", out.batch, len(out.items), n)
		}
		for i, item := range out.items {
			wantQueued := initialQueued || i > 0
			wantState := "running"
			if wantQueued {
				wantState = "queued"
			}
			if item.record["state"] != wantState || item.record["status"] != wantState || item.record["queued"] != wantQueued {
				r.Fatalf("item %d: got state=%v status=%v queued=%v, want state=%q queued=%v",
					i, item.record["state"], item.record["status"], item.record["queued"], wantState, wantQueued)
			}
			persisted := jm.readNormalizedJob(item.jobID)
			if persisted == nil || persisted["state"] != wantState {
				r.Fatalf("item %d not atomically persisted with state=%q: %#v", i, wantState, persisted)
			}
		}

		if n > 1 || initialQueued {
			qItem := out.items[n-1]
			var sawRunning bool
			jm.execStandardFn = func(context.Context, preparedCommandRequest, *evidence.LiveEventEmitter) rt.RunResult {
				cur := jm.readNormalizedJob(qItem.jobID)
				sawRunning = cur != nil && cur["state"] == "running" && cur["queued"] == false
				return rt.RunResult{ExitCode: 0, Status: "completed"}
			}
			entry := &activeJobEntry{jobID: qItem.jobID, params: qItem.params, req: qItem.req, done: make(chan struct{})}
			jm.runStandardJob(context.Background(), entry, qItem.record)
			if !sawRunning {
				r.Fatalf("queued batch job %s did not transition to running before worker execution", qItem.jobID)
			}
			final := jm.readNormalizedJob(qItem.jobID)
			if final == nil || final["state"] != "done" {
				r.Fatalf("batch job %s did not finish as done: %#v", qItem.jobID, final)
			}
		}
	})
}

func TestPropDrainTimeoutClampAndHasJobFailClosed(t *testing.T) {
	t.Parallel()
	seq := 0
	rapid.Check(t, func(r *rapid.T) {
		seq++
		kind := rapid.IntRange(0, 7).Draw(r, "kind")
		var raw any
		var expectedDur time.Duration
		maxDur := time.Duration(maxDrainTimeoutSeconds) * time.Second

		switch kind {
		case 0:
			raw = math.NaN()
			expectedDur = defaultJobDrainTimeout
		case 1:
			raw = math.Inf(-1)
			expectedDur = defaultJobDrainTimeout
		case 2:
			raw = math.Inf(1)
			expectedDur = maxDur
		case 3:
			raw = -rapid.Float64Range(0.001, 1e12).Draw(r, "negFloat")
			expectedDur = defaultJobDrainTimeout
		case 4:
			f := rapid.Float64Range(0.5, 120).Draw(r, "validSec")
			raw = f
			expectedDur = time.Duration(f * float64(time.Second))
		case 5:
			exp := rapid.IntRange(10, 25).Draw(r, "exp")
			raw = math.Pow(10, float64(exp))
			expectedDur = maxDur
		case 6:
			raw = json.Number(fmt.Sprintf("%.3f", rapid.Float64Range(0.5, 120).Draw(r, "jNum")))
			parsed, _ := raw.(json.Number).Float64()
			expectedDur = time.Duration(parsed * float64(time.Second))
		default:
			raw = rapid.SampledFrom([]any{nil, "", "not-a-number", "30s", true, []any{1}}).Draw(r, "nonNum")
			expectedDur = defaultJobDrainTimeout
		}

		expectTimeout := rapid.Bool().Draw(r, "expectTimeout")
		if expectedDur == maxDur {
			expectTimeout = false
		}

		stateDir := t.TempDir()
		ref := &agentDBRef{stateDir: stateDir}
		jm := &JobManager{stateDir: stateDir, dbRef: ref, active: map[string]*activeJobEntry{}}
		jobID := fmt.Sprintf("drain-%d", seq)
		if err := jm.saveJobRecord(jobID, map[string]any{"job_id": jobID, "task_id": jobID, "state": "running", "status": "running"}); err != nil {
			_ = ref.Close()
			r.Fatalf("saveJobRecord: %v", err)
		}
		_ = ref.Close()
		jm.dbRef = nil

		synctest.Test(t, func(st *testing.T) {
			finishAfter := min(expectedDur/2, 45*time.Second)
			if finishAfter < 50*time.Millisecond {
				finishAfter = 50 * time.Millisecond
			}
			if expectTimeout {
				finishAfter = expectedDur + 100*time.Millisecond
			}

			entry := &activeJobEntry{
				jobID:   jobID,
				done:    make(chan struct{}),
				started: true,
			}
			cancelCalled := make(chan struct{}, 1)
			entry.cancel = func() {
				select {
				case cancelCalled <- struct{}{}:
				default:
				}
			}
			jm.mu.Lock()
			jm.active[jobID] = entry
			jm.mu.Unlock()

			workerDone := make(chan struct{})
			go func() {
				defer close(workerDone)
				<-cancelCalled
				time.Sleep(finishAfter)
				close(entry.done)
			}()

			snap, rpcErr := jm.Cancel(map[string]any{
				"job_id":                jobID,
				"force":                 false,
				"drain_timeout_seconds": raw,
			})
			<-workerDone
			if rpcErr != nil {
				st.Fatalf("Cancel(%#v) failed: %+v", raw, rpcErr)
			}
			gotReason := stringField(snap, "forced_termination_reason")
			if expectTimeout && gotReason != "cooperative_drain_timeout" {
				st.Fatalf("Cancel(%#v) expected cooperative_drain_timeout (finishAfter=%v > expectedDur=%v), got reason=%q", raw, finishAfter, expectedDur, gotReason)
			}
			if !expectTimeout && gotReason != "" {
				st.Fatalf("Cancel(%#v) unexpectedly timed out (finishAfter=%v < expectedDur=%v): reason=%q", raw, finishAfter, expectedDur, gotReason)
			}
		})
	})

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
		if !jm.HasActive() {
			r.Fatalf("HasActive() returned false on corrupt DB, want true (fail-closed)")
		}
		_, rpcErr := catchRPC(func() any {
			id, dir := jm.reqAllocateJobDir(jobsRoot, map[string]any{"job_id": jobID}, map[string]struct{}{})
			return [2]string{id, dir}
		})
		if rpcErr == nil || rpcErr.Code != "operation_failed" {
			var got *remote.RPCError = rpcErr
			r.Fatalf("reqAllocateJobDir(%q) on corrupt DB = %+v, want operation_failed", jobID, got)
		}
		if _, statErr := os.Stat(filepath.Join(jobsRoot, jobID)); !os.IsNotExist(statErr) {
			r.Fatalf("reqAllocateJobDir created dir %s despite DB error", jobID)
		}
	})
}
