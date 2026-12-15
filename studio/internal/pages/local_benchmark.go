package pages

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type startChainResult struct {
	candidate, workspace, reportsRoot string
	localCandidates                   []core.CandidateRun
	existingService                   *core.EngineState
	localRequest                      *core.LocalCandidateRequest
}

type localBenchmarkBackend interface {
	PrepareLocalCandidates(context.Context, core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError)
	StartCandidateRuns(core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError)
}

func prepareLocalCombination(ctx context.Context, service *core.Service, request core.LocalCandidateRequest) (startChainResult, *core.ApiError) {
	candidates, failure := service.PrepareLocalCandidates(ctx, request)
	if failure != nil {
		return startChainResult{}, failure
	}
	settings := service.Settings()
	result := startChainResult{
		localCandidates: candidates, localRequest: &request,
		workspace: emptyText(settings.Effective.WorkspaceRoot), reportsRoot: emptyText(settings.Effective.ReportsRoot),
	}
	if len(candidates) == 0 {
		return result, core.Err("candidate_mismatch")
	}
	result.candidate = candidates[0].CandidatePath
	if request.ServicePID > 0 {
		result.existingService = &core.EngineState{State: "running", Pid: request.ServicePID, Endpoint: request.Endpoint}
	}
	return result, nil
}

type benchmarkFlowRequest struct {
	backend  benchmarkBackend
	result   startChainResult
	names    []string
	bindings *benchmarkBindings
	announce func(string)
	queued   func([]string)
	report   func([]string, string)
}

func pendingLocalCandidates(ctx context.Context, local localBenchmarkBackend, result startChainResult, bindings *benchmarkBindings) ([]core.CandidateRun, *core.ApiError) {
	var candidates []core.CandidateRun
	for _, candidate := range result.localCandidates {
		if bindings.completed[candidate.Bundle] == "" {
			candidates = append(candidates, candidate)
		}
	}
	if bindings.localTasks == nil || len(candidates) == 0 {
		return candidates, nil
	}
	if result.localRequest == nil {
		return nil, core.Err("candidate_mismatch")
	}
	request := *result.localRequest
	request.Bundles = nil
	for _, candidate := range candidates {
		request.Bundles = append(request.Bundles, candidate.Bundle)
	}
	return local.PrepareLocalCandidates(ctx, request)
}

func candidateTaskCompleted(task core.RunTask) bool {
	return task.State == "done" && task.Error == nil && task.Exit != nil &&
		task.Exit.ExitCode == 0 && emptyText(task.Exit.Completeness) == "complete" && emptyText(task.RunPath) != ""
}

func isHigherPriorityFailure(e, best *core.ApiError, bundleOrder, bestOrder int) bool {
	if best == nil {
		return true
	}
	rank, bestRank := causeRank(e), causeRank(best)
	return rank > bestRank || (rank == bestRank && bundleOrder < bestOrder)
}

func inspectLocalCandidateTasks(tasks []core.RunTask, bindings *benchmarkBindings, order map[string]int) (remaining int, stopped *core.ApiError, stoppedBundle string) {
	remaining, stoppedOrder := len(bindings.localTasks), 0
	for _, task := range tasks {
		bundle, found := bindings.localTasks[task.TaskId]
		if !found || !terminal(task.State) {
			continue
		}
		remaining--
		if candidateTaskCompleted(task) {
			bindings.completed[bundle] = *task.RunPath
			continue
		}
		e := task.Error
		if e == nil {
			e = core.IncompleteRunError(task)
		}
		if isHigherPriorityFailure(e, stopped, order[bundle], stoppedOrder) {
			stopped, stoppedBundle, stoppedOrder = e, bundle, order[bundle]
		}
	}
	return max(remaining, 0), stopped, stoppedBundle
}

