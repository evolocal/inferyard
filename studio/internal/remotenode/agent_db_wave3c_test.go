package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/localnode"
	"inferyard/studio/internal/remote"
)

func TestRemoteAgentDBIsolatedFromLocalNodeDB(t *testing.T) {
	sharedNodeDir := t.TempDir()

	// Open both localnode/node.db and remotenode/remote-agent.db in the exact same directory.
	localStore, err := localnode.OpenStore(filepath.Join(sharedNodeDir, "node.db"))
	if err != nil {
		t.Fatalf("localnode.OpenStore: %v", err)
	}
	defer func() { _ = localStore.Close() }()

	remoteDB, err := openAgentDB(sharedNodeDir)
	if err != nil {
		t.Fatalf("openAgentDB: %v", err)
	}
	defer func() { _ = remoteDB.Close() }()

	if _, err := os.Stat(filepath.Join(sharedNodeDir, "node.db")); err != nil {
		t.Fatalf("expected node.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sharedNodeDir, AgentDBFileName)); err != nil {
		t.Fatalf("expected remote-agent.db: %v", err)
	}

	// Concurrent writes to both stores must never collide on SQLite locks.
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := 0; i < 20; i++ {
			if err := localStore.UpsertService(ctx, localnode.ServiceRecord{
				ServiceID: "local-svc",
				State:     "running",
				Retention: "keep_on_exit",
				Port:      18080 + i,
				UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			}); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		ctx := context.Background()
		for i := 0; i < 20; i++ {
			if err := remoteDB.UpsertRemoteService(ctx, ServiceRecord{
				ServiceID: "remote-svc",
				Status:    "running",
				State:     "running",
				Port:      19080 + i,
			}); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent write failed: %v", err)
	}
}

func TestRemoteAgentDBLegacyMigrationAndPersistence(t *testing.T) {
	stateDir := t.TempDir()
	wsPath := filepath.Join(stateDir, "ws-legacy")
	prevWS := filepath.Join(stateDir, "ws-prev")
	modelRoot := filepath.Join(stateDir, "models-legacy")
	if err := os.MkdirAll(wsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prevWS, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(modelRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed legacy JSON files for config KV, service receipt, and job/cancel/speed result.
	if err := writeAtomicPrivateJSON(filepath.Join(stateDir, workspaceConfigFile), map[string]any{
		"path":     wsPath,
		"previous": []string{prevWS},
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(stateDir, modelRootsConfigFile), []string{modelRoot}); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(stateDir, AutostartMarkerFilename), AutostartResult{
		Mode: "launch_agent",
		Path: "/tmp/test.plist",
	}); err != nil {
		t.Fatal(err)
	}
	svcDir := filepath.Join(stateDir, "services", "svc-legacy")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(svcDir, "receipt.json"), ServiceRecord{
		ServiceID: "svc-legacy",
		ModelName: "LegacyModel",
		Port:      18888,
		Status:    "stopped",
		State:     "stopped",
	}); err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(stateDir, jobsDirName, "job-legacy")
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(jobDir, jobFileName), map[string]any{
		"job_id":  "job-legacy",
		"task_id": "job-legacy",
		"kind":    "context_speed",
		"state":   "done",
		"status":  "done",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(jobDir, cancelMarkerFileName), map[string]any{"cancelled": true}); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(jobDir, speedResultFileName), map[string]any{
		"read_state": "readable",
		"samples":    []any{map[string]any{"prefill_tps": 123.4}},
	}); err != nil {
		t.Fatal(err)
	}

	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	// 1. Config KV migration & subsequent reads survive deletion of legacy JSONs.
	curWS, recent := loadWorkspacesWithRef(ref, stateDir)
	if curWS != wsPath || len(recent) != 1 || recent[0] != prevWS {
		t.Fatalf("unexpected migrated workspaces: cur=%q recent=%v", curWS, recent)
	}
	wantModelRoot := resolvePathLikePython(modelRoot)
	_, extraRoots, _, rpcErr := loadModelRootsWithRef(ref, stateDir)
	if rpcErr != nil || len(extraRoots) != 1 || extraRoots[0] != wantModelRoot {
		t.Fatalf("unexpected migrated model roots: extra=%v want=%q err=%+v", extraRoots, wantModelRoot, rpcErr)
	}
	auto, ok := readAutostartMarkerMap(ref, stateDir)
	if !ok || stringField(auto, "mode") != "launch_agent" {
		t.Fatalf("unexpected migrated autostart: ok=%v %+v", ok, auto)
	}

	// 2. Service receipt migration.
	rstore := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
	svcRec, err := rstore.GetService("svc-legacy")
	if err != nil || svcRec.ModelName != "LegacyModel" || svcRec.Port != 18888 {
		t.Fatalf("unexpected migrated service: %+v err=%v", svcRec, err)
	}

	// 3. Job + cancel + speed result migration.
	jm := &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)}
	row, ok := jm.getJobRow("job-legacy")
	if !ok || !row.CancelRequested || row.State != "done" {
		t.Fatalf("unexpected migrated job row: ok=%v %+v", ok, row)
	}
	speedRes, rpcErr := jm.SpeedResult("job-legacy")
	if rpcErr != nil || speedRes["read_state"] != "readable" {
		t.Fatalf("unexpected migrated speed result: %+v err=%+v", speedRes, rpcErr)
	}

	// Remove all legacy JSON files on disk and verify remote-agent.db still serves everything.
	_ = os.Remove(filepath.Join(stateDir, workspaceConfigFile))
	_ = os.Remove(filepath.Join(stateDir, modelRootsConfigFile))
	_ = os.Remove(filepath.Join(stateDir, AutostartMarkerFilename))
	_ = os.Remove(filepath.Join(svcDir, "receipt.json"))
	_ = os.Remove(filepath.Join(jobDir, jobFileName))
	_ = os.Remove(filepath.Join(jobDir, cancelMarkerFileName))
	_ = os.Remove(filepath.Join(jobDir, speedResultFileName))

	if curWS2, _ := loadWorkspacesWithRef(ref, stateDir); curWS2 != wsPath {
		t.Fatalf("workspace lost after removing legacy JSON: %q", curWS2)
	}
	if _, extra2, _, rpcErr := loadModelRootsWithRef(ref, stateDir); rpcErr != nil || len(extra2) != 1 || extra2[0] != wantModelRoot {
		t.Fatalf("model roots lost after removing legacy JSON: %v want=%q err=%+v", extra2, wantModelRoot, rpcErr)
	}
	if auto2, ok := readAutostartMarkerMap(ref, stateDir); !ok || stringField(auto2, "mode") != "launch_agent" {
		t.Fatalf("autostart lost after removing legacy JSON: ok=%v %+v", ok, auto2)
	}
	if svc2, err := rstore.GetService("svc-legacy"); err != nil || svc2.ModelName != "LegacyModel" {
		t.Fatalf("service lost after removing legacy receipt.json: %+v err=%v", svc2, err)
	}
	if speed2, rpcErr := jm.SpeedResult("job-legacy"); rpcErr != nil || speed2["read_state"] != "readable" {
		t.Fatalf("speed result lost after removing legacy JSON: %+v err=%+v", speed2, rpcErr)
	}
}

