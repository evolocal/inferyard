package proctree

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProctreeHelperProcess(t *testing.T) {
	if os.Getenv("INFERYARD_PROCTREE_TEST_HELPER") != "1" {
		return
	}
	if os.Getenv("INFERYARD_PROCTREE_SPAWN_GRANDCHILD") == "1" {
		if os.Getenv("INFERYARD_PROCTREE_WAIT_BEFORE_SPAWN") == "1" {
			if _, err := fmt.Fprintln(os.Stdout, "root_ready"); err != nil {
				os.Exit(8)
			}
			if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
				os.Exit(9)
			}
		}
		grand := exec.Command(os.Args[0], "-test.run=^TestProctreeHelperProcess$")
		grand.Env = append(filterTestEnv(filterTestEnv(os.Environ(), "INFERYARD_PROCTREE_SPAWN_GRANDCHILD"), "INFERYARD_PROCTREE_WAIT_BEFORE_SPAWN"), "INFERYARD_PROCTREE_TEST_HELPER=1")
		gIn, err := grand.StdinPipe()
		if err != nil {
			os.Exit(2)
		}
		gOut, err := grand.StdoutPipe()
		if err != nil {
			os.Exit(3)
		}
		if err := grand.Start(); err != nil {
			os.Exit(4)
		}
		line, err := bufio.NewReader(gOut).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != "ready" {
			_ = grand.Process.Kill()
			_ = grand.Wait()
			os.Exit(5)
		}
		if _, err := fmt.Fprintf(os.Stdout, "ready %d\n", grand.Process.Pid); err != nil {
			_ = gIn.Close()
			_ = grand.Wait()
			os.Exit(6)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = gIn.Close()
		_ = grand.Wait()
		os.Exit(0)
	}
	if _, err := fmt.Fprintln(os.Stdout, "ready"); err != nil {
		os.Exit(7)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func filterTestEnv(env []string, dropKey string) []string {
	prefix := dropKey + "="
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

func TestSignalPIDRejectsInvalidPIDs(t *testing.T) {
	for _, bad := range []int64{0, -1, -100, math.MaxInt32 + 1, math.MaxInt64} {
		if err := SignalPID(bad, os.Kill); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("SignalPID(%d) = %v, want os.ErrInvalid", bad, err)
		}
		if err := SignalGroup(bad, os.Kill); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("SignalGroup(%d) = %v, want os.ErrInvalid", bad, err)
		}
	}
}

func TestFreshOpsDiscoverWorkersBypassesStaleTableCache(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestProctreeHelperProcess$")
	cmd.Env = append(os.Environ(),
		"INFERYARD_PROCTREE_TEST_HELPER=1",
		"INFERYARD_PROCTREE_SPAWN_GRANDCHILD=1",
		"INFERYARD_PROCTREE_WAIT_BEFORE_SPAWN=1",
	)
	if err := IsolateProcess(cmd); err != nil {
		t.Fatalf("IsolateProcess failed: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}
	waitDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waitDone) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-waitDone:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})

	reader := bufio.NewReader(stdout)
	readLine := func(label string) string {
		ch := make(chan string, 1)
		go func() {
			line, _ := reader.ReadString('\n')
			ch <- strings.TrimSpace(line)
		}()
		select {
		case line := <-ch:
			return line
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
			return ""
		}
	}

	if got := readLine("root_ready"); got != "root_ready" {
		t.Fatalf("unexpected root handshake %q", got)
	}

	// Warm the 1s Table() cache BEFORE the child spawns its worker.
	InvalidateTableCache()
	if _, err := Table(); err != nil {
		t.Fatalf("warm Table(): %v", err)
	}

	if _, err := io.WriteString(stdin, "go\n"); err != nil {
		t.Fatalf("trigger worker spawn: %v", err)
	}
	handshake := readLine("child ready")
	fields := strings.Fields(handshake)
	if len(fields) != 2 || fields[0] != "ready" {
		t.Fatalf("unexpected worker handshake %q", handshake)
	}
	grandPID, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || grandPID <= 0 {
		t.Fatalf("invalid grandchild PID in %q: %v", handshake, err)
	}

	rootPID := int64(cmd.Process.Pid)
	rootTicks, err := StartTicks(rootPID)
	if err != nil {
		t.Fatalf("StartTicks(root): %v", err)
	}
	grandTicks, err := StartTicks(grandPID)
	if err != nil {
		t.Fatalf("StartTicks(grand): %v", err)
	}
	var pgid int64
	if runtime.GOOS != "windows" {
		pgid, err = ReadGroup(rootPID)
		if err != nil {
			t.Fatalf("ReadGroup(root): %v", err)
		}
	}

	// Cached Ops{} sees stale snapshot; FreshOps() must refresh the table and discover the worker immediately.
	tableCacheMu.Lock()
	cachedAtBefore := tableCacheAt
	tableCacheMu.Unlock()

	fresh, err := FreshOps().DiscoverWorkers(Identity{PID: rootPID, StartTicks: rootTicks}, pgid, nil, false)
	if err != nil {
		t.Fatalf("FreshOps().DiscoverWorkers: %v", err)
	}
	wantGrand := Identity{PID: grandPID, StartTicks: grandTicks}
	if !slices.Contains(fresh, wantGrand) {
		t.Fatalf("FreshOps().DiscoverWorkers = %+v, want %+v", fresh, wantGrand)
	}
	tableCacheMu.Lock()
	cachedAtAfter := tableCacheAt
	tableCacheMu.Unlock()
	if !cachedAtAfter.After(cachedAtBefore) {
		t.Fatalf("expected FreshOps().DiscoverWorkers to refresh table cache timestamp: before=%v after=%v", cachedAtBefore, cachedAtAfter)
	}
}

