//go:build darwin

package proctree

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestDarwinReadGroupMatchesSyscallGetpgid(t *testing.T) {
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

func TestDarwinZombieAndInvalidPIDs(t *testing.T) {
	selfPID := int64(os.Getpid())
	if IsZombieOrExitedDarwinPID(selfPID) {
		t.Fatalf("IsZombieOrExitedDarwinPID(self=%d) = true, want false", selfPID)
	}
	for _, badPID := range []int64{0, -1, 1 << 40} {
		if !IsZombieOrExitedDarwinPID(badPID) {
			t.Fatalf("IsZombieOrExitedDarwinPID(%d) = false, want true", badPID)
		}
	}

	cmd := exec.Command("/usr/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start /usr/bin/true: %v", err)
	}
	zombiePID := int64(cmd.Process.Pid)
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Wait()
		}
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !IsZombieOrExitedDarwinPID(zombiePID) {
		if time.Now().After(deadline) {
			t.Fatalf("PID %d did not transition to zombie/exited before deadline", zombiePID)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := StartTicks(zombiePID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("StartTicks(zombie=%d) = %v, want os.ErrNotExist", zombiePID, err)
	}
	if _, err := ReadGroup(zombiePID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadGroup(zombie=%d) = %v, want os.ErrNotExist", zombiePID, err)
	}
	if _, err := ReadParent(zombiePID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadParent(zombie=%d) = %v, want os.ErrNotExist", zombiePID, err)
	}

	_ = cmd.Wait()
	reaped = true
	if !IsZombieOrExitedDarwinPID(zombiePID) {
		t.Fatalf("IsZombieOrExitedDarwinPID(reaped=%d) = false, want true", zombiePID)
	}
}

func TestDarwinTableLibprocMatchesPSFallbackForSelf(t *testing.T) {
	selfPID := int64(os.Getpid())
	libRows, err := tableViaLibproc()
	if err != nil {
		t.Fatalf("tableViaLibproc: %v", err)
	}
	psRows, err := tableViaPS()
	if err != nil {
		t.Fatalf("tableViaPS: %v", err)
	}
	libIdx := slices.IndexFunc(libRows, func(r Row) bool { return r.PID == selfPID })
	psIdx := slices.IndexFunc(psRows, func(r Row) bool { return r.PID == selfPID })
	if libIdx < 0 || psIdx < 0 {
		t.Fatalf("self PID %d missing: libIdx=%d psIdx=%d", selfPID, libIdx, psIdx)
	}
	if libRows[libIdx] != psRows[psIdx] {
		t.Fatalf("self row mismatch: libproc=%+v ps=%+v", libRows[libIdx], psRows[psIdx])
	}
}
