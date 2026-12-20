package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/store"
	"pgregory.net/rapid"
)

// TestPropAssetOpsSerializedWithJobAndServiceStarts covers INF-696-studio-remotenode-03:
// NewAgent wires a shared assetOpMu across ServiceManager, JobManager, and DownloadManager;
// exclusive asset/workspace/replaced-engine cleanup operations never overlap with JobManager.Start
// or ServiceManager.Start RLock holders and complete without deadlock or races under -race.
func TestPropAssetOpsSerializedWithJobAndServiceStarts(t *testing.T) {
	t.Parallel()
	// 1. Verify NewAgent wires the exact shared assetOpMu pointer across all managers.
	h := startPairedHubHarness(t)
	wiredAgent, err := NewAgent(AgentOptions{StateDir: h.stateDir})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer func() { _ = wiredAgent.Close() }()
	if wiredAgent.services.assetOpMu != &wiredAgent.assetOpMu ||
		wiredAgent.jobs.assetOpMu != &wiredAgent.assetOpMu ||
		wiredAgent.downloads.assetOpMu != &wiredAgent.assetOpMu {
		t.Fatal("NewAgent did not wire shared assetOpMu across services, jobs, and downloads")
	}

	// 2. Interleaved concurrency & mutual-exclusion check across rapid draws (bounded iterations for fast -short/-race).
	stateDir := h.stateDir
	wsDir := filepath.Join(stateDir, "workspace")
	if err := os.MkdirAll(filepath.Join(wsDir, "engines"), 0o700); err != nil {
		t.Fatalf("mkdir engines: %v", err)
	}
	if rpcErr := saveWorkspaceConfigWithRef(wiredAgent.dbRef, stateDir, wsDir); rpcErr != nil {
		t.Fatalf("saveWorkspaceConfigWithRef: %+v", rpcErr)
	}

	rapid.Check(t, func(r *rapid.T) {
		nOps := rapid.IntRange(4, 12).Draw(r, "nOps")
		var readers atomic.Int32
		var writers atomic.Int32
		var overlapViolation atomic.Bool

		// Probe helper asserting no reader overlaps a writer on assetOpMu.
		probeRead := func() {
			wiredAgent.assetOpMu.RLock()
			if writers.Load() != 0 {
				overlapViolation.Store(true)
			}
			readers.Add(1)
			readers.Add(-1)
			wiredAgent.assetOpMu.RUnlock()
		}
		probeWrite := func() {
			wiredAgent.assetOpMu.Lock()
			if readers.Load() != 0 || writers.Add(1) != 1 {
				overlapViolation.Store(true)
			}
			writers.Add(-1)
			wiredAgent.assetOpMu.Unlock()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for i := range nOps {
			kind := rapid.IntRange(0, 6).Draw(r, fmt.Sprintf("op_%d", i))
			wg.Add(1)
			go func(opKind int) {
				defer wg.Done()
				switch opKind {
				case 0:
					_, _ = wiredAgent.handleWorkspaceClean(json.RawMessage(`{}`))
				case 1:
					_, _ = wiredAgent.handleAssetDelete(json.RawMessage(`{"target":"/nonexistent/outside"}`))
				case 2:
					_ = wiredAgent.downloads.cleanupReplacedEngine(filepath.Join(wsDir, "engines", "nonexistent-old"), filepath.Join(wsDir, "engines", "new"))
				case 3:
					// Fast-failing JobManager.Start acquires assetOpMu.RLock.
					_, _ = wiredAgent.jobs.Start(ctx, map[string]any{"action": "start"})
				case 4:
					// Fast-failing ServiceManager.Start acquires assetOpMu.RLock.
					_, _ = wiredAgent.services.Start(ctx, map[string]any{"plan": map[string]any{}})
				case 5:
					probeRead()
				default:
					probeWrite()
				}
			}(kind)
		}
		wg.Wait()
		if overlapViolation.Load() {
			r.Fatal("detected concurrent overlap between exclusive assetOpMu writer and reader")
		}
	})
}

// TestPropCleanupBlocksSymlinkAncestorsAndCorruptOwnerDB covers INF-696-studio-remotenode-04:
// checkCleanupTargetAncestors rejects out-of-root targets and symlink ancestors,
// listFinishedJobIDsWithRef refuses symlinked jobsDir, handleManagedWorkspaceCleanLocked blocks symlink escapes,
// and activeWorkspaceOwnerLogs fails closed with RPCError on symlink, directory, or corrupt workspace.db.
func TestPropCleanupBlocksSymlinkAncestorsAndCorruptOwnerDB(t *testing.T) {
	t.Parallel()
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		root := filepath.Join(baseDir, fmt.Sprintf("case-%d", seq))
		stateDir := filepath.Join(root, "state")
		wsDir := filepath.Join(root, "ws")
		outsideDir := filepath.Join(root, "outside")
		for _, d := range []string{stateDir, wsDir, outsideDir} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				r.Fatalf("mkdir %s: %v", d, err)
			}
		}

		// 1. checkCleanupTargetAncestors across inside-stateDir, inside-ws, outside, and symlink-ancestor targets.
		subName := rapid.StringMatching(`[a-z]{3,8}`).Draw(r, "subName")
		leafName := rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(r, "leafName")

		insideState := filepath.Join(stateDir, subName, leafName)
		insideWS := filepath.Join(wsDir, subName, leafName)
		outsidePath := filepath.Join(outsideDir, subName, leafName)

		if err := checkCleanupTargetAncestors(insideState, stateDir, []string{wsDir}); err != nil {
			r.Fatalf("clean stateDir target %q rejected: %+v", insideState, err)
		}
		if err := checkCleanupTargetAncestors(insideWS, stateDir, []string{wsDir}); err != nil {
			r.Fatalf("clean ws target %q rejected: %+v", insideWS, err)
		}
		if err := checkCleanupTargetAncestors(outsidePath, stateDir, []string{wsDir}); err == nil || err.Message != "workspace_cleanup_invalid_root" {
			r.Fatalf("outside target %q got err=%+v, want workspace_cleanup_invalid_root", outsidePath, err)
		}

		if runtime.GOOS != "windows" {
			// Symlink ancestor inside stateDir or wsDir MUST be rejected.
			symParent := filepath.Join(wsDir, "sym-"+subName)
			if err := os.Symlink(outsideDir, symParent); err != nil {
				r.Fatalf("symlink ancestor: %v", err)
			}
			symTarget := filepath.Join(symParent, leafName)
			if err := checkCleanupTargetAncestors(symTarget, stateDir, []string{wsDir}); err == nil || err.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("symlink ancestor target %q got err=%+v, want workspace_cleanup_symlink_refused", symTarget, err)
			}

			// Symlinked jobsDir MUST be refused by listFinishedJobIDsWithRef and handleManagedWorkspaceCleanLocked.
			jobsSym := filepath.Join(stateDir, jobsDirName)
			if err := os.Symlink(outsideDir, jobsSym); err != nil {
				r.Fatalf("symlink jobsDir: %v", err)
			}
			if _, rpcErr := listFinishedJobIDsWithRef(nil, stateDir); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("listFinishedJobIDsWithRef on symlink jobsDir = %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
			agent := &Agent{creds: &Credentials{StateDir: stateDir}}
			if _, rpcErr := agent.handleManagedWorkspaceCleanLocked(); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("handleManagedWorkspaceCleanLocked on symlink jobsDir = %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
		}

		// 2. activeWorkspaceOwnerLogs across workspace.db states: absent, valid, symlink, directory, corrupt bytes.
		dbState := rapid.IntRange(0, 4).Draw(r, "dbState")
		if dbState == 2 && runtime.GOOS == "windows" {
			dbState = 4
		}
		dbPath := filepath.Join(wsDir, store.WorkspaceDBFileName)
		logsDir := filepath.Join(wsDir, "logs")
		if err := os.MkdirAll(logsDir, 0o700); err != nil {
			r.Fatalf("mkdir logs: %v", err)
		}
		activeLogName := fmt.Sprintf("engine-%d.log", seq)
		activeLogPath := filepath.Join(logsDir, activeLogName)
		if err := os.WriteFile(activeLogPath, []byte("live engine log"), 0o600); err != nil {
			r.Fatalf("write active log: %v", err)
		}

		switch dbState {
		case 0:
			// absent workspace.db -> succeeds with empty active owner map.
			logs, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil)
			if rpcErr != nil || len(logs) != 0 {
				r.Fatalf("absent workspace.db got logs=%v err=%+v, want empty nil", logs, rpcErr)
			}
		case 1:
			// valid workspace.db with an active service owner row -> preserves activeLogName.
			wdb, err := store.OpenWorkspaceDB(wsDir, store.OpenOptions{RootDir: wsDir, AllowDeleteFallback: true})
			if err != nil {
				r.Fatalf("OpenWorkspaceDB: %v", err)
			}
			ownerRaw, _ := json.Marshal(workspaceOwnerReceipt{PID: 0, StartTicks: 0, LogFile: activeLogName})
			if err := wdb.UpsertServiceOwner(context.Background(), store.ServiceOwnerRow{
				ServiceID: "svc-owner-1",
				IsPrimary: true,
				OwnerJSON: string(ownerRaw),
			}); err != nil {
				_ = wdb.Close()
				r.Fatalf("UpsertServiceOwner: %v", err)
			}
			_ = wdb.Close()
			logs, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil)
			if rpcErr != nil {
				r.Fatalf("valid workspace.db failed: %+v", rpcErr)
			}
			if _, kept := logs[activeLogName]; !kept {
				r.Fatalf("valid workspace.db missed active log %q: %v", activeLogName, logs)
			}
		case 2:
			// symlink workspace.db -> fails closed with workspace_cleanup_symlink_refused.
			if err := os.Symlink(filepath.Join(outsideDir, "fake.db"), dbPath); err != nil {
				r.Fatalf("symlink workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				r.Fatalf("symlink workspace.db got %+v, want workspace_cleanup_symlink_refused", rpcErr)
			}
		case 3:
			// directory at workspace.db -> fails closed with workspace_db_not_regular.
			if err := os.MkdirAll(dbPath, 0o700); err != nil {
				r.Fatalf("mkdir workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Message != "workspace_db_not_regular" {
				r.Fatalf("directory workspace.db got %+v, want workspace_db_not_regular", rpcErr)
			}
		default:
			// corrupt bytes in workspace.db -> fails closed with operation_failed.
			if err := os.WriteFile(dbPath, []byte("corrupt-sqlite-bytes-!@#$"), 0o600); err != nil {
				r.Fatalf("write corrupt workspace.db: %v", err)
			}
			if _, rpcErr := activeWorkspaceOwnerLogs(wsDir, nil); rpcErr == nil || rpcErr.Code != "operation_failed" {
				r.Fatalf("corrupt workspace.db got %+v, want operation_failed", rpcErr)
			}
		}
	})
}

