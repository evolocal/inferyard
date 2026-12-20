package pages

import (
	"context"
	"inferyard/studio/internal/design"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) probeReusableStandaloneBeforeStart(svc core.EngineState, names []string) bool {
	modelName, engineName := s.model, s.engine
	openExternalDialog := func(probe core.ExternalConnProbe) {
		budget := s.checkMemoryBudget(modelName, "", svc.ContextSize, svc.GPULayers)
		s.extCheckDialog = extConnCheckDialogState{
			open: true, autoStart: true, serviceID: svc.ServiceID, servicePID: svc.Pid, modelName: modelName, engineName: engineName,
			endpoint: svc.Endpoint, contextSize: svc.ContextSize, gpuLayers: svc.GPULayers,
			probe: probe, memoryBudget: budget, hasBudget: budget.Known,
		}
	}
	checkSync := func(probe core.ExternalConnProbe) bool {
		if probe.Status == core.ExclusivityExternal {
			openExternalDialog(probe)
			return true
		}
		return false
	}
	if s.probeServiceConnFunc != nil {
		return checkSync(s.probeServiceConnFunc(s.ctx, svc.ServiceID))
	}
	if s.service == nil || svc.ServiceID == "" {
		return false
	}
	if s.win == nil {
		return checkSync(s.service.ProbeServiceConnections(s.ctx, svc.ServiceID))
	}
	s.probingReuse = true
	s.probeReuseSeq++
	seq, originNode := s.probeReuseSeq, s.activeNodeID()
	s.task = benchmarkTask{stage: "prepare_candidate", bundles: slices.Clone(names)}
	go func() {
		probe := s.service.ProbeServiceConnections(s.ctx, svc.ServiceID)
		s.runOnUI(func() {
			if seq != s.probeReuseSeq || s.activeNodeID() != originNode {
				return
			}
			s.probingReuse = false
			if checkSync(probe) {
				return
			}
			s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence = "reuse", "", nil
			s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = strings.TrimSpace(svc.ServiceID), strings.TrimSpace(svc.Endpoint), svc.Pid
			s.pendingExclusivityModel, s.pendingExclusivityEngine = modelName, engineName
			s.startBenchmark()
		})
	}()
	return true
}

func (s *viewState) finishBenchmarkRunUI(e *core.ApiError) {
	if s.service != nil {
		s.tasks = s.service.RunTasks()
	}
	s.task.failure = e
	if e != nil {
		s.failedBundle = s.task.bindings.failedBundle
		if e.Code != "cancelled" && s.task.stage == "report" && !s.onAnyPage("benchmarks") {
			s.pushNavNotification("benchmark:report-failed", l10n.TR("reports.toast.create_failed"), l10n.TR("notif.run.failed.body"), design.StateDanger, true, l10n.TR("notif.action.troubleshoot"), "benchmarks")
		}
		return
	}
	s.dismissNotificationByKey("benchmark:report-failed")
}

func (s *viewState) canStartLocalBenchmark(names []string) bool {
	return !s.environmentMissing() && s.preflightReady() && !s.busy && !s.probingReuse &&
		len(names) > 0 && s.model != "" && s.hasSelectedUsableEngine() &&
		s.engineState.State != "orphaned" && s.localSelectionError() == ""
}

func (s *viewState) resolveStandaloneReuseForStart(names []string, matchesPending bool) (skipGuard bool, reused *core.EngineState, waiting bool) {
	skipGuard = matchesPending && s.pendingExclusivityMode == "isolated"
	if skipGuard {
		return true, nil, false
	}
	svc, ok := s.reusableStandaloneService(s.model, s.engine)
	if !ok {
		return false, nil, false
	}
	if !s.pendingExclusivityMatchesService(&svc) && s.probeReusableStandaloneBeforeStart(svc, names) {
		return false, nil, true
	}
	return true, &svc, false
}

func (s *viewState) startBenchmark() {
	names := s.checkedBundles()
	if !s.canStartLocalBenchmark(names) {
		return
	}
	matchesPending := s.pendingExclusivityMatchesTarget()
	if !matchesPending && (s.pendingExclusivityMode != "" || s.pendingExclusivity != "") {
		s.clearPendingExclusivity()
	}
	skipStandaloneGuard, reusedService, waiting := s.resolveStandaloneReuseForStart(names, matchesPending)
	if waiting {
		return
	}
	if !skipStandaloneGuard && !s.guardStandaloneForBenchmark(func() { s.startBenchmark() }) {
		return
	}
	reuseMatched := s.pendingExclusivityMatchesService(reusedService)
	initialExclusivity := pick(reuseMatched, s.pendingExclusivity, "")
	initialEvidence := pick(reuseMatched && initialExclusivity == core.ExclusivityExternal, s.pendingExclusivityEvidence, nil)
	s.clearPendingExclusivity()
	s.beginAttempt()
	localRequest := s.localCandidateRequest(names, reusedService)
	if localRequest == nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	s.task = benchmarkTask{
		stage: "prepare_candidate", bundles: names,
		bindings: &benchmarkBindings{
			initialExclusivity:         initialExclusivity,
			initialExclusivityEvidence: initialEvidence,
			isolated:                   skipStandaloneGuard && reusedService == nil,
			reuseMode:                  reusedService != nil,
		},
	}
	s.guideWorkAs("prepare-benchmark", func() (string, *core.ApiError) {
		defer cancel()
		announce := func(stage string) { s.runOnUI(func() { s.task.stage = stage }) }
		result, e := prepareLocalCombination(ctx, s.service, *localRequest)
		if e == nil {
			s.runOnUI(func() { s.task.start = result })
			e = s.runBenchmark(ctx, result, names, announce)
		}
		s.runOnUI(func() { s.finishBenchmarkRunUI(e) })
		return "", e
	})
}

