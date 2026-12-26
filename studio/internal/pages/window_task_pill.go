package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) benchmarksOwnsOpenedSweep() bool {
	return !s.benchFlowOpen && s.sweepResult != nil && s.sweepResult.openedID != "" && !s.sweepResult.returnToOptimize
}

func (s *viewState) openedSweepBackAction(defaultKey string) (string, func()) {
	key := defaultKey
	emitIf(s.sweepResult != nil && s.sweepResult.returnToReports, func() {
		key = pick(s.sweepResult.returnReportRef != "", "reports.detail.back_to_report", pick(s.sweepResult.returnReportsTab == reportsTabSweeps, "reports.sweeps.back", "reports.detail.back"))
	})
	return tr(key), func() { s.closeSweep() }
}

type activeTaskSnapshot struct {
	kind         string
	title        string
	progressText string
	richProgress string
	etaShort     string
	etaLeft      string
	etaDuration  string
	pillDetail   string
	fraction     float32
	onClick      func()
	sweepID      string
}

func formatCompactETADuration(loc string, ms int64) string {
	if ms <= 0 {
		return ""
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		secs := max(1, int(math.Round(d.Seconds())))
		if secs < 60 {
			return l10n.Tf(loc, "common.duration.seconds", "seconds", secs)
		}
	}
	totalMins := max(1, int(math.Round(d.Minutes())))
	if totalMins < 60 {
		return l10n.Tf(loc, "common.duration.minutes", "minutes", totalMins)
	}
	return l10n.Tf(loc, "common.duration.hours_minutes", "hours", totalMins/60, "minutes", totalMins%60)
}

func (s *viewState) openSweepInOptimize(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	jump := func() {
		s.closeSidebarPopoversExcept(nil)
		s.navigateToNow("optimize", "")
		s.openSweep(id)
	}
	emitIf(!s.guardLeaveSettings("optimize", jump), jump)
}

func (s *viewState) openStrataAutoTune() {
	jump := func() {
		s.closeSidebarPopoversExcept(nil)
		s.closeSweep()
		s.navigateToNow("optimize", "")
	}
	emitIf(!s.guardLeaveSettings("optimize", jump), jump)
}

func (s *viewState) openBenchmarkRunTask(tk core.RunTask) {
	jump := func() {
		s.closeSidebarPopoversExcept(nil)
		s.navigateToNow("benchmarks", "")
		if tk.Kind == "agent_bench" {
			w, nid := s.ensureAgentBenchWorkspace(), pick(s.remoteView(), s.activeNodeID(), "")
			emitIf(w.current == nil || w.current.id != tk.TaskId, func() { c := agentBenchFromTask(tk); c.nodeID = nid; w.current = c })
			s.benchFlowOpen = true
			return
		}
		s.selectTask(tk.TaskId)
	}
	emitIf(!s.guardLeaveSettings("benchmarks", jump), jump)
}

func (s *viewState) openServiceParamsFromSweepItem(rec core.SweepRecord, it core.SweepItem) {
	emitIf(rec.NodeID != "" && rec.NodeID != s.activeNodeID(), func() { s.selectViewNode(rec.NodeID) })
	family := cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family), s.serviceParamsEngineFamily(it.Request.Engine))
	formal, extraArgs := it.Request.Formal && engineSupportsFormalMode(family), append([]string(nil), it.Request.ExtraArgs...)
	emitIf(formal, func() { extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs) })
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(core.ServicePreset{
		Model: it.Request.Model, Engine: it.Request.Engine, ContextSize: cmp.Or(it.Request.ContextSize, int64(8192)),
		GPULayers: cloneIntPtrUI(it.Request.GPULayers), Threads: cloneIntPtrUI(it.Request.Threads), ExtraArgs: extraArgs, Formal: formal,
	})
}

func (s *viewState) activeTaskProgressForPill(tk core.RunTask) *core.RunProgress {
	if prog := s.activeTaskProgress(tk); prog != nil {
		return prog
	}
	if s.activeRunDetail != nil && s.activeRunDetail.Task.TaskId == tk.TaskId && s.activeRunDetail.Progress != nil {
		return s.activeRunDetail.Progress
	}
	if s.detail != nil && s.detail.Task.TaskId == tk.TaskId && s.detail.Progress != nil {
		return s.detail.Progress
	}
	return nil
}

