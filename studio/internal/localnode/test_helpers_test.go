package localnode

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		runHelperChild()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runHelperChild() {
	if dumpPath := os.Getenv("HELPER_ENV_DUMP_FILE"); dumpPath != "" {
		_ = os.WriteFile(dumpPath, []byte(strings.Join(os.Environ(), "\n")), 0o600)
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case <-sigCh:
	case <-time.After(10 * time.Minute):
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	base := "/tmp"
	if runtime.GOOS == "windows" {
		base = ""
	}
	dir, err := os.MkdirTemp(base, "iyd-*")
	if err != nil {
		t.Fatalf("create short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func helperStartParams(t *testing.T, serviceID, retention string, acquireLease bool) StartServiceParams {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	return StartServiceParams{
		ServiceID:    serviceID,
		Cmd:          exe,
		Args:         []string{"-test.run=^$"},
		Env:          []string{"GO_WANT_HELPER_PROCESS=1"},
		Retention:    retention,
		AcquireLease: acquireLease,
	}
}

func mustDial(t *testing.T, sockPath string) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("dial %s: %v", sockPath, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func cleanupProcess(t *testing.T, pid, ticks int64) {
	t.Helper()
	t.Cleanup(func() {
		if pid <= 0 || ticks <= 0 {
			return
		}
		cur, err := proctree.StartTicks(pid)
		if err != nil || cur != ticks {
			return
		}
		_ = proctree.SignalPID(pid, os.Kill)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			next, err := proctree.StartTicks(pid)
			if errors.Is(err, os.ErrNotExist) || next != ticks {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

func assertProcessAlive(t *testing.T, pid, ticks int64) {
	t.Helper()
	cur, err := proctree.StartTicks(pid)
	if err != nil {
		t.Fatalf("expected pid=%d to be alive, read ticks failed: %v", pid, err)
	}
	if cur != ticks {
		t.Fatalf("pid=%d identity drifted: want ticks=%d got=%d", pid, ticks, cur)
	}
}

func waitProcessGone(t *testing.T, pid, ticks int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		cur, err := proctree.StartTicks(pid)
		if errors.Is(err, os.ErrNotExist) || (err == nil && cur != ticks) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process pid=%d ticks=%d still alive after %v", pid, ticks, timeout)
}
