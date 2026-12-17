package pages

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/shells/sidebar"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) guardLeaveSettings(targetPage string, action func()) bool {
	if canonicalPageID(s.selected) == "settings" && canonicalPageID(targetPage) != "settings" && s.settingsUnsaved() {
		s.pendingNavAction, s.settingsLeaveConfirm = action, true
		return true
	}
	return false
}

func (s *viewState) resolvePageRedirect(page string) string {
	switch raw := strings.TrimPrefix(strings.TrimSpace(page), "/"); raw {
	case "dashboard":
		return "benchmarks"
	case "library":
		return "models"
	case "downloads":
		return pick(s.downloadsUI != nil && s.downloadsUI.activeTab == 0, "engines", "models")
	case "device":
		s.openOverviewHardwareDetails()
		return "overview"
	default:
		return canonicalPageID(raw)
	}
}

func (s *viewState) navigateToNow(page, detail string) {
	if prev := canonicalPageID(s.selected); prev != "" && !isGlobalShellPage(prev) {
		s.rememberPageForWorkspace(prev)
	}
	resolved := s.resolvePageRedirect(page)
	if resolved != "reports" && s.openedReport != nil {
		s.openedReport.releaseSVGStage()
	}
	if resolved != "leaderboard" {
		s.releasePelicanSVGStage()
	}
	s.pendingDestructive = destructiveRequest{}
	s.pendingModelDownload = nil
	s.selected, s.detailID, s.promptPage = resolved, detail, resolved
	s.rememberPageForWorkspace(resolved)
}

func (s *viewState) navigateTo(page, detail string) {
	if !s.guardLeaveSettings(page, func() { s.navigateToNow(page, detail) }) {
		s.navigateToNow(page, detail)
	}
}

func (s *viewState) openGeneralSettings() {
	s.settingsTab = settingsTabGeneral
	s.navigateTo("settings", "")
}

func (s *viewState) selectPageNow(id string) {
	resolved := s.resolvePageRedirect(id)
	s.navigateToNow(resolved, pick(resolved == "benchmarks", s.detailID, ""))
	if (resolved != "overview" && resolved != "models" && resolved != "engines") || s.service == nil || s.remoteView() {
		return
	}
	now := time.Now()
	needEager := hasUnverifiedLocalEngine(s.registry, s.checks)
	if !needEager && !s.shouldVerifyEngines(false, true, now) {
		return
	}
	s.lastEngineVerification = now
	svc, ctx := s.service, s.nodeContext()
	go func() {
		svc.VerifyEngines()
		if ctx.Err() != nil {
			return
		}
		checks := svc.EngineChecks()
		s.updateViewIfActive(func() { s.checks = checks })
	}()
}

func (s *viewState) resetBenchmarksPage() {
	s.detailID, s.detailCaseID = "", ""
	if s.sweepResult != nil {
		s.sweepResult.returnToReports, s.sweepResult.returnReportRef = false, ""
	}
	s.closeSweep()
	s.benchmarksTab, s.historyFromFlow, s.historyDetailPath = benchmarksTabTasks, false, ""
	if !s.newTaskPending {
		s.benchFlowOpen = false
	}
	if s.speed != nil {
		s.speed.opened = nil
	}
	if s.reportDialogOpen && s.reportChoices.Len() == 0 {
		s.reportDialogOpen = false
	}
}

func (s *viewState) resetReportsPage() {
	s.historyDetailPath = ""
	s.nodes.compareOpen, s.nodes.comparePickerOpen, s.nodes.reportSyncOpen = false, false, false
	if s.openedReport != nil {
		s.closeOpenedReport()
		s.reportsTab = reportsTabList
	}
	if s.speed != nil {
		s.speed.opened = nil
	}
	if s.reportDialogOpen && s.reportChoices.Len() == 0 {
		s.reportDialogOpen = false
	}
}

func (s *viewState) resetInferenceAssetPage() {
	s.standalone.drawerOpen, s.serviceParams.open, s.serviceUsage.open = false, false, false
	s.modelCatalog.drawerOpen = false
	if s.downloadsUI != nil {
		s.downloadsUI.modelDrawerOpen, s.downloadsUI.engineDrawerOpen = false, false
	}
	s.nodes.remoteModelDetails, s.nodes.remoteEngineDetails = "", ""
	s.libraryHwExpanded, s.overviewHwExpanded, s.nodes.hwExpanded = false, false, false
}

