package core

import (
	"context"
	"fmt"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/inferyard"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestOrderedShutdownDrainsRealRunBeforeEngine(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	workspace, candidate := engineWorkspace(t, freePort(t))
	drained, ready := filepath.Join(workspace, "drained"), filepath.Join(workspace, "ready")
	s := engineService(t, workspace)
	_, apiErr := s.StartEngine(candidate)
	mustAPI(t, apiErr)
	engine := pollEngine(t, s, "running")
	t.Cleanup(SetTestExecuteSingleRun(func(ctx context.Context, _ iyruntime.SingleRunOptions) iyruntime.RunResult {
		_ = os.WriteFile(ready, []byte("ready"), 0o600)
		<-ctx.Done()
		time.Sleep(150 * time.Millisecond)
		resp, err := http.Get(engine.Endpoint + "/health")
		if err != nil || resp.StatusCode != 200 {
			return iyruntime.RunResult{ExitCode: 4, Status: "error", Completeness: "incomplete"}
		}
		resp.Body.Close()
		_ = os.WriteFile(drained, []byte("drained"), 0o600)
		return iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "interrupted", Completeness: "incomplete"}
	}))
	cfg := config(t, *s.resultsRoot(s.userSettings()), "zh-core")
	tasks, apiErr := s.StartRuns(StartRunsRequest{ConfigPaths: []string{cfg}, AllowSingleBundle: ptr(true)})
	mustAPI(t, apiErr)
	wait(t, func() bool { _, e := os.Stat(ready); return e == nil })
	if _, e := s.StopEngine(); e == nil || e.Code != "run_active" {
		t.Fatalf("stop during run: %v", e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	must(t, s.Shutdown(ctx))
	mustExist(t, drained)
	if detail, e := s.RunDetail(tasks[0].TaskId); e != nil || detail.Task.State != "cancelled" || detail.Task.Exit == nil {
		t.Fatalf("run not finalized: %+v %v", detail, e)
	}
	s.mu.Lock()
	primary := s.primaryEngineLocked()
	s.mu.Unlock()
	if s.Engine().State != "stopped" || primary == nil || primary.cmd.ProcessState == nil {
		t.Fatal("shutdown returned before engine reaped")
	}
	if _, e := proctree.StartTicks(engine.Pid); !os.IsNotExist(e) {
		t.Fatalf("process survived: %v", e)
	}
	if _, e := s.StartRuns(StartRunsRequest{ConfigPaths: []string{cfg}, AllowSingleBundle: ptr(true)}); e == nil {
		t.Fatal("shutdown accepted run")
	}
	if _, e := s.StartEngine(candidate); e == nil || e.Code != "service_closing" {
		t.Fatalf("shutdown accepted engine: %v", e)
	}
	must(t, s.Shutdown(ctx))
}

func TestBindingRecoveryAcrossRestartAndCrash(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	workspace, candidate := engineWorkspace(t, freePort(t))
	s := engineService(t, workspace)
	_, apiErr := s.StartEngine(candidate)
	mustAPI(t, apiErr)
	engine := pollEngine(t, s, "running")
	ticks, err := proctree.StartTicks(engine.Pid)
	must(t, err)
	bound := filepath.Join(workspace, "bound", "zh-core-1")
	content := []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", engine.Pid, ticks))
	path := filepath.Join(bound, "config.toml")
	mustWriteFile(t, path, content, 0600)

	reopened := engineService(t, workspace)
	reopened.mu.Lock()
	reopenedPrimary := reopened.primaryEngineLocked()
	reopened.mu.Unlock()
	if reopened.Engine().State != "orphaned" || reopenedPrimary != nil {
		t.Fatal("ownership hint must not adopt managed child")
	}
	if alive, e := reopened.BindingAlive(bound); e != nil || !alive {
		t.Fatalf("live binding: %v %v", alive, e)
	}
	_, apiErr = reopened.StopEngine()
	mustAPI(t, apiErr)
	if alive, e := reopened.BindingAlive(bound); e != nil || !alive {
		t.Fatal("stopped unowned process")
	}
	mustWriteFile(t, path, []byte(fmt.Sprintf("[endpoint]\nserver_pid = %d\nprocess_start_ticks = %d\n", engine.Pid, ticks+1)), 0600)
	if alive, e := reopened.BindingAlive(bound); e != nil || alive {
		t.Fatalf("PID reuse accepted: %v %v", alive, e)
	}
	mustWriteFile(t, path, content, 0600)
	s.mu.Lock()
	killTarget := s.primaryEngineLocked()
	s.mu.Unlock()
	_ = killTarget.cmd.Process.Kill()
	pollEngine(t, s, "failed")
	if alive, e := reopened.BindingAlive(bound); e != nil || alive {
		t.Fatalf("dead binding: %v %v", alive, e)
	}
	_, apiErr = reopened.StopOrphanEngine()
	mustAPI(t, apiErr)
	_, apiErr = reopened.StartEngine(candidate)
	mustAPI(t, apiErr)
	pollEngine(t, reopened, "running")
	if alive, e := reopened.BindingAlive(bound); e != nil || alive {
		t.Fatal("new service incorrectly revived old binding")
	}
	if after, _ := os.ReadFile(path); string(after) != string(content) {
		t.Fatal("old binding overwritten")
	}
}

func TestStartValidationRejectsBeforeLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, path, code, startupCode string
		args                          []string
	}{
		{"wildcard", "", "engine_host_not_loopback", "", []string{"--host", "0.0.0.0", "--port", "48857"}},
		{"inline", "", "engine_host_not_loopback", "", []string{"--host=192.168.1.1", "--port=48857"}},
		{"credential", "", "cli_blocked", "engine_credentials_forbidden", []string{"--host", "127.0.0.1", "--port", "48857", "--api-key=secret"}},
		{"token", "", "cli_blocked", "engine_credentials_forbidden", []string{"--host", "127.0.0.1", "--port", "48857", "sk-secret"}},
		{"missing", "/missing/engine", "engine_not_executable", "", []string{"--host", "127.0.0.1", "--port", "48857"}},
		{"permission", "non-executable", "engine_not_executable", "", []string{"--host", "127.0.0.1", "--port", "48857"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace, candidate := engineWorkspace(t, freePort(t))
			path, _ := os.Executable()
			if tc.path == "non-executable" {
				path = filepath.Join(workspace, "not-executable")
				mustWriteFile(t, path, []byte("not executable"), 0600)
			} else if tc.path != "" {
				path = tc.path
			}
			writeLegacyCandidateConfig(t, candidate, path, tc.args)
			s := engineService(t, workspace)
			_, e := s.StartEngine(candidate)
			if e == nil || e.Code != tc.code || strings.Contains(e.Message, "secret") || strings.Contains(fmt.Sprint(e.Details), "secret") {
				t.Fatalf("%+v", e)
			}
			if tc.startupCode != "" {
				if _, _, se := validateStartup(Startup{Path: path, Args: tc.args}); se == nil || se.Code != tc.startupCode {
					t.Fatalf("validateStartup=%+v, want %s", se, tc.startupCode)
				}
			}
			s.mu.Lock()
			rejectedPrimary := s.primaryEngineLocked()
			s.mu.Unlock()
			if rejectedPrimary != nil {
				t.Fatal("started rejected engine")
			}
			mustNotExist(t, filepath.Join(workspace, "logs"))
		})
	}
}