func TestStartTicksCurrentProcess(t *testing.T) {
	ticks, err := StartTicks(int64(os.Getpid()))
	if err != nil || ticks <= 0 {
		t.Fatalf("StartTicks(self) = (%d, %v)", ticks, err)
	}
}

func TestDiscoverWorkersByParentAndGroup(t *testing.T) {
	ticks := map[int64]int64{100: 10, 200: 20, 300: 30, 400: 40}
	ops := Ops{
		Table: func() ([]Row, error) {
			return []Row{
				{PID: 100, Parent: 1, Group: 100},
				{PID: 200, Parent: 100, Group: 0},
				{PID: 300, Parent: 200, Group: 0},
				{PID: 400, Parent: 1, Group: 400},
			}, nil
		},
		ReadParent: func(pid int64) (int64, error) {
			return map[int64]int64{200: 100, 300: 200}[pid], nil
		},
		ReadGroup: func(int64) (int64, error) { return 0, os.ErrInvalid },
		ReadTicks: func(pid int64) (int64, error) {
			if v, ok := ticks[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		},
	}
	workers, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, false)
	if err != nil {
		t.Fatalf("DiscoverWorkers failed: %v", err)
	}
	want := []Identity{{PID: 200, StartTicks: 20}, {PID: 300, StartTicks: 30}}
	if !reflect.DeepEqual(workers, want) {
		t.Fatalf("workers = %+v, want %+v", workers, want)
	}
}

func TestDiscoverWorkersSkipsRootAndDeduplicatesPrev(t *testing.T) {
	ticks := map[int64]int64{100: 10, 200: 20}
	ops := Ops{
		Table: func() ([]Row, error) {
			return []Row{{PID: 100, Parent: 1, Group: 100}, {PID: 200, Parent: 100, Group: 100}}, nil
		},
		ReadParent: func(pid int64) (int64, error) { return 100, nil },
		ReadGroup:  func(pid int64) (int64, error) { return 100, nil },
		ReadTicks: func(pid int64) (int64, error) {
			if v, ok := ticks[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		},
	}
	prev := []Identity{
		{PID: 100, StartTicks: 10},
		{PID: 100, StartTicks: 999},
		{PID: 200, StartTicks: 20},
		{PID: 200, StartTicks: 20},
		{PID: 200, StartTicks: 99},
	}
	workers, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, prev, false)
	if err != nil {
		t.Fatalf("DiscoverWorkers failed: %v", err)
	}
	want := []Identity{{PID: 200, StartTicks: 20}}
	if !reflect.DeepEqual(workers, want) {
		t.Fatalf("workers = %+v, want %+v", workers, want)
	}
}