func (s *viewState) resetActivePage(resolved string) {
	switch resolved {
	case "benchmarks":
		s.resetBenchmarksPage()
	case "reports":
		s.resetReportsPage()
	case "services":
		s.serviceParams.open, s.serviceUsage.open, s.extCheckDialog.open = false, false, false
	case "chat":
		s.chat.historyOpen, s.chat.paramsOpen = false, false
		s.chat.autoFollow = true
		return
	case "models":
		s.modelsTab = modelsTabRecommended
		s.resetInferenceAssetPage()
	case "overview", "engines":
		s.resetInferenceAssetPage()
	case "leaderboard":
		s.clearPublicUserState()
		s.community.leaderboard.page = 0
	case "space":
		s.clearPublicUserState()
		s.community.space.editingProfile = false
		s.community.space.editSubID = 0
		s.community.space.highlightTicketID = 0
	case "settings":
		s.settingsTab = settingsTabGeneral
	}
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}

func (s *viewState) selectPage(id string) {
	resolved := canonicalPageID(id)
	if canonicalPageID(s.selected) == resolved && id == resolved {
		s.resetActivePage(resolved)
		return
	}
	if !s.guardLeaveSettings(resolved, func() { s.selectPageNow(id) }) {
		s.selectPageNow(id)
	}
}

func (s *viewState) leftNav(c *ui.Context) { s.renderLeftNav(c, true) }

func (s *viewState) renderLeftNav(c *ui.Context, fillHeight bool) {
	t := tokens(c)
	navBody := func(rightPad float32) {
		vStack(c, t.Space.Rel.Tight, func() {
			s.nodeSwitcher(c)
			s.workspaceModeSwitcher(c)
			if s.service != nil {
				if paths := s.service.BoundPaths(); paths != nil {
					vStack(c, t.Space.Rel.Atomic, func() {
						components.Text(c, tr(c, "shell.nav.dev_env")).Bold().FontSize(t.Type.ShellLabel).Balance()
						srcTxt := components.Text(c, paths.SourceLabel).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine().TruncateMiddle()
						studioTooltipIfTruncated(c, srcTxt, paths.SourceLabel, paths.SourceLabel, t.Type.ShellDetail, false)
					}).MinWidth(0).Padding(0, t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY)
				}
			}
			activeWS := s.activeWorkspace()
			ui.Column(c.Key("nav-list-" + activeWS)).FillWidth().Gap(t.Space.Rel.Atomic).
				Role(ui.RoleNavigation).Label(tr(c, "workspace.switcher.aria")).Children(func() {
				for _, n := range navigationForWorkspace(activeWS) {
					var trailing func()
					if n.id == "benchmarks" {
						trailing = func() { s.newTaskPlusButton(c) }
					}
					countText, countLive := s.sidebarNavCount(n.id)
					s.sidebarNavRow(c, sidebarNavRowSpec{
						id: n.id, label: tr(c, n.labelKey), icon: n.icon,
						countText: countText, countLive: countLive, activity: s.sidebarNavActivity(c, n.id),
						updateHint: s.sidebarNavUpdateHint(c, n.id), trailing: trailing,
					})
					if n.id == "overview" && activeWS == workspaceInference {
						s.renderChatNavRow(c)
					}
				}
			})
		}).Padding(t.Space.Inset.ControlY, rightPad, t.Space.Inset.ControlY, t.Space.Inset.NestedY)
	}
	root := ui.Column(c).Lang(uiLang(c)).FillWidth().MinWidth(0).Padding(sidebar.HeaderHeight(c), 0, t.Space.Inset.NestedY, 0)
	if fillHeight {
		root.FillHeight()
	} else {
		root.Shrink(0)
	}
	navScroll := ui.Local(root, "sidebar-nav-scroll", func() ui.ScrollState { return ui.ScrollState{} })
	root.Children(func() {
		if fillHeight {
			navRightPad := max(t.Space.Inset.NestedY, scrollbarGutter)
			navHost := ui.Column(c.Key("sidebar-nav-scroll-host")).Grow(1).MinHeight(0).FillWidth()
			navHost.Children(func() {
				sc := ui.Scroll(c.Key("sidebar-nav-scroll")).Grow(1).MinHeight(0).FillWidth().
					TrackScroll(navScroll).Scrollbars(false)
				sc.Children(func() {
					navBody(navRightPad)
				})
				design.RenderOverlayScrollbars(c, navHost, sc, design.OverlayScrollbarOptions{
					Key:          "sidebar-nav",
					Scroll:       navScroll,
					Vertical:     true,
					HitZoneWidth: scrollbarGutter,
					SurfaceColor: t.Color.Canvas,
				})
			})
		} else {
			navBody(t.Space.Rel.Tight)
		}
		cardDivider(c)
		s.sidebarAccountBar(c)
		cardDivider(c)
		s.sidebarFooterBar(c)
	})
}

