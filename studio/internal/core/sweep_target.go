package core

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	remoteSweepPoll        = 500 * time.Millisecond
	remoteSweepListGrace   = 30 * time.Second
	remoteSweepReportGrace = 60 * time.Second
)

type sweepReport struct {
	ReportPath, RunID, Exclusivity string
	Metrics                        ReportCompareMetrics
	HasTuningSnapshot              bool
	StartupObs                     map[string]any
	MeasurementContext             map[string]any
}

type sweepTarget interface {
	Online() bool
	PreflightItem(req StandaloneStartRequest) *ApiError
	PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError)
	StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError)
	WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError)
	LogTail(serviceID string) []string
	StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError)
	RunTask(taskID string) (RunTask, bool)
	CancelRun(taskID string)
	RunComplete(runPath string) (bool, *ApiError)
	Report(ctx context.Context, runPath string) (sweepReport, *ApiError)
	StopService(ctx context.Context, sweepID, serviceID string) *ApiError
}

func populateSweepReportFromIndex(out sweepReport, idx *ReportIndex, apiErr *ApiError) (sweepReport, *ApiError) {
	if apiErr != nil {
		return out, apiErr
	}
	if idx == nil || len(idx.Runs) != 1 {
		return out, reportUnreadable()
	}
	out.RunID, out.Metrics = idx.Runs[0].Source.RunID, metricsForReportRun(idx.Runs[0])
	return out, nil
}

func checkServiceReadyState(st EngineState) (done bool, apiErr *ApiError) {
	if st.State == "running" {
		return true, nil
	}
	if st.State != "starting" {
		if st.Error != nil {
			return true, st.Error
		}
		return true, Err("engine_start_failed")
	}
	return false, nil
}

type localSweepTarget struct{ s *Service }

func (localSweepTarget) Online() bool { return true }

func (t localSweepTarget) PreflightItem(req StandaloneStartRequest) *ApiError {
	if _, _, apiErr := t.s.sweepsRootDir(); apiErr != nil {
		return apiErr
	}
	reg := t.s.registry()
	eng, ok := findRegistryEntry(reg.engines, req.Engine)
	if !ok {
		return Err("not_found")
	}
	if engPath := cmp.Or(eng.path, eng.engine.Path); engPath != "" {
		if _, err := os.Stat(engPath); err != nil {
			return Err("not_found")
		}
	}
	if eng.installation != "" {
		exe, ok := expectedEngineExecutable(eng)
		if _, err := os.Stat(eng.installation); err != nil || !ok || exe == "" {
			return Err("not_found")
		}
		if _, err := os.Stat(exe); err != nil {
			return Err("not_found")
		}
	}
	model, ok := findRegistryEntry(reg.models, req.Model)
	modelPath := cmp.Or(model.path, model.model.Path)
	if !ok || !model.model.Available || modelPath == "" {
		return Err("not_found")
	}
	if _, err := os.Stat(modelPath); err != nil {
		return Err("not_found")
	}
	return nil
}

func (t localSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	plan, apiErr := t.s.PlanSweep(SweepPlanRequest{Base: base, Axes: axes})
	return plan.Items, apiErr
}

func (t localSweepTarget) StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	state, startup, apiErr := t.s.startStandalone(ctx, req, sweepID)
	if apiErr != nil {
		return state, nil, apiErr
	}
	if startup.Path == "" {
		return state, nil, Err("engine_candidate_mismatch")
	}
	return state, append([]string{startup.Path}, startup.Args...), nil
}

