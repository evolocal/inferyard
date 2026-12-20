package pages

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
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
	if resolved != "models" {
		s.clearModelsReturn()
	}
	s.pendingDestructive = destructiveRequest{}
	s.pendingModelDownload = nil
	s.selected, s.detailID, s.promptPage = resolved, detail, resolved
	s.recordFeedbackEventForNode(s.requestedNodeID(), "nav", resolved)
	s.rememberPageForWorkspace(resolved)
	if !s.isHeadlessView() && s.loaded && s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery() {
		s.syncDiscoveryForReadyCLI(s.ready)
	}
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
	s.clearModelsReturn()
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
		s.clearModelsReturn()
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
	s.pageScroll().ScrollTo(0, 0)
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

func (s *viewState) leftNav() { s.renderLeftNav(true) }

func (s *viewState) renderLeftNav(fillHeight bool) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	navBody := func(rightPad float32) {
		vStack(t.Space.Rel.Tight, func() {
			s.nodeSwitcher()
			s.workspaceModeSwitcher()
			if s.service != nil {
				if paths := s.service.BoundPaths(); paths != nil {
					vStack(t.Space.Rel.Atomic, func() {
						design.Text(tr("shell.nav.dev_env")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.ShellLabel), style.Balance(true))
						srcTxt := design.Text(paths.SourceLabel).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
						design.TooltipIfTruncated(srcTxt, paths.SourceLabel, paths.SourceLabel, t.Type.ShellDetail, false)
					}).Style(style.MinWidth(0), style.Padding(0, t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY))
				}
			}
			activeWS := s.activeWorkspace()
			ui.Column().Key("nav-list-"+activeWS).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).
				Role(ui.RoleNavigation).Label(tr("workspace.switcher.aria")).Children(func() {
				for _, n := range navigationForWorkspace(activeWS) {
					var trailing func()
					if n.id == "benchmarks" {
						trailing = func() { s.newTaskPlusButton() }
					}
					countText, countLive := s.sidebarNavCount(n.id)
					s.sidebarNavRow(sidebarNavRowSpec{
						id: n.id, label: tr(n.labelKey), icon: n.icon,
						countText: countText, countLive: countLive, activity: s.sidebarNavActivity(n.id),
						updateHint: s.sidebarNavUpdateHint(n.id), trailing: trailing,
					})
					if n.id == "overview" && activeWS == workspaceInference {
						s.renderChatNavRow()
					}
				}
			})
		}).Style(style.Padding(t.Space.Inset.ControlY, rightPad, t.Space.Inset.ControlY, t.Space.Inset.NestedY))
	}
	rootAttrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0),
		style.Padding(sidebar.HeaderHeight(), 0, t.Space.Inset.NestedY, 0),
	}
	if fillHeight {
		rootAttrs = append(rootAttrs, style.Height(style.Fill))
	} else {
		rootAttrs = append(rootAttrs, style.NoShrink(true))
	}
	root := ui.Column().Lang(uiLang()).Style(rootAttrs...)
	var navScroll *ui.ScrollState
	if slot := pageWindowState("sidebar-nav-scroll", ui.NewScrollState); slot != nil {
		navScroll = *slot
	} else {
		navScroll = ui.NewScrollState()
	}
	root.Children(func() {
		if fillHeight {
			navRightPad := max(t.Space.Inset.NestedY, scrollbarGutter)
			navHost := ui.Column().Key("sidebar-nav-scroll-host").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
			navHost.Children(func() {
				sc := ui.ScrollView().Key("sidebar-nav-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).
					TrackScroll(navScroll).Scrollbars(false)
				sc.Children(func() {
					navBody(navRightPad)
				})
				design.RenderOverlayScrollbars(navHost, sc, design.OverlayScrollbarOptions{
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
		cardDivider()
		s.sidebarAccountBar()
		cardDivider()
		s.sidebarFooterBar()
	})
}

func (s *viewState) sidebarFooterBar() {
	t := design.TokensOf()
	bar := ui.Row().Key("sidebar-footer-bar").Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, t.Space.Inset.NestedY), style.Gap(t.Space.Rel.Atomic))
	design.TooltipGroup(bar, func() {
		horizontalFadeStrip("sidebar-status", fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true, ArrowWidth: 16, FadeWidth: 18}, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.NoShrink(true)).Children(func() { s.sidebarStatusArea() })
		}).Style(style.Grow(1), style.Shrink(1))
		hShrink(t.Space.Rel.Atomic, func() {
			s.sidebarFeedbackIcon()
			s.notificationBell(0)
			s.sidebarSettingsIcon()
		})
	})
}