func ignoreHelperTermination() {
	if os.Getenv("ENGINE_IGNORE_TERM") == "1" {
		signal.Ignore(syscall.SIGTERM)
	}
}

func TestEngineLaunchDoesNotHoldServiceMuAndCleansUpOnConcurrentShutdown(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	ws, candidate := engineWorkspace(t, freePort(t))
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var blockedOnce atomic.Bool
	s := engineService(t, ws)
	s.identityReader = func(pid int64) (int64, error) {
		if blockedOnce.CompareAndSwap(false, true) {
			entered <- struct{}{}
			<-release
		}
		return proctree.StartTicks(pid)
	}
	startErrCh := make(chan *ApiError, 1)
	go func() {
		_, apiErr := s.StartEngine(candidate)
		startErrCh <- apiErr
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("engine launch did not reach identityReader")
	}

	// ManagedServices() must acquire Service.mu immediately while launch I/O is blocked.
	servicesDone := make(chan struct{})
	go func() {
		_ = s.ManagedServices()
		close(servicesDone)
	}()
	select {
	case <-servicesDone:
	case <-time.After(1 * time.Second):
		close(release)
		t.Fatal("ManagedServices() blocked on Service.mu while launchEngineProcess was in flight")
	}

	// Concurrent Shutdown() must enter closing immediately and wait for the in-flight launch to clean up.
	shutDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutDone <- s.Shutdown(ctx)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		closing := s.closing
		s.mu.Unlock()
		if closing {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)

	apiErr := <-startErrCh
	if apiErr == nil || apiErr.Code != "service_closing" {
		t.Fatalf("expected service_closing abort error, got %v", apiErr)
	}
	if err := <-shutDone; err != nil {
		t.Fatalf("Shutdown returned error: %v", err)
	}
	if st := s.Engine(); st.State != "" && st.State != "stopped" {
		t.Fatalf("expected no committed engine after aborted launch, got %+v", st)
	}
	if _, err := os.Stat(ownerPath(ws)); !os.IsNotExist(err) {
		t.Fatalf("expected owner file removed after aborted launch, stat err = %v", err)
	}
}

func TestStopActiveServicesAndWaitWaitsForInFlightLaunchAndStopsEngine(t *testing.T) {
	t.Setenv("ENGINE_HELPER", "1")
	ws, candidate := engineWorkspace(t, freePort(t))
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var blockedOnce atomic.Bool
	s := engineService(t, ws)
	s.identityReader = func(pid int64) (int64, error) {
		if blockedOnce.CompareAndSwap(false, true) {
			entered <- struct{}{}
			<-release
		}
		return proctree.StartTicks(pid)
	}

	startErrCh := make(chan *ApiError, 1)
	go func() {
		_, apiErr := s.StartEngine(candidate)
		startErrCh <- apiErr
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("engine launch did not reach identityReader")
	}

	stopErrCh := make(chan *ApiError, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErrCh <- s.StopActiveServicesAndWait(ctx)
	}()

	// StopActiveServicesAndWait must wait for the in-flight launch instead of returning early.
	select {
	case err := <-stopErrCh:
		close(release)
		t.Fatalf("StopActiveServicesAndWait returned prematurely while launch was in flight: %v", err)
	case <-time.After(80 * time.Millisecond):
	}

	close(release)
	if apiErr := <-startErrCh; apiErr != nil {
		t.Fatalf("StartEngine returned unexpected error: %v", apiErr)
	}
	if apiErr := <-stopErrCh; apiErr != nil {
		t.Fatalf("StopActiveServicesAndWait returned error: %v", apiErr)
	}
	if st := s.Engine(); isActiveServiceState(st.State) {
		t.Fatalf("expected engine stopped after StopActiveServicesAndWait, got %+v", st)
	}
}
