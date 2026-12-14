//go:build linux

package platforms

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func writeFakeProcStat(t *testing.T, procRoot string, pid int, comm, state string, ppid int, startTicks int64) {
	t.Helper()
	dir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Fields after ") ": state(0) ppid(1) pgrp(2)..delayacct(18) starttime(19)
	stat := fmt.Sprintf("%d (%s) %s %d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 1 0 %d 0 0\n", pid, comm, state, ppid, startTicks)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxSnapshotProcTreeFrom(t *testing.T) {
	procRoot := t.TempDir()
	writeFakeProcStat(t, procRoot, 100, "engine", "S", 1, 1000)
	writeFakeProcStat(t, procRoot, 200, "worker (1)", "S", 100, 1010)
	writeFakeProcStat(t, procRoot, 201, "worker-2", "R", 100, 1020)
	writeFakeProcStat(t, procRoot, 300, "grandchild", "S", 200, 1030)
	writeFakeProcStat(t, procRoot, 400, "zombie", "Z", 100, 1040)
	writeFakeProcStat(t, procRoot, 500, "unrelated", "S", 1, 1050)
	if err := os.MkdirAll(filepath.Join(procRoot, "self"), 0o755); err != nil {
		t.Fatal(err)
	}

	snap, err := linuxSnapshotProcTreeFrom(procRoot)
	if err != nil {
		t.Fatalf("linuxSnapshotProcTreeFrom: %v", err)
	}

	rootKids, err := snap.directChildren(100)
	if err != nil {
		t.Fatalf("directChildren(100): %v", err)
	}
	if len(rootKids) != 2 {
		t.Fatalf("directChildren(100) = %v, want {200, 201}", rootKids)
	}
	if _, ok := rootKids[200]; !ok {
		t.Fatalf("missing child 200 in %v", rootKids)
	}
	if _, ok := rootKids[201]; !ok {
		t.Fatalf("missing child 201 in %v", rootKids)
	}
	if _, ok := rootKids[400]; ok {
		t.Fatalf("zombie child 400 must be excluded: %v", rootKids)
	}

	w1Kids, err := snap.directChildren(200)
	if err != nil || len(w1Kids) != 1 {
		t.Fatalf("directChildren(200) = (%v, %v), want {300}", w1Kids, err)
	}
	if _, ok := w1Kids[300]; !ok {
		t.Fatalf("missing grandchild 300 in %v", w1Kids)
	}

	leafKids, err := snap.directChildren(300)
	if err != nil || len(leafKids) != 0 {
		t.Fatalf("directChildren(300) = (%v, %v), want empty", leafKids, err)
	}

	if ppid, err := snap.parentPID(300); err != nil || ppid != 200 {
		t.Fatalf("parentPID(300) = (%d, %v), want (200, nil)", ppid, err)
	}
	if _, err := snap.directChildren(400); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directChildren(zombie 400) err = %v, want ErrNotExist", err)
	}
	if _, err := snap.parentPID(999); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("parentPID(missing 999) err = %v, want ErrNotExist", err)
	}
}
