package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/localnode"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestLocalOwnerHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	select {
	case <-sigCh:
	case <-time.After(10 * time.Minute):
	}
	os.Exit(0)
}

func stageBShortTempDir(t *testing.T) string {
	t.Helper()
	base := "/tmp"
	if runtime.GOOS == "windows" {
		base = ""
	}
	dir, err := os.MkdirTemp(base, "iyd-b2-*")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

var (
	stageBInferyarddOnce sync.Once
	stageBInferyarddDir  string
	stageBInferyarddBin  string
	stageBInferyarddErr  error
)

func cleanupStageBInferyardd() {
	if stageBInferyarddDir != "" {
		_ = os.RemoveAll(stageBInferyarddDir)
	}
}

func buildStageBInferyardd(t *testing.T) string {
	t.Helper()
	stageBInferyarddOnce.Do(func() {
		binName := "inferyardd"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		dir, err := os.MkdirTemp("", "iyd-bin-*")
		if err != nil {
			stageBInferyarddErr = err
			return
		}
		stageBInferyarddDir = dir
		binPath := filepath.Join(dir, binName)
		studioRoot, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			stageBInferyarddErr = err
			return
		}
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/inferyardd")
		cmd.Dir, cmd.Env = studioRoot, append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			stageBInferyarddErr = errors.New("build inferyardd: " + err.Error() + "\n" + string(out))
			return
		}
		stageBInferyarddBin = binPath
	})
	if stageBInferyarddErr != nil {
		t.Fatal(stageBInferyarddErr)
	}
	return stageBInferyarddBin
}

func stageBHelperParams(t *testing.T, serviceID, retention string) localnode.StartServiceParams {
	t.Helper()
	exe, err := os.Executable()
	must(t, err)
	return localnode.StartServiceParams{ServiceID: serviceID, Cmd: exe, Args: []string{"-test.run=^TestLocalOwnerHelperProcess$"}, Env: []string{"GO_WANT_HELPER_PROCESS=1"}, Retention: retention}
}

func stageBCLIStartArgs(sockPath, serviceID, exe, retention string) []string {
	return []string{"service", "start", "--socket", sockPath, "--id", serviceID, "--cmd", exe, "--retention", retention, "--env", "GO_WANT_HELPER_PROCESS=1", "--", "-test.run=^TestLocalOwnerHelperProcess$"}
}

func runInferyarddJSON(bin string, dst any, args ...string) (string, error) {
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stderr.String(), err
	}
	if dst != nil {
		return stdout.String(), json.Unmarshal(stdout.Bytes(), dst)
	}
	return "", nil
}

func mustRunInferyarddJSON(t *testing.T, bin string, dst any, args ...string) {
	t.Helper()
	if detail, err := runInferyarddJSON(bin, dst, args...); err != nil {
		t.Fatalf("inferyardd %v failed: %v (%s)", args, err, detail)
	}
}

func newStageBService(t *testing.T, cfg localnode.DialConfig) *Service {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := New(ctx, Options{SettingsPath: filepath.Join(dir, "settings.json"), HostStatePath: filepath.Join(dir, "host.json"), LocalNode: &cfg})
	must(t, err)
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()); cancel() })
	return svc
}

func newStageBDaemonService(t *testing.T, cfg localnode.DialConfig) (*Service, localnode.StatusResult) {
	t.Helper()
	svc := newStageBService(t, cfg)
	status, apiErr := svc.LocalOwnerStatus(context.Background())
	if !svc.HasLocalOwner() || apiErr != nil || status.PID <= 0 || status.DBIntegrity != "ok" {
		t.Fatalf("unexpected LocalOwnerStatus: has=%v status=%+v err=%v", svc.HasLocalOwner(), status, apiErr)
	}
	registerStageBCleanup(t, status.PID, status.StartTicks, true)
	return svc, status
}