func (s *viewState) inMemorySweepTaskDetail(rec core.SweepRecord) *core.RunTaskDetail {
	var taskID string
	for _, it := range rec.Items {
		if it.Status == core.SweepItemRunning {
			taskID = cmp.Or(strings.TrimSpace(it.TaskID), strings.TrimSpace(it.SmokeTaskID))
			break
		}
	}
	if s.activeRunDetail != nil && (taskID == "" || s.activeRunDetail.Task.TaskId == taskID) {
		return s.activeRunDetail
	}
	if taskID != "" && s.detail != nil && s.detail.Task.TaskId == taskID {
		return s.detail
	}
	for _, tk := range s.activeBenchmarkTasks() {
		if (taskID != "" && tk.TaskId == taskID) || (strings.TrimSpace(tk.SweepID) != "" && tk.SweepID == rec.ID) {
			return &core.RunTaskDetail{Task: tk, Progress: s.activeTaskProgressForPill(tk)}
		}
	}
	return nil
}

func (s *viewState) sweepLiveProgress(rec core.SweepRecord) core.SweepLiveProgress {
	if s.service != nil {
		lp := s.service.SweepProgressForRecord(rec)
		if lp.ActiveItem == nil || lp.ActiveItem.TotalCases != nil || lp.EstimatedRemainingMS != nil {
			return lp
		}
		if detail := s.inMemorySweepTaskDetail(rec); detail != nil && detail.Progress != nil {
			return core.BuildSweepLiveProgress(rec, detail, s.currentClock())
		}
		return lp
	}
	return core.BuildSweepLiveProgress(rec, s.inMemorySweepTaskDetail(rec), s.currentClock())
}

func (s *viewState) activeRunningBenchmarkSnapshot() (activeTaskSnapshot, bool) {
	loc := design.ContextLocale()
	tasks := s.activeBenchmarkTasks()
	if !s.remoteView() {
		if cur := s.localAgentBenchCurrent(); cur != nil && cur.active() && !slices.ContainsFunc(tasks, func(rt core.RunTask) bool { return rt.TaskId == cur.id }) {
			tasks = append(slices.Clone(tasks), cur.toRunTask())
		}
	}
	lookup := s.buildSweepRunLookup()
	runningSweeps := map[string]bool{}
	for _, rec := range s.sweeps {
		if rec.State == core.SweepStateRunning && s.sweepOnActiveNode(rec) {
			runningSweeps[rec.ID] = true
		}
	}
	for _, raw := range tasks {
		if terminal(raw.State) || raw.Queued || raw.State == "queued" {
			continue
		}
		sid := cmp.Or(strings.TrimSpace(raw.SweepID), lookup.sweepIDForTask(raw))
		if sid != "" && runningSweeps[sid] {
			continue
		}
		tk := s.effectiveLiveTask(lookup.enrichTaskForDisplay(raw))
		title := cmp.Or(benchmarkTaskTitle(tk), l10n.T(loc, "common.task_pill.kind.benchmark"))
		shortLbl := l10n.T(loc, "common.task_pill.short.benchmark")
		snap := activeTaskSnapshot{
			kind:     "benchmark",
			title:    title,
			fraction: -1,
			onClick:  func() { s.openBenchmarkRunTask(tk) },
		}
		if tk.Kind == "agent_bench" && tk.AgentBench != nil {
			progText := strings.Join(s.benchmarkLivePrefix(tk), " · ")
			if tk.AgentBench.Context > 0 && tk.AgentBench.CurrentPromptTokens > 0 {
				snap.fraction = float32(max(0.0, min(1.0, float64(tk.AgentBench.CurrentPromptTokens)/float64(tk.AgentBench.Context))))
			}
			snap.progressText = progText
			snap.richProgress = cmp.Or(progText, taskLabelFor(loc, tk), shortLbl)
			snap.pillDetail = pick(progText != "", shortLbl+" "+progText, cmp.Or(taskLabelFor(loc, tk), shortLbl))
			return snap, true
		}
		prog := s.activeTaskProgressForPill(tk)
		est := core.EstimateRunTiming(tk, prog, s.currentClock())
		remMS := est.EstimatedRemainingMS
		if remMS == nil && prog != nil {
			remMS = prog.EstimatedRemainingMS
		}
		if remMS != nil && *remMS > 0 {
			if dur := formatCompactETADuration(loc, *remMS); dur != "" {
				snap.etaDuration = dur
				snap.etaShort = l10n.Tf(loc, "common.task_pill.eta_short", "duration", dur)
				snap.etaLeft = l10n.Tf(loc, "common.task_pill.eta_left", "duration", dur)
			}
		}
		if prog != nil && prog.Total != nil && *prog.Total > 0 {
			snap.progressText = fmt.Sprintf("%d/%d", prog.Done, *prog.Total)
			snap.richProgress = l10n.Tf(loc, "reports.empty.progress_cases", "done", prog.Done, "total", *prog.Total)
			if prog.Done > 0 {
				snap.fraction = float32(max(0.0, min(1.0, float64(prog.Done)/float64(*prog.Total))))
			}
		} else {
			snap.richProgress = cmp.Or(taskLabelFor(loc, tk), shortLbl)
		}
		lead := pick(snap.progressText != "", shortLbl+" "+snap.progressText, cmp.Or(taskLabelFor(loc, tk), shortLbl))
		snap.pillDetail = joinNonEmptyParts(lead, snap.etaShort)
		return snap, true
	}
	return activeTaskSnapshot{}, false
}

