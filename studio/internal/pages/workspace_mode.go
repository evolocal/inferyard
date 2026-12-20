package pages

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	workspaceInference = "inference"
	workspaceBenchmark = "benchmark"
)

type navItem struct {
	id, labelKey string
	icon         func() *ui.SVG
}

var (
	navigation = []navItem{
		{"overview", "nav.overview", remixicon.Star},
		{"services", "nav.services", remixicon.Server},
		{"models", "nav.models", remixicon.Box},
		{"engines", "nav.engines", remixicon.Cpu},
		{"benchmarks", "nav.benchmarks", remixicon.Play},
		{"reports", "nav.reports", remixicon.FileText},
		{"leaderboard", "shell.nav.leaderboard", remixicon.Globe},
	}
	inferenceNavigation = navigation[:4]
	benchmarkNavigation = navigation[4:]
)

func isGlobalShellPage(page string) bool {
	p := canonicalPageID(page)
	return p == "settings" || p == "space"
}

func workspaceForPage(page string) string {
	switch canonicalPageID(page) {
	case "benchmarks", "reports", "leaderboard":
		return workspaceBenchmark
	default:
		return workspaceInference
	}
}

func navigationForWorkspace(ws string) []navItem {
	return pick(ws == workspaceBenchmark, benchmarkNavigation, inferenceNavigation)
}

func (s *viewState) activeWorkspace() string {
	if page := canonicalPageID(s.selected); !isGlobalShellPage(page) {
		return workspaceForPage(page)
	}
	return pick(s.uiWorkspace == workspaceBenchmark, workspaceBenchmark, workspaceInference)
}

func (s *viewState) rememberPageForWorkspace(page string) {
	resolved := canonicalPageID(page)
	if isGlobalShellPage(resolved) {
		return
	}
	s.uiWorkspace = workspaceForPage(resolved)
	if s.uiWorkspace == workspaceBenchmark {
		s.lastBenchmarkPage = resolved
	} else {
		s.lastInferencePage = resolved
	}
}

func (s *viewState) defaultPageForWorkspace(ws string) string {
	if ws == workspaceBenchmark {
		if p := canonicalPageID(s.lastBenchmarkPage); p == "benchmarks" || p == "reports" || p == "leaderboard" {
			return p
		}
		return "benchmarks"
	}
	switch p := canonicalPageID(s.lastInferencePage); p {
	case "chat":
		if s.hasRunningChatTargets() {
			return p
		}
		return "overview"
	case "overview", "services", "models", "engines":
		return p
	default:
		return "overview"
	}
}

func (s *viewState) switchWorkspace(ws string) {
	s.clearModelsReturn()
	ws = pick(ws == workspaceBenchmark, workspaceBenchmark, workspaceInference)
	target := s.defaultPageForWorkspace(ws)
	if !isGlobalShellPage(s.selected) && s.activeWorkspace() == ws {
		s.resetActivePage(canonicalPageID(s.selected))
		return
	}
	s.uiWorkspace = ws
	s.selectPage(target)
}

func (s *viewState) inferenceWorkspaceActive() bool {
	return len(s.activeManagedServices()) > 0 || len(s.pendingStandalonePreparations()) > 0 || s.activeDownloadCount() > 0 || s.chatIsStreaming()
}

func (s *viewState) benchmarkWorkspaceActive() bool {
	if s.activeQueueActivity().active() || s.activeSweepID() != "" {
		return true
	}
	if cur := s.activeSpeedCurrent(); cur != nil && cur.active() {
		return true
	}
	return !s.remoteView() && s.binding
}

func (s *viewState) sidebarNavCount(id string) (text string, live bool) {
	n := 0
	switch id {
	case "services":
		n, live = len(s.activeManagedServices()), true
	case "models":
		n = len(s.activeRegistry().Models)
	case "engines":
		n = len(s.activeRegistry().Engines)
	case "reports":
		n = len(s.reportSummaries())
	}
	if n <= 0 {
		return "", false
	}
	return fmt.Sprintf("%d", n), live
}

// sidebarNavActivity describes live work for a nav row, such as running engine installs.
func (s *viewState) sidebarNavActivity(id string) string {
	if id != "engines" {
		return ""
	}
	if n := s.activeEngineInstallCount(); n > 0 {
		return trf("nav.engines.installing", "count", n)
	}
	return ""
}

func (s *viewState) sidebarNavUpdateHint(id string) string {
	if id != "engines" || s.remoteView() || s.activeEngineInstallCount() > 0 {
		return ""
	}
	if n := s.engineUpdateStatus.UpdatableCount; n > 0 {
		return trf("nav.engines.updates_available", "count", n)
	}
	return ""
}

