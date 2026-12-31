//go:build !windows

package matrix

import (
	"context"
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

func TestMatrixTerminateHelperEscapedWorker(_ *testing.T) {
	if os.Getenv("INFERYARD_TEST_ESCAPED_WORKER") != "1" {
		return
	}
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

func waitUntilProcessGone(pid int, ticks int64, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processIdentityMatches(pid, ticks) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return !processIdentityMatches(pid, ticks)
}

func startSupervisorRawProcess(t *testing.T, sup *ServiceSupervisor, argv []string, env map[string]any) *managedService {
	t.Helper()
	port, err := allocateFreeLoopbackPort()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := sup.startProcess(context.Background(), map[string]any{
		"port": port,
		"plan": map[string]any{
			"argv":        argv,
			"environment": env,
			"endpoint":    fmt.Sprintf("http://127.0.0.1:%d", port),
			"family":      "llama-cpp",
		},
	})
	if err != nil {
		t.Fatalf("startProcess: %v", err)
	}
	return svc
}

func TestTerminateServiceTreeKillsOrphanWorkersAndBypassesTableCache(t *testing.T) {
	t.Run("root_exits_on_sigterm_worker_ignores_sigterm", func(t *testing.T) {
		sup, err := NewServiceSupervisor(t.TempDir(), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sup.Close() })

		pidFile := filepath.Join(t.TempDir(), "worker.pid")
		script := fmt.Sprintf(`(trap '' TERM; sleep 60) & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, pidFile)
		svc := startSupervisorRawProcess(t, sup, []string{"/bin/sh", "-c", script}, nil)

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			if svc.pid > 0 {
				_ = syscall.Kill(-svc.pid, syscall.SIGKILL)
			}
		})

		workerPID = waitForPIDFile(t, pidFile, 2*time.Second)
		time.Sleep(80 * time.Millisecond)

		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}

		if err := sup.Stop(svc.id); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		if processIdentityMatches(svc.pid, svc.startTicks) {
			t.Fatalf("root PID %d still alive after Stop", svc.pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("orphan worker PID %d still alive after Stop", workerPID)
		}
	})

	t.Run("stale_table_cache_still_terminates_worker", func(t *testing.T) {
		sup, err := NewServiceSupervisor(t.TempDir(), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sup.Close() })

		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "worker.pid")
		script := fmt.Sprintf(`while [ ! -f %q ]; do sleep 0.01; done; sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; trap 'exit 0' TERM; while true; do sleep 0.05; done`, goFile, pidFile)
		svc := startSupervisorRawProcess(t, sup, []string{"/bin/sh", "-c", script}, nil)

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			if svc.pid > 0 {
				_ = syscall.Kill(-svc.pid, syscall.SIGKILL)
			}
		})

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
		if err := sup.Stop(svc.id); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		if processIdentityMatches(svc.pid, svc.startTicks) {
			t.Fatalf("root PID %d still alive after Stop", svc.pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("worker PID %d leaked due to stale Table() cache", workerPID)
		}
		if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
			t.Fatalf("obedient worker shutdown took %v, expected fast return before grace timeout", elapsed)
		}
	})

	t.Run("root_already_exited_kills_orphan_in_isolated_group", func(t *testing.T) {
		sup, err := NewServiceSupervisor(t.TempDir(), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sup.Close() })

		tmpDir := t.TempDir()
		goFile := filepath.Join(tmpDir, "go")
		pidFile := filepath.Join(tmpDir, "orphan.pid")
		script := fmt.Sprintf(`sleep 60 </dev/null >/dev/null 2>&1 & echo $! > %q; while [ ! -f %q ]; do sleep 0.01; done; exit 0`, pidFile, goFile)
		svc := startSupervisorRawProcess(t, sup, []string{"/bin/sh", "-c", script}, nil)

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			if svc.pid > 0 {
				_ = syscall.Kill(-svc.pid, syscall.SIGKILL)
			}
		})

		workerPID = waitForPIDFile(t, pidFile, 2*time.Second)
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}
		if err := os.WriteFile(goFile, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !waitUntilProcessGone(svc.pid, svc.startTicks, 3*time.Second) {
			t.Fatalf("root PID %d did not exit", svc.pid)
		}

		if err := sup.Stop(svc.id); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		if !waitUntilProcessGone(workerPID, workerTicks, 3*time.Second) {
			t.Fatalf("orphan worker PID %d survived after root already exited", workerPID)
		}
	})

	t.Run("worker_escapes_process_group_and_ignores_sigterm", func(t *testing.T) {
		sup, err := NewServiceSupervisor(t.TempDir(), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sup.Close() })

		pidFile := filepath.Join(t.TempDir(), "escaped.pid")
		svc := startSupervisorRawProcess(t, sup, []string{os.Args[0], "-test.run=^TestMatrixTerminateHelperRootSpawnsEscaped$"}, map[string]any{
			"INFERYARD_TEST_ROOT_SPAWN_ESCAPED": "1",
			"INFERYARD_TEST_ESCAPED_PID_FILE":   pidFile,
		})

		var workerPID int
		t.Cleanup(func() {
			if workerPID > 0 {
				_ = syscall.Kill(workerPID, syscall.SIGKILL)
			}
			if svc.pid > 0 {
				_ = syscall.Kill(-svc.pid, syscall.SIGKILL)
			}
		})

		workerPID = waitForPIDFile(t, pidFile, 5*time.Second)
		workerTicks, err := platforms.ProcessStartTicks(workerPID)
		if err != nil {
			t.Fatalf("ProcessStartTicks(worker): %v", err)
		}
		if workerPGID, err := proctree.ReadGroup(int64(workerPID)); err != nil || workerPGID == int64(svc.pid) {
			t.Fatalf("expected worker PGID != root PID %d, got (%d, %v)", svc.pid, workerPGID, err)
		}

		if err := sup.Stop(svc.id); err != nil {
			t.Fatalf("Stop: %v", err)
		}

		if processIdentityMatches(svc.pid, svc.startTicks) {
			t.Fatalf("root PID %d still alive", svc.pid)
		}
		if processIdentityMatches(workerPID, workerTicks) {
			t.Fatalf("escaped-PGID worker PID %d still alive after Stop", workerPID)
		}
	})
}

func TestMatrixTerminateHelperRootSpawnsEscaped(_ *testing.T) {
	if os.Getenv("INFERYARD_TEST_ROOT_SPAWN_ESCAPED") != "1" {
		return
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)

	child := exec.Command(os.Args[0], "-test.run=^TestMatrixTerminateHelperEscapedWorker$")
	child.Env = append(os.Environ(), "INFERYARD_TEST_ESCAPED_WORKER=1")
	_ = proctree.IsolateProcess(child)
	if err := child.Start(); err != nil {
		os.Exit(2)
	}
	<-sigCh
	os.Exit(0)
}
