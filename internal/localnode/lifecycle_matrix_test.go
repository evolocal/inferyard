package localnode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func TestHandshakeVersionMismatchAndDrainShutdown(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	d, err := Start(Config{StateDir: stateDir, Version: "2.3.4", AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()

	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	ping, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ping.ProtocolVersion != CurrentProtocolVersion || ping.DaemonVersion != "2.3.4" || !slices.Contains(ping.Capabilities, "handshake") {
		t.Fatalf("unexpected Ping handshake fields: %+v", ping)
	}

	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.ProtocolVersion != CurrentProtocolVersion || st.DaemonVersion != "2.3.4" {
		t.Fatalf("unexpected Status handshake fields: %+v", st)
	}

	if _, err := c.RegisterClientWithHandshake(ctx, RegisterClientParams{
		ClientID:           "bad-proto",
		ClientKind:         ClientKindStudio,
		MinProtocolVersion: 99,
		MaxProtocolVersion: 99,
	}); err == nil || !strings.Contains(err.Error(), ErrProtocolMismatch.Error()) {
		t.Fatalf("expected ErrProtocolMismatch, got %v", err)
	}

	reg, err := c.RegisterClientWithHandshake(ctx, RegisterClientParams{
		ClientID:           "studio-ok",
		ClientKind:         ClientKindStudio,
		ClientVersion:      "2.3.4",
		MinProtocolVersion: CurrentProtocolVersion,
		MaxProtocolVersion: CurrentProtocolVersion,
	})
	if err != nil || reg.ProtocolVersion != CurrentProtocolVersion || reg.DaemonVersion != "2.3.4" {
		t.Fatalf("RegisterClientWithHandshake = (%+v, %v)", reg, err)
	}

	if _, err := EnsureDaemon(ctx, DialConfig{
		StateDir:        stateDir,
		SocketPath:      d.SocketPath(),
		ExpectedVersion: "9.9.9",
	}); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("expected ErrVersionMismatch on pure attach, got %v", err)
	}

	if _, err := c.StartService(ctx, sleeperParams(t, "svc-busy", RetentionKeepOnExit, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Shutdown(ctx, ShutdownParams{Force: false, Reason: "upgrade"}); err == nil || !strings.Contains(err.Error(), ErrDaemonBusy.Error()) {
		t.Fatalf("expected ErrDaemonBusy while service running, got %v", err)
	}
	if _, err := EnsureDaemon(ctx, DialConfig{
		StateDir:        stateDir,
		SocketPath:      d.SocketPath(),
		ExpectedVersion: "9.9.9",
		DaemonBinary:    "/nonexistent/inferyardd",
	}); !errors.Is(err, ErrVersionMismatch) || !errors.Is(err, ErrDaemonBusy) {
		t.Fatalf("expected ErrVersionMismatch + ErrDaemonBusy while busy, got %v", err)
	}

	if _, err := c.StopService(ctx, "svc-busy"); err != nil {
		t.Fatal(err)
	}
	shut, err := c.Shutdown(ctx, ShutdownParams{Force: false, Reason: "idle_upgrade"})
	if err != nil || !shut.Accepted {
		t.Fatalf("idle Shutdown = (%+v, %v)", shut, err)
	}
	select {
	case <-d.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("daemon Done() did not close after accepted Shutdown")
	}
}

func TestStudioExitAndRetentionMatrix(t *testing.T) {
	ctx := context.Background()

	t.Run("graceful_keep_true", func(t *testing.T) {
		stateDir := testStateDir(t)
		d, err := Start(Config{StateDir: stateDir, Version: "1.0.0", AdoptPollInterval: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.Close() }()

		cStudio, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cStudio.Close() }()
		cCLI, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cCLI.Close() }()
		if _, err := cStudio.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
			t.Fatal(err)
		}
		if _, err := cCLI.RegisterClient(ctx, "cli-1", ClientKindCLI); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-keep", RetentionKeepOnExit, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-stop", RetentionStopWithOwner, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.EnqueueJob(ctx, "job-studio", "studio-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := cCLI.EnqueueJob(ctx, "job-cli", "cli-1"); err != nil {
			t.Fatal(err)
		}

		res, err := cStudio.ClientDisconnect(ctx, "studio-1", false)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.StoppedServiceIDs, []string{"svc-stop"}) {
			t.Fatalf("keep=true should stop only stop_with_owner, got %+v", res.StoppedServiceIDs)
		}
		if !slices.Equal(res.CancelledJobIDs, []string{"job-studio"}) {
			t.Fatalf("keep=true should cancel studio queued jobs only, got %+v", res.CancelledJobIDs)
		}
		svcs, err := cCLI.ListServices(ctx)
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]string{}
		for _, s := range svcs {
			states[s.ServiceID] = s.State
		}
		if states["svc-keep"] != ServiceStateRunning || states["svc-stop"] != ServiceStateStopped {
			t.Fatalf("unexpected service states after keep=true: %+v", states)
		}
		jobs, err := cCLI.ListJobs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		jobStates := map[string]string{}
		for _, j := range jobs {
			jobStates[j.JobID] = j.State
		}
		if jobStates["job-studio"] != JobStateCancelled || jobStates["job-cli"] != JobStateQueued {
			t.Fatalf("unexpected job states after keep=true: %+v", jobStates)
		}
		_, _ = cCLI.StopService(ctx, "svc-keep")
	})

	t.Run("graceful_keep_false_stops_keep_on_exit_but_respects_external_lease", func(t *testing.T) {
		stateDir := testStateDir(t)
		d, err := Start(Config{StateDir: stateDir, Version: "1.0.0", AdoptPollInterval: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.Close() }()

		cStudio, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cStudio.Close() }()
		cCLI, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cCLI.Close() }()
		if _, err := cStudio.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
			t.Fatal(err)
		}
		if _, err := cCLI.RegisterClient(ctx, "cli-1", ClientKindCLI); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-keep-unleased", RetentionKeepOnExit, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-keep-leased", RetentionKeepOnExit, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cCLI.AcquireLease(ctx, "svc-keep-leased"); err != nil {
			t.Fatal(err)
		}

		res, err := cStudio.ClientDisconnect(ctx, "studio-1", true)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(res.StoppedServiceIDs, []string{"svc-keep-unleased"}) {
			t.Fatalf("keep=false should stop unleased keep_on_exit service, got %+v", res.StoppedServiceIDs)
		}
		rel, err := cCLI.ReleaseLease(ctx, "svc-keep-leased")
		if err != nil || !rel.Stopped {
			t.Fatalf("releasing external lease should stop deferred service: (%+v, %v)", rel, err)
		}
	})

	t.Run("studio_crash_eof_keeps_standalone_stops_owned_and_cancels_studio_jobs", func(t *testing.T) {
		stateDir := testStateDir(t)
		d, err := Start(Config{StateDir: stateDir, Version: "1.0.0", AdoptPollInterval: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = d.Close() }()

		cStudio, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		cObs, err := Dial(ctx, d.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cObs.Close() }()
		if _, err := cStudio.RegisterClient(ctx, "studio-crash", ClientKindStudio); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-standalone", RetentionKeepOnExit, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-ephemeral", RetentionStopWithOwner, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := cStudio.EnqueueJob(ctx, "job-crashed-studio", "studio-crash"); err != nil {
			t.Fatal(err)
		}
		_ = cStudio.Close()

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			svcs, _ := cObs.ListServices(ctx)
			jobs, _ := cObs.ListJobs(ctx)
			svcMap := map[string]string{}
			for _, s := range svcs {
				svcMap[s.ServiceID] = s.State
			}
			jobMap := map[string]string{}
			for _, j := range jobs {
				jobMap[j.JobID] = j.State
			}
			if svcMap["svc-ephemeral"] == ServiceStateStopped && svcMap["svc-standalone"] == ServiceStateRunning && jobMap["job-crashed-studio"] == JobStateCancelled {
				_, _ = cObs.StopService(ctx, "svc-standalone")
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("crash disconnect did not converge to expected service/job states")
	})
}

func TestIdleTimeoutShutdownAndHostLockNonInterference(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	hlDir := testStateDir(t)

	d, err := Start(Config{
		StateDir:          stateDir,
		HostLockDir:       hlDir,
		Version:           "1.0.0",
		AdoptPollInterval: 50 * time.Millisecond,
		IdleTimeout:       120 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()

	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RegisterClient(ctx, "studio-idle", ClientKindStudio); err != nil {
		t.Fatal(err)
	}
	if adm, err := c.CheckHostLock(ctx); err != nil || !adm.Allowed {
		t.Fatalf("CheckHostLock = (%+v, %v)", adm, err)
	}
	if entries, err := os.ReadDir(hlDir); err != nil || len(entries) != 0 {
		t.Fatalf("localnode must not create or mutate hostlock files, got entries=%v err=%v", entries, err)
	}
	time.Sleep(180 * time.Millisecond)
	select {
	case <-d.Done():
		t.Fatal("daemon exited while client was still connected")
	default:
	}

	if _, err := c.ClientDisconnect(ctx, "studio-idle", false); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	select {
	case <-d.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not exit after becoming idle")
	}

	if _, err := os.Stat(filepath.Join(hlDir, "inferyard-host.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hostlock file unexpectedly exists after localnode lifecycle: err=%v", err)
	}
}

func TestShutdownRefusesWhileStoppingAndSerializesWithEnqueue(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	stopStarted := make(chan struct{})
	releaseStop := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseStop) }) }
	t.Cleanup(release)
	var ops ProcessOps
	ops.Signal = func(pid int64, sig os.Signal) error {
		select {
		case <-stopStarted:
		default:
			close(stopStarted)
		}
		<-releaseStop
		return proctree.SignalPID(pid, sig)
	}
	d, err := Start(Config{StateDir: stateDir, Version: "1.0.0", ProcessOps: ops, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()

	c1, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c1.Close() }()
	c2, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	if _, err := c1.RegisterClient(ctx, "cli-stop", ClientKindCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := c1.StartService(ctx, sleeperParams(t, "svc-slow-stop", RetentionKeepOnExit, false)); err != nil {
		t.Fatal(err)
	}
	stopDone := make(chan error, 1)
	go func() {
		_, sErr := c1.StopService(ctx, "svc-slow-stop")
		stopDone <- sErr
	}()
	<-stopStarted
	if _, sErr := c2.Shutdown(ctx, ShutdownParams{Force: false, Reason: "mid_stop"}); sErr == nil || !strings.Contains(sErr.Error(), ErrDaemonBusy.Error()) {
		release()
		t.Fatalf("expected ErrDaemonBusy while service is stopping, got %v", sErr)
	}
	release()
	if sErr := <-stopDone; sErr != nil {
		t.Fatalf("StopService failed: %v", sErr)
	}

	if _, err := c1.EnqueueJob(ctx, "job-serial", "cli-stop"); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Shutdown(ctx, ShutdownParams{Force: false, Reason: "has_job"}); err == nil || !strings.Contains(err.Error(), ErrDaemonBusy.Error()) {
		t.Fatalf("expected ErrDaemonBusy while job queued, got %v", err)
	}
	if _, err := c1.CancelJob(ctx, "job-serial"); err != nil {
		t.Fatal(err)
	}
	if res, err := c2.Shutdown(ctx, ShutdownParams{Force: false, Reason: "now_idle"}); err != nil || !res.Accepted {
		t.Fatalf("expected accepted Shutdown after job cancelled, got (%+v, %v)", res, err)
	}
	<-d.Done()
}
