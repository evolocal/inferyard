package core

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

type fakeSweepTarget struct {
	mu                sync.Mutex
	startErr          map[int64]*ApiError
	readyErr          map[int64]*ApiError
	runFail           map[int64]bool
	runErr            map[int64]*ApiError
	smokeStartErr     map[int64]*ApiError
	smokeRunFail      map[int64]bool
	smokeRunErr       map[int64]*ApiError
	smokeReportErr    map[int64]*ApiError
	smokeBlock        bool
	stopErr           map[int64]*ApiError
	completeErr       *ApiError
	block             bool
	active, maxActive int
	started, stopped  []string
	fresh             []string
	smokeRuns         []string
	fullRuns          []string
	tasks             map[string]*RunTask
	runStarted        chan string
	complete          map[string]bool
	reports           []string
	logLine           string
	reportGate        chan struct{}
	onStop            func()
	onComplete        func()
	reportEntered     chan struct{}
	keyFor            func(StandaloneStartRequest) int64
	metrics           map[int64]ReportCompareMetrics
	smokeMetrics      map[int64]ReportCompareMetrics
	offline           bool
}

func (f *fakeSweepTarget) key(req StandaloneStartRequest) int64 {
	if f.keyFor != nil {
		return f.keyFor(req)
	}
	return req.ContextSize
}

func newFakeSweepTarget() *fakeSweepTarget {
	return &fakeSweepTarget{
		startErr: map[int64]*ApiError{}, readyErr: map[int64]*ApiError{},
		runFail: map[int64]bool{}, runErr: map[int64]*ApiError{},
		smokeStartErr: map[int64]*ApiError{}, smokeRunFail: map[int64]bool{},
		smokeRunErr: map[int64]*ApiError{}, smokeReportErr: map[int64]*ApiError{},
		stopErr: map[int64]*ApiError{}, tasks: map[string]*RunTask{},
		runStarted: make(chan string, 32), complete: map[string]bool{}, logLine: "oom",
	}
}

func fakeServiceID(ctx int64) string { return fmt.Sprintf("svc-%d", ctx) }

func fakeContext(serviceID string) int64 {
	n, _ := strconv.ParseInt(serviceID[len("svc-"):], 10, 64)
	return n
}

func (f *fakeSweepTarget) PreflightItem(StandaloneStartRequest) *ApiError { return nil }

func (f *fakeSweepTarget) Online() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.offline
}

func (f *fakeSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.startErr[f.key(req)]; err != nil {
		return EngineState{ServiceID: "someone-else"}, nil, err
	}
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	id := fakeServiceID(f.key(req))
	f.started = append(f.started, id)
	return EngineState{ServiceID: id, State: "starting", Pid: 100, Endpoint: "http://127.0.0.1:9"}, []string{"llama-server", "-c", strconv.FormatInt(req.ContextSize, 10)}, nil
}

func (f *fakeSweepTarget) WaitReady(_ context.Context, serviceID string) (EngineState, *ApiError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.readyErr[fakeContext(serviceID)]; err != nil {
		return EngineState{}, err
	}
	return EngineState{ServiceID: serviceID, State: "running", Pid: 100, Endpoint: "http://127.0.0.1:9"}, nil
}

func (f *fakeSweepTarget) LogTail(string) []string { return []string{f.logLine} }

func (f *fakeSweepTarget) newTask(svc EngineState, bundle string) string {
	ctx := fakeContext(svc.ServiceID)
	isSmoke := bundle == SweepSmokeBundle
	prefix := ""
	if isSmoke {
		prefix = "smoke-"
	}
	id := prefix + "task-" + svc.ServiceID
	task := &RunTask{TaskId: id, State: "done", RunPath: ptr("/runs/" + prefix + svc.ServiceID), RunId: ptr(prefix + "run-" + svc.ServiceID),
		Exit: &RunExit{ExitCode: 0, Completeness: ptr("complete")}, Exclusivity: "exclusive"}
	if (isSmoke && f.smokeBlock) || (!isSmoke && f.block) {
		task.State = "running"
	}
	if isSmoke {
		if f.smokeRunFail[ctx] {
			task.State, task.Error = "failed", Err("cli_error")
		}
		if e := f.smokeRunErr[ctx]; e != nil {
			task.State, task.Error = "failed", e
		}
	} else {
		if f.runFail[ctx] {
			task.State, task.Error = "failed", Err("cli_error")
		}
		if e := f.runErr[ctx]; e != nil {
			task.State, task.Error = "failed", e
		}
	}
	f.tasks[id] = task
	f.runStarted <- id
	return id
}

