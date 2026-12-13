package platforms

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func TestLiveProcHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_LIVE_PROC_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "sleep":
		fmt.Printf("READY %d\n", os.Getpid())
		_, _ = io.ReadAll(os.Stdin)
	case "listen":
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			os.Exit(2)
		}
		defer ln.Close()
		fmt.Printf("READY %d %d\n", os.Getpid(), ln.Addr().(*net.TCPAddr).Port)
		_, _ = io.ReadAll(os.Stdin)
	case "tree-root", "tree-child":
		next := "tree-child"
		if mode == "tree-child" {
			next = "sleep"
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestLiveProcHelperProcess$", "--", "role", next)
		cmd.Env = append(os.Environ(), "GO_LIVE_PROC_HELPER_MODE="+next)
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			os.Exit(4)
		}
		line, err := bufio.NewReader(out).ReadString('\n')
		if err != nil {
			_ = in.Close()
			_ = cmd.Process.Kill()
			os.Exit(5)
		}
		fmt.Printf("NODE %d %s", os.Getpid(), line)
		_, _ = io.ReadAll(os.Stdin)
		_ = in.Close()
		_ = cmd.Wait()
	}
	os.Exit(0)
}

func startLiveProcHelper(t *testing.T, mode, dir string, extra ...string) (*exec.Cmd, io.WriteCloser, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestLiveProcHelperProcess$", "--"}, extra...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GO_LIVE_PROC_HELPER_MODE="+mode)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper (%s): %v", mode, err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("helper (%s) ready: %v", mode, err)
	}
	return cmd, in, strings.TrimSpace(line)
}

func TestLiveProcStartTicks(t *testing.T) {
	pid := os.Getpid()
	t1, err := ProcessStartTicks(pid)
	if err != nil || t1 <= 0 {
		t.Fatalf("self ticks=%d err=%v", t1, err)
	}
	if t2, err := ProcessStartTicks(pid); err != nil || t2 != t1 {
		t.Fatalf("unstable ticks: %d vs %d (%v)", t1, t2, err)
	}
	for _, bad := range []int{0, -1, -9999} {
		if _, err := ProcessStartTicks(bad); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pid %d want ErrNotExist, got %v", bad, err)
		}
	}
	cmd, stdin, _ := startLiveProcHelper(t, "sleep", t.TempDir())
	childPID := cmd.Process.Pid
	childTicks, err := ProcessStartTicks(childPID)
	if err != nil || childTicks <= 0 {
		t.Fatalf("child ticks=%d err=%v", childTicks, err)
	}
	if childTicks2, err := ProcessStartTicks(childPID); err != nil || childTicks2 != childTicks {
		t.Fatalf("unstable child ticks: %d vs %d (%v)", childTicks, childTicks2, err)
	}
	_ = stdin.Close()
	_ = cmd.Wait()
	if _, err := ProcessStartTicks(childPID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("exited pid want ErrNotExist, got %v", err)
	}
}

func TestLiveProcInspectSelfAndChild(t *testing.T) {
	selfPID := os.Getpid()
	snap, err := InspectLiveProcess(selfPID)
	if err != nil {
		t.Fatalf("InspectLiveProcess(self): %v", err)
	}
	wantTicks, _ := ProcessStartTicks(selfPID)
	rawWD, _ := os.Getwd()
	wantCWD, _ := evidence.ResolvePathStrict(rawWD)
	if snap.PID != selfPID || snap.StartTicks != wantTicks || snap.CWD != wantCWD || !snap.SameUser || snap.Executable == "" || len(snap.Argv) == 0 {
		t.Fatalf("unexpected self snapshot: %+v", snap)
	}
	if runtime.GOOS != "windows" && (snap.UID == nil || *snap.UID != os.Getuid()) {
		t.Fatalf("unexpected unix UID: %v", snap.UID)
	}

	base := t.TempDir()
	realDir := filepath.Join(base, " real dir with spaces")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	childDir := realDir
	if runtime.GOOS != "windows" {
		if link := filepath.Join(base, "cwd-link"); os.Symlink(realDir, link) == nil {
			childDir = link
		}
	}
	wantDir, _ := evidence.ResolvePathStrict(realDir)
	cmd, stdin, _ := startLiveProcHelper(t, "sleep", childDir, "arg with spaces", " trailing space ")
	cSnap, err := InspectLiveProcess(cmd.Process.Pid)
	if err != nil || cSnap.PID != cmd.Process.Pid || !cSnap.SameUser || cSnap.CWD != wantDir {
		t.Fatalf("child snapshot: %+v err=%v want cwd=%q", cSnap, err, wantDir)
	}
	if n := len(cSnap.Argv); n < 2 || cSnap.Argv[n-2] != "arg with spaces" || cSnap.Argv[n-1] != " trailing space " {
		t.Fatalf("child argv spaces not preserved: %q", cSnap.Argv)
	}
	_ = stdin.Close()
	_ = cmd.Wait()
	for _, bad := range []int{0, -5, cmd.Process.Pid} {
		if _, err := InspectLiveProcess(bad); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("InspectLiveProcess(%d) want ErrNotExist, got %v", bad, err)
		}
	}
}

