package core

import (
	"inferyard/studio/internal/core/proctree"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
)

func TestLocalQueueReusesOwnedEngineWithinGroupAndHandoffsAcrossGroups(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local process isolation is unavailable on Windows")
	}
	for _, family := range []string{"llama-cpp", "mlx-lm", "omlx", "polystrata"} {
		t.Run(family, func(t *testing.T) {
			f := newLocalQueueFixture(t, family)
			tasks, failure := f.s.StartCandidateRuns(CandidateRunsRequest{Candidates: f.candidates})
			mustAPI(t, failure)
			for _, task := range f.done(t, tasks) {
				if task.State != "done" || task.Exit.ExitCode != 0 {
					t.Fatalf("%+v", task)
				}
			}
			f.mu.Lock()
			pids, bundles := slices.Clone(f.bindPIDs), slices.Clone(f.runBundles)
			f.mu.Unlock()
			if len(pids) != 2 || pids[0] != pids[1] || !reflect.DeepEqual(bundles, []string{"zh-core", "zh-svg-pelican"}) || f.s.Engine().Pid != pids[0] {
				t.Fatalf("expected same owned engine pid reused across group bundles, got pids=%v bundles=%v eng=%+v", pids, bundles, f.s.Engine())
			}

			nextPath := filepath.Join(f.workspace, "candidates", "zh-core-next", "candidate.toml")
			must(t, f.writeConfig(nextPath, "zh-core"))
			nextCand := CandidateRun{CandidatePath: nextPath, Bundle: "zh-core", Family: family}
			nextTasks, failure := f.s.StartCandidateRuns(CandidateRunsRequest{Candidates: []CandidateRun{nextCand}, AllowSingleBundle: true})
			mustAPI(t, failure)
			for _, task := range f.done(t, nextTasks) {
				if task.State != "done" || task.Exit.ExitCode != 0 {
					t.Fatalf("%+v", task)
				}
			}
			f.mu.Lock()
			allPIDs := slices.Clone(f.bindPIDs)
			f.mu.Unlock()
			if len(allPIDs) != 3 || allPIDs[2] == pids[0] || f.s.Engine().Pid != allPIDs[2] {
				t.Fatalf("expected fresh engine pid for new group, got %v eng=%+v", allPIDs, f.s.Engine())
			}
			if _, err := proctree.StartTicks(pids[0]); !os.IsNotExist(err) {
				t.Fatal("first group service survived cross-group handoff", err)
			}
		})
	}
}

func writeDirtyHostMarker(t *testing.T, path string, dirty bool, token string, pid, ticks, workerPID, workerTicks int64) {
	t.Helper()
	doc := map[string]any{
		"schema_version": 1, "dirty": dirty, "dirty_token": token,
		"run_id": "20261124T074759Z-prev", "kind": "run", "endpoint": "http://127.0.0.1:53050",
		"server_pid": pid, "process_start_ticks": ticks,
	}
	if workerPID > 0 {
		doc["local_service"] = map[string]any{
			"definition": "local-host-service.v1", "scope_sha256": "5eb0ffd86be23c6d0ce1d2e10d1e01e5b356cbc2a11e84fd5f5f6ef943cb416a",
			"service": map[string]any{
				"pid": pid, "start_ticks": ticks,
				"workers": []map[string]any{{"pid": workerPID, "start_ticks": workerTicks}},
			},
		}
	}
	mustWriteJSON(t, path, doc, 0o600)
}

func TestWithDirtyRecoveryArgsSafetyBoundaries(t *testing.T) {
	s := testService(t)
	live := map[int64]int64{}
	s.identityReader = func(pid int64) (int64, error) {
		if ticks, ok := live[pid]; ok {
			return ticks, nil
		}
		return 0, os.ErrNotExist
	}
	empty := dirtyRecovery{}
	want := dirtyRecovery{Confirm: true, Token: "tok-dirty", Note: studioDirtyRecoveryNote}

	writeDirtyHostMarker(t, s.hostStatePath, false, "tok-clean", 100, 1000, 0, 0)
	if got := s.dirtyRecoveryForProcess(200, 2000); got != empty {
		t.Fatalf("unexpected recovery on clean marker: %+v", got)
	}

	writeDirtyHostMarker(t, s.hostStatePath, true, "tok-dirty", 100, 1000, 101, 1001)
	if got := s.dirtyRecoveryForProcess(200, 2000); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := s.dirtyRecoveryForProcess(100, 1000); got != empty {
		t.Fatalf("must not recover for same process: %+v", got)
	}
	live[100] = 1000
	if got := s.dirtyRecoveryForProcess(200, 2000); got != empty {
		t.Fatalf("must not recover while old server alive: %+v", got)
	}
	delete(live, 100)
	live[101] = 1001
	if got := s.dirtyRecoveryForProcess(200, 2000); got != empty {
		t.Fatalf("must not recover while old worker alive: %+v", got)
	}
	live[101] = 9999
	if got := s.dirtyRecoveryForProcess(200, 2000); got != want {
		t.Fatalf("expected recovery when old PID has new start_ticks, got %+v", got)
	}
}
