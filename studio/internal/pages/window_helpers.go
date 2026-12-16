package pages

import (
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/shells/sidebar"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func frameViewOwnerSlot(c *ui.Context) **viewState {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "pages.frame_view_owner", func() *viewState { return nil })
}

func activeFrameViewState(c *ui.Context) *viewState {
	if slot := frameViewOwnerSlot(c); slot != nil {
		return *slot
	}
	return nil
}

func (s *viewState) bindFrameViewState(c *ui.Context) func() {
	slot := frameViewOwnerSlot(c)
	if slot == nil {
		return func() {}
	}
	prev := *slot
	*slot = s
	return func() {
		*slot = prev
	}
}

func (s *viewState) loadingView(c *ui.Context, hasFailure, showSkeleton bool) {
	host := ui.Column(c.Key("page-loading")).FillWidth().MinHeight(360).Gap(tokens(c).Space.Rel.Section).Transition(sizeHeightTransition(c))
	if hasFailure {
		host.Children(func() {
			button(c, tr(c, "shell.loading.retry_page")).AlignSelf(ui.Start).OnClick(s.refreshAction)
		})
		return
	}
	host.Children(func() {
		if showSkeleton {
			pageLoadingSkeletonFor(c, canonicalPageID(s.selected))
		}
	})
}

func (s *viewState) refreshAction() {
	if !s.busy {
		go s.refresh(true)
	}
}

func validatedPathField(c *ui.Context, s *viewState, label, description, errMsg string, value *string, spec browseSpec, onSubmit func()) ui.Element {
	return validatedField(c, validatedFieldOptions{
		Label: label, Description: description, Error: errMsg,
		Input: func() {
			hRow(c, tokens(c).Space.Rel.Tight, func() {
				if el := studioTextBox(c, value).Grow(1).MinWidth(0); onSubmit != nil && el.Submitted() {
					onSubmit()
				}
				button(c, tr(c, "browse.button")).Shrink(0).Label(trf(c, "browse.button_label", "label", label)).
					Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(value, spec) })
			})
		},
	})
}

func field(c *ui.Context, label string, value *string) ui.Element {
	return fieldWithSubmit(c, label, value, nil)
}

func fieldWithSubmit(c *ui.Context, label string, value *string, onSubmit func()) ui.Element {
	return ui.Field(c, label, func() {
		if el := studioTextBox(c, value); onSubmit != nil && el.Submitted() {
			onSubmit()
		}
	})
}

func text(p *string) string {
	if p == nil || *p == "" {
		return l10n.TR("common.missing")
	}
	return *p
}

func emptyText(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func terminal(state string) bool { return state == "done" || state == "failed" || state == "cancelled" }

func (s *viewState) modelsScrollKey() string {
	switch s.modelsTab {
	case modelsTabInstalled:
		return "models/installed"
	case modelsTabDownloadable:
		return "models/downloadable"
	default:
		return "models"
	}
}

func (s *viewState) reportsScrollKey() string {
	switch {
	case s.nodes.compareOpen:
		return "reports/compare"
	case s.openedReport != nil:
		return "report/" + s.openedReport.reference
	case s.speed != nil && s.speed.opened != nil:
		return "reports/speed-detail"
	case s.reportsTab == reportsTabSpeed:
		return "reports/speed"
	case s.reportsTab == reportsTabSweeps:
		return "reports/sweeps"
	default:
		return "reports"
	}
}

func (s *viewState) pageScroll() *ui.ScrollState {
	if s.scrolls == nil {
		s.scrolls = map[string]*ui.ScrollState{}
	}
	key := canonicalPageID(s.selected)
	switch key {
	case "models":
		key = s.modelsScrollKey()
	case "benchmarks":
		if s.detailID != "" {
			key = "detail"
		} else if s.benchmarksTab == benchmarksTabHistory {
			key = "benchmarks/history"
		}
	case "reports":
		key = s.reportsScrollKey()
	case "leaderboard":
		key = s.leaderboardScrollKey()
	case "space":
		key = s.spaceScrollKey()
	case "settings":
		if s.settingsTab == settingsTabAbout {
			key = "settings/about"
		}
	}
	if s.scrolls[key] == nil {
		s.scrolls[key] = &ui.ScrollState{}
	}
	return s.scrolls[key]
}

func (s *viewState) shouldVerifyEngines(full, visible bool, now time.Time) bool {
	if !visible || (!full && !s.lastEngineVerification.IsZero() && now.Sub(s.lastEngineVerification) < 5*time.Second) {
		return false
	}
	s.lastEngineVerification = now
	return true
}

func (s *viewState) openLocalEngineWizard(family string) {
	s.wizardOpenRequested, s.wizardPresetFamily = true, family
	s.navigateTo("engines", "")
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}

func (s *viewState) shellSidebarWidth() float32 {
	if s.shell == nil {
		return 232
	}
	if !s.shell.LeftExpanded() {
		return 0
	}
	if lw := s.shell.LeftWidth(); lw > 0 {
		return lw
	}
	return 232
}

func (s *viewState) shellContentAreaWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	if winW <= 0 {
		return 520
	}
	return max(float32(280), winW-s.shellSidebarWidth())
}

