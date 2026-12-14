package core

import (
	"context"
	"slices"
	"testing"
	"time"
)

func sweepRunnerRecord(id string, contexts ...int64) SweepRecord {
	rec := sweepFixture(id, now())
	rec.State, rec.Items = SweepStateRunning, nil
	for i, ctx := range contexts {
		req := StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: ctx}
		rec.Items = append(rec.Items, SweepItem{SweepPlanItem: SweepPlanItem{Index: i, Status: SweepItemPending, Request: req}, Round: sweepParamRound})
	}
	return rec
}

func startFakeSweep(t *testing.T, s *Service, f *fakeSweepTarget, rec SweepRecord) chan struct{} {
	t.Helper()
	s.sweepTarget = f
	claim, apiErr := s.claimSweepOn(rec.ID, LocalNodeID, false)
	mustAPI(t, apiErr)
	mustAPI(t, s.saveSweep(&rec))
	s.launchSweep(claim, rec)
	return claim.done
}

func waitSweepDone(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("sweep did not finish")
	}
}

func TestSweepRunnerContinuesPastFailures(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.startErr[2000], f.readyErr[3000], f.runFail[4000] = Err("insufficient_memory"), Err("engine_start_failed"), true
	rec := sweepRunnerRecord("mixed", 1000, 2000, 3000, 4000, 5000)
	rec.Items[4].Status, rec.Items[4].Reason = SweepItemExcluded, SweepExcludeMemoryExceeded
	waitSweepDone(t, startFakeSweep(t, env.s, f, rec))
	got, apiErr := env.s.LoadSweep("mixed")
	mustAPI(t, apiErr)
	want := []string{SweepItemDone, SweepItemFailed, SweepItemFailed, SweepItemFailed, SweepItemExcluded}
	for i, it := range got.Items {
		if it.Status != want[i] {
			t.Errorf("item %d status %s want %s (%+v)", i, it.Status, want[i], it.Error)
		}
	}
	if done := got.Items[0]; done.RunID != "run-svc-1000" || done.ReportPath == "" || *done.Metrics.Passed != 97 || done.Exclusivity != "exclusive" || len(done.Command) == 0 || done.FinishedAt == "" {
		t.Fatalf("done item %+v", done)
	}
	if got.Items[1].Error.Code != "insufficient_memory" || got.Items[2].Error.Code != "engine_start_failed" || len(got.Items[2].LogTail) == 0 || got.Items[3].Error.Code != "cli_error" ||
		got.State != SweepStateCompleted || env.s.ActiveSweepID() != "" || got.Items[3].RunID != "run-svc-4000" || got.Items[3].RunPath == "" {
		t.Fatalf("unexpected mixed sweep outcome: state=%s active=%q items=%+v", got.State, env.s.ActiveSweepID(), got.Items)
	}
	if slices.Contains(f.stopped, "someone-else") || f.maxActive != 1 || f.active != 0 || len(f.started) != len(f.stopped) {
		t.Fatalf("service lifecycle: max %d active %d started %v stopped %v", f.maxActive, f.active, f.started, f.stopped)
	}
}

func TestSweepRunnerCancelStopsServiceAndSkipsRest(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.block = true
	done := startFakeSweep(t, env.s, f, sweepRunnerRecord("cancel", 1000, 2000))
	<-f.runStarted
	mustAPI(t, env.s.CancelSweep("cancel"))
	waitSweepDone(t, done)
	got, _ := env.s.LoadSweep("cancel")
	if got.State != SweepStateCancelled || got.Items[0].Status != SweepItemSkipped || got.Items[1].Status != SweepItemSkipped ||
		f.active != 0 || f.tasks["task-svc-1000"].State != "cancelled" || len(f.started) != 1 {
		t.Fatalf("cancel result %+v active=%d tasks=%+v", got, f.active, f.tasks)
	}
	if env.s.CancelSweep("cancel") == nil {
		t.Fatal("cancel after finish accepted")
	}
}