func mustStartStageBService(t *testing.T, svc *Service, id, retention string) localnode.ServiceRecord {
	t.Helper()
	rec, apiErr := svc.StartLocalOwnedService(context.Background(), stageBHelperParams(t, id, retention))
	if apiErr != nil || rec.PID <= 0 {
		t.Fatalf("StartLocalOwnedService(%s): rec=%+v err=%v", id, rec, apiErr)
	}
	registerStageBCleanup(t, rec.PID, rec.StartTicks, false)
	return rec
}

func registerStageBCleanup(t *testing.T, pid, ticks int64, graceful bool) {
	t.Helper()
	t.Cleanup(func() {
		if cur, err := proctree.StartTicks(pid); pid <= 0 || ticks <= 0 || err != nil || cur != ticks {
			return
		}
		if graceful {
			_ = proctree.SignalPID(pid, syscall.SIGTERM)
			if waitStageBGone(pid, ticks, 3*time.Second) {
				return
			}
		}
		_ = proctree.SignalPID(pid, os.Kill)
		_ = waitStageBGone(pid, ticks, 2*time.Second)
	})
}

func assertStageBAlive(t *testing.T, pid, ticks int64) {
	t.Helper()
	if cur, err := proctree.StartTicks(pid); err != nil || cur != ticks {
		t.Fatalf("expected pid=%d ticks=%d alive, got ticks=%d err=%v", pid, ticks, cur, err)
	}
}

func waitStageBGone(pid, ticks int64, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if cur, err := proctree.StartTicks(pid); errors.Is(err, os.ErrNotExist) || (err == nil && cur != ticks) {
			return true
		}
	}
	return false
}

func mustWaitStageBGone(t *testing.T, pid, ticks int64) {
	t.Helper()
	if !waitStageBGone(pid, ticks, 3*time.Second) {
		t.Fatalf("process pid=%d ticks=%d still alive", pid, ticks)
	}
}

func findSliceService(slice NodeRuntimeSlice, id string) (EngineState, bool) {
	if i := slices.IndexFunc(slice.Services, func(s EngineState) bool { return s.ServiceID == id }); i >= 0 {
		return slice.Services[i], true
	}
	return EngineState{}, false
}

func findSliceTask(slice NodeRuntimeSlice, id string) (RunTask, bool) {
	if i := slices.IndexFunc(slice.Tasks, func(tk RunTask) bool { return tk.TaskId == id }); i >= 0 {
		return slice.Tasks[i], true
	}
	return RunTask{}, false
}

func runConcurrentServiceStartRace(t *testing.T, svc *Service, bin, sockPath, testExe, id string) localnode.ServiceRecord {
	t.Helper()
	gate, wg := make(chan struct{}), sync.WaitGroup{}
	var studioRec, cliRec localnode.ServiceRecord
	var studioErr *ApiError
	var cliErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-gate
		studioRec, studioErr = svc.StartLocalOwnedService(context.Background(), stageBHelperParams(t, id, localnode.RetentionKeepOnExit))
	}()
	go func() {
		defer wg.Done()
		<-gate
		_, cliErr = runInferyarddJSON(bin, &cliRec, stageBCLIStartArgs(sockPath, id, testExe, localnode.RetentionKeepOnExit)...)
	}()
	close(gate)
	wg.Wait()
	if (studioErr == nil) == (cliErr == nil) {
		t.Fatalf("expected exactly 1 winner for %s; studioErr=%v cliErr=%v", id, studioErr, cliErr)
	}
	if cliErr == nil {
		return cliRec
	}
	return studioRec
}