func (s *viewState) sidebarFooterBar(c *ui.Context) {
	t := tokens(c)
	bar := ui.Row(c.Key("sidebar-footer-bar")).FillWidth().AlignItems(ui.Center).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, t.Space.Inset.NestedY).Gap(t.Space.Rel.Atomic)
	studioTooltipGroup(c, bar, func() {
		horizontalFadeStrip(c, "sidebar-status", fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true, ArrowWidth: 16, FadeWidth: 18}, func() {
			ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Shrink(0).Children(func() { s.sidebarStatusArea(c) })
		}).Grow(1).Shrink(1)
		hShrink(c, t.Space.Rel.Atomic, func() {
			s.sidebarFeedbackIcon(c)
			s.notificationBell(c, 0)
			s.sidebarSettingsIcon(c)
		})
	})
}

func (s *viewState) sidebarSettingsIcon(c *ui.Context) {
	t := tokens(c)
	label, active := tr(c, "nav.settings"), canonicalPageID(s.selected) == "settings"
	fg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary)
	btn := ui.Box(c.Key("nav-settings")).Size(sidebarFooterIconSize, sidebarFooterIconSize).
		Radius(t.Radius.Control).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).
		Role(ui.RoleButton).Focusable().AccessSelected(active).Label(label)
	if active {
		btn.Background(t.Color.AccentSelection)
	} else {
		applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		fg = hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
	}
	if btn.Clicked() {
		s.pendingDestructive = destructiveRequest{}
		s.closeSidebarPopoversExcept(nil)
		s.selectPage("settings")
	}
	btn.Children(func() { remixicon.Icon(c, remixicon.Settings, 15, fg, btn) })
	studioTooltip(c, btn, label)
}

func (s *viewState) sidebarFeedbackIcon(c *ui.Context) {
	t := tokens(c)
	label := tr(c, "feedback.action.sidebar")
	btn := ui.Box(c.Key("nav-feedback")).Size(sidebarFooterIconSize, sidebarFooterIconSize).
		Radius(t.Radius.Control).AlignItems(ui.Center).Justify(ui.Center).Shrink(0).
		Role(ui.RoleButton).Focusable().Label(label)
	applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	fg := hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
	if btn.Clicked() {
		s.closeSidebarPopoversExcept(nil)
		s.openFeedbackDialogGeneral()
	}
	btn.Children(func() { remixicon.Icon(c, remixicon.MessageSquare, 15, fg, btn) })
	studioTooltip(c, btn, label)
}

type sidebarNavRowSpec struct {
	id, label string
	icon      func() *ui.SVG
	countText string
	countLive bool
	// activity, when set, shows a spinner beside the count and joins the accessible label.
	activity   string
	updateHint string
	trailing   func()
}

func renderSidebarCountPill(c *ui.Context, countText string, countLive bool) {
	if countText == "" {
		return
	}
	t := tokens(c)
	bg, txtFg := t.Color.Canvas, t.Color.FgSecondary
	if countLive {
		sc := stateScale(c, stateSuccess)
		bg, txtFg = sc.SubtleBg, sc.Fg
	}
	pillFont := c.Theme().Rem(.78)
	pillMinW := max(float32(24), tabularSampleWidth(c, "99+", pillFont, 700)+t.Space.Inset.MicroX*2)
	ui.Box(c.Key("sidebar-count-pill")).Shrink(0).MinWidth(pillMinW).AlignItems(ui.Center).Justify(ui.Center).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.Full).Background(bg).
		Transition(collapseTransition(c)).Children(func() {
		el := ui.Text(c, countText).FontSize(pillFont).FontFeatures("tnum").TextColor(txtFg).SingleLine()
		if countLive {
			el.Bold()
		}
	})
}

