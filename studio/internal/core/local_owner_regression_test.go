package core

import (
	"context"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/localnode"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStageBShutdownPropagatesErrorWhenDaemonRestarted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	t.Run("DaemonRestartedDisconnectFails", func(t *testing.T) {
		bin, stateDir, lockDir, ctx := buildStageBInferyardd(t), stageBShortTempDir(t), t.TempDir(), context.Background()
		sockPath := filepath.Join(stateDir, localnode.DefaultSocketName)
		dialCfg := localnode.DialConfig{StateDir: stateDir, SocketPath: sockPath, HostLockDir: lockDir, DaemonBinary: bin}

		svc1, status1 := newStageBDaemonService(t, dialCfg)
		if _, apiErr := svc1.EnqueueLocalOwnedJob(ctx, "job-studio-orphaned"); apiErr != nil {
			t.Fatalf("EnqueueLocalOwnedJob: %v", apiErr)
		}

		// Kill daemon #1 and start fresh daemon #2 so svc1's existing UDS connection breaks.
		must(t, proctree.SignalPID(status1.PID, os.Kill))
		mustWaitStageBGone(t, status1.PID, status1.StartTicks)

		svc2, status2 := newStageBDaemonService(t, dialCfg)
		if status2.PID == status1.PID {
			t.Fatalf("expected restarted daemon PID != %d", status1.PID)
		}

		// Studio #1's shutdown MUST propagate the disconnect error instead of returning false nil.
		if err := svc1.ShutdownWithOptions(ctx, true); err == nil {
			t.Fatal("expected non-nil ShutdownWithOptions error after daemon restart, got nil")
		}

		jobs, apiErr := svc2.ListLocalOwnedJobs(ctx)
		if apiErr != nil || len(jobs) != 1 || jobs[0].JobID != "job-studio-orphaned" || jobs[0].State != localnode.JobStateQueued {
			t.Fatalf("expected restarted daemon to still hold queued job-studio-orphaned, got %+v err=%v", jobs, apiErr)
		}
	})

	t.Run("FailedServiceStopOnDisconnectFailsShutdown", func(t *testing.T) {
		stateDir, ctx := stageBShortTempDir(t), context.Background()
		var corruptReads atomic.Bool
		d, err := localnode.Start(localnode.Config{
			StateDir: stateDir,
			ProcessOps: localnode.ProcessOps{
				ReadTicks: func(pid int64) (int64, error) {
					if realTicks, readErr := proctree.StartTicks(pid); readErr != nil || !corruptReads.Load() {
						return realTicks, readErr
					}
					return 0, os.ErrPermission
				},
			},
		})
		must(t, err)
		t.Cleanup(func() { _ = d.Close() })

		svc := newStageBService(t, localnode.DialConfig{StateDir: stateDir, SocketPath: d.SocketPath()})
		started := mustStartStageBService(t, svc, "svc-unstop-shutdown", localnode.RetentionStopWithOwner)

		corruptReads.Store(true)
		err = svc.ShutdownWithOptions(ctx, true)
		if err == nil || !strings.Contains(err.Error(), "svc-unstop-shutdown") {
			t.Fatalf("expected ShutdownWithOptions error naming failed service, got %v", err)
		}
		assertStageBAlive(t, started.PID, started.StartTicks)
	})
}

func TestStageBStatusDeadlinePreservesStudioOwnerAndService(t *testing.T) {
	stateDir, ctx := stageBShortTempDir(t), context.Background()
	var slowStatus atomic.Bool
	d, err := localnode.Start(localnode.Config{
		StateDir: stateDir,
		ProcessOps: localnode.ProcessOps{
			ReadTicks: func(pid int64) (int64, error) {
				if slowStatus.Load() && pid == int64(os.Getpid()) {
					time.Sleep(200 * time.Millisecond)
				}
				return proctree.StartTicks(pid)
			},
		},
	})
	must(t, err)
	t.Cleanup(func() { _ = d.Close() })

	svc := newStageBService(t, localnode.DialConfig{StateDir: stateDir, SocketPath: d.SocketPath()})
	started := mustStartStageBService(t, svc, "svc-timeout-survives", localnode.RetentionStopWithOwner)

	// Read-only status query hits a tight 30ms deadline and must NOT kill Studio's owner socket/service.
	slowStatus.Store(true)
	shortCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	start := time.Now()
	_, statusErr := svc.LocalOwnerStatus(shortCtx)
	elapsed := time.Since(start)
	cancel()
	slowStatus.Store(false)

	if statusErr == nil || statusErr.Code != "cancelled" {
		t.Fatalf("expected cancelled error from slow LocalOwnerStatus, got err=%v", statusErr)
	}
	if elapsed >= 150*time.Millisecond {
		t.Fatalf("expected LocalOwnerStatus to abort near 30ms deadline, took %v", elapsed)
	}
	if svc.Closing() {
		t.Fatal("expected Studio service not closing after read-only query timeout")
	}

	// Wait briefly beyond the 200ms sleep to ensure daemon did not tear down Studio's owned service on EOF.
	time.Sleep(220 * time.Millisecond)
	assertStageBAlive(t, started.PID, started.StartTicks)

	nextStatus, nextErr := svc.LocalOwnerStatus(ctx)
	if nextErr != nil || nextStatus.DBIntegrity != "ok" || nextStatus.RunningServiceCount != 1 {
		t.Fatalf("expected subsequent LocalOwnerStatus to succeed with 1 running service, got status=%+v err=%v", nextStatus, nextErr)
	}
	if err := svc.ShutdownWithOptions(ctx, true); err != nil {
		t.Fatalf("expected clean Studio shutdown after earlier read timeout, got %v", err)
	}
	mustWaitStageBGone(t, started.PID, started.StartTicks)
}
