package localnode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestConcurrentStartSameServiceIDSingleProcess(t *testing.T) {
	dir := shortTempDir(t)
	var isolateCalls atomic.Int32

	d, err := Start(Config{
		StateDir: dir,
		ProcessOps: ProcessOps{
			Isolate: func(cmd *exec.Cmd) error {
				isolateCalls.Add(1)
				return proctree.IsolateProcess(cmd)
			},
		},
	})
	if err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	defer func() { _ = d.Close() }()

	bg := context.Background()
	c1 := mustDial(t, d.SocketPath())
	c2 := mustDial(t, d.SocketPath())
	if _, err := c1.RegisterClient(bg, "client-a", ClientKindStudio); err != nil {
		t.Fatalf("register client-a: %v", err)
	}
	if _, err := c2.RegisterClient(bg, "client-b", ClientKindCLI); err != nil {
		t.Fatalf("register client-b: %v", err)
	}

	for iter := range 5 {
		serviceID := fmt.Sprintf("svc-race-%d", iter)
		beforeSpawns := isolateCalls.Load()
		params := helperStartParams(t, serviceID, RetentionKeepOnExit, false)

		type startOutcome struct {
			rec ServiceRecord
			err error
		}
		outcomes := make([]startOutcome, 2)
		ready := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		for idx, client := range []*Client{c1, c2} {
			go func(i int, cl *Client) {
				defer wg.Done()
				<-ready
				rec, startErr := cl.StartService(bg, params)
				outcomes[i] = startOutcome{rec: rec, err: startErr}
			}(idx, client)
		}
		close(ready)
		wg.Wait()

		var winner *ServiceRecord
		var loserErr error
		for i := range outcomes {
			if outcomes[i].err == nil {
				if winner != nil {
					t.Fatalf("iter %d: both concurrent starts succeeded: %+v vs %+v", iter, *winner, outcomes[i].rec)
				}
				rec := outcomes[i].rec
				winner = &rec
			} else {
				loserErr = outcomes[i].err
			}
		}
		if winner == nil || loserErr == nil {
			t.Fatalf("iter %d: want 1 winner and 1 loser, got outcomes=%+v", iter, outcomes)
		}
		cleanupProcess(t, winner.PID, winner.StartTicks)

		if !strings.Contains(loserErr.Error(), ErrServiceStarting.Error()) &&
			!strings.Contains(loserErr.Error(), ErrServiceAlreadyRunning.Error()) {
			t.Fatalf("iter %d: expected service_starting or service_already_running, got %v", iter, loserErr)
		}
		if spawnedDelta := isolateCalls.Load() - beforeSpawns; spawnedDelta != 1 {
			t.Fatalf("iter %d: expected exactly 1 spawned child process, got %d", iter, spawnedDelta)
		}
		assertProcessAlive(t, winner.PID, winner.StartTicks)

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		stored, found, err := d.Store().GetService(ctx, serviceID)
		cancel()
		if err != nil || !found {
			t.Fatalf("iter %d: SQLite lookup failed found=%v err=%v", iter, found, err)
		}
		if stored.PID != winner.PID || stored.StartTicks != winner.StartTicks || stored.State != ServiceStateRunning {
			t.Fatalf("iter %d: SQLite row mismatch want pid=%d ticks=%d running, got %+v", iter, winner.PID, winner.StartTicks, stored)
		}

		stopped, err := c1.StopService(bg, serviceID)
		if err != nil || stopped.State != ServiceStateStopped {
			t.Fatalf("iter %d: stop service failed rec=%+v err=%v", iter, stopped, err)
		}
		waitProcessGone(t, winner.PID, winner.StartTicks, 3*time.Second)
	}

	t.Run("OrphanCleanupOnDBPersistFailure", func(t *testing.T) {
		failDir := shortTempDir(t)
		var lastSpawnPID atomic.Int64
		var lastSpawnTicks atomic.Int64

		dFail, err := Start(Config{
			StateDir: failDir,
			ProcessOps: ProcessOps{
				ReadTicks: func(pid int64) (int64, error) {
					ticks, readErr := proctree.StartTicks(pid)
					if readErr == nil && pid != int64(os.Getpid()) {
						lastSpawnPID.Store(pid)
						lastSpawnTicks.Store(ticks)
					}
					return ticks, readErr
				},
			},
		})
		if err != nil {
			t.Fatalf("start daemon: %v", err)
		}
		defer func() { _ = dFail.Close() }()

		cl := mustDial(t, dFail.SocketPath())
		if _, err := cl.RegisterClient(bg, "client-fail", ClientKindCLI); err != nil {
			t.Fatalf("register: %v", err)
		}
		if err := dFail.Store().Close(); err != nil {
			t.Fatalf("close store to force persist error: %v", err)
		}
		if _, err := cl.StartService(bg, helperStartParams(t, "svc-persist-fail", RetentionKeepOnExit, false)); err == nil {
			t.Fatal("expected StartService to fail when SQLite store is closed")
		}
		pid := lastSpawnPID.Load()
		ticks := lastSpawnTicks.Load()
		if pid <= 0 || ticks <= 0 {
			t.Fatalf("expected child spawn before DB failure, got pid=%d ticks=%d", pid, ticks)
		}
		waitProcessGone(t, pid, ticks, 3*time.Second)
		dFail.mu.Lock()
		_, stillReserved := dFail.starting["svc-persist-fail"]
		dFail.mu.Unlock()
		if stillReserved {
			t.Fatal("starting reservation leaked after persist failure")
		}
	})
}