func (t localSweepTarget) WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	wake, unsub := t.s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		st, ok := t.s.ManagedService(serviceID)
		if !ok {
			return EngineState{}, Err("engine_start_failed")
		}
		if done, apiErr := checkServiceReadyState(st); done {
			return st, apiErr
		}
		select {
		case <-ctx.Done():
			return st, Err("cancelled")
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (t localSweepTarget) LogTail(serviceID string) []string {
	tail, _ := t.s.ServiceLogTail(serviceID, 40)
	return tail
}

func (t localSweepTarget) StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError) {
	bundle = cmp.Or(strings.TrimSpace(bundle), SweepBundle)
	candidates, apiErr := t.s.PrepareLocalCandidates(ctx, LocalCandidateRequest{
		ModelName: req.Model, EngineName: req.Engine, Bundles: []string{bundle},
		ServicePID: svc.Pid, Endpoint: svc.Endpoint, ReasoningMode: reasoning,
	})
	if apiErr != nil {
		return "", apiErr
	}
	existing := svc
	tasks, apiErr := t.s.StartCandidateRuns(CandidateRunsRequest{Candidates: candidates, AllowSingleBundle: true, ExistingService: &existing, SweepID: sweepID})
	if apiErr != nil {
		return "", apiErr
	}
	if len(tasks) != 1 {
		return "", Err("candidate_mismatch")
	}
	return tasks[0].TaskId, nil
}

func (t localSweepTarget) RunTask(taskID string) (RunTask, bool) {
	for _, task := range t.s.RunTasks() {
		if task.TaskId == taskID {
			return task, true
		}
	}
	return RunTask{}, false
}

func (t localSweepTarget) CancelRun(taskID string) { _, _ = t.s.CancelRun(taskID) }

func (t localSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	h, apiErr := t.s.scan(t.s.userSettings())
	if apiErr != nil {
		return false, apiErr
	}
	runs := h.StandaloneRuns
	for _, b := range h.Batches {
		runs = append(runs, b.Runs...)
	}
	for _, r := range runs {
		if r.Path == runPath {
			return r.Sealed && r.Status == "complete" && str(r.Completeness) == "complete", nil
		}
	}
	if _, err := os.Lstat(runPath); !os.IsNotExist(err) {
		return false, Err("run_unreadable")
	}
	return false, nil
}

func (t localSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	summary, repRes, apiErr := t.s.createReportDetailed(ctx, CreateReportRequest{RunPaths: []string{runPath}}, ReportEventSourceSweep)
	if apiErr != nil {
		return sweepReport{}, apiErr
	}
	out := sweepReport{ReportPath: summary.Path, Exclusivity: t.s.ReportExclusivity(summary.Path)}
	if len(repRes.TrialTuning) > 0 {
		out.HasTuningSnapshot = true
		out.StartupObs = repRes.TrialTuning[0].StartupParameters
		out.MeasurementContext = repRes.TrialTuning[0].MeasurementContext
	}
	idx, apiErr := t.s.ReportIndex(summary.Path)
	return populateSweepReportFromIndex(out, idx, apiErr)
}

func (t localSweepTarget) StopService(ctx context.Context, sweepID, serviceID string) *ApiError {
	return t.s.stopManagedServiceAndWait(ctx, serviceID, sweepID)
}

type remoteSweepTarget struct {
	s      *Service
	nodeID string
}

func (t remoteSweepTarget) Online() bool {
	snap, apiErr := t.s.Node(t.nodeID)
	return apiErr == nil && snap.Online
}

func (t remoteSweepTarget) PreflightItem(req StandaloneStartRequest) *ApiError {
	if _, _, apiErr := t.s.sweepsRootDir(); apiErr != nil {
		return apiErr
	}
	snap, apiErr := t.s.onlineNode(t.nodeID)
	if apiErr != nil {
		return apiErr
	}
	_, _, _, _, _, _, _, apiErr = resolveRemoteServiceAssets(snap, req)
	return apiErr
}

func (t remoteSweepTarget) PlanItems(base StandaloneStartRequest, axes []SweepAxis) ([]SweepPlanItem, *ApiError) {
	plan, apiErr := t.s.PlanSweepOn(t.nodeID, SweepPlanRequest{Base: base, Axes: axes})
	return plan.Items, apiErr
}

func (t remoteSweepTarget) StartService(ctx context.Context, sweepID string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	st, apiErr := t.s.startRemoteService(withSweepCaller(ctx, sweepID), t.nodeID, req, false)
	if apiErr != nil || len(st.Command) == 0 || validateEngineArgsCredentials(st.Command) != nil {
		return st, nil, apiErr
	}
	return st, slices.Clone(st.Command), nil
}

