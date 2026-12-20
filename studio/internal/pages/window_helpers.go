package pages

import (
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func frameViewOwnerSlot() **viewState {
	return pageWindowState("pages.frame_view_owner", func() *viewState { return nil })
}

func activeFrameViewState() *viewState {
	if slot := frameViewOwnerSlot(); slot != nil {
		return *slot
	}
	return nil
}

func (s *viewState) bindFrameViewState() func() {
	s.attachWindowHub(activeWindowHub())
	slot := frameViewOwnerSlot()
	if slot == nil {
		return func() {}
	}
	prev := *slot
	*slot = s
	return func() { *slot = prev }
}

func (s *viewState) loadingView(hasFailure, showSkeleton bool) {
	host := ui.Column().Key("page-loading").Style(style.Width(style.Fill), style.MinHeight(360), style.Gap(design.TokensOf().Space.Rel.Section), sizeHeightTransition())
	if hasFailure {
		host.Children(func() {
			button(tr("shell.loading.retry_page")).Style(style.AlignSelf(style.Start)).OnClick(func() { s.refreshAction(); s.notify() })
		})
		return
	}
	host.Children(func() {
		if showSkeleton {
			pageLoadingSkeletonFor(canonicalPageID(s.selected))
		}
	})
}

func (s *viewState) refreshAction() {
	if !s.busy {
		go s.refresh(true)
	}
}

func textBoxSubmitOpts(onSubmit, notify func()) []design.TextBoxOptions {
	if onSubmit == nil {
		return nil
	}
	return []design.TextBoxOptions{{OnSubmit: func() { onSubmit(); notify() }}}
}

func validatedPathField(s *viewState, label, description, errMsg string, value *string, spec browseSpec, onSubmit func()) ui.Element {
	return validatedField(validatedFieldOptions{
		Label: label, Description: description, Error: errMsg,
		Input: func() {
			hRow(design.TokensOf().Space.Rel.Tight, func() {
				studioTextBox(value, textBoxSubmitOpts(onSubmit, s.notify)...).Style(style.Grow(1), style.MinWidth(0))
				button(tr("browse.button")).Style(style.NoShrink(true)).Label(trf("browse.button_label", "label", label)).
					Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(value, spec); s.notify() })
			})
		},
	})
}

func field(label string, value *string) *ui.FieldElement { return fieldWithSubmit(label, value, nil) }

func fieldWithSubmit(label string, value *string, onSubmit func()) *ui.FieldElement {
	return ui.Field(label, func() {
		studioTextBox(value, textBoxSubmitOpts(onSubmit, notifyActiveView)...)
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
	return s.touchPageScroll(key)
}

func (s *viewState) shouldVerifyEngines(_ bool, visible bool, now time.Time) bool {
	if !visible || (!s.lastEngineVerification.IsZero() && now.Sub(s.lastEngineVerification) < 5*time.Second) {
		return false
	}
	s.lastEngineVerification = now
	return true
}

func (s *viewState) openLocalEngineWizard(family string) {
	s.wizardOpenRequested, s.wizardPresetFamily = true, family
	s.navigateTo("engines", "")
	s.pageScroll().ScrollTo(0, 0)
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

func (s *viewState) shellContentAreaWidth() float32 {
	c := ui.Current()
	winW := c.Size().Get().Width
	if winW <= 0 {
		return 520
	}
	return max(float32(280), winW-s.shellSidebarWidth())
}

func (s *viewState) contentView() {
	s.renderContentView(true)
}

func (s *viewState) renderContentView(withRecede bool) {
	defer s.bindFrameViewState()()
	if areaW := s.shellContentAreaWidth(); areaW > 0 {
		setContentWidthHint(max(float32(280), areaW-design.TokensOf().Space.Inset.Page*2))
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
	s.consumeFeedback()
	s.dropStaleStopPrompt()
	s.clearPromptOnNavigation()
	root := ui.Column().Lang(uiLang()).Style(style.Grow(1), style.MinWidth(0), style.Width(style.Fill), style.Height(style.Fill), style.Padding(sidebar.HeaderHeight(), 0, 0, 0))
	swap := design.BeginViewSwapKeyed("pages.content", page, pageOrder(page), false)
	root.Children(func() {
		s.renderContentPageContainer(page, swap)
	})
	s.renderContentOverlays(page)
	if withRecede {
		design.ApplyRecede(root)
	}
	s.streams.FlushFrame()
}

func (s *viewState) renderContentPageContainer(page string, swap design.ViewSwap) {
	if page == "chat" && s.loaded {
		stage := ui.Column().Key("chat").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
		swap.Enter(stage)
		stage.Children(func() { s.chatView() })
		return
	}
	t := design.TokensOf()
	renderPageScrollOverlay(page, s.pageScroll(), swap, func() {
		ui.Column().Style(style.Gap(t.Space.Rel.Section)).Children(func() {
			s.feedback()
			pageBodyHost := ui.Column().Key("page-body-"+page).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Section), siblingPositionTransition())
			loading := !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports"))
			hasFailure := loading && (s.failure != nil || s.showsRefreshFailure())
			showSkeleton := delayedVisible(pageBodyHost, "page-load", loading && !hasFailure)
			pageBodyHost.Children(func() {
				if loading || showSkeleton {
					s.loadingView(hasFailure, showSkeleton)
					return
				}
				s.renderScrolledPageBody(page)
			})
		})
	})
}

func (s *viewState) renderScrolledPageBody(page string) {
	t := design.TokensOf()
	switch page {
	case "services":
		s.servicesView()
	case "models":
		s.modelsPageView()
	case "engines":
		s.enginesPageView()
	case "benchmarks":
		host := ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section))
		detail := design.BeginViewSwapKeyed("pages.benchmarks.detail", s.detailID, pick(s.detailID != "", 1, 0), true)
		host.Children(func() {
			view := ui.Column().Key("benchmarks-view-"+s.detailID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section))
			detail.Enter(view)
			view.Children(func() {
				if s.detailID != "" {
					s.detailView()
				} else {
					s.benchmarksView()
				}
			})
		})
	case "reports":
		s.reportsView()
	case "leaderboard":
		s.leaderboardView()
	case "space":
		s.spaceView()
	case "settings":
		s.settingsView()
	default:
		s.overviewView()
	}
}

