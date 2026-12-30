package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
)

var canonicalPageMap = map[string]string{
	"overview": "overview", "chat": "chat", "services": "services", "models": "models", "engines": "engines",
	"benchmarks": "benchmarks", "optimize": "optimize", "reports": "reports", "leaderboard": "leaderboard", "space": "space", "settings": "settings",
	"me": "space", "dashboard": "benchmarks", "library": "models", "downloads": "models",
}

func canonicalPageID(page string) string {
	return cmp.Or(canonicalPageMap[strings.TrimPrefix(strings.TrimSpace(page), "/")], "overview")
}

type reactiveSectionKey struct {
	rev, hubRev, streamTick, delayedTick uint64
	leftExpanded, isMobile, paneDocked   bool
	paneWidth, pageWidth                 float32
	theme                                *ui.Theme
	prefs                                ui.Preferences
	size                                 ui.Size
}
type reactiveSectionOpts struct{ trackStreams, trackSidebar bool }

func (s *viewState) reactiveSection(fn func()) func() {
	return s.reactiveSectionWith(reactiveSectionOpts{trackStreams: true}, fn)
}
func (s *viewState) reactiveSectionWith(opts reactiveSectionOpts, fn func()) func() {
	return func() {
		c, hub, delayedTick := safeCurrentContext(), activeWindowHub(), design.DelayedTick()
		emitIf(hub != nil, func() { hub.hasSection = true; hub.installPressGuard(c); s.attachWindowHub(hub) })
		var lastKey reactiveSectionKey
		hasLast := false
		ui.DynamicOn(func() reactiveSectionKey {
			k := reactiveSectionKey{rev: s.revSig().Get()}
			emitIf(opts.trackStreams, func() { k.streamTick = s.streams.Tick().Get() })
			emitIf(opts.trackSidebar && s.shell != nil, func() {
				k.leftExpanded = s.shell.LeftExpanded()
				k.isMobile = s.shell.IsMobile()
				k.paneDocked = s.shell.SecondPaneDocked()
				k.pageWidth = s.shell.PageWidth()
				if k.paneDocked {
					k.paneWidth = s.shell.SecondPaneWidth()
				}
			})
			emitIf(hub != nil, func() { k.hubRev = hub.rev.Get() })
			emitIf(delayedTick != nil, func() { k.delayedTick = delayedTick.Get() })
			emitIf(c != nil, func() { k.theme, k.prefs, k.size = c.Theme(), c.Preferences(), c.Size().Get() })
			if hasLast && hub.deferIfPressHeld() {
				return lastKey
			}
			lastKey, hasLast = k, true
			return k
		}, func(_ reactiveSectionKey) { defer s.bindFrameViewState()(); fn() })
	}
}
func (s *viewState) pageScroll() *ui.ScrollState {
	key := canonicalPageID(s.selected)
	switch key {
	case "services":
		emitIf(s.servicesTab == servicesTabClients, func() { key = "services/clients" })
	case "models":
		key = pick(s.modelsTab == modelsTabInstalled, "models/installed", pick(s.modelsTab == modelsTabDownloadable, "models/downloadable", key))
	case "benchmarks":
		key = pick(s.detailID != "", "detail", pick(s.benchmarksTab == benchmarksTabHistory, "benchmarks/history", key))
	case "reports":
		switch {
		case s.nodes.compareOpen:
			key = "reports/compare"
		case s.openedReport != nil:
			key = "report/" + s.openedReport.reference
		case s.agentBench != nil && s.agentBench.opened != nil:
			key = "reports/agent-detail"
		case s.reportsTab == reportsTabAgentBench:
			key = "reports/agent"
		case s.reportsTab == reportsTabSweeps:
			key = "reports/sweeps"
		}
	case "leaderboard":
		key = s.leaderboardScrollKey()
	case "space":
		key = s.spaceScrollKey()
	case "settings":
		if sub := map[int]string{
			settingsTabNetwork:   "settings/network",
			settingsTabDesktop:   "settings/desktop",
			settingsTabWorkspace: "settings/workspace",
			settingsTabAbout:     "settings/about",
		}[s.settingsTab]; sub != "" {
			key = sub
		}
	}
	return s.touchPageScroll(key)
}
func (s *viewState) openLocalEngineWizard(family string) {
	s.wizardOpenRequested, s.wizardPresetFamily = true, family
	s.navigateTo("engines", "")
	s.pageScroll().ScrollTo(0, 0)
}
func (s *viewState) contentView() { s.renderContentView(true) }
func (s *viewState) renderContentView(withRecede bool) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	if areaW := s.shellContentAreaWidth(); areaW > 0 {
		setContentWidthHint(max(float32(280), areaW-t.Space.Inset.Page*2))
	}
	page := canonicalPageID(s.selected)
	emitIf(page == "chat" && s.loaded && !s.chatNavVisible(), func() { s.selected, page = "services", "services" })
	emitIf(page != "reports" && s.openedReport != nil && s.openedReport.svgStage != nil, func() { s.openedReport.releaseSVGStage() })
	emitIf(page != "leaderboard" && s.community.leaderboard.lightboxStage != nil, s.releasePelicanSVGStage)
	s.consumeFeedback()
	s.dropStaleStopPrompt()
	s.clearPromptOnNavigation()
	topPad := pick(s.shell != nil, float32(0), sidebar.HeaderHeight())
	root := ui.Column().Lang(uiLang()).Style(growMin0, wFill, style.Height(style.Fill), style.Padding(topPad, 0, 0, 0))
	order := pick(page == "overview", 0, pick(page == "chat", 1, len(navigation)+1))
	if order > 1 {
		if idx := slices.IndexFunc(navigation, func(n navItem) bool { return n.id == page }); idx >= 0 {
			order = idx + 1
		}
	}
	swap := design.BeginViewSwapKeyed("pages.content", page, order, false)
	root.Children(func() {
		if page == "chat" && s.loaded {
			stage := ui.Column().Key("chat").Style(style.Grow(1), style.MinHeight(0), wFill)
			swap.Enter(stage)
			stage.Children(s.chatView)
			return
		}
		renderPageScrollOverlay(page, s.pageScroll(), swap, func() {
			ui.Column().Style(style.Gap(t.Space.Rel.Section)).Children(func() {
				s.feedback()
				pageBodyHost := ui.Column().Key("page-body-"+page).Style(fillMin0, style.Gap(t.Space.Rel.Section), siblingPositionTransition())
				loading := !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports"))
				hasFailure := loading && (s.failure != nil || s.showsRefreshFailure())
				showSkeleton := delayedVisible(pageBodyHost, "page-load", loading && !hasFailure)
				pageBodyHost.Children(func() {
					if loading || showSkeleton {
						keyCol("page-loading", t.Space.Rel.Section, func() {
							if hasFailure {
								button(tr("shell.loading.retry_page")).Style(style.AlignSelf(style.Start)).OnClick(s.withNotify(s.refreshAction))
							} else if showSkeleton {
								pageLoadingSkeletonFor(canonicalPageID(s.selected))
							}
						}, style.MinHeight(360), sizeHeightTransition())
						return
					}
					if page == "benchmarks" {
						ui.Column().Style(wFill, style.Gap(t.Space.Rel.Section)).Children(func() {
							detail := design.BeginViewSwapKeyed("pages.benchmarks.detail", s.detailID, pick(s.detailID != "", 1, 0), true)
							view := ui.Column().Key("benchmarks-view-"+s.detailID).Style(wFill, style.Gap(t.Space.Rel.Section))
							detail.Enter(view)
							view.Children(pick(s.detailID != "", s.detailView, s.benchmarksView))
						})
						return
					}
					pageViews := map[string]func(){
						"services": s.servicesView, "models": s.modelsPageView, "engines": s.enginesPageView,
						"optimize": s.optimizeView, "reports": s.reportsView, "leaderboard": s.leaderboardView, "space": s.spaceView, "settings": s.settingsView,
					}
					if fn := pageViews[page]; fn != nil {
						fn()
					} else {
						s.overviewView()
					}
				})
			})
		})
	})
	q, activeQ := s.queueActivity(), s.activeQueueActivity()
	s.destructiveDialogModal(destructiveOption{
		kind: destructiveStopEngine, id: "header", label: tr("shell.header.stop_engine.label"), confirmLabel: tr("shell.header.stop_engine.confirm"),
		prompt: tr("common.confirm.stop_engine.prompt"), disabled: !s.stopEnabled(true, q.active()),
	}, s.stopEngine)
	if destructiveKind(s.pendingDestructive.kind) == destructiveStopService {
		targetID := s.pendingDestructive.id
		if svc, ok := s.findManagedServiceByID(targetID); ok {
			svcID := svc.ServiceID
			s.destructiveDialogModal(destructiveOption{
				kind: destructiveStopService, id: targetID, label: tr("common.confirm.stop_engine.label"),
				confirmLabel: tr("services.card.stop_confirm_action"), prompt: trf("services.card.stop_confirm_prompt", "model", s.serviceModelTitle(svc)),
				disabled: !s.serviceStopEnabled(svc, activeQ.active()),
			}, func() { s.stopManagedServiceByID(svcID) })
		}
	}
	for _, fn := range []func(){
		s.resumeDialog, s.settingsDiscardDialog, s.cleanWorkspaceArtifactsDialog, s.standaloneDialogs,
		s.serviceDrawersAndDialogs, func() { emitIf(page == "chat", s.renderChatDrawers) }, s.shareCardDialog,
		s.updateDialog, s.modelDownloadConfirmDialog, s.localModelDirDialog, s.nodesDialogs, s.renderFeedbackDialog, s.renderModelSecurityModal,
		s.renderPelicanLightboxDialog, s.renderSpaceConfirmDialogs, s.renderImageLightboxDialog, s.studioNotifications, studioToasts,
	} {
		fn()
	}
	emitIf(withRecede, func() { design.ApplyRecede(root) })
	s.streams.FlushFrame()
}
func (s *viewState) activeBackAction() (string, func()) {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		return "", nil
	}
	switch page {
	case "benchmarks":
		if s.detailID != "" {
			return tr("detail.back_dashboard"), func() { s.detailID, s.detailCaseID = "", "" }
		}
		if s.benchmarksOwnsOpenedSweep() {
			return s.openedSweepBackAction("benchmarks.action.back_list")
		}
		if (!s.remoteView() && s.environmentMissing()) || s.newTaskPending {
			return "", nil
		}
		if s.benchFlowOpen {
			return tr("benchmarks.action.back_list"), func() { s.benchFlowOpen, s.historyFromFlow = false, false }
		}
		if s.benchmarksTab == benchmarksTabHistory {
			if s.historyFromFlow {
				return tr("onboarding.guide.back_dashboard"), func() { s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = false, true, benchmarksTabTasks }
			}
			return tr("benchmarks.action.back_list"), func() { s.benchmarksTab = benchmarksTabTasks }
		}
	case "optimize":
		if s.openedSweepID() != "" {
			return s.openedSweepBackAction("reports.sweeps.back")
		}
	case "reports":
		if s.nodes.compareOpen {
			return tr("reports.detail.back"), func() { s.nodes.compareOpen = false }
		}
		if s.agentBench != nil && s.agentBench.opened != nil {
			retBench := s.agentBench.returnToBenchmarks
			return tr(pick(retBench, "benchmarks.action.back_list", "agent_bench.action.back_history")), func() {
				s.agentBench.opened, s.agentBench.readError, s.agentBench.readErr, s.agentBench.reading, s.agentBench.returnToBenchmarks = nil, "", nil, false, false
				if retBench {
					s.selected = "benchmarks"
				} else {
					s.reportsTab = reportsTabAgentBench
				}
			}
		}
		if s.openedReport != nil {
			if returnSweep := s.reportReturnSweepID; returnSweep != "" {
				return tr("sweep.action.back_result"), func() { s.reportReturnSweepID = ""; s.closeOpenedReport(); s.openSweepInOptimize(returnSweep) }
			}
			return tr("reports.detail.back"), func() { s.closeOpenedReport(); s.reportsTab = reportsTabList }
		}
	case "models":
		return s.modelsBackAction()
	case "leaderboard", "space":
		return s.publicUserBackAction(page)
	}
	return "", nil
}
