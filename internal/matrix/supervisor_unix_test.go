//go:build !windows

package matrix

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor/proctree"
)

func TestMatrixTerminateHelperEscapedWorker(t *testing.T) {
	if os.Getenv("INFERYARD_TEST_ESCAPED_WORKER") != "1" {
		return
	}
	// Ignore SIGTERM in a dedicated session/process group so only explicit PID SIGKILL stops us.
	signal.Ignore(syscall.SIGTERM)
	if pidFile := os.Getenv("INFERYARD_TEST_ESCAPED_PID_FILE"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

func waitForPIDFile(t *testing.T, pidFile string, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(raw), "\n") {
			if p, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && p > 0 {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("PID file %s not populated within %v", pidFile, timeout)
	return 0
}

func TestTerminateServiceTreeKillsOrphanWorkersAndBypassesTableCache(t *testing.T) {
	t.Run("root_exits_on_sigterm_worker_ignores_sigterm", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "worker.pid")
		script := fmt.Sprintf(`(trap '' TERM; sleep 60) & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, pidFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		exitedCh := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exitedCh) }()

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-exitedCh
		})

		workerPID = waitForPIDFile(t, pidFile, 2*time.Second)
		time.Sleep(80 * time.Millisecond)

		rootTicks, err := platforms.ProcessStartTicks(cmd.Process.Pid)
		if err != nil {
			t.Fatalf("ProcessStartTicks(root): %v", err)
		}
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}

		terminateServiceTree(cmd.Process.Pid, rootTicks, exitedCh, 150*time.Millisecond)

		if processIdentityMatches(cmd.Process.Pid, rootTicks) {
			t.Fatalf("root PID %d still alive after terminateServiceTree", cmd.Process.Pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("orphan worker PID %d still alive after terminateServiceTree", workerPID)
		}
	})

	t.Run("stale_table_cache_still_terminates_worker", func(t *testing.T) {
		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "worker.pid")
		script := fmt.Sprintf(`while [ ! -f %q ]; do sleep 0.01; done; sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, goFile, pidFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		exitedCh := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exitedCh) }()

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-exitedCh
		})

		rootTicks, err := platforms.ProcessStartTicks(cmd.Process.Pid)
		if err != nil {
			t.Fatalf("ProcessStartTicks(root): %v", err)
		}

		// Warm the 1s proctree.Table() cache BEFORE the worker is spawned.
		proctree.InvalidateTableCache()
		if _, err := proctree.Table(); err != nil {
			t.Fatalf("warm proctree.Table(): %v", err)
		}

		if err := os.WriteFile(goFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		workerPID = waitForPIDFile(t, pidFile, 800*time.Millisecond)
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}

		start := time.Now()
		terminateServiceTree(cmd.Process.Pid, rootTicks, exitedCh, 2*time.Second)

		if processIdentityMatches(cmd.Process.Pid, rootTicks) {
			t.Fatalf("root PID %d still alive after terminateServiceTree", cmd.Process.Pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("worker PID %d leaked due to stale Table() cache", workerPID)
		}
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("obedient worker shutdown took %v, expected fast return before 2s grace timeout", elapsed)
		}
	})

	t.Run("root_already_exited_kills_orphan_in_isolated_group", func(t *testing.T) {
		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "orphan.pid")
		script := fmt.Sprintf(`sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; while [ ! -f %q ]; do sleep 0.01; done; exit 0`, pidFile, goFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		rootPID := cmd.Process.Pid
		exitedCh := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exitedCh) }()

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			_ = syscall.Kill(-rootPID, syscall.SIGKILL)
			<-exitedCh
		})

		workerPID = waitForPIDFile(t, pidFile, 2*time.Second)
		rootTicks, err := platforms.ProcessStartTicks(rootPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(root): %v", err)
		}
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}
		// Release root and wait until it has already exited before terminateServiceTree is called.
		if err := os.WriteFile(goFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-exitedCh

		terminateServiceTree(rootPID, rootTicks, exitedCh, 150*time.Millisecond)

		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("orphan worker PID %d survived after root already exited", workerPID)
		}
	})

	t.Run("worker_escapes_process_group_and_ignores_sigterm", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "escaped.pid")
		cmd := exec.Command(os.Args[0], "-test.run=^TestMatrixTerminateHelperRootSpawnsEscaped$")
		cmd.Env = append(os.Environ(),
			"INFERYARD_TEST_ROOT_SPAWN_ESCAPED=1",
			"INFERYARD_TEST_ESCAPED_PID_FILE="+pidFile,
		)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root helper: %v", err)
		}
		exitedCh := make(chan struct{})
		go func() { _ = cmd.Wait(); close(exitedCh) }()

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-exitedCh
		})

		workerPID = waitForPIDFile(t, pidFile, 5*time.Second)
		rootTicks, err := platforms.ProcessStartTicks(cmd.Process.Pid)
		if err != nil {
			t.Fatalf("ProcessStartTicks(root): %v", err)
		}
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}
		// Verify worker truly escaped root's process group.
		if workerPGID, err := proctree.ReadGroup(int64(workerPID)); err != nil || workerPGID == int64(cmd.Process.Pid) {
			t.Fatalf("expected worker PGID != root PID %d, got (%d, %v)", cmd.Process.Pid, workerPGID, err)
		}

		terminateServiceTree(cmd.Process.Pid, rootTicks, exitedCh, 150*time.Millisecond)

		if processIdentityMatches(cmd.Process.Pid, rootTicks) {
			t.Fatalf("root PID %d still alive", cmd.Process.Pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("escaped-PGID worker PID %d still alive after terminateServiceTree", workerPID)
		}
	})
}

func TestMatrixTerminateHelperRootSpawnsEscaped(t *testing.T) {
	if os.Getenv("INFERYARD_TEST_ROOT_SPAWN_ESCAPED") != "1" {
		return
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)

	child := exec.Command(os.Args[0], "-test.run=^TestMatrixTerminateHelperEscapedWorker$")
	child.Env = append(os.Environ(), "INFERYARD_TEST_ESCAPED_WORKER=1")
	_ = proctree.IsolateProcess(child) // puts child in its own session/PGID != root
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	// Exit cleanly as soon as SIGTERM arrives, leaving the escaped child alive!
	<-sigCh
	os.Exit(0)
}
