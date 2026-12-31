package localnode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func TestLocalnodeExitHelper(_ *testing.T) {
	mode := os.Getenv("INFERYARD_LOCALNODE_EXIT_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "code":
		code, err := strconv.Atoi(os.Getenv("INFERYARD_LOCALNODE_EXIT_CODE"))
		if err != nil {
			os.Exit(99)
		}
		os.Exit(code)
	case "kill":
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Kill()
		}
		time.Sleep(5 * time.Second)
	}
}

func waitForServiceRecord(t *testing.T, ctx context.Context, c *Client, id string, match func(ServiceRecord) bool) ServiceRecord {
	t.Helper()
	var last ServiceRecord
	found := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		svcs, err := c.ListServices(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range svcs {
			if s.ServiceID == id {
				last = s
				found = true
				if match(s) {
					return s
				}
			}
		}
	}
	t.Fatalf("timed out waiting for service %q: found=%v last=%+v", id, found, last)
	return ServiceRecord{}
}

func startTestDaemonClient(t *testing.T, cfg Config, clientID string) (*Daemon, *Client) {
	t.Helper()
	if cfg.StateDir == "" {
		cfg.StateDir = testStateDir(t)
	}
	if cfg.AdoptPollInterval == 0 {
		cfg.AdoptPollInterval = 50 * time.Millisecond
	}
	d, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	c, err := Dial(context.Background(), d.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if clientID != "" {
		if _, err := c.RegisterClient(context.Background(), clientID, ClientKindStudio); err != nil {
			t.Fatal(err)
		}
	}
	return d, c
}

func TestExitCodeCaptureRestartResetAndAckServiceExit(t *testing.T) {
	ctx := context.Background()
	_, c := startTestDaemonClient(t, Config{}, "")

	if ping, err := c.Ping(ctx); err != nil || !slices.Contains(ping.Capabilities, "discard_service") || !slices.Contains(ping.Capabilities, "ack_service_exit") {
		t.Fatalf("missing step 3d-1 capabilities in Ping: (%+v, %v)", ping, err)
	}
	if reg, err := c.RegisterClient(ctx, "studio-exit", ClientKindStudio); err != nil || !slices.Contains(reg.Capabilities, "discard_service") || !slices.Contains(reg.Capabilities, "ack_service_exit") {
		t.Fatalf("missing step 3d-1 capabilities in RegisterClient: (%+v, %v)", reg, err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	started42, err := c.StartService(ctx, StartServiceParams{
		ServiceID: "svc-exit-code", Cmd: exe, Args: []string{"-test.run=^TestLocalnodeExitHelper$"},
		Env: []string{"INFERYARD_LOCALNODE_EXIT_MODE=code", "INFERYARD_LOCALNODE_EXIT_CODE=42"}, Retention: RetentionKeepOnExit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if exited42 := waitForServiceRecord(t, ctx, c, "svc-exit-code", func(r ServiceRecord) bool { return r.State == ServiceStateExited }); exited42.ExitCode == nil || *exited42.ExitCode != 42 || exited42.ExitReason != "" || exited42.ExitAcked {
		t.Fatalf("unexpected non-zero exit record: %+v", exited42)
	}

	p0, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", started42.PID+1, started42.StartTicks); err != nil || ack {
		t.Fatalf("mismatched PID ack = (%v, %v)", ack, err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", started42.PID, started42.StartTicks+1); err != nil || ack {
		t.Fatalf("mismatched ticks ack = (%v, %v)", ack, err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-missing", started42.PID, started42.StartTicks); err != nil || ack {
		t.Fatalf("missing service ack = (%v, %v)", ack, err)
	}
	if _, err := c.AckServiceExit(ctx, "", started42.PID, started42.StartTicks); err == nil {
		t.Fatal("expected invalid params error for empty service_id")
	}
	if _, err := c.AckServiceExit(ctx, "svc-exit-code", 0, started42.StartTicks); err == nil {
		t.Fatal("expected invalid params error for pid=0")
	}
	p1, err := c.Ping(ctx)
	if err != nil || p1.Revision != p0.Revision {
		t.Fatalf("revision bumped on no-op acks: before=%d after=%d err=%v", p0.Revision, p1.Revision, err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", started42.PID, started42.StartTicks); err != nil || !ack {
		t.Fatalf("valid AckServiceExit = (%v, %v)", ack, err)
	}
	p2, err := c.Ping(ctx)
	if err != nil || p2.Revision != p1.Revision+1 {
		t.Fatalf("expected revision bump after ack: before=%d after=%d err=%v", p1.Revision, p2.Revision, err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", started42.PID, started42.StartTicks); err != nil || ack {
		t.Fatalf("repeat AckServiceExit = (%v, %v)", ack, err)
	}
	if p3, err := c.Ping(ctx); err != nil || p3.Revision != p2.Revision {
		t.Fatalf("revision bumped on repeat ack: before=%d after=%d err=%v", p2.Revision, p3.Revision, err)
	}
	if ackedRec := waitForServiceRecord(t, ctx, c, "svc-exit-code", func(r ServiceRecord) bool { return r.ExitAcked }); ackedRec.ExitCode == nil || *ackedRec.ExitCode != 42 {
		t.Fatalf("acked record lost exit code: %+v", ackedRec)
	}

	restarted, err := c.StartService(ctx, sleeperParams(t, "svc-exit-code", RetentionKeepOnExit, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-exit-code")
	})
	if liveRec := waitForServiceRecord(t, ctx, c, "svc-exit-code", func(r ServiceRecord) bool { return r.State == ServiceStateRunning && r.PID == restarted.PID }); liveRec.ExitCode != nil || liveRec.ExitReason != "" || liveRec.ExitAcked {
		t.Fatalf("restarted service did not reset exit fields: %+v", liveRec)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", restarted.PID, restarted.StartTicks); err != nil || ack {
		t.Fatalf("running service must not ack: (%v, %v)", ack, err)
	}
	if _, err := c.StopService(ctx, "svc-exit-code"); err != nil {
		t.Fatal(err)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-exit-code", restarted.PID, restarted.StartTicks); err != nil || ack {
		t.Fatalf("stopped service must not ack: (%v, %v)", ack, err)
	}

	if rec, err := c.StartService(ctx, StartServiceParams{
		ServiceID: "svc-exit-zero", Cmd: exe, Args: []string{"-test.run=^TestLocalnodeExitHelper$"},
		Env: []string{"INFERYARD_LOCALNODE_EXIT_MODE=code", "INFERYARD_LOCALNODE_EXIT_CODE=0"}, Retention: RetentionKeepOnExit,
	}); err != nil || rec.PID <= 0 {
		t.Fatalf("start svc-exit-zero: (%+v, %v)", rec, err)
	}
	if exited0 := waitForServiceRecord(t, ctx, c, "svc-exit-zero", func(r ServiceRecord) bool { return r.State == ServiceStateExited }); exited0.ExitCode == nil || *exited0.ExitCode != 0 || exited0.ExitAcked {
		t.Fatalf("unexpected zero exit record: %+v", exited0)
	}

	if runtime.GOOS != "windows" {
		if _, err := c.StartService(ctx, StartServiceParams{
			ServiceID: "svc-exit-kill", Cmd: exe, Args: []string{"-test.run=^TestLocalnodeExitHelper$"},
			Env: []string{"INFERYARD_LOCALNODE_EXIT_MODE=kill"}, Retention: RetentionKeepOnExit,
		}); err != nil {
			t.Fatal(err)
		}
		if exitedKill := waitForServiceRecord(t, ctx, c, "svc-exit-kill", func(r ServiceRecord) bool { return r.State == ServiceStateExited }); exitedKill.ExitCode == nil || *exitedKill.ExitCode != 137 || exitedKill.ExitReason != "signal: killed" || exitedKill.ExitAcked {
			t.Fatalf("unexpected SIGKILL exit record: %+v", exitedKill)
		}
	}
}

func TestDiscardServiceInMemoryPersistedOnlyErrorsAndNoResurrect(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)

	var signals atomic.Int32
	var mismatchPID atomic.Int64
	ops := ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if pid == mismatchPID.Load() {
				return 99999999, nil
			}
			return proctree.StartTicks(pid)
		},
		Signal: func(pid int64, sig os.Signal) error {
			if pid == mismatchPID.Load() {
				signals.Add(1)
				return nil
			}
			return proctree.SignalPID(pid, sig)
		},
	}

	d, err := Start(Config{StateDir: stateDir, ProcessOps: ops, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Dial(ctx, d.SocketPath())
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	if _, err := c.RegisterClient(ctx, "studio-discard", ClientKindStudio); err != nil {
		_ = c.Close()
		_ = d.Close()
		t.Fatal(err)
	}

	if _, err := c.DiscardService(ctx, "svc-missing"); err == nil || !strings.Contains(err.Error(), ErrServiceNotFound.Error()) {
		t.Fatalf("expected ErrServiceNotFound for missing, got %v", err)
	}

	recRun, err := c.StartService(ctx, sleeperParams(t, "svc-running", RetentionKeepOnExit, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-running")
	})
	if _, err := c.DiscardService(ctx, "svc-running"); err == nil || !strings.Contains(err.Error(), ErrServiceAlreadyRunning.Error()) {
		t.Fatalf("expected ErrServiceAlreadyRunning for running, got %v", err)
	}

	pStart := sleeperParams(t, "svc-starting", RetentionKeepOnExit, false)
	pStart.InitialState = ServiceStateStarting
	if _, err := c.StartService(ctx, pStart); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = c.StopService(cleanCtx, "svc-starting")
	})
	if _, err := c.DiscardService(ctx, "svc-starting"); err == nil || !strings.Contains(err.Error(), ErrServiceAlreadyRunning.Error()) {
		t.Fatalf("expected ErrServiceAlreadyRunning for starting, got %v", err)
	}
	if _, err := c.StopService(ctx, "svc-starting"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiscardService(ctx, "svc-starting"); err == nil || !strings.Contains(err.Error(), ErrServiceNotFound.Error()) {
		t.Fatalf("expected ErrServiceNotFound for stopped, got %v", err)
	}

	now := nowRFC3339()
	if err := d.Store().UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-exited-row", OwnerClientID: "studio-discard", OwnerKind: ClientKindStudio,
		Cmd: "/bin/false", PID: 77777, StartTicks: 777, Retention: RetentionKeepOnExit,
		State: ServiceStateExited, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DiscardService(ctx, "svc-exited-row"); err == nil || !strings.Contains(err.Error(), ErrServiceNotFound.Error()) {
		t.Fatalf("expected ErrServiceNotFound for exited, got %v", err)
	}

	mismatchPID.Store(recRun.PID)
	if _, err := c.StopService(ctx, "svc-running"); err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
		t.Fatalf("expected ErrIdentityUnverified from StopService, got %v", err)
	}
	pBefore, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	discInMem, err := c.DiscardService(ctx, "svc-running")
	if err != nil || discInMem.State != ServiceStateStopped {
		t.Fatalf("DiscardService(in-memory identity_unverified) = (%+v, %v)", discInMem, err)
	}
	pAfter, err := c.Ping(ctx)
	if err != nil || pAfter.Revision != pBefore.Revision+1 {
		t.Fatalf("expected revision bump after in-memory discard: before=%d after=%d err=%v", pBefore.Revision, pAfter.Revision, err)
	}
	if signals.Load() != 0 {
		t.Fatalf("DiscardService sent %d signals to unverified PID; must send 0", signals.Load())
	}
	mismatchPID.Store(0)
	_ = proctree.SignalPID(recRun.PID, os.Kill)
	waitProcessGone(t, recRun.PID, recRun.StartTicks)

	if err := d.Store().UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-unverified-db-only", OwnerClientID: "studio-discard", OwnerKind: ClientKindStudio,
		Cmd: "/bin/sleep", PID: 88888, StartTicks: 888, Retention: RetentionKeepOnExit,
		State: ServiceStateIdentityUnverified, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	mismatchPID.Store(88888)
	pDBBefore, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cc, dErr := Dial(ctx, d.SocketPath())
			if dErr != nil {
				return
			}
			defer func() { _ = cc.Close() }()
			if rec, discErr := cc.DiscardService(ctx, "svc-unverified-db-only"); discErr == nil && rec.State == ServiceStateStopped {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 winner on concurrent persisted-only discard, got %d", wins.Load())
	}
	pDBAfter, err := c.Ping(ctx)
	if err != nil || pDBAfter.Revision != pDBBefore.Revision+1 {
		t.Fatalf("expected exactly 1 revision bump after persisted-only discard: before=%d after=%d err=%v", pDBBefore.Revision, pDBAfter.Revision, err)
	}
	if signals.Load() != 0 {
		t.Fatalf("DiscardService(persisted-only) sent %d signals; must send 0", signals.Load())
	}

	_ = c.Close()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	d2, err := Start(Config{StateDir: stateDir, AdoptPollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d2.Close() })
	c2, err := Dial(ctx, d2.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c2.Close() })
	svcs, err := c2.ListServices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range svcs {
		if s.ServiceID == "svc-running" || s.ServiceID == "svc-unverified-db-only" {
			t.Fatalf("discarded service resurrected across restart: %+v", s)
		}
	}
}

func TestAdoptedDeadServiceSetsExitAckedFalseForWhileAway(t *testing.T) {
	ctx := context.Background()
	stateDir := testStateDir(t)

	st, err := OpenStore(filepath.Join(stateDir, DefaultDBName))
	if err != nil {
		t.Fatal(err)
	}
	now := nowRFC3339()
	if err := st.UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-dead-on-adopt", OwnerClientID: "studio-prev", OwnerKind: ClientKindStudio,
		Cmd: "/bin/engine", PID: 99999991, StartTicks: 123456, Retention: RetentionKeepOnExit,
		State: ServiceStateRunning, ExitAcked: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-dies-after-adopt", OwnerClientID: "studio-prev", OwnerKind: ClientKindStudio,
		Cmd: "/bin/engine", PID: 99999992, StartTicks: 654321, Retention: RetentionKeepOnExit,
		State: ServiceStateRunning, ExitAcked: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	var adoptedAlive atomic.Bool
	adoptedAlive.Store(true)
	ops := ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if pid == 99999992 && adoptedAlive.Load() {
				return 654321, nil
			}
			if pid == 99999991 || pid == 99999992 {
				return 0, os.ErrNotExist
			}
			return proctree.StartTicks(pid)
		},
	}

	_, c := startTestDaemonClient(t, Config{StateDir: stateDir, ProcessOps: ops, AdoptPollInterval: 30 * time.Millisecond}, "")

	deadOnAdopt := waitForServiceRecord(t, ctx, c, "svc-dead-on-adopt", func(r ServiceRecord) bool { return r.State == ServiceStateExited })
	if deadOnAdopt.ExitAcked || deadOnAdopt.ExitCode != nil {
		t.Fatalf("adoptPersistedServices must leave exit_acked=false: %+v", deadOnAdopt)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-dead-on-adopt", 99999991, 123456); err != nil || !ack {
		t.Fatalf("AckServiceExit(svc-dead-on-adopt) = (%v, %v)", ack, err)
	}
	adoptedAlive.Store(false)
	diesAfterAdopt := waitForServiceRecord(t, ctx, c, "svc-dies-after-adopt", func(r ServiceRecord) bool { return r.State == ServiceStateExited })
	if diesAfterAdopt.ExitAcked || diesAfterAdopt.ExitCode != nil {
		t.Fatalf("adoptLivenessLoop must leave exit_acked=false: %+v", diesAfterAdopt)
	}
	if ack, err := c.AckServiceExit(ctx, "svc-dies-after-adopt", 99999992, 654321); err != nil || !ack {
		t.Fatalf("AckServiceExit(svc-dies-after-adopt) = (%v, %v)", ack, err)
	}
}

func TestDiscardServiceSkipsWorkerSweepOnLaterRootExit(t *testing.T) {
	ctx := context.Background()
	var mismatchPID, workerPIDAtomic atomic.Int64
	var workerSignals atomic.Int32
	ops := ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if pid == mismatchPID.Load() {
				return 99999999, nil
			}
			return proctree.StartTicks(pid)
		},
		Signal: func(pid int64, sig os.Signal) error {
			if w := workerPIDAtomic.Load(); w > 0 && pid == w {
				workerSignals.Add(1)
			}
			return proctree.SignalPID(pid, sig)
		},
		DiscoverWorkers: proctree.FreshOps().DiscoverWorkers,
	}
	_, c := startTestDaemonClient(t, Config{ProcessOps: ops, AdoptPollInterval: 30 * time.Millisecond}, "studio-discard-worker")
	pidFile := filepath.Join(t.TempDir(), "worker.pid")
	exitFile := filepath.Join(t.TempDir(), "root.exit")
	rec, err := c.StartService(ctx, StartServiceParams{
		ServiceID: "svc-discard-worker", Family: "vllm", Cmd: os.Args[0],
		Args: []string{"-test.run=^TestLocalnodeProcTreeHelper$"},
		Env: []string{
			"INFERYARD_LOCALNODE_PROCTREE_HELPER=root_with_worker",
			"INFERYARD_PROCTREE_PID_FILE=" + pidFile,
			"INFERYARD_PROCTREE_EXIT_FILE=" + exitFile,
		},
		Retention: RetentionKeepOnExit,
	})
	if err != nil {
		t.Fatal(err)
	}
	wPID := waitForPIDFile(t, pidFile)
	wTicks, err := proctree.StartTicks(wPID)
	if err != nil || wTicks <= 0 {
		t.Fatalf("worker StartTicks(%d): %d, %v", wPID, wTicks, err)
	}
	workerPIDAtomic.Store(wPID)
	t.Cleanup(func() {
		_ = proctree.SignalPID(wPID, os.Kill)
		_ = proctree.SignalPID(rec.PID, os.Kill)
		waitProcessGone(t, wPID, wTicks)
	})
	waitForServiceRecord(t, ctx, c, "svc-discard-worker", func(r ServiceRecord) bool {
		return slices.ContainsFunc(r.Workers, func(w proctree.Identity) bool { return w.PID == wPID && w.StartTicks == wTicks })
	})
	mismatchPID.Store(rec.PID)
	if _, err := c.StopService(ctx, "svc-discard-worker"); err == nil || !strings.Contains(err.Error(), ErrIdentityUnverified.Error()) {
		t.Fatalf("expected ErrIdentityUnverified, got %v", err)
	}
	if _, err := c.DiscardService(ctx, "svc-discard-worker"); err != nil {
		t.Fatalf("DiscardService failed: %v", err)
	}
	mismatchPID.Store(0)
	if err := os.WriteFile(exitFile, []byte("exit"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitProcessGone(t, rec.PID, rec.StartTicks)
	time.Sleep(150 * time.Millisecond)
	alive, idErr := checkIdentity(ProcessOps{}, wPID, wTicks, true)
	if workerSignals.Load() != 0 || idErr != nil || !alive {
		t.Fatalf("discarded service swept worker on later root exit: signals=%d alive=%v err=%v", workerSignals.Load(), alive, idErr)
	}
}