func (s *viewState) contentView(c *ui.Context) {
	defer s.bindFrameViewState(c)()
	if areaW := s.shellContentAreaWidth(c); areaW > 0 {
		setContentWidthHint(c, max(float32(280), areaW-tokens(c).Space.Inset.Page*2))
	}
	page := canonicalPageID(s.selected)
	if page == "chat" && s.loaded && !s.hasRunningChatTargets() {
		s.selected, page = "services", "services"
	}
	if page != "reports" && s.openedReport != nil && s.openedReport.svgStage != nil {
		s.openedReport.releaseSVGStage()
	}
	if page != "leaderboard" && s.community.leaderboard.lightboxStage != nil {
		s.releasePelicanSVGStage()
	}
	s.consumeFeedback(c)
	s.dropStaleStopPrompt()
	s.clearPromptOnNavigation()
	root := ui.Column(c).Lang(uiLang(c)).Grow(1).MinWidth(0).Fill().Padding(sidebar.HeaderHeight(c), 0, 0, 0)
	swap := beginViewSwap(c, root, page, pageOrder(page), false)
	root.Children(func() {
		s.renderContentPageContainer(c, page, swap)
	})
	s.renderContentOverlays(c, page)
	applyRecede(c, root)
	s.streams.FlushFrame(c)
}

func (s *viewState) renderContentPageContainer(c *ui.Context, page string, swap viewSwap) {
	if page == "chat" && s.loaded {
		stage := ui.Column(c.Key("chat")).Grow(1).MinHeight(0).FillWidth()
		swap.Enter(c, stage)
		stage.Children(func() { s.chatView(c) })
		return
	}
	t := tokens(c)
	scroll := ui.Scroll(c.Key(page)).Grow(1).TrackScroll(s.pageScroll()).Padding(t.Space.Inset.NestedY, t.Space.Inset.Page, t.Space.Inset.Page, t.Space.Inset.Page)
	swap.Enter(c, scroll)
	scroll.Children(func() {
		ui.Column(c).Gap(t.Space.Rel.Section).Children(func() {
			s.feedback(c)
			pageBodyHost := ui.Column(c.Key("page-body-" + page)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Section).
				Transition(siblingPositionTransition(c))
			loading := !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports"))
			hasFailure := loading && (s.failure != nil || s.showsRefreshFailure())
			showSkeleton := delayedVisible(c, pageBodyHost, "page-load", loading && !hasFailure)
			pageBodyHost.Children(func() {
				if loading || showSkeleton {
					s.loadingView(c, hasFailure, showSkeleton)
					return
				}
				s.renderScrolledPageBody(c, page)
			})
		})
	})
}

