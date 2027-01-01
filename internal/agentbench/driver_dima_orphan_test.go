//go:build darwin || linux

package agentbench

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDimaOrphanHelperProcess(_ *testing.T) {
	if os.Getenv("INFERYARD_TEST_DIMA_HELPER") != "1" {
		return
	}
	args := helperArgsAfterDoubleDash(os.Args)
	if len(args) > 0 && args[0] == "helper-daemon" {
		runHelperDetachedDaemon(args[1:])
		os.Exit(0)
	}
	runHelperFakeDimaCLI(args)
	os.Exit(0)
}

func helperArgsAfterDoubleDash(argv []string) []string {
	for i, arg := range argv {
		if arg == "--" {
			return argv[i+1:]
		}
	}
	return nil
}

func runHelperDetachedDaemon(args []string) {
	var rustHome, lockPath, pidFile, readyFile string
	var ignoreSigterm bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--home":
			if i+1 < len(args) {
				rustHome = args[i+1]
				i++
			}
		case "--lock":
			if i+1 < len(args) {
				lockPath = args[i+1]
				i++
			}
		case "--pid-file":
			if i+1 < len(args) {
				pidFile = args[i+1]
				i++
			}
		case "--ready-file":
			if i+1 < len(args) {
				readyFile = args[i+1]
				i++
			}
		case "--ignore-sigterm":
			ignoreSigterm = true
		}
	}
	if ignoreSigterm {
		signal.Ignore(syscall.SIGTERM)
	}
	if rustHome != "" {
		_ = os.MkdirAll(rustHome, 0o700)
		_ = os.WriteFile(filepath.Join(rustHome, "daemon.sock"), []byte("sock"), 0o600)
	}
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		os.Exit(2)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_SH); err != nil {
		os.Exit(3)
	}
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.WriteFile(readyFile, []byte("ready"), 0o600)
	select {}
}

func runHelperFakeDimaCLI(args []string) {
	var homeDir string
	var hasDaemon, hasStop, hasExec bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--home":
			if i+1 < len(args) {
				homeDir = args[i+1]
				i++
			}
		case "daemon":
			hasDaemon = true
		case "stop":
			hasStop = true
		case "exec":
			hasExec = true
		}
	}
	if hasDaemon && hasStop {
		if os.Getenv("INFERYARD_TEST_DIMA_STOP_MODE") == "fail" {
			_, _ = fmt.Fprintln(os.Stderr, "daemon draining: stop failed")
			os.Exit(1)
		}
		if raw, err := os.ReadFile(os.Getenv("INFERYARD_TEST_DIMA_PID_FILE")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		os.Exit(0)
	}
	if !hasExec {
		os.Exit(0)
	}
	if homeFile := os.Getenv("INFERYARD_TEST_DIMA_HOME_FILE"); homeFile != "" {
		_ = os.WriteFile(homeFile, []byte(homeDir), 0o600)
	}
	exe, err := os.Executable()
	if err != nil {
		os.Exit(4)
	}
	rustDir := filepath.Join(homeDir, "rust")
	if err := os.MkdirAll(rustDir, 0o700); err != nil {
		os.Exit(4)
	}
	daemonBin := filepath.Join(rustDir, "dimcode-server")
	_ = os.Remove(daemonBin)
	if err := os.Symlink(exe, daemonBin); err != nil {
		os.Exit(4)
	}
	daemonArgs := []string{
		"-test.run=^TestDimaOrphanHelperProcess$",
		"--",
		"helper-daemon",
		"--home", rustDir,
		"--product-home", homeDir,
		"--lock", os.Getenv("INFERYARD_TEST_DIMA_LOCK"),
		"--pid-file", os.Getenv("INFERYARD_TEST_DIMA_PID_FILE"),
		"--ready-file", os.Getenv("INFERYARD_TEST_DIMA_READY_FILE"),
	}
	if os.Getenv("INFERYARD_TEST_DIMA_IGNORE_SIGTERM") == "1" {
		daemonArgs = append(daemonArgs, "--ignore-sigterm")
	}
	daemonCmd := exec.Command(daemonBin, daemonArgs...)
	daemonCmd.Env = append(os.Environ(), "INFERYARD_TEST_DIMA_HELPER=1")
	daemonCmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := daemonCmd.Start(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "spawn helper daemon: %v\n", err)
		os.Exit(5)
	}
	readyFile := os.Getenv("INFERYARD_TEST_DIMA_READY_FILE")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(readyFile); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "helper daemon did not become ready")
		os.Exit(6)
	}
	_, _ = fmt.Fprintln(os.Stdout, `{"type":"done"}`)
	os.Exit(0)
}