func findRemoteService(snap NodeSnapshot, serviceID string) (EngineState, bool) {
	for _, svc := range snap.Services {
		if svc.ServiceID == serviceID {
			return svc, true
		}
	}
	return EngineState{}, false
}

func (t remoteSweepTarget) WaitReady(ctx context.Context, serviceID string) (EngineState, *ApiError) {
	wake, unsub := t.s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(remoteSweepPoll)
	defer ticker.Stop()
	missingSince := time.Now()
	for {
		snap, apiErr := t.s.onlineNode(t.nodeID)
		if apiErr != nil {
			return EngineState{}, apiErr
		}
		st, ok := findRemoteService(snap, serviceID)
		if !ok {
			if time.Since(missingSince) > remoteSweepListGrace {
				return EngineState{}, Err("engine_start_failed")
			}
		} else if done, apiErr := checkServiceReadyState(st); done {
			return st, apiErr
		} else {
			missingSince = time.Now()
		}
		select {
		case <-ctx.Done():
			return st, Err("cancelled")
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (t remoteSweepTarget) LogTail(serviceID string) []string {
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	text, apiErr := t.s.GetNodeServiceLogs(ctx, t.nodeID, serviceID, 40)
	if apiErr != nil || strings.TrimSpace(text) == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n")
}

func (t remoteSweepTarget) StartRun(ctx context.Context, sweepID string, svc EngineState, req StandaloneStartRequest, bundle, reasoning string) (string, *ApiError) {
	bundle = cmp.Or(strings.TrimSpace(bundle), SweepBundle)
	task, apiErr := t.s.StartNodeCandidateBenchmark(withSweepCaller(ctx, sweepID), t.nodeID, RemoteCandidateBenchmarkRequest{
		ModelName: req.Model, EngineName: req.Engine, Bundles: []string{bundle}, ContextSize: req.ContextSize,
		ReasoningMode: reasoning, ReuseServiceID: svc.ServiceID,
	})
	return task.TaskId, apiErr
}

func (t remoteSweepTarget) job(match func(RemoteNodeJob) bool) (RemoteNodeJob, bool, *ApiError) {
	snap, apiErr := t.s.onlineNode(t.nodeID)
	if apiErr != nil {
		return RemoteNodeJob{}, false, apiErr
	}
	for _, j := range snap.Jobs {
		if match(j) {
			return j, true, nil
		}
	}
	return RemoteNodeJob{}, false, nil
}

func (t remoteSweepTarget) RunTask(taskID string) (RunTask, bool) {
	j, ok, apiErr := t.job(func(j RemoteNodeJob) bool { return j.Task.TaskId == taskID })
	return withRemoteExit(j), ok && apiErr == nil
}

func withRemoteExit(j RemoteNodeJob) RunTask {
	task := j.Task
	if task.State != "done" || task.Exit != nil {
		return task
	}
	completeness := j.Completeness
	if completeness == "" && j.RemoteReportID != "" {
		completeness = "complete"
	}
	if completeness != "" {
		task.Exit = &RunExit{ExitCode: 0, Completeness: &completeness}
	}
	return task
}

func (t remoteSweepTarget) CancelRun(taskID string) {
	ctx, cancel := context.WithTimeout(cmp.Or[context.Context](t.s.ctx, context.Background()), 10*time.Second)
	defer cancel()
	_, _ = t.s.CancelNodeBenchmark(ctx, t.nodeID, taskID)
}

func byRunPath(runPath string) func(RemoteNodeJob) bool {
	return func(j RemoteNodeJob) bool { return runPath != "" && str(j.Task.RunPath) == runPath }
}

func remoteJobComplete(j RemoteNodeJob) bool {
	task := withRemoteExit(j)
	return task.State == "done" && task.Exit != nil && task.Exit.ExitCode == 0 && str(task.Exit.Completeness) == "complete"
}

func (t remoteSweepTarget) RunComplete(runPath string) (bool, *ApiError) {
	j, ok, apiErr := t.job(byRunPath(runPath))
	if apiErr != nil {
		return false, apiErr
	}
	return ok && remoteJobComplete(j) && j.RemoteReportID != "", nil
}

func (t remoteSweepTarget) waitRemoteReportJob(ctx context.Context, runPath string) (RemoteNodeJob, *ApiError) {
	wake, unsub := t.s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(remoteSweepPoll)
	defer ticker.Stop()
	deadline := time.Now().Add(remoteSweepReportGrace)
	for {
		found, ok, apiErr := t.job(byRunPath(runPath))
		if apiErr != nil {
			return RemoteNodeJob{}, apiErr
		}
		if ok && found.RemoteReportID != "" {
			return found, nil
		}
		if time.Now().After(deadline) {
			return RemoteNodeJob{}, reportUnreadable()
		}
		select {
		case <-ctx.Done():
			return RemoteNodeJob{}, Err("cancelled")
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (t remoteSweepTarget) Report(ctx context.Context, runPath string) (sweepReport, *ApiError) {
	j, apiErr := t.waitRemoteReportJob(ctx, runPath)
	if apiErr != nil {
		return sweepReport{}, apiErr
	}
	out := sweepReport{ReportPath: RemoteReportReference(t.nodeID, j.RemoteReportID), Exclusivity: j.Task.Exclusivity}
	if !t.s.hasCachedRemoteReport(t.nodeID, j.RemoteReportID) {
		if _, apiErr := t.s.SyncNodeReport(ctx, t.nodeID, j.RemoteReportID); apiErr != nil {
			return out, apiErr
		}
	}
	idx, apiErr := t.s.RemoteReportIndex(t.nodeID, j.RemoteReportID)
	return populateSweepReportFromIndex(out, idx, apiErr)
}

func (t remoteSweepTarget) StopService(ctx context.Context, sweepID, serviceID string) *ApiError {
	if _, apiErr := t.s.StopNodeService(withSweepCaller(ctx, sweepID), t.nodeID, serviceID); apiErr != nil && apiErr.Code != "not_found" {
		return apiErr
	}
	wake, unsub := t.s.subscribeBusWake()
	defer unsub()
	ticker := time.NewTicker(remoteSweepPoll)
	defer ticker.Stop()
	for {
		snap, apiErr := t.s.onlineNode(t.nodeID)
		if apiErr != nil {
			return apiErr
		}
		if st, ok := findRemoteService(snap, serviceID); !ok || !isActiveServiceState(st.State) {
			return nil
		}
		select {
		case <-ctx.Done():
			return Err("engine_stop_failed")
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) stopRemoteServicesForSweep(ctx context.Context, nodeID, sweepID string) *ApiError {
	snap, apiErr := s.onlineNode(nodeID)
	if apiErr != nil {
		return apiErr
	}
	var activeIDs []string
	for _, svc := range snap.Services {
		if isActiveServiceState(svc.State) {
			activeIDs = append(activeIDs, svc.ServiceID)
		}
	}
	if len(activeIDs) == 0 {
		return nil
	}
	t := remoteSweepTarget{s: s, nodeID: nodeID}
	errs := make([]*ApiError, len(activeIDs))
	var wg sync.WaitGroup
	for i, serviceID := range activeIDs {
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			errs[idx] = t.StopService(ctx, sweepID, id)
		}(i, serviceID)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) cancelOwnLeftoverRuns(t sweepTarget, rec SweepRecord) {
	if isLocalNode(rec.NodeID) {
		return
	}
	for _, it := range rec.Items {
		for _, id := range append([]string{it.TaskID, it.SmokeTaskID}, it.PriorTaskIDs...) {
			if task, ok := t.RunTask(id); id != "" && ok && !terminal(task.State) {
				t.CancelRun(id)
				s.awaitSweepRunTerminal(t, id)
			}
		}
	}
}