func (f *fakeSweepTarget) StartRun(_ context.Context, _ string, svc EngineState, _ StandaloneStartRequest, bundle, _ string) (string, *ApiError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if bundle == "" {
		bundle = SweepBundle
	}
	if bundle == SweepSmokeBundle {
		if err := f.smokeStartErr[fakeContext(svc.ServiceID)]; err != nil {
			return "", err
		}
		f.smokeRuns = append(f.smokeRuns, svc.ServiceID)
	} else {
		f.fullRuns = append(f.fullRuns, svc.ServiceID)
		f.fresh = append(f.fresh, svc.ServiceID)
	}
	return f.newTask(svc, bundle), nil
}

func (f *fakeSweepTarget) RunTask(id string) (RunTask, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	task, ok := f.tasks[id]
	if !ok {
		return RunTask{}, false
	}
	return *task, true
}

func (f *fakeSweepTarget) CancelRun(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if task, ok := f.tasks[id]; ok {
		task.State = "cancelled"
	}
}

func (f *fakeSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	if f.onComplete != nil {
		f.onComplete()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.complete[runPath], f.completeErr
}

func (f *fakeSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	if f.reportGate != nil {
		f.reportEntered <- struct{}{}
		select {
		case <-f.reportGate:
		case <-ctx.Done():
			return sweepReport{}, Err("cancelled")
		}
	}
	f.mu.Lock()
	f.reports = append(f.reports, runPath)
	isSmoke := strings.HasPrefix(runPath, "/runs/smoke-")
	var metrics ReportCompareMetrics
	var ok bool
	var repErr *ApiError
	if isSmoke {
		ctxKey := fakeContext(strings.TrimPrefix(runPath, "/runs/smoke-"))
		repErr = f.smokeReportErr[ctxKey]
		metrics, ok = f.smokeMetrics[ctxKey]
	} else {
		metrics, ok = f.metrics[fakeContext(strings.TrimPrefix(runPath, "/runs/"))]
	}
	f.mu.Unlock()
	if repErr != nil {
		return sweepReport{ReportPath: "/reports" + runPath, RunID: "smoke-report-run", Exclusivity: "exclusive"}, repErr
	}
	if !ok {
		if isSmoke {
			metrics = ReportCompareMetrics{Passed: ptr(int64(20)), Valid: ptr(int64(24)), QualityComplete: ptr(true), DecodeTokensPerSecond: ptr(40.0), OutputTokensPerSecond: ptr(40.0), PeakMemoryBytes: ptr(float64(1 << 30))}
		} else {
			metrics = ReportCompareMetrics{Passed: ptr(int64(97)), DecodeTokensPerSecond: ptr(40.0), OutputTokensPerSecond: ptr(40.0), PeakMemoryBytes: ptr(float64(1 << 30))}
		}
	}
	runID := "report-run"
	if isSmoke {
		runID = "smoke-report-run"
	}
	return sweepReport{ReportPath: "/reports" + runPath, RunID: runID, Exclusivity: "exclusive", Metrics: metrics}, nil
}

func (f *fakeSweepTarget) StopService(_ context.Context, _, serviceID string) *ApiError {
	if f.onStop != nil {
		f.onStop()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active--
	f.stopped = append(f.stopped, serviceID)
	return f.stopErr[fakeContext(serviceID)]
}

func (f *fakeSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	return BuildSweepItems("llama-cpp", base, axes, nil)
}