func (s *viewState) sidebarSettingsIcon() {
	t := design.TokensOf()
	label, active := tr("nav.settings"), canonicalPageID(s.selected) == "settings"
	fg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary)
	btn := ui.Box().Key("nav-settings").Style(style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Focusable().AccessSelected(active).Label(label)
	if active {
		btn.Style(style.Background(t.Color.AccentSelection))
	} else {
		btn.Style(style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
	}
	btn.OnClick(func() {
		s.pendingDestructive = destructiveRequest{}
		s.closeSidebarPopoversExcept(nil)
		s.selectPage("settings")
		s.notify()
	})
	guardElementPress(btn)
	btn.Children(func() {
		design.Icon(remixicon.Settings).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
	})
	design.Tooltip(btn, label)
}

func (s *viewState) sidebarFeedbackIcon() {
	t := design.TokensOf()
	label := tr("feedback.action.sidebar")
	btn := ui.Box().Key("nav-feedback").Style(
		style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Hover(style.Background(t.Color.SurfaceHover)),
		style.Pressed(style.Background(t.Color.SurfacePressed)),
	).Role(ui.RoleButton).Focusable().Label(label)
	guardElementPress(btn)
	btn.OnClick(func() {
		s.closeSidebarPopoversExcept(nil)
		s.openFeedbackDialogGeneral()
		s.notify()
	})
	btn.Children(func() {
		design.Icon(remixicon.MessageSquare).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
	})
	design.Tooltip(btn, label)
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

func renderSidebarCountPill(countText string, countLive bool) {
	if countText == "" {
		return
	}
	t := design.TokensOf()
	bg, txtFg := t.Color.Canvas, t.Color.FgSecondary
	if countLive {
		sc := design.StateScale(design.StateSuccess)
		bg, txtFg = sc.SubtleBg, sc.Fg
	}
	pillFont := currentTheme().Rem(.78)
	pillMinW := max(float32(24), tabularSampleWidth("99+", pillFont, 700)+t.Space.Inset.MicroX*2)
	ui.Box().Key("sidebar-count-pill").Style(style.NoShrink(true), style.MinWidth(pillMinW), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Full), style.Background(bg), collapseTransition()).Children(func() {
		textAttrs := []style.Attr{style.FontSize(pillFont), style.FontFeatures("tnum"), style.TextColor(txtFg), style.SingleLine(true)}
		if countLive {
			textAttrs = append(textAttrs, style.FontWeight(style.Bold))
		}
		ui.Text(countText).Style(textAttrs...)
	})
}

func (s *viewState) sidebarNavRow(spec sidebarNavRowSpec) {
	id, label, icon, countText, countLive, activity, updateHint, trailing := spec.id, spec.label, spec.icon, spec.countText, spec.countLive, spec.activity, spec.updateHint, spec.trailing
	t := design.TokensOf()
	active := canonicalPageID(s.selected) == id
	fg, iconFg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary), pick(active, t.Color.Accent, t.Color.FgSecondary)
	renderButton := func(btn, bgTarget ui.Element) {
		if active {
			bgTarget.Style(style.Background(t.Color.AccentSelection))
		} else {
			btn.Group()
			bgTarget.Style(style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
		}
		btn.OnClick(func() {
			s.pendingDestructive = destructiveRequest{}
			if id == "benchmarks" {
				s.detailID = ""
			}
			s.selectPage(id)
			s.notify()
		})
		var txt ui.Element
		btn.Children(func() {
			sidebarIconSlot(func() {
				design.Icon(icon).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(iconFg)).Role(ui.RoleNone)
			})
			txtAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)}
			if active {
				txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
			} else {
				txtAttrs = append(txtAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
			}
			txt = ui.Text(label).Style(txtAttrs...)
			if activity != "" {
				ui.Box().Key("nav-act-"+id).Style(style.NoShrink(true), collapseTransition()).Children(func() {
					design.DotLoader(dots.PatternSpinner, 12, t.Color.Active.Fg, "")
				})
			} else if updateHint != "" {
				dotHost := ui.Box().Key("nav-upd-"+id).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), collapseTransition())
				dotHost.Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(t.Color.Active.Solid))
				})
				design.Tooltip(dotHost, updateHint)
			}
			renderSidebarCountPill(countText, countLive)
		})
		tooltipOnParentIfTruncated(btn, txt, label, t.Type.Body, pick(active, 700, 400))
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
		row := ui.Row().Key("nav-"+id).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), siblingPositionTransition()).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(ariaLabel)
		renderButton(row, row)
		return
	}
	row := ui.Row().Key("nav-"+id).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(0, t.Space.Inset.NestedY, 0, 0), style.Radius(t.Radius.Control), siblingPositionTransition())
	row.Children(func() {
		btn := ui.Row().Key("nav-btn-"+id).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).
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

func (s *viewState) newTaskPlusButton() {
	onRemote := func() {
		s.openRemoteNewBenchmark()
		s.navigateTo("benchmarks", "")
	}
	hint, onCreate := s.benchmarkCreateAction(design.ContextLocale(), s.newBenchmark, onRemote)
	label := tr("shell.nav.new_task")
	if hint == "" {
		iconButton(remixicon.Plus, label, design.IconButtonCompact).
			Style(style.Width(24), style.Height(24), style.Padding(0), style.AlignSelf(style.Center)).
			OnClick(func() {
				if !s.guardLeaveSettings("benchmarks", onCreate) {
					onCreate()
				}
				s.notify()
			})
		return
	}
	iconButtonWithTooltip(hint, func() ui.Element {
		return iconButton(remixicon.Plus, "", design.IconButtonCompact).
			Label(label).Style(style.Width(24), style.Height(24), style.Padding(0), style.AlignSelf(style.Center)).Disabled(true)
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