func awaitLocalCandidateRuns(ctx context.Context, backend benchmarkBackend, names []string, bindings *benchmarkBindings) *core.ApiError {
	order := make(map[string]int, len(names))
	for i, name := range names {
		order[name] = i
	}
	var wake <-chan struct{}
	if svc, ok := backend.(*core.Service); ok && svc != nil && svc.Bus != nil {
		var unsub func()
		wake, unsub, _ = svc.Bus.Subscribe()
		defer unsub()
	}
	for {
		remaining, stopped, stoppedBundle := inspectLocalCandidateTasks(backend.RunTasks(), bindings, order)
		if remaining == 0 {
			if stopped != nil {
				bindings.failedBundle = stoppedBundle
				return stopped
			}
			return nil
		}
		if !waitRunEventOrTick(ctx, wake) {
			return core.Err("cancelled")
		}
	}
}

func runLocalBenchmarkFlow(ctx context.Context, flow benchmarkFlowRequest) *core.ApiError {
	local, ok := flow.backend.(localBenchmarkBackend)
	if !ok || flow.bindings == nil {
		return core.Err("invalid_request")
	}
	if flow.bindings.completed == nil {
		flow.bindings.completed = map[string]string{}
	}
	candidates, failure := pendingLocalCandidates(ctx, local, flow.result, flow.bindings)
	if failure != nil {
		return failure
	}
	if len(candidates) > 0 {
		flow.announce("run")
		tasks, startErr := local.StartCandidateRuns(core.CandidateRunsRequest{
			Candidates: candidates, AllowSingleBundle: len(candidates) == 1, AutoReport: true,
			ExistingService: flow.result.existingService, InitialExclusivity: flow.bindings.initialExclusivity,
			InitialExclusivityEvidence: flow.bindings.initialExclusivityEvidence,
		})
		if startErr != nil {
			return startErr
		}
		flow.bindings.localTasks = map[string]string{}
		ids := make([]string, 0, len(tasks))
		for _, task := range tasks {
			flow.bindings.localTasks[task.TaskId] = emptyText(task.Bundle)
			ids = append(ids, task.TaskId)
		}
		flow.queued(ids)
		if waitErr := awaitLocalCandidateRuns(ctx, flow.backend, flow.names, flow.bindings); waitErr != nil {
			return waitErr
		}
	}
	paths := make([]string, 0, len(flow.names))
	for _, name := range flow.names {
		p := flow.bindings.completed[name]
		if p == "" {
			return core.Err("run_incomplete")
		}
		paths = append(paths, p)
	}
	return finishBenchmarkReport(ctx, flow.backend, flow.result.workspace, flow.result.reportsRoot, flow.names, paths, flow.announce, flow.report)
}

func waitRunEventOrTick(ctx context.Context, wake <-chan struct{}) bool {
	if wake == nil {
		return taskWait(ctx)
	}
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-timer.C:
		return true
	}
}

func causeRank(e *core.ApiError) int {
	if e == nil {
		return 0
	}
	return pick(e.Code == "previous_scope_incomplete", 1, 2)
}

const (
	defaultBenchmarkContextSize      int64 = 8192
	reasoningSVGDefaultContextSize   int64 = 32768
	polystrataMinReusableContextSize int64 = 4096
)

func (s *viewState) svgBundleSelected() bool {
	return s != nil && slices.Contains(s.checkedBundles(), inferyard.DefaultBundlePelican)
}

func (s *viewState) reasoningSVGBundleSelected() bool {
	return s.svgBundleSelected() && s.effectiveReasoningMode() == core.ReasoningModeOn
}

func (s *viewState) reasoningOSOpsBundleSelected() bool {
	return s != nil && slices.Contains(s.checkedBundles(), inferyard.DefaultBundleOSOps) && s.effectiveReasoningMode() == core.ReasoningModeOn
}