func (s *viewState) activeRunningSweepSnapshot() (activeTaskSnapshot, bool) {
	loc := design.ContextLocale()
	shortLbl := l10n.T(loc, "common.task_pill.short.sweep")
	for _, rec := range s.sweeps {
		if rec.State != core.SweepStateRunning || !s.sweepOnActiveNode(rec) {
			continue
		}
		r := rec
		lp := s.sweepLiveProgress(r)
		snap := activeTaskSnapshot{
			kind:     "sweep",
			title:    cmp.Or(sweepRecordTitleFor(r), l10n.T(loc, "common.task_pill.kind.sweep")),
			fraction: -1,
			sweepID:  r.ID,
			onClick:  func() { s.openSweepInOptimize(r.ID) },
		}
		if lp.TotalItems > 0 {
			itemProg := fmt.Sprintf("%d/%d", lp.FinishedItems, lp.TotalItems)
			snap.progressText = itemProg
			snap.richProgress = l10n.Tf(loc, "reports.empty.progress_items", "done", lp.FinishedItems, "total", lp.TotalItems)
			if lp.ActiveItem != nil && lp.ActiveItem.TotalCases != nil && *lp.ActiveItem.TotalCases > 0 {
				caseProg := fmt.Sprintf("%d/%d", lp.ActiveItem.CompletedCases, *lp.ActiveItem.TotalCases)
				snap.progressText = joinNonEmptyParts(itemProg, caseProg)
				snap.richProgress = joinNonEmptyParts(snap.richProgress, l10n.Tf(loc, "reports.empty.progress_cases", "done", lp.ActiveItem.CompletedCases, "total", *lp.ActiveItem.TotalCases))
			}
			if lp.OverallFraction > 0 {
				snap.fraction = float32(max(0.0, min(1.0, lp.OverallFraction)))
			}
		} else {
			snap.richProgress = l10n.T(loc, "sweep.state.running")
		}
		remMS := lp.EstimatedRemainingMS
		if remMS == nil && lp.ActiveItem != nil {
			remMS = lp.ActiveItem.EstimatedRemainingMS
		}
		if remMS != nil && *remMS > 0 {
			if dur := formatCompactETADuration(loc, *remMS); dur != "" {
				snap.etaDuration = dur
				snap.etaShort = l10n.Tf(loc, "common.task_pill.eta_short", "duration", dur)
				snap.etaLeft = l10n.Tf(loc, "common.task_pill.eta_left", "duration", dur)
			}
		}
		lead := pick(snap.progressText != "", shortLbl+" "+snap.progressText, l10n.T(loc, "sweep.state.running"))
		snap.pillDetail = joinNonEmptyParts(lead, snap.etaShort)
		return snap, true
	}
	if activeID := s.activeSweepID(); activeID != "" && !s.remoteView() {
		return activeTaskSnapshot{
			kind:         "sweep",
			title:        l10n.T(loc, "common.task_pill.kind.sweep"),
			richProgress: l10n.T(loc, "sweep.state.preparing"),
			pillDetail:   l10n.T(loc, "sweep.state.preparing"),
			fraction:     -1,
			sweepID:      activeID,
			onClick:      func() { s.openSweepInOptimize(activeID) },
		}, true
	}
	if s.strataAutoTuneActive() {
		var job *core.StrataAutoTuneJob
		if s.strataTune != nil && s.strataTune.job != nil && isStrataTuneActiveState(s.strataTune.job.State) {
			job = s.strataTune.job
		} else if s.service != nil {
			if j := s.service.StrataAutoTuneJobState(); j != nil && isStrataTuneActiveState(j.State) {
				job = j
			}
		}
		snap := activeTaskSnapshot{
			kind:     "sweep",
			title:    l10n.T(loc, "common.task_pill.kind.sweep"),
			fraction: -1,
			onClick:  s.openStrataAutoTune,
		}
		if job != nil {
			snap.title = cmp.Or(strings.TrimSpace(job.Model), snap.title)
			if job.Progress.TotalSteps > 0 {
				snap.progressText = fmt.Sprintf("%d/%d", job.Progress.Step, job.Progress.TotalSteps)
				snap.richProgress = l10n.Tf(loc, "reports.empty.progress_items", "done", job.Progress.Step, "total", job.Progress.TotalSteps)
				if job.Progress.Step > 0 {
					snap.fraction = float32(max(0.0, min(1.0, float64(job.Progress.Step)/float64(job.Progress.TotalSteps))))
				}
			}
			if job.Progress.ETASeconds > 0 {
				if dur := formatCompactETADuration(loc, int64(job.Progress.ETASeconds*1000)); dur != "" {
					snap.etaDuration = dur
					snap.etaShort = l10n.Tf(loc, "common.task_pill.eta_short", "duration", dur)
					snap.etaLeft = l10n.Tf(loc, "common.task_pill.eta_left", "duration", dur)
				}
			}
		}
		snap.richProgress = cmp.Or(snap.richProgress, shortLbl)
		lead := pick(snap.progressText != "", shortLbl+" "+snap.progressText, shortLbl)
		snap.pillDetail = joinNonEmptyParts(lead, snap.etaShort)
		return snap, true
	}
	return activeTaskSnapshot{}, false
}

