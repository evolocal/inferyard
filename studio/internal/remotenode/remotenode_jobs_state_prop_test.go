package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"pgregory.net/rapid"
)

func TestPropJobTerminalStatesImmutable(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := &agentDBRef{stateDir: stateDir}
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
		jobID := fmt.Sprintf("job-sm-%d", seq)
		var (
			exists          bool
			terminal        bool
			termState       string
			termJSON        string
			cancelRequested bool
		)

		steps := rapid.IntRange(2, 10).Draw(r, "steps")
		for step := range steps {
			act := rapid.IntRange(0, 3).Draw(r, fmt.Sprintf("act_%d", step))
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
				err := withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
					return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{
						JobID:           jobID,
						State:           nextState,
						CancelRequested: nextCancel,
						JobJSON:         string(rawJSON),
					}})
				})
				if err != nil {
					r.Fatalf("UpsertRemoteJobsBatch(single): %v", err)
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
				decoyID := fmt.Sprintf("decoy-%d-%d", seq, step)
				decoyJSON := fmt.Sprintf(`{"job_id":%q,"state":"queued"}`, decoyID)
				err := withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
					return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{
						{JobID: decoyID, State: "queued", JobJSON: decoyJSON},
						{JobID: jobID, State: nextState, CancelRequested: nextCancel, JobJSON: string(rawJSON)},
					})
				})
				if err != nil {
					r.Fatalf("UpsertRemoteJobsBatch(multi): %v", err)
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
				snap := jm.persistJob(jobID, rec, false, false)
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
					r.Fatalf("persistJob returned state=%q after terminal state=%q", normalizedJobState(snap), termState)
				}

			default:
				if exists {
					force := rapid.Bool().Draw(r, fmt.Sprintf("force_%d", step))
					snap, rpcErr := jm.Cancel(map[string]any{"job_id": jobID, "force": force})
					if rpcErr != nil {
						r.Fatalf("Cancel: %+v", rpcErr)
					}
					if !terminal {
						terminal, termState, cancelRequested = true, "cancelled", true
						if row, ok := jm.getJobRow(jobID); ok {
							termJSON = row.JobJSON
						}
					} else {
						cancelRequested = true
					}
					if normalizedJobState(snap) != termState {
						r.Fatalf("Cancel mutated terminal state %q -> %q", termState, normalizedJobState(snap))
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

func TestPropJobCancelPrecedesDone(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	ref := &agentDBRef{stateDir: stateDir}
	defer func() { _ = ref.Close() }()

	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
	}

	seq := 0
	rapid.Check(t, func(r *rapid.T) {
		seq++

		stdID := fmt.Sprintf("job-std-%d", seq)
		stdDir := filepath.Join(stateDir, jobsDirName, stdID)
		if err := os.MkdirAll(stdDir, 0o700); err != nil {
			r.Fatalf("mkdir stdDir: %v", err)
		}
		stdRec := map[string]any{"job_id": stdID, "task_id": stdID, "state": "running", "status": "running", "queued": false}
		if err := jm.saveJobRecord(stdID, stdRec); err != nil {
			r.Fatalf("saveJobRecord: %v", err)
		}
		exitCode := rapid.SampledFrom([]int{0, 1, 130}).Draw(r, "exitCode")
		ctxCancelled := rapid.Bool().Draw(r, "ctxCancelled")
		markCancelled := rapid.Bool().Draw(r, "markCancelled")
		entryCancelled := rapid.Bool().Draw(r, "entryCancelled")
		if markCancelled {
			_ = execDBWrite(ref, stateDir, true, `UPDATE remote_jobs SET cancel_requested = 1, updated_at = ? WHERE job_id = ?;`, agentDBNowUTC(), stdID)
		}
		runCtx, cancelRun := context.WithCancel(context.Background())
		if ctxCancelled {
			cancelRun()
		} else {
			defer cancelRun()
		}
		entry := &activeJobEntry{
			jobID:     stdID,
			params:    map[string]any{},
			req:       &preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(stdDir, "results")},
			done:      make(chan struct{}),
			cancelled: entryCancelled,
		}
		if entryCancelled {
			jm.mu.Lock()
			jm.active[stdID] = entry
			jm.mu.Unlock()
		}
		jm.execStandardFn = func(context.Context, preparedCommandRequest, *evidence.LiveEventEmitter) rt.RunResult {
			return rt.RunResult{ExitCode: exitCode, Status: "completed"}
		}
		jm.runStandardJob(runCtx, entry, stdRec)
		if entryCancelled {
			jm.mu.Lock()
			delete(jm.active, stdID)
			jm.mu.Unlock()
		}
		gotStd := jm.readNormalizedJob(stdID)
		wantStdState := "failed"
		switch {
		case exitCode == 130 || ctxCancelled || markCancelled || entryCancelled:
			wantStdState = "cancelled"
		case exitCode == 0:
			wantStdState = "done"
		}
		if gotStd == nil || normalizedJobState(gotStd) != wantStdState {
			r.Fatalf("runStandardJob(exit=%d ctxCxl=%v markCxl=%v entryCxl=%v) got state=%v, want %q",
				exitCode, ctxCancelled, markCancelled, entryCancelled, gotStd["state"], wantStdState)
		}

		if markCancelled || entryCancelled {
			preID := fmt.Sprintf("job-pre-%d", seq)
			preRec := map[string]any{"job_id": preID, "task_id": preID, "state": "queued", "status": "queued", "queued": true}
			if err := jm.saveJobRecord(preID, preRec); err != nil {
				r.Fatalf("saveJobRecord(pre): %v", err)
			}
			if markCancelled {
				_ = execDBWrite(ref, stateDir, true, `UPDATE remote_jobs SET cancel_requested = 1, updated_at = ? WHERE job_id = ?;`, agentDBNowUTC(), preID)
			}
			preEntry := &activeJobEntry{
				jobID:     preID,
				params:    map[string]any{},
				req:       &preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(stateDir, jobsDirName, preID, "results")},
				done:      make(chan struct{}),
				cancelled: entryCancelled,
			}
			called := false
			jm.execStandardFn = func(context.Context, preparedCommandRequest, *evidence.LiveEventEmitter) rt.RunResult {
				called = true
				return rt.RunResult{ExitCode: 0, Status: "completed"}
			}
			jm.mu.Lock()
			jm.active[preID] = preEntry
			jm.mu.Unlock()
			jm.executeSingleJob(preEntry)
			if called {
				r.Fatalf("executeSingleJob invoked worker for pre-cancelled job %s", preID)
			}
			gotPre := jm.readNormalizedJob(preID)
			if gotPre == nil || normalizedJobState(gotPre) != "cancelled" {
				r.Fatalf("pre-cancelled job %s got state=%v, want cancelled", preID, gotPre["state"])
			}
		}
	})
}