func (s *viewState) benchmarkDefaultContext(modelAsset core.ModelAsset, hasModel bool, floor int64) int64 {
	var target int64
	switch {
	case s.reasoningSVGBundleSelected():
		target = reasoningSVGDefaultContextSize
	case s.svgBundleSelected() || s.reasoningOSOpsBundleSelected():
		target = defaultBenchmarkContextSize
	default:
		return floor
	}
	if target <= floor {
		return floor
	}
	if hasModel && modelAsset.Format != "strata_pack" && modelAsset.ContextLength != nil && *modelAsset.ContextLength > 0 && *modelAsset.ContextLength < target {
		return max(floor, *modelAsset.ContextLength)
	}
	return target
}

func (s *viewState) minReusableStandaloneContext(family string, modelAsset core.ModelAsset, hasModel bool) int64 {
	floor := pick(inferyard.IsStrataServerFamily(family), polystrataMinReusableContextSize, defaultBenchmarkContextSize)
	return s.benchmarkDefaultContext(modelAsset, hasModel, floor)
}

func reusableEngineFamily(eng core.EngineAsset) (string, bool) {
	family := eng.Family
	if family == "" && eng.Kind != "local_installation" {
		family = "llama-cpp"
	}
	if family == "mlx-lm" || family == "omlx" || family == "ninfer" {
		return "", false
	}
	return family, true
}

type standaloneReuseTarget struct {
	eng        core.EngineAsset
	family     string
	engineName string
	modelName  string
	modelAsset core.ModelAsset
	hasModel   bool
}

func standaloneServiceMatchesEngine(st core.EngineState, target standaloneReuseTarget) bool {
	if st.EngineName == target.engineName {
		return true
	}
	if st.EngineName != "" || cmp.Or(st.Family, "llama-cpp") != target.family {
		return false
	}
	return target.eng.Kind == "local_installation" || target.eng.Path == "" || st.Executable == "" || filepath.Base(target.eng.Path) == filepath.Base(st.Executable)
}

func standaloneServiceMatchesSelection(st core.EngineState, target standaloneReuseTarget) bool {
	if st.State != "running" || st.Pid <= 0 || st.LANAccess || core.HasForbiddenStandaloneExtraArgs(st.ExtraArgs) {
		return false
	}
	modelMatch := (st.ModelName != "" && st.ModelName == target.modelName) || displayName(st.Model) == target.modelName ||
		(target.hasModel && standaloneServiceMatchesModel(st, target.modelAsset))
	return modelMatch && standaloneServiceMatchesEngine(st, target)
}

func resolveStandaloneServicePort(st core.EngineState) int {
	if st.Port > 0 {
		return st.Port
	}
	if localURL, ok := serviceLocalURL(st); ok {
		if idx := strings.LastIndex(localURL, ":"); idx >= 0 {
			port, _ := strconv.Atoi(localURL[idx+1:])
			return port
		}
	}
	return 0
}

func (s *viewState) reusableStandaloneService(modelName, engineName string) (core.EngineState, bool) {
	if s == nil || modelName == "" || engineName == "" {
		return core.EngineState{}, false
	}
	eng, hasEng := s.findEngineAsset(engineName)
	family, ok := reusableEngineFamily(eng)
	if !hasEng || !ok {
		return core.EngineState{}, false
	}
	active := s.activeStandaloneServices()
	if len(active) != 1 {
		return core.EngineState{}, false
	}
	modelAsset, hasModel := s.findModelAsset(modelName)
	st := active[0]
	target := standaloneReuseTarget{eng: eng, family: family, engineName: engineName, modelName: modelName, modelAsset: modelAsset, hasModel: hasModel}
	if !standaloneServiceMatchesSelection(st, target) {
		return core.EngineState{}, false
	}
	effectiveCtx := st.ContextSize
	if inferyard.IsStrataServerFamily(family) && effectiveCtx <= 0 {
		effectiveCtx = polystrataMinReusableContextSize
	}
	if effectiveCtx < s.minReusableStandaloneContext(family, modelAsset, hasModel) {
		return core.EngineState{}, false
	}
	port := resolveStandaloneServicePort(st)
	if port <= 0 {
		return core.EngineState{}, false
	}
	reused := st
	reused.Port, reused.Endpoint = port, fmt.Sprintf("http://127.0.0.1:%d", port)
	return reused, true
}

