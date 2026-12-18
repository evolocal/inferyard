//go:build linux

package proctree

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestLinuxParseProcStatFieldsAndStates(t *testing.T) {
	raw := []byte("4321 (python3 (worker) 1) S 1000 2000 2000 0 -1 4194304 1 0 0 0 0 0 0 0 20 0 1 0 987654 0 0\n")
	fields, err := parseLinuxProcStatFields(raw)
	if err != nil {
		t.Fatalf("parseLinuxProcStatFields: %v", err)
	}
	if fields[0] != "S" || fields[1] != "1000" || fields[2] != "2000" || fields[19] != "987654" {
		t.Fatalf("unexpected parsed fields: state=%q ppid=%q pgrp=%q start=%q", fields[0], fields[1], fields[2], fields[19])
	}
	ticks, err := ParseProcStat(raw)
	if err != nil || ticks != 987654 {
		t.Fatalf("ParseProcStat = (%d, %v), want (987654, nil)", ticks, err)
	}

	for _, state := range []string{"Z", "X"} {
		dead := []byte("4321 (worker) " + state + " 1000 2000 2000 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 987654\n")
		if _, err := ParseProcStat(dead); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ParseProcStat(state=%s) err = %v, want os.ErrNotExist", state, err)
		}
	}

	for _, bad := range [][]byte{[]byte("4321 no-paren S 1 2"), []byte("4321 (short) S 1 2 3")} {
		if _, err := ParseProcStat(bad); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("ParseProcStat(%q) err = %v, want os.ErrInvalid", bad, err)
		}
	}
}

func TestLinuxReadGroupMatchesSyscallGetpgid(t *testing.T) {
	selfPID := os.Getpid()
	wantPGID, err := syscall.Getpgid(selfPID)
	if err != nil {
		t.Fatalf("syscall.Getpgid(%d): %v", selfPID, err)
	}
	gotPGID, err := ReadGroup(int64(selfPID))
	if err != nil {
		t.Fatalf("ReadGroup(%d): %v", selfPID, err)
	}
	if gotPGID != int64(wantPGID) {
		t.Fatalf("ReadGroup(%d) = %d, want %d", selfPID, gotPGID, wantPGID)
	}
}
