package remotenode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropAssetOpsSerializedWithJobAndServiceStarts(t *testing.T) {
	t.Parallel()
	hub := startTestHub(t)
	stateDir := t.TempDir()
	_ = pairTestNode(t, hub, stateDir)
	wiredAgent, err := NewAgent(AgentOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer func() { _ = wiredAgent.Close() }()
	if wiredAgent.services.assetOpMu != &wiredAgent.assetOpMu ||
		wiredAgent.jobs.assetOpMu != &wiredAgent.assetOpMu ||
		wiredAgent.downloads.assetOpMu != &wiredAgent.assetOpMu {
		t.Fatal("NewAgent did not wire shared assetOpMu across services, jobs, and downloads")
	}

	wsDir := filepath.Join(stateDir, "workspace")
	if err := os.MkdirAll(filepath.Join(wsDir, "engines"), 0o700); err != nil {
		t.Fatalf("mkdir engines: %v", err)
	}
	if err := setConfigKVJSON(wiredAgent.dbRef, stateDir, kvKeyWorkspace, map[string]any{"path": wsDir, "previous": []string{}}); err != nil {
		t.Fatalf("setConfigKVJSON: %v", err)
	}

	rapid.Check(t, func(r *rapid.T) {
		nOps := rapid.IntRange(4, 12).Draw(r, "nOps")
		var readers atomic.Int32
		var writers atomic.Int32
		var overlapViolation atomic.Bool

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
					_, _ = wiredAgent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false)
				case 1:
					_, _ = wiredAgent.handleAssetOrWorkspaceClean(json.RawMessage(`{"target":"/nonexistent/outside"}`), true)
				case 2:
					wiredAgent.downloads.assetOpMu.Lock()
					_, _, _ = deleteManagedEngineDir(filepath.Join(wsDir, "engines", "nonexistent-old"), wsDir)
					wiredAgent.downloads.assetOpMu.Unlock()
				case 3:
					_, _ = wiredAgent.jobs.Start(ctx, map[string]any{"action": "start"})
				case 4:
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
		root := filepath.Join(baseDir, fmt.Sprintf("clean-%d", seq))
		stateDir := filepath.Join(root, "state")
		if err := os.MkdirAll(filepath.Join(stateDir, jobsDirName), 0o700); err != nil {
			r.Fatalf("mkdir jobs: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(stateDir, "reports"), 0o700); err != nil {
			r.Fatalf("mkdir reports: %v", err)
		}
		ref := &agentDBRef{stateDir: stateDir}
		defer func() { _ = ref.Close() }()

		nJobs := rapid.IntRange(1, 8).Draw(r, "nJobs")
		activeSet := map[string]bool{}
		finishedSet := map[string]bool{}
		var rows []remoteJobRow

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

			for _, sub := range []string{
				filepath.Join(stateDir, jobsDirName, jobID, "results"),
				filepath.Join(stateDir, jobsDirName, jobID, "ops"),
				filepath.Join(stateDir, "reports", "report-"+jobID),
			} {
				if err := os.MkdirAll(sub, 0o700); err != nil {
					r.Fatalf("mkdir %s: %v", sub, err)
				}
				if err := os.WriteFile(filepath.Join(sub, "artifact.txt"), []byte("data"), 0o600); err != nil {
					r.Fatalf("write artifact: %v", err)
				}
			}

			rawBytes, _ := json.Marshal(doc)
			rows = append(rows, remoteJobRow{JobID: jobID, State: normState, JobJSON: string(rawBytes)})
		}

		badID := rapid.SampledFrom([]string{"../escape", "..", ".", "a/b", "bad\\id", ""}).Draw(r, "badID")
		rows = append(rows, remoteJobRow{JobID: badID, State: "done", JobJSON: `{"job_id":"bad","state":"done"}`})
		canaryDir := filepath.Join(stateDir, "escape", "results")
		if err := os.MkdirAll(canaryDir, 0o700); err != nil {
			r.Fatalf("mkdir canary: %v", err)
		}
		canaryFile := filepath.Join(canaryDir, "keep.txt")
		if err := os.WriteFile(canaryFile, []byte("keep"), 0o600); err != nil {
			r.Fatalf("write canary: %v", err)
		}

		if err := withAgentDBCtx(ref, stateDir, true, func(ctx context.Context, db *agentDB) error {
			return db.UpsertRemoteJobsBatch(ctx, rows)
		}); err != nil {
			r.Fatalf("UpsertRemoteJobsBatch: %v", err)
		}

		receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: ref})
		agent := &Agent{
			creds:    &Credentials{StateDir: stateDir},
			dbRef:    ref,
			receipts: receipts,
			jobs:     &JobManager{stateDir: stateDir, dbRef: ref, active: make(map[string]*activeJobEntry)},
		}

		if len(activeSet) > 0 {
			if _, rpcErr := agent.handleAssetOrWorkspaceClean(json.RawMessage(`{}`), false); rpcErr == nil || rpcErr.Code != "run_active" {
				r.Fatalf("handleAssetOrWorkspaceClean with active jobs = %+v, want run_active", rpcErr)
			}
			for jobID := range activeSet {
				if !isExistingDir(filepath.Join(stateDir, jobsDirName, jobID, "results")) {
					r.Fatalf("active job %q results deleted when run_active", jobID)
				}
			}
		}

		_, cleanErr := catchRPC(func() any { return agent.cleanManagedStateAndWorkspacesLocked() })
		if cleanErr != nil {
			r.Fatalf("cleanManagedStateAndWorkspacesLocked failed: %+v", cleanErr)
		}

		for jobID := range activeSet {
			for _, keepDir := range []string{
				filepath.Join(stateDir, jobsDirName, jobID, "results"),
				filepath.Join(stateDir, jobsDirName, jobID, "ops"),
				filepath.Join(stateDir, "reports", "report-"+jobID),
			} {
				if !isExistingDir(keepDir) {
					r.Fatalf("active job %q directory %q was deleted", jobID, keepDir)
				}
			}
		}

		for jobID := range finishedSet {
			for _, goneDir := range []string{
				filepath.Join(stateDir, jobsDirName, jobID, "results"),
				filepath.Join(stateDir, jobsDirName, jobID, "ops"),
				filepath.Join(stateDir, "reports", "report-"+jobID),
			} {
				if _, err := os.Stat(goneDir); !os.IsNotExist(err) {
					r.Fatalf("finished job %q directory %q was NOT cleaned (err=%v)", jobID, goneDir, err)
				}
			}
		}

		if !isPlainRegularFile(canaryFile) {
			r.Fatalf("invalid/traversal job_id %q deleted canary file %q", badID, canaryFile)
		}
	})
}