func TestJobCancelUsesInMemoryCancelAndDBWithoutCancelJSON(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	startedCh := make(chan struct{})
	cancelledCh := make(chan struct{})
	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
		execStandardWithEmitterFn: func(ctx context.Context, _ preparedCommandRequest, _ *evidence.LiveEventEmitter) rt.RunResult {
			close(startedCh)
			<-ctx.Done()
			close(cancelledCh)
			return rt.RunResult{ExitCode: 130, Status: "cancelled"}
		},
	}

	jobID := "job-cancel-db"
	jobDir := filepath.Join(stateDir, jobsDirName, jobID)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := savePreparedCommandRequest(jobDir, preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(jobDir, "results")}); err != nil {
		t.Fatal(err)
	}
	rec := buildInitialJobRecord(jobID, "run", false, nil)
	if err := jm.saveJobRecord(jobID, rec); err != nil {
		t.Fatal(err)
	}
	jm.enqueuePreparedJob(preparedJobItem{
		JobID:  jobID,
		Record: rec,
		Params: map[string]any{"command": "run"},
	})

	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for job start")
	}

	cancelRes, rpcErr := jm.Cancel(map[string]any{"job_id": jobID})
	if rpcErr != nil || cancelRes["cancel_requested"] != true {
		t.Fatalf("Cancel failed: res=%+v err=%+v", cancelRes, rpcErr)
	}
	select {
	case <-cancelledCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for context cancellation")
	}
	jm.Close()

	// Zero cancel.json file on disk.
	if _, err := os.Stat(filepath.Join(jobDir, cancelMarkerFileName)); !os.IsNotExist(err) {
		t.Fatalf("cancel.json must not be created, stat err=%v", err)
	}
	row, ok := jm.getJobRow(jobID)
	if !ok || !row.CancelRequested || row.State != "cancelled" {
		t.Fatalf("expected DB cancel_requested=true and state=cancelled, got ok=%v %+v", ok, row)
	}
}