// TestPropRemoteCleanupNeverTargetsActiveJobsOrInvalidJobIDs covers INF-SBE-19607ef3-02:
// NO job for which isActiveJobState(state) is true ever appears in listFinishedJobIDsWithRef or
// listFinishedJobCleanupTargets; every finished job with a valid ID emits exactly results, ops, and
// report-<id> paths; any invalid/traversal job_id or symlinked jobs/ directory fails closed with invalid_params.
func TestPropRemoteCleanupNeverTargetsActiveJobsOrInvalidJobIDs(t *testing.T) {
	t.Parallel()
	statePool := []string{
		"queued", "starting", "running",
		"done", "completed", "failed", "cancelled",
		"preparing", "cancelling", "finished", "error", "blocked", "interrupted",
	}
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		stateDir := filepath.Join(baseDir, fmt.Sprintf("clean-%d", seq))
		if err := os.MkdirAll(filepath.Join(stateDir, jobsDirName), 0o700); err != nil {
			r.Fatalf("mkdir jobs: %v", err)
		}
		ref := newAgentDBRef(stateDir)
		defer func() { _ = ref.Close() }()

		nJobs := rapid.IntRange(1, 8).Draw(r, "nJobs")
		activeSet := map[string]bool{}
		finishedSet := map[string]bool{}
		useDB := rapid.Bool().Draw(r, "useDB")

		for i := range nJobs {
			jobID := fmt.Sprintf("job-%d-%d", seq, i)
			rawState := rapid.SampledFrom(statePool).Draw(r, fmt.Sprintf("state_%d", i))
			doc := map[string]any{"job_id": jobID, "task_id": jobID, "state": rawState, "status": rawState}
			normState := normalizedJobState(doc)
			wantActive := normState == "running" || normState == "starting" || normState == "queued"
			if isActiveJobState(normState) != wantActive {
				r.Fatalf("isActiveJobState(%q) = %v, want %v", normState, isActiveJobState(normState), wantActive)
			}
			if wantActive {
				activeSet[jobID] = true
			} else {
				finishedSet[jobID] = true
			}

			rawBytes, _ := json.Marshal(doc)
			if useDB {
				if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
					return db.UpsertRemoteJob(context.Background(), jobID, normState, false, string(rawBytes))
				}); err != nil {
					r.Fatalf("UpsertRemoteJob: %v", err)
				}
			} else {
				jDir := filepath.Join(stateDir, jobsDirName, jobID)
				if err := os.MkdirAll(jDir, 0o700); err != nil {
					r.Fatalf("mkdir jobDir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(jDir, jobFileName), rawBytes, 0o600); err != nil {
					r.Fatalf("write job.json: %v", err)
				}
			}
		}

		ids, rpcErr := listFinishedJobIDsWithRef(ref, stateDir)
		if rpcErr != nil {
			r.Fatalf("listFinishedJobIDsWithRef failed: %+v", rpcErr)
		}
		for _, id := range ids {
			if activeSet[id] {
				r.Fatalf("active job %q leaked into finished job IDs", id)
			}
			if !finishedSet[id] {
				r.Fatalf("unexpected job %q in finished job IDs", id)
			}
		}
		if len(ids) != len(finishedSet) {
			r.Fatalf("finished job count = %d, want %d (got=%v)", len(ids), len(finishedSet), ids)
		}

		targets, rpcErr := listFinishedJobCleanupTargetsWithRef(ref, stateDir)
		if rpcErr != nil {
			r.Fatalf("listFinishedJobCleanupTargetsWithRef failed: %+v", rpcErr)
		}
		if len(targets) != len(finishedSet)*3 {
			r.Fatalf("cleanup target count = %d, want %d", len(targets), len(finishedSet)*3)
		}
		for jobID := range finishedSet {
			wantPaths := []string{
				filepath.Join(stateDir, jobsDirName, jobID, "results"),
				filepath.Join(stateDir, jobsDirName, jobID, "ops"),
				filepath.Join(stateDir, "reports", "report-"+jobID),
			}
			for _, wp := range wantPaths {
				if !slices.Contains(targets, wp) {
					r.Fatalf("missing expected cleanup target %q for finished job %q", wp, jobID)
				}
			}
		}
		for jobID := range activeSet {
			for _, tgt := range targets {
				if strings.Contains(tgt, jobID) {
					r.Fatalf("active job %q appeared in cleanup target %q", jobID, tgt)
				}
			}
		}

		// Inject an invalid/traversal job_id into DB -> MUST fail closed with invalid_params.
		badID := rapid.SampledFrom([]string{"../escape", "..", ".", "a/b", "bad\\id", ""}).Draw(r, "badID")
		if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
			return db.UpsertRemoteJob(context.Background(), badID, "done", false, `{"job_id":"bad","state":"done"}`)
		}); err != nil {
			r.Fatalf("insert badID: %v", err)
		}
		if _, err := listFinishedJobIDsWithRef(ref, stateDir); err == nil || err.Code != "invalid_params" {
			r.Fatalf("invalid job_id %q got err=%+v, want invalid_params", badID, err)
		}
		if _, err := listFinishedJobCleanupTargetsWithRef(ref, stateDir); err == nil || err.Code != "invalid_params" {
			r.Fatalf("listFinishedJobCleanupTargetsWithRef on invalid job_id %q got err=%+v, want invalid_params", badID, err)
		}
	})
}