func (s *viewState) renderContentOverlays(page string) {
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
				confirmLabel: tr("services.card.stop_confirm_action"),
				prompt:       trf("services.card.stop_confirm_prompt", "model", s.serviceModelTitle(svc)),
				disabled:     !s.serviceStopEnabled(svc, activeQ.active()),
			}, func() {
				s.stopManagedServiceByID(svcID)
			})
		}
	}
	s.resumeDialog()
	s.settingsDiscardDialog()
	s.cleanWorkspaceArtifactsDialog()
	s.standaloneDialogs()
	s.serviceDrawersAndDialogs()
	if page == "chat" {
		s.renderChatDrawers()
	}
	s.shareCardDialog()
	s.updateDialog()
	s.modelDownloadConfirmDialog()
	s.nodesDialogs()
	s.renderFeedbackDialog()
	s.renderPelicanLightboxDialog()
	s.renderSpaceConfirmDialogs()
	s.renderImageLightboxDialog()
	s.studioNotifications()
	studioToasts()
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
			s.clearModelsReturn()
			s.selectViewNode(core.LocalNodeID)
			s.navigateToNow(page, "")
		}
		if !s.guardLeaveSettings(page, openLocalPage) {
			openLocalPage()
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
		s.win.Update(s.notify)
	}
}

func pageShellOptions(title, stateKey string, left, content func()) sidebar.ShellOptions {
	return sidebar.ShellOptions{
		Title: title, Width: 1120, Height: 800, MinWidth: 800, MinHeight: 600,
		StateKey: stateKey, LeftWidth: 232, LeftMinWidth: 204, LeftMaxWidth: 320, LeftToggleTrailing: true,
		Left: left, Content: content, Theme: studioTheme,
	}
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
		if !s.benchFlowOpen && s.openedSweepID() != "" {
			backLabel := tr("benchmarks.action.back_list")
			if s.sweepResult != nil && s.sweepResult.returnToReports {
				switch {
				case s.sweepResult.returnReportRef != "":
					backLabel = tr("reports.detail.back_to_report")
				case s.sweepResult.returnReportsTab == reportsTabSweeps:
					backLabel = tr("reports.sweeps.back")
				default:
					backLabel = tr("reports.detail.back")
				}
			}
			return backLabel, func() { s.closeSweep() }
		}
		if (!s.remoteView() && s.environmentMissing()) || s.newTaskPending {
			return "", nil
		}
		if s.benchFlowOpen {
			return tr("benchmarks.action.back_list"), func() { s.benchFlowOpen, s.historyFromFlow = false, false }
		}
		if s.benchmarksTab == benchmarksTabHistory {
			if s.historyFromFlow {
				return tr("onboarding.guide.back_dashboard"), func() {
					s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = false, true, benchmarksTabTasks
				}
			}
			return tr("benchmarks.action.back_list"), func() { s.benchmarksTab = benchmarksTabTasks }
		}
	case "reports":
		if s.nodes.compareOpen {
			return tr("reports.detail.back"), func() { s.nodes.compareOpen = false }
		}
		if s.speed != nil && s.speed.opened != nil {
			return tr("speed.action.back_history"), func() {
				s.speed.opened, s.speed.readError, s.speed.readErr, s.speed.reading = nil, "", nil, false
				s.reportsTab = reportsTabSpeed
			}
		}
		if s.openedReport != nil {
			if returnSweep := s.reportReturnSweepID; returnSweep != "" {
				return tr("sweep.action.back_result"), func() {
					s.reportReturnSweepID = ""
					s.closeOpenedReport()
					s.openSweep(returnSweep)
				}
			}
			return tr("reports.detail.back"), func() {
				s.closeOpenedReport()
				s.reportsTab = reportsTabList
			}
		}
	case "models":
		return s.modelsBackAction()
	case "leaderboard", "space":
		return s.publicUserBackAction(page)
	}
	return "", nil
}

func (s *viewState) shellLeftHeader() {
	defer s.bindFrameViewState()()
	if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
		sidebar.IconButton(remixicon.ArrowLeft(), label).OnClick(func() {
			onBack()
			s.notify()
		})
	}
}