func TestTableAndReadParentGroupCurrentProcess(t *testing.T) {
	selfPID := int64(os.Getpid())
	wantPPID := int64(os.Getppid())

	rows, err := Table()
	if err != nil {
		t.Fatalf("Table() failed: %v", err)
	}
	idx := slices.IndexFunc(rows, func(r Row) bool { return r.PID == selfPID })
	if idx < 0 {
		t.Fatalf("Table() missing current PID %d (returned %d rows)", selfPID, len(rows))
	}
	selfRow := rows[idx]

	gotParent, err := ReadParent(selfPID)
	if err != nil {
		t.Fatalf("ReadParent(%d) failed: %v", selfPID, err)
	}
	if gotParent != wantPPID || selfRow.Parent != wantPPID {
		t.Fatalf("parent mismatch: ReadParent=%d Table.Parent=%d os.Getppid=%d", gotParent, selfRow.Parent, wantPPID)
	}

	if runtime.GOOS != "windows" {
		gotGroup, err := ReadGroup(selfPID)
		if err != nil {
			t.Fatalf("ReadGroup(%d) failed: %v", selfPID, err)
		}
		if gotGroup <= 0 || selfRow.Group != gotGroup {
			t.Fatalf("group mismatch: ReadGroup=%d Table.Group=%d", gotGroup, selfRow.Group)
		}
	}

	for _, badPID := range []int64{0, -1} {
		if _, err := StartTicks(badPID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("StartTicks(%d) err = %v, want os.ErrNotExist", badPID, err)
		}
		if _, err := ReadParent(badPID); err == nil {
			t.Fatalf("ReadParent(%d) expected error, got nil", badPID)
		}
		if runtime.GOOS != "windows" {
			if _, err := ReadGroup(badPID); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ReadGroup(%d) err = %v, want os.ErrNotExist", badPID, err)
			}
		}
	}
}

