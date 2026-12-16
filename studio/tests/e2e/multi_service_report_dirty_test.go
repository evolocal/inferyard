package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"inferyard/internal/evidence"
	"inferyard/studio/internal/core"
)

func waitManagedServiceState(t *testing.T, svc *core.Service, serviceID, wantState string, timeout time.Duration) core.EngineState {
	t.Helper()
	var found core.EngineState
	waitUntil(t, timeout, 100*time.Millisecond, "service "+serviceID+" state "+wantState, func() bool {
		st, ok := svc.ManagedService(serviceID)
		found = st
		if wantState == "gone" {
			return !ok || st.State == "stopped"
		}
		if ok && st.State == "failed" {
			t.Fatalf("service %s failed: %+v", serviceID, st.Error)
		}
		return ok && st.State == wantState
	})
	return found
}

func assertEndpointHTTP(t *testing.T, endpoint string, wantAlive bool) {
	t.Helper()
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(endpoint + "/v1/models")
	if wantAlive {
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("expected %s alive, err=%v resp=%v", endpoint, err, resp)
		}
		_ = resp.Body.Close()
		return
	}
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected %s dead after stop, but got HTTP %d", endpoint, resp.StatusCode)
	}
}

func waitTaskTerminal(t *testing.T, svc *core.Service, taskID string, timeout time.Duration) core.RunTask {
	t.Helper()
	var found core.RunTask
	waitUntil(t, timeout, 100*time.Millisecond, "run task "+taskID+" terminal", func() bool {
		for _, task := range svc.RunTasks() {
			if task.TaskId == taskID && (task.State == "done" || task.State == "failed" || task.State == "cancelled") {
				found = task
				return true
			}
		}
		return false
	})
	return found
}

func startStandaloneOrFail(t *testing.T, svc *core.Service, model, engine string, port int) core.EngineState {
	t.Helper()
	st, apiErr := svc.StartStandalone(context.Background(), core.StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 4096, Port: port,
	})
	if apiErr != nil {
		t.Fatalf("StartStandalone(%s): %+v", model, apiErr)
	}
	return st
}

func TestStandaloneMultiServiceAndAdoption(t *testing.T) {
	// Exercises default auto-port allocation (Port: 0, starting at DefaultBenchmarkPort)
	// and asserts the released endpoint returns connection refused after stop, so keep it
	// serial to prevent parallel E2E tests from reclaiming the released port mid-assertion.
	env, svc1, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Multi-A.gguf", "Multi-B.gguf"})
	updateSettings(t, svc1, map[string]any{"keep_services_on_quit": true})

	var trackedPIDs []int64
	t.Cleanup(func() {
		for _, pid := range trackedPIDs {
			if pid > 0 {
				if proc, err := os.FindProcess(int(pid)); err == nil {
					_ = proc.Kill()
				}
			}
		}
	})

	stA := startStandaloneOrFail(t, svc1, models[0], engineName, 0)
	stB := startStandaloneOrFail(t, svc1, models[1], engineName, 0)
	trackedPIDs = []int64{stA.Pid, stB.Pid}
	runA := waitManagedServiceState(t, svc1, stA.ServiceID, "running", 30*time.Second)
	runB := waitManagedServiceState(t, svc1, stB.ServiceID, "running", 30*time.Second)
	trackedPIDs = []int64{runA.Pid, runB.Pid}
	if runA.Pid <= 0 || runB.Pid <= 0 || runA.Pid == runB.Pid || runA.Port <= 0 || runB.Port <= 0 || runA.Port == runB.Port {
		t.Fatalf("expected distinct live PIDs/ports, got A=%+v B=%+v", runA, runB)
	}
	assertEndpointHTTP(t, runA.Endpoint, true)
	assertEndpointHTTP(t, runB.Endpoint, true)

	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	_ = svc1.Shutdown(shutCtx)
	cancel()
	assertEndpointHTTP(t, runA.Endpoint, true)
	assertEndpointHTTP(t, runB.Endpoint, true)

	svc2 := newTestService(t, env, 15*time.Second, true)
	var adopted []core.EngineState
	waitUntil(t, 15*time.Second, 100*time.Millisecond, "2 adopted services after restart", func() bool {
		adopted = svc2.ManagedServices()
		return len(adopted) == 2
	})
	gotByID := map[string]core.EngineState{}
	for _, st := range adopted {
		gotByID[st.ServiceID] = st
	}
	if gotByID[runA.ServiceID].Pid != runA.Pid || gotByID[runA.ServiceID].Port != runA.Port ||
		gotByID[runB.ServiceID].Pid != runB.Pid || gotByID[runB.ServiceID].Port != runB.Port {
		t.Fatalf("adopted services mismatch: got=%+v want A=%+v B=%+v", gotByID, runA, runB)
	}

	if _, apiErr := svc2.StopManagedService(runA.ServiceID); apiErr != nil {
		t.Fatalf("StopManagedService A: %+v", apiErr)
	}
	waitManagedServiceState(t, svc2, runA.ServiceID, "gone", 15*time.Second)
	trackedPIDs[0] = 0
	assertEndpointHTTP(t, runA.Endpoint, false)
	assertEndpointHTTP(t, runB.Endpoint, true)

	if _, apiErr := svc2.StopManagedService(runB.ServiceID); apiErr != nil {
		t.Fatalf("StopManagedService B: %+v", apiErr)
	}
	waitManagedServiceState(t, svc2, runB.ServiceID, "gone", 15*time.Second)
	trackedPIDs[1] = 0
	assertEndpointHTTP(t, runB.Endpoint, false)
	if rem := svc2.ManagedServices(); len(rem) != 0 {
		t.Fatalf("expected 0 remaining services, got %+v", rem)
	}
}

