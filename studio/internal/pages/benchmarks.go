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
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	benchmarksTabTasks, benchmarksTabHistory = 0, 1
)

type (
	bmTask                  = core.RunTask
	bmRun                   = core.RunSummary
	bmErr                   = core.ApiError
	bmSw                    = core.SweepRecord
	bmList                  = design.StaggerList
	bmKind                  = design.StateKind
	historyRunDrawerOpenKey struct{}
)

var (
	historyStatusKinds = map[string]bmKind{"complete": lbSSuc, "completed": lbSSuc, "partial": lbSWarn, "dirty": lbSWarn, "run_incomplete": lbSWarn, "failed": lbSDng, "invalid": lbSDng}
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
			collapseReveal("benchmarks-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
			if isRemote {
				s.benchmarksTasksTabView()
			} else {
				hTab := func() { errorView(s.historyError); errorView(s.sweepsError); s.historyView() }
				vStack(t.Space.Rel.Section, func() {
					s.pageUnderlineTabs(&s.benchmarksTab, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
					emitIf(s.benchmarksTab != benchmarksTabHistory, func() { s.historyFromFlow = false })
					design.TabPanel("benchmarks", s.benchmarksTab, t.Space.Rel.Section, pick(s.benchmarksTab == benchmarksTabHistory, func() { vStack(t.Space.Rel.Tight, hTab) }, s.benchmarksTasksTabView))
				}).Key("benchmarks-tabs")
			}
		}
	}
}
func (s *viewState) benchmarksTasksTabView() {
	t, isRemote, tasks := lbTok(), s.remoteView(), s.activeBenchmarkTasks()
	rel, col, lookup, ren := t.Space.Rel, t.Color, s.buildSweepRunLookup(), s.renderBenchmarkTaskRowWithLookup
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
	swClick, stLbl, stKind, stW, pPad := s.lbN(func() { openedSweep = true; s.openSweepFromHistory(sweepID, false) }), taskLabelFor(design.ContextLocale(), tk), runTaskStateKind(tk), taskStatusBadgeMinWidth(), st.Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX)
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
		if !dot && k == lbSSuc {
			capTxt(lbl, t.Color.Success.Fg, lbTnum, lb1Line, st.MinWidth(stW)).Label(lbl)
			return
		}
		inlineBadge(lbl, k, badgeOptions{Size: design.SizeSM, Style: pick(dot, badgeDot, badgeSoft), Live: dot}).Style(st.MinWidth(stW))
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
func historyStatusKind(s string) bmKind { return cmp.Or(historyStatusKinds[s], lbSNeut) }
func (s *viewState) canResumeHistoryRun(r bmRun) bool {
	return r.BatchId != nil && r.Resumable && !s.denied[r.Path]
}
func historyModel(r bmRun) string {
	return bmTextPtr(r.ModelName, l10n.TR("dashboard.history.model_unrecorded"))
}
func historyBundleDisplay(r bmRun) string             { return bmTextPtr(r.Bundle, "—") }
func (s *viewState) openHistoryRunDetail(path string) { s.historyDetailPath = path }
func historyStarted(r bmRun) string {
	ts := bmTextPtr(r.StartedAt, "")
	return pick(ts != "", formatTimestamp(ts), "—")
}
func (s *viewState) createReportFromPaths(paths []string) {
	if len(paths) > 0 {
		const tid = "create-report-toast"
		loc := design.ContextLocale()
		s.enqueueProgressToast(tid, tr("reports.toast.creating"))
		s.workAs("create-report", func() (string, *bmErr) {
			if rep, e := s.service.CreateManualReport(core.CreateReportRequest{RunPaths: paths}); e != nil {
				fail := l10n.T(loc, "reports.toast.create_failed")
				s.updateView(func() { s.failProgressToast(tid, fail) })
				return "", e
			} else {
				id, ok, vw := rep.ReportId, l10n.T(loc, "common.report_ready"), l10n.T(loc, "common.action.view_report")
				s.updateView(func() { s.lastManualReportID = id; s.resolveProgressToast(tid, ok, vw, func() { s.openReport(id) }) })
				return "", nil
			}
		})
	}
}
func (s *viewState) historyView() {
	layoutDataCanvas(func() {
		t := lbTok()
		runs, flt, lookup := s.historyRuns(), s.historyStatusFilter, s.buildSweepRunLookup()
		querySig := bindSignal(&s.historyQuery, false)
		filterRuns := func(rawQuery string) []bmRun {
			q := lbLow(rawQuery)
			if q == "" && flt == "" {
				return runs
			}
			return retainSlice(runs, func(r bmRun) bool {
				done, sid := bmRunDone(r.Status), lookup.sweepIDForRun(r)
				return !((flt == "complete" && !done) || (flt == "incomplete" && done) || (flt == "resumable" && !s.canResumeHistoryRun(r))) &&
					(q == "" || strings.Contains(strings.ToLower(strings.Join([]string{r.RunId, emptyText(r.ModelName), emptyText(r.Bundle), emptyText(r.Engine), emptyText(r.Backend), core.ComputeBackendLabel(emptyText(r.Backend)), emptyText(r.BatchId), pick(sid != "", "sweep "+l10n.TR("sweep.history.badge")+" "+sid, "")}, " ")), q))
			})
		}
		clearFilters := s.lbN(func() {
			s.historyQuery, s.historyStatusFilter = "", ""
			querySig.Set("")
		})
		newLbl, fltLbl, opts := tr("benchmarks.action.new"), tr("dashboard.history.filter_label"), trNativeOpts(false, "", "dashboard.history.filter.all", "complete", "common.state.complete", "incomplete", "common.state.incomplete", "resumable", "dashboard.history.badge_resumable")
		vStack(t.Space.Rel.Group, func() {
			hWrap(t.Space.Rel.Tight, func() {
				searchW := min(float32(240), max(float32(160), estimatedContentWidth()*0.30))
				searchQueryBox(&s.historyQuery, tr("dashboard.history.search_placeholder"), searchW)
				segmentedControl(fltLbl, &s.historyStatusFilter, opts)
				ui.Spacer()
				refreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(s.lbN(s.refreshAction))
				outlineIconButton(remixicon.Plus, tr("reports.action.create_from_history")).Disabled(len(runs) == 0).OnClick(s.lbN(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false }))
				ui.Dynamic(func() {
					curQ := querySig.Get()
					s.historyQuery = curQ
					activeFilter := curQ != "" || flt != ""
					outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(clearFilters)
				})
			})
			ui.Dynamic(func() {
				curQ := querySig.Get()
				s.historyQuery = curQ
				filtered := filterRuns(curQ)
				ui.Column().Style(wFill, st.MinHeight(240), st.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
					switch {
					case len(runs) == 0:
						emptyAction := pick(!s.environmentMissing() && !s.roundWorkActive(), func() { primaryButton(newLbl).OnClick(s.lbN(s.newBenchmark)) }, (func())(nil))
						emptyState(emptyStateOptions{Icon: remixicon.Inbox, Title: tr("dashboard.history.empty_title"), Description: tr("dashboard.history.empty_desc"), Surface: emptySunken, Action: emptyAction})
					case len(filtered) == 0:
						tableNoMatchEmptyState(clearFilters)
					default:
						c, loc := ui.Current(), design.ContextLocale()
						rem, openedSweep, tblLbl, resLbl := c.Theme().Rem, false, tr("dashboard.history.table_label"), tr("dashboard.history.badge_resumable")
						availW := estimatedContentWidth()
						type histCol struct {
							id  int
							col ui.TableColumn
						}
						var activeCols []histCol
						switch {
						case availW >= 920:
							activeCols = []histCol{
								{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(20)}},
								{1, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)}},
								{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
								{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(10.5), MinWidth: rem(9.5)})},
								{4, numericColumnOf(ui.TableColumn{Title: tr("dashboard.history.col_started"), Width: rem(13.5), MinWidth: rem(12)})},
							}
						case availW >= 720:
							activeCols = []histCol{
								{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(19)}},
								{1, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9), MinWidth: rem(8)}},
								{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
								{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)})},
							}
						case availW >= 550:
							activeCols = []histCol{
								{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(16)}},
								{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
								{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)})},
							}
						default:
							activeCols = []histCol{
								{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(11)}},
								{2, ui.TableColumn{Title: tr("common.status"), Width: rem(9.5), MinWidth: rem(8.5)}},
							}
						}
						cols := make([]ui.TableColumn, len(activeCols))
						for i, ac := range activeCols {
							cols[i] = ac.col
						}
						if s.historyDetailPath != "" {
							s.historyTable.selectedKey = s.historyDetailPath
						}
						selectableTable(&s.historyTable, func(i int) any { return filtered[i].Path }, func(i int) string { return filtered[i].RunId })
						lastIdx := len(activeCols) - 1
						pageTable(&s.historyTable, tblLbl, cols, len(filtered), func(row, col int) {
							r, colID, isLast := filtered[row], activeCols[col].id, col == lastIdx
							switch colID {
							case 0:
								mdl := historyModel(r)
								hCenter(t.Space.Rel.Tight, func() {
									modelIconBox(s.modelIconHint(mdl), 22, t.Radius.XS)
									tipTrunc(lbT(mdl, st.FontWeight(st.Bold), lb1Line, st.Grow(1), lbMin0).TruncateMiddle(), mdl, t.Type.Body, true)
									computeBackendBadge(emptyText(r.Backend))
								}).Style(fillMin0)
							case 1:
								disp := historyBundleDisplay(r)
								el := lbT(disp, lbMin0, lb1Line).TruncateMiddle()
								emitIf(disp != "—", func() { tipTrunc(el, disp, t.Type.Body, false) })
							case 2:
								lbRow(func() {
									stLbl := stateLabelFor(loc, r.Status)
									if bmRunDone(r.Status) {
										capTxt(stLbl, t.Color.Success.Fg, lb1Line).Label(stLbl)
									} else {
										smBadge(stLbl, historyStatusKind(r.Status), badgeSoft)
									}
									sid := lookup.sweepIDForRun(r)
									swClick := s.lbN(func() { openedSweep = true; s.openSweepFromHistory(sid, true) })
									emitIf(sid != "", func() { sweepHistoryBadge("history-sweep-"+r.Path, swClick) })
									emitIf(s.canResumeHistoryRun(r), func() { lbSoft(resLbl, lbSWarn) })
									emitIf(isLast, func() { ui.Spacer(); svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary) })
								}, fillMin0, st.Align(st.Center), st.Gap(t.Space.Rel.Atomic), st.Overflow(st.ClipX))
							case 3:
								sc := runScore(r)
								if isLast {
									lbRow(func() {
										tipTrunc(lbT(sc, lbTnum, st.Shrink(1), lbMin0, lb1Line), sc, t.Type.Body, false)
										svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary)
									}, fillMin0, st.Align(st.Center), st.Justify(st.End), st.Gap(t.Space.Rel.Atomic))
								} else {
									tipTrunc(lbT(sc, lbTnum, lbMin0, lb1Line), sc, t.Type.Body, false)
								}
							case 4:
								fullTS, tsRow := historyStarted(r), ui.Row().Style(fillMin0, st.Align(st.Center), st.Justify(st.End), st.Gap(t.Space.Rel.Atomic))
								shown := compactTimestamp(fullTS, t.Type.Caption, max(60, containerWidth(tsRow, rem(12.5))-14-t.Space.Rel.Atomic))
								tsRow.Children(func() {
									el := capTxt(shown, t.Color.FgSecondary, lbTnum, st.Shrink(1), lbMin0, lb1Line)
									emitIf(fullTS != "—", func() { design.TooltipIfTruncated(el, shown, fullTS, t.Type.Caption, false) })
									svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary)
								})
							}
						}).Key("history-table").Style(st.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9))).Label(tblLbl)
						if idx := selectedRow(&s.historyTable, len(filtered)); !openedSweep && !s.benchmarksOwnsOpenedSweep() && (s.historyTable.clicked || s.historyTable.submitted) && idx >= 0 {
							s.openHistoryRunDetail(filtered[idx].Path)
						}
					}
					boxOf(func() {
						emitIf(len(runs) > 0 && len(filtered) > 0, func() {
							capTxt(pick(len(filtered) != len(runs), trf("common.table.filtered_count", "filtered", len(filtered), "total", len(runs)), trf("common.table.total_count", "count", len(runs))), t.Color.FgSecondary, st.FontFeatures("tnum"))
						})
					}, wFill, st.MinHeight(captionLineHeight()))
				})
			})
		})
		s.renderHistoryMetadataFooter()
	})
}
func (s *viewState) historyRunDrawer() {
	if idx := pick(s.historyDetailPath == "", -1, lbIdx(s.historyRuns(), func(r bmRun) bool { return r.Path == s.historyDetailPath })); idx < 0 {
		s.historyDetailPath = ""
	} else {
		run, open := s.historyRuns()[idx], pageWindowState(historyRunDrawerOpenKey{}, func() bool { return true })
		emitIf(open == nil, func() { open = new(bool) })
		*open = true
		tp, sweepID, sweepAmbig := cleanMatchPath(run.Path), "", false
		sweepID, sweepAmbig = s.sweepAttributionForRun(run)
		footer := func() {
			ri := lbIdx(s.reports, func(rep core.ReportSummary) bool {
				return !rep.Unreadable && ((run.RunId != "" && slices.Contains(rep.RunIds, run.RunId)) || (tp != "" && lbAny(rep.RunPaths, func(rp *string) bool { return cleanMatchPath(emptyText(rp)) == tp })))
			})
			hasR, repID := ri >= 0, ""
			emitIf(hasR, func() { repID = s.reports[ri].ReportId })
			act := pick(hasR, func() { s.openReport(repID) }, func() { s.createReportFromPaths([]string{run.Path}) })
			leadingIconButton(lbBPrim, pick(hasR, remixicon.Eye, remixicon.FileText), tr(pick(hasR, "common.action.view_report", "reports.dialog.create"))).Disabled(!hasR && (s.busy || s.actionBusy("create-report"))).OnClick(s.lbN(func() { s.historyDetailPath = ""; act() }))
		}
		headerTools := func() {
			loc, tools, tips := design.ContextLocale(), []moreMenuItem(nil), []string(nil)
			add := func(ic func() *ui.SVG, lbl, tip string, dis bool, click func()) {
				tools, tips = append(tools, moreMenuItem{Label: lbl, Icon: ic, Disabled: dis, OnClick: click}), append(tips, cmp.Or(tip, lbl))
			}
			if !s.remoteView() && lbTrim(run.Path) != "" {
				add(remixicon.FolderOpen, tr("models.card.open_dir_action"), "", false, func() {
					err := openLogPathFunc(run.Path)
					emitIf(err != nil, func() {
						s.failure, s.failurePage = &bmErr{Code: "io_error", Message: l10n.TR("err.io_error"), Details: map[string]any{"detail": err.Error()}}, s.selected
					})
				})
			}
			if canRes := s.canResumeHistoryRun(run); canRes || (run.BatchId != nil && !bmRunDone(run.Status)) {
				add(remixicon.Play, tr("dashboard.history.resume_button"), pick(canRes, "", tr("dashboard.history.not_resumable")), !canRes || s.busy, pick(canRes, func() {
					s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &run, false, "", ""
				}, (func())(nil)))
			}
			blk := pick(s.environmentMissing(), l10n.T(loc, "shell.nav.new_task_hint.env_missing"), pick(s.roundWorkActive(), l10n.T(loc, "shell.nav.new_task_hint.round_active"), ""))
			add(remixicon.RotateCw, tr("dashboard.history.rerun_same"), blk, blk != "", func() {
				s.historyDetailPath = ""
				eng, mod := s.resolveHistoryRerunSelection(run)
				wantB := bmTextPtr(run.Bundle, "")
				s.newBenchmarkWithSelection(eng, mod)
				emitIf(wantB != "" && s.progress != nil && lbAny(s.progress.Bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == wantB }), func() { s.selectedBundles = map[string]bool{wantB: true} })
			})
			if ti := lbIdx(s.tasks, func(tk bmTask) bool { return tp != "" && cleanMatchPath(emptyText(tk.RunPath)) == tp }); ti >= 0 {
				tid := s.tasks[ti].TaskId
				add(remixicon.Info, tr("dashboard.history.live_detail"), "", false, func() { s.historyDetailPath, s.selected = "", "benchmarks"; s.selectTask(tid) })
			}
			if sweepID != "" {
				add(remixicon.SlidersHorizontal, tr("sweep.history.open_batch"), "", false, func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) })
			}
			inlineN := pick(len(tools) <= 3, len(tools), 2)
			for i, t := range tools[:inlineN] {
				tip, disFn, clk := tips[i], func() ui.Element { return outlineIconButton(t.Icon, "").Label(t.Label).Disabled(true) }, s.lbN(func() { emitIf(t.OnClick != nil, t.OnClick) })
				lbDo(t.Disabled, func() { iconButtonWithTooltip(tip, disFn) }, func() { outlineIconButton(t.Icon, tip).Label(t.Label).OnClick(clk) })
			}
			emitIf(inlineN < len(tools), func() { moreMenuButton(moreMenuOptions{ID: "history-drawer-more-" + run.Path, Items: tools[inlineN:]}) })
		}
		drawer(open, drawerOptions{Label: tr("shell.page.run_detail"), Title: historyModel(run), ID: run.RunId, CopyableID: true, ScrollKey: "history-drawer-scroll-" + run.Path, Width: currentTheme().Space(138), GuardClose: true, OnCloseAttempt: s.lbN(func() { s.historyDetailPath = "" }), HeaderTools: headerTools, Footer: footer}, func(panel ui.Element) {
			panel.Key("history-run-drawer")
			t, loc, stacked := lbTok(), design.ContextLocale(), contentColumns(180, 2) == 1
			sealedLbl, openSw := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed")), s.lbN(func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) })
			hWrapCenter(t.Space.Rel.Atomic, func() {
				stLbl := stateLabelFor(loc, run.Status)
				if bmRunDone(run.Status) {
					capTxt(stLbl, t.Color.Success.Fg, lb1Line).Label(stLbl)
				} else {
					smBadge(stLbl, historyStatusKind(run.Status), badgeSoft)
				}
				lbSoft(sealedLbl, pick(run.Sealed, lbSInfo, lbSWarn))
				emitIf(sweepID != "", func() { sweepHistoryBadge("history-drawer-sweep-"+run.Path, openSw) })
			})
			well := pick(stacked, func() ui.Element { return ui.Column().Style(fillMin0, st.Gap(t.Space.Rel.Group)) }, func() ui.Element { return ui.Row().Style(fillMin0, st.Align(st.Stretch), st.Gap(t.Space.Rel.Group)) })()
			well.Children(func() {
				for _, m := range [2][2]string{{tr("common.metric.score"), runScore(run)}, {tr("common.duration"), runDuration(run)}} {
					lbCol(func() {
						tipTrunc(capTxt(m[0], t.Color.FgTertiary, lbMin0, lb1Line), m[0], t.Type.Caption, false)
						tipTrunc(lbT(m[1], st.FontWeight(st.Bold), st.FontSize(t.Type.Metric), lbTnum, st.TextColor(pick(m[1] == "—", t.Color.FgTertiary, t.Color.FgPrimary)), lbMin0, lb1Line).Selectable(), m[1], t.Type.Metric, true)
					}, lbMin0, st.Gap(t.Space.Rel.Atomic), st.Padding(t.Space.Inset.NestedY, 0), pick(stacked, lbFill, st.Of(st.Grow(1), st.Basis(0))))
				}
			})
			s.renderRunCommunityShare(well, run)
			comp, engLbl, fin, sr, modeVal, modeTip := bmTextPtr(run.Completeness, ""), bmTextPtr(run.Engine, ""), bmTextPtr(run.FinishedAt, ""), bmTextPtr(run.StopReason, ""), tr("dashboard.history.mode_standalone"), ""
			if sweepID != "" {
				modeVal, modeTip = trf("sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1)), sweepID
			} else if bi := lbIdx(s.history.Batches, func(b core.BatchSummary) bool { return lbAny(b.Runs, func(r bmRun) bool { return r.Path == run.Path }) }); bi >= 0 {
				modeVal = trf("dashboard.history.batch_header", "id", s.history.Batches[bi].BatchId, "status", aggregateStatus(s.history.Batches[bi].Runs))
			} else if lbPtr(run.BatchId) != "" {
				modeVal = *run.BatchId
			} else if sweepAmbig || s.sweepsError != nil || s.sweepsPartial {
				modeVal = tr(pick(sweepAmbig, "sweep.history.mode_ambiguous", "sweep.history.mode_unknown"))
			}
			modeNode := func() {
				design.TooltipIfTruncated(bodyTxt(modeVal, t.Color.FgPrimary, st.FontWeight(500), lbMin0).Selectable(), modeVal, modeTip, t.Type.Body, false)
			}
			items := []factGridItem{{Label: tr("common.task_set"), Value: historyBundleDisplay(run)}, {Label: tr("common.engine"), Value: cmp.Or(engLbl, "—"), Subtext: core.ComputeBackendLabel(emptyText(run.Backend)), Leading: pick(engLbl != "", func() { renderBrandEngineIcon(s.engineIconHint(engLbl), 14, t.Color.FgSecondary) }, (func())(nil))}, {Label: tr("dashboard.history.mode_label"), Value: modeVal, ValueNode: pick(modeTip != "", modeNode, (func())(nil))}, {Label: tr("dashboard.history.evidence_label"), Value: sealedLbl + pick(comp != "" && comp != run.Status, " · "+stateLabelFor(loc, comp), "")}, {Label: tr("dashboard.history.col_started"), Value: historyStarted(run), Monospace: true}}
			items = lbPush(lbPush(items, fin != "", factGridItem{Label: tr("dashboard.history.col_finished"), Value: formatTimestamp(fin), Monospace: true}), sr != "", factGridItem{Label: tr("common.stop_reason"), Value: stopReasonLabelFor(sr)})
			factGrid(append(items, factGridItem{Label: tr("dashboard.history.run_path_label"), Value: run.Path, FullWidth: true, SingleLine: true, Copyable: true}), factGridOptions{MaxCols: 3, MinColWidth: 140})
		})
	}
}