func TestStageBStudioAndCLIConcurrentSingleOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin, stateDir, lockDir, ctx := buildStageBInferyardd(t), stageBShortTempDir(t), t.TempDir(), context.Background()
	sockPath := filepath.Join(stateDir, localnode.DefaultSocketName)
	svc, _ := newStageBDaemonService(t, localnode.DialConfig{StateDir: stateDir, SocketPath: sockPath, HostLockDir: lockDir, DaemonBinary: bin})

	testExe, err := os.Executable()
	must(t, err)
	var cliSvc localnode.ServiceRecord
	mustRunInferyarddJSON(t, bin, &cliSvc, stageBCLIStartArgs(sockPath, "svc-cli", testExe, localnode.RetentionKeepOnExit)...)
	registerStageBCleanup(t, cliSvc.PID, cliSvc.StartTicks, false)
	assertStageBAlive(t, cliSvc.PID, cliSvc.StartTicks)
	mustRunInferyarddJSON(t, bin, nil, "job", "enqueue", "--socket", sockPath, "--id", "job-cli")

	slice, cursor0, err := svc.ReadNodeRuntime(LocalNodeID)
	must(t, err)
	if got, ok := findSliceService(slice, "svc-cli"); !ok || got.Pid != cliSvc.PID || got.State != localnode.ServiceStateRunning || got.Origin != EngineOriginStandalone {
		t.Fatalf("ReadNodeRuntime missing CLI service: got=%+v ok=%v", got, ok)
	}
	if got, ok := findSliceTask(slice, "job-cli"); !ok || got.State != localnode.JobStateQueued || !got.Queued {
		t.Fatalf("ReadNodeRuntime missing CLI job: got=%+v ok=%v", got, ok)
	}

	studioSvc := mustStartStageBService(t, svc, "svc-studio", localnode.RetentionStopWithOwner)
	if _, err := svc.EnqueueLocalOwnedJob(ctx, "job-studio"); err != nil {
		t.Fatalf("EnqueueLocalOwnedJob(job-studio): %v", err)
	}
	if _, err := svc.EnqueueLocalOwnedJob(ctx, "job-studio-cancel"); err != nil {
		t.Fatalf("EnqueueLocalOwnedJob(job-studio-cancel): %v", err)
	}
	if cancelled, err := svc.CancelLocalOwnedJob(ctx, "job-studio-cancel"); err != nil || cancelled.State != localnode.JobStateCancelled {
		t.Fatalf("CancelLocalOwnedJob(job-studio-cancel): job=%+v err=%v", cancelled, err)
	}

	delta, err := svc.PollRuntimeDelta(LocalNodeID, cursor0)
	must(t, err)
	if !delta.Changed || delta.Snapshot == nil {
		t.Fatalf("expected PollRuntimeDelta change, got %+v", delta)
	}
	if s, ok := findSliceService(*delta.Snapshot, "svc-studio"); !ok || s.Pid != studioSvc.PID {
		t.Fatalf("delta missing svc-studio: %+v", delta.Snapshot.Services)
	}
	if tk, ok := findSliceTask(*delta.Snapshot, "job-studio"); !ok || !tk.Queued {
		t.Fatalf("delta missing job-studio: %+v", delta.Snapshot.Tasks)
	}

	winner := runConcurrentServiceStartRace(t, svc, bin, sockPath, testExe, "svc-race")
	registerStageBCleanup(t, winner.PID, winner.StartTicks, false)
	assertStageBAlive(t, winner.PID, winner.StartTicks)
	listed, apiErr := svc.ListLocalOwnedServices(ctx)
	if apiErr != nil {
		t.Fatalf("ListLocalOwnedServices: %v", apiErr)
	}
	raceRows := 0
	for _, rec := range listed {
		if rec.ServiceID == "svc-race" {
			raceRows++
			if rec.PID != winner.PID || rec.State != localnode.ServiceStateRunning {
				t.Fatalf("svc-race mismatch: want pid=%d running, got %+v", winner.PID, rec)
			}
		}
	}
	if raceRows != 1 {
		t.Fatalf("expected 1 SQLite row for svc-race, got %d", raceRows)
	}
	if _, apiErr := svc.StopLocalOwnedService(ctx, "svc-race"); apiErr != nil {
		t.Fatalf("stop svc-race: %v", apiErr)
	}
	mustWaitStageBGone(t, winner.PID, winner.StartTicks)

	must(t, svc.ShutdownWithOptions(ctx, true))
	mustWaitStageBGone(t, studioSvc.PID, studioSvc.StartTicks)
	assertStageBAlive(t, cliSvc.PID, cliSvc.StartTicks)

	var afterServices localnode.ListServicesResult
	var afterJobs localnode.ListJobsResult
	mustRunInferyarddJSON(t, bin, &afterServices, "service", "list", "--socket", sockPath)
	mustRunInferyarddJSON(t, bin, &afterJobs, "job", "list", "--socket", sockPath)
	svcByID, jobState := map[string]localnode.ServiceRecord{}, map[string]string{}
	for _, rec := range afterServices.Services {
		svcByID[rec.ServiceID] = rec
	}
	for _, j := range afterJobs.Jobs {
		jobState[j.JobID] = j.State
	}
	if svcByID["svc-studio"].State != localnode.ServiceStateStopped || svcByID["svc-cli"].State != localnode.ServiceStateRunning || svcByID["svc-cli"].PID != cliSvc.PID {
		t.Fatalf("unexpected post-shutdown services: studio=%+v cli=%+v", svcByID["svc-studio"], svcByID["svc-cli"])
	}
	if jobState["job-studio"] != localnode.JobStateCancelled || jobState["job-cli"] != localnode.JobStateQueued {
		t.Fatalf("unexpected post-shutdown job states: %+v", jobState)
	}
	mustRunInferyarddJSON(t, bin, nil, "service", "stop", "--socket", sockPath, "--id", "svc-cli")
	mustWaitStageBGone(t, cliSvc.PID, cliSvc.StartTicks)
}