func (s *viewState) workspaceModeSwitcher() {
	t := design.TokensOf()
	activeWS := s.activeWorkspace()
	inSettings := isGlobalShellPage(s.selected)
	initialWS := pick(inSettings, "", activeWS)
	chosenSig := ui.NewSignal(initialWS)
	modes := s.workspaceModeOptions(activeWS, inSettings)
	trackR, trackPad := t.Radius.Control+1, t.Space.Inset.ControlY
	itemStyle := workspaceModeItemStyle{
		minH:       max(float32(28), currentTheme().Rem(2.1)),
		itemR:      design.ConcentricRadius(trackR, trackPad),
		inSettings: inSettings,
	}
	ui.RadioGroup(func() {
		for _, mode := range modes {
			s.renderWorkspaceModeItem(chosenSig, initialWS, mode, itemStyle)
		}
	}).Key("workspace-mode-switcher").
		Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(t.Space.Rel.Atomic), mygostyle.Padding(trackPad), mygostyle.Radius(trackR), mygostyle.Background(t.Color.Canvas), mygostyle.BorderWidth(1), mygostyle.BorderColor(t.Color.BorderDefault)).Label(tr("workspace.switcher.aria"))
}

func (s *viewState) openServiceParamsFromSweepItem(rec core.SweepRecord, it core.SweepItem) {
	if rec.NodeID != "" && rec.NodeID != s.activeNodeID() {
		s.selectViewNode(rec.NodeID)
	}
	family := cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family), s.serviceParamsEngineFamily(it.Request.Engine))
	formal := it.Request.Formal && family == "mlx-lm"
	extraArgs := append([]string(nil), it.Request.ExtraArgs...)
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	preset := core.ServicePreset{
		Model:       it.Request.Model,
		Engine:      it.Request.Engine,
		ContextSize: it.Request.ContextSize,
		GPULayers:   cloneIntPtrUI(it.Request.GPULayers),
		Threads:     cloneIntPtrUI(it.Request.Threads),
		ExtraArgs:   extraArgs,
		Formal:      formal,
	}
	if preset.ContextSize <= 0 {
		preset.ContextSize = 8192
	}
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(preset)
}

func (s *viewState) resetWorkspace() {
	s.clearBenchmark()
	s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
	s.sweeps, s.sweepResult, s.deviceChecked = nil, nil, ""
	s.markSweepsChanged()
	s.model, s.registry = "", core.Registry{}
	s.initDir, s.engine, s.process, s.bindEndpoint, s.candidate = "", "", "", "", ""
	s.candidateInvalid, s.bindingStale, s.cleanArtifactsConfirm = false, false, false
	s.engineState, s.startup, s.processes = core.EngineState{}, core.Startup{}, nil
	s.refreshFailure = nil
	s.runProgress, s.progress, s.resumeSource, s.detail = nil, nil, nil, nil
	s.endpoint, s.pid, s.detailID = "", "", ""
	s.detailMu.Lock()
	s.requestedDetail = ""
	s.detailMu.Unlock()
	s.reportChoices.Clear()
	s.reportDialogOpen, s.reportDiscardConfirm, s.resumeDiscardConfirm = false, false, false
	s.settingsLeaveConfirm, s.pendingNavAction = false, nil
	s.clearModelsReturn()
	s.modelsTab = modelsTabRecommended
	s.benchmarksTab, s.reportsTab, s.settingsTab = benchmarksTabTasks, reportsTabList, settingsTabGeneral
	s.historyQuery, s.historyStatusFilter, s.historyDetailPath = "", "", ""
	s.reportsUI, s.reports, s.reportsError = reportsListUIState{}, nil, nil
	s.nodes.unifiedReports, s.nodes.reportsLoaded = nil, false
	s.resetReportCompare()
	s.closeOpenedReport()
	s.chatResetTransientUI()
	s.denied = map[string]bool{}
}

type benchmarkTask struct {
	lastVerify time.Time
	stage      string
	bindings   *benchmarkBindings
	start      startChainResult
	bundles    []string
	runs       []string
	report     string
	failure    *core.ApiError
}

func (s *viewState) clearBenchmark() {
	if s.taskCancel != nil {
		s.taskCancel()
		s.taskCancel = nil
	}
	s.task = benchmarkTask{}
	s.skipAutoModelAdopt, s.newTaskPending = false, false
	s.lastCandidateEngine, s.lastCandidateInit = "", false
	s.selectedBundles, s.focusedRun = nil, ""
	s.bindFailure, s.failedBundle = nil, ""
}

func defaultSelectedBundles(bundles []inferyard.BundleProgress) map[string]bool {
	selected := map[string]bool{}
	hasCore := false
	for _, b := range bundles {
		if b.Bundle == inferyard.DefaultBundleCore {
			hasCore = true
			break
		}
	}
	pickedFirst := false
	for _, b := range bundles {
		pickDefault := b.Bundle != "" && ((hasCore && b.Bundle == inferyard.DefaultBundleCore) || (!hasCore && !pickedFirst))
		selected[b.Bundle] = pickDefault
		if pickDefault {
			pickedFirst = true
		}
	}
	return selected
}