func TestLiveProcVerifyTCPListenerOwner(t *testing.T) {
	selfPID := os.Getpid()
	assertOwn := func(host string, port, root int, kids bool, wantPID int) {
		t.Helper()
		owner, ident, err := VerifyTCPListenerOwner(host, port, root, kids)
		want := fmt.Sprintf("tcp://%s:%d/pid:%d", host, port, wantPID)
		if err != nil || owner != wantPID || ident != want {
			t.Fatalf("Verify(%s:%d, root=%d, kids=%v) = (%d, %q, %v), want (%d, %q)", host, port, root, kids, owner, ident, err, wantPID, want)
		}
	}

	ln4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp4: %v", err)
	}
	defer ln4.Close()
	p4 := ln4.Addr().(*net.TCPAddr).Port
	assertOwn("127.0.0.1", p4, selfPID, false, selfPID)

	lnW4, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen 0.0.0.0: %v", err)
	}
	defer lnW4.Close()
	pW4 := lnW4.Addr().(*net.TCPAddr).Port
	assertOwn("127.0.0.1", pW4, selfPID, false, selfPID)
	if _, _, err := VerifyTCPListenerOwner("::1", pW4, selfPID, false); err == nil {
		t.Fatalf("0.0.0.0 must not match ::1")
	}

	if ln6, err6 := net.Listen("tcp6", "[::1]:0"); err6 == nil {
		defer ln6.Close()
		p6 := ln6.Addr().(*net.TCPAddr).Port
		assertOwn("::1", p6, selfPID, false, selfPID)
		if _, _, err := VerifyTCPListenerOwner("127.0.0.1", p6, selfPID, false); err == nil {
			t.Fatalf("::1 must not match 127.0.0.1")
		}
	}
	if lnDual, errD := net.Listen("tcp", ":0"); errD == nil {
		defer lnDual.Close()
		if addr := lnDual.Addr().(*net.TCPAddr); addr.IP.IsUnspecified() && addr.IP.To4() == nil {
			assertOwn("127.0.0.1", addr.Port, selfPID, false, selfPID)
			assertOwn("::1", addr.Port, selfPID, false, selfPID)
		}
	}

	unused, _ := net.Listen("tcp4", "127.0.0.1:0")
	unusedPort := unused.Addr().(*net.TCPAddr).Port
	_ = unused.Close()
	if _, _, err := VerifyTCPListenerOwner("127.0.0.1", unusedPort, selfPID, false); err == nil {
		t.Fatalf("unbound port must fail")
	}
	if _, _, err := VerifyTCPListenerOwner("127.0.0.1", 0, selfPID, false); err == nil {
		t.Fatalf("port 0 must fail")
	}
	if _, _, err := VerifyTCPListenerOwner("not-an-ip", p4, selfPID, false); err == nil {
		t.Fatalf("invalid host must fail")
	}
	if _, _, err := VerifyTCPListenerOwner("127.0.0.1", p4, 0, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pid 0 want ErrNotExist, got %v", err)
	}

	childCmd, _, ready := startLiveProcHelper(t, "listen", t.TempDir())
	childPort, _ := strconv.Atoi(strings.Fields(ready)[2])
	childPID := childCmd.Process.Pid
	assertOwn("127.0.0.1", childPort, childPID, false, childPID)
	assertOwn("127.0.0.1", childPort, selfPID, true, childPID)
	if _, _, err := VerifyTCPListenerOwner("127.0.0.1", childPort, selfPID, false); err == nil {
		t.Fatalf("parent with allowChildren=false must fail")
	}
	siblingCmd, _, _ := startLiveProcHelper(t, "sleep", t.TempDir())
	if _, _, err := VerifyTCPListenerOwner("127.0.0.1", childPort, siblingCmd.Process.Pid, true); err == nil {
		t.Fatalf("unrelated sibling must fail")
	}
}

func TestLiveProcObserveWorkerTree(t *testing.T) {
	if _, err := ObserveWorkerTree(0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pid 0 want ErrNotExist, got %v", err)
	}
	leafCmd, _, _ := startLiveProcHelper(t, "sleep", t.TempDir())
	if rows, err := ObserveWorkerTree(leafCmd.Process.Pid); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("leaf want empty non-nil slice, got %#v (%v)", rows, err)
	}

	rootCmd, _, ready := startLiveProcHelper(t, "tree-root", t.TempDir())
	f := strings.Fields(ready)
	if len(f) != 6 {
		t.Fatalf("unexpected tree ready: %q", ready)
	}
	rootPID, _ := strconv.Atoi(f[1])
	childPID, _ := strconv.Atoi(f[3])
	grandPID, _ := strconv.Atoi(f[5])
	if rootPID != rootCmd.Process.Pid {
		t.Fatalf("root PID mismatch: %d vs %d", rootPID, rootCmd.Process.Pid)
	}
	workers, err := ObserveWorkerTree(rootPID)
	if err != nil || len(workers) != 2 || workers[0]["pid"].(int) >= workers[1]["pid"].(int) {
		t.Fatalf("ObserveWorkerTree(tree): %#v err=%v", workers, err)
	}
	wantParent := map[int]int{childPID: rootPID, grandPID: childPID}
	for _, row := range workers {
		wpid := row["pid"].(int)
		if len(row) != 6 || row["parent_pid"].(int) != wantParent[wpid] {
			t.Fatalf("bad row: %#v", row)
		}
		snap, err := InspectLiveProcess(wpid)
		if err != nil {
			t.Fatalf("Inspect(%d): %v", wpid, err)
		}
		rawExe, err := os.ReadFile(snap.Executable)
		if err != nil {
			t.Fatalf("read exe: %v", err)
		}
		exeSum := sha256.Sum256(rawExe)
		argvSum := sha256.Sum256([]byte(strings.Join(snap.Argv, "\x00") + "\x00"))
		cwdSum := sha256.Sum256([]byte(snap.CWD))
		if row["start_ticks"].(int64) != snap.StartTicks ||
			row["executable_sha256"] != hex.EncodeToString(exeSum[:]) ||
			row["argv_sha256"] != hex.EncodeToString(argvSum[:]) ||
			row["cwd_sha256"] != hex.EncodeToString(cwdSum[:]) {
			t.Fatalf("worker %d digest/ticks mismatch: %#v", wpid, row)
		}
	}
}
