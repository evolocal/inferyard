package localnode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func TestLocalnodeProcTreeHelper(_ *testing.T) {
	mode := os.Getenv("INFERYARD_LOCALNODE_PROCTREE_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "worker":
		time.Sleep(30 * time.Second)
	case "root_with_worker":
		child := exec.Command(os.Args[0], "-test.run=^TestLocalnodeProcTreeHelper$")
		child.Env = append(os.Environ(), "INFERYARD_LOCALNODE_PROCTREE_HELPER=worker")
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "spawn worker: %v\n", err)
			os.Exit(2)
		}
		if pidFile := os.Getenv("INFERYARD_PROCTREE_PID_FILE"); pidFile != "" {
			tmp := pidFile + ".tmp"
			_ = os.WriteFile(tmp, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
			_ = os.Rename(tmp, pidFile)
		}
		cwd, _ := os.Getwd()
		fmt.Printf("cwd=%s\nvllm_host_ip=%s\n", cwd, os.Getenv("VLLM_HOST_IP"))
		fmt.Fprintln(os.Stderr, "stderr_ok")
		exitFile := os.Getenv("INFERYARD_PROCTREE_EXIT_FILE")
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if exitFile != "" {
				if _, err := os.Stat(exitFile); err == nil {
					os.Exit(0)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		os.Exit(0)
	}
}

func waitForPIDFile(t *testing.T, path string) int64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			if pid, pErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); pErr == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for pid file %s", path)
	return 0
}

