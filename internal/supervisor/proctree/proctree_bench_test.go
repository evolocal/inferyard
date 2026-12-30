package proctree

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

type deepTreeFixture struct {
	root        Identity
	pgid        int64
	rows        []Row
	ticksMap    map[int64]int64
	parentMap   map[int64]int64
	groupMap    map[int64]int64
	wantWorkers []Identity
	wantByPID   map[int64]int64
}

func buildDeepTreeFixture(unrelatedCount, depth, widthPerLevel int) deepTreeFixture {
	root := Identity{PID: 50000, StartTicks: 10000}
	pgid := root.PID
	totalWorkers := depth * widthPerLevel
	ticksMap := make(map[int64]int64, unrelatedCount+totalWorkers+1)
	parentMap := make(map[int64]int64, unrelatedCount+totalWorkers+1)
	groupMap := make(map[int64]int64, unrelatedCount+totalWorkers+1)
	ticksMap[root.PID] = root.StartTicks
	parentMap[root.PID] = 1
	groupMap[root.PID] = pgid

	workerRows := make([]Row, 0, totalWorkers)
	wantWorkers := make([]Identity, 0, totalWorkers)
	wantByPID := make(map[int64]int64, totalWorkers)
	prevLevel := make([]int64, widthPerLevel)
	for j := range widthPerLevel {
		prevLevel[j] = root.PID
	}
	nextWorkerPID := root.PID + 1
	for d := 1; d <= depth; d++ {
		curLevel := make([]int64, widthPerLevel)
		for j := range widthPerLevel {
			pid := nextWorkerPID
			nextWorkerPID++
			parent := prevLevel[j]
			grp := pid
			if d == 1 && j == 0 {
				grp = pgid
			}
			ticks := root.StartTicks + int64(d*10+j+1)
			workerRows = append(workerRows, Row{PID: pid, Parent: parent, Group: grp})
			ticksMap[pid] = ticks
			parentMap[pid] = parent
			groupMap[pid] = grp
			id := Identity{PID: pid, StartTicks: ticks}
			wantWorkers = append(wantWorkers, id)
			wantByPID[pid] = ticks
			curLevel[j] = pid
		}
		prevLevel = curLevel
	}

	unrelatedRows := make([]Row, unrelatedCount)
	const daemonCount = 150
	for i := range unrelatedCount {
		pid := int64(1000 + i)
		parent := int64(1)
		if i >= daemonCount {
			parent = int64(1000 + (i % daemonCount))
		}
		grp := parent
		if grp == 1 {
			grp = pid
		}
		unrelatedRows[i] = Row{PID: pid, Parent: parent, Group: grp}
		ticksMap[pid] = int64(100 + i)
		parentMap[pid] = parent
		groupMap[pid] = grp
	}

	rows := make([]Row, 0, unrelatedCount+totalWorkers+1)
	stride := unrelatedCount / (totalWorkers + 1)
	if stride < 1 {
		stride = 1
	}
	uIdx := 0
	for i := len(workerRows) - 1; i >= 0; i-- {
		for k := 0; k < stride && uIdx < len(unrelatedRows); k++ {
			rows = append(rows, unrelatedRows[uIdx])
			uIdx++
		}
		rows = append(rows, workerRows[i])
	}
	for uIdx < len(unrelatedRows) {
		rows = append(rows, unrelatedRows[uIdx])
		uIdx++
	}
	rows = append(rows, Row{PID: root.PID, Parent: 1, Group: pgid})

	return deepTreeFixture{
		root:        root,
		pgid:        pgid,
		rows:        rows,
		ticksMap:    ticksMap,
		parentMap:   parentMap,
		groupMap:    groupMap,
		wantWorkers: sortedIdentities(wantWorkers),
		wantByPID:   wantByPID,
	}
}

