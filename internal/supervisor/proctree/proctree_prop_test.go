package proctree

import (
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"syscall"
	"testing"

	"pgregory.net/rapid"
)

func sortedIdentities(in []Identity) []Identity {
	cp := append([]Identity(nil), in...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].PID != cp[j].PID {
			return cp[i].PID < cp[j].PID
		}
		return cp[i].StartTicks < cp[j].StartTicks
	})
	return cp
}

func assertUniqueExcludingRoot(rt *rapid.T, rootPID int64, workers []Identity) {
	seen := make(map[int64]bool, len(workers))
	for _, w := range workers {
		if w.PID == rootPID {
			rt.Fatalf("DiscoverWorkers returned root PID %d in %+v", rootPID, workers)
		}
		if seen[w.PID] {
			rt.Fatalf("DiscoverWorkers returned duplicate PID %d in %+v", w.PID, workers)
		}
		seen[w.PID] = true
	}
}

// INF-696-proctree-01: proctree_signal_pid_rejects_nonpositive_and_overflow_pids
func TestPropProctreeSignalPIDRejectsNonpositiveAndOverflowPIDs(t *testing.T) {
	badPIDGen := rapid.OneOf(
		rapid.Int64Range(math.MinInt64, 0),
		rapid.SampledFrom([]int64{0, -1, math.MinInt32, math.MaxInt32 + 1, 1 << 32, math.MaxInt64}),
		rapid.Int64Range(math.MaxInt32+1, math.MaxInt64),
	)
	sigGen := rapid.SampledFrom([]os.Signal{os.Kill, syscall.SIGTERM, syscall.SIGINT})

	rapid.Check(t, func(rt *rapid.T) {
		pid := badPIDGen.Draw(rt, "pid")
		sig := sigGen.Draw(rt, "sig")
		err := SignalPID(pid, sig)
		if !errors.Is(err, os.ErrInvalid) {
			rt.Fatalf("SignalPID(%d, %v) = %v, want os.ErrInvalid", pid, sig, err)
		}
	})
}

// INF-696-proctree-02: proctree_discover_workers_excludes_root_and_deduplicates
func TestPropProctreeDiscoverWorkersExcludesRootAndDeduplicates(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rootPID := rapid.Int64Range(100, 500).Draw(rt, "rootPID")
		rootTicks := rapid.Int64Range(1000, 5000).Draw(rt, "rootTicks")
		pgid := rootPID
		root := Identity{PID: rootPID, StartTicks: rootTicks}

		nNodes := rapid.IntRange(0, 10).Draw(rt, "nNodes")
		rows := make([]Row, 0, nNodes+1)
		ticksByPID := map[int64]int64{rootPID: rootTicks}
		parentByPID := map[int64]int64{rootPID: 1}
		groupByPID := map[int64]int64{rootPID: pgid}
		rows = append(rows, Row{PID: rootPID, Parent: 1, Group: pgid})

		livePool := []Identity{}
		for i := 0; i < nNodes; i++ {
			pid := rootPID + int64(i+1)
			parent := rootPID
			if rapid.Bool().Draw(rt, fmt.Sprintf("unrelated_%d", i)) {
				parent = 1
			}
			grp := pgid
			if parent == 1 || rapid.Bool().Draw(rt, fmt.Sprintf("sepGrp_%d", i)) {
				grp = pid
			}
			ticks := rootTicks + rapid.Int64Range(0, 500).Draw(rt, fmt.Sprintf("ticks_%d", i))
			rows = append(rows, Row{PID: pid, Parent: parent, Group: grp})
			ticksByPID[pid] = ticks
			parentByPID[pid] = parent
			groupByPID[pid] = grp
			if parent == rootPID || grp == pgid {
				livePool = append(livePool, Identity{PID: pid, StartTicks: ticks})
			}
		}

		ops := Ops{
			Table: func() ([]Row, error) { return rows, nil },
			ReadTicks: func(pid int64) (int64, error) {
				if v, ok := ticksByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) {
				if v, ok := parentByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(pid int64) (int64, error) {
				if v, ok := groupByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
		}

		// Baseline discovery with clean prevWorkers (subset of livePool).
		cleanPrev := make([]Identity, 0, len(livePool))
		for i, w := range livePool {
			if rapid.Bool().Draw(rt, fmt.Sprintf("keepPrev_%d", i)) {
				cleanPrev = append(cleanPrev, w)
			}
		}
		baseWorkers, err := ops.DiscoverWorkers(root, pgid, cleanPrev, false)
		if err != nil {
			rt.Fatalf("baseline DiscoverWorkers err=%v", err)
		}
		assertUniqueExcludingRoot(rt, rootPID, baseWorkers)

		// Polluted prevWorkers: inject root.PID (matching + bogus ticks), duplicates of cleanPrev, and dead stale workers.
		pollutedPrev := append([]Identity{}, cleanPrev...)
		pollutedPrev = append(pollutedPrev,
			Identity{PID: rootPID, StartTicks: rootTicks},
			Identity{PID: rootPID, StartTicks: rootTicks + 99999},
			Identity{PID: rootPID + 9000, StartTicks: 1234},
		)
		for _, w := range cleanPrev {
			pollutedPrev = append(pollutedPrev, w, w)
		}
		pollutedPrev = rapid.Permutation(pollutedPrev).Draw(rt, "permPolluted")

		gotWorkers, err := ops.DiscoverWorkers(root, pgid, pollutedPrev, false)
		if err != nil {
			rt.Fatalf("polluted DiscoverWorkers err=%v", err)
		}
		assertUniqueExcludingRoot(rt, rootPID, gotWorkers)

		wantSorted := sortedIdentities(baseWorkers)
		gotSorted := sortedIdentities(gotWorkers)
		if len(wantSorted) != len(gotSorted) {
			rt.Fatalf("polluting prevWorkers changed worker set:\nbase=%+v\ngot =%+v", wantSorted, gotSorted)
		}
		for i := range wantSorted {
			if wantSorted[i] != gotSorted[i] {
				rt.Fatalf("worker mismatch at %d: got %+v, want %+v", i, gotSorted[i], wantSorted[i])
			}
		}
	})
}