func (s *viewState) checkedBundles() []string {
	var names []string
	if s.progress == nil {
		return names
	}
	if s.selectedBundles == nil {
		s.selectedBundles = defaultSelectedBundles(s.progress.Bundles)
	}
	for _, b := range s.progress.Bundles {
		if s.selectedBundles[b.Bundle] {
			names = append(names, b.Bundle)
		}
	}
	return names
}

func (s *viewState) newBenchmark() { s.newBenchmarkWithSelection("", "") }

func (s *viewState) newBenchmarkWithSelection(engine, model string) {
	s.pendingDestructive = destructiveRequest{}
	if s.sweepResult != nil {
		s.sweepResult.returnToReports, s.sweepResult.returnReportRef, s.sweepResult.returnReportRun = false, "", 0
	}
	s.closeSweep()
	s.benchmarksTab, s.historyDetailPath = benchmarksTabTasks, ""
	if s.speed != nil {
		s.speed.selected, s.speed.sweep = false, false
	}
	if s.newTaskPending {
		return
	}
	if s.taskCancel != nil {
		s.taskCancel()
	}
	s.newTaskPending = true
	finish := func() {
		s.clearBenchmark()
		s.engine, s.model = engine, model
		if s.speed != nil {
			s.speed.current, s.speed.opened = nil, nil
		}
		s.task.stage = "prepare_candidate"
		s.detailID, s.focusedRun, s.resumeSource, s.failure = "", "", nil, nil
		s.detailMu.Lock()
		s.requestedDetail = ""
		s.detailMu.Unlock()
		if s.openedReport != nil {
			s.openedReport.releaseSVGStage()
		}
		s.selected, s.benchFlowOpen = "benchmarks", true
	}
	if s.service == nil && s.cancelRound == nil {
		finish()
		return
	}
	tasks := func() []core.RunTask { return s.runTasksAll() }
	go awaitBenchmarkReset(s.ctx, tasks, s.cancelRoundTask, s.updateView, func(e *core.ApiError) bool {
		if e != nil {
			s.newTaskPending, s.failure = false, e
			return true
		}
		if benchmarkResetReady(s.busy, tasks()) {
			finish()
			return true
		}
		return false
	})
}

func (s *viewState) runTasksAll() []core.RunTask {
	if s.runTasks != nil {
		return s.runTasks()
	}
	if s.cancelRound != nil {
		return slices.Clone(s.tasks)
	}
	if s.service == nil {
		return nil
	}
	return s.service.RunTasks()
}

func (s *viewState) cancelRoundTask(id string) (core.RunTask, *core.ApiError) {
	if s.cancelRound != nil {
		return s.cancelRound(id)
	}
	if s.service == nil {
		return core.RunTask{}, core.Err("internal_error")
	}
	return s.service.CancelRun(id)
}

func cancelBenchmarkRuns(ctx context.Context, tasks func() []core.RunTask, cancel func(string) (core.RunTask, *core.ApiError)) *core.ApiError {
	cancelled := map[string]bool{}
	for {
		pending := false
		for _, task := range tasks() {
			if terminal(task.State) {
				continue
			}
			pending = true
			if !cancelled[task.TaskId] {
				if _, e := cancel(task.TaskId); e != nil {
					ended := slices.ContainsFunc(tasks(), func(latest core.RunTask) bool {
						return latest.TaskId == task.TaskId && terminal(latest.State)
					})
					if !ended {
						return e
					}
				}
				cancelled[task.TaskId] = true
			}
		}
		if !pending {
			return nil
		}
		if !taskWait(ctx) {
			return core.Err("cancelled")
		}
	}
}

func taskWait(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(100 * time.Millisecond):
		return true
	}
}

func benchmarkResetReady(busy bool, tasks []core.RunTask) bool {
	return !busy && !slices.ContainsFunc(tasks, func(t core.RunTask) bool { return !terminal(t.State) })
}

func awaitBenchmarkReset(ctx context.Context, tasks func() []core.RunTask, cancel func(string) (core.RunTask, *core.ApiError), update func(func()), finish func(*core.ApiError) bool) {
	for {
		e := cancelBenchmarkRuns(ctx, tasks, cancel)
		if ctx.Err() != nil {
			return
		}
		completed := make(chan bool, 1)
		update(func() {
			completed <- (ctx.Err() != nil || finish(e))
		})
		select {
		case done := <-completed:
			if done {
				return
			}
		case <-ctx.Done():
			return
		}
		if !taskWait(ctx) {
			return
		}
	}
}