func (f deepTreeFixture) ops(readTicksCount *int64) Ops {
	return Ops{
		Table: func() ([]Row, error) { return f.rows, nil },
		ReadTicks: func(pid int64) (int64, error) {
			if readTicksCount != nil {
				*readTicksCount++
			}
			if v, ok := f.ticksMap[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		},
		ReadParent: func(pid int64) (int64, error) {
			if v, ok := f.parentMap[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		},
		ReadGroup: func(pid int64) (int64, error) {
			if v, ok := f.groupMap[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		},
	}
}

func TestDiscoverWorkersDeepTreeAndEdgeCases(t *testing.T) {
	t.Run("deep_tree_1500x12", func(t *testing.T) {
		f := buildDeepTreeFixture(1500, 12, 2)
		var readTicks int64
		workers, err := f.ops(&readTicks).DiscoverWorkers(f.root, f.pgid, nil, false)
		if err != nil {
			t.Fatalf("DiscoverWorkers failed: %v", err)
		}
		got := sortedIdentities(workers)
		if !reflect.DeepEqual(got, f.wantWorkers) {
			t.Fatalf("workers mismatch: got %d, want %d", len(got), len(f.wantWorkers))
		}
		if readTicks != 96 {
			t.Fatalf("ReadTicks calls = %d, want 96", readTicks)
		}
	})

	t.Run("mid_discovery_worker_pid_reuse", func(t *testing.T) {
		recycled := false
		ops := Ops{
			Table: func() ([]Row, error) {
				return []Row{
					{PID: 200, Parent: 100, Group: 100},
					{PID: 300, Parent: 100, Group: 100},
				}, nil
			},
			ReadGroup: func(pid int64) (int64, error) {
				if pid == 300 {
					recycled = true
				}
				return 100, nil
			},
			ReadTicks: func(pid int64) (int64, error) {
				if pid == 200 && recycled {
					return 99, nil
				}
				return pid / 10, nil
			},
		}
		if _, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, false); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("DiscoverWorkers(mid-discovery PID reuse) = %v, want os.ErrInvalid", err)
		}
	})

	t.Run("prev_worker_tick_mismatch_via_same_group", func(t *testing.T) {
		calls := 0
		ops := Ops{
			Table: func() ([]Row, error) {
				return []Row{
					{PID: 100, Parent: 1, Group: 100},
					{PID: 200, Parent: 1, Group: 100},
				}, nil
			},
			ReadTicks: func(pid int64) (int64, error) {
				if pid == 100 {
					return 10, nil
				}
				if pid == 200 {
					calls++
					if calls == 1 {
						return 20, nil
					}
					return 999, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) { return 1, nil },
			ReadGroup:  func(pid int64) (int64, error) { return 100, nil },
		}
		if _, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, []Identity{{PID: 200, StartTicks: 20}}, false); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("DiscoverWorkers(prevWorker tick mismatch) = %v, want os.ErrInvalid", err)
		}
	})

	t.Run("allow_exited_root_group", func(t *testing.T) {
		ticks := map[int64]int64{200: 20, 300: 30}
		parents := map[int64]int64{200: 1, 300: 200}
		groups := map[int64]int64{200: 100, 300: 300}
		ops := Ops{
			Table: func() ([]Row, error) {
				return []Row{
					{PID: 300, Parent: 200, Group: 300},
					{PID: 200, Parent: 1, Group: 100},
				}, nil
			},
			ReadTicks: func(pid int64) (int64, error) {
				if v, ok := ticks[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) { return parents[pid], nil },
			ReadGroup:  func(pid int64) (int64, error) { return groups[pid], nil },
		}
		workers, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, true)
		if err != nil {
			t.Fatalf("DiscoverWorkers(allowExitedRootGroup=true): %v", err)
		}
		want := []Identity{{PID: 200, StartTicks: 20}, {PID: 300, StartTicks: 30}}
		if !reflect.DeepEqual(sortedIdentities(workers), want) {
			t.Fatalf("got %+v, want %+v", workers, want)
		}
		if _, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, false); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("DiscoverWorkers(allowExitedRootGroup=false) = %v, want os.ErrInvalid", err)
		}
	})

	t.Run("anchor_via_prev_worker_when_root_exited", func(t *testing.T) {
		ticks := map[int64]int64{200: 20, 300: 30}
		parents := map[int64]int64{200: 1, 300: 200}
		groups := map[int64]int64{200: 200, 300: 300}
		ops := Ops{
			Table: func() ([]Row, error) {
				return []Row{
					{PID: 300, Parent: 200, Group: 300},
					{PID: 200, Parent: 1, Group: 200},
				}, nil
			},
			ReadTicks: func(pid int64) (int64, error) {
				if v, ok := ticks[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) { return parents[pid], nil },
			ReadGroup:  func(pid int64) (int64, error) { return groups[pid], nil },
		}
		workers, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, []Identity{{PID: 200, StartTicks: 20}}, false)
		if err != nil {
			t.Fatalf("DiscoverWorkers: %v", err)
		}
		want := []Identity{{PID: 200, StartTicks: 20}, {PID: 300, StartTicks: 30}}
		if !reflect.DeepEqual(sortedIdentities(workers), want) {
			t.Fatalf("got %+v, want %+v", workers, want)
		}
	})

	t.Run("duplicate_rows_and_cycles", func(t *testing.T) {
		ticks := map[int64]int64{100: 10, 200: 20, 201: 25}
		parents := map[int64]int64{100: 1, 200: 201, 201: 200}
		groups := map[int64]int64{100: 100, 200: 100, 201: 201}
		ops := Ops{
			Table: func() ([]Row, error) {
				return []Row{
					{PID: 200, Parent: 201, Group: 100},
					{PID: 200, Parent: 201, Group: 100},
					{PID: 201, Parent: 200, Group: 201},
				}, nil
			},
			ReadTicks:  func(pid int64) (int64, error) { return ticks[pid], nil },
			ReadParent: func(pid int64) (int64, error) { return parents[pid], nil },
			ReadGroup:  func(pid int64) (int64, error) { return groups[pid], nil },
		}
		workers, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, false)
		if err != nil {
			t.Fatalf("DiscoverWorkers(cycle): %v", err)
		}
		want := []Identity{{PID: 200, StartTicks: 20}, {PID: 201, StartTicks: 25}}
		if !reflect.DeepEqual(sortedIdentities(workers), want) {
			t.Fatalf("got %+v, want %+v", workers, want)
		}
	})

	t.Run("worker_limit_128", func(t *testing.T) {
		rows := make([]Row, 0, 130)
		ticks := map[int64]int64{100: 10}
		parents := map[int64]int64{100: 1}
		groups := map[int64]int64{100: 100}
		rows = append(rows, Row{PID: 100, Parent: 1, Group: 100})
		for i := range 129 {
			pid := int64(200 + i)
			rows = append(rows, Row{PID: pid, Parent: 100, Group: pid})
			ticks[pid] = int64(20 + i)
			parents[pid] = 100
			groups[pid] = pid
		}
		ops := Ops{
			Table:      func() ([]Row, error) { return rows, nil },
			ReadTicks:  func(pid int64) (int64, error) { return ticks[pid], nil },
			ReadParent: func(pid int64) (int64, error) { return parents[pid], nil },
			ReadGroup:  func(pid int64) (int64, error) { return groups[pid], nil },
		}
		if _, err := ops.DiscoverWorkers(Identity{PID: 100, StartTicks: 10}, 100, nil, false); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("DiscoverWorkers(>128) = %v, want os.ErrInvalid", err)
		}
	})
}