func waitProcessGone(t *testing.T, pid, ticks int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		alive, err := checkIdentity(ProcessOps{}, pid, ticks, true)
		if err == nil && !alive {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("process pid=%d ticks=%d still alive", pid, ticks)
}

func TestDaemonWorkerDiscoveryStopCrashSweepAndLaunchOptions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-proctree-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	sockPath := filepath.Join(stateDir, DefaultSocketName)

	d, err := Start(Config{
		StateDir:          stateDir,
		SocketPath:        sockPath,
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	cli, err := Dial(ctx, sockPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	if _, err := cli.RegisterClient(ctx, "studio-pt", ClientKindStudio); err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}

	workDir := filepath.Join(t.TempDir(), "svc-cwd")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantWorkDirInfo, err := os.Stat(workDir)
	if err != nil {
		t.Fatal(err)
	}
	pidFile1 := filepath.Join(t.TempDir(), "worker1.pid")
	logFile1 := filepath.Join(t.TempDir(), "logs", "svc1.log")

	rec1, err := cli.StartService(ctx, StartServiceParams{
		ServiceID:        "svc-tree-stop",
		Family:           "vllm",
		Cmd:              os.Args[0],
		Args:             []string{"-test.run=^TestLocalnodeProcTreeHelper$"},
		Env:              []string{"INFERYARD_LOCALNODE_PROCTREE_HELPER=root_with_worker", "INFERYARD_PROCTREE_PID_FILE=" + pidFile1},
		WorkingDirectory: workDir,
		LANAccess:        false,
		Retention:        RetentionKeepOnExit,
		LogFile:          logFile1,
	})
	if err != nil {
		t.Fatalf("StartService svc-tree-stop: %v", err)
	}
	t.Cleanup(func() { _, _ = cli.StopService(context.Background(), "svc-tree-stop") })
	worker1PID := waitForPIDFile(t, pidFile1)
	worker1Ticks, err := proctree.StartTicks(worker1PID)
	if err != nil || worker1Ticks <= 0 {
		t.Fatalf("worker1 StartTicks(%d): %d, %v", worker1PID, worker1Ticks, err)
	}
	t.Cleanup(func() { _ = proctree.SignalPID(worker1PID, os.Kill) })

	deadline := time.Now().Add(5 * time.Second)
	foundWorker := false
	for time.Now().Before(deadline) {
		svcs, lErr := cli.ListServices(ctx)
		if lErr == nil {
			for _, s := range svcs {
				if s.ServiceID == "svc-tree-stop" {
					for _, w := range s.Workers {
						if w.PID == worker1PID && w.StartTicks == worker1Ticks {
							foundWorker = true
						}
					}
				}
			}
		}
		if foundWorker {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !foundWorker {
		t.Fatalf("daemon did not discover and persist worker pid=%d", worker1PID)
	}

	rawLog, err := os.ReadFile(logFile1)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	logText := string(rawLog)
	gotCWD := ""
	for _, line := range strings.Split(strings.ReplaceAll(logText, "\r\n", "\n"), "\n") {
		if v, ok := strings.CutPrefix(line, "cwd="); ok {
			gotCWD = strings.TrimSpace(v)
			break
		}
	}
	gotCWDInfo, statErr := os.Stat(gotCWD)
	if statErr != nil || !os.SameFile(gotCWDInfo, wantWorkDirInfo) || !strings.Contains(logText, "vllm_host_ip=127.0.0.1") || !strings.Contains(logText, "stderr_ok") {
		t.Fatalf("unexpected service log output (gotCWD=%q statErr=%v):\n%s", gotCWD, statErr, logText)
	}

	if _, err := cli.StopService(ctx, "svc-tree-stop"); err != nil {
		t.Fatalf("StopService svc-tree-stop: %v", err)
	}
	waitProcessGone(t, rec1.PID, rec1.StartTicks)
	waitProcessGone(t, worker1PID, worker1Ticks)

	pidFile2 := filepath.Join(t.TempDir(), "worker2.pid")
	exitFile2 := filepath.Join(t.TempDir(), "exit2.flag")
	logFile2 := filepath.Join(t.TempDir(), "logs", "svc2.log")
	rec2, err := cli.StartService(ctx, StartServiceParams{
		ServiceID: "svc-crash-sweep",
		Family:    "vllm",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestLocalnodeProcTreeHelper$"},
		Env: []string{
			"INFERYARD_LOCALNODE_PROCTREE_HELPER=root_with_worker",
			"INFERYARD_PROCTREE_PID_FILE=" + pidFile2,
			"INFERYARD_PROCTREE_EXIT_FILE=" + exitFile2,
		},
		LANAccess: true,
		Retention: RetentionKeepOnExit,
		LogFile:   logFile2,
	})
	if err != nil {
		t.Fatalf("StartService svc-crash-sweep: %v", err)
	}
	worker2PID := waitForPIDFile(t, pidFile2)
	worker2Ticks, err := proctree.StartTicks(worker2PID)
	if err != nil || worker2Ticks <= 0 {
		t.Fatalf("worker2 StartTicks(%d): %d, %v", worker2PID, worker2Ticks, err)
	}
	t.Cleanup(func() { _ = proctree.SignalPID(worker2PID, os.Kill) })

	deadline2 := time.Now().Add(5 * time.Second)
	foundWorker2 := false
	for time.Now().Before(deadline2) {
		if svcs, lErr := cli.ListServices(ctx); lErr == nil {
			for _, s := range svcs {
				if s.ServiceID == "svc-crash-sweep" {
					for _, w := range s.Workers {
						if w.PID == worker2PID && w.StartTicks == worker2Ticks {
							foundWorker2 = true
						}
					}
				}
			}
		}
		if foundWorker2 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !foundWorker2 {
		t.Fatalf("daemon did not discover worker2 pid=%d before root exit", worker2PID)
	}

	if err := os.WriteFile(exitFile2, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitProcessGone(t, rec2.PID, rec2.StartTicks)
	waitProcessGone(t, worker2PID, worker2Ticks)

	rawLog2, err := os.ReadFile(logFile2)
	if err != nil {
		t.Fatalf("read logFile2: %v", err)
	}
	if strings.Contains(string(rawLog2), "vllm_host_ip=127.0.0.1") {
		t.Fatalf("LANAccess=true must not inject VLLM_HOST_IP=127.0.0.1, got:\n%s", string(rawLog2))
	}
}

func TestAdoptDeadRootSweepsPersistedVerifiedWorkers(t *testing.T) {
	ctx := context.Background()
	stateDir, err := os.MkdirTemp("", "ln-adopt-sweep-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	workerCmd := exec.Command(os.Args[0], "-test.run=^TestLocalnodeProcTreeHelper$")
	workerCmd.Env = append(os.Environ(), "INFERYARD_LOCALNODE_PROCTREE_HELPER=worker")
	if err := workerCmd.Start(); err != nil {
		t.Fatalf("start orphan worker: %v", err)
	}
	wPID := int64(workerCmd.Process.Pid)
	t.Cleanup(func() {
		_ = proctree.SignalPID(wPID, os.Kill)
		_ = workerCmd.Wait()
	})
	wTicks, err := proctree.StartTicks(wPID)
	if err != nil || wTicks <= 0 {
		t.Fatalf("worker StartTicks(%d): %d, %v", wPID, wTicks, err)
	}

	st, err := OpenStore(filepath.Join(stateDir, DefaultDBName))
	if err != nil {
		t.Fatal(err)
	}
	now := nowRFC3339()
	if err := st.UpsertService(ctx, ServiceRecord{
		ServiceID:     "svc-dead-root",
		OwnerClientID: "studio-prev",
		OwnerKind:     ClientKindStudio,
		Cmd:           os.Args[0],
		Args:          []string{"-v"},
		PID:           99999999,
		StartTicks:    12345,
		Retention:     RetentionKeepOnExit,
		State:         ServiceStateRunning,
		Workers:       []proctree.Identity{{PID: wPID, StartTicks: wTicks}},
		CreatedAt:     now,
		UpdatedAt:     now,
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.UpdateServiceWorkersIfMatch(ctx, "svc-dead-root", 99999999, 99999, nil, now); err != nil || ok {
		t.Fatalf("UpdateServiceWorkersIfMatch mismatch unexpectedly updated: (%v, %v)", ok, err)
	}
	_ = st.Close()

	d, err := Start(Config{
		StateDir:          stateDir,
		SocketPath:        filepath.Join(stateDir, DefaultSocketName),
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Start daemon for adopt sweep: %v", err)
	}
	defer func() { _ = d.Close() }()

	waitProcessGone(t, wPID, wTicks)
	got, found, err := d.Store().GetService(ctx, "svc-dead-root")
	if err != nil || !found || got.State != ServiceStateExited || len(got.Workers) != 0 {
		t.Fatalf("unexpected adopted dead-root record: found=%v rec=%+v err=%v", found, got, err)
	}
}

func TestOpenServiceLogFileTightensModeAndRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "existing.log")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := openServiceLogFile(logPath)
	if err != nil {
		t.Fatalf("openServiceLogFile existing: %v", err)
	}
	_ = f.Close()
	if runtime.GOOS != "windows" {
		st, err := os.Stat(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("expected tightened mode 0600, got %o", st.Mode().Perm())
		}
		linkPath := filepath.Join(dir, "link.log")
		if err := os.Symlink(logPath, linkPath); err != nil {
			t.Fatal(err)
		}
		if lf, err := openServiceLogFile(linkPath); err == nil {
			_ = lf.Close()
			t.Fatalf("expected symlink log path rejected")
		}
	}
}

func TestCheckIdentityTreatsESRCHAsGone(t *testing.T) {
	alive, err := checkIdentity(ProcessOps{
		ReadTicks: func(_ int64) (int64, error) { return 0, syscall.ESRCH },
	}, 4242, 100, false)
	if err != nil || alive {
		t.Fatalf("checkIdentity(ESRCH) = (%v, %v), want (false, nil)", alive, err)
	}
}

func TestVerifyAndStopHandlesPermissionDeniedDuringExit(t *testing.T) {
	var calls atomic.Int32
	opsExit := ProcessOps{
		ReadTicks: func(_ int64) (int64, error) {
			if calls.Add(1) <= 3 {
				return 1111, nil
			}
			return 0, os.ErrNotExist
		},
		Signal: func(_ int64, _ os.Signal) error {
			return fmt.Errorf("TerminateProcess: %w", os.ErrPermission)
		},
		GracefulWait: 200 * time.Millisecond,
	}
	if err := VerifyAndStop(opsExit, 1712, 1111, nil); err != nil {
		t.Fatalf("expected nil when dying process finishes after permission error, got %v", err)
	}

	opsAlive := ProcessOps{
		ReadTicks: func(_ int64) (int64, error) { return 1111, nil },
		Signal: func(_ int64, _ os.Signal) error {
			return fmt.Errorf("TerminateProcess: %w", os.ErrPermission)
		},
		GracefulWait: 40 * time.Millisecond,
	}
	if err := VerifyAndStop(opsAlive, 1713, 1111, nil); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission error when process stays alive, got %v", err)
	}
}