// TestPropReportAndServiceLogConfinementSymlinkAndRedaction covers INF-696-studio-remotenode-08:
// buildReportExportRequest always populates allowedInputRoots=[stateDir, currentWS] even when fromJobRecords==true;
// handleReportList rejects symlink reportsRoot and skips corrupt/symlink entries while returning all valid reports;
// handleServiceLogs and readLogTail enforce root confinement, reject symlinks/dirs, and redact embedded secrets.
func TestPropReportAndServiceLogConfinementSymlinkAndRedaction(t *testing.T) {
	t.Parallel()
	// Pre-render one valid studio.json once so rapid draws copy it instantaneously.
	seedDir := t.TempDir()
	seedRun := writeMinimalSealedRunForExport(t, filepath.Join(seedDir, "runs"), "20261220T000020Z-seed")
	seedReportDir := filepath.Join(seedDir, "report-seed")
	if _, rpcErr := exportReportDirect(context.Background(), reportExportRequest{
		stateDir:           seedDir,
		runPaths:           []string{seedRun},
		out:                seedReportDir,
		allowedInputRoots:  []string{seedDir},
		allowedOutputRoots: []string{seedDir},
	}); rpcErr != nil {
		t.Fatalf("seed studio.json: %+v", rpcErr)
	}
	validStudioJSON, err := os.ReadFile(filepath.Join(seedReportDir, "studio.json"))
	if err != nil {
		t.Fatalf("read seed studio.json: %v", err)
	}

	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(r *rapid.T) {
		seq++
		root := filepath.Join(baseDir, fmt.Sprintf("rep-%d", seq))
		stateDir := filepath.Join(root, "state")
		wsDir := filepath.Join(root, "ws")
		outsideDir := filepath.Join(root, "outside")
		for _, d := range []string{
			filepath.Join(stateDir, "reports"),
			filepath.Join(stateDir, servicesDirName),
			filepath.Join(wsDir, "logs"),
			outsideDir,
		} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				r.Fatalf("mkdir %s: %v", d, err)
			}
		}

		ref := newAgentDBRef(stateDir)
		defer func() { _ = ref.Close() }()
		if rpcErr := saveWorkspaceConfigWithRef(ref, stateDir, wsDir); rpcErr != nil {
			r.Fatalf("saveWorkspaceConfigWithRef: %+v", rpcErr)
		}
		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: receipts,
			jobs:     &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)},
		}

		// 1. buildReportExportRequest ALWAYS populates allowedInputRoots=[stateDir, currentWS], including when fromJobRecords==true.
		jobID := fmt.Sprintf("job-exp-%d", seq)
		fakeRun := filepath.Join(outsideDir, "forged-run")
		if err := os.MkdirAll(fakeRun, 0o700); err != nil {
			r.Fatalf("mkdir fakeRun: %v", err)
		}
		if err := os.WriteFile(filepath.Join(fakeRun, "inputs.json"), []byte(`{}`), 0o600); err != nil {
			r.Fatalf("write inputs.json: %v", err)
		}
		jobDoc, _ := json.Marshal(map[string]any{"job_id": jobID, "state": "done", "evidence_dir": fakeRun})
		if err := withAgentDB(ref, stateDir, true, func(db *agentDB) error {
			return db.UpsertRemoteJob(context.Background(), jobID, "done", false, string(jobDoc))
		}); err != nil {
			r.Fatalf("UpsertRemoteJob: %v", err)
		}
		req, rpcErr := agent.buildReportExportRequest(map[string]any{"report_id": jobID})
		if rpcErr != nil {
			r.Fatalf("buildReportExportRequest: %+v", rpcErr)
		}
		if !req.fromJobRecords {
			r.Fatal("expected fromJobRecords == true when resolving via job record")
		}
		if len(req.allowedInputRoots) != 2 || req.allowedInputRoots[0] != stateDir || req.allowedInputRoots[1] != wsDir {
			r.Fatalf("allowedInputRoots = %v, want [%q, %q]", req.allowedInputRoots, stateDir, wsDir)
		}

		// 2. handleReportList skips corrupt JSON, symlink subdirs, and symlink studio.json, returning exact valid reports.
		nEntries := rapid.IntRange(1, 6).Draw(r, "nEntries")
		var wantValidPaths []string
		reportsRoot := filepath.Join(stateDir, "reports")
		for i := range nEntries {
			kind := rapid.IntRange(0, 3).Draw(r, fmt.Sprintf("repKind_%d", i))
			if runtime.GOOS == "windows" && kind >= 2 {
				kind = 1
			}
			subDir := filepath.Join(reportsRoot, fmt.Sprintf("r-%02d", i))
			switch kind {
			case 0:
				// Valid report.
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir valid report: %v", err)
				}
				marker := filepath.Join(subDir, "studio.json")
				if err := os.WriteFile(marker, validStudioJSON, 0o600); err != nil {
					r.Fatalf("write studio.json: %v", err)
				}
				wantValidPaths = append(wantValidPaths, marker)
			case 1:
				// Corrupt JSON report.
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir corrupt report: %v", err)
				}
				if err := os.WriteFile(filepath.Join(subDir, "studio.json"), []byte("{corrupt"), 0o600); err != nil {
					r.Fatalf("write corrupt studio.json: %v", err)
				}
			case 2:
				// Symlink report subdir pointing outside.
				extRep := filepath.Join(outsideDir, fmt.Sprintf("ext-rep-%d", i))
				_ = os.MkdirAll(extRep, 0o700)
				_ = os.WriteFile(filepath.Join(extRep, "studio.json"), validStudioJSON, 0o600)
				if err := os.Symlink(extRep, subDir); err != nil {
					r.Fatalf("symlink report subdir: %v", err)
				}
			default:
				// Real subdir with symlink studio.json pointing outside.
				if err := os.MkdirAll(subDir, 0o700); err != nil {
					r.Fatalf("mkdir sym-marker report: %v", err)
				}
				extFile := filepath.Join(outsideDir, fmt.Sprintf("ext-studio-%d.json", i))
				_ = os.WriteFile(extFile, validStudioJSON, 0o600)
				if err := os.Symlink(extFile, filepath.Join(subDir, "studio.json")); err != nil {
					r.Fatalf("symlink studio.json: %v", err)
				}
			}
		}

		listAny, listErr := agent.handleReportList(json.RawMessage(`{}`))
		if listErr != nil {
			r.Fatalf("handleReportList failed on mixed valid/corrupt/symlink entries: %+v", listErr)
		}
		gotEntries := listAny.(map[string]any)["reports"].([]reportListEntry)
		gotPaths := make([]string, len(gotEntries))
		for i, e := range gotEntries {
			gotPaths[i] = e.Path
		}
		if !slices.Equal(gotPaths, wantValidPaths) {
			r.Fatalf("handleReportList paths = %v, want %v", gotPaths, wantValidPaths)
		}

		// Symlinked reportsRoot itself MUST fail closed.
		if runtime.GOOS != "windows" {
			symState := filepath.Join(root, "sym-state")
			_ = os.MkdirAll(symState, 0o700)
			if err := os.Symlink(outsideDir, filepath.Join(symState, "reports")); err != nil {
				r.Fatalf("symlink reportsRoot: %v", err)
			}
			symAgent := &Agent{creds: &Credentials{StateDir: symState}}
			if _, rpcErr := symAgent.handleReportList(json.RawMessage(`{}`)); rpcErr == nil {
				r.Fatal("handleReportList accepted symlinked reportsRoot")
			}
		}

		// 3. handleServiceLogs & readLogTail: confinement, symlink/dir rejection, and secret redaction.
		skTok := "sk-" + rapid.StringMatching(`[A-Za-z0-9]{12,20}`).Draw(r, "skTok")
		hfTok := "hf_" + rapid.StringMatching(`[A-Za-z0-9]{12,20}`).Draw(r, "hfTok")
		bearerTok := rapid.StringMatching(`[A-Za-z0-9]{14,22}`).Draw(r, "bearerTok")

		svcID := fmt.Sprintf("svc-%d", seq)
		var allowedLogPath string
		if rapid.Bool().Draw(r, "inWSLogs") {
			allowedLogPath = filepath.Join(wsDir, "logs", "engine-live.log")
		} else {
			svcDir := filepath.Join(stateDir, servicesDirName, svcID)
			_ = os.MkdirAll(svcDir, 0o700)
			allowedLogPath = filepath.Join(svcDir, "engine.log")
		}
		logPayload := fmt.Sprintf("boot ok\nAuthorization: Bearer %s\nkey=%s token=%s\nready\n", bearerTok, skTok, hfTok)
		if err := os.WriteFile(allowedLogPath, []byte(logPayload), 0o600); err != nil {
			r.Fatalf("write allowed log: %v", err)
		}
		if err := receipts.UpsertService(ServiceRecord{ServiceID: svcID, Status: "running", LogPath: allowedLogPath}); err != nil {
			r.Fatalf("UpsertService(allowed): %v", err)
		}
		logParams, _ := json.Marshal(map[string]any{"service_id": svcID})
		logRes, logErr := agent.handleServiceLogs(logParams)
		if logErr != nil {
			r.Fatalf("handleServiceLogs(allowed) failed: %+v", logErr)
		}
		returnedLogs := logRes.(map[string]any)["logs"].(string)
		for _, secret := range []string{skTok, hfTok, bearerTok} {
			if strings.Contains(returnedLogs, secret) {
				r.Fatalf("handleServiceLogs leaked secret %q in %q", secret, returnedLogs)
			}
		}
		if !strings.Contains(returnedLogs, "boot ok") || !strings.Contains(returnedLogs, "ready") {
			r.Fatalf("handleServiceLogs dropped non-secret log content: %q", returnedLogs)
		}

		// Out-of-root log path MUST be rejected.
		outFile := filepath.Join(outsideDir, "secret.log")
		_ = os.WriteFile(outFile, []byte("TOP_SECRET"), 0o600)
		outSvc := fmt.Sprintf("svc-out-%d", seq)
		_ = receipts.UpsertService(ServiceRecord{ServiceID: outSvc, Status: "running", LogPath: outFile})
		outParams, _ := json.Marshal(map[string]any{"service_id": outSvc})
		if _, rpcErr := agent.handleServiceLogs(outParams); rpcErr == nil || rpcErr.Message != "log_path_outside_allowed_roots" {
			r.Fatalf("out-of-root LogPath got %+v, want log_path_outside_allowed_roots", rpcErr)
		}

		// Directory log path MUST be rejected by readLogTail and handleServiceLogs.
		dirLogPath := filepath.Join(wsDir, "logs", "dir-not-file")
		_ = os.MkdirAll(dirLogPath, 0o700)
		if _, err := readLogTail(dirLogPath, 1024); err == nil {
			r.Fatal("readLogTail accepted directory path")
		}
		dirSvc := fmt.Sprintf("svc-dir-%d", seq)
		_ = receipts.UpsertService(ServiceRecord{ServiceID: dirSvc, Status: "running", LogPath: dirLogPath})
		dirParams, _ := json.Marshal(map[string]any{"service_id": dirSvc})
		if _, rpcErr := agent.handleServiceLogs(dirParams); rpcErr == nil {
			r.Fatal("handleServiceLogs accepted directory LogPath")
		}

		// Symlink log path MUST be rejected by readLogTail and handleServiceLogs.
		if runtime.GOOS != "windows" {
			symLogPath := filepath.Join(wsDir, "logs", "sym-engine.log")
			if err := os.Symlink(outFile, symLogPath); err != nil {
				r.Fatalf("symlink log: %v", err)
			}
			if _, err := readLogTail(symLogPath, 1024); err == nil {
				r.Fatal("readLogTail accepted symlink path")
			}
			symSvc := fmt.Sprintf("svc-sym-%d", seq)
			_ = receipts.UpsertService(ServiceRecord{ServiceID: symSvc, Status: "running", LogPath: symLogPath})
			symParams, _ := json.Marshal(map[string]any{"service_id": symSvc})
			if _, rpcErr := agent.handleServiceLogs(symParams); rpcErr == nil {
				r.Fatal("handleServiceLogs accepted symlink LogPath")
			}
		}
	})
}
