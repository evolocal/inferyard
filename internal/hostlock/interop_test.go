package hostlock

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const hostlockHelperEnv = "INFERYARD_HOSTLOCK_TEST_HELPER"

// TestHostLockSubprocessHelper is re-exec'd by cross-process Go<->Go lock tests.
func TestHostLockSubprocessHelper(t *testing.T) {
	mode := os.Getenv(hostlockHelperEnv)
	if mode == "" {
		return
	}
	lockPath := os.Getenv("INFERYARD_HOSTLOCK_LOCK_PATH")
	statePath := os.Getenv("INFERYARD_HOSTLOCK_STATE_PATH")
	switch mode {
	case "try":
		lk, err := Acquire(lockPath, statePath)
		if err != nil {
			code := err.Error()
			if IsCode(err, ErrCodeLockHeld) {
				code = ErrCodeLockHeld
			}
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"acquired": false, "code": code})
			os.Exit(0)
		}
		st := lk.State()
		_ = lk.Release()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"acquired": true, "dirty": st.Dirty})
		os.Exit(0)
	case "hold":
		lk, err := Acquire(lockPath, statePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Println("LOCKED")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		_ = lk.Release()
		os.Exit(0)
	case "probe_loop":
		stop := make(chan struct{})
		go func() {
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			close(stop)
		}()
		fmt.Println("PROBING")
		for {
			select {
			case <-stop:
				os.Exit(0)
			default:
				_, _ = ProbeLock(lockPath)
				_ = CheckAdmission(lockPath, statePath)
			}
		}
	case "mark_dirty":
		lk, err := Acquire(lockPath, statePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		svc := ServiceProcess{
			PID: 610001, StartTicks: 999001,
			Workers: []WorkerProcess{{PID: 610002, StartTicks: 999002}},
		}
		if err := lk.AdmitLocalService(os.Getenv("INFERYARD_HOSTLOCK_SCOPE"), svc); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		tok, err := lk.MarkDirty("run-child-1", "http://127.0.0.1:9090", 610001, 999001, "req-child-1", "run")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		_ = lk.Release()
		fmt.Println(tok)
		os.Exit(0)
	case "verify_clean":
		lk, err := Acquire(lockPath, statePath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		st := lk.State()
		_ = lk.Release()
		if st.Dirty || st.DirtyToken != os.Getenv("INFERYARD_HOSTLOCK_TOKEN") || st.RunID != "run-child-1" ||
			st.LocalService == nil || st.LocalService.Service.PID != 610001 {
			fmt.Fprintf(os.Stderr, "unexpected state: %+v\n", st)
			os.Exit(3)
		}
		fmt.Println("OK")
		os.Exit(0)
	}
}

func helperCommand(mode, lockPath, statePath string, extraEnv ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostLockSubprocessHelper$")
	cmd.Env = append(os.Environ(),
		hostlockHelperEnv+"="+mode,
		"INFERYARD_HOSTLOCK_LOCK_PATH="+lockPath,
		"INFERYARD_HOSTLOCK_STATE_PATH="+statePath,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	return cmd
}

func runHelper(t *testing.T, mode, lockPath, statePath string, extraEnv ...string) (string, string, error) {
	t.Helper()
	cmd := helperCommand(mode, lockPath, statePath, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()), err
}

func TestInteropChildHoldsLockParentSeesBusyThenSucceeds(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	cmd := helperCommand("hold", lockPath, statePath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child lock holder: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			ready <- scanner.Text()
		} else {
			ready <- ""
		}
	}()
	select {
	case line := <-ready:
		if line != "LOCKED" {
			t.Fatalf("child failed before locking: line=%q stderr=%s", line, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for child HostLock; stderr=%s", stderr.String())
	}

	if _, err := Acquire(lockPath, statePath); !IsCode(err, ErrCodeLockHeld) {
		t.Fatalf("Parent Acquire while child holds lock got %v, want host_lock_held", err)
	}
	if adm := CheckAdmission(lockPath, statePath); adm.Allowed || adm.Reason != ErrCodeLockHeld {
		t.Fatalf("Parent CheckAdmission while child holds lock got %+v, want host_lock_held", adm)
	}

	_, _ = stdin.Write([]byte("RELEASE\n"))
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child lock holder exit error: %v\nstderr=%s", err, stderr.String())
	}

	if adm := CheckAdmission(lockPath, statePath); !adm.Allowed {
		t.Fatalf("expected Parent CheckAdmission allowed after child release, got %+v", adm)
	}
	lock, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Parent Acquire after child release failed: %v", err)
	}
	_ = lock.Release()
}

func TestInteropCrossProcessDirtyRecoveryAndSchemaValidation(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	token, stderr, err := runHelper(t, "mark_dirty", lockPath, statePath, "INFERYARD_HOSTLOCK_SCOPE="+testScopeSHA)
	if err != nil || len(token) != 32 {
		t.Fatalf("child mark_dirty failed: tok=%q err=%v stderr=%s", token, err, stderr)
	}

	st, err := ReadStateFile(statePath)
	if err != nil || !st.Dirty || st.DirtyToken != token || st.RunID != "run-child-1" || st.LocalService == nil {
		t.Fatalf("ReadStateFile mismatch: st=%+v err=%v", st, err)
	}
	if st.LocalService.Definition != "local-host-service.v1" || st.LocalService.ScopeSHA256 != testScopeSHA ||
		len(st.LocalService.Service.Workers) != 1 || st.LocalService.Service.Workers[0].PID != 610002 {
		t.Fatalf("unexpected LocalService state: %+v", st.LocalService)
	}
	if adm := CheckAdmission(lockPath, statePath); adm.Allowed || adm.Reason != "host_state_dirty" || adm.DirtyToken != token {
		t.Fatalf("CheckAdmission on dirty state = %+v", adm)
	}

	lock, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("Acquire dirty state: %v", err)
	}
	deadCheck := func(int64, int64) (bool, error) { return false, nil }
	if err := lock.VerifyManualRecovery(token, "recovered-by-parent", 620001, 999009, deadCheck); err != nil {
		_ = lock.Release()
		t.Fatalf("VerifyManualRecovery failed: %v", err)
	}
	if err := lock.MarkClean(); err != nil {
		_ = lock.Release()
		t.Fatalf("MarkClean failed: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("Release failed: %v", err)
	}

	out, stderr, err := runHelper(t, "verify_clean", lockPath, statePath, "INFERYARD_HOSTLOCK_TOKEN="+token)
	if err != nil || out != "OK" {
		t.Fatalf("child verify_clean failed: out=%q err=%v stderr=%s", out, err, stderr)
	}
}

func TestInteropCrossProcessProbeLoopDoesNotCauseFalseLockHeld(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, LockFileName)
	statePath := filepath.Join(dir, StateFileName)

	initLk, err := Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("init Acquire: %v", err)
	}
	if err := initLk.Release(); err != nil {
		t.Fatalf("init Release: %v", err)
	}

	const pollers = 3
	type proc struct {
		cmd   *exec.Cmd
		stdin interface{ Close() error }
	}
	procs := make([]proc, 0, pollers)
	t.Cleanup(func() {
		for _, p := range procs {
			_ = p.stdin.Close()
			if p.cmd.Process != nil {
				_ = p.cmd.Process.Kill()
				_, _ = p.cmd.Process.Wait()
			}
		}
	})

	for range pollers {
		cmd := helperCommand("probe_loop", lockPath, statePath)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("start probe_loop child: %v", err)
		}
		procs = append(procs, proc{cmd: cmd, stdin: stdin})
		ready := make(chan string, 1)
		go func() {
			scanner := bufio.NewScanner(stdout)
			if scanner.Scan() {
				ready <- scanner.Text()
			} else {
				ready <- ""
			}
		}()
		select {
		case line := <-ready:
			if line != "PROBING" {
				t.Fatalf("probe_loop child failed: line=%q", line)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for probe_loop child")
		}
	}

	const attempts = 150
	var falseLockHeld int
	for range attempts {
		lk, err := Acquire(lockPath, statePath)
		if err != nil {
			if IsCode(err, ErrCodeLockHeld) {
				falseLockHeld++
				continue
			}
			t.Fatalf("unexpected Acquire error under cross-process probes: %v", err)
		}
		if err := lk.Release(); err != nil {
			t.Fatalf("Release: %v", err)
		}
	}
	if falseLockHeld > 0 {
		t.Fatalf("cross-process read-only probes caused %d/%d Acquire calls to fail with host_lock_held", falseLockHeld, attempts)
	}

	for _, p := range procs {
		_ = p.stdin.Close()
	}
	for _, p := range procs {
		_ = p.cmd.Wait()
	}
	procs = nil
}
