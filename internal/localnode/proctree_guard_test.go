package localnode

import (
	"os"
	"runtime"
	"testing"

	"inferyard/internal/supervisor/proctree"
)

func TestVerifyAndStopTreeAvoidsOwnProcessGroup(t *testing.T) {
	selfPGID, err := proctree.ReadGroup(int64(os.Getpid()))
	if err != nil || selfPGID <= 0 {
		t.Skipf("ReadGroup unavailable on %s: pgid=%d err=%v", runtime.GOOS, selfPGID, err)
	}
	var seenPGIDs []int64
	ops := ProcessOps{
		ReadTicks: func(_ int64) (int64, error) { return 0, os.ErrNotExist },
		DiscoverWorkers: func(_ proctree.Identity, pgid int64, _ []proctree.Identity, _ bool) ([]proctree.Identity, error) {
			seenPGIDs = append(seenPGIDs, pgid)
			return nil, nil
		},
	}
	if err := VerifyAndStopTree(ops, proctree.Identity{PID: selfPGID, StartTicks: 100}, nil, nil); err != nil {
		t.Fatalf("VerifyAndStopTree(selfPGID) failed: %v", err)
	}
	if len(seenPGIDs) != 2 || seenPGIDs[0] != 0 || seenPGIDs[1] != 0 {
		t.Fatalf("expected pgid=0 when root.PID matches self PGID %d, got %v", selfPGID, seenPGIDs)
	}

	seenPGIDs = nil
	otherPID := selfPGID + 100000
	if err := VerifyAndStopTree(ops, proctree.Identity{PID: otherPID, StartTicks: 100}, nil, nil); err != nil {
		t.Fatalf("VerifyAndStopTree(otherPID) failed: %v", err)
	}
	if len(seenPGIDs) != 2 || seenPGIDs[0] != otherPID || seenPGIDs[1] != otherPID {
		t.Fatalf("expected pgid=%d when root.PID differs from self PGID, got %v", otherPID, seenPGIDs)
	}
}
