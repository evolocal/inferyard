package localnode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const sleeperHelperEnv = "INFERYARD_LOCALNODE_TEST_SLEEPER"

func TestMain(m *testing.M) {
	if os.Getenv(sleeperHelperEnv) == "1" {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
		select {
		case <-sigCh:
		case <-time.After(30 * time.Second):
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testStateDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ln-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func sleeperParams(t *testing.T, id, retention string, lease bool) StartServiceParams {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return StartServiceParams{
		ServiceID: id, Cmd: exe, Args: []string{"-test.run=^$"},
		Env: []string{sleeperHelperEnv + "=1"}, Retention: retention, AcquireLease: lease,
	}
}

func TestDaemonLifecycleLockRPCAndHostLock(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	hlDir := testStateDir(t)

	d, err := Start(Config{StateDir: stateDir, HostLockDir: hlDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = d.Close() }()

	// Second daemon on same stateDir fails immediately with ErrAlreadyRunning.
	if d2, err := Start(Config{StateDir: stateDir}); !errors.Is(err, ErrAlreadyRunning) {
		if d2 != nil {
			_ = d2.Close()
		}
		t.Fatalf("expected ErrAlreadyRunning, got %v", err)
	}

	c1, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer func() { _ = c1.Close() }()

	if ping, err := c1.Ping(ctx); err != nil || ping.DBIntegrity != "ok" || ping.PID <= 0 {
		t.Fatalf("Ping = (%+v, %v)", ping, err)
	}
	if _, err := c1.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}

	// Duplicate active client_id on second connection rejected.
	c2, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	if _, err := c2.RegisterClient(ctx, "studio-1", ClientKindStudio); err == nil || !strings.Contains(err.Error(), ErrClientIDInUse.Error()) {
		t.Fatalf("expected ErrClientIDInUse, got %v", err)
	}
	if _, err := c2.RegisterClient(ctx, "cli-1", ClientKindCLI); err != nil {
		t.Fatal(err)
	}

	// Spoofed owner_client_id must be rejected.
	if _, err := c1.EnqueueJob(ctx, "job-spoof", "cli-1"); err == nil {
		t.Fatal("expected spoofed owner_client_id rejection")
	}
	if _, err := c1.EnqueueJob(ctx, "job-studio", "studio-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.EnqueueJob(ctx, "job-cli", "cli-1"); err != nil {
		t.Fatal(err)
	}

	// Credential arguments rejected fail-closed.
	bad := sleeperParams(t, "svc-cred", RetentionKeepOnExit, false)
	bad.Args = append(bad.Args, "--api-key", "sk-secret")
	if _, err := c1.StartService(ctx, bad); err == nil || !strings.Contains(err.Error(), ErrCredentialArgumentForbidden.Error()) {
		t.Fatalf("expected credential arg rejection, got %v", err)
	}

	// HostLock admission reflects held external lock.
	if res, err := c1.CheckHostLock(ctx); err != nil || !res.Allowed {
		t.Fatalf("expected clean HostLock allowed, got (%+v, %v)", res, err)
	}
	extLock, err := AcquireExclusiveLock(filepath.Join(hlDir, "inferyard-host.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err := c1.CheckHostLock(ctx); err != nil || res.Allowed {
		_ = extLock.Close()
		t.Fatalf("expected busy HostLock blocked, got (%+v, %v)", res, err)
	}
	_ = extLock.Close()

	if st, err := c1.Status(ctx); err != nil || st.JobCount != 2 || st.QueuedJobCount != 2 || st.DBIntegrity != "ok" {
		t.Fatalf("Status = (%+v, %v)", st, err)
	}
}

func TestDaemonServiceLeasesDisconnectAdoptAndRace(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)
	d, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}

	cStudio, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	cCLI, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cStudio.RegisterClient(ctx, "studio-1", ClientKindStudio); err != nil {
		t.Fatal(err)
	}
	if _, err := cCLI.RegisterClient(ctx, "cli-1", ClientKindCLI); err != nil {
		t.Fatal(err)
	}

	// Concurrent StartService on same ID admits exactly one process.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Dial(ctx, d.SocketPath())
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			_, _ = c.RegisterClient(ctx, fmt.Sprintf("racer-%d", time.Now().UnixNano()), ClientKindCLI)
			if _, err := c.StartService(ctx, sleeperParams(t, "svc-race", RetentionKeepOnExit, false)); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 concurrent start winner, got %d", wins.Load())
	}

	// Shared lease delays stop_with_owner stop until last lease holder releases.
	if _, err := cStudio.StartService(ctx, sleeperParams(t, "svc-owned", RetentionStopWithOwner, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := cCLI.AcquireLease(ctx, "svc-owned"); err != nil {
		t.Fatal(err)
	}
	if _, err := cStudio.EnqueueJob(ctx, "job-studio", "studio-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cCLI.EnqueueJob(ctx, "job-cli", "cli-1"); err != nil {
		t.Fatal(err)
	}
	disc, err := cStudio.ClientDisconnect(ctx, "studio-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.StoppedServiceIDs) != 0 || len(disc.CancelledJobIDs) != 1 || disc.CancelledJobIDs[0] != "job-studio" {
		t.Fatalf("unexpected disconnect result while CLI holds lease: %+v", disc)
	}
	_ = cStudio.Close()

	// Releasing the last lease stops svc-owned cleanly.
	rel, err := cCLI.ReleaseLease(ctx, "svc-owned")
	if err != nil || !rel.Stopped {
		t.Fatalf("ReleaseLease should stop pending service: (%+v, %v)", rel, err)
	}
	_ = cCLI.Close()

	// Restart daemon: keep_on_exit svc-race is re-adopted with same PID and can be stopped.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
	defer func() { _ = d2.Close() }()
	c3, err := Dial(ctx, d2.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c3.Close() }()
	svcs, err := c3.ListServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	adopted := false
	for _, s := range svcs {
		if s.ServiceID == "svc-race" && s.State == ServiceStateRunning && s.Adopted {
			adopted = true
		}
	}
	if !adopted {
		t.Fatalf("expected svc-race re-adopted across restart, got %+v", svcs)
	}
	if stopped, err := c3.StopService(ctx, "svc-race"); err != nil || stopped.State != ServiceStateStopped {
		t.Fatalf("StopService adopted failed: (%+v, %v)", stopped, err)
	}
}

func TestVerifyAndStopFailClosedOnIdentityMismatch(t *testing.T) {
	var signals atomic.Int32
	ops := ProcessOps{
		ReadTicks: func(int64) (int64, error) { return 9999, nil },
		Signal:    func(int64, os.Signal) error { signals.Add(1); return nil },
	}
	if err := VerifyAndStop(ops, 12345, 1111, nil); !errors.Is(err, ErrIdentityUnverified) {
		t.Fatalf("expected ErrIdentityUnverified, got %v", err)
	}
	if signals.Load() != 0 {
		t.Fatalf("sent %d signals on identity mismatch; must send 0", signals.Load())
	}

	// Wakes immediately when reaped channel closes.
	reaped := make(chan struct{})
	ops2 := ProcessOps{
		ReadTicks: func(int64) (int64, error) { return 1111, nil },
		Signal: func(int64, os.Signal) error {
			close(reaped)
			return nil
		},
		GracefulWait: 5 * time.Second,
	}
	start := time.Now()
	if err := VerifyAndStop(ops2, 12345, 1111, reaped); err != nil || time.Since(start) > time.Second {
		t.Fatalf("VerifyAndStop reaped wakeup failed: err=%v dur=%v", err, time.Since(start))
	}
}

func TestStartServiceRejectedCredentialsAllowsRetry(t *testing.T) {
	ctx := t.Context()
	d, err := Start(Config{StateDir: testStateDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.RegisterClient(ctx, "retry-client", ClientKindStudio); err != nil {
		t.Fatal(err)
	}
	bad := sleeperParams(t, "svc-retry", RetentionKeepOnExit, false)
	bad.Args = append(bad.Args, "--api-key=secret")
	if _, err := c.StartService(ctx, bad); err == nil {
		t.Fatal("expected credential arg to be rejected")
	}
	good := sleeperParams(t, "svc-retry", RetentionKeepOnExit, false)
	rec, err := c.StartService(ctx, good)
	if err != nil || rec.State != ServiceStateRunning {
		t.Fatalf("retry StartService failed: rec=%+v err=%v", rec, err)
	}
	if _, err := c.StopService(ctx, "svc-retry"); err != nil {
		t.Fatalf("StopService failed: %v", err)
	}
}