func BenchmarkDiscoverWorkersDeepTree(b *testing.B) {
	f := buildDeepTreeFixture(1500, 12, 2)
	var readTicks int64
	ops := f.ops(&readTicks)

	baseWorkers, err := ops.DiscoverWorkers(f.root, f.pgid, nil, false)
	if err != nil {
		b.Fatalf("warmup DiscoverWorkers failed: %v", err)
	}
	if !reflect.DeepEqual(sortedIdentities(baseWorkers), f.wantWorkers) {
		b.Fatalf("warmup workers mismatch: got %d, want %d", len(baseWorkers), len(f.wantWorkers))
	}

	readTicks = 0
	var lastWorkers []Identity
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		workers, err := ops.DiscoverWorkers(f.root, f.pgid, nil, false)
		if err != nil {
			b.Fatalf("DiscoverWorkers failed: %v", err)
		}
		if len(workers) != len(f.wantByPID) {
			b.Fatalf("len(workers) = %d, want %d", len(workers), len(f.wantByPID))
		}
		for _, w := range workers {
			if wantTicks, ok := f.wantByPID[w.PID]; !ok || wantTicks != w.StartTicks {
				b.Fatalf("unexpected worker %+v", w)
			}
		}
		lastWorkers = workers
	}
	b.StopTimer()

	if !reflect.DeepEqual(sortedIdentities(lastWorkers), f.wantWorkers) {
		b.Fatalf("final workers mismatch: got %+v", lastWorkers)
	}
	b.ReportMetric(float64(readTicks)/float64(b.N), "read_ticks/op")
}
