package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	rt "inferyard/internal/runtime"
	"inferyard/internal/store"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func TestD501RemoteJobTerminalStatesImmutable(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	// 1. SQL-level immutability for done, failed, and cancelled.
	for _, terminal := range []string{"done", "failed", "cancelled"} {
		jobID := "job-term-" + terminal
		err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
			ctx := context.Background()
			origJSON := `{"job_id":"` + jobID + `","state":"` + terminal + `","status":"` + terminal + `","marker":"orig"}`
			if err := db.UpsertRemoteJob(ctx, jobID, terminal, false, origJSON); err != nil {
				return err
			}
			for _, next := range []string{"queued", "starting", "running", "done", "failed", "cancelled"} {
				nextJSON := `{"job_id":"` + jobID + `","state":"` + next + `","status":"` + next + `","marker":"overwrite"}`
				if err := db.UpsertRemoteJob(ctx, jobID, next, true, nextJSON); err != nil {
					return err
				}
			}
			row, ok, err := db.GetRemoteJob(ctx, jobID)
			if err != nil || !ok {
				t.Fatalf("GetRemoteJob(%s): ok=%v err=%v", jobID, ok, err)
			}
			if row.State != terminal {
				t.Fatalf("terminal state %s mutated to %s", terminal, row.State)
			}
			if row.JobJSON != origJSON {
				t.Fatalf("terminal job_json mutated: got %s want %s", row.JobJSON, origJSON)
			}
			if row.CancelRequested {
				t.Fatalf("UpsertRemoteJob must not mutate cancel_requested on terminal row %s", jobID)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("terminal immutability %s: %v", terminal, err)
		}
	}

	// 2. finalizeCancelledRecord must not overwrite done/failed even with force or timedOut.
	jm := &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)}
	for _, terminal := range []string{"done", "failed"} {
		jobID := "job-term-" + terminal
		got := jm.finalizeCancelledRecord(jobID, true, true)
		if stringField(got, "state") != terminal {
			t.Fatalf("finalizeCancelledRecord(%s) overwrote state: %#v", terminal, got)
		}
		if _, hasReason := got["forced_termination_reason"]; hasReason {
			t.Fatalf("finalizeCancelledRecord(%s) mutated forced_termination_reason: %#v", terminal, got)
		}
		row, ok := jm.getJobRow(jobID)
		if !ok || row.State != terminal {
			t.Fatalf("DB row for %s changed: ok=%v row=%+v", jobID, ok, row)
		}
	}

	// 3. Cancel when entry == nil must re-read DB instead of writing back stale running state.
	staleID := "job-cancel-stale"
	if err := jm.saveJobRecord(staleID, map[string]any{
		"job_id": staleID, "task_id": staleID, "state": "done", "status": "done", "code": 0,
	}); err != nil {
		t.Fatal(err)
	}
	res, rpcErr := jm.Cancel(map[string]any{"job_id": staleID})
	if rpcErr != nil {
		t.Fatalf("Cancel(%s): %+v", staleID, rpcErr)
	}
	if stringField(res, "state") != "done" || res["cancel_requested"] != true {
		t.Fatalf("Cancel(%s) returned unexpected record: %#v", staleID, res)
	}
	row, ok := jm.getJobRow(staleID)
	if !ok || row.State != "done" || !row.CancelRequested {
		t.Fatalf("DB row after Cancel(%s): ok=%v %+v", staleID, ok, row)
	}
}

