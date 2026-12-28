package pages

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	benchmarksTabTasks, benchmarksTabHistory = 0, 1
)

type (
	bmTask = core.RunTask
	bmRun  = core.RunSummary
	bmErr  = core.ApiError
	bmSw   = core.SweepRecord
	bmList = design.StaggerList
	bmKind = design.StateKind
)

func bmBadgeMinW(l ...string) float32 {
	return dotBadgeMinWidth(currentTheme().Rem(.86), 12+lbTok().Space.Rel.Atomic, l...)
}
func bmRunDone(s string) bool               { return s == "complete" || s == "completed" }
func bmTextPtr(p *string, fb string) string { return cmp.Or(lbTrim(emptyText(p)), fb) }
func bmSib(k string, on bool, fn func())    { emitIf(on, func() { siblingSlot(k, fn) }) }
func bmIntPtr(v *int64) *int                { n := int(lbPtr(v)); return pick(v != nil, &n, (*int)(nil)) }
func bmStagger[T any](rK, lK, tK string, xs []T, fn func(*bmList, T)) {
	body := func(it *bmList) {
		for _, x := range xs {
			fn(it, x)
		}
	}
	collapseReveal(rK, len(xs) > 0, 0, func() { section(tr(tK), func() { staggerColumn(lK, lbTok().Space.Rel.Group, body) }) })
}
func (s *viewState) openBenchmarksFlow() { s.benchFlowOpen = true; s.navigateTo("benchmarks", "") }
func (s *viewState) benchmarksView() {
	if !s.remoteView() && s.newTaskPending {
		s.dashboardView()
	} else if s.benchmarksOwnsOpenedSweep() {
		s.sweepResultView()
	} else {
		if !s.remoteView() {
			defer func() { s.historyRunDrawer(); s.reportSourcesDialog() }()
		}
		if s.benchFlowOpen && (s.remoteView() || !s.environmentMissing()) {
			lbDo(s.remoteView(), s.remoteBenchmarkFlowView, s.dashboardView)
		} else {
			t, isRemote, node := lbTok(), s.remoteView(), s.activeNode()
			emitIf(isRemote || s.benchmarksTab < benchmarksTabTasks || s.benchmarksTab > benchmarksTabHistory, func() { s.benchmarksTab = benchmarksTabTasks })
			layoutDataCanvas(func() {
				if isRemote {
					vStack(t.Space.Rel.Section, func() {
						collapseReveal("benchmarks-remote-offline-"+node.Record.NodeID, !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
						s.benchmarksTasksTabView()
					})
				} else {
					hTab := func() { errorView(s.historyError); errorView(s.sweepsError); s.historyView() }
					vStack(t.Space.Rel.Section, func() {
						s.pageUnderlineTabs(&s.benchmarksTab, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
						emitIf(s.benchmarksTab != benchmarksTabHistory, func() { s.historyFromFlow = false })
						design.TabPanel("benchmarks", s.benchmarksTab, t.Space.Rel.Section, pick(s.benchmarksTab == benchmarksTabHistory, func() { vStack(t.Space.Rel.Tight, hTab) }, s.benchmarksTasksTabView))
					}).Key("benchmarks-tabs")
				}
			})
		}
	}
}
func (s *viewState) benchmarksTasksTabView() {
	t, isRemote, tasks := lbTok(), s.remoteView(), s.activeBenchmarkTasks()
	rel, col, lookup, ren := t.Space.Rel, t.Color, s.buildSweepRunLookup(), s.renderBenchmarkTaskRowWithLookup
	lbDo(isRemote, func() { s.renderRemoteURLEvalFold(s.activeNode()) }, func() {
		s.renderLocalURLEvalFold("benchmarks-url-eval", tr("benchmarks.url_eval.fold"), s.ensureDownloadsUI())
	})
	if !isRemote {
		cur := s.localAgentBenchCurrent()
		emitIf(cur != nil && cur.active() && !lbAny(s.tasks, func(rt bmTask) bool { return rt.TaskId == cur.id }), func() { tasks = append(slices.Clone(tasks), cur.toRunTask()) })
		errorView(s.sweepsError)
	}
	addTk := func(it *bmList, tk bmTask) { it.Item("task-"+tk.TaskId, func() { ren(tk, lookup) }) }
	if sweepSnap, hasSweep := s.activeRunningSweepSnapshot(); hasSweep {
		msg := trf("common.task_pill.sweep_occupied", "progress", cmp.Or(sweepSnap.progressText, tr("sweep.state.running")))
		if sweepSnap.etaDuration != "" {
			msg = trf("common.task_pill.sweep_occupied_eta", "progress", cmp.Or(sweepSnap.progressText, tr("sweep.state.running")), "duration", sweepSnap.etaDuration)
		}
		noticeBanner(noticeBannerOptions{
			Key:          "benchmarks-active-sweep-notice",
			Kind:         design.StateInfo,
			Size:         bannerCompact,
			NoTransition: true,
			Message:      msg,
			Actions: func() {
				outlineButton(tr("common.task_pill.view_active_tuning")).Key("benchmarks-view-active-tuning").OnClick(s.lbN(sweepSnap.onClick))
			},
		})
	}
	section(tr("benchmarks.group.running"), func() {
		staggerColumn("benchmarks-running-list", rel.Group, func(items *bmList) {
			found, absorbed := s.renderRunningSweeps(items, tasks, lookup)
			for _, tk := range tasks {
				emitIf(!terminal(tk.State) && !tk.Queued && tk.State != "queued" && !absorbed[tk.TaskId], func() { found = true; addTk(items, tk) })
			}
			if !found && !isRemote && s.localAgentBenchCurrent() == nil && (s.binding || (s.task.stage != "" && s.task.stage != "done" && !lbAny(s.tasks, func(rt bmTask) bool { return !terminal(rt.State) }))) {
				afLbl, be := tr("benchmarks.badge.active_flow"), s.engineComputeBackendByName(s.engine)
				items.Item("active-flow", func() {
					compactListRowCard("bench-active-flow", func(r float32) listRowOptions {
						return listRowOptions{Leading: func() { engineIconBox(s.engineIconHint(s.engine), 32, r) }, Title: cmp.Or(s.model, tr("dashboard.title")), Subtitle: joinNonEmptyParts(s.engine, afLbl), MiddleTruncate: true, OnClick: s.flagClick(&s.benchFlowOpen, true), Trailing: func() {
							computeBackendBadge(be)
							inlineBadge(afLbl, lbSAct, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
						}}
					}, nil)
				})
			} else if !found {
				em := func() {
					svgGlyph(remixicon.Play, 14, col.FgTertiary)
					secondaryCaption(tr("benchmarks.group.running_empty")).Style(st.Grow(1), lbMin0)
					trailingIconButton(lbBGhost, tr("sweep.entry.benchmarks_empty_cta"), remixicon.ArrowRight).Key("benchmarks-empty-optimize").Style(lbNoShr).OnClick(s.lbN(func() { s.openOptimizePage("", "", false) }))
				}
				items.Item("running-empty", func() { sunkenBar(rel.Tight, em) })
			}
		})
	})
	bmStagger("benchmarks-interrupted-section", "benchmarks-interrupted-list", "sweep.list.interrupted_group", retainSlice(s.sweeps, func(r bmSw) bool { return r.State == core.SweepStateInterrupted && s.sweepOnActiveNode(r) }), func(it *bmList, r bmSw) { it.Item("sweep-int-"+r.ID, func() { s.renderSweepListRow(r) }) })
	bmStagger("benchmarks-queued-section", "benchmarks-queued-list", "common.task.queued", retainSlice(tasks, func(tk bmTask) bool { return !terminal(tk.State) && (tk.Queued || tk.State == "queued") }), addTk)
	s.renderBenchmarkRecentSection(isRemote, tasks, lookup)
}
func (s *viewState) hasActiveBenchmarkFlow() bool {
	return (s.remoteView() && s.activeAgentBenchCurrent() != nil) || (!s.remoteView() && (s.localAgentBenchCurrent() != nil || s.binding || s.running() != nil || (s.task.stage != "" && s.task.stage != "done")))
}
func (s *viewState) effectiveLiveTask(tk bmTask) bmTask {
	if !terminal(tk.State) && !tk.Queued && tk.State == "starting" && tk.PreparationStage == "" {
		prog := s.activeTaskProgress(tk)
		emitIf(prog != nil && (prog.Done > 0 || prog.CurrentCaseId != nil), func() { tk.State = "running" })
	}
	return tk
}
func (s *viewState) renderBenchmarkTaskRowWithLookup(tk bmTask, lookup sweepRunLookup) {
	t := lbTok()
	tk = s.effectiveLiveTask(lookup.enrichTaskForDisplay(tk))
	title, engName, isLive := benchmarkTaskTitle(tk), cmp.Or(lbPtr(tk.AgentBench).Engine, lbTrim(tk.EngineName)), !terminal(tk.State) && !tk.Queued && tk.State != "queued"
	subSig, sub := s.benchmarkTaskSubtitleLive(tk)
	iconEng, liveProg, sweepID, openedSweep, be := cmp.Or(engName, lbTrim(tk.EngineFamily), pick(isLive && !s.remoteView(), s.engine, "")), -1.0, lookup.sweepIDForTask(tk), false, pick(tk.Backend == "" && engName != "" && (!s.remoteView() || tk.Kind == "agent_bench"), s.engineComputeBackendByName(engName), tk.Backend)
	if isLive {
		if tk.AgentBench != nil && tk.AgentBench.Context > 0 && tk.AgentBench.CurrentPromptTokens > 0 {
			liveProg = min(1.0, max(0.0, float64(tk.AgentBench.CurrentPromptTokens)/float64(tk.AgentBench.Context)))
		} else if prog := s.activeTaskProgress(tk); prog != nil && lbPtr(prog.Total) > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
			liveProg = progressValue(prog.Done, prog.Total)
		}
	}
	swClick, stLbl, stKind, pPad := s.lbN(func() { openedSweep = true; s.openSweepFromHistory(sweepID, false) }), taskLabelFor(design.ContextLocale(), tk), runTaskStateKind(tk), st.Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX)
	onClick := s.lbN(func() {
		if !openedSweep && (s.remoteView() || !s.benchmarksOwnsOpenedSweep()) {
			if tk.Kind != "agent_bench" {
				s.selectTask(tk.TaskId)
			} else if terminal(tk.State) {
				lbDo(s.remoteView(), func() {
					s.ensureAgentBenchWorkspace().returnToBenchmarks = true
					s.openRemoteAgentBench(s.activeNodeID(), tk)
				}, func() { s.openAgentBench(tk.TaskId) })
			} else {
				w, nid := s.ensureAgentBenchWorkspace(), pick(s.remoteView(), s.activeNodeID(), "")
				emitIf(w.current == nil || w.current.id != tk.TaskId, func() { c := agentBenchFromTask(tk); c.nodeID = nid; w.current = c })
				s.benchFlowOpen = true
			}
		}
	})
	pFn := func() { lbBox(func() { progressBar(liveProg, title).Style(st.Height(4)) }, lbFill, pPad) }
	smB := func(k bmKind, lbl string, dot bool) {
		inlineBadge(lbl, k, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: dot})
	}
	compactListRowCard("bench-task-"+tk.TaskId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() { engineIconBox(s.engineIconHint(iconEng), 32, iconR) }, Title: title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true, OnClick: onClick,
			Trailing: func() {
				bmSib("bench-task-backend-"+tk.TaskId, core.ComputeBackendLabel(be) != "", func() { computeBackendBadge(be) })
				bmSib("bench-task-sweep-wrap-"+tk.TaskId, sweepID != "", func() { sweepHistoryBadge("bench-task-sweep-"+tk.TaskId, swClick) })
				collapseExclusivityBadge("bench-task-excl-"+tk.TaskId, tk.Exclusivity)
				bmSib("bench-task-status-"+tk.TaskId, true, func() { smB(stKind, stLbl, isLive) })
			},
		}
	}, func(float32) { collapseReveal("bench-task-progress-"+tk.TaskId, isLive, 0, pFn) })
}
func (s *viewState) benchmarkLivePrefix(tk bmTask) []string {
	if ab := tk.AgentBench; ab != nil && (ab.CurrentTurn > 0 || ab.CurrentPromptTokens > 0) {
		var parts []string
		if ab.CurrentTurn > 0 || ab.PrimaryTurns > 0 {
			parts = append(parts, trf("agent_bench.live.turns", "turn", max(ab.CurrentTurn, ab.PrimaryTurns), "primary", ab.PrimaryTurns))
		}
		if ab.CurrentPromptTokens > 0 && ab.Context > 0 {
			parts = append(parts, trf("agent_bench.live.depth", "current", agentTokensKLabel(ab.CurrentPromptTokens), "target", agentContextLabel(ab.Context)))
		}
		return parts
	} else if prog := s.activeTaskProgress(tk); prog != nil && lbPtr(prog.Total) > 0 {
		return []string{trf("dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total)}
	}
	return nil
}
func benchmarkElapsedSignal(prefix []string, tk bmTask) (*ui.Signal[string], string) {
	if tk.State != "cancelling" {
		loc := design.ContextLocale()
		if sig, init := liveElapsedSignal(safeCurrentContext(), emptyText(tk.StartedAt), func(d time.Duration) string {
			return strings.Join(append(slices.Clone(prefix), l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, d))), " · ")
		}, nil); sig != nil || init != "" {
			return sig, init
		}
	}
	return nil, strings.Join(lbPush(prefix, emptyText(tk.StartedAt) != "", formatTimestamp(emptyText(tk.StartedAt))), " · ")
}
func (s *viewState) benchmarkLiveProgressSignal(tk bmTask) (*ui.Signal[string], string) {
	return benchmarkElapsedSignal(s.benchmarkLivePrefix(tk), tk)
}
func (s *viewState) benchmarkTaskSubtitleLive(tk bmTask) (*ui.Signal[string], string) {
	eng := lbTrim(tk.EngineName)
	emitIf(tk.Kind == "agent_bench" && tk.AgentBench != nil, func() {
		eng = cmp.Or(core.FormatAgentBenchEngineDisplay(tk.AgentBench.Engine, tk.AgentBench.DisplayEngine), core.FormatAgentBenchEngineDisplay(tk.EngineFamily, tk.EngineName))
	})
	parts := appendNonEmpty(nil, eng)
	if terminal(tk.State) || tk.Queued || tk.State == "queued" {
		ts := pick(terminal(tk.State), cmp.Or(emptyText(tk.FinishedAt), emptyText(tk.StartedAt), tk.CreatedAt), cmp.Or(emptyText(tk.StartedAt), tk.CreatedAt))
		return nil, cmp.Or(strings.Join(lbPush(parts, ts != "", formatTimestamp(ts)), " · "), taskLabelFor(design.ContextLocale(), tk))
	}
	sig, text := benchmarkElapsedSignal(append(parts, s.benchmarkLivePrefix(tk)...), tk)
	return sig, pick(sig == nil && text == "", taskLabelFor(design.ContextLocale(), tk), text)
}
func reportAlreadyListed(rep core.ReportSummary, seen map[string]bool) bool {
	ks := slices.Collect(maps.Keys(seen))
	return (rep.ReportId != "" && seen[rep.ReportId]) || lbAny(rep.RunSummaries, func(r core.ReportListRun) bool {
		id := lbTrim(r.RunID)
		return id != "" && lbAny(ks, func(k string) bool { return strings.Contains(k, id) })
	})
}
func taskStatusBadgeMinWidth() float32 {
	loc := design.ContextLocale()
	labels := append(lbMap([]string{"starting", "running", "cancelling", "done", "failed", "cancelled", "queued"}, func(x string) string { return stateLabelFor(loc, x) }), lbMap([]string{"queued", "exit.complete", "exit.blocked", "exit.incomplete", "exit.tool_error", "prep.switching_service", "prep.starting_engine", "prep.binding"}, func(k string) string { return l10n.T(loc, "common.task."+k) })...)
	return min(bmBadgeMinW(labels...), 168*fontScaleFactor())
}
func sweepStateBadgeMinWidth() float32 {
	return bmBadgeMinW(lbMap([]string{core.SweepStateRunning, core.SweepStateCompleted, core.SweepStateInterrupted, core.SweepStateCancelled, "preparing"}, sweepStateLabelFor)...)
}