// INF-SUI1-0e651a88-90: proctree_discover_workers_finds_setpgid_descendants_and_guards_reuse
func TestPropProctreeDiscoverWorkersFindsSetpgidDescendantsAndGuardsReuse(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rootPID := rapid.Int64Range(200, 600).Draw(rt, "rootPID")
		rootTicks := rapid.Int64Range(2000, 8000).Draw(rt, "rootTicks")
		pgid := rootPID
		root := Identity{PID: rootPID, StartTicks: rootTicks}

		rows := []Row{{PID: rootPID, Parent: 1, Group: pgid}}
		ticksByPID := map[int64]int64{rootPID: rootTicks}
		parentByPID := map[int64]int64{rootPID: 1}
		groupByPID := map[int64]int64{rootPID: pgid}

		validAncestors := []Identity{root}
		wantWorkers := map[int64]int64{}
		rejectedPIDs := map[int64]bool{}

		nNodes := rapid.IntRange(1, 10).Draw(rt, "nNodes")
		for i := 0; i < nNodes; i++ {
			pid := rootPID + int64(i+1)
			kind := rapid.SampledFrom([]string{
				"setpgid_descendant", "same_group_child", "unrelated", "recycled_setpgid_child",
			}).Draw(rt, fmt.Sprintf("kind_%d", i))

			switch kind {
			case "setpgid_descendant":
				anc := rapid.SampledFrom(validAncestors).Draw(rt, fmt.Sprintf("anc_%d", i))
				ticks := anc.StartTicks + rapid.Int64Range(0, 300).Draw(rt, fmt.Sprintf("dt_%d", i))
				grp := pid // distinct setpgid group != pgid
				rows = append(rows, Row{PID: pid, Parent: anc.PID, Group: grp})
				ticksByPID[pid], parentByPID[pid], groupByPID[pid] = ticks, anc.PID, grp
				validAncestors = append(validAncestors, Identity{PID: pid, StartTicks: ticks})
				wantWorkers[pid] = ticks
			case "same_group_child":
				ticks := rootTicks + rapid.Int64Range(0, 300).Draw(rt, fmt.Sprintf("sgdt_%d", i))
				rows = append(rows, Row{PID: pid, Parent: rootPID, Group: pgid})
				ticksByPID[pid], parentByPID[pid], groupByPID[pid] = ticks, rootPID, pgid
				validAncestors = append(validAncestors, Identity{PID: pid, StartTicks: ticks})
				wantWorkers[pid] = ticks
			case "unrelated":
				ticks := rootTicks + rapid.Int64Range(0, 300).Draw(rt, fmt.Sprintf("udt_%d", i))
				rows = append(rows, Row{PID: pid, Parent: 1, Group: pid})
				ticksByPID[pid], parentByPID[pid], groupByPID[pid] = ticks, 1, pid
				rejectedPIDs[pid] = true
			case "recycled_setpgid_child":
				// StartTicks strictly older than parent/root -> PID reuse must NOT be adopted.
				anc := rapid.SampledFrom(validAncestors).Draw(rt, fmt.Sprintf("ranc_%d", i))
				ticks := anc.StartTicks - rapid.Int64Range(1, 500).Draw(rt, fmt.Sprintf("rdt_%d", i))
				if ticks <= 0 {
					ticks = 1
				}
				if ticks >= anc.StartTicks {
					ticks = anc.StartTicks - 1
				}
				rows = append(rows, Row{PID: pid, Parent: anc.PID, Group: pid})
				ticksByPID[pid], parentByPID[pid], groupByPID[pid] = ticks, anc.PID, pid
				rejectedPIDs[pid] = true
			}
		}

		// Shuffle rows to verify transitive fixpoint discovers multi-hop setpgid descendants in any table order.
		shuffledRows := rapid.Permutation(rows).Draw(rt, "shuffledRows")

		ops := Ops{
			Table: func() ([]Row, error) { return shuffledRows, nil },
			ReadTicks: func(pid int64) (int64, error) {
				if v, ok := ticksByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) {
				if v, ok := parentByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(pid int64) (int64, error) {
				if v, ok := groupByPID[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
		}

		workers, err := ops.DiscoverWorkers(root, pgid, nil, false)
		if err != nil {
			rt.Fatalf("DiscoverWorkers err=%v", err)
		}
		assertUniqueExcludingRoot(rt, rootPID, workers)

		gotMap := make(map[int64]int64, len(workers))
		for _, w := range workers {
			if rejectedPIDs[w.PID] {
				rt.Fatalf("DiscoverWorkers adopted recycled/unrelated PID %d (ticks=%d)", w.PID, w.StartTicks)
			}
			gotMap[w.PID] = w.StartTicks
		}
		if len(gotMap) != len(wantWorkers) {
			rt.Fatalf("worker set mismatch: got %v, want %v", gotMap, wantWorkers)
		}
		for pid, wantTicks := range wantWorkers {
			if gotTicks, ok := gotMap[pid]; !ok || gotTicks != wantTicks {
				rt.Fatalf("missing/mismatched descendant worker pid=%d: got=(%v,%d) want=%d", pid, ok, gotTicks, wantTicks)
			}
		}

		// Same-group entry with startTicks < root.StartTicks must fail closed with os.ErrInvalid.
		staleSameGroupPID := rootPID + 900
		badRows := append(append([]Row{}, shuffledRows...), Row{PID: staleSameGroupPID, Parent: rootPID, Group: pgid})
		badTicks := make(map[int64]int64, len(ticksByPID)+1)
		for k, v := range ticksByPID {
			badTicks[k] = v
		}
		badTicks[staleSameGroupPID] = rootTicks - 1
		badOps := ops
		badOps.Table = func() ([]Row, error) { return badRows, nil }
		badOps.ReadTicks = func(pid int64) (int64, error) {
			if v, ok := badTicks[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		}
		if _, err := badOps.DiscoverWorkers(root, pgid, nil, false); !errors.Is(err, os.ErrInvalid) {
			rt.Fatalf("same-group recycled PID (< rootTicks) got err=%v, want os.ErrInvalid", err)
		}
	})
}

// INF-SUI2-9ea21923-11: worker_discovery_pid_reuse_and_telemetry_probe_filtering
func TestPropProctreeWorkerDiscoveryPIDReuseAndEphemeralVanish(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		rootPID := rapid.Int64Range(300, 700).Draw(rt, "rootPID")
		rootTicks := rapid.Int64Range(5000, 10000).Draw(rt, "rootTicks")
		pgid := rootPID
		root := Identity{PID: rootPID, StartTicks: rootTicks}

		recycledPID := rootPID + 10
		oldWorkerTicks := rootTicks + 5
		newRecycledTicks := rootTicks + rapid.Int64Range(20, 500).Draw(rt, "newRecycledTicks")
		recycledIsNewChild := rapid.Bool().Draw(rt, "recycledIsNewChild")

		ephemeralPID := rootPID + 20
		ephemeralTicks := rootTicks + rapid.Int64Range(1, 100).Draw(rt, "ephTicks")

		steadyPID := rootPID + 30
		steadyTicks := rootTicks + rapid.Int64Range(1, 100).Draw(rt, "steadyTicks")

		rows := []Row{
			{PID: rootPID, Parent: 1, Group: pgid},
			{PID: steadyPID, Parent: rootPID, Group: steadyPID},
			{PID: ephemeralPID, Parent: rootPID, Group: ephemeralPID},
		}
		parentMap := map[int64]int64{rootPID: 1, steadyPID: rootPID, ephemeralPID: rootPID}
		groupMap := map[int64]int64{rootPID: pgid, steadyPID: steadyPID, ephemeralPID: ephemeralPID}
		ticksMap := map[int64]int64{rootPID: rootTicks, steadyPID: steadyTicks}

		if recycledIsNewChild {
			rows = append(rows, Row{PID: recycledPID, Parent: rootPID, Group: recycledPID})
			parentMap[recycledPID] = rootPID
			groupMap[recycledPID] = recycledPID
			ticksMap[recycledPID] = newRecycledTicks
		} else {
			rows = append(rows, Row{PID: recycledPID, Parent: 1, Group: recycledPID})
			parentMap[recycledPID] = 1
			groupMap[recycledPID] = recycledPID
			ticksMap[recycledPID] = newRecycledTicks
		}

		// Ephemeral child appears on first ReadTicks call, then vanishes (os.ErrNotExist) before ConfirmParent.
		ephCalls := 0
		ops := Ops{
			Table: func() ([]Row, error) { return rows, nil },
			ReadTicks: func(pid int64) (int64, error) {
				if pid == ephemeralPID {
					ephCalls++
					if ephCalls == 1 {
						return ephemeralTicks, nil
					}
					return 0, os.ErrNotExist
				}
				if v, ok := ticksMap[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadParent: func(pid int64) (int64, error) {
				if pid == ephemeralPID && ephCalls >= 1 {
					return 0, os.ErrNotExist
				}
				if v, ok := parentMap[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(pid int64) (int64, error) {
				if v, ok := groupMap[pid]; ok {
					return v, nil
				}
				return 0, os.ErrNotExist
			},
		}

		// Pass the exited prior worker whose PID was recycled into prevWorkers.
		prevWorkers := []Identity{{PID: recycledPID, StartTicks: oldWorkerTicks}}
		workers, err := ops.DiscoverWorkers(root, pgid, prevWorkers, false)
		if err != nil {
			rt.Fatalf("DiscoverWorkers with exited recycled prevWorker + vanishing ephemeral child failed: %v", err)
		}
		assertUniqueExcludingRoot(rt, rootPID, workers)

		gotMap := make(map[int64]int64, len(workers))
		for _, w := range workers {
			gotMap[w.PID] = w.StartTicks
		}
		if gotMap[steadyPID] != steadyTicks {
			rt.Fatalf("steady worker %d missing or wrong ticks: %+v", steadyPID, gotMap)
		}
		if _, hasEph := gotMap[ephemeralPID]; hasEph {
			rt.Fatalf("vanished ephemeral child %d should not appear in workers: %+v", ephemeralPID, gotMap)
		}
		if recycledIsNewChild {
			if gotMap[recycledPID] != newRecycledTicks {
				rt.Fatalf("recycled PID reused as new child should have new ticks %d, got %+v", newRecycledTicks, gotMap)
			}
		} else if _, hasRec := gotMap[recycledPID]; hasRec {
			rt.Fatalf("recycled PID reused by unrelated process should be dropped, got %+v", gotMap)
		}

		// Live worker whose startTicks mutates between SameProcess check and table scan MUST fail with os.ErrInvalid.
		steadyCalls := 0
		raceOps := ops
		raceOps.ReadTicks = func(pid int64) (int64, error) {
			if pid == steadyPID {
				steadyCalls++
				if steadyCalls == 1 {
					return steadyTicks, nil
				}
				return steadyTicks + 777, nil
			}
			if v, ok := ticksMap[pid]; ok {
				return v, nil
			}
			return 0, os.ErrNotExist
		}
		if _, err := raceOps.DiscoverWorkers(root, pgid, []Identity{{PID: steadyPID, StartTicks: steadyTicks}}, false); !errors.Is(err, os.ErrInvalid) {
			rt.Fatalf("live worker start-tick mismatch mid-discovery got err=%v, want os.ErrInvalid", err)
		}
	})
}
