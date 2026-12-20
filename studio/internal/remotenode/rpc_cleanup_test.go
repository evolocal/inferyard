package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func writeRemoteTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func newTestCleanupAgent(t *testing.T, stateDir string, ops proctree.Ops) *Agent {
	t.Helper()
	receipts := NewReceiptStore(ReceiptStoreOptions{
		StateDir: stateDir,
		Ops:      ops,
	})
	svcMgr := newServiceManager(stateDir, receipts, nil)
	return &Agent{
		creds:    &Credentials{StateDir: stateDir},
		receipts: receipts,
		services: svcMgr,
	}
}

func TestRemoteWorkspaceCleanJobsWorkspacesAndServices(t *testing.T) {
	stateDir := t.TempDir()
	customWS := filepath.Join(t.TempDir(), "custom-ws")
	prevWS := filepath.Join(t.TempDir(), "prev-ws")
	if rpcErr := saveWorkspaceConfig(stateDir, prevWS); rpcErr != nil {
		t.Fatalf("save prev workspace: %+v", rpcErr)
	}
	if rpcErr := saveWorkspaceConfig(stateDir, customWS); rpcErr != nil {
		t.Fatalf("save custom workspace: %+v", rpcErr)
	}

	const livePID, liveTicks = int64(5101), int64(7101)
	const liveOwnerPID, liveOwnerTicks = int64(5102), int64(7102)
	ops := proctree.Ops{
		ReadTicks: func(p int64) (int64, error) {
			switch p {
			case livePID:
				return liveTicks, nil
			case liveOwnerPID:
				return liveOwnerTicks, nil
			default:
				return 0, os.ErrNotExist
			}
		},
		ReadGroup: func(p int64) (int64, error) { return p, nil },
		Table:     func() ([]proctree.Row, error) { return nil, nil },
	}
	agent := newTestCleanupAgent(t, stateDir, ops)

	// 1. Jobs: done & failed must clean results/ops/report-<id>; active jobs must fail closed with run_active.
	writeJob := func(id, state string) {
		jobDir := filepath.Join(stateDir, "jobs", id)
		writeRemoteTestFile(t, filepath.Join(jobDir, "job.json"), []byte(`{"job_id":"`+id+`","state":"`+state+`"}`))
		writeRemoteTestFile(t, filepath.Join(jobDir, "results", "run-1", "inputs.json"), []byte(`{}`))
		writeRemoteTestFile(t, filepath.Join(jobDir, "ops", "bound", "config.toml"), []byte("x"))
		writeRemoteTestFile(t, filepath.Join(stateDir, "reports", "report-"+id, "studio.json"), []byte(`{}`))
	}
	writeJob("job-done", "done")
	writeJob("job-failed", "failed")
	writeJob("job-queued", "queued")
	writeJob("job-running", "running")
	writeRemoteTestFile(t, filepath.Join(stateDir, "reports", "export-temp", "studio.json"), []byte(`{}`))

	// 2. Both current custom workspace & previous workspace artifacts + logs + protected models/engines.
	for _, ws := range []string{customWS, prevWS} {
		for _, rel := range []string{
			"candidates/c1/prep.json",
			"bound/b1/config.toml",
			"results/r1/inputs.json",
			"reports/rep1/studio.json",
			"context-speed-operations/t1/plan.json",
			"sweeps/s1/sweep.json",
			"logs/context-speed-tasks/t1.json",
			"logs/engine-old-1.log",
			"logs/other/keep.log",
			"models/m1/model.gguf",
			"engines/e1/llama-server",
		} {
			writeRemoteTestFile(t, filepath.Join(ws, filepath.FromSlash(rel)), []byte("x"))
		}
	}
	// Active engine log recorded in customWS engine-owner.json must be preserved.
	writeRemoteTestFile(t, filepath.Join(customWS, "logs", "engine-live.log"), []byte("live"))
	writeRemoteTestFile(t, filepath.Join(customWS, "logs", "engine-owner.json"), []byte(`{"pid":5102,"start_ticks":7102,"log_file":"engine-live.log"}`))
	// Stale engine-owner.json with dead PID allows engine-stale.log cleanup.
	writeRemoteTestFile(t, filepath.Join(prevWS, "logs", "engine-stale.log"), []byte("stale"))
	writeRemoteTestFile(t, filepath.Join(prevWS, "logs", "engine-owner.json"), []byte(`{"pid":99999,"start_ticks":1,"log_file":"engine-stale.log"}`))

	// 3. Services: stopped/exited removed; running/starting/live-receipt/missing-receipt preserved.
	writeSvc := func(sid, status string, pid, ticks int64) string {
		dir := filepath.Join(stateDir, servicesDirName, sid)
		rec := ServiceRecord{
			ServiceID:  sid,
			Status:     status,
			State:      status,
			PID:        pid,
			StartTicks: ticks,
			Port:       48900,
			LogPath:    filepath.Join(dir, "engine.log"),
		}
		writeRemoteTestFile(t, rec.LogPath, []byte("log"))
		if err := writeAtomicPrivateJSON(filepath.Join(dir, receiptFileName), rec); err != nil {
			t.Fatalf("write receipt %s: %v", sid, err)
		}
		return dir
	}
	stoppedDir := writeSvc("svc-stopped", "stopped", 99901, 1)
	exitedDir := writeSvc("svc-exited", "exited", 99902, 2)
	runningDir := writeSvc("svc-running", "running", livePID, liveTicks)
	startingDir := writeSvc("svc-starting", "starting", 99903, 3)
	stillAliveStoppedDir := writeSvc("svc-still-alive", "stopped", livePID, liveTicks)
	noReceiptDir := filepath.Join(stateDir, servicesDirName, "svc-preparing")
	if err := os.MkdirAll(noReceiptDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Also test a managed stopped service gets removed via ServiceManager.RemoveStopped.
	mgr, managedStoppedDir := newMockStoppableService(t, stateDir, "svc-managed-stopped", 8301, 9301)
	if _, err := mgr.Stop(context.Background(), "svc-managed-stopped", time.Second); err != nil {
		t.Fatalf("Stop managed service: %v", err)
	}
	agent.services = mgr
	// Re-point mgr.receipts ops to our ops (so livePID stays live while stopped services are dead).
	mgr.receipts.ops = ops
	agent.receipts = mgr.receipts

	// While queued/running jobs exist, workspace.clean must fail closed before deleting anything.
	if _, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`)); rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("expected run_active with active jobs, got %+v", rpcErr)
	}
	for _, id := range []string{"job-done", "job-failed", "job-queued", "job-running"} {
		for _, p := range []string{
			filepath.Join(stateDir, "jobs", id, "results", "run-1", "inputs.json"),
			filepath.Join(stateDir, "jobs", id, "ops", "bound", "config.toml"),
			filepath.Join(stateDir, "reports", "report-"+id, "studio.json"),
		} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected %s preserved when run_active: %v", p, err)
			}
		}
	}
	// Mark active jobs cancelled in remote-agent.db so cleanup can proceed.
	if err := withAgentDB(nil, stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		for _, id := range []string{"job-queued", "job-running"} {
			if err := db.UpsertRemoteJob(ctx, id, "cancelled", true, `{"job_id":"`+id+`","state":"cancelled"}`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("mark active jobs cancelled: %v", err)
	}

	res, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`))
	if rpcErr != nil {
		t.Fatalf("handleWorkspaceClean failed: %+v", rpcErr)
	}
	resMap, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("unexpected response type: %#v", res)
	}
	removed, _ := resMap["removed"].([]string)
	if len(removed) == 0 {
		t.Fatalf("expected non-empty removed slice, got %#v", resMap)
	}

	// Verify finished jobs cleaned.
	for _, id := range []string{"job-done", "job-failed", "job-queued", "job-running"} {
		for _, p := range []string{
			filepath.Join(stateDir, "jobs", id, "results"),
			filepath.Join(stateDir, "jobs", id, "ops"),
			filepath.Join(stateDir, "reports", "report-"+id),
		} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed, err=%v", p, err)
			}
		}
		if _, err := os.Stat(filepath.Join(stateDir, "jobs", id, "job.json")); err != nil {
			t.Fatalf("expected job.json preserved for %s: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "reports", "export-temp")); !os.IsNotExist(err) {
		t.Fatalf("expected export-temp removed, err=%v", err)
	}

	// Verify custom + previous workspaces cleaned while models, engines, keep.log, active log preserved.
	for _, ws := range []string{customWS, prevWS} {
		for _, rel := range []string{
			"candidates/c1", "bound/b1", "results/r1", "reports/rep1",
			"context-speed-operations/t1", "sweeps/s1",
			"logs/context-speed-tasks", "logs/engine-old-1.log",
		} {
			if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(rel))); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed in %s, err=%v", rel, ws, err)
			}
		}
		for _, dir := range remoteWorkspaceArtifactDirs {
			if st, err := os.Lstat(filepath.Join(ws, dir)); err != nil || !st.IsDir() {
				t.Fatalf("expected empty dir %s preserved in %s, err=%v", dir, ws, err)
			}
		}
		for _, rel := range []string{"models/m1/model.gguf", "engines/e1/llama-server", "logs/other/keep.log"} {
			if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(rel))); err != nil {
				t.Fatalf("expected protected/non-target %s preserved in %s: %v", rel, ws, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(customWS, "logs", "engine-live.log")); err != nil {
		t.Fatalf("expected active engine log preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(prevWS, "logs", "engine-stale.log")); !os.IsNotExist(err) {
		t.Fatalf("expected stale engine log removed, err=%v", err)
	}

	// Verify services cleanup.
	for _, p := range []string{stoppedDir, exitedDir, managedStoppedDir} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected stopped/exited service dir %s removed, err=%v", p, err)
		}
	}
	for _, p := range []string{runningDir, startingDir, stillAliveStoppedDir, noReceiptDir} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected active/preparing service dir %s preserved: %v", p, err)
		}
	}
}

