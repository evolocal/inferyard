package proctree

import (
	"os"
	"reflect"
	"testing"
)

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