func (s *viewState) renderScrolledPageBody(c *ui.Context, page string) {
	t := tokens(c)
	switch page {
	case "services":
		s.servicesView(c)
	case "models":
		s.modelsPageView(c)
	case "engines":
		s.enginesPageView(c)
	case "benchmarks":
		host := ui.Column(c).FillWidth().Gap(t.Space.Rel.Section)
		detail := beginViewSwap(c, host, s.detailID, pick(s.detailID != "", 1, 0), true)
		host.Children(func() {
			view := ui.Column(c.Key("benchmarks-view-" + s.detailID)).FillWidth().Gap(t.Space.Rel.Section)
			detail.Enter(c, view)
			view.Children(func() {
				if s.detailID != "" {
					s.detailView(c)
				} else {
					s.benchmarksView(c)
				}
			})
		})
	case "reports":
		s.reportsView(c)
	case "leaderboard":
		s.leaderboardView(c)
	case "space":
		s.spaceView(c)
	case "settings":
		s.settingsView(c)
	default:
		s.overviewView(c)
	}
}

func (s *viewState) renderContentOverlays(c *ui.Context, page string) {
	q, activeQ := s.queueActivity(), s.activeQueueActivity()
	if s.destructiveDialogModal(c, destructiveOption{
		kind: destructiveStopEngine, id: "header", label: tr(c, "shell.header.stop_engine.label"), confirmLabel: tr(c, "shell.header.stop_engine.confirm"),
		prompt: tr(c, "common.confirm.stop_engine.prompt"), disabled: !s.stopEnabled(true, q.active()),
	}) {
		s.stopEngine()
	}
	if destructiveKind(s.pendingDestructive.kind) == destructiveStopService {
		targetID := s.pendingDestructive.id
		if svc, ok := s.findManagedServiceByID(targetID); ok && s.destructiveDialogModal(c, destructiveOption{
			kind: destructiveStopService, id: targetID, label: tr(c, "common.confirm.stop_engine.label"),
			confirmLabel: tr(c, "services.card.stop_confirm_action"),
			prompt:       trf(c, "services.card.stop_confirm_prompt", "model", s.serviceModelTitle(c, svc)),
			disabled:     !s.serviceStopEnabled(svc, activeQ.active()),
		}) {
			s.stopManagedServiceByID(svc.ServiceID)
		}
	}
	s.resumeDialog(c)
	s.settingsDiscardDialog(c)
	s.cleanWorkspaceArtifactsDialog(c)
	s.standaloneDialogs(c)
	s.serviceDrawersAndDialogs(c)
	if page == "chat" {
		s.renderChatDrawers(c)
	}
	s.shareCardDialog(c)
	s.updateDialog(c)
	s.modelDownloadConfirmDialog(c)
	s.nodesDialogs(c)
	s.renderFeedbackDialog(c)
	s.renderPelicanLightboxDialog(c)
	s.renderSpaceConfirmDialogs(c)
	s.studioNotifications(c)
	studioToasts(c)
}

func pageOrder(page string) int {
	switch page {
	case "overview":
		return 0
	case "chat":
		return 1
	}
	if idx := slices.IndexFunc(navigation, func(n navItem) bool { return n.id == page }); idx >= 0 {
		return idx + 1
	}
	return len(navigation) + 1
}

type WindowHooks struct {
	BindTray         func(win *mygo.Window) func(bool) error
	MinimizeToTray   func() error
	RestoreFromTray  func()
	OnLocaleChanged  func(locale string)
	BindTrayControls func(navigate func(page string), requestQuit func())
}

func (s *viewState) bindWindowHooks(w *mygo.Window, hooks []WindowHooks, initialMinimizeToTray bool) func() {
	var (
		localeHook func(string)
		bindTray   func(*mygo.Window) func(bool) error
	)
	if len(hooks) > 0 {
		h := hooks[0]
		s.minimizeToTrayNow, s.restoreFromTray, localeHook, bindTray = h.MinimizeToTray, h.RestoreFromTray, h.OnLocaleChanged, h.BindTray
		if h.BindTrayControls != nil {
			h.BindTrayControls(s.navigateFromTray, s.requestTrayQuit)
		}
	}
	if bindTray != nil {
		s.appliedMinimizeToTray = false
		s.applyMinimizeToTray = bindTray(w)
		_ = s.syncMinimizeToTrayIfNeeded()
	} else {
		s.appliedMinimizeToTray = initialMinimizeToTray
	}
	return mygo.App.OnLocaleChanged(func(locale string) {
		if localeHook != nil {
			localeHook(locale)
		}
		go s.refresh(true)
	})
}