func TestSingleInstanceLockAndSocketPermissions(t *testing.T) {
	dir := shortTempDir(t)
	d1, err := Start(Config{StateDir: dir})
	if err != nil {
		t.Fatalf("start daemon #1: %v", err)
	}
	defer func() { _ = d1.Close() }()

	if runtime.GOOS != "windows" {
		assertModePerm(t, dir, 0o700)
		assertModePerm(t, filepath.Join(dir, DefaultLockName), 0o600)
		assertModePerm(t, d1.SocketPath(), 0o600)
	}

	// Competing daemon must exit with ErrAlreadyRunning before touching DB or socket.
	if d2, err := Start(Config{StateDir: dir}); !errors.Is(err, ErrAlreadyRunning) {
		if d2 != nil {
			_ = d2.Close()
		}
		t.Fatalf("expected ErrAlreadyRunning for competing daemon, got %v", err)
	}

	c := mustDial(t, d1.SocketPath())
	ping, err := c.Ping(context.Background())
	if err != nil || ping.DBIntegrity != "ok" {
		t.Fatalf("primary daemon disrupted by competing attempt: ping=%+v err=%v", ping, err)
	}

	// Verify lock-first guarantee: when node.lock is held, Start must NOT unlink node.sock or open node.db.
	lockedDir := shortTempDir(t)
	heldLock, err := AcquireInstanceLock(lockedDir)
	if err != nil {
		t.Fatalf("pre-acquire instance lock: %v", err)
	}
	defer func() { _ = heldLock.Close() }()

	sentinelSock := filepath.Join(lockedDir, DefaultSocketName)
	if err := os.WriteFile(sentinelSock, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write sentinel sock: %v", err)
	}
	if d3, err := Start(Config{StateDir: lockedDir}); !errors.Is(err, ErrAlreadyRunning) {
		if d3 != nil {
			_ = d3.Close()
		}
		t.Fatalf("expected ErrAlreadyRunning when lock pre-held, got %v", err)
	}
	if _, err := os.Stat(sentinelSock); err != nil {
		t.Fatalf("competing Start must not unlink socket before acquiring lock: %v", err)
	}
	if _, err := os.Stat(filepath.Join(lockedDir, DefaultDBName)); !os.IsNotExist(err) {
		t.Fatalf("competing Start must not create node.db before acquiring lock: err=%v", err)
	}

	// Reject sun_path >= 104 bytes on Unix (or >= 108 on Windows).
	longDir := shortTempDir(t)
	longSock := filepath.Join(longDir, strings.Repeat("s", 110)+".sock")
	if d4, err := Start(Config{StateDir: longDir, SocketPath: longSock}); !errors.Is(err, ErrSocketPathTooLong) {
		if d4 != nil {
			_ = d4.Close()
		}
		t.Fatalf("expected ErrSocketPathTooLong for %d-byte socket path, got %v", len(longSock), err)
	}
}

func assertModePerm(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s perm = %#o, want %#o", path, got, want)
	}
}