func TestStageBStudioKeepStandaloneKill9ReopenAdoptsAndStops(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin, stateDir, lockDir, ctx := buildStageBInferyardd(t), stageBShortTempDir(t), t.TempDir(), context.Background()
	dialCfg := localnode.DialConfig{StateDir: stateDir, SocketPath: filepath.Join(stateDir, localnode.DefaultSocketName), HostLockDir: lockDir, DaemonBinary: bin}

	svc1, status1 := newStageBDaemonService(t, dialCfg)
	kept := mustStartStageBService(t, svc1, "svc-keep", localnode.RetentionKeepOnExit)
	must(t, svc1.ShutdownWithOptions(ctx, false))
	assertStageBAlive(t, kept.PID, kept.StartTicks)

	must(t, proctree.SignalPID(status1.PID, os.Kill))
	mustWaitStageBGone(t, status1.PID, status1.StartTicks)
	assertStageBAlive(t, kept.PID, kept.StartTicks)

	svc2, status2 := newStageBDaemonService(t, dialCfg)
	if status2.PID == status1.PID {
		t.Fatalf("expected restarted daemon PID != %d", status1.PID)
	}
	slice, _, err := svc2.ReadNodeRuntime(LocalNodeID)
	must(t, err)
	if adopted, ok := findSliceService(slice, "svc-keep"); !ok || adopted.Pid != kept.PID || adopted.StartTicks != kept.StartTicks || !adopted.Adopted || adopted.State != localnode.ServiceStateRunning {
		t.Fatalf("expected adopted svc-keep pid=%d ticks=%d, got=%+v ok=%v", kept.PID, kept.StartTicks, adopted, ok)
	}
	if stopped, err := svc2.StopLocalOwnedService(ctx, "svc-keep"); err != nil || stopped.State != localnode.ServiceStateStopped {
		t.Fatalf("StopLocalOwnedService(svc-keep): rec=%+v err=%v", stopped, err)
	}
	mustWaitStageBGone(t, kept.PID, kept.StartTicks)
	afterSlice, _, err := svc2.ReadNodeRuntime(LocalNodeID)
	must(t, err)
	if _, stillPresent := findSliceService(afterSlice, "svc-keep"); stillPresent {
		t.Fatalf("expected svc-keep gone from active slice, got %+v", afterSlice.Services)
	}
}