func TestStandardJobUsesInProcessLiveEmitterWithoutDiskTail(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	var (
		eventsMu sync.Mutex
		progress []map[string]any
		doneOnce sync.Once
	)
	doneCh := make(chan struct{})
	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
		onEvent: func(frame remote.ControlV2Frame) {
			var payload map[string]any
			if json.Unmarshal(frame.Data, &payload) != nil {
				return
			}
			if frame.Event == remote.EventJobProgress {
				eventsMu.Lock()
				progress = append(progress, payload)
				eventsMu.Unlock()
			}
			if frame.Event == remote.EventJobUpdated && stringField(payload, "state") == "done" {
				doneOnce.Do(func() { close(doneCh) })
			}
		},
		execStandardWithEmitterFn: func(_ context.Context, req preparedCommandRequest, emitter *evidence.LiveEventEmitter) rt.RunResult {
			if emitter == nil {
				t.Error("expected non-nil LiveEventEmitter for standard job")
				return rt.RunResult{ExitCode: 4, Status: "failed"}
			}
			// Emit live events purely in memory without creating events.jsonl or memory.jsonl on disk!
			runDir := filepath.Join(req.OutputRoot, "20261218T000000Z-live-std")
			emitter.Emit("run_created", map[string]any{"run_path": runDir})
			emitter.Emit("trial_event", map[string]any{
				"row": map[string]any{
					"seq": int64(1), "phase": "formal", "request_id": "req-std-1",
					"utc": "2026-12-18T00:00:00Z", "event_type": "request_started",
					"data": map[string]any{"case_id": "case-std-1", "plan_index": int64(0)},
				},
			})
			emitter.Emit("trial_event", map[string]any{
				"row": map[string]any{
					"seq": int64(0), "phase": "formal", "request_id": "req-std-1",
					"event_type": "content", "data": map[string]any{"text": "hello-live"},
				},
			})
			emitter.Emit("memory_sample", map[string]any{
				"row": map[string]any{
					"seq": int64(1), "phase": "formal", "request_id": "req-std-1",
					"metric_name": "service_rss", "collector": "test", "source": "proc",
					"clock_id": "clk-1", "unit": "bytes", "semantics": "instant",
					"utc": "2026-12-18T00:00:01Z",
					"read_started_ns": int64(1_000_000_000), "read_finished_ns": int64(1_001_000_000),
					"value": int64(134217728), "missing_reason": nil,
				},
			})
			return rt.RunResult{ExitCode: 0, Status: "completed", EvidenceDir: &runDir}
		},
	}

	jobID := "job-std-live"
	jobDir := filepath.Join(stateDir, jobsDirName, jobID)
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := savePreparedCommandRequest(jobDir, preparedCommandRequest{Command: "run", OutputRoot: filepath.Join(jobDir, "results")}); err != nil {
		t.Fatal(err)
	}
	rec := buildInitialJobRecord(jobID, "run", false, nil)
	if err := jm.saveJobRecord(jobID, rec); err != nil {
		t.Fatal(err)
	}
	jm.enqueuePreparedJob(preparedJobItem{
		JobID:  jobID,
		Record: rec,
		Params: map[string]any{"command": "run"},
	})
	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for standard job completion")
	}
	jm.Close()

	eventsMu.Lock()
	gotProgress := append([]map[string]any(nil), progress...)
	eventsMu.Unlock()
	if len(gotProgress) == 0 {
		t.Fatal("expected at least one EventJobProgress emitted from in-process LiveEventEmitter")
	}
	last := gotProgress[len(gotProgress)-1]
	if last["run_id"] != "20261218T000000Z-live-std" {
		t.Fatalf("unexpected run_id in progress event: %#v", last)
	}
	finalDoc := jm.readNormalizedJob(jobID)
	if finalDoc == nil || finalDoc["state"] != "done" {
		t.Fatalf("expected final job state=done in DB, got %#v", finalDoc)
	}
	progMap, _ := finalDoc["progress"].(map[string]any)
	cases, _ := progMap["cases"].([]any)
	if len(cases) != 1 {
		t.Fatalf("expected 1 tracked case in DB progress, got %#v", progMap)
	}
	c0, _ := cases[0].(map[string]any)
	if c0["case_id"] != "case-std-1" || c0["response"] != "hello-live" {
		t.Fatalf("unexpected tracked case content: %#v", c0)
	}
}

func TestReportExportInlineCreatesZeroTempDirectory(t *testing.T) {
	stateDir := t.TempDir()
	runsRoot := filepath.Join(stateDir, "jobs", "job-inline-zero", "results")
	runDir := writeMinimalSealedRunForExport(t, runsRoot, "20261218T000000Z-inline")
	reportsRoot := filepath.Join(stateDir, "reports")

	out, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           stateDir,
		runPaths:           []string{runDir},
		allowedInputRoots:  []string{stateDir},
		allowedOutputRoots: []string{reportsRoot},
	})
	if rpcErr != nil {
		t.Fatalf("inline exportReportDirect failed: %+v", rpcErr)
	}
	if out["verified_from_raw"] != true || out["report"] == nil {
		t.Fatalf("expected verified inline report, got %+v", out)
	}
	if _, hasPath := out["path"]; hasPath {
		t.Fatalf("inline export must omit path, got %q", out["path"])
	}
	// reports/ itself must never even be created for an inline export!
	if _, err := os.Stat(reportsRoot); !os.IsNotExist(err) {
		t.Fatalf("inline export must not create reports/ temp directory, stat err=%v", err)
	}
}
