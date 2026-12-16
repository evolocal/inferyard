package remotenode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func newMockStoppableService(t *testing.T, stateDir, serviceID string, pid, ticks int64) (*ServiceManager, string) {
	t.Helper()
	svcDir := filepath.Join(stateDir, servicesDirName, serviceID)
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatalf("mkdir service dir: %v", err)
	}
	logPath := filepath.Join(svcDir, "engine.log")
	if err := os.WriteFile(logPath, []byte("engine started\n"), 0o600); err != nil {
		t.Fatalf("write engine.log: %v", err)
	}
	var alive atomic.Bool
	alive.Store(true)
	exited := make(chan struct{})
	monitorDone := make(chan struct{})
	store := NewReceiptStore(ReceiptStoreOptions{
		StateDir: stateDir,
		Ops: proctree.Ops{
			ReadTicks: func(p int64) (int64, error) {
				if p == pid && alive.Load() {
					return ticks, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(p int64) (int64, error) { return p, nil },
			Table:     func() ([]proctree.Row, error) { return nil, nil },
		},
		SignalPID: func(p int64, _ os.Signal) error {
			if p == pid && alive.Swap(false) {
				close(exited)
				close(monitorDone)
			}
			return nil
		},
	})
	mgr := newServiceManager(stateDir, store, nil)
	ms := &managedService{
		record: ServiceRecord{
			ServiceID:  serviceID,
			Status:     "running",
			State:      "running",
			PID:        pid,
			StartTicks: ticks,
			Port:       48991,
			LogPath:    logPath,
			Family:     "llama-cpp",
		},
		receiptPath: filepath.Join(svcDir, receiptFileName),
		exited:      exited,
		monitorDone: monitorDone,
		settled:     make(chan struct{}),
	}
	if err := writeAtomicPrivateJSON(ms.receiptPath, ms.record); err != nil {
		t.Fatalf("write receipt: %v", err)
	}
	mgr.mu.Lock()
	mgr.managed[serviceID] = ms
	mgr.mu.Unlock()
	return mgr, svcDir
}

func TestServiceManagerRemoveStoppedGuards(t *testing.T) {
	stateDir := t.TempDir()
	mgr, svcDir := newMockStoppableService(t, stateDir, "svc-temp-1", 8101, 9101)

	if err := mgr.RemoveStopped("svc-temp-1"); err == nil {
		t.Fatal("RemoveStopped must reject a running service")
	}
	if _, err := os.Stat(svcDir); err != nil {
		t.Fatalf("service dir must still exist while running: %v", err)
	}
	if _, err := mgr.Stop(context.Background(), "svc-temp-1", time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := mgr.RemoveStopped("svc-temp-1"); err != nil {
		t.Fatalf("RemoveStopped after Stop: %v", err)
	}
	if _, err := os.Stat(svcDir); !os.IsNotExist(err) {
		t.Fatalf("expected service dir removed, stat err=%v", err)
	}
	mgr.mu.Lock()
	_, stillManaged := mgr.managed["svc-temp-1"]
	mgr.mu.Unlock()
	if stillManaged {
		t.Fatal("expected service removed from managed map")
	}
}

func TestRemoteJobCleanupSuccessVsFailureAndSymlinkGuard(t *testing.T) {
	t.Run("candidate job success cleans ops and temp service dir", func(t *testing.T) {
		stateDir := t.TempDir()
		mgr, svcDir := newMockStoppableService(t, stateDir, "svc-cand-ok", 8201, 9201)
		jobDir := filepath.Join(stateDir, "jobs", "job-cand-ok")
		opsDir := filepath.Join(jobDir, "ops")
		if err := os.MkdirAll(filepath.Join(opsDir, "bound"), 0o700); err != nil {
			t.Fatal(err)
		}
		st := &candidateRunState{
			jobID:         "job-cand-ok",
			jobDir:        jobDir,
			opsDir:        opsDir,
			svcMgr:        mgr,
			tempServiceID: "svc-cand-ok",
			stopWatch:     func() {},
			record:        map[string]any{"job_id": "job-cand-ok", "state": "done"},
		}
		if reason := st.cleanupEphemeral(true); reason != "" {
			t.Fatalf("unexpected cleanup error reason: %q", reason)
		}
		if _, err := os.Stat(opsDir); !os.IsNotExist(err) {
			t.Fatalf("expected opsDir removed on done, stat err=%v", err)
		}
		if _, err := os.Stat(svcDir); !os.IsNotExist(err) {
			t.Fatalf("expected temp service dir removed on done, stat err=%v", err)
		}
	})

	t.Run("candidate job failure cleans ops but keeps temp service logs", func(t *testing.T) {
		stateDir := t.TempDir()
		mgr, svcDir := newMockStoppableService(t, stateDir, "svc-cand-fail", 8202, 9202)
		jobDir := filepath.Join(stateDir, "jobs", "job-cand-fail")
		opsDir := filepath.Join(jobDir, "ops")
		if err := os.MkdirAll(filepath.Join(opsDir, "candidates"), 0o700); err != nil {
			t.Fatal(err)
		}
		st := &candidateRunState{
			jobID:         "job-cand-fail",
			jobDir:        jobDir,
			opsDir:        opsDir,
			svcMgr:        mgr,
			tempServiceID: "svc-cand-fail",
			stopWatch:     func() {},
			record:        map[string]any{"job_id": "job-cand-fail", "state": "failed"},
		}
		if reason := st.cleanupEphemeral(false); reason != "" {
			t.Fatalf("unexpected cleanup error reason: %q", reason)
		}
		if _, err := os.Stat(opsDir); !os.IsNotExist(err) {
			t.Fatalf("expected opsDir removed on failure, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(svcDir, "engine.log")); err != nil {
			t.Fatalf("expected failed job temp service engine.log preserved: %v", err)
		}
	})

	t.Run("context speed job success cleans ops and temp service; failure preserves service dir", func(t *testing.T) {
		stateDir := t.TempDir()
		mgrOK, svcOKDir := newMockStoppableService(t, stateDir, "svc-speed-ok", 8203, 9203)
		jobOKDir := filepath.Join(stateDir, "jobs", "job-speed-ok")
		opsOKDir := filepath.Join(jobOKDir, "ops")
		if err := os.MkdirAll(filepath.Join(opsOKDir, "plans"), 0o700); err != nil {
			t.Fatal(err)
		}
		stOK := &speedRunState{
			jobID:         "job-speed-ok",
			jobDir:        jobOKDir,
			opsDir:        opsOKDir,
			svcMgr:        mgrOK,
			tempServiceID: "svc-speed-ok",
			record:        map[string]any{"job_id": "job-speed-ok", "state": "done"},
		}
		if reason := stOK.cleanupEphemeral(true); reason != "" {
			t.Fatalf("unexpected speed ok cleanup reason: %q", reason)
		}
		if _, err := os.Stat(opsOKDir); !os.IsNotExist(err) {
			t.Fatalf("expected speed ops dir removed on done, stat err=%v", err)
		}
		if _, err := os.Stat(svcOKDir); !os.IsNotExist(err) {
			t.Fatalf("expected speed temp service dir removed on done, stat err=%v", err)
		}

		mgrFail, svcFailDir := newMockStoppableService(t, stateDir, "svc-speed-fail", 8204, 9204)
		jobFailDir := filepath.Join(stateDir, "jobs", "job-speed-fail")
		opsFailDir := filepath.Join(jobFailDir, "ops")
		if err := os.MkdirAll(opsFailDir, 0o700); err != nil {
			t.Fatal(err)
		}
		stFail := &speedRunState{
			jobID:         "job-speed-fail",
			jobDir:        jobFailDir,
			opsDir:        opsFailDir,
			svcMgr:        mgrFail,
			tempServiceID: "svc-speed-fail",
			record:        map[string]any{"job_id": "job-speed-fail", "state": "failed"},
		}
		if reason := stFail.cleanupEphemeral(false); reason != "" {
			t.Fatalf("unexpected speed fail cleanup reason: %q", reason)
		}
		if _, err := os.Stat(opsFailDir); !os.IsNotExist(err) {
			t.Fatalf("expected speed ops dir removed on fail, stat err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(svcFailDir, "engine.log")); err != nil {
			t.Fatalf("expected speed failed temp service engine.log preserved: %v", err)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("removeJobOpsDir refuses symlink", func(t *testing.T) {
			stateDir := t.TempDir()
			victim := filepath.Join(stateDir, "victim")
			if err := os.MkdirAll(victim, 0o700); err != nil {
				t.Fatal(err)
			}
			jobDir := filepath.Join(stateDir, "jobs", "job-sym")
			if err := os.MkdirAll(jobDir, 0o700); err != nil {
				t.Fatal(err)
			}
			opsLink := filepath.Join(jobDir, "ops")
			if err := os.Symlink(victim, opsLink); err != nil {
				t.Fatal(err)
			}
			removeJobOpsDir(jobDir, opsLink)
			if _, err := os.Stat(victim); err != nil {
				t.Fatalf("symlink victim must never be removed: %v", err)
			}
		})
	}
}