func runSingleSVGBenchmark(t *testing.T, svc *core.Service, engineName, modelName string, live core.EngineState) core.RunTask {
	t.Helper()
	cands, apiErr := svc.PrepareLocalCandidates(context.Background(), core.LocalCandidateRequest{
		ModelName: modelName, EngineName: engineName, Bundles: []string{"zh-svg-pelican"},
		ServicePID: live.Pid, Endpoint: live.Endpoint, ReasoningMode: core.ReasoningModeOff,
	})
	if apiErr != nil {
		t.Fatalf("PrepareLocalCandidates: %+v", apiErr)
	}
	existing := live
	tasks, apiErr := svc.StartCandidateRuns(core.CandidateRunsRequest{
		Candidates: cands, AllowSingleBundle: true, ExistingService: &existing,
	})
	if apiErr != nil || len(tasks) != 1 {
		t.Fatalf("StartCandidateRuns: tasks=%+v err=%+v", tasks, apiErr)
	}
	return waitTaskTerminal(t, svc, tasks[0].TaskId, 2*time.Minute)
}

func TestReportCreateAndCompareRealCLI(t *testing.T) {
	allowParallel(t)
	_, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Report-Model.gguf"})

	st := startStandaloneOrFail(t, svc, models[0], engineName, freePortInt(t))
	defer func() { _, _ = svc.StopManagedService(st.ServiceID) }()
	live := waitManagedServiceState(t, svc, st.ServiceID, "running", 30*time.Second)

	t1 := runSingleSVGBenchmark(t, svc, engineName, models[0], live)
	t2 := runSingleSVGBenchmark(t, svc, engineName, models[0], live)
	if t1.State != "done" || t2.State != "done" || t1.RunPath == nil || t2.RunPath == nil {
		t.Fatalf("expected 2 completed runs, got t1=%+v t2=%+v", t1, t2)
	}

	combined, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t1.RunPath, *t2.RunPath}})
	if apiErr != nil || len(combined.RunIds) != 2 || combined.Unreadable {
		t.Fatalf("CreateReport combined: summary=%+v err=%+v", combined, apiErr)
	}
	if idx, iErr := svc.ReportIndex(combined.Path); iErr != nil || idx == nil || len(idx.Runs) != 2 {
		t.Fatalf("ReportIndex combined: idx=%+v err=%+v", idx, iErr)
	}

	rep1, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t1.RunPath}})
	if apiErr != nil {
		t.Fatalf("CreateReport rep1: %+v", apiErr)
	}
	rep2, apiErr := svc.CreateReport(core.CreateReportRequest{RunPaths: []string{*t2.RunPath}})
	if apiErr != nil {
		t.Fatalf("CreateReport rep2: %+v", apiErr)
	}
	cmp, apiErr := svc.CompareReports(rep1.Path, rep2.Path)
	if apiErr != nil || len(cmp.Runs) != 1 || cmp.Runs[0].Left == nil || cmp.Runs[0].Right == nil {
		t.Fatalf("CompareReports: cmp=%+v err=%+v", cmp, apiErr)
	}
	if cmp.Runs[0].SpeedMetric == "" || cmp.Runs[0].SpeedupRatio == nil || *cmp.Runs[0].SpeedupRatio <= 0 {
		t.Fatalf("expected positive speedup ratio, got %+v", cmp.Runs[0])
	}
	if cmp.Runs[0].Left.Rate != nil || cmp.Runs[0].Right.Rate != nil {
		t.Fatalf("expected nil quality pass rate for SVG-only runs, got left=%v right=%v", cmp.Runs[0].Left.Rate, cmp.Runs[0].Right.Rate)
	}
}