func (s *viewState) sidebarNavRow(c *ui.Context, spec sidebarNavRowSpec) {
	id, label, icon, countText, countLive, activity, updateHint, trailing := spec.id, spec.label, spec.icon, spec.countText, spec.countLive, spec.activity, spec.updateHint, spec.trailing
	t := tokens(c)
	active := canonicalPageID(s.selected) == id
	fg, iconFg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary), pick(active, t.Color.Accent, t.Color.FgSecondary)
	renderButton := func(btn, bgTarget ui.Element) {
		if active {
			bgTarget.Background(t.Color.AccentSelection)
		} else if btn.Pressed() || btn.Hovered() {
			bgTarget.Background(pick(btn.Pressed(), t.Color.SurfacePressed, t.Color.SurfaceHover))
			fg, iconFg = t.Color.FgPrimary, t.Color.FgPrimary
		}
		if btn.Clicked() {
			s.pendingDestructive = destructiveRequest{}
			if id == "benchmarks" {
				s.detailID = ""
			}
			s.selectPage(id)
		}
		var txt ui.Element
		btn.Children(func() {
			sidebarIconSlot(c, func() { remixicon.Icon(c, icon, 15, iconFg, btn) })
			txt = ui.Text(c, label).FontSize(t.Type.Body).TextColor(fg).Grow(1).MinWidth(0).SingleLine()
			if active {
				txt.Bold()
			}
			if activity != "" {
				ui.Box(c.Key("nav-act-" + id)).Shrink(0).Transition(collapseTransition(c)).Children(func() {
					dotLoader(c, dots.PatternSpinner, 12, t.Color.Active.Fg, "")
				})
			} else if updateHint != "" {
				dotHost := ui.Box(c.Key("nav-upd-" + id)).Size(14, 14).Shrink(0).
					AlignItems(ui.Center).Justify(ui.Center).Transition(collapseTransition(c))
				dotHost.Children(func() {
					ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Background(t.Color.Active.Solid)
				})
				studioTooltip(c, dotHost, updateHint)
			}
			renderSidebarCountPill(c, countText, countLive)
		})
		tooltipOnParentIfTruncated(c, btn, txt, label, t.Type.Body, pick(active, 700, 400))
	}
	ariaLabel := label
	if countText != "" {
		ariaLabel = label + " · " + countText
	}
	if activity != "" {
		ariaLabel += " · " + activity
	} else if updateHint != "" {
		ariaLabel += " · " + updateHint
	}
	if trailing == nil {
		row := ui.Row(c.Key("nav-"+id)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
			Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY).Radius(t.Radius.Control).
			Transition(siblingPositionTransition(c)).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(ariaLabel)
		renderButton(row, row)
		return
	}
	row := ui.Row(c.Key("nav-"+id)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(0, t.Space.Inset.NestedY, 0, 0).Radius(t.Radius.Control).
		Transition(siblingPositionTransition(c))
	row.Children(func() {
		btn := ui.Row(c.Key("nav-btn-"+id)).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
			Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY).Radius(t.Radius.Control).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(ariaLabel)
		renderButton(btn, row)
		trailing()
	})
}

func (s *viewState) benchmarkCreateAction(locale string, onLocal, onRemote func()) (string, func()) {
	if s.remoteView() {
		if !s.activeNode().Online {
			return l10n.T(locale, "nodes.remote.offline"), onRemote
		}
		if s.busy {
			return l10n.T(locale, "models.action.blocked.busy"), onRemote
		}
		return "", onRemote
	}
	return s.newTaskEntryHintFor(locale), onLocal
}

func (s *viewState) newTaskPlusButton(c *ui.Context) {
	onRemote := func() {
		s.openRemoteNewBenchmark()
		s.navigateTo("benchmarks", "")
	}
	hint, onCreate := s.benchmarkCreateAction(contextLocale(c), s.newBenchmark, onRemote)
	label := tr(c, "shell.nav.new_task")
	if hint == "" {
		if iconButton(c, remixicon.Plus, label, components.IconButtonCompact).Size(24, 24).Padding(0).AlignSelf(ui.Center).Clicked() &&
			!s.guardLeaveSettings("benchmarks", onCreate) {
			onCreate()
		}
		return
	}
	iconButtonWithTooltip(c, hint, func() ui.Element {
		return iconButton(c, remixicon.Plus, "", components.IconButtonCompact).
			Label(label).Size(24, 24).Padding(0).AlignSelf(ui.Center).Disabled(true)
	})
}

func (s *viewState) newTaskEntryHint() string { return s.newTaskEntryHintFor("") }

func (s *viewState) newTaskEntryHintFor(locale string) string {
	switch {
	case s.environmentMissing():
		return l10n.T(locale, "shell.nav.new_task_hint.env_missing")
	case s.roundWorkActive():
		return l10n.T(locale, "shell.nav.new_task_hint.round_active")
	case canonicalPageID(s.selected) == "benchmarks" && s.benchFlowOpen && s.detailID == "" && s.resumeSource == nil &&
		s.activeSpeedCurrent() == nil && s.preparingTask():
		return l10n.T(locale, "shell.nav.new_task_hint.already_preparing")
	}
	return ""
}

func (s *viewState) roundWorkActive() bool {
	if s.busy || s.newTaskPending || s.binding || s.running() != nil || s.queueActivity().active() {
		return true
	}
	if s.engineState.Origin != core.EngineOriginStandalone && (s.engineState.State == "starting" || s.engineState.State == "stopping") {
		return true
	}
	if cur := s.localSpeedCurrent(); cur != nil && cur.active() {
		return true
	}
	switch s.task.stage {
	case "", "prepare_candidate", "done":
		return false
	}
	return s.task.failure == nil && s.engineState.State != "failed"
}
