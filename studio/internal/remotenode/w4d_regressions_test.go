package remotenode

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
)

func TestW4D_D504BatchAtomicRollbackAndQueuedState(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()

	// Fail insert of the second batch row at SQL level to verify rollback + dir cleanup.
	if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
		_, err := db.db.Writer.ExecContext(context.Background(), `
			CREATE TRIGGER fail_second_job BEFORE INSERT ON remote_jobs
			WHEN NEW.job_id = 'job-batch-2'
			BEGIN
				SELECT RAISE(ABORT, 'injected batch insert failure');
			END;
		`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	jobsRoot := filepath.Join(stateDir, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	jm := &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)}
	items := []map[string]any{
		{"job_id": "job-batch-1", "action": "resume", "from_run": filepath.Join(stateDir, "r1")},
		{"job_id": "job-batch-2", "action": "resume", "from_run": filepath.Join(stateDir, "r2")},
	}
	_, rpcErr := jm.prepareBatchStandardJobs(context.Background(), jobsRoot, items, nil, false)
	if rpcErr == nil || rpcErr.Code != "operation_failed" {
		t.Fatalf("expected operation_failed from batch rollback, got %+v", rpcErr)
	}
	if exists, err := jm.hasJob("job-batch-1"); err != nil || exists {
		t.Fatalf("job-batch-1 must be rolled back, exists=%v err=%v", exists, err)
	}
	if exists, err := jm.hasJob("job-batch-2"); err != nil || exists {
		t.Fatalf("job-batch-2 must not exist, exists=%v err=%v", exists, err)
	}
	for _, id := range []string{"job-batch-1", "job-batch-2"} {
		if _, err := os.Stat(filepath.Join(jobsRoot, id)); !os.IsNotExist(err) {
			t.Fatalf("job dir %s must be cleaned up, stat err=%v", id, err)
		}
	}

	// Single standard job prepared while exec is busy must start as queued and transition to running.
	jm.mu.Lock()
	jm.running = true
	jm.mu.Unlock()
	prep, rpcErr := jm.prepareSingleStandardJob(
		context.Background(),
		jobsRoot,
		map[string]any{"job_id": "job-queued-std", "action": "resume", "from_run": filepath.Join(stateDir, "r3")},
		nil,
		map[string]struct{}{},
		jm.isExecBusy(),
	)
	if rpcErr != nil {
		t.Fatalf("prepareSingleStandardJob: %+v", rpcErr)
	}
	if prep.record["state"] != "queued" || prep.record["status"] != "queued" || prep.record["queued"] != true {
		t.Fatalf("expected queued standard job record, got %#v", prep.record)
	}
	if err := jm.saveJobRecord(prep.jobID, prep.record); err != nil {
		t.Fatal(err)
	}
	jm.mu.Lock()
	jm.running = false
	jm.mu.Unlock()

	var sawRunningDuringExec bool
	jm.execStandardFn = func(_ context.Context, _ preparedCommandRequest) rt.RunResult {
		cur := jm.readNormalizedJob(prep.jobID)
		sawRunningDuringExec = cur != nil && cur["state"] == "running" && cur["queued"] == false
		return rt.RunResult{ExitCode: 0, Status: "completed"}
	}
	jm.runStandardJob(context.Background(), prep.jobDir, prep.effParams, prep.record)
	if !sawRunningDuringExec {
		t.Fatal("expected queued standard job to transition to state=running, queued=false before execution")
	}
	final := jm.readNormalizedJob(prep.jobID)
	if final == nil || final["state"] != "done" || final["queued"] != false {
		t.Fatalf("unexpected final job record: %#v", final)
	}
}