func TestDirtyHostRecoveryRealCLI(t *testing.T) {
	allowParallel(t)
	env, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Dirty-A.gguf", "Dirty-B.gguf"})

	portA := freePortInt(t)
	portB := freePortInt(t)
	for portB == portA {
		portB = freePortInt(t)
	}
	stA := startStandaloneOrFail(t, svc, models[0], engineName, portA)
	defer func() { _, _ = svc.StopManagedService(stA.ServiceID) }()
	stB := startStandaloneOrFail(t, svc, models[1], engineName, portB)
	defer func() { _, _ = svc.StopManagedService(stB.ServiceID) }()
	liveA := waitManagedServiceState(t, svc, stA.ServiceID, "running", 30*time.Second)
	liveB := waitManagedServiceState(t, svc, stB.ServiceID, "running", 30*time.Second)

	writeDirty := func(token string, target core.EngineState) {
		writeJSONFile(t, env.Options.HostStatePath, map[string]any{
			"schema_version": 1, "dirty": true, "dirty_token": token,
			"run_id": "run-prior-dirty", "kind": "run", "endpoint": target.Endpoint,
			"server_pid": target.Pid, "process_start_ticks": target.StartTicks, "request_id": "req-1",
		})
	}

	writeDirty("tok-still-alive", liveB)
	blocked := runSingleSVGBenchmark(t, svc, engineName, models[0], liveA)
	if blocked.State != "failed" {
		t.Fatalf("expected dirty host with alive old process to fail, got state=%q task=%+v", blocked.State, blocked)
	}
	hasDirtyReason := (blocked.Error != nil && slices.Contains(blocked.Error.Limitations, "dirty_service_requires_bound_recovery")) ||
		(blocked.Exit != nil && slices.Contains(blocked.Exit.Limitations, "dirty_service_requires_bound_recovery"))
	if !hasDirtyReason {
		t.Fatalf("expected dirty_service_requires_bound_recovery limitation, got err=%+v exit=%+v", blocked.Error, blocked.Exit)
	}

	if _, apiErr := svc.StopManagedService(liveB.ServiceID); apiErr != nil {
		t.Fatalf("StopManagedService B: %+v", apiErr)
	}
	waitManagedServiceState(t, svc, liveB.ServiceID, "gone", 15*time.Second)

	writeDirty("tok-dead-proc", liveB)
	recovered := runSingleSVGBenchmark(t, svc, engineName, models[0], liveA)
	if recovered.State != "done" || recovered.RunPath == nil || *recovered.RunPath == "" {
		t.Fatalf("expected auto-recovery run to complete once old process is dead, got %+v", recovered)
	}
	assertRecoveryObservationRecorded(t, *recovered.RunPath, "tok-dead-proc", "run-prior-dirty")
	var hostAfter struct {
		Dirty bool `json:"dirty"`
	}
	rawAfter, err := os.ReadFile(env.Options.HostStatePath)
	if err != nil || json.Unmarshal(rawAfter, &hostAfter) != nil || hostAfter.Dirty {
		t.Fatalf("expected host-state.json cleared (dirty=false) after recovery, raw=%s err=%v", string(rawAfter), err)
	}
}

func assertRecoveryObservationRecorded(t *testing.T, runPath, wantToken, wantOldRunID string) {
	t.Helper()
	rc, physName, err := evidence.OpenLog(runPath, "observations.jsonl")
	if err != nil {
		t.Fatalf("open recovery observations under %s: %v", runPath, err)
	}
	defer rc.Close()
	obsPath := filepath.Join(runPath, physName)
	raw, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read recovery observations %s: %v", obsPath, err)
	}
	for _, line := range splitLines(raw) {
		var obs struct {
			Kind    string `json:"kind"`
			Payload struct {
				DirtyToken     string `json:"dirty_token"`
				OldProcessGone bool   `json:"old_process_gone"`
				OldRunID       string `json:"old_run_id"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &obs) == nil && obs.Kind == "recovery" {
			if obs.Payload.DirtyToken == wantToken && obs.Payload.OldProcessGone && obs.Payload.OldRunID == wantOldRunID {
				return
			}
		}
	}
	t.Fatalf("expected recovery observation (token=%q old_run_id=%q old_process_gone=true) in %s:\n%s",
		wantToken, wantOldRunID, obsPath, string(raw))
}
