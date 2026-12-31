//go:build !windows

package localnode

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

	"inferyard/internal/supervisor/proctree"
)

func TestLocalnodeProcTreeUnixHelperEscapedWorker(_ *testing.T) {
	if os.Getenv("INFERYARD_LOCALNODE_TEST_ESCAPED_WORKER") != "1" {
		return
	}
	signal.Ignore(syscall.SIGTERM)
	if pidFile := os.Getenv("INFERYARD_LOCALNODE_TEST_ESCAPED_PID_FILE"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

func TestLocalnodeProcTreeUnixHelperRootSpawnsEscaped(_ *testing.T) {
	if os.Getenv("INFERYARD_LOCALNODE_TEST_ROOT_SPAWN_ESCAPED") != "1" {
		return
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)

	child := exec.Command(os.Args[0], "-test.run=^TestLocalnodeProcTreeUnixHelperEscapedWorker$")
	child.Env = append(os.Environ(), "INFERYARD_LOCALNODE_TEST_ESCAPED_WORKER=1")
	_ = proctree.IsolateProcess(child)
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	<-sigCh
	os.Exit(0)
}

func waitForUnixPIDFile(t *testing.T, pidFile string, timeout time.Duration) int64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil && strings.HasSuffix(string(raw), "\n") {
			if p, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && p > 0 {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("PID file %s not populated within %v", pidFile, timeout)
	return 0
}

func unixProcessMatches(pid, ticks int64) bool {
	if pid <= 0 || ticks <= 0 {
		return false
	}
	cur, err := proctree.StartTicks(pid)
	return err == nil && cur == ticks
}

func TestVerifyAndStopTreeUnixEdgeCases(t *testing.T) {
	t.Run("root_exits_on_sigterm_worker_ignores_sigterm", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "worker.pid")
		script := fmt.Sprintf(`(trap '' TERM; sleep 60) & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, pidFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		reaped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(reaped) }()

		var workerPID int64
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(int(workerPID), syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-reaped
		})

		workerPID = waitForUnixPIDFile(t, pidFile, 2*time.Second)
		time.Sleep(80 * time.Millisecond)

		rootPID := int64(cmd.Process.Pid)
		rootTicks, err := proctree.StartTicks(rootPID)
		if err != nil {
			t.Fatalf("StartTicks(root): %v", err)
		}
		workerTicks, err := proctree.StartTicks(workerPID)
		if err != nil {
			t.Fatalf("StartTicks(worker): %v", err)
		}

		if err := VerifyAndStopTree(ProcessOps{GracefulWait: 150 * time.Millisecond}, proctree.Identity{PID: rootPID, StartTicks: rootTicks}, nil, reaped); err != nil {
			t.Fatalf("VerifyAndStopTree: %v", err)
		}
		if unixProcessMatches(rootPID, rootTicks) {
			t.Fatalf("root PID %d still alive after VerifyAndStopTree", rootPID)
		}
		if unixProcessMatches(workerPID, workerTicks) {
			t.Fatalf("orphan worker PID %d still alive after VerifyAndStopTree", workerPID)
		}
	})

	t.Run("stale_table_cache", func(t *testing.T) {
		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "worker.pid")
		script := fmt.Sprintf(`while [ ! -f %q ]; do sleep 0.01; done; sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, goFile, pidFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		reaped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(reaped) }()

		var workerPID int64
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(int(workerPID), syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-reaped
		})

		rootPID := int64(cmd.Process.Pid)
		rootTicks, err := proctree.StartTicks(rootPID)
		if err != nil {
			t.Fatalf("StartTicks(root): %v", err)
		}

		proctree.InvalidateTableCache()
		if _, err := proctree.Table(); err != nil {
			t.Fatalf("warm proctree.Table(): %v", err)
		}

		if err := os.WriteFile(goFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		workerPID = waitForUnixPIDFile(t, pidFile, 800*time.Millisecond)
		workerTicks, err := proctree.StartTicks(workerPID)
		if err != nil {
			t.Fatalf("StartTicks(worker): %v", err)
		}

		start := time.Now()
		if err := VerifyAndStopTree(ProcessOps{GracefulWait: 2 * time.Second}, proctree.Identity{PID: rootPID, StartTicks: rootTicks}, nil, reaped); err != nil {
			t.Fatalf("VerifyAndStopTree: %v", err)
		}
		if unixProcessMatches(rootPID, rootTicks) {
			t.Fatalf("root PID %d still alive after VerifyAndStopTree", rootPID)
		}
		if unixProcessMatches(workerPID, workerTicks) {
			t.Fatalf("worker PID %d leaked due to stale Table() cache", workerPID)
		}
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("obedient worker shutdown took %v, expected fast return before 2s grace timeout", elapsed)
		}
	})

	t.Run("root_already_exited_kills_orphan", func(t *testing.T) {
		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "orphan.pid")
		script := fmt.Sprintf(`sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; while [ ! -f %q ]; do sleep 0.01; done; exit 0`, pidFile, goFile)
		cmd := exec.Command("/bin/sh", "-c", script)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root: %v", err)
		}
		rootPID := int64(cmd.Process.Pid)
		reaped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(reaped) }()

		var workerPID int64
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(int(workerPID), syscall.SIGKILL)
			}
			_ = syscall.Kill(-int(rootPID), syscall.SIGKILL)
			<-reaped
		})

		workerPID = waitForUnixPIDFile(t, pidFile, 2*time.Second)
		rootTicks, err := proctree.StartTicks(rootPID)
		if err != nil {
			t.Fatalf("StartTicks(root): %v", err)
		}
		workerTicks, err := proctree.StartTicks(workerPID)
		if err != nil {
			t.Fatalf("StartTicks(worker): %v", err)
		}
		if err := os.WriteFile(goFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		<-reaped

		if err := VerifyAndStopTree(ProcessOps{GracefulWait: 150 * time.Millisecond}, proctree.Identity{PID: rootPID, StartTicks: rootTicks}, nil, reaped); err != nil {
			t.Fatalf("VerifyAndStopTree: %v", err)
		}
		if unixProcessMatches(workerPID, workerTicks) {
			t.Fatalf("orphan worker PID %d survived after root already exited", workerPID)
		}
	})

	t.Run("worker_escapes_process_group_and_ignores_sigterm", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "escaped.pid")
		cmd := exec.Command(os.Args[0], "-test.run=^TestLocalnodeProcTreeUnixHelperRootSpawnsEscaped$")
		cmd.Env = append(os.Environ(),
			"INFERYARD_LOCALNODE_TEST_ROOT_SPAWN_ESCAPED=1",
			"INFERYARD_LOCALNODE_TEST_ESCAPED_PID_FILE="+pidFile,
		)
		_ = proctree.IsolateProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start root helper: %v", err)
		}
		reaped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(reaped) }()

		var workerPID int64
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(int(workerPID), syscall.SIGKILL)
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-reaped
		})

		workerPID = waitForUnixPIDFile(t, pidFile, 5*time.Second)
		rootPID := int64(cmd.Process.Pid)
		rootTicks, err := proctree.StartTicks(rootPID)
		if err != nil {
			t.Fatalf("StartTicks(root): %v", err)
		}
		workerTicks, err := proctree.StartTicks(workerPID)
		if err != nil {
			t.Fatalf("StartTicks(worker): %v", err)
		}
		if workerPGID, err := proctree.ReadGroup(workerPID); err != nil || workerPGID == rootPID {
			t.Fatalf("expected worker PGID != root PID %d, got (%d, %v)", rootPID, workerPGID, err)
		}

		if err := VerifyAndStopTree(ProcessOps{GracefulWait: 150 * time.Millisecond}, proctree.Identity{PID: rootPID, StartTicks: rootTicks}, nil, reaped); err != nil {
			t.Fatalf("VerifyAndStopTree: %v", err)
		}
		if unixProcessMatches(rootPID, rootTicks) {
			t.Fatalf("root PID %d still alive", rootPID)
		}
		if unixProcessMatches(workerPID, workerTicks) {
			t.Fatalf("escaped-PGID worker PID %d still alive after VerifyAndStopTree", workerPID)
		}
	})
}