func TestSweepRunnerInterruptedThenContinueRestartsCurrentItem(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.block = true
	done := startFakeSweep(t, env.s, f, sweepRunnerRecord("resume", 1000, 2000))
	<-f.runStarted
	env.s.mu.Lock()
	env.s.sweepCancel()
	env.s.mu.Unlock()
	waitSweepDone(t, done)
	if got, _ := env.s.LoadSweep("resume"); got.State != SweepStateInterrupted || got.Items[0].Status != SweepItemRunning || got.Items[0].RunPath != "/runs/svc-1000" {
		t.Fatalf("interrupted view %+v", got)
	}
	f.block = false
	_, apiErr := env.s.ContinueSweep(context.Background(), "resume", false)
	mustAPI(t, apiErr)
	waitSweepDone(t, env.s.sweepDone)
	if got, _ := env.s.LoadSweep("resume"); got.State != SweepStateCompleted || got.Items[0].Status != SweepItemDone || got.Items[1].Status != SweepItemDone || len(f.fresh) != 3 || f.fresh[1] != "svc-1000" {
		t.Fatalf("continued %+v fresh %v", got, f.fresh)
	}
	if _, err := env.s.ContinueSweep(context.Background(), "resume", false); err == nil {
		t.Fatal("completed sweep continued")
	}
}

func TestSweepRunnerAbortsWhenServiceDoesNotStop(t *testing.T) {
	env, f := newSweepStoreEnv(t, "", 1, 0), newFakeSweepTarget()
	f.stopErr[1000] = Err("engine_stop_failed")
	waitSweepDone(t, startFakeSweep(t, env.s, f, sweepRunnerRecord("stuck", 1000, 2000)))
	if got, _ := env.s.LoadSweep("stuck"); got.State != SweepStateInterrupted || got.Items[0].Status != SweepItemFailed || got.Items[0].Error.Code != "engine_stop_failed" || got.Items[1].Status != SweepItemPending {
		t.Fatalf("stop failure %+v", got)
	}
}

func TestSweepHoldsQueueAgainstOtherWork(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	hold, apiErr := env.s.claimSweepOn("hold", LocalNodeID, false)
	mustAPI(t, apiErr)
	defer env.s.abortClaim(hold)
	env.s.mu.Lock()
	blocked, own := env.s.admitRunLocked(), env.s.admitRunForLocked("hold")
	env.s.mu.Unlock()
	if blocked == nil || blocked.Details["reason"] != "sweep_active" || own != nil {
		t.Fatalf("admission blocked=%v own=%v", blocked, own)
	}
	if _, err := env.s.StartStandalone(context.Background(), StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 4096}); err == nil {
		t.Fatal("standalone start allowed during sweep")
	}
	if _, err := env.s.claimSweepOn("other", LocalNodeID, true); err == nil || err.Details["reason"] != "sweep_active" {
		t.Fatalf("second sweep: %v", err)
	}
}

func TestLocalSweepTargetStartsWithoutSavingPreset(t *testing.T) {
	s, _, engine := setupMultiServiceTestEnv(t, map[string]int64{"tiny.gguf": 4}, nil)
	local, apiErr := s.claimSweepOn("local", LocalNodeID, false)
	mustAPI(t, apiErr)
	defer s.abortClaim(local)
	target := localSweepTarget{s: s}
	svc, command, apiErr := target.StartService(context.Background(), "local", StandaloneStartRequest{Model: "tiny.gguf", Engine: engine, ContextSize: 4096})
	mustAPI(t, apiErr)
	if len(command) < 2 || command[0] == "" {
		t.Fatalf("command %v", command)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, apiErr = target.WaitReady(ctx, svc.ServiceID)
	mustAPI(t, apiErr)
	if presets := s.RecentServices(); len(presets) != 0 {
		t.Fatalf("sweep launch saved presets: %+v", presets)
	}
	mustAPI(t, target.StopService(ctx, "local", svc.ServiceID))
	if st, ok := s.ManagedService(svc.ServiceID); ok && isActiveServiceState(st.State) {
		t.Fatalf("service still active: %+v", st)
	}
}

func TestActiveSweepBlocksWorkspaceCleanupAndAssetDeletion(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	hold, apiErr := env.s.claimSweepOn("active-sweep-1", LocalNodeID, false)
	mustAPI(t, apiErr)
	defer env.s.abortClaim(hold)
	if _, err := env.s.CleanWorkspaceArtifacts(); err == nil || err.Code != "run_active" {
		t.Fatalf("expected run_active during active sweep cleanup, got %v", err)
	}
	env.s.mu.Lock()
	busy := env.s.assetWorkspaceBusyLocked()
	env.s.mu.Unlock()
	if !busy {
		t.Fatal("assetWorkspaceBusyLocked must be true while activeSweep is set")
	}
}