func TestRemoteWorkspaceCleanSymlinkAndProtectedRootGuards(t *testing.T) {
	t.Run("rejects artifact root overlapping extra model root", func(t *testing.T) {
		stateDir := t.TempDir()
		ws := defaultWorkspaceDir(stateDir)
		resultsDir := filepath.Join(ws, "results")
		keepModel := filepath.Join(resultsDir, "weights.gguf")
		writeRemoteTestFile(t, keepModel, []byte("weights"))
		extraRaw, _ := json.Marshal([]string{resultsDir})
		writeRemoteTestFile(t, filepath.Join(stateDir, modelRootsConfigFile), extraRaw)

		agent := newTestCleanupAgent(t, stateDir, proctree.Ops{})
		_, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`))
		if rpcErr == nil || rpcErr.Message != "workspace_cleanup_protected_root" {
			t.Fatalf("expected workspace_cleanup_protected_root, got %+v", rpcErr)
		}
		if _, err := os.Stat(keepModel); err != nil {
			t.Fatalf("protected model must remain untouched: %v", err)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("rejects symlinked workspace log before deleting anything", func(t *testing.T) {
			stateDir := t.TempDir()
			ws := defaultWorkspaceDir(stateDir)
			victim := filepath.Join(t.TempDir(), "victim.log")
			writeRemoteTestFile(t, victim, []byte("victim"))
			otherArtifact := filepath.Join(ws, "candidates", "c1", "prep.json")
			writeRemoteTestFile(t, otherArtifact, []byte(`{}`))
			if err := os.MkdirAll(filepath.Join(ws, "logs"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, filepath.Join(ws, "logs", "engine-sym.log")); err != nil {
				t.Fatal(err)
			}
			agent := newTestCleanupAgent(t, stateDir, proctree.Ops{})
			_, rpcErr := agent.handleWorkspaceClean(json.RawMessage(`{}`))
			if rpcErr == nil || rpcErr.Message != "workspace_cleanup_symlink_refused" {
				t.Fatalf("expected workspace_cleanup_symlink_refused, got %+v", rpcErr)
			}
			if _, err := os.Stat(victim); err != nil {
				t.Fatalf("symlink victim must remain untouched: %v", err)
			}
			if _, err := os.Stat(otherArtifact); err != nil {
				t.Fatalf("cleanup must abort before deleting earlier targets: %v", err)
			}
		})
	}
}
