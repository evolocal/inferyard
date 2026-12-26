package pages

import (
	"cmp"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func engineSupportsOptimization(fam string, isRemote bool) bool {
	return len(core.SweepAxesForFamily(fam)) > 0 || (!isRemote && engineSupportsNativeAutoTune(fam))
}

func isStrataTuneActiveState(state string) bool {
	return state == core.StrataTuneStateRunning || state == core.StrataTuneStateBenchmarking
}

func (s *viewState) strataAutoTuneActive() bool {
	if s == nil {
		return false
	}
	if s.strataTune != nil && s.strataTune.job != nil && isStrataTuneActiveState(s.strataTune.job.State) {
		return true
	}
	if s.service != nil {
		if j := s.service.StrataAutoTuneJobState(); j != nil && isStrataTuneActiveState(j.State) {
			return true
		}
	}
	return false
}

func (s *viewState) optimizeWorkspaceActive() bool {
	return s.activeSweepID() != "" || s.strataAutoTuneActive()
}

func (s *viewState) optimizeSweepsForActiveNode() []core.SweepRecord {
	return retainSlice(s.sweeps, func(r core.SweepRecord) bool { return s.sweepOnActiveNode(r) })
}

func (s *viewState) autoSelectOptimizeEngineModel(preferEngine, preferModel string) bool {
	if s == nil {
		return false
	}
	isRemote, changed := s.remoteView(), false
	if preferEngine != "" {
		s.engine, s.skipAutoModelAdopt, changed = preferEngine, false, true
	}
	if preferModel != "" {
		s.model, changed = preferModel, true
	}
	s.reconcileCandidateSelection()
	if s.engine == "" {
		var bestEng string
		bestScore := -1
		for _, e := range orderEnginesWithinTracks(s.activeRegistry().Engines) {
			if !s.isBenchmarkEngineUsable(e.Name) {
				continue
			}
			fam := s.serviceParamsEngineFamily(e.Name)
			compat := keepWhere(s.activeRegistry().Models, func(m core.ModelAsset) bool {
				return m.Available && s.compatibleBenchmarkEngineForView(m, e)
			})
			score := 0
			if len(compat) > 0 {
				score += 10
			}
			if !isRemote && engineSupportsNativeAutoTune(fam) {
				score += 5
			} else if len(core.SweepAxesForFamily(fam)) > 0 {
				score += 3
			}
			if e.IsDefault {
				score++
			}
			if score > bestScore {
				bestScore, bestEng = score, e.Name
			}
		}
		if bestEng != "" {
			s.engine, s.skipAutoModelAdopt, changed = bestEng, false, true
			s.reconcileCandidateSelection()
		}
	}
	if s.engine != "" && s.model == "" {
		if compat := s.compatibleModelsForSelectedEngine(); len(compat) > 0 {
			s.model, changed = compat[0].Name, true
		}
	}
	return changed
}

func (s *viewState) applyOptimizePreferredMode(preferParams bool) {
	l := s.sweepState()
	if preferParams {
		l.mode = sweepModeParams
		return
	}
	fam := s.serviceParamsEngineFamily(s.engine)
	availModels := keepWhere(s.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Available })
	if (!s.remoteView() && engineSupportsNativeAutoTune(fam)) || len(availModels) <= 1 {
		l.mode = sweepModeParams
	}
}

func (s *viewState) openOptimizePage(engineName, modelName string, preferParams bool) {
	s.pendingDestructive = destructiveRequest{}
	s.serviceParams.open, s.standalone.drawerOpen, s.serviceUsage.open = false, false, false
	emitIf(s.sweepResult != nil, func() {
		s.sweepResult.returnToReports, s.sweepResult.returnToOptimize, s.sweepResult.returnReportRef, s.sweepResult.returnReportRun = false, false, "", 0
	})
	s.closeSweep()
	s.detailID, s.benchFlowOpen = "", false
	w := s.ensureAgentBenchWorkspace()
	w.selected, w.sweep, w.typeTab, w.typeTabSeen = false, true, 2, 2
	if !s.remoteView() {
		s.verifyTaskEngines()
	}
	s.autoSelectOptimizeEngineModel(engineName, modelName)
	s.applyOptimizePreferredMode(preferParams)
	if s.strataTune != nil && engineSupportsNativeAutoTune(s.serviceParamsEngineFamily(s.engine)) {
		s.strataTune.useManualSweep = false
	}
	s.navigateTo("optimize", "")
}