func (s *viewState) standaloneRunningForBenchmarkConflict() bool {
	return len(s.activeStandaloneServices()) > 0
}

func (s *viewState) guardStandaloneForBenchmark(action func()) bool {
	if !s.standaloneRunningForBenchmarkConflict() {
		return true
	}
	s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = true, action
	return false
}

type localEngineWizardState struct {
	family, executable, workingDir, dataDir string
	runtimeRoots                            []string
	candidateFamily, candidateExec          string
	detecting, detectedLoaded               bool
	detectError                             *core.ApiError
	candidates                              []inferyard.DetectedEngine
}

var localEngineFamilyOptions = []components.NativeSelectOption[string]{
	{Value: "strata", Label: "Strata"}, {Value: "polystrata", Label: "PolyStrata"},
	{Value: "llama-cpp", Label: "llama.cpp"}, {Value: "mlx-lm", Label: "mlx-lm"},
	{Value: "omlx", Label: "oMLX"}, {Value: "vllm", Label: "vLLM"},
}

func (s *viewState) localEngineWizardView(c *ui.Context) {
	t := tokens(c)
	container := ui.Column(c.Key("local-engine-wizard")).FillWidth().Gap(t.Density.CardGap)
	w := ui.Local(container, "wizard-state", func() localEngineWizardState { return localEngineWizardState{family: "llama-cpp"} })
	if s.wizardPresetFamily != "" {
		if hasSelectOption(localEngineFamilyOptions, s.wizardPresetFamily) {
			w.family = s.wizardPresetFamily
		}
		s.wizardPresetFamily = ""
	}
	w.family = cmp.Or(w.family, "llama-cpp")
	container.Children(func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.End).Gap(t.Density.Row).Children(func() {
			ui.Box(c).Grow(1).MinWidth(220).Children(func() {
				selectField(c, tr(c, "engine.wizard.family_label"), "", &w.family, localEngineFamilyOptions)
			})
			secondaryActionButton(c, tr(c, "engine.wizard.detect_button"), w.detecting).Disabled(s.busy || w.detecting).OnClick(func() { s.detectWizardEngines(w) })
		})
		collapseReveal(c, "wizard-detect-error", w.detectError != nil, t.Density.Tight, func() { errorView(c, w.detectError) })
		collapseReveal(c, "wizard-detect-empty", w.detectError == nil && w.detectedLoaded && len(w.candidates) == 0, t.Density.Tight, func() {
			secondaryCaption(c, tr(c, "engine.wizard.detect_empty"))
		})
		collapseReveal(c, "wizard-detect-found", len(w.candidates) > 0, t.Density.Row, func() {
			secondaryCaption(c, tr(c, "engine.wizard.detect_found"))
			hWrapCenter(c, t.Density.Row, func() {
				for _, cand := range w.candidates {
					selected := w.family == cand.Family && strings.TrimSpace(w.executable) == cand.Executable
					pick(selected, primaryButton, outlineButton)(c, cand.Label).AccessSelected(selected).Disabled(s.busy).OnClick(func() { applyDetectedEngine(w, cand) })
				}
			})
		})
		submitWizard := func() {
			if !s.busy && wizardCanSubmit(w) {
				s.initAndRegisterWizardEngine(w)
			}
		}
		execLabel, execDesc := wizardExecutableLabels(w.family)
		validatedPathField(c, s, execLabel, execDesc, s.browseError(browseExecutable.key, pathError(w.executable)), &w.executable, browseExecutable, submitWizard)
		collapseReveal(c, "wizard-polystrata-data-dir", inferyard.IsStrataServerFamily(w.family), t.Density.Tight, func() {
			monoFieldWithSubmit(c, tr(c, "engine.wizard.polystrata_data_dir"), tr(c, "engine.wizard.polystrata_data_dir_desc"), "", pathError(w.dataDir), &w.dataDir, submitWizard)
		})
		monoFieldWithSubmit(c, tr(c, "engine.wizard.working_dir"), tr(c, "engine.wizard.working_dir_desc"), "", pathError(w.workingDir), &w.workingDir, submitWizard)
		hWrapCenter(c, t.Density.Row, func() {
			secondaryActionButton(c, tr(c, "engine.wizard.recheck"), s.actionBusy("install-recheck")).Disabled(s.busy).OnClick(func() { s.changeInstallation("recheck", "") })
			ui.Box(c).Grow(1)
			busyHoldButton(c, components.ButtonPrimary, tr(c, "engine.wizard.submit_visible"), s.actionBusy("install-init")).
				Label(tr(c, "engine.wizard.submit_accessible")).Disabled(s.busy || !wizardCanSubmit(w)).
				OnClick(func() { s.initAndRegisterWizardEngine(w) })
		}).FillWidth()
	})
}