func (s *viewState) navigateFromTray(page string) {
	s.runOnUI(func() {
		openLocalPage := func() {
			s.selectViewNode(core.LocalNodeID)
			s.navigateToNow(page, "")
		}
		if !s.guardLeaveSettings(page, openLocalPage) {
			openLocalPage()
		}
		if s.win != nil {
			s.win.Invalidate()
		}
	})
}

func (s *viewState) restoreAndFocusWindow() {
	if s.restoreFromTray != nil {
		s.restoreFromTray()
	} else if s.win != nil {
		if s.win.IsMinimized() {
			s.win.Restore()
		}
		if !s.win.IsVisible() {
			s.win.Show()
		}
		s.win.Focus()
		mygo.App.Focus()
	}
	if s.win != nil {
		s.win.Invalidate()
	}
}

func pageShellOptions(title, stateKey string, left, content func(*ui.Context)) sidebar.ShellOptions {
	return sidebar.ShellOptions{
		Title: title, Width: 1120, Height: 800, MinWidth: 800, MinHeight: 600,
		StateKey: stateKey, LeftWidth: 232, LeftMinWidth: 204, LeftMaxWidth: 320, LeftToggleTrailing: true,
		Left: left, Content: content, Theme: studioTheme,
		Toasts: components.ToastOptions{Placement: components.ToastTop},
	}
}

func (s *viewState) activeBackAction(c *ui.Context) (string, func()) {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		return "", nil
	}
	switch page {
	case "benchmarks":
		if s.detailID != "" {
			return tr(c, "detail.back_dashboard"), func() { s.detailID, s.detailCaseID = "", "" }
		}
		if !s.benchFlowOpen && s.openedSweepID() != "" {
			backLabel := tr(c, "benchmarks.action.back_list")
			if s.sweepResult != nil && s.sweepResult.returnToReports {
				switch {
				case s.sweepResult.returnReportRef != "":
					backLabel = tr(c, "reports.detail.back_to_report")
				case s.sweepResult.returnReportsTab == reportsTabSweeps:
					backLabel = tr(c, "reports.sweeps.back")
				default:
					backLabel = tr(c, "reports.detail.back")
				}
			}
			return backLabel, func() { s.closeSweep() }
		}
		if (!s.remoteView() && s.environmentMissing()) || s.newTaskPending {
			return "", nil
		}
		if s.benchFlowOpen {
			return tr(c, "benchmarks.action.back_list"), func() { s.benchFlowOpen, s.historyFromFlow = false, false }
		}
		if s.benchmarksTab == benchmarksTabHistory {
			if s.historyFromFlow {
				return tr(c, "onboarding.guide.back_dashboard"), func() {
					s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = false, true, benchmarksTabTasks
				}
			}
			return tr(c, "benchmarks.action.back_list"), func() { s.benchmarksTab = benchmarksTabTasks }
		}
	case "reports":
		if s.nodes.compareOpen {
			return tr(c, "reports.detail.back"), func() { s.nodes.compareOpen = false }
		}
		if s.speed != nil && s.speed.opened != nil {
			return tr(c, "speed.action.back_history"), func() {
				s.speed.opened, s.speed.readError, s.speed.readErr, s.speed.reading = nil, "", nil, false
				s.reportsTab = reportsTabSpeed
			}
		}
		if s.openedReport != nil {
			if returnSweep := s.reportReturnSweepID; returnSweep != "" {
				return tr(c, "sweep.action.back_result"), func() {
					s.reportReturnSweepID = ""
					s.closeOpenedReport()
					s.openSweep(returnSweep)
				}
			}
			return tr(c, "reports.detail.back"), func() {
				s.closeOpenedReport()
				s.reportsTab = reportsTabList
			}
		}
	case "leaderboard", "space":
		return s.publicUserBackAction(c, page)
	}
	return "", nil
}

func (s *viewState) shellLeftHeader(c *ui.Context) {
	if label, onBack := s.activeBackAction(c); label != "" && onBack != nil && sidebar.IconButton(c, remixicon.ArrowLeft(), label).Clicked() {
		onBack()
	}
}