func (s *viewState) optimizePageHeader() pageHeaderSpec {
	if s.openedSweepID() != "" {
		return s.sweepResultPageHeader()
	}
	sweeps := s.optimizeSweepsForActiveNode()
	return pageHeaderSpec{
		title:  tr("nav.optimize"),
		badges: pick[func()](s.remoteView(), s.remoteNodeHeaderBadges(s.activeNode()), nil),
		actions: func() {
			emitIf(len(sweeps) > 0, func() {
				headerPlainIconButton(remixicon.History, tr("sweep.page.history_button")).OnClick(s.withNotify(func() {
					s.reportsTab = reportsTabSweeps
					s.navigateTo("reports", "")
				}))
			})
		},
	}
}

func (s *viewState) renderOptimizeMutexBanner() {
	activeSweepID := s.activeSweepID()
	var activeSweep *core.SweepRecord
	if activeSweepID != "" {
		if rec, ok := s.findSweepRecord(activeSweepID); ok {
			activeSweep = &rec
		}
	}
	if activeSweep == nil {
		for _, rec := range s.optimizeSweepsForActiveNode() {
			if rec.State == core.SweepStateRunning {
				cp := rec
				activeSweep = &cp
				activeSweepID = rec.ID
				break
			}
		}
	}
	if activeSweep != nil {
		lp := s.sweepLiveProgressFor(*activeSweep, s.running())
		title := sweepRecordTitleFor(*activeSweep)
		detail := trf("sweep.list.subtitle", "done", lp.CompletedItems, "total", max(1, lp.TotalItems), "elapsed", formatCompactDurationMS(lp.ElapsedMS))
		if lp.ActiveItem != nil {
			stageLbl := sweepStageLabel(lp.ActiveItem.Stage)
			if lp.ActiveItem.TotalCases != nil && *lp.ActiveItem.TotalCases > 0 {
				detail = trf("sweep.live.stage_cases", "stage", stageLbl, "done", lp.ActiveItem.CompletedCases, "total", *lp.ActiveItem.TotalCases)
			} else if stageLbl != "" {
				detail = stageLbl
			}
		}
		msg := trf("sweep.mutex.sweep_running", "title", title)
		if lp.EstimatedRemainingMS != nil {
			msg = trf("sweep.mutex.sweep_running_eta", "title", title, "detail", detail, "eta", formatCompactDurationMS(*lp.EstimatedRemainingMS))
		}
		noticeBanner(noticeBannerOptions{
			Key: "optimize-mutex-banner", Kind: design.StateWarning, Size: bannerCompact, NoTransition: true,
			Message: msg + " · " + tr("sweep.mutex.note"),
			Actions: func() {
				leadingIconButton(design.ButtonSecondary, remixicon.Eye, tr("sweep.mutex.view_running")).
					Key("optimize-mutex-view-btn").
					OnClick(s.withNotify(func() { s.openSweep(activeSweepID) }))
			},
		})
		return
	}

	runningBench := s.running()
	abCur := s.activeAgentBenchCurrent()
	if runningBench == nil && abCur == nil {
		return
	}
	var taskTitle, progText, etaText string
	var onView func()
	if runningBench != nil {
		taskTitle = benchmarkTaskTitle(s.effectiveLiveTask(s.enrichTaskForDisplay(*runningBench)))
		prog := s.activeTaskProgress(*runningBench)
		if prog != nil && prog.Total != nil && *prog.Total > 0 {
			progText = trf("dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total)
		}
		est := core.EstimateRunTiming(*runningBench, prog, time.Now())
		if est.EstimatedRemainingMS != nil {
			etaText = formatCompactDurationMS(*est.EstimatedRemainingMS)
		}
		tid := runningBench.TaskId
		onView = func() {
			s.selected = "benchmarks"
			s.selectTask(tid)
		}
	} else {
		taskTitle = cmp.Or(abCur.model, tr("common.agent_interaction"))
		onView = func() {
			s.selected = "benchmarks"
			s.benchFlowOpen = true
		}
	}
	var msg string
	switch {
	case progText != "" && etaText != "":
		msg = trf("sweep.mutex.benchmark_running_eta", "task", taskTitle, "progress", progText, "eta", etaText)
	case progText != "":
		msg = trf("sweep.mutex.benchmark_running_progress", "task", taskTitle, "progress", progText)
	default:
		msg = trf("sweep.mutex.benchmark_running", "task", taskTitle)
	}
	noticeBanner(noticeBannerOptions{
		Key: "optimize-mutex-banner", Kind: design.StateWarning, Size: bannerCompact, NoTransition: true,
		Message: msg + " · " + tr("sweep.mutex.note"),
		Actions: func() {
			leadingIconButton(design.ButtonSecondary, remixicon.Eye, tr("sweep.mutex.view_running")).
				Key("optimize-mutex-view-btn").
				OnClick(s.withNotify(onView))
		},
	})
}

func (s *viewState) optimizeView() {
	if s.openedSweepID() != "" {
		s.sweepResultView()
		return
	}
	t, isRemote, node := design.TokensOf(), s.remoteView(), s.activeNode()
	w := s.ensureAgentBenchWorkspace()
	w.selected, w.sweep, w.typeTab, w.typeTabSeen = false, true, 2, 2
	if !isRemote {
		s.verifyTaskEngines()
	}
	if s.autoSelectOptimizeEngineModel("", "") {
		s.applyOptimizePreferredMode(false)
	}

	layoutFocusedFlow(func() {
		keyCol("optimize-page-host-"+s.activeNodeID(), t.Space.Rel.Section, func() {
			collapseReveal("optimize-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() {
				s.libraryRemoteOfflineStrip(node)
			})
			s.renderOptimizeMutexBanner()
			secondaryCaption(tr("sweep.page.subtitle")).Style(style.Pretty(true))
			assets := registryTaskAssets(s.activeRegistry())
			if !isRemote && (!assets.engine || !assets.model) {
				emptyGuideCard(emptyGuideOptions{
					Icon:        remixicon.SlidersHorizontal,
					Title:       tr("sweep.page.assets_missing_title"),
					Description: tr("sweep.page.assets_missing_desc"),
					Surface:     emptyCard,
					Action: func() {
						hWrap(t.Space.Rel.Tight, func() {
							leadingIconButton(design.ButtonPrimary, remixicon.Box, tr("sweep.page.open_models")).OnClick(s.withNotify(func() { s.navigateTo("models", "") }))
							leadingIconButton(design.ButtonOutline, remixicon.Cpu, tr("sweep.page.open_engines")).OnClick(s.withNotify(func() { s.navigateTo("engines", "") }))
						})
					},
				})
			} else {
				card := design.ApplyMaterial(ui.Column().Key("optimize-config-card").Style(wFill, style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
				card.Children(func() {
					_ = s.sweepModeSwitchWithParams(func() {
						_, _, _, _ = s.renderCandidateEngineModelPicker()
						s.sweepSelection()
					})
				})
			}
			sweeps := s.optimizeSweepsForActiveNode()
			if len(sweeps) > 0 {
				ordered := slices.Clone(sweeps)
				slices.SortStableFunc(ordered, func(a, b core.SweepRecord) int {
					pri := func(st string) int {
						switch st {
						case core.SweepStateRunning:
							return 0
						case core.SweepStateInterrupted:
							return 1
						default:
							return 2
						}
					}
					if d := pri(a.State) - pri(b.State); d != 0 {
						return d
					}
					return compareDescString(a.UpdatedAt, b.UpdatedAt)
				})
				limit := min(len(ordered), 5)
				section(tr("sweep.page.recent_heading"), func() {
					staggerColumn("optimize-recent-sweeps", t.Space.Rel.Group, func(items *design.StaggerList) {
						for _, rec := range ordered[:limit] {
							r := rec
							items.Item("opt-sweep-"+r.ID, func() { s.renderSweepListRow(r) })
						}
					})
				})
			}
		})
	})
}

func compareDescString(a, b string) int {
	switch {
	case a > b:
		return -1
	case a < b:
		return 1
	default:
		return 0
	}
}