func (s *viewState) activeRunningDownloadSnapshot() (activeTaskSnapshot, bool) {
	loc := design.ContextLocale()
	var primary *core.DownloadTask
	var activeCount int
	var totalBytes, doneBytes int64
	var totalSpeed float64
	for i := range s.downloads {
		dl := &s.downloads[i]
		if dl.State != "downloading" {
			continue
		}
		activeCount++
		if primary == nil || (primary.Kind != "model" && dl.Kind == "model") {
			primary = dl
		}
		if dl.TotalBytes != nil && *dl.TotalBytes > 0 {
			totalBytes += *dl.TotalBytes
			doneBytes += dl.DownloadedBytes
		}
		if dl.BytesPerSecond != nil && *dl.BytesPerSecond > 0 {
			totalSpeed += *dl.BytesPerSecond
		}
	}
	if activeCount == 0 || primary == nil {
		return activeTaskSnapshot{}, false
	}
	shortLbl := l10n.T(loc, "common.task_pill.short.download")
	title := cmp.Or(strings.TrimSpace(primary.DisplayName), strings.TrimSpace(primary.OutName), strings.TrimSpace(emptyText(primary.FileName)), l10n.T(loc, "common.task_pill.kind.download"))
	snap := activeTaskSnapshot{
		kind:     "download",
		title:    title,
		fraction: -1,
		onClick: func() {
			s.closeSidebarPopoversExcept(&s.sidebarDownloadOpen)
			s.sidebarDownloadOpen = true
		},
	}
	if totalBytes > 0 {
		frac := max(0.0, min(1.0, float64(doneBytes)/float64(totalBytes)))
		snap.fraction = float32(frac)
		snap.progressText = fmt.Sprintf("%d%%", int(math.Round(frac*100)))
		if totalSpeed > 0 && totalBytes > doneBytes {
			remMS := int64(float64(totalBytes-doneBytes) / totalSpeed * 1000)
			if dur := formatCompactETADuration(loc, remMS); dur != "" {
				snap.etaDuration = dur
				snap.etaShort = l10n.Tf(loc, "common.task_pill.eta_short", "duration", dur)
				snap.etaLeft = l10n.Tf(loc, "common.task_pill.eta_left", "duration", dur)
			}
		}
	} else if primary.OverallPercent != nil && *primary.OverallPercent >= 0 {
		frac := max(0.0, min(1.0, *primary.OverallPercent/100.0))
		snap.fraction = float32(frac)
		snap.progressText = fmt.Sprintf("%d%%", int(math.Round(frac*100)))
	} else if primary.Percent != nil && *primary.Percent >= 0 {
		frac := max(0.0, min(1.0, *primary.Percent/100.0))
		snap.fraction = float32(frac)
		snap.progressText = fmt.Sprintf("%d%%", int(math.Round(frac*100)))
	}
	lead := pick(snap.progressText != "", shortLbl+" "+snap.progressText, shortLbl)
	snap.pillDetail = joinNonEmptyParts(lead, snap.etaShort)
	snap.richProgress = snap.pillDetail
	return snap, true
}

func (s *viewState) globalActiveTaskSnapshot(includeDownloads bool) (activeTaskSnapshot, bool) {
	if snap, ok := s.activeRunningBenchmarkSnapshot(); ok {
		return snap, true
	}
	if snap, ok := s.activeRunningSweepSnapshot(); ok {
		return snap, true
	}
	if includeDownloads {
		if snap, ok := s.activeRunningDownloadSnapshot(); ok {
			return snap, true
		}
	}
	return activeTaskSnapshot{}, false
}

func (s *viewState) sidebarGlobalActiveTaskPill() {
	snap, ok := s.globalActiveTaskSnapshot(true)
	if !ok {
		return
	}
	renderGlobalActiveTaskPill(globalActiveTask{
		Kind:     snap.kind,
		Title:    snap.title,
		Detail:   snap.pillDetail,
		Fraction: snap.fraction,
		OnClick:  s.withNotify(snap.onClick),
	})
}