func wizardExecutableLabels(family string) (string, string) {
	switch family {
	case "polystrata":
		return l10n.TR("engine.wizard.exec.polystrata_label"), l10n.TR("engine.wizard.exec.polystrata_desc")
	case "mlx-lm", "omlx", "vllm":
		return l10n.TR("engine.wizard.exec.venv_label"), l10n.TR("engine.wizard.exec.venv_desc")
	default:
		return l10n.TR("engine.wizard.exec.default_label"), l10n.TR("engine.wizard.exec.default_desc")
	}
}

func wizardCanSubmit(w *localEngineWizardState) bool {
	if exe := strings.TrimSpace(w.executable); exe == "" || pathError(exe) != "" {
		return false
	}
	if wd := strings.TrimSpace(w.workingDir); wd != "" && pathError(wd) != "" {
		return false
	}
	if inferyard.IsStrataServerFamily(w.family) {
		if dd := strings.TrimSpace(w.dataDir); dd != "" && pathError(dd) != "" {
			return false
		}
	}
	return true
}

func applyDetectedEngine(w *localEngineWizardState, cand inferyard.DetectedEngine) {
	w.family, w.executable, w.workingDir = cand.Family, cand.Executable, cand.WorkingDirectory
	w.runtimeRoots, w.candidateFamily, w.candidateExec = slices.Clone(cand.RuntimeRoots), cand.Family, cand.Executable
	w.dataDir = emptyText(cand.DataDir)
}

func (s *viewState) detectWizardEngines(w *localEngineWizardState) {
	if s.service == nil || w.detecting {
		return
	}
	w.detecting, w.detectError = true, nil
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	run := func() {
		res, err := s.service.DetectLocalEngines(ctx)
		if ctx.Err() != nil {
			return
		}
		s.runOnUI(func() {
			w.detecting, w.detectedLoaded, w.detectError = false, true, err
			w.candidates = pick(err == nil, res.Candidates, nil)
		})
	}
	if s.updateWindow == nil && s.win == nil {
		run()
		return
	}
	go run()
}

func (s *viewState) initAndRegisterWizardEngine(w *localEngineWizardState) {
	if !wizardCanSubmit(w) || s.service == nil {
		return
	}
	req := core.InitLocalEngineRequest{Family: w.family, Executable: strings.TrimSpace(w.executable), WorkingDirectory: strings.TrimSpace(w.workingDir)}
	if inferyard.IsStrataServerFamily(w.family) {
		req.DataDir = strings.TrimSpace(w.dataDir)
	}
	if w.family == w.candidateFamily && strings.TrimSpace(w.executable) == w.candidateExec {
		req.RuntimeRoots = slices.Clone(w.runtimeRoots)
	}
	s.workAs("install-init", func() (string, *core.ApiError) {
		_, err := s.service.InitAndRegisterLocalEngine(s.ctx, req)
		return l10n.TR("engine.wizard.toast.registered"), err
	})
}