func TestW4D_D505DrainTimeoutClampAndHasJobError(t *testing.T) {
	maxDur := time.Duration(math.MaxInt64/time.Second) * time.Second
	for _, tc := range []struct {
		name string
		raw  any
		want time.Duration
	}{
		{"huge", json.Number("1e18"), maxDur},
		{"inf", math.Inf(1), maxDur},
		{"nan", math.NaN(), defaultJobDrainTimeout},
		{"negative", json.Number("-5"), defaultJobDrainTimeout},
		{"zero", json.Number("0"), 0},
		{"fractional", json.Number("1.5"), 1500 * time.Millisecond},
	} {
		got := parseDrainTimeout(tc.raw)
		if got < 0 || got != tc.want {
			t.Fatalf("parseDrainTimeout(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Corrupt DB must propagate error from hasJob and fail closed in allocateJobDir.
	corruptState := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptState, AgentDBFileName), []byte("corrupt-sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	jm := &JobManager{stateDir: corruptState, active: make(map[string]*activeJobEntry)}
	if exists, err := jm.hasJob("job-any"); err == nil || exists {
		t.Fatalf("expected DB error from hasJob on corrupt DB, got exists=%v err=%v", exists, err)
	}
	jobsRoot := filepath.Join(corruptState, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, rpcErr := jm.allocateJobDir(jobsRoot, map[string]any{"job_id": "job-any"}, map[string]struct{}{}); rpcErr == nil || rpcErr.Code != "operation_failed" {
		t.Fatalf("expected operation_failed from allocateJobDir on corrupt DB, got %+v", rpcErr)
	}
}

func TestW4D_D506LiveTailTruncationBoundsAndOrdering(t *testing.T) {
	// 1. Truncated JSONL resets offset to 0.
	dir := t.TempDir()
	evPath := filepath.Join(dir, "events.jsonl")
	initial := "{\"seq\":1}\n{\"seq\":2}\n{\"seq\":3}\n"
	if err := os.WriteFile(evPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, off := readJSONLLinesOffset(dir, "events.jsonl", 0)
	if len(rows) != 3 || off != int64(len(initial)) {
		t.Fatalf("initial read = (%d rows, off=%d), want (3, %d)", len(rows), off, len(initial))
	}
	short := "{\"seq\":9}\n"
	if err := os.WriteFile(evPath, []byte(short), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, off = readJSONLLinesOffset(dir, "events.jsonl", off)
	if len(rows) != 1 || off != int64(len(short)) {
		t.Fatalf("post-truncation read = (%d rows, off=%d), want (1, %d)", len(rows), off, len(short))
	}
	if seq, _ := jsonNumberInt(rows[0]["seq"]); seq != 9 {
		t.Fatalf("expected seq=9 after truncation, got %#v", rows[0]["seq"])
	}

	// 2. Coalesce queue stays bounded and preserves run_created.
	var q []queuedLiveEvent
	q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "run_created", payload: map[string]any{"run_path": "/r"}})
	for i := range maxLiveCoalesceQueue + 50 {
		q = appendBoundedLiveEvent(q, queuedLiveEvent{eventType: "memory_sample", payload: map[string]any{"i": i}})
	}
	if len(q) != maxLiveCoalesceQueue {
		t.Fatalf("queue len = %d, want %d", len(q), maxLiveCoalesceQueue)
	}
	if q[0].eventType != "run_created" {
		t.Fatalf("run_created was evicted: first=%s", q[0].eventType)
	}

	// 3. loadInputSelection populates total even after early request_started;
	//    applyRequestFinished deletes t.requests while following score still applies;
	//    last_seq stays monotonic.
	runDir := t.TempDir()
	tailer := newLiveRunTailer(runDir)
	tailer.applyEvents([]map[string]any{
		{
			"seq": int64(5), "phase": "formal", "request_id": "req-1",
			"utc": "2026-12-20T00:00:00Z", "event_type": "request_started",
			"data": map[string]any{"case_id": "c2", "plan_index": int64(1)},
		},
		{
			"seq": int64(3), "phase": "formal", "request_id": "req-1",
			"utc": "2026-12-20T00:00:01Z", "event_type": "content",
			"data": map[string]any{"text": "partial"},
		},
	})
	if tailer.progress["last_seq"] != 5 {
		t.Fatalf("last_seq regressed: got %#v want 5", tailer.progress["last_seq"])
	}
	inputsDoc := map[string]any{
		"documents": map[string]any{
			"bundle": map[string]any{
				"payload": map[string]any{
					"cases": []any{
						map[string]any{"case_id": "c1", "category": "qa", "prompt": "p1", "reference_answer": "a1"},
						map[string]any{"case_id": "c2", "category": "qa", "prompt": "p2", "reference_answer": "a2"},
					},
				},
			},
			"selection": map[string]any{
				"payload": map[string]any{"case_ids": []any{"c1", "c2"}},
			},
		},
	}
	rawInputs, _ := json.Marshal(inputsDoc)
	if err := os.WriteFile(filepath.Join(runDir, "inputs.json"), rawInputs, 0o600); err != nil {
		t.Fatal(err)
	}
	tailer.tryLoadInputs()
	if tailer.progress["total"] != 2 {
		t.Fatalf("expected total=2 after late inputs.json, got %#v", tailer.progress["total"])
	}
	tailer.applyEvents([]map[string]any{
		{
			"seq": int64(6), "phase": "formal", "request_id": "req-1",
			"utc": "2026-12-20T00:00:02Z", "event_type": "request_finished",
			"data": map[string]any{"execution_state": "completed", "content": "done"},
		},
	})
	if len(tailer.requests) != 0 {
		t.Fatalf("expected finished req-1 deleted from t.requests, got %#v", tailer.requests)
	}
	tailer.applyEvents([]map[string]any{
		{
			"seq": int64(7), "phase": "scoring", "request_id": "req-1",
			"event_type": "score",
			"data": map[string]any{"category": "qa", "quality_state": "pass"},
		},
	})
	cases := tailer.progress["cases"].([]map[string]any)
	if len(cases) != 2 || cases[1]["case_id"] != "c2" || cases[1]["quality_state"] != "pass" || cases[1]["prompt"] != "p2" {
		t.Fatalf("unexpected merged/scored cases: %#v", cases)
	}

	// 4. cpuPrevious and rolling sources are capped at maxLiveSources.
	for i := range maxLiveSources + 10 {
		srcName := "proc-" + string(rune('a'+(i%26))) + "-" + jsonScalarKey(i)
		tailer.parseSingleResource(map[string]any{
			"metric_name": "service_cpu_ticks", "capture": "periodic",
			"collector": "test", "source": srcName, "clock_id": "c",
			"unit": "ticks", "semantics": "counter",
			"read_started_ns": int64(1000), "read_finished_ns": int64(2000),
			"value": int64(10),
		})
	}
	if len(tailer.cpuPrevious) > maxLiveSources {
		t.Fatalf("cpuPrevious exceeded cap: %d > %d", len(tailer.cpuPrevious), maxLiveSources)
	}
	var manyPts []map[string]any
	for i := range maxLiveSources + 10 {
		manyPts = append(manyPts, map[string]any{
			"source": map[string]any{
				"metric": "service_rss", "collector": "test", "name": jsonScalarKey(i),
				"clock_id": "c", "unit": "bytes", "semantics": "instant",
			},
		})
	}
	rolled := appendRollingResources(nil, manyPts)
	if len(rolled) != maxLiveSources {
		t.Fatalf("rolling sources len = %d, want %d", len(rolled), maxLiveSources)
	}

	// 5. Early trial_event/memory_sample dropped while tailer == nil must not block later seq=1 after run_created.
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()
	var gotProgress int
	jm := &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		active:   make(map[string]*activeJobEntry),
		onEvent: func(frame remote.ControlV2Frame) {
			if frame.Event == remote.EventJobProgress {
				gotProgress++
			}
		},
	}
	var recMu sync.Mutex
	rec := map[string]any{"job_id": "job-early", "task_id": "job-early", "state": "running", "status": "running"}
	_ = jm.saveJobRecord("job-early", rec)
	emitter, stopLive := jm.startJobLiveTracker(jobLiveTrackerConfig{
		jobID:       "job-early",
		resultsRoot: "",
		seenRunDirs: make(map[string]struct{}),
		record:      rec,
		recordMu:    &recMu,
	})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": int64(5), "event_type": "request_started", "request_id": "r0", "data": map[string]any{"case_id": "c0"}}})
	emitter.Emit("memory_sample", map[string]any{"row": map[string]any{"seq": int64(5), "metric_name": "service_rss", "read_started_ns": int64(1), "read_finished_ns": int64(2), "value": int64(10)}})
	emitter.Emit("run_created", map[string]any{"run_path": filepath.Join(stateDir, "run-1")})
	emitter.Emit("trial_event", map[string]any{"row": map[string]any{"seq": int64(1), "event_type": "request_started", "request_id": "r1", "data": map[string]any{"case_id": "c1"}}})
	stopLive()
	if gotProgress == 0 {
		t.Fatal("expected progress event after run_created + seq=1 trial_event")
	}
	finalDoc := jm.readNormalizedJob("job-early")
	prog, _ := finalDoc["progress"].(map[string]any)
	if seq, _ := jsonNumberInt(prog["last_seq"]); seq != 1 {
		t.Fatalf("expected last_seq=1 after early dropped seq=5, got %#v", prog)
	}
}

func TestW4D_D507DiscoveryOfferMACBindsHubPortAndFraming(t *testing.T) {
	code := "123456"
	nonce := "0123456789abcdef0123456789abcdef"
	caFP := strings.Repeat("ab", 32)
	hubAddrs := []string{"192.168.1.10:48860", "10.0.0.5:48860"}

	offerMAC, err := DiscoveryOfferMAC(code, nonce, caFP, hubAddrs)
	if err != nil {
		t.Fatalf("DiscoveryOfferMAC: %v", err)
	}
	spoofedPort, _ := json.Marshal(map[string]any{
		"magic":     remote.DiscoveryMagic,
		"nonce":     nonce,
		"hub_port":  19999,
		"hub_addrs": hubAddrs,
		"ca_sha256": caFP,
		"mac":       offerMAC,
	})
	if _, ok := parseVerifiedOffer(spoofedPort, code, nonce, "192.168.1.99"); ok {
		t.Fatal("offer with spoofed hub_port must be rejected")
	}

	key := []byte("0123456789abcdef0123456789abcdef")
	m1 := discoveryOfferMACWithKey(key, nonce, caFP, 48860, []string{"a,b"})
	m2 := discoveryOfferMACWithKey(key, nonce, caFP, 48860, []string{"a", "b"})
	if m1 == m2 {
		t.Fatal("length-prefixed MAC must distinguish ['a,b'] from ['a', 'b']")
	}
}

func TestW4D_D512AndD518ReportListExportAndServiceLogs(t *testing.T) {
	stateDir := t.TempDir()
	ref := newAgentDBRef(stateDir)
	defer func() { _ = ref.Close() }()
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
	agent := &Agent{
		creds:    &Credentials{StateDir: stateDir},
		dbRef:    ref,
		receipts: receipts,
		jobs:     &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)},
	}

	// D5-12a: handleReportList skips corrupt studio.json and symlinked subdirs.
	reportsRoot := filepath.Join(stateDir, "reports")
	corruptDir := filepath.Join(reportsRoot, "01-corrupt")
	validDir := filepath.Join(reportsRoot, "02-valid")
	outsideDir := filepath.Join(t.TempDir(), "outside-report")
	for _, d := range []string{corruptDir, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "studio.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDir := writeMinimalSealedRunForExport(t, filepath.Join(stateDir, "jobs", "job-rep", "results"), "20261220T000000Z-rep")
	if _, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           stateDir,
		runPaths:           []string{runDir},
		out:                validDir,
		allowedInputRoots:  []string{stateDir},
		allowedOutputRoots: []string{reportsRoot},
	}); rpcErr != nil {
		t.Fatalf("seed valid report: %+v", rpcErr)
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(outsideDir, "studio.json"), []byte(`{"schema_version":3}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(reportsRoot, "00-symlink")); err != nil {
			t.Fatal(err)
		}
	}
	resAny, rpcErr := agent.handleReportList(json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("handleReportList aborted on bad entry: %+v", rpcErr)
	}
	entries := resAny.(map[string]any)["reports"].([]reportListEntry)
	if len(entries) != 1 || entries[0].Path != filepath.Join(validDir, "studio.json") {
		t.Fatalf("unexpected report list entries: %+v", entries)
	}

	// D5-12b: buildReportExportRequest keeps allowedInputRoots enforced even when fromJobRecords == true.
	extRunDir := writeMinimalSealedRunForExport(t, t.TempDir(), "20261220T000001Z-ext")
	if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
		doc, _ := json.Marshal(map[string]any{
			"job_id":       "job-forged-path",
			"state":        "done",
			"evidence_dir": extRunDir,
		})
		return db.UpsertRemoteJob(context.Background(), "job-forged-path", "done", false, string(doc))
	}); err != nil {
		t.Fatal(err)
	}
	paramsRaw, _ := json.Marshal(map[string]any{"report_id": "job-forged-path"})
	if _, rpcErr := agent.handleReportExport(context.Background(), paramsRaw); rpcErr == nil || rpcErr.Message != "run_path_outside_allowed_roots" {
		t.Fatalf("expected run_path_outside_allowed_roots for forged job record, got %+v", rpcErr)
	}

	// D5-18: handleServiceLogs redacts secrets and rejects symlink / out-of-root log paths.
	svcDir := filepath.Join(stateDir, servicesDirName, "svc-logs")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(svcDir, "engine.log")
	if err := os.WriteFile(logPath, []byte("start\nAuthorization: Bearer topsecret123456\n--api-key sk-live-1234567890\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := receipts.UpsertService(ServiceRecord{ServiceID: "svc-logs", Status: "running", LogPath: logPath}); err != nil {
		t.Fatal(err)
	}
	logRes, rpcErr := agent.handleServiceLogs(json.RawMessage(`{"service_id":"svc-logs"}`))
	if rpcErr != nil {
		t.Fatalf("handleServiceLogs: %+v", rpcErr)
	}
	gotLogs := logRes.(map[string]any)["logs"].(string)
	if strings.Contains(gotLogs, "topsecret123456") || strings.Contains(gotLogs, "sk-live-1234567890") {
		t.Fatalf("handleServiceLogs leaked secrets: %q", gotLogs)
	}

	outsideSecret := filepath.Join(stateDir, "client-key.pem")
	if err := os.WriteFile(outsideSecret, []byte("SECRET_KEY_MATERIAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := receipts.UpsertService(ServiceRecord{ServiceID: "svc-outside", Status: "running", LogPath: outsideSecret}); err != nil {
		t.Fatal(err)
	}
	if _, rpcErr := agent.handleServiceLogs(json.RawMessage(`{"service_id":"svc-outside"}`)); rpcErr == nil || rpcErr.Message != "log_path_outside_allowed_roots" {
		t.Fatalf("expected log_path_outside_allowed_roots, got %+v", rpcErr)
	}
	if runtime.GOOS != "windows" {
		symLog := filepath.Join(svcDir, "sym.log")
		if err := os.Symlink(outsideSecret, symLog); err != nil {
			t.Fatal(err)
		}
		if err := receipts.UpsertService(ServiceRecord{ServiceID: "svc-sym", Status: "running", LogPath: symLog}); err != nil {
			t.Fatal(err)
		}
		if _, rpcErr := agent.handleServiceLogs(json.RawMessage(`{"service_id":"svc-sym"}`)); rpcErr == nil {
			t.Fatal("expected symlinked LogPath to be rejected")
		}
	}
}