func TestStageBStudioHostLockCoexistence(t *testing.T) {
	stateDir, lockDir, ctx := stageBShortTempDir(t), t.TempDir(), context.Background()
	lockPath, statePath := filepath.Join(lockDir, "inferyard-host.lock"), filepath.Join(lockDir, "inferyard-host.state.json")
	d, err := localnode.Start(localnode.Config{StateDir: stateDir, HostLockDir: lockDir})
	must(t, err)
	t.Cleanup(func() { _ = d.Close() })
	svc := newStageBService(t, localnode.DialConfig{StateDir: stateDir, SocketPath: d.SocketPath()})

	cleanJSON := `{"schema_version":1,"dirty":false,"dirty_token":"prior-token-123","run_id":"run-prev","kind":"run","endpoint":"http://127.0.0.1:8080","server_pid":4242,"process_start_ticks":9001,"request_id":"req-prev"}`
	mustWriteFile(t, statePath, []byte(cleanJSON), 0o600)
	if res, err := svc.CheckLocalHostLock(ctx); err != nil || !res.Allowed || res.Dirty || res.DirtyToken != "prior-token-123" {
		t.Fatalf("expected clean state with lingering dirty_token ALLOWED, got %+v err=%v", res, err)
	}
	mustWriteFile(t, statePath, []byte(`{"schema_version":1,"dirty":true,"dirty_token":"active-token","run_id":"run-crash","kind":"run","endpoint":"http://127.0.0.1:8080","server_pid":4242,"process_start_ticks":9001,"request_id":"req-crash"}`), 0o600)
	if res, err := svc.CheckLocalHostLock(ctx); err != nil || res.Allowed || !res.Dirty || res.Reason != "host_state_dirty" {
		t.Fatalf("expected dirty=true BLOCKED (host_state_dirty), got %+v err=%v", res, err)
	}
	mustWriteFile(t, statePath, []byte(cleanJSON), 0o600)
	extLock, err := localnode.AcquireExclusiveLock(lockPath)
	must(t, err)
	if res, err := svc.CheckLocalHostLock(ctx); err != nil || res.Allowed || res.Reason != "host_lock_held" {
		_ = extLock.Close()
		t.Fatalf("expected held external flock BLOCKED (host_lock_held), got %+v err=%v", res, err)
	}
	must(t, extLock.Close())
	if res, err := svc.CheckLocalHostLock(ctx); err != nil || !res.Allowed {
		t.Fatalf("expected ALLOWED after external flock release, got %+v err=%v", res, err)
	}
}

func TestStageBStudioUnreadableIdentityRefusesStop(t *testing.T) {
	stateDir, ctx := stageBShortTempDir(t), context.Background()
	var corruptReads atomic.Bool
	var signalCalls atomic.Int32
	d, err := localnode.Start(localnode.Config{
		StateDir: stateDir,
		ProcessOps: localnode.ProcessOps{
			ReadTicks: func(pid int64) (int64, error) {
				if realTicks, err := proctree.StartTicks(pid); err != nil || !corruptReads.Load() {
					return realTicks, err
				}
				return 0, os.ErrPermission
			},
			Signal: func(pid int64, sig os.Signal) error { signalCalls.Add(1); return proctree.SignalPID(pid, sig) },
		},
	})
	must(t, err)
	t.Cleanup(func() { _ = d.Close() })
	svc := newStageBService(t, localnode.DialConfig{StateDir: stateDir, SocketPath: d.SocketPath()})
	started := mustStartStageBService(t, svc, "svc-unreadable", localnode.RetentionKeepOnExit)

	corruptReads.Store(true)
	if _, apiErr := svc.StopLocalOwnedService(ctx, "svc-unreadable"); apiErr == nil || apiErr.Code != localnode.ErrIdentityUnverified.Error() {
		t.Fatalf("expected ApiError code=%q, got %+v", localnode.ErrIdentityUnverified.Error(), apiErr)
	}
	if got := signalCalls.Load(); got != 0 {
		t.Fatalf("expected 0 signals sent when identity unreadable, got %d", got)
	}
	assertStageBAlive(t, started.PID, started.StartTicks)
	services, apiErr := svc.ListLocalOwnedServices(ctx)
	if apiErr != nil || len(services) != 1 || services[0].State != localnode.ServiceStateIdentityUnverified {
		t.Fatalf("expected persisted state=identity_unverified, got %+v err=%v", services, apiErr)
	}
}