func TestDimaDriverReapsOrphanDaemonAndReleasesUpdateLock(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}

	cases := []struct {
		name          string
		ignoreSigterm bool
	}{
		{name: "daemon_stop_fails_reaps_orphan_and_releases_lock", ignoreSigterm: false},
		{name: "daemon_ignores_sigterm_escalates_to_sigkill_and_releases_lock", ignoreSigterm: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scratch := t.TempDir()
			lockPath := filepath.Join(scratch, ".dimcode-update.lock")
			pidFile := filepath.Join(scratch, "daemon.pid")
			readyFile := filepath.Join(scratch, "daemon.ready")
			homeFile := filepath.Join(scratch, "daemon.home")
			runDir := filepath.Join(scratch, "run")
			wsDir := filepath.Join(scratch, "ws")
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatalf("mkdir runDir: %v", err)
			}
			if err := os.MkdirAll(wsDir, 0o755); err != nil {
				t.Fatalf("mkdir wsDir: %v", err)
			}

			t.Cleanup(func() {
				if raw, readErr := os.ReadFile(pidFile); readErr == nil {
					if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(raw))); parseErr == nil && pid > 0 {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			})

			ignoreVal := "0"
			if tc.ignoreSigterm {
				ignoreVal = "1"
			}
			fakeDima := filepath.Join(scratch, "fake-dima")
			wrapper := fmt.Sprintf(
				"#!/bin/sh\nINFERYARD_TEST_DIMA_HELPER=1 INFERYARD_TEST_DIMA_LOCK=%q INFERYARD_TEST_DIMA_PID_FILE=%q INFERYARD_TEST_DIMA_READY_FILE=%q INFERYARD_TEST_DIMA_HOME_FILE=%q INFERYARD_TEST_DIMA_STOP_MODE=fail INFERYARD_TEST_DIMA_IGNORE_SIGTERM=%q exec %q -test.run=^TestDimaOrphanHelperProcess$ -- \"$@\"\n",
				lockPath, pidFile, readyFile, homeFile, ignoreVal, testExe,
			)
			if err := os.WriteFile(fakeDima, []byte(wrapper), 0o755); err != nil {
				t.Fatalf("write fake-dima wrapper: %v", err)
			}

			drv := dimaDriver{}
			_, err := drv.Run(context.Background(), DriverRunRequest{
				BinaryPath:     fakeDima,
				RunDir:         runDir,
				WorkspaceDir:   wsDir,
				ProxyBaseURL:   "http://127.0.0.1:1/v1",
				ProxyAuthToken: "test-token",
				ServedModel:    "test-model",
				ContextTier:    Tier128K,
				InitialPrompt:  "hello",
				Timeout:        15 * time.Second,
			})
			if err != nil {
				t.Fatalf("dimaDriver.Run failed: %v", err)
			}

			rawPID, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatalf("expected detached daemon pid file: %v", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
			if err != nil || pid <= 0 {
				t.Fatalf("invalid detached daemon pid %q: %v", string(rawPID), err)
			}

			rawHome, err := os.ReadFile(homeFile)
			if err != nil {
				t.Fatalf("expected recorded dima home path: %v", err)
			}
			recordedHome := strings.TrimSpace(string(rawHome))

			if isHelperPIDAlive(pid) {
				_, statErr := os.Stat(recordedHome)
				t.Errorf("orphan daemon PID %d still alive after dimaDriver.Run returned (home %q stat=%v)", pid, recordedHome, statErr)
			}

			lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				t.Fatalf("open simulated update lock: %v", err)
			}
			defer lockFile.Close()
			if lockErr := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); lockErr != nil {
				t.Errorf("simulated .dimcode-update.lock is still held after dimaDriver.Run returned (dima update would fail): %v", lockErr)
			} else {
				_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
			}

			if _, statErr := os.Stat(recordedHome); !os.IsNotExist(statErr) {
				t.Errorf("isolated dima home %q was not cleaned up (stat=%v)", recordedHome, statErr)
			}
		})
	}
}

func isHelperPIDAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return false
	}
	if runtime.GOOS == "linux" {
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if err != nil {
			return false
		}
		if idx := strings.LastIndexByte(string(raw), ')'); idx >= 0 && idx+2 < len(raw) {
			fields := strings.Fields(string(raw[idx+2:]))
			if len(fields) > 0 && (fields[0] == "Z" || fields[0] == "X") {
				return false
			}
		}
	}
	return true
}