type benchmarkBindings struct {
	pid                        int64
	startTicks                 int64
	configs                    map[string]string
	candidates                 map[string]string
	localTasks                 map[string]string
	completed                  map[string]string
	failedBundle               string
	initialExclusivity         string
	initialExclusivityEvidence *core.ExclusivityEvidence
	isolated                   bool
	reuseMode                  bool
}

type benchmarkBackend interface {
	StartEngine(string) (core.EngineState, *core.ApiError)
	Engine() core.EngineState
	Progress(context.Context) (core.ProgressResponse, *core.ApiError)
	WizardExecute(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError)
	StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError)
	RunTasks() []core.RunTask
}

func (s *viewState) runBenchmark(ctx context.Context, result startChainResult, names []string, announce func(string)) *core.ApiError {
	return runBenchmarkFlow(ctx, benchmarkFlowRequest{
		backend: s.service, result: result, names: names, bindings: s.task.bindings,
		announce: announce, queued: func([]string) {},
		report: func(paths []string, out string) {
			s.runOnUI(func() { s.task.runs, s.task.report, s.task.stage = paths, out, "done" })
		},
	})
}

func runBenchmarkFlow(ctx context.Context, flow benchmarkFlowRequest) *core.ApiError {
	if ctx.Err() != nil {
		return core.Err("cancelled")
	}
	if flow.bindings != nil {
		flow.bindings.failedBundle = ""
	}
	return runLocalBenchmarkFlow(ctx, flow)
}

func isSealedRunDir(runPath string) bool {
	if runPath == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(runPath, "manifest.json"))
	return err == nil && info.Mode().IsRegular()
}

func finishBenchmarkReport(ctx context.Context, backend benchmarkBackend, workspace, reportsRoot string, names, paths []string, announce func(string), report func([]string, string)) *core.ApiError {
	if len(paths) == 0 || len(paths) != len(names) || slices.ContainsFunc(paths, func(p string) bool { return !isSealedRunDir(p) }) {
		return core.Err("run_incomplete")
	}
	announce("report")
	out, e := core.NextOutput(pick(reportsRoot != "", reportsRoot, workspace), pick(reportsRoot != "", "", "reports"), "summary")
	if e != nil {
		return e
	}
	args := append(append([]string{"report", "--runs"}, paths...), "--out", out)
	if e := runWizardCommand(ctx, backend.WizardExecute, commandOf(args)); e != nil {
		return e
	}
	report(paths, out)
	return nil
}

func selectedProgress(p *inferyard.WorkspaceProgress, names []string) *inferyard.WorkspaceProgress {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Bundles = nil
	for _, b := range p.Bundles {
		if slices.Contains(names, b.Bundle) {
			cp.Bundles = append(cp.Bundles, b)
		}
	}
	return &cp
}

func benchmarkBindCommand(workspace string, b inferyard.BundleProgress, state core.EngineState) (string, string, *core.ApiError) {
	if b.CandidatePath == nil || state.Pid <= 0 || state.Endpoint == "" {
		return "", "", core.Err("invalid_request")
	}
	out, e := core.NextOutput(workspace, "bound", b.Bundle)
	if e != nil {
		return "", "", e
	}
	args, e := core.BindArgs(*b.CandidatePath, out, state.Pid, state.Endpoint)
	if e != nil {
		return "", "", e
	}
	return commandOf(args), out, nil
}

func (s *viewState) canRetryBenchmark() bool {
	return !s.busy && (s.task.stage == "bind" || len(s.task.start.localCandidates) > 0) && s.task.failure != nil
}

func (s *viewState) beginRetry() bool {
	if !s.canRetryBenchmark() {
		return false
	}
	s.beginAttempt()
	return true
}

func (s *viewState) refreshReusableServiceForRetry() bool {
	if s.task.bindings == nil {
		return false
	}
	if s.task.bindings.isolated {
		return true
	}
	if !s.task.bindings.reuseMode || s.task.start.localRequest == nil {
		return false
	}
	if s.selectedEngineAsset() == nil {
		return false
	}
	if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok {
		s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint = svc.Pid, svc.Endpoint
		s.task.start.existingService = &core.EngineState{State: "running", Pid: svc.Pid, Endpoint: svc.Endpoint}
		return true
	}
	s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint = 0, ""
	s.task.start.existingService = nil
	return false
}

func (s *viewState) retryBenchmark() {
	if !s.canRetryBenchmark() {
		return
	}
	skipGuard := s.refreshReusableServiceForRetry()
	if !skipGuard && !s.guardStandaloneForBenchmark(func() { s.retryBenchmark() }) {
		return
	}
	if !s.beginRetry() {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	result, names := s.task.start, s.task.bundles
	s.guideWorkAs("prepare-benchmark", func() (string, *core.ApiError) {
		defer cancel()
		e := s.runBenchmark(ctx, result, names, func(stage string) { s.runOnUI(func() { s.task.stage = stage }) })
		s.runOnUI(func() { s.finishBenchmarkRunUI(e) })
		return "", e
	})
}