func TestDiscoverWorkersIsolatedChildProcess(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestProctreeHelperProcess$")
	cmd.Env = append(os.Environ(), "INFERYARD_PROCTREE_TEST_HELPER=1", "INFERYARD_PROCTREE_SPAWN_GRANDCHILD=1")
	if err := IsolateProcess(cmd); err != nil {
		t.Fatalf("IsolateProcess failed: %v", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("cmd.Start: %v", err)
	}
	var waitErr error
	waitDone := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(waitDone) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-waitDone:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-waitDone
		}
	})

	readyCh := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		readyCh <- strings.TrimSpace(line)
	}()
	var handshake string
	select {
	case handshake = <-readyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for isolated child helper handshake")
	}
	fields := strings.Fields(handshake)
	if len(fields) != 2 || fields[0] != "ready" {
		t.Fatalf("unexpected helper handshake %q", handshake)
	}
	grandPID, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil || grandPID <= 0 {
		t.Fatalf("invalid grandchild PID in %q: %v", handshake, err)
	}

	selfPID := int64(os.Getpid())
	childPID := int64(cmd.Process.Pid)

	selfTicks, err := StartTicks(selfPID)
	if err != nil {
		t.Fatalf("StartTicks(self): %v", err)
	}
	childTicks, err := StartTicks(childPID)
	if err != nil {
		t.Fatalf("StartTicks(child=%d): %v", childPID, err)
	}
	grandTicks, err := StartTicks(grandPID)
	if err != nil {
		t.Fatalf("StartTicks(grand=%d): %v", grandPID, err)
	}

	gotChildParent, err := ReadParent(childPID)
	if err != nil || gotChildParent != selfPID {
		t.Fatalf("ReadParent(child=%d) = (%d, %v), want %d", childPID, gotChildParent, err, selfPID)
	}
	gotGrandParent, err := ReadParent(grandPID)
	if err != nil || gotGrandParent != childPID {
		t.Fatalf("ReadParent(grand=%d) = (%d, %v), want %d", grandPID, gotGrandParent, err, childPID)
	}

	if runtime.GOOS != "windows" {
		gotChildGroup, err := ReadGroup(childPID)
		if err != nil || gotChildGroup != childPID {
			t.Fatalf("ReadGroup(isolated child=%d) = (%d, %v), want %d", childPID, gotChildGroup, err, childPID)
		}
		gotGrandGroup, err := ReadGroup(grandPID)
		if err != nil || gotGrandGroup != childPID {
			t.Fatalf("ReadGroup(grand=%d) = (%d, %v), want %d", grandPID, gotGrandGroup, err, childPID)
		}
	}

	rows, err := Table()
	if err != nil {
		t.Fatalf("Table(): %v", err)
	}
	byPID := make(map[int64]Row, len(rows))
	for _, r := range rows {
		byPID[r.PID] = r
	}
	childRow, ok := byPID[childPID]
	if !ok || childRow.Parent != selfPID {
		t.Fatalf("Table missing or wrong child row: found=%v row=%+v wantParent=%d", ok, childRow, selfPID)
	}
	grandRow, ok := byPID[grandPID]
	if !ok || grandRow.Parent != childPID {
		t.Fatalf("Table missing or wrong grandchild row: found=%v row=%+v wantParent=%d", ok, grandRow, childPID)
	}
	if runtime.GOOS != "windows" && (childRow.Group != childPID || grandRow.Group != childPID) {
		t.Fatalf("Table groups mismatch: child=%+v grand=%+v wantGroup=%d", childRow, grandRow, childPID)
	}

	var ops Ops
	fromSelf, err := ops.DiscoverWorkers(Identity{PID: selfPID, StartTicks: selfTicks}, 0, nil, false)
	if err != nil {
		t.Fatalf("DiscoverWorkers(self): %v", err)
	}
	wantChild := Identity{PID: childPID, StartTicks: childTicks}
	wantGrand := Identity{PID: grandPID, StartTicks: grandTicks}
	if !slices.Contains(fromSelf, wantChild) || !slices.Contains(fromSelf, wantGrand) {
		t.Fatalf("DiscoverWorkers(self) = %+v, want both %+v and %+v", fromSelf, wantChild, wantGrand)
	}

	if runtime.GOOS != "windows" {
		fromChildGroup, err := ops.DiscoverWorkers(wantChild, childPID, nil, false)
		if err != nil {
			t.Fatalf("DiscoverWorkers(isolated child group): %v", err)
		}
		if !slices.Contains(fromChildGroup, wantGrand) {
			t.Fatalf("DiscoverWorkers(isolated child group) = %+v, want %+v", fromChildGroup, wantGrand)
		}
	}

	_ = stdin.Close()
	select {
	case <-waitDone:
		if waitErr != nil {
			t.Fatalf("isolated child exit: %v", waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for isolated child exit")
	}

	if _, err := StartTicks(childPID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("StartTicks(exited child=%d) = %v, want os.ErrNotExist", childPID, err)
	}
	if _, err := ReadParent(childPID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadParent(exited child=%d) = %v, want os.ErrNotExist", childPID, err)
	}
	if runtime.GOOS != "windows" {
		if _, err := ReadGroup(childPID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ReadGroup(exited child=%d) = %v, want os.ErrNotExist", childPID, err)
		}
	}
}

func BenchmarkTable(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		rows, err := Table()
		if err != nil || len(rows) == 0 {
			b.Fatalf("Table() = (%d rows, %v)", len(rows), err)
		}
	}
}

func BenchmarkReadGroup(b *testing.B) {
	if runtime.GOOS == "windows" {
		b.Skip("ReadGroup is unsupported on Windows")
	}
	pid := int64(os.Getpid())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ReadGroup(pid); err != nil {
			b.Fatalf("ReadGroup(%d): %v", pid, err)
		}
	}
}

func BenchmarkReadParent(b *testing.B) {
	pid := int64(os.Getpid())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ReadParent(pid); err != nil {
			b.Fatalf("ReadParent(%d): %v", pid, err)
		}
	}
}