func TestD501WorkerFinishDoesNotOverwriteCancelledWithDone(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	var (
		mu     sync.Mutex
		events []map[string]any
	)
	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
		onEvent: func(frame remote.ControlV2Frame) {
			var doc map[string]any
			if json.Unmarshal(frame.Data, &doc) == nil {
				mu.Lock()
				events = append(events, doc)
				mu.Unlock()
			}
		},
	}

	// Standard job finishes with exit code 0 after cancel was already persisted in DB.
	stdID := "job-std-cancelled"
	stdDir := filepath.Join(stateDir, jobsDirName, stdID)
	if err := os.MkdirAll(stdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := savePreparedCommandRequest(stdDir, preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(stdDir, "results")}); err != nil {
		t.Fatal(err)
	}
	if err := jm.saveJobRecord(stdID, map[string]any{"job_id": stdID, "task_id": stdID, "state": "cancelled", "status": "cancelled", "code": 130}); err != nil {
		t.Fatal(err)
	}
	jm.execStandardFn = func(_ context.Context, _ preparedCommandRequest) rt.RunResult {
		return rt.RunResult{ExitCode: 0, Status: "completed"}
	}
	jm.runStandardJob(context.Background(), stdDir, map[string]any{}, map[string]any{"job_id": stdID, "task_id": stdID, "state": "running", "status": "running"})
	if row, ok := jm.getJobRow(stdID); !ok || row.State != "cancelled" {
		t.Fatalf("standard job overwrote cancelled: ok=%v %+v", ok, row)
	}

	// Standard job with cancel_requested=true while still running and exit code 0 must finalize as cancelled.
	stdReqID := "job-std-cancel-req"
	stdReqDir := filepath.Join(stateDir, jobsDirName, stdReqID)
	if err := os.MkdirAll(stdReqDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := savePreparedCommandRequest(stdReqDir, preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(stdReqDir, "results")}); err != nil {
		t.Fatal(err)
	}
	if err := jm.saveJobRecord(stdReqID, map[string]any{"job_id": stdReqID, "task_id": stdReqID, "state": "running", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := jm.markJobCancelRequested(stdReqID); err != nil {
		t.Fatal(err)
	}
	jm.runStandardJob(context.Background(), stdReqDir, map[string]any{}, map[string]any{"job_id": stdReqID, "task_id": stdReqID, "state": "running", "status": "running"})
	if row, ok := jm.getJobRow(stdReqID); !ok || row.State != "cancelled" {
		t.Fatalf("standard job ignored cancel_requested on exit 0: ok=%v %+v", ok, row)
	}

	// Candidate stage finish must not overwrite cancelled DB state with done.
	candID := "job-cand-cancelled"
	if err := jm.saveJobRecord(candID, map[string]any{"job_id": candID, "task_id": candID, "state": "cancelled", "status": "cancelled", "code": 130}); err != nil {
		t.Fatal(err)
	}
	candSt := &candidateRunState{
		jobID:  candID,
		record: map[string]any{"job_id": candID, "task_id": candID, "state": "running", "status": "running"},
	}
	jm.setCandidateStage(candSt, "", map[string]any{"state": "done", "status": "done", "code": 0})
	if row, ok := jm.getJobRow(candID); !ok || row.State != "cancelled" {
		t.Fatalf("candidate job overwrote cancelled: ok=%v %+v", ok, row)
	}
	if stringField(candSt.record, "state") != "cancelled" {
		t.Fatalf("candidate in-memory record diverged from DB: %#v", candSt.record)
	}

	// Speed finalizeSpeedResults must honor cancelled state and never overwrite cancelled with done.
	speedID := "job-speed-cancelled"
	if err := jm.saveJobRecord(speedID, map[string]any{"job_id": speedID, "task_id": speedID, "state": "cancelled", "status": "cancelled", "code": 130}); err != nil {
		t.Fatal(err)
	}
	speedSt := &speedRunState{
		jobID:    speedID,
		jobDir:   filepath.Join(stateDir, jobsDirName, speedID),
		opsDir:   filepath.Join(stateDir, jobsDirName, speedID, "ops"),
		batchDir: filepath.Join(stateDir, jobsDirName, speedID, "results"),
		record:   map[string]any{"job_id": speedID, "task_id": speedID, "state": "running", "status": "running"},
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := jm.finalizeSpeedResults(cancelledCtx, speedSt, rt.RunResult{ExitCode: 0}, 5); err != nil {
		t.Fatalf("finalizeSpeedResults: %v", err)
	}
	if row, ok := jm.getJobRow(speedID); !ok || row.State != "cancelled" {
		t.Fatalf("speed job overwrote cancelled: ok=%v %+v", ok, row)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, ev := range events {
		if stringField(ev, "state") == "done" {
			t.Fatalf("unexpected done event emitted for cancelled job: %#v", ev)
		}
	}
}

func TestD502ManagedWorkspaceCleanFailClosedGuards(t *testing.T) {
	t.Run("rejects active jobs in handleWorkspaceClean and handleManagedWorkspaceClean", func(t *testing.T) {
		stateDir := t.TempDir()
		ws := defaultWorkspaceDir(stateDir)
		artifact := filepath.Join(ws, "candidates", "c1", "prep.json")
		writeRemoteTestFile(t, artifact, []byte(`{}`))
		agent := newTestCleanupAgent(t, stateDir, proctree.Ops{})
		if err := withAgentDB(agent.dbRef, stateDir, true, func(db *agentDB) error {
			return db.UpsertRemoteJob(context.Background(), "job-active", "running", false, `{"job_id":"job-active","state":"running"}`)
		}); err != nil {
			t.Fatal(err)
		}
		if _, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`)); rpcErr == nil || rpcErr.Code != "run_active" {
			t.Fatalf("handleWorkspaceClean = %+v, want run_active", rpcErr)
		}
		if _, rpcErr := agent.handleManagedWorkspaceClean(); rpcErr == nil || rpcErr.Code != "run_active" {
			t.Fatalf("handleManagedWorkspaceClean = %+v, want run_active", rpcErr)
		}
		if _, err := os.Stat(artifact); err != nil {
			t.Fatalf("artifact must remain untouched when run_active: %v", err)
		}
	})

	t.Run("activeWorkspaceOwnerLogs fails closed on corrupt workspace.db and allows missing", func(t *testing.T) {
		missingWS := t.TempDir()
		if _, rpcErr := activeWorkspaceOwnerLogs(missingWS, nil); rpcErr != nil {
			t.Fatalf("missing workspace.db must not error, got %+v", rpcErr)
		}

		stateDir := t.TempDir()
		ws := defaultWorkspaceDir(stateDir)
		logFile := filepath.Join(ws, "logs", "engine-keep.log")
		writeRemoteTestFile(t, logFile, []byte("keep"))
		writeRemoteTestFile(t, filepath.Join(ws, store.WorkspaceDBFileName), []byte("not-a-sqlite-db"))

		agent := newTestCleanupAgent(t, stateDir, proctree.Ops{})
		if _, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`)); rpcErr == nil || rpcErr.Code != "operation_failed" {
			t.Fatalf("corrupt workspace.db must fail closed with operation_failed, got %+v", rpcErr)
		}
		if _, err := os.Stat(logFile); err != nil {
			t.Fatalf("log file must remain untouched on workspace.db error: %v", err)
		}

		// Valid workspace.db without service_owners table must fail closed on ListServiceOwners error.
		noTableWS := t.TempDir()
		wdb, err := store.OpenWorkspaceDB(noTableWS, store.OpenOptions{RootDir: noTableWS, AllowDeleteFallback: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wdb.DB().Writer.ExecContext(context.Background(), "DROP TABLE service_owners;"); err != nil {
			_ = wdb.Close()
			t.Fatal(err)
		}
		if err := wdb.Close(); err != nil {
			t.Fatal(err)
		}
		if _, rpcErr := activeWorkspaceOwnerLogs(noTableWS, nil); rpcErr == nil || rpcErr.Code != "operation_failed" {
			t.Fatalf("ListServiceOwners error must fail closed with operation_failed, got %+v", rpcErr)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("rejects symlinked jobs dir and symlinked job subdir before deleting", func(t *testing.T) {
			// Case 1: symlinked <stateDir>/jobs
			stateDir := t.TempDir()
			victim := filepath.Join(t.TempDir(), "victim-results")
			writeRemoteTestFile(t, filepath.Join(victim, "job-done", "results", "keep.txt"), []byte("keep"))
			if err := os.Symlink(victim, filepath.Join(stateDir, jobsDirName)); err != nil {
				t.Fatal(err)
			}
			agent := newTestCleanupAgent(t, stateDir, proctree.Ops{})
			if err := withAgentDB(nil, stateDir, true, func(db *agentDB) error {
				return db.UpsertRemoteJob(context.Background(), "job-done", "done", false, `{"job_id":"job-done","state":"done"}`)
			}); err != nil {
				t.Fatal(err)
			}
			if _, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`)); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				t.Fatalf("symlinked jobs/ = %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
			if _, err := os.Stat(filepath.Join(victim, "job-done", "results", "keep.txt")); err != nil {
				t.Fatalf("symlinked jobs/ target must remain untouched: %v", err)
			}

			// Case 2: symlinked <stateDir>/jobs/<jobID>
			stateDir2 := t.TempDir()
			victimJob := filepath.Join(t.TempDir(), "victim-job")
			writeRemoteTestFile(t, filepath.Join(victimJob, "results", "keep.txt"), []byte("keep"))
			if err := os.MkdirAll(filepath.Join(stateDir2, jobsDirName), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victimJob, filepath.Join(stateDir2, jobsDirName, "job-done")); err != nil {
				t.Fatal(err)
			}
			agent2 := newTestCleanupAgent(t, stateDir2, proctree.Ops{})
			if err := withAgentDB(nil, stateDir2, true, func(db *agentDB) error {
				return db.UpsertRemoteJob(context.Background(), "job-done", "done", false, `{"job_id":"job-done","state":"done"}`)
			}); err != nil {
				t.Fatal(err)
			}
			if _, rpcErr := agent2.handleWorkspaceClean(json.RawMessage(`{}`)); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				t.Fatalf("symlinked jobs/<id> = %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
			if _, err := os.Stat(filepath.Join(victimJob, "results", "keep.txt")); err != nil {
				t.Fatalf("symlinked jobs/<id> target must remain untouched: %v", err)
			}
		})
	}
}

func TestD503AssetDeleteAndCleanupSerializedWithStarts(t *testing.T) {
	t.Run("handleAssetDelete waits for JobManager.Start and rejects run_active", func(t *testing.T) {
		stateDir := t.TempDir()
		ref := newAgentDBRef(stateDir)
		defer func() { _ = ref.Close() }()
		ws := defaultWorkspaceDir(stateDir)
		engDir := filepath.Join(ws, "engines", "llama-old")
		writeRemoteTestFile(t, filepath.Join(engDir, managedEngineReceipt), []byte(`{"family":"llama-cpp"}`))
		writeRemoteTestFile(t, filepath.Join(engDir, "llama-server"), []byte("bin"))

		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: receipts,
		}
		agent.services = newServiceManager(stateDir, receipts, nil)
		agent.services.assetOpMu = &agent.assetOpMu
		agent.jobs = newJobManager(stateDir, agent.services, nil, nil)
		agent.jobs.dbRef = ref
		agent.jobs.assetOpMu = &agent.assetOpMu

		// Hold prepareMu so JobManager.Start holds assetOpMu.RLock() before registering the job.
		agent.jobs.prepareMu.Lock()
		startDone := make(chan struct{})
		go func() {
			defer close(startDone)
			_, _ = agent.jobs.Start(context.Background(), map[string]any{})
		}()
		time.Sleep(30 * time.Millisecond)

		delErrCh := make(chan *remote.RPCError, 1)
		rawDel, _ := json.Marshal(map[string]any{"kind": "engine", "target": engDir})
		go func() {
			_, rpcErr := agent.handleAssetDelete(rawDel)
			delErrCh <- rpcErr
		}()
		select {
		case err := <-delErrCh:
			agent.jobs.prepareMu.Unlock()
			<-startDone
			t.Fatalf("handleAssetDelete bypassed active JobManager.Start lock: %+v", err)
		case <-time.After(40 * time.Millisecond):
		}

		// Simulate JobManager.Start persisting an active job before releasing assetOpMu.RLock().
		if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
			return db.UpsertRemoteJob(context.Background(), "job-race", "running", false, `{"job_id":"job-race","state":"running"}`)
		}); err != nil {
			agent.jobs.prepareMu.Unlock()
			<-startDone
			t.Fatal(err)
		}
		agent.jobs.prepareMu.Unlock()
		<-startDone

		if rpcErr := <-delErrCh; rpcErr == nil || rpcErr.Code != "run_active" {
			t.Fatalf("expected run_active after JobManager.Start released lock, got %+v", rpcErr)
		}
		if _, err := os.Stat(engDir); err != nil {
			t.Fatalf("engine dir must remain intact: %v", err)
		}
	})

	t.Run("handleAssetDelete and cleanupReplacedEngine wait for ServiceManager.Start", func(t *testing.T) {
		stateDir := t.TempDir()
		ref := newAgentDBRef(stateDir)
		defer func() { _ = ref.Close() }()
		ws := defaultWorkspaceDir(stateDir)
		engDir := filepath.Join(ws, "engines", "llama-svc")
		writeRemoteTestFile(t, filepath.Join(engDir, managedEngineReceipt), []byte(`{"family":"llama-cpp"}`))
		writeRemoteTestFile(t, filepath.Join(engDir, "llama-server"), []byte("bin"))
		newDest := filepath.Join(ws, "engines", "llama-new")

		const livePID, liveTicks = int64(6201), int64(8201)
		ops := proctree.Ops{
			ReadTicks: func(p int64) (int64, error) {
				if p == livePID {
					return liveTicks, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(p int64) (int64, error) { return p, nil },
			Table:     func() ([]proctree.Row, error) { return nil, nil },
		}
		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, Ops: ops, DBRef: ref})
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: receipts,
		}
		agent.services = newServiceManager(stateDir, receipts, nil)
		agent.services.assetOpMu = &agent.assetOpMu
		agent.downloads = newDownloadManager(stateDir, receipts, agent.hasActiveJobs, nil, "", &agent.workspaceMu)
		agent.downloads.assetOpMu = &agent.assetOpMu

		// Hold ServiceManager.mu so ServiceManager.Start holds assetOpMu.RLock() until release.
		agent.services.mu.Lock()
		startDone := make(chan struct{})
		go func() {
			defer close(startDone)
			_, _ = agent.services.Start(context.Background(), map[string]any{"service_id": "svc-race"})
		}()
		time.Sleep(30 * time.Millisecond)

		delErrCh := make(chan *remote.RPCError, 1)
		rawDel, _ := json.Marshal(map[string]any{"kind": "engine", "target": engDir})
		go func() {
			_, rpcErr := agent.handleAssetDelete(rawDel)
			delErrCh <- rpcErr
		}()
		cleanupErrCh := make(chan map[string]any, 1)
		go func() {
			cleanupErrCh <- agent.downloads.cleanupReplacedEngine(engDir, newDest)
		}()
		select {
		case err := <-delErrCh:
			agent.services.mu.Unlock()
			<-startDone
			t.Fatalf("handleAssetDelete bypassed ServiceManager.Start lock: %+v", err)
		case err := <-cleanupErrCh:
			agent.services.mu.Unlock()
			<-startDone
			t.Fatalf("cleanupReplacedEngine bypassed ServiceManager.Start lock: %+v", err)
		case <-time.After(40 * time.Millisecond):
		}

		// Persist the live service record before releasing ServiceManager.mu.
		if err := receipts.UpsertService(ServiceRecord{
			ServiceID:  "svc-race",
			Status:     "running",
			State:      "running",
			PID:        livePID,
			StartTicks: liveTicks,
			EnginePath: filepath.Join(engDir, "llama-server"),
		}); err != nil {
			agent.services.mu.Unlock()
			<-startDone
			t.Fatal(err)
		}
		agent.services.mu.Unlock()
		<-startDone

		if rpcErr := <-delErrCh; rpcErr == nil || rpcErr.Code != "service_active" {
			t.Fatalf("handleAssetDelete = %+v, want service_active", rpcErr)
		}
		if cErr := <-cleanupErrCh; cErr == nil || cErr["code"] != "service_active" {
			t.Fatalf("cleanupReplacedEngine = %+v, want service_active", cErr)
		}
		if _, err := os.Stat(engDir); err != nil {
			t.Fatalf("engine dir must remain intact: %v", err)
		}
	})
}
