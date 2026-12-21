package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	workspaceInference            = "inference"
	workspaceBenchmark            = "benchmark"
	sidebarFooterIconSize float32 = 30
	settingsTabGeneral            = 0
	settingsTabAbout              = 1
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

// --- Workspace Mode & Navigation ---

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
	if resolved := canonicalPageID(page); !isGlobalShellPage(resolved) {
		s.uiWorkspace = workspaceForPage(resolved)
		if s.uiWorkspace == workspaceBenchmark {
			s.lastBenchmarkPage = resolved
		} else {
			s.lastInferencePage = resolved
		}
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
		return pick(s.hasRunningChatTargets(), p, "overview")
	case "overview", "services", "models", "engines":
		return p
	default:
		return "overview"
	}
}

func (s *viewState) switchWorkspace(ws string) {
	s.clearModelsReturn()
	ws = pick(ws == workspaceBenchmark, workspaceBenchmark, workspaceInference)
	if !isGlobalShellPage(s.selected) && s.activeWorkspace() == ws {
		s.resetActivePage(canonicalPageID(s.selected))
		return
	}
	s.uiWorkspace = ws
	s.selectPage(s.defaultPageForWorkspace(ws))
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

func (s *viewState) sidebarNavCount(id string) (string, bool) {
	n, live := 0, false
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

func (s *viewState) sidebarNavActivity(id string) string {
	if id == "engines" {
		if n := s.activeEngineInstallCount(); n > 0 {
			return trf("nav.engines.installing", "count", n)
		}
	}
	return ""
}

func (s *viewState) sidebarNavUpdateHint(id string) string {
	if id == "engines" && !s.remoteView() && s.activeEngineInstallCount() == 0 && s.engineUpdateStatus.UpdatableCount > 0 {
		return trf("nav.engines.updates_available", "count", s.engineUpdateStatus.UpdatableCount)
	}
	return ""
}

func workspaceModeTextThreshold() float32 {
	t := design.TokensOf()
	w := max(cachedMeasureTextWidth(tr("workspace.inference"), t.Type.Caption, 700, false), cachedMeasureTextWidth(tr("workspace.benchmark"), t.Type.Caption, 700, false))
	return float32(math.Ceil(float64(w))) + 13 + t.Space.Rel.Atomic + t.Space.Inset.ControlY*2 + 2
}

func (s *viewState) workspaceModeSwitcher() {
	t := design.TokensOf()
	activeWS, inSettings := s.activeWorkspace(), isGlobalShellPage(s.selected)
	initialWS := pick(inSettings, "", activeWS)
	chosenSig := ui.NewSignal(initialWS)
	trackR, trackPad := t.Radius.Control+1, t.Space.Inset.ControlY
	minH, itemR := max(float32(28), currentTheme().Rem(2.1)), design.ConcentricRadius(trackR, trackPad)
	modes := []struct {
		id, label, aria string
		icon            func() *ui.SVG
		showDot, pulse  bool
		dotKind         design.StateKind
	}{
		{workspaceInference, tr("workspace.inference"), tr("workspace.inference.aria"), remixicon.Layers, (activeWS != workspaceInference || inSettings) && s.inferenceWorkspaceActive(), false, design.StateSuccess},
		{workspaceBenchmark, tr("workspace.benchmark"), tr("workspace.benchmark.aria"), remixicon.Gauge, (activeWS != workspaceBenchmark || inSettings) && s.benchmarkWorkspaceActive(), true, design.StateActive},
	}
	ui.RadioGroup(func() {
		for _, mode := range modes {
			selected := !inSettings && initialWS == mode.id
			item := ui.RadioBase(chosenSig, mode.id).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MinHeight(minH), style.Align(style.Center), style.Justify(style.Center), style.Padding(0, t.Space.Inset.ControlY), style.Radius(itemR)).Label(mode.aria)
			guardElementPress(item)
			fg := t.Color.FgSecondary
			if selected {
				fg = t.Color.FgPrimary
				design.ApplyShadow(item.Style(style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(pick(currentPreferences().HighContrast, t.Color.Accent, t.Color.BorderSubtle))), t.Elevation.XS)
			} else {
				item.Group().Style(style.BorderWidth(1), style.BorderColor(style.Transparent), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
			}
			item.OnClick(func() {
				chosenSig.Set(mode.id)
				s.closeSidebarPopoversExcept(nil)
				s.switchWorkspace(mode.id)
				s.notify()
			})
			itemW := item.LayoutBounds().W
			if itemW <= 0 {
				sw := s.shellSidebarWidth()
				if winW := currentWindowSize().Width; winW > 0 && winW < sw {
					sw = winW
				}
				itemW = max(float32(0), (sw-t.Space.Rel.Tight*2-11)/2)
			}
			iconOnly := itemW > 0 && itemW < workspaceModeTextThreshold()
			var txt ui.Element
			item.Children(func() {
				hCenter(t.Space.Rel.Atomic, func() {
					iconAttrs := []style.Attr{style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(pick(selected, t.Color.Accent, fg))}
					if !selected {
						iconAttrs = append(iconAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
					}
					design.Icon(mode.icon).Style(iconAttrs...).Role(ui.RoleNone)
					if !iconOnly {
						ui.Box().Style(style.Basis(boldStableWidth(mode.label, t.Type.Caption)), style.Shrink(1), style.MinWidth(0), style.Align(style.Center)).Children(func() {
							txtAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true)}
							if selected {
								txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
							} else {
								txtAttrs = append(txtAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
							}
							txt = ui.Text(mode.label).Style(txtAttrs...)
						})
					}
				}).Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Justify(style.Center))
				if mode.showDot {
					renderPulsingCornerDot("ws-dot-"+mode.id, 6, 4, design.TokensOf().State.ForKind(mode.dotKind), mode.pulse, 0.5)
				}
			})
			if iconOnly {
				design.Tooltip(item, mode.label)
			} else {
				tooltipOnParentIfTruncated(item, txt, mode.label, t.Type.Caption, pick(selected, 700, 400))
			}
		}
	}).Key("workspace-mode-switcher").Style(
		style.Direction(style.Horizontal), style.Width(style.Fill), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(trackPad), style.Radius(trackR),
		style.Background(t.Color.Canvas), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
	).Label(tr("workspace.switcher.aria"))
}

func renderPulsingCornerDot(key string, size, offset float32, baseColor style.Color, pulse bool, minAlpha float32) {
	dot := ui.Box().Key(key).Style(style.Position(style.Absolute), style.Top(offset), style.Right(offset), style.Width(size), style.Height(size), style.NoShrink(true), style.Radius(design.TokensOf().Radius.Full)).PassThrough(true)
	if !pulse || !design.MotionAnimated() {
		dot.Style(style.Background(baseColor))
		return
	}
	periodMs := max(int64(1), design.MotionDuration(design.StatusDotPulseDuration).Milliseconds())
	dot.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		col, alpha := p.Theme().Resolve(baseColor), float32(1)
		if !p.ReduceMotion() && !design.MotionInstant() {
			p.RepaintNext()
			ms := p.Now().UnixMilli() % periodMs
			if ms < 0 {
				ms += periodMs
			}
			phase := float64(ms) / float64(periodMs)
			alpha = minAlpha + (1-minAlpha)*float32((1-math.Cos(phase*2*math.Pi))/2)
		}
		p.Fill(r, col.Alpha(alpha), r.H/2)
	})
}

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
	s.pendingDestructive, s.pendingModelDownload = destructiveRequest{}, nil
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
	if !hasUnverifiedLocalEngine(s.registry, s.checks) && !s.shouldVerifyEngines(false, true, now) {
		return
	}
	s.lastEngineVerification = now
	svc, ctx := s.service, s.nodeContext()
	go func() {
		svc.VerifyEngines()
		if ctx.Err() == nil {
			checks := svc.EngineChecks()
			s.updateViewIfActive(func() { s.checks = checks })
		}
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
	s.standalone.drawerOpen, s.serviceParams.open, s.serviceUsage.open, s.modelCatalog.drawerOpen = false, false, false, false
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
		s.chat.historyOpen, s.chat.paramsOpen, s.chat.autoFollow = false, false, true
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
		s.community.space.editingProfile, s.community.space.editSubID, s.community.space.highlightTicketID = false, 0, 0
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

// --- Left Sidebar Navigation & Footer ---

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
	rootAttrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Padding(sidebar.HeaderHeight(), 0, t.Space.Inset.NestedY, 0)}
	if fillHeight {
		rootAttrs = append(rootAttrs, style.Height(style.Fill))
	} else {
		rootAttrs = append(rootAttrs, style.NoShrink(true))
	}
	var navScroll *ui.ScrollState
	if slot := pageWindowState("sidebar-nav-scroll", ui.NewScrollState); slot != nil {
		navScroll = *slot
	} else {
		navScroll = ui.NewScrollState()
	}
	ui.Column().Lang(uiLang()).Style(rootAttrs...).Children(func() {
		if fillHeight {
			navHost := ui.Column().Key("sidebar-nav-scroll-host").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
			navHost.Children(func() {
				sc := ui.ScrollView().Key("sidebar-nav-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).TrackScroll(navScroll).Scrollbars(false)
				sc.Children(func() { navBody(max(t.Space.Inset.NestedY, scrollbarGutter)) })
				design.RenderOverlayScrollbars(navHost, sc, design.OverlayScrollbarOptions{
					Key: "sidebar-nav", Scroll: navScroll, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Canvas,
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

func (s *viewState) sidebarFooterIconBtn(key, label string, icon func() *ui.SVG, active bool, onClick func()) {
	t := design.TokensOf()
	btn := ui.Box().Key(key).Style(style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Focusable().Label(label)
	if active {
		btn.AccessSelected(true).Style(style.Background(t.Color.AccentSelection))
	} else {
		btn.Style(style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
	}
	guardElementPress(btn)
	btn.OnClick(func() { onClick(); s.notify() })
	btn.Children(func() {
		design.Icon(icon).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(pick(active, t.Color.FgPrimary, t.Color.FgSecondary))).Role(ui.RoleNone)
	})
	design.Tooltip(btn, label)
}

func (s *viewState) sidebarSettingsIcon() {
	active := canonicalPageID(s.selected) == "settings"
	s.sidebarFooterIconBtn("nav-settings", tr("nav.settings"), remixicon.Settings, active, func() {
		s.pendingDestructive = destructiveRequest{}
		s.closeSidebarPopoversExcept(nil)
		s.selectPage("settings")
	})
}

func (s *viewState) sidebarFeedbackIcon() {
	s.sidebarFooterIconBtn("nav-feedback", tr("feedback.action.sidebar"), remixicon.MessageSquare, false, func() {
		s.closeSidebarPopoversExcept(nil)
		s.openFeedbackDialogGeneral()
	})
}

type sidebarNavRowSpec struct {
	id, label, countText, activity, updateHint string
	icon                                       func() *ui.SVG
	countLive                                  bool
	trailing                                   func()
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
		attrs := []style.Attr{style.FontSize(pillFont), style.FontFeatures("tnum"), style.TextColor(txtFg), style.SingleLine(true)}
		if countLive {
			attrs = append(attrs, style.FontWeight(style.Bold))
		}
		ui.Text(countText).Style(attrs...)
	})
}

func (s *viewState) sidebarNavRow(spec sidebarNavRowSpec) {
	t := design.TokensOf()
	active := canonicalPageID(s.selected) == spec.id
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
			if spec.id == "benchmarks" {
				s.detailID = ""
			}
			s.selectPage(spec.id)
			s.notify()
		})
		var txt ui.Element
		btn.Children(func() {
			sidebarIconSlot(func() {
				design.Icon(spec.icon).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(iconFg)).Role(ui.RoleNone)
			})
			txtAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)}
			if active {
				txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
			} else {
				txtAttrs = append(txtAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
			}
			txt = ui.Text(spec.label).Style(txtAttrs...)
			if spec.activity != "" {
				ui.Box().Key("nav-act-"+spec.id).Style(style.NoShrink(true), collapseTransition()).Children(func() {
					design.DotLoader(dots.PatternSpinner, 12, t.Color.Active.Fg, "")
				})
			} else if spec.updateHint != "" {
				dotHost := ui.Box().Key("nav-upd-"+spec.id).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), collapseTransition())
				dotHost.Children(func() {
					ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(t.Color.Active.Solid))
				})
				design.Tooltip(dotHost, spec.updateHint)
			}
			renderSidebarCountPill(spec.countText, spec.countLive)
		})
		tooltipOnParentIfTruncated(btn, txt, spec.label, t.Type.Body, pick(active, 700, 400))
	}
	aria := joinParts(appendNonEmpty(nil, spec.label, spec.countText, cmp.Or(spec.activity, spec.updateHint)))
	if spec.trailing == nil {
		row := ui.Row().Key("nav-"+spec.id).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY), style.Radius(t.Radius.Control), siblingPositionTransition()).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(aria)
		renderButton(row, row)
		return
	}
	row := ui.Row().Key("nav-"+spec.id).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(0, t.Space.Inset.NestedY, 0, 0), style.Radius(t.Radius.Control), siblingPositionTransition())
	row.Children(func() {
		btn := ui.Row().Key("nav-btn-"+spec.id).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(aria)
		renderButton(btn, row)
		spec.trailing()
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
	onRemote := func() { s.openRemoteNewBenchmark(); s.navigateTo("benchmarks", "") }
	hint, onCreate := s.benchmarkCreateAction(design.ContextLocale(), s.newBenchmark, onRemote)
	label := tr("shell.nav.new_task")
	if hint == "" {
		iconButton(remixicon.Plus, label, design.IconButtonCompact).Style(style.Width(24), style.Height(24), style.Padding(0), style.AlignSelf(style.Center)).
			OnClick(func() {
				if !s.guardLeaveSettings("benchmarks", onCreate) {
					onCreate()
				}
				s.notify()
			})
		return
	}
	iconButtonWithTooltip(hint, func() ui.Element {
		return iconButton(remixicon.Plus, "", design.IconButtonCompact).Label(label).Style(style.Width(24), style.Height(24), style.Padding(0), style.AlignSelf(style.Center)).Disabled(true)
	})
}

func (s *viewState) newTaskEntryHint() string { return s.newTaskEntryHintFor("") }

func (s *viewState) newTaskEntryHintFor(locale string) string {
	switch {
	case s.environmentMissing():
		return l10n.T(locale, "shell.nav.new_task_hint.env_missing")
	case s.roundWorkActive():
		return l10n.T(locale, "shell.nav.new_task_hint.round_active")
	case canonicalPageID(s.selected) == "benchmarks" && s.benchFlowOpen && s.detailID == "" && s.resumeSource == nil && s.activeSpeedCurrent() == nil && s.preparingTask():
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

// --- Benchmark Task Reset & Workspace Reset ---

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
		Model: it.Request.Model, Engine: it.Request.Engine, ContextSize: cmp.Or(it.Request.ContextSize, int64(8192)),
		GPULayers: cloneIntPtrUI(it.Request.GPULayers), Threads: cloneIntPtrUI(it.Request.Threads), ExtraArgs: extraArgs, Formal: formal,
	}
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(preset)
}

func (s *viewState) resetWorkspace() {
	s.clearBenchmark()
	s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
	s.sweeps, s.sweepResult, s.deviceChecked, s.model, s.registry = nil, nil, "", "", core.Registry{}
	s.initDir, s.engine, s.process, s.bindEndpoint, s.candidate = "", "", "", "", ""
	s.candidateInvalid, s.bindingStale, s.cleanArtifactsConfirm = false, false, false
	s.engineState, s.startup, s.processes, s.refreshFailure = core.EngineState{}, core.Startup{}, nil, nil
	s.runProgress, s.progress, s.resumeSource, s.detail = nil, nil, nil, nil
	s.endpoint, s.pid, s.detailID = "", "", ""
	s.detailMu.Lock()
	s.requestedDetail = ""
	s.detailMu.Unlock()
	s.reportChoices.Clear()
	s.reportDialogOpen, s.reportDiscardConfirm, s.resumeDiscardConfirm = false, false, false
	s.settingsLeaveConfirm, s.pendingNavAction = false, nil
	s.clearModelsReturn()
	s.modelsTab, s.benchmarksTab, s.reportsTab, s.settingsTab = modelsTabRecommended, benchmarksTabTasks, reportsTabList, settingsTabGeneral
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
	s.skipAutoModelAdopt, s.newTaskPending, s.lastCandidateEngine, s.lastCandidateInit = false, false, "", false
	s.selectedBundles, s.focusedRun, s.bindFailure, s.failedBundle = nil, "", nil, ""
}

func defaultSelectedBundles(bundles []inferyard.BundleProgress) map[string]bool {
	selected, hasCore := map[string]bool{}, slices.ContainsFunc(bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == inferyard.DefaultBundleCore })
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
	if s.progress == nil {
		return nil
	}
	if s.selectedBundles == nil {
		s.selectedBundles = defaultSelectedBundles(s.progress.Bundles)
	}
	var names []string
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
					if !slices.ContainsFunc(tasks(), func(latest core.RunTask) bool { return latest.TaskId == task.TaskId && terminal(latest.State) }) {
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
		update(func() { completed <- (ctx.Err() != nil || finish(e)) })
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

// --- Page Header Bar ---

type pageHeaderSpec struct {
	title   string
	badges  func()
	actions func()
}

func (s *viewState) shellContentTitle(trailingMeta func()) {
	s.renderShellContentTitle(s.activePageHeader(), trailingMeta)
}

func (s *viewState) renderShellContentTitle(spec pageHeaderSpec, trailingMeta func()) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	collapsed := s.shell != nil && !s.shell.LeftExpanded()
	sidePad := max(float32(0), t.Space.Inset.Page-t.Space.Inset.Surface)
	row := ui.Row().Key("content-title-bar").Lang(uiLang()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Padding(0, sidePad, 0, pick(collapsed, float32(0), sidePad)), style.Gap(t.Space.Rel.Tight))
	compactHeader := compactForWidth(containerWidth(row, max(float32(280), s.shellContentAreaWidth()-sidePad-pick(collapsed, float32(0), sidePad))), 560)
	design.TooltipGroup(row, func() {
		ui.Row().Style(style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Overflow(style.Clip)).Children(func() {
			if collapsed {
				if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
					ui.Box().Key("content-title-back").Style(style.NoShrink(true), collapseTransition()).Children(func() { s.shellLeftHeader() })
				}
			}
			ui.Row().Key("content-title-main").Style(style.Shrink(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), siblingPositionTransition()).Children(func() {
				if spec.title != "" {
					headerHeading(spec.title)
				}
				if spec.badges != nil {
					spec.badges()
				}
			})
		})
		ui.Row().Key("content-title-actions").Style(style.Grow(1), style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if trailingMeta != nil {
				ui.Row().Key("content-title-trailing-meta").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()).Children(trailingMeta)
			}
			s.updateHeaderBadgeCompact(compactHeader, spec.actions != nil)
			if spec.actions != nil {
				spec.actions()
			}
		})
	})
}

func (s *viewState) activePageHeader() pageHeaderSpec {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		return pageHeaderSpec{title: s.loadingPageTitle()}
	}
	switch page {
	case "chat":
		if !s.hasRunningChatTargets() {
			return s.servicesPageHeader()
		}
		return s.chatPageHeader()
	case "services":
		return s.servicesPageHeader()
	case "models":
		return s.assetPageHeader("nav.models")
	case "engines":
		return s.assetPageHeader("nav.engines")
	case "benchmarks":
		return s.benchmarksPageHeader()
	case "reports":
		return s.reportsPageHeader()
	case "leaderboard":
		return s.leaderboardPageHeader()
	case "space":
		return s.spacePageHeader()
	case "settings":
		return pageHeaderSpec{title: tr("nav.settings")}
	default:
		return s.overviewPageHeader()
	}
}

func (s *viewState) loadingPageTitle() string {
	switch page := canonicalPageID(s.selected); page {
	case "benchmarks":
		return tr(pick(s.detailID != "", "shell.page.run_detail", "nav.benchmarks"))
	case "chat":
		return tr("chat.nav.label")
	case "space":
		return tr("community.space.title")
	case "settings":
		return tr("nav.settings")
	default:
		for _, n := range navigation {
			if n.id == page {
				return tr(n.labelKey)
			}
		}
		return tr("shell.loading.getting_started")
	}
}

func (s *viewState) remoteNodeHeaderBadges(node core.NodeSnapshot) func() {
	return func() {
		statusText, statusKind := s.nodeStatusBadge(node)
		tight := compactForWidth(max(float32(320), s.shellContentAreaWidth()), 540)
		nb := smBadge(s.nodeName(node), design.StateNeutral, badgeSoft)
		if tight {
			nb.Style(style.MaxWidth(120))
		}
		b := adaptiveStatusBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: badgeDot}, tight)
		if !tight {
			b.Style(style.MinWidth(nodeStatusBadgeMinWidth()))
		}
	}
}

func (s *viewState) headerStartModelButton(isRemote bool) {
	canOpen, tipKey := s.activeLauncherStatus()
	tip := pick(tipKey != "", tr(tipKey), "")
	design.WithDisabledTooltip(tip, func() ui.Element {
		return headerPrimaryCTAButton(remixicon.Plus, tr("common.action.start_model"), "").Disabled(!canOpen || (!isRemote && s.serveProbing) || s.busy)
	}).OnClick(func() { s.openServiceParamsDrawerForNew(); s.notify() })
}

func (s *viewState) servicesPageHeader() pageHeaderSpec {
	isRemote, node := s.remoteView(), s.activeNode()
	spec := pageHeaderSpec{title: tr("nav.services"), actions: func() { s.headerStartModelButton(isRemote) }}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(node)
	}
	return spec
}

func (s *viewState) assetPageHeader(titleKey string) pageHeaderSpec {
	isRemote, node, reg := s.remoteView(), s.activeNode(), s.activeRegistry()
	spec := pageHeaderSpec{title: tr(titleKey)}
	if isRemote {
		spec.badges = s.remoteNodeHeaderBadges(node)
		spec.actions = func() {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).OnClick(func() { s.probeNodes(node.Record.NodeID, true); s.notify() })
			headerPlainIconButton(remixicon.Eye, tr("nodes.action.config")).OnClick(func() { s.openNodeConfig(node.Record.NodeID); s.notify() })
		}
		return spec
	}
	spec.actions = func() {
		headerRefreshIconButton(tr("models.action.rescan"), reg.Refreshing || s.refreshing).Disabled(s.busy || reg.Refreshing || s.refreshing).OnClick(func() { s.refreshAssetsAction(); s.notify() })
		headerPlainIconButton(remixicon.Settings, tr("downloads.page.settings")).OnClick(func() { s.openGeneralSettings(); s.notify() })
	}
	return spec
}

func (s *viewState) localBenchFlowTitle() string {
	return tr(pick(s.localSpeedCurrent() != nil, "common.context_speed", "dashboard.title"))
}

func (s *viewState) benchmarksPageHeader() pageHeaderSpec {
	if s.detailID != "" {
		return pageHeaderSpec{title: tr("shell.page.run_detail")}
	}
	if s.remoteView() {
		if s.benchFlowOpen {
			node := s.activeNode()
			isSpeed := s.speed != nil && s.speed.current != nil && s.speed.current.nodeID == node.Record.NodeID
			return pageHeaderSpec{title: tr(pick(isSpeed, "common.context_speed", "dashboard.title")), badges: s.remoteNodeHeaderBadges(node)}
		}
		if s.openedSweepID() != "" {
			return s.sweepResultPageHeader()
		}
		return s.benchmarksListPageHeader()
	}
	if s.newTaskPending {
		return pageHeaderSpec{title: s.localBenchFlowTitle()}
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		return s.sweepResultPageHeader()
	}
	if s.benchFlowOpen && !s.environmentMissing() {
		return pageHeaderSpec{
			title: s.localBenchFlowTitle(),
			actions: func() {
				headerPlainIconButton(remixicon.History, tr("reports.tab.history")).OnClick(func() {
					s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = true, false, benchmarksTabHistory
					s.notify()
				})
			},
		}
	}
	return s.benchmarksListPageHeader()
}

func (s *viewState) headerNewBenchmarkCTA(label string, onLocal, onRemote func()) {
	tip, onClick := s.benchmarkCreateAction(design.ContextLocale(), onLocal, onRemote)
	btn := design.WithDisabledTooltip(tip, func() ui.Element { return headerPrimaryCTAButton(remixicon.Plus, label, "").Disabled(tip != "") })
	if tip == "" && onClick != nil {
		btn.OnClick(func() { onClick(); s.notify() })
	}
}

func (s *viewState) headerShareCardButton(enabled bool, build func() shareCardSpec) {
	ui.Box().Key("header-share-card-btn").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
		headerPlainIconButton(remixicon.Share, tr("share_card.action.export")).Disabled(!enabled).OnClick(func() {
			if enabled {
				s.openShareCard(build())
				s.notify()
			}
		})
	})
}

func (s *viewState) benchmarksListPageHeader() pageHeaderSpec {
	spec := pageHeaderSpec{title: tr("nav.benchmarks")}
	if s.remoteView() {
		spec.badges = s.remoteNodeHeaderBadges(s.activeNode())
	}
	spec.actions = func() {
		if s.hasActiveBenchmarkFlow() {
			ui.Row().Key("bench-open-flow-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
				headerPlainIconButton(remixicon.Play, tr("benchmarks.action.open_flow")).OnClick(func() { s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks; s.notify() })
				headerActionDivider()
			})
		}
		s.headerNewBenchmarkCTA(tr("benchmarks.action.new"), s.newBenchmark, s.openRemoteNewBenchmark)
	}
	return spec
}

func (s *viewState) sweepResultPageHeader() pageHeaderSpec {
	r := s.sweepResultUI()
	rec, ok := s.findSweepRecord(r.openedID)
	if r.loadError != nil || !ok {
		return pageHeaderSpec{title: tr("sweep.tab")}
	}
	return pageHeaderSpec{
		title: sweepRecordTitleFor(rec),
		badges: func() {
			tight := compactForWidth(max(float32(320), s.shellContentAreaWidth()), 540)
			if node, ok := s.findNode(rec.NodeID); ok && rec.NodeID != core.LocalNodeID {
				b := smBadge(s.nodeName(node), design.StateNeutral, badgeSoft)
				if tight {
					b.Style(style.MaxWidth(120))
				}
			}
			b := adaptiveStatusBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeOptions{Size: design.SizeSM, Style: badgeDot}, tight)
			if !tight {
				b.Style(style.MinWidth(sweepStateBadgeMinWidth()))
			}
		},
		actions: func() {
			hasDone := slices.ContainsFunc(rec.Items, func(it core.SweepItem) bool { return it.Status == core.SweepItemDone && it.Metrics != nil })
			s.headerShareCardButton(hasDone, func() shareCardSpec { return buildSweepShareCard(design.ContextLocale(), rec) })
			switch {
			case rec.State == core.SweepStateRunning || r.continuingID == rec.ID:
				ui.Row().Key("sweep-header-cancel-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
					headerActionDivider()
					headerDangerIconButton(remixicon.Square, tr("sweep.action.cancel")).Disabled(r.cancellingID == rec.ID).OnClick(func() { s.cancelSweep(rec.ID); s.notify() })
				})
			case rec.State == core.SweepStateInterrupted:
				ui.Row().Key("sweep-header-continue-action").Style(style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
					headerActionDivider()
					headerPrimaryCTAButton(remixicon.Play, tr("sweep.action.continue"), "").Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).OnClick(func() { s.continueSweep(rec.ID, false); s.notify() })
				})
			}
		},
	}
}

func (s *viewState) reportsPageHeader() pageHeaderSpec {
	if s.nodes.compareOpen {
		return pageHeaderSpec{
			title: tr("nodes.compare.title"),
			actions: func() {
				cmpData := s.nodes.comparison
				s.headerShareCardButton(cmpData != nil && !s.nodes.compareLoading && s.nodes.compareErr == nil, func() shareCardSpec { return buildCompareShareCard(design.ContextLocale(), cmpData) })
				headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).Disabled(s.nodes.compareLoading || len(s.reportSummaries()) < 2).OnClick(func() { s.openReportComparePicker(); s.notify() })
			},
		}
	}
	if s.speed != nil && s.speed.opened != nil {
		r := s.speed.opened
		return pageHeaderSpec{
			title: tr("speed.result.title"),
			actions: func() {
				s.headerShareCardButton(r.summary != nil || len(r.samples) > 0, func() shareCardSpec {
					return buildSpeedShareCard(design.ContextLocale(), r, s.shareCardHardwareForNode(r.nodeID))
				})
				headerPlainIconButton(remixicon.RotateCw, tr("speed.action.new_with_combo")).Disabled(s.busy).OnClick(func() { s.newSpeedTask(r); s.notify() })
			},
		}
	}
	if s.openedReport != nil {
		report := s.openedReport
		ref := report.reference
		title := trf("reports.detail.title_with_id", "id", displayName(ref))
		loaded := !report.loading && report.failure == nil && report.index != nil && len(report.index.Runs) > 0
		if loaded {
			title = reportModel(report.index.Runs[report.run])
		}
		sweepID := s.findSweepIDForOpenedReport()
		return pageHeaderSpec{
			title: title,
			actions: func() {
				s.headerShareCardButton(loaded, func() shareCardSpec {
					nodeID := core.LocalNodeID
					if rNode, _, ok := remoteReportReferenceParts(ref); ok {
						nodeID = rNode
					}
					return buildBatchReportShareCard(design.ContextLocale(), report.index.Runs, report.run, s.shareCardHardwareForNode(nodeID))
				})
				if sweepID != "" {
					ui.Box().Key("report-open-batch-action").Style(style.NoShrink(true), collapseTransition()).Children(func() {
						headerPlainIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).OnClick(func() { s.openSweepFromReports(sweepID, ref); s.notify() })
					})
				}
				var run core.ReportRun
				canRun := false
				if loaded {
					run = report.index.Runs[report.run]
					canRun = s.canRunReportRun(ref, run)
				}
				headerActionDivider()
				headerPrimaryCTAButton(remixicon.Play, tr("common.action.run_with_config"), "").Disabled(!canRun).OnClick(func() {
					if canRun {
						s.openServiceParamsFromReportRun(ref, run)
						s.notify()
					}
				})
			},
		}
	}
	spec := pageHeaderSpec{title: tr("nav.reports")}
	switch s.reportsTab {
	case reportsTabList:
		spec.actions = func() {
			if len(s.sweeps) > 0 {
				ui.Row().Key("reports-view-batches-action").Style(style.Align(style.Center), collapseTransition()).Children(func() {
					headerPlainIconButton(remixicon.SlidersHorizontal, tr("reports.action.view_batches")).OnClick(func() { s.reportsTab = reportsTabSweeps; s.notify() })
				})
			}
			headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).Disabled(len(s.reportSummaries()) < 2).OnClick(func() { s.openReportComparePicker(); s.notify() })
			headerActionDivider()
			headerPrimaryCTAButton(remixicon.Plus, tr("reports.dialog.create"), tr("reports.action.create_from_history")).OnClick(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false; s.notify() })
		}
	case reportsTabSweeps:
		spec.actions = func() {
			headerRefreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(func() { s.refreshAction(); s.notify() })
			headerActionDivider()
			s.headerNewBenchmarkCTA(tr("sweep.action.start"), s.openNewSweepBenchmark, s.openNewSweepBenchmark)
		}
	}
	return spec
}

// --- Sidebar Status Popovers & Notification Bell ---

type queueActivity struct{ running, waiting int }

func (q queueActivity) active() bool { return q.running+q.waiting > 0 }

func (s *viewState) runtimeQueueState(rt core.NodeRuntimeSlice) (q queueActivity, activeTasks []core.RunTask) {
	var localSpeed *speedTask
	if !rt.IsRemote {
		localSpeed = s.localSpeedCurrent()
	}
	speedListed := false
	for _, task := range rt.Tasks {
		if terminal(task.State) {
			continue
		}
		activeTasks = append(activeTasks, task)
		if task.Queued || task.State == "queued" {
			q.waiting++
		} else {
			q.running++
		}
		speedListed = speedListed || (localSpeed != nil && task.TaskId == localSpeed.id)
	}
	if !speedListed && localSpeed != nil && localSpeed.active() {
		if localSpeed.stage == speedQueued {
			q.waiting++
		} else {
			q.running++
		}
	}
	return q, activeTasks
}

func (s *viewState) queueActivity() queueActivity {
	if s.nodeReadAPI() != nil {
		if snap, ok := s.runtimeRead.guard.CurrentFor(core.LocalNodeID); ok {
			q, _ := s.runtimeQueueState(snap)
			return q
		}
	}
	q, _ := s.runtimeQueueState(core.ProjectLocalRuntimeSlice(core.LocalNodeID, s.managedServices, s.engineState, s.localExitedNotices(), s.tasks))
	return q
}

type sidebarStatusSpec struct {
	key, label, ariaLabel, badgeText string
	dot, dotPulse, highlight         bool
	kind                             design.StateKind
	progress                         float64
	popWidth                         float32
	leading                          func()
	leadingWith                      func(hovered bool)
	onClick                          func()
	open                             *bool
	pop                              func(close func())
}

func (s *viewState) closeSidebarPopoversExcept(keep *bool) {
	for _, flag := range []*bool{
		&s.sidebarEnvOpen, &s.libraryHwExpanded, &s.sidebarServiceOpen, &s.sidebarQueueOpen,
		&s.sidebarDownloadOpen, &s.nodes.tunnelsOpen, &s.notifications().bellOpen,
	} {
		if flag != keep {
			*flag = false
		}
	}
}

func (s *viewState) sidebarStatusArea() {
	s.sidebarEnvironmentRow()
	s.sidebarHardwareRow()
	s.sidebarServiceRow()
	s.sidebarQueueRow()
	s.sidebarDownloadRow()
	s.sidebarTunnelRow()
}

func (s *viewState) sidebarServiceRow() {
	if s.remoteView() {
		s.sidebarRemoteServiceRow()
		return
	}
	q, active, exited := s.queueActivity(), s.activeManagedServices(), s.effectiveExitedNotices()
	state := cmp.Or(s.engineState.State, "stopped")
	if len(active) > 0 {
		state = active[0].State
	} else if (state == "stopped" || state == "failed") && len(s.pendingStandalonePreparations()) > 0 {
		state = "starting"
	}
	exitedAlert := len(exited) > 0 && len(active) == 0
	runningLike := len(active) > 0 || state == "running" || state == "starting" || state == "stopping"
	kind, highlight, label, badgeText := engineStateKind(state), false, "", ""
	var onClick func()
	switch {
	case exitedAlert:
		kind, highlight = design.StateDanger, true
		label = pick(len(exited) > 1, trf("sidebar.status.services_exited_count", "count", len(exited)), tr("sidebar.status.service_exited"))
		onClick = func() { s.navigateTo("services", "") }
		if len(exited) > 1 {
			badgeText = fmt.Sprintf("%d", len(exited))
		}
	case len(active) > 1:
		kind, label, badgeText = design.StateSuccess, trf("sidebar.status.services_running_count", "count", len(active)), fmt.Sprintf("%d", len(active))
	default:
		switch state {
		case "running", "starting", "stopping":
			label = tr("sidebar.status.service_" + state)
		case "orphaned", "failed":
			label, highlight = tr("sidebar.status.service_"+state), true
		default:
			label = tr("sidebar.status.service_idle")
		}
	}
	aria := pick(exitedAlert || len(active) > 1, label, trf("shell.header.engine_label", "status", stateLabelFor(design.ContextLocale(), state)))
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-engine-status", label: label, ariaLabel: aria, badgeText: badgeText,
		dot: !exitedAlert && badgeText == "" && runningLike, dotPulse: !exitedAlert && runningLike,
		kind: kind, highlight: highlight, progress: -1, popWidth: currentTheme().Space(92), onClick: onClick,
		leadingWith: func(hovered bool) {
			t := design.TokensOf()
			if exitedAlert || state == "failed" || state == "orphaned" {
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(t.State.ForKind(kind))).Role(ui.RoleNone)
				return
			}
			design.Icon(remixicon.Server).Style(style.Width(15), style.Height(15), style.TextColor(pick(hovered || runningLike, t.Color.FgPrimary, t.Color.FgSecondary)), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary))).Role(ui.RoleNone)
		},
		open: &s.sidebarServiceOpen,
		pop: func(close func()) {
			t := design.TokensOf()
			ui.Column().Key("sidebar-service-pop-body").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
				if len(active) > 1 || (len(active) == 1 && active[0].Origin == core.EngineOriginStandalone) {
					s.sidebarManagedServicesPopover(active, q.active(), close)
				} else {
					s.engineStatusPanel(q.active(), close)
				}
				ui.Box().Key("sidebar-service-open-btn").Style(style.AlignSelf(style.Start), siblingPositionTransition()).Children(func() {
					button(tr("sidebar.status.open_services")).Style(style.AlignSelf(style.Start)).OnClick(func() { s.navigateTo("services", ""); close(); s.notify() })
				})
			})
		},
	})
}

func (s *viewState) sidebarManagedServicesPopover(active []core.EngineState, runActive bool, close func()) {
	t, title := design.TokensOf(), trf("sidebar.popover.title", "count", len(active))
	vStack(t.Space.Rel.Tight, func() {
		heading(title, 3)
		verticalFadeScrollBleed("sidebar-svc-list", 320, title, t.Card.Padding, func() {
			staggerColumn("sidebar-status-services-list", 0, func(items *design.StaggerList) {
				for idx, svc := range active {
					idx, svc := idx, svc
					items.Item("sidebar-svc-"+serviceKey(svc), func() {
						modelName := s.serviceModelTitle(svc)
						uiURL, canOpen, _ := serviceWebUIInfo(svc)
						_, hasEndpoint := serviceEndpointDisplay(svc)
						ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
							if idx > 0 {
								cardDivider()
							}
							ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, 0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
								hRow(t.Space.Rel.Atomic, func() {
									truncTextMiddle(modelName, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
									if svc.LANAccess {
										smBadge(tr("services.card.badge.lan"), design.StateWarning, badgeSoft)
									}
									if svc.Port > 0 {
										captionNum(fmt.Sprintf(":%d", svc.Port)).Style(style.SingleLine(true), style.NoShrink(true))
									}
								}).Style(style.MinWidth(0))
								design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
									if canOpen {
										outlineIconButton(remixicon.ExternalLink, tr("common.web_ui")).Label(tr("common.web_ui") + " · " + modelName).OnClick(func() { s.openEngineWebUI(uiURL); s.notify() })
									}
									if hasEndpoint {
										outlineIconButton(remixicon.Copy, tr("common.copy")).Label(tr("common.copy") + " · " + modelName).OnClick(func() { s.copyServiceEndpoint(svc); s.notify() })
									}
									ui.Box().Style(style.Grow(1))
									dangerIconButton(remixicon.Square, tr("common.stop")).Label(tr("common.stop") + " · " + modelName).Disabled(!s.serviceStopEnabled(svc, runActive)).
										OnClick(func() {
											opt := destructiveOption{kind: destructiveStopEngine, id: "header"}
											if svc.ServiceID != "" {
												opt = destructiveOption{kind: destructiveStopService, id: svc.ServiceID}
											}
											s.pendingDestructive = s.destructiveRequestFor(opt)
											close()
											s.notify()
										})
								})
							})
						})
					})
				}
			})
		})
	})
}

func sidebarQueueBadgeMinWidth(current string) float32 {
	t, fs := design.TokensOf(), currentTheme().Rem(.86)
	var maxW float32
	for _, sample := range []string{current, tr("sidebar.status.queue_preparing"), trf("sidebar.status.queue_running", "running", 99), trf("sidebar.status.queue_running_waiting", "running", 99, "waiting", 99)} {
		maxW = max(maxW, tabularSampleWidth(sample, fs, 400))
	}
	return maxW + t.Space.Rel.Tight*2 + 2
}

func sidebarQueueTaskStatusMinWidth() float32 {
	c, t, loc := ui.Current(), design.TokensOf(), design.ContextLocale()
	var maxW float32
	for _, sample := range []string{
		stateLabelFor(loc, "starting"), stateLabelFor(loc, "running"), stateLabelFor(loc, "cancelling"),
		l10n.T(loc, "common.task.queued"), l10n.T(loc, "common.task.prep.switching_service"),
		l10n.T(loc, "common.task.prep.starting_engine"), l10n.T(loc, "common.task.prep.binding"),
	} {
		maxW = max(maxW, tabularSampleWidth(sample, t.Type.Caption, 400))
	}
	return min(maxW, max(float32(108), c.Theme().Space(30)))
}

func (s *viewState) sidebarQueueRow() {
	c, rt := ui.Current(), s.activeRuntimeSlice()
	q, activeTasks := s.runtimeQueueState(rt)
	preparing := !rt.IsRemote && s.busy
	if !design.MotionInstant() {
		if host := c.Root(); host.Valid() {
			preparing = delayedVisible(host, "sidebar-queue-preparing", preparing)
		}
	}
	if !q.active() && !preparing {
		return
	}
	label := tr("sidebar.status.queue_preparing")
	if q.running+q.waiting > 0 {
		label = pick(q.waiting > 0, trf("sidebar.status.queue_running_waiting", "running", q.running, "waiting", q.waiting), trf("sidebar.status.queue_running", "running", q.running))
	}
	s.sidebarStatusRow(sidebarStatusSpec{
		key: pick(rt.IsRemote, "sidebar-remote-queue-status", "sidebar-queue-status"), label: label, ariaLabel: label,
		badgeText: pick(q.running+q.waiting > 0, fmt.Sprintf("%d", q.running+q.waiting), ""), kind: design.StateActive, progress: -1,
		leading: func() { sidebarQueueLeading((rt.Online && q.running > 0) || preparing) },
		open:    &s.sidebarQueueOpen,
		pop: func(close func()) {
			t, statusMinW, queueTitle := design.TokensOf(), sidebarQueueTaskStatusMinWidth(), tr("shell.header.task_queue")
			vStack(t.Space.Rel.Tight, func() {
				hRow(t.Space.Rel.Tight, func() {
					heading(queueTitle, 3).Style(style.Grow(1), style.MinWidth(0))
					smBadge(label, design.StateActive, badgeSoft).Style(style.MinWidth(sidebarQueueBadgeMinWidth(label)))
				})
				verticalFadeScrollBleed("sidebar-queue-list", 320, queueTitle, t.Card.Padding, func() {
					staggerColumn("sidebar-status-queue-list", 0, func(qItems *design.StaggerList) {
						for idx, raw := range activeTasks {
							idx, task := idx, raw
							qItems.Item("sidebar-queue-"+task.TaskId, func() {
								ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
									if idx > 0 {
										cardDivider()
									}
									isRunning := rt.Online && !task.Queued && task.State != "queued"
									title := tr("common.context_speed")
									if rt.IsRemote {
										task = s.effectiveLiveTask(s.enrichTaskForDisplay(task))
										title = benchmarkTaskTitle(task)
									} else if task.Bundle != nil {
										title = *task.Bundle
									}
									ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
										queueTaskIndicator(isRunning)
										truncTextMiddle(title, t.Type.Caption, 400, t.Color.FgPrimary, false).Style(style.Grow(1))
										statusLabel := taskLabelFor(design.ContextLocale(), task)
										ui.Box().Style(style.Width(statusMinW), style.NoShrink(true), style.Align(style.End), style.Justify(style.Center)).Children(func() {
											el := ui.Text(statusLabel).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
											design.TooltipIfTruncated(el, statusLabel, statusLabel, t.Type.Caption, false)
										})
									})
								})
							})
						}
					})
				})
				outlineButton(tr("sidebar.status.open_benchmarks")).Style(style.AlignSelf(style.Start)).OnClick(func() { s.navigateTo("benchmarks", ""); close(); s.notify() })
			})
		},
	})
}

func (s *viewState) sidebarDownloadRow() {
	n := s.activeDownloadCount()
	if n <= 0 {
		return
	}
	label, pct := trf("sidebar.status.downloads_active", "count", n), s.activeDownloadProgress()
	tip := pick(pct >= 0, fmt.Sprintf("%s · %d%%", label, int(pct*100)), label)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-download-status", label: tip, ariaLabel: label, badgeText: fmt.Sprintf("%d", n), kind: design.StateActive, progress: pct,
		leading: func() {
			design.Icon(remixicon.Download).Style(style.Width(15), style.Height(15), style.TextColor(design.TokensOf().State.ForKind(design.StateActive))).Role(ui.RoleNone)
		},
		open: &s.sidebarDownloadOpen,
		pop: func(close func()) {
			ui.Text(label)
			button(tr("sidebar.status.open_downloads")).Style(style.AlignSelf(style.Start)).OnClick(func() { s.navigateTo(s.downloadsPage(), ""); close(); s.notify() })
		},
	})
}

func (s *viewState) activeDownloadProgress() float64 {
	var total, done int64
	for _, task := range s.downloads {
		if task.State == "downloading" && task.TotalBytes != nil && *task.TotalBytes > 0 {
			total += *task.TotalBytes
			done += task.DownloadedBytes
		}
	}
	if total <= 0 {
		return -1
	}
	return max(0.0, min(1.0, float64(done)/float64(total)))
}

func (s *viewState) sidebarStatusRow(sp sidebarStatusSpec) {
	t, theme := design.TokensOf(), currentTheme()
	aria, tip := cmp.Or(sp.ariaLabel, sp.label), cmp.Or(sp.label, sp.ariaLabel)
	isOpen := sp.open != nil && *sp.open
	anchor := ui.Box().Key(sp.key).Group().Style(style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), collapseTransition()).
		Role(ui.RoleButton).Focusable().Label(aria)
	scale := design.StateScale(sp.kind)
	switch {
	case sp.highlight:
		anchor.Style(style.Background(scale.SubtleBg))
	case isOpen:
		anchor.Style(style.Background(t.Color.SurfaceHover))
	default:
		anchor.Style(style.Hover(style.Background(t.Color.SurfaceHover)))
	}
	anchor.Style(style.Pressed(style.Background(t.Color.SurfacePressed)))
	anchor.OnClick(func() {
		if sp.onClick != nil {
			s.closeSidebarPopoversExcept(nil)
			sp.onClick()
		} else if sp.open != nil && sp.pop != nil {
			next := !*sp.open
			s.closeSidebarPopoversExcept(sp.open)
			*sp.open = next
		}
		s.notify()
	})
	anchor.Children(func() {
		if sp.leadingWith != nil {
			sp.leadingWith(isOpen)
		} else if sp.leading != nil {
			sp.leading()
		}
		if sp.badgeText != "" {
			badgeBg := scale.Solid
			if badgeBg.A == 0 {
				badgeBg = t.State.ForKind(sp.kind)
			}
			ui.Box().Style(style.Position(style.Absolute), style.Top(1), style.Right(1), style.MinWidth(14), style.MinHeight(max(float32(14), theme.Rem(1.1))), style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(badgeBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(sp.badgeText).Style(style.FontSize(theme.Rem(.68)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(solidContrastFg(badgeBg)), style.SingleLine(true))
			})
		} else if sp.dot {
			renderPulsingCornerDot("sidebar-status-dot-"+sp.key, 7, 4, t.State.ForKind(sp.kind), sp.dotPulse, 0.55)
		}
		if sp.progress >= 0 {
			ui.Box().Style(style.Position(style.Absolute), style.Left(4), style.Right(4), style.Bottom(2)).Children(func() { progressBar(sp.progress, sp.label).Style(style.Height(2)) })
		}
	})
	if !isOpen {
		design.Tooltip(anchor, tip)
	}
	if sp.open != nil && sp.pop != nil {
		width := cmp.Or(sp.popWidth, theme.Space(78))
		studioPopover(anchor, sp.open, popoverMotion{kind: design.MotionSubmenu, width: width}, func(panel ui.Element) {
			panel.Style(style.Margin(0, 0, 0, t.Space.Rel.Group), style.Width(width), style.MaxWidth(style.Percent(100))).Label(trf("shell.header.status_panel_label", "label", aria))
			popoverBody(panel, func() { sp.pop(func() { *sp.open = false; notifyActiveView() }) })
		})
	}
}

func (s *viewState) notificationBell(maxCanvasWidth float32) {
	t, theme, nc := design.TokensOf(), currentTheme(), s.notifications()
	unread := s.visibleAttentionUnreadCount()
	label := pick(unread > 0, trf("notif.bell_unread", "count", unread), tr("notif.title"))
	ui.Column().Key("notification-bell").Style(style.NoShrink(true)).Children(func() {
		attrs := []style.Attr{
			style.Width(sidebarFooterIconSize), style.Height(sidebarFooterIconSize), style.Radius(t.Radius.Control),
			style.Align(style.Center), style.Justify(style.Center),
			style.Hover(style.Background(style.Palette.Text.Alpha(0.08))), style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))),
		}
		if nc.bellOpen {
			attrs = append(attrs, style.Background(style.Palette.Text.Alpha(0.10)))
		}
		hoveredSig := ui.NewSignal(false)
		anchor := ui.ButtonBase().Style(attrs...).Label(label).OnHover(hoveredSig.Set)
		anchor.Children(func() {
			ui.Dynamic(func() {
				design.Icon(remixicon.Bell).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(pick(unread > 0 || nc.bellOpen || hoveredSig.Get(), t.Color.FgPrimary, t.Color.FgSecondary))).Role(ui.RoleNone)
			})
			if unread > 0 {
				badgeBg := firstColor(design.PaletteFor(theme.Dark).Buttons.DangerSolid, t.Color.Danger.Solid)
				ui.Box().Style(style.Position(style.Absolute), style.Top(1), style.Right(1), style.MinWidth(14), style.Height(14), style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(badgeBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(pick(unread > 99, "99+", fmt.Sprintf("%d", unread))).Style(style.FontSize(theme.Rem(.68)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(solidContrastFg(badgeBg)), style.SingleLine(true))
				})
			}
		})
		anchor.OnClick(func() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
			if next {
				nc.markPassiveRead()
				s.syncWindowTitle()
			}
			s.notify()
		})
		if !nc.bellOpen {
			design.Tooltip(anchor, label)
		}
		popWidth := float32(344)
		if maxCanvasWidth > 0 {
			popWidth = min(popWidth, max(float32(200), maxCanvasWidth))
		}
		studioPopover(anchor, &nc.bellOpen, popoverMotion{kind: design.MotionSubmenu, width: popWidth}, func(panel ui.Element) {
			panel.Style(style.Margin(0, 0, 0, t.Space.Rel.Group), style.Padding(0), style.Gap(0), style.Width(popWidth), style.MaxWidth(style.Percent(100))).Label(tr("notif.list_label"))
			popoverBody(panel, func() { s.notificationInboxPanel() })
		}, ui.Placement{Side: ui.SideRight, Align: style.End, EdgeMargin: t.Space.Rel.Group})
	})
}

func (s *viewState) notificationInboxPanel() {
	t, inbox := design.TokensOf(), s.notifications().inboxItems()
	ui.Column().Key("notif-inbox-panel").Style(style.Width(style.Fill), style.MinHeight(140), sizeHeightTransition()).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			titleText := tr("notif.title")
			el := ui.Text(titleText).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(3)
			design.TooltipIfTruncated(el, titleText, titleText, t.Type.Body, true)
			if len(inbox) > 0 {
				inlineButton(design.ButtonGhost, tr("notif.mark_all_read")).OnClick(func() { s.markAllNotificationsRead(); s.notify() })
			}
		}).Style(style.MinHeight(t.Control.SM), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))
		cardDivider()
		if len(inbox) == 0 {
			ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Page, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Box().Style(style.Width(36), style.Height(36), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(remixicon.Bell).Style(style.Width(16), style.Height(16), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				})
				secondaryCaption(tr("notif.empty"))
			})
			return
		}
		scrollHost := ui.Column().Key("notif-inbox-scroll-host").Style(style.Width(style.Fill), style.MaxHeight(380))
		var scrollSt *ui.ScrollState
		if slot := pageWindowState("notif-inbox-scroll-state", ui.NewScrollState); slot != nil {
			scrollSt = *slot
		}
		if scrollSt == nil {
			scrollSt = ui.NewScrollState()
		}
		scrollHost.Children(func() {
			sc := ui.ScrollView().Key("notif-inbox-scroll").Style(style.Width(style.Fill), style.MaxHeight(380)).TrackScroll(scrollSt).Scrollbars(false)
			ui.Effect(func() {
				y, maxY, hostH := scrollSt.Y(), scrollSt.MaxY(), cmp.Or(scrollHost.Size().Get().Height, float32(380))
				if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, min(float32(0.14), max(float32(0.04), 18/hostH))); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			now, rowPadX := time.Now(), max(t.Space.Inset.Surface, scrollbarGutter)
			anchors := make([]scrollGroupAnchor, 0, len(inbox))
			sc.Children(func() {
				staggerColumn("sidebar-notifications-list", 0, func(items *design.StaggerList) {
					for idx, item := range inbox {
						idx, item := idx, item
						lbl := recencyGroupLabel(now, item.CreatedAt)
						items.Item("inbox-"+item.ID, func() {
							rowAttrs := []style.Attr{style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX, rowPadX)}
							if !item.Read && notificationIsAttention(item.Kind, item.NeedsDecision) {
								rowAttrs = append(rowAttrs, style.Background(t.Color.Sunken))
							}
							var rowEl ui.Element
							ui.Column().Style(style.Width(style.Fill), style.Gap(0)).Children(func() {
								if idx > 0 {
									cardDivider()
								}
								rowEl = ui.Box().Style(rowAttrs...)
								rowEl.Children(func() { s.notificationCardInner(item, false) })
							})
							if lbl != "" {
								anchors = append(anchors, scrollGroupAnchor{label: lbl, target: rowEl})
							}
						})
					}
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{
				Key: "notif-inbox", Scroll: scrollSt, Vertical: true, SurfaceColor: t.Color.Elevated, GroupLabel: buildGroupLabelLookup(sc, scrollSt.Y, anchors),
			})
		})
	})
}

// --- App Self-Update Badge, Settings Row & Dialog ---

var openUpdatePathFunc = core.OpenPathInOS

func updateBadgePresentationFor(locale string, st core.UpdateState) (string, design.StateKind, func() *ui.SVG, bool) {
	ver := ""
	if st.Release != nil {
		ver = st.Release.Version
	}
	switch st.State {
	case core.UpdateAvailable:
		if ver == "" {
			return l10n.T(locale, "update.badge.available"), design.StateActive, remixicon.ArrowUp, false
		}
		return l10n.Tf(locale, "update.badge.available_version", "version", ver), design.StateActive, remixicon.ArrowUp, false
	case core.UpdateDownloading:
		if st.TotalBytes != nil && *st.TotalBytes > 0 && st.DownloadedBytes >= 0 {
			return l10n.Tf(locale, "update.badge.downloading_pct", "pct", fmt.Sprintf("%.0f", min(100.0, float64(st.DownloadedBytes)*100/float64(*st.TotalBytes)))), design.StateActive, remixicon.Download, true
		}
		return l10n.T(locale, "update.badge.downloading"), design.StateActive, remixicon.Download, true
	case core.UpdateVerifying:
		return l10n.T(locale, "update.badge.verifying"), design.StateActive, remixicon.RefreshCw, true
	case core.UpdateApplying:
		return l10n.T(locale, "update.badge.applying"), design.StateActive, remixicon.RefreshCw, true
	case core.UpdateError:
		if st.Release != nil {
			return l10n.T(locale, "update.badge.error"), design.StateDanger, remixicon.CircleAlert, false
		}
	}
	return "", design.StateNeutral, remixicon.Info, false
}

func updateSettingsStatusFor(locale string, st core.UpdateState) (string, design.StateKind) {
	switch st.State {
	case core.UpdateChecking:
		if st.ManualCheck {
			return l10n.T(locale, "update.status.checking"), design.StateActive
		}
	case core.UpdateUpToDate:
		return l10n.T(locale, "update.status.up_to_date"), design.StateSuccess
	case core.UpdateAvailable:
		if st.Release != nil {
			return l10n.Tf(locale, "update.status.available_version", "version", st.Release.Version), design.StateActive
		}
		return l10n.T(locale, "update.badge.available"), design.StateActive
	case core.UpdateDownloading:
		return l10n.Tf(locale, "update.status.downloading", "progress", formatUpdateProgress(st)), design.StateActive
	case core.UpdateVerifying:
		return l10n.T(locale, "update.status.verifying"), design.StateActive
	case core.UpdateReadyToApply:
		if st.Release != nil {
			return l10n.Tf(locale, "update.status.ready_version", "version", st.Release.Version), design.StateSuccess
		}
		return l10n.T(locale, "update.status.ready"), design.StateSuccess
	case core.UpdateApplying:
		return l10n.T(locale, "update.status.applying"), design.StateActive
	case core.UpdateError:
		return cmp.Or(st.ErrorMessage, l10n.T(locale, "update.status.check_failed")), design.StateDanger
	}
	return "", design.StateNeutral
}

func isUpdateCheckError(code string) bool {
	switch code {
	case "update_check_failed", "update_network_error", "update_timeout", "update_rate_limited",
		"update_parse_failed", "update_invalid_proxy", "update_invalid_url", "update_version_invalid":
		return true
	}
	return false
}

func formatUpdateProgress(st core.UpdateState) string {
	done := formatBytes(&st.DownloadedBytes)
	if st.TotalBytes != nil && *st.TotalBytes > 0 {
		done += " / " + formatBytes(st.TotalBytes)
	}
	if st.BytesPerSecond != nil && *st.BytesPerSecond > 0 {
		bps := int64(*st.BytesPerSecond)
		done += " · " + formatBytes(&bps) + "/s"
	}
	return done
}

func formatUpdateWorkloadWarningFor(locale string, w core.UpdateActiveWorkloads) string {
	switch {
	case w.ActiveRuns > 0 && w.ActiveDownloads > 0:
		return l10n.Tf(locale, "update.workload.both", "runs", w.ActiveRuns, "downloads", w.ActiveDownloads)
	case w.ActiveRuns > 0:
		return l10n.Tf(locale, "update.workload.runs_only", "runs", w.ActiveRuns)
	case w.ActiveDownloads > 0:
		return l10n.Tf(locale, "update.workload.downloads_only", "downloads", w.ActiveDownloads)
	default:
		return ""
	}
}

func updateReleaseURL(rel *core.UpdateRelease) string {
	if rel != nil {
		if raw := strings.TrimSpace(rel.ReleaseURL); strings.HasPrefix(raw, "https://") {
			return raw
		}
	}
	return ""
}

func updateChangelogURL(st core.UpdateState) string {
	return cmp.Or(updateReleaseURL(st.Release), core.DefaultReleasesURL)
}

func formatReleasePublishedDate(raw string) string {
	if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return parsed.UTC().Format("2006-01-02")
	}
	return ""
}

func updateRestartTooltipFor(locale string, st core.UpdateState) string {
	if st.Release != nil {
		if ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v"); ver != "" {
			return l10n.Tf(locale, "update.tooltip.restart_to_update_version", "version", ver)
		}
	}
	return l10n.T(locale, "update.tooltip.restart_to_update")
}

func (s *viewState) applyUpdateState(next core.UpdateState) {
	if next.State != "" && (s.updateState.State == "" || next.Seq >= s.updateState.Seq) {
		s.updateState = next
	}
}

func (s *viewState) currentUpdateState() core.UpdateState {
	st := s.updateState
	st.CurrentVersion, st.State = cmp.Or(st.CurrentVersion, core.Version), cmp.Or(st.State, core.UpdateIdle)
	return st
}

func (s *viewState) effectiveUpdateWorkloads() core.UpdateActiveWorkloads {
	w := s.updateState.Workloads
	if q := s.queueActivity(); q.active() {
		w.ActiveRuns = max(w.ActiveRuns, q.running+q.waiting)
	}
	w.ActiveDownloads = max(w.ActiveDownloads, s.activeDownloadCount())
	return w
}

func (s *viewState) activateReadyUpdateRestart() {
	if s.updateRPCBusy {
		return
	}
	if s.service != nil {
		s.updateState.Workloads = s.service.ActiveUpdateWorkloads()
	}
	if s.effectiveUpdateWorkloads().Any() {
		s.updateDialogOpen = true
		return
	}
	s.triggerUpdateApply(false)
}

func (s *viewState) triggerUpdateCheck() {
	if s.updateRPCBusy {
		return
	}
	fn := s.updateCheckFn
	if fn == nil && s.service != nil {
		fn = s.service.CheckForUpdate
	}
	if fn == nil {
		return
	}
	ctx := s.nodeContext()
	s.updateRPCBusy = true
	go func() {
		st, _ := fn(ctx)
		s.runOnUI(func() { s.updateRPCBusy = false; s.applyUpdateState(st) })
	}()
}

func (s *viewState) triggerUpdateStart() {
	fn := s.updateStartFn
	if fn == nil && s.service != nil {
		fn = s.service.StartOneClickUpdate
	}
	if fn != nil {
		fn()
	}
}

func (s *viewState) triggerUpdateCancel() {
	fn := s.updateCancelFn
	if fn == nil && s.service != nil {
		fn = s.service.CancelUpdate
	}
	if fn != nil {
		s.applyUpdateState(fn())
	}
}

func (s *viewState) triggerUpdateApply(confirmStop bool) {
	if s.updateRPCBusy {
		return
	}
	fn := s.updateApplyFn
	if fn == nil && s.service != nil {
		fn = s.service.ApplyUpdate
	}
	if fn == nil {
		return
	}
	ctx := s.nodeContext()
	s.updateRPCBusy = true
	go func() {
		st, err := fn(ctx, confirmStop)
		s.runOnUI(func() {
			s.updateRPCBusy = false
			s.applyUpdateState(st)
			if errors.Is(err, core.ErrUpdateWorkloadActive) || st.State == core.UpdateError {
				s.updateDialogOpen = true
			}
		})
	}()
}

func (s *viewState) triggerUpdateRetry() {
	if s.updateRPCBusy {
		return
	}
	st := s.currentUpdateState()
	if st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != "" && !isUpdateCheckError(st.ErrorCode) {
		s.triggerUpdateStart()
		return
	}
	s.triggerUpdateCheck()
}

func (s *viewState) openUpdateURL(rawURL string) {
	if rawURL = strings.TrimSpace(rawURL); strings.HasPrefix(rawURL, "https://") {
		ui.Current().OpenURLThen(rawURL, func(err error) {
			if err != nil {
				s.enqueueErrorToast(l10n.TR("update.toast.release_open_failed"))
			}
		})
	}
}

func (s *viewState) openUpdatePath(path string) {
	if strings.TrimSpace(path) != "" && openUpdatePathFunc(path) != nil {
		s.enqueueErrorToast(l10n.TR("update.toast.package_open_failed"))
	}
}

func updateDotSpec(st core.UpdateState) (dots.PatternName, float64, style.Color, bool) {
	t := design.TokensOf()
	switch st.State {
	case core.UpdateChecking:
		return dots.PatternRadar, 0, t.Color.Active.Solid, true
	case core.UpdateDownloading:
		if v := progressValue(st.DownloadedBytes, st.TotalBytes); v >= 0 {
			return dots.PatternProgressRing, v, t.Color.Active.Solid, true
		}
		return dots.PatternOrbit, 0, t.Color.Active.Solid, true
	case core.UpdateVerifying:
		return dots.PatternScan, 0, t.Color.Active.Solid, true
	case core.UpdateApplying:
		return dots.PatternOrbit, 0, t.Color.Active.Solid, true
	case core.UpdateAvailable:
		return dots.PatternCheck, 0, t.Color.Active.Solid, true
	case core.UpdateReadyToApply, core.UpdateUpToDate:
		return dots.PatternCheck, 0, t.Color.Success.Solid, true
	case core.UpdateError:
		return dots.PatternCross, 0, t.Color.Danger.Solid, true
	default:
		return "", 0, style.Transparent, false
	}
}

func updateHeaderRestartButtonTokens() design.TactileVariantTokens {
	t, scale, dark := design.TokensOf(), design.StateScale(design.StateSuccess), currentTheme().Dark
	if currentPreferences().HighContrast {
		return design.TactileLightTintedTokens(scale.SubtleBg, t.Color.SurfaceHover, t.Color.SurfacePressed, scale.Border, scale.Border, scale.Border, scale.Fg, dark)
	}
	if dark {
		return design.TactileLightTintedTokens(t.Color.Surface.Mix(scale.Solid, .18), t.Color.Surface.Mix(scale.Solid, .27), t.Color.Surface.Mix(scale.Solid, .35), scale.Solid.Alpha(.50), scale.Solid.Alpha(.68), scale.Solid.Alpha(.82), scale.Solid.Mix(t.Color.FgPrimary, .32), true)
	}
	return design.TactileLightTintedTokens(t.Color.Surface.Mix(scale.Solid, .09), t.Color.Surface.Mix(scale.Solid, .16), t.Color.Surface.Mix(scale.Solid, .24), scale.Solid.Alpha(.36), scale.Solid.Alpha(.52), scale.Solid.Alpha(.66), scale.Solid.Mix(t.Color.FgPrimary, .22), false)
}

func (s *viewState) updateHeaderRestartButton(st core.UpdateState, compact, withDivider bool) {
	label, tooltip := tr("update.action.restart_to_update"), updateRestartTooltipFor(design.ContextLocale(), st)
	m, vt := design.TactileButtonMetricsFor(design.SizeMD), updateHeaderRestartButtonTokens()
	ui.Row().Key("update-header-slot").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Atomic), collapseTransition()).Children(func() {
		attrs := []style.Attr{style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center)}
		if compact {
			attrs = append(attrs, style.Width(m.Height))
		}
		b := ui.ButtonBase().Key("update-header-restart").Style(attrs...).Label(pick(compact, tooltip, label)).Disabled(s.updateRPCBusy)
		if !compact {
			applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading)
		}
		fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
		b.Children(func() {
			if compact {
				design.Icon(remixicon.RotateCw).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
			} else {
				ui.Row().Style(style.Align(style.Center), style.Gap(m.IconGap)).Children(func() {
					design.Icon(remixicon.RotateCw).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
					ui.Text(label).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true), style.TextColor(fg)).Role(ui.RoleNone)
				})
			}
		})
		design.Tooltip(b, tooltip)
		b.OnClick(func() { s.activateReadyUpdateRestart(); s.notify() })
		if withDivider {
			headerActionDivider()
		}
	})
}

func (s *viewState) updateHeaderBadgeCompact(compact, withDivider bool) {
	st := s.currentUpdateState()
	if st.State == core.UpdateReadyToApply {
		s.updateHeaderRestartButton(st, compact, withDivider)
		return
	}
	label, kind, icon, animated := updateBadgePresentationFor(design.ContextLocale(), st)
	if label == "" {
		return
	}
	t, color, iconSlot := design.TokensOf(), design.TokensOf().State.ForKind(kind), currentTheme().Space(4)
	renderGlyph := func() {
		if animated {
			if pat, val, dotCol, ok := updateDotSpec(st); ok {
				design.DotProgressMorph("update-header-dots", pat, val, 14, dotCol, "")
			}
		} else {
			design.Icon(icon).Style(style.Width(iconSlot), style.Height(iconSlot), style.TextColor(color))
		}
	}
	ui.Row().Key("update-header-slot").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), collapseTransition()).Children(func() {
		sz, r := headerControlSize(), max(t.Radius.SM, t.Radius.Control-1)
		b := design.Button("", design.ButtonGhost).Key("update-header-badge").Label(label)
		if compact {
			b.Style(style.Width(sz), style.Height(sz), style.Padding(0), style.Radius(r), style.Align(style.Center), style.Justify(style.Center))
			b.Children(renderGlyph)
			design.Tooltip(b, label)
		} else {
			var maxLabelW float32
			for _, sample := range []string{label, tr("update.badge.downloading"), trf("update.badge.downloading_pct", "pct", 100), tr("update.badge.verifying"), tr("update.badge.applying")} {
				maxLabelW = max(maxLabelW, tabularSampleWidth(sample, t.Type.Caption, 400))
			}
			b.Style(style.Height(sz), style.Padding(0, t.Space.Inset.ControlCompact), style.Radius(r), style.MinWidth(maxLabelW+iconSlot+t.Space.Rel.Atomic+t.Space.Inset.ControlCompact*2))
			b.Children(func() {
				hCenter(t.Space.Rel.Atomic, func() {
					ui.Box().Style(style.Width(iconSlot), style.Height(iconSlot), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(renderGlyph)
					ui.Text(label).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true), style.TextColor(color))
				})
			})
		}
		b.OnClick(func() { s.updateDialogOpen = true; s.notify() })
		if withDivider {
			headerActionDivider()
		}
	})
}

func (s *viewState) updateSettingCLIStatus() (string, design.StateKind, bool) {
	if ver := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v"); ver != "" {
		outdated := s.ready.CLI.Status == "outdated"
		return trf(pick(!outdated && s.ready.CLI.Source == "builtin", "common.builtin_core_version", "common.cli_version"), "version", ver), pick(outdated, design.StateWarning, design.StateNeutral), outdated
	}
	if s.ready.CLI.Status == "not_found" {
		return tr("update.cli_not_installed"), design.StateWarning, true
	}
	return "", design.StateNeutral, false
}

func updateExternalButton(label string) ui.Element {
	return trailingIconButton(design.ButtonOutline, label, remixicon.ArrowUpRight).Style(style.Cursor(style.CursorPointer))
}

func (s *viewState) updateSettingRow() {
	st, t := s.currentUpdateState(), design.TokensOf()
	versionText := tr("update.current_version") + " v" + strings.TrimPrefix(st.CurrentVersion, "v")
	cliText, cliKind, cliHighlighted := s.updateSettingCLIStatus()
	statusText, statusKind := updateSettingsStatusFor(design.ContextLocale(), st)
	busy := s.updateRPCBusy || st.State == core.UpdateChecking || st.State == core.UpdateDownloading || st.State == core.UpdateVerifying || st.State == core.UpdateApplying
	hasDetail := st.Release != nil || st.State == core.UpdateReadyToApply || st.State == core.UpdateError
	outerRow := ui.Row().Key("update-setting-row").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), sizeHeightTransition())
	outerW := containerWidth(outerRow, 0)
	subFallback := pick(outerW >= 480, max(float32(180), outerW-260-t.Space.Rel.Section), outerW)
	outerRow.Children(func() {
		lineH := captionLineHeight()
		ui.Column().Style(style.Grow(1), style.MinWidth(180), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(tr("update.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			subRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			sep := pick(compactForWidth(containerWidth(subRow, subFallback), 420), "", "· ")
			subRow.Children(func() {
				verEl := captionNum(versionText).Style(style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(verEl, versionText, versionText, t.Type.Caption, false)
				if cliText != "" {
					cliEl := ui.Text(sep+cliText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(cliHighlighted, t.State.ForKind(cliKind), t.Color.FgSecondary)), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(cliEl, sep+cliText, cliText, t.Type.Caption, false)
				}
			})
			ui.Box().Key("update-setting-status-slot").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(lineH), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
				if statusText != "" {
					el := ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.State.ForKind(statusKind)), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(el, statusText, statusText, t.Type.Caption, false)
				} else {
					ui.Box().Style(style.Height(lineH))
				}
			})
		})
		ui.Row().Key("update-setting-actions").Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if hasDetail {
				ui.Box().Key("update-setting-view-btn").Style(style.NoShrink(true), collapseTransition()).Children(func() {
					outlineButton(tr("update.action.view")).OnClick(func() { s.updateDialogOpen = true; s.notify() })
				})
			}
			ui.Box().Key("update-setting-check-btn").Style(style.NoShrink(true)).Children(func() {
				button(tr("update.action.check")).Disabled(busy).OnClick(func() { s.updateDialogOpen = true; s.triggerUpdateCheck(); s.notify() })
			})
			ui.Box().Key("update-setting-changelog-btn").Style(style.NoShrink(true)).Children(func() {
				updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(updateChangelogURL(st)) })
			})
		})
	})
}

func (s *viewState) updateChangelogCard(st core.UpdateState) {
	releaseURL := updateReleaseURL(st.Release)
	if releaseURL == "" {
		return
	}
	t := design.TokensOf()
	ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v")
	title := pick(ver != "", trf("update.changelog.title_version", "version", ver), tr("update.changelog.title"))
	published := formatReleasePublishedDate(st.Release.PublishedAt)
	subtitle := pick(published != "", trf("update.changelog.subtitle_dated", "date", published), tr("update.changelog.subtitle"))
	design.ApplyMaterial(ui.Row().Key("update-changelog-card").Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			design.Icon(remixicon.FileText).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			vGrow(t.Space.Rel.Atomic, func() {
				balancedText(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
				prettyText(subtitle).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
		})
		updateExternalButton(tr("update.action.open_release")).OnClick(func() { s.openUpdateURL(releaseURL) })
	})
}

func updateCanSelfUpdateRelease(st core.UpdateState) bool {
	return st.CanSelfUpdate && st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != ""
}

func updateStateShowsWorkloads(st core.UpdateState, workloads core.UpdateActiveWorkloads) bool {
	return workloads.Any() && (st.State == core.UpdateAvailable || st.State == core.UpdateDownloading || st.State == core.UpdateVerifying || st.State == core.UpdateReadyToApply)
}

func (s *viewState) updateDialog() {
	st, loc := s.currentUpdateState(), design.ContextLocale()
	title := tr("update.title")
	studioDialogWidth(&s.updateDialogOpen, design.DialogOptions{
		Label: title, DisableBackdropClose: st.State == core.UpdateApplying, DisableEscapeClose: st.State == core.UpdateApplying,
	}, currentTheme().Space(125), func(panel ui.Element) {
		panel.Key("update-dialog")
		workloads, t := s.effectiveUpdateWorkloads(), design.TokensOf()
		design.DialogScrollScaffold("update-dialog-scroll",
			func() {
				hRow(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Width(18), style.Height(18), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						if pat, val, dotCol, ok := updateDotSpec(st); ok {
							design.DotMatrix(design.DotMatrixOptions{Key: "update-dialog-status-dots", Pattern: pat, Lattice: dots.LatticeCircle, Size: 18, Grid: design.DotStatusGrid(18), Color: dotCol, Value: val, Enter: true, Morph: dots.MorphFly, Decorative: true})
						}
					})
					el := heading(title, 2).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					design.TooltipIfTruncated(el, title, title, t.Type.CardTitle, true)
					curVer := "v" + strings.TrimPrefix(st.CurrentVersion, "v")
					if st.Release != nil {
						smBadge(curVer+" → v"+st.Release.Version, design.StateActive, badgeSoft)
					} else {
						smBadge(curVer, design.StateNeutral, badgeSoft)
					}
				}).Style(style.MinWidth(0))
			},
			func() {
				collapseReveal("update-changelog-wrap", updateReleaseURL(st.Release) != "", 0, func() { s.updateChangelogCard(st) })
				compactNoticeReveal("update-workloads-wrap", updateStateShowsWorkloads(st, workloads), 0, design.StateWarning, formatUpdateWorkloadWarningFor(loc, workloads))
				ui.Column().Key("update-dialog-state-body").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(max(float32(80), captionLineHeight()*4)), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
					switch st.State {
					case core.UpdateIdle, core.UpdateUpToDate:
						prettyText(tr(pick(st.State == core.UpdateUpToDate, "update.dialog.up_to_date_msg", "update.dialog.idle_msg"))).Style(style.TextColor(t.Color.FgSecondary))
					case core.UpdateChecking:
						progressBar(-1, tr("update.progress.checking"))
						prettyText(tr("update.dialog.checking_msg")).Style(style.TextColor(t.Color.FgSecondary))
					case core.UpdateAvailable:
						if !st.CanSelfUpdate && st.SelfUpdateBlock != "" {
							compactNotice(design.StateInfo, st.SelfUpdateBlock)
						}
					case core.UpdateDownloading:
						progressBar(progressValue(st.DownloadedBytes, st.TotalBytes), tr("update.progress.downloading"))
						captionNum(formatUpdateProgress(st))
					case core.UpdateVerifying:
						progressBar(-1, tr("update.progress.verifying"))
						secondaryCaption(tr("update.dialog.verifying_msg"))
					case core.UpdateReadyToApply:
						progressBar(1, tr("update.progress.downloading"))
						if statusText, statusKind := updateSettingsStatusFor(loc, st); statusText != "" {
							ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.State.ForKind(statusKind)))
						}
					case core.UpdateApplying:
						progressBar(-1, tr("update.progress.applying"))
						secondaryCaption(tr("update.status.applying"))
					case core.UpdateError:
						compactNotice(design.StateDanger, cmp.Or(st.ErrorMessage, tr("update.dialog.error_fallback")))
					}
				})
			},
			func() {
				switch st.State {
				case core.UpdateIdle, core.UpdateUpToDate, core.UpdateChecking, core.UpdateAvailable, core.UpdateDownloading, core.UpdateError:
					ui.Box().Key("update-footer-dismiss").Style(style.NoShrink(true)).Children(func() { button(tr("common.close")).OnClick(func() { s.updateDialogOpen = false; s.notify() }) })
				case core.UpdateReadyToApply:
					ui.Box().Key("update-footer-dismiss").Style(style.NoShrink(true)).Children(func() { button(tr("update.action.later")).OnClick(func() { s.updateDialogOpen = false; s.notify() }) })
				}
				ui.Box().Style(style.Grow(1), style.MinHeight(t.Control.MD))
				footerRow := func(children func()) {
					ui.Row().Key("update-footer-actions").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), siblingPositionTransition()).Children(children)
				}
				switch st.State {
				case core.UpdateIdle, core.UpdateUpToDate:
					footerRow(func() {
						updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(core.DefaultReleasesURL) })
						primaryButton(tr("update.action.check")).Disabled(s.updateRPCBusy).OnClick(func() { s.triggerUpdateCheck(); s.notify() })
					})
				case core.UpdateAvailable:
					if updateCanSelfUpdateRelease(st) {
						footerRow(func() {
							primaryButton(tr("update.action.update_now")).OnClick(func() { s.triggerUpdateStart(); s.notify() })
						})
					}
				case core.UpdateDownloading:
					footerRow(func() {
						button(tr("common.action.cancel_download")).OnClick(func() { s.triggerUpdateCancel(); s.notify() })
					})
				case core.UpdateVerifying:
					footerRow(func() { button(tr("common.cancel")).OnClick(func() { s.triggerUpdateCancel(); s.notify() }) })
				case core.UpdateReadyToApply:
					footerRow(func() {
						stop := workloads.Any()
						btn := morphingLabelButton("update-apply-btn", pick(stop, design.ButtonGhost, design.ButtonPrimary), design.SizeMD, tr(pick(stop, "update.action.stop_and_install", "update.action.update_and_restart"))).Disabled(s.updateRPCBusy)
						if stop {
							applyUpdateDangerFace(btn)
						}
						btn.OnClick(func() { s.triggerUpdateApply(stop); s.notify() })
					})
				case core.UpdateError:
					footerRow(func() {
						if st.FallbackPath != "" {
							outlineButton(tr("update.action.open_package")).OnClick(func() { s.openUpdatePath(st.FallbackPath) })
						}
						primaryButton(tr("common.retry")).Disabled(s.updateRPCBusy).OnClick(func() { s.triggerUpdateRetry(); s.notify() })
					})
				}
			},
		)
	})
}

func applyUpdateDangerFace(b ui.Element) {
	c, theme, t := ui.Current(), ui.Current().Theme(), design.TokensOf()
	danger := t.State.Danger
	if bp := design.PaletteFor(theme.Dark).Buttons; bp.DangerBg.A > 0 && !c.Preferences().HighContrast {
		b.Style(style.Background(bp.DangerBg), style.TextColor(bp.DangerFg), style.BorderWidth(1), style.BorderColor(bp.DangerBorder))
		design.ApplyDeferredButtonFace(b, t.Radius.Control, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerBorder)
		return
	}
	bdr := danger.Alpha(.7)
	b.Style(style.Background(theme.Surface.Mix(danger, .10)), style.TextColor(danger.Mix(theme.Text, .2)), style.BorderWidth(1), style.BorderColor(bdr))
	design.ApplyDeferredButtonFace(b, t.Radius.Control, theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .28), bdr, bdr)
}

// --- Settings Root Shell & Workspace Storage ---

type settingDraft struct{ workspace, downloadProxy string }

func savedWorkspaceField(v core.SettingsResponse) string {
	return cmp.Or(emptyText(v.Settings.WorkspaceRoot), emptyText(v.Effective.WorkspaceRoot))
}
func (s *viewState) loadWorkspaceSettings(v core.SettingsResponse) {
	s.workspace = savedWorkspaceField(v)
}
func (s *viewState) settingsDraft() settingDraft {
	return settingDraft{workspace: s.workspace, downloadProxy: s.downloadProxy}
}
func (s *viewState) refreshBatchCurrent(epoch uint64) bool { return epoch == s.settingsSequence() }
func (s *viewState) workspaceEdited() bool {
	return s.workspace != emptyText(s.settings.Effective.WorkspaceRoot)
}
func (s *viewState) workspaceValid() bool {
	return settingsPathError(s.workspace, emptyText(s.settings.Effective.WorkspaceRoot)) == ""
}
func (s *viewState) canSaveWorkspace() bool {
	return s.settingsLoaded && !s.busy && (s.workspaceEdited() || s.settings.Settings.WorkspaceRoot == nil) && s.workspaceValid()
}
func (s *viewState) settingsEdited() bool { return s.workspaceEdited() || s.proxyEdited() }
func (s *viewState) settingsUnsaved() bool {
	if !s.settingsLoaded {
		return false
	}
	if s.service != nil && s.service.BoundPaths() != nil {
		return s.proxyEdited()
	}
	return s.settingsEdited()
}

func (s *viewState) loadSettings(v core.SettingsResponse) {
	s.loadThemeSettings(v)
	s.loadLanguageSettings(v)
	s.loadReasoningSettings(v)
	s.loadTraySettings(v)
	s.loadWorkspaceSettings(v)
	s.loadDownloadSourceSettings(v)
	s.loadHFMirrorSettings(v)
	s.loadProxySettings(v)
}

func (s *viewState) syncSavedGroups(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	prevWS := emptyText(s.settings.Effective.WorkspaceRoot)
	s.settings = value
	if _, ok := patch["workspace_root"]; ok {
		if s.workspace == submitted.workspace {
			s.workspace = savedWorkspaceField(value)
		}
		if emptyText(value.Effective.WorkspaceRoot) != prevWS {
			s.resetWorkspace()
		}
	}
	s.syncSavedProxy(patch, submitted, value)
}

func (s *viewState) applySavedGroups(patch map[string]json.RawMessage, submitted settingDraft, value core.SettingsResponse) {
	s.runOnUI(func() { s.syncSavedGroups(patch, submitted, value) })
}

func (s *viewState) persistSettings(patch map[string]json.RawMessage, submitted settingDraft, message string) (string, *core.ApiError) {
	v, e := s.service.UpdateSettings(patch)
	if e == nil {
		s.bumpSettingsEpoch()
		s.applySavedGroups(patch, submitted, v)
	}
	return message, e
}

func (s *viewState) applySettings(value core.SettingsResponse) {
	updateForm := !s.settingsLoaded || !s.settingsEdited()
	if emptyText(s.settings.Effective.WorkspaceRoot) != emptyText(value.Effective.WorkspaceRoot) {
		s.resetWorkspace()
	}
	s.settings = value
	if updateForm {
		s.loadSettings(value)
		s.settingsLoaded = true
		return
	}
	s.loadThemeSettings(value)
	s.loadLanguageSettings(value)
	s.loadTraySettings(value)
	s.loadDownloadSourceSettings(value)
	s.loadHFMirrorSettings(value)
}

func (s *viewState) settingsView() {
	if s.settingsTab < settingsTabGeneral || s.settingsTab > settingsTabAbout {
		s.settingsTab = settingsTabGeneral
	}
	ui.Column().Key("settings-tabs").Style(style.Gap(design.TokensOf().Space.Rel.Section)).Children(func() {
		s.pageUnderlineTabs(&s.settingsTab, tr("settings.tab.general"), tr("settings.tab.about"))
		design.TabPanel("settings", s.settingsTab, design.TokensOf().Space.Rel.Section, func() {
			if s.settingsTab == settingsTabAbout {
				s.aboutSettingsView()
				return
			}
			s.generalSettingsView()
		})
	})
}

func (s *viewState) generalSettingsView() {
	ui.Column().Key("settings-general-sections").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(design.TokensOf().Space.Rel.Section)).Children(func() {
		renderPageLandmarkSection("settings-display-section", tr("settings.group.display"), func() {
			groupedSection(tr("settings.group.display"), nil, func() {
				s.appearanceSettingRows()
				cardDivider()
				s.languageSettingRow()
				cardDivider()
				s.reasoningModeSettingRow()
			})
		})
		renderPageLandmarkSection("settings-network-section", tr("settings.group.network"), func() {
			groupedSection(tr("settings.group.network"), nil, func() {
				s.downloadSourceSettingRow()
				cardDivider()
				s.hfMirrorSettingRow()
				cardDivider()
				ui.Column().Key("settings-network-proxy").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() { s.proxySettingRows() })
			})
		})
		renderPageLandmarkSection("settings-community-lm", tr("settings.group.community"), func() { s.settingsCommunitySection() })
		renderPageLandmarkSection("settings-desktop-section", tr("settings.group.desktop"), func() {
			groupedSection(tr("settings.group.desktop"), nil, func() { s.traySettingRows(); cardDivider(); s.cliSettingRow(); cardDivider(); s.updateSettingRow() })
		})
		renderPageLandmarkSection("settings-storage-section", tr("settings.group.storage"), func() {
			groupedSection(tr("settings.group.storage"), nil, func() { s.storageSettingSection() })
		})
		renderPageLandmarkSection("settings-danger-section", tr("settings.group.danger"), func() {
			dangerSection(tr("settings.group.danger"), func() {
				ui.Column().Key("settings-workspace-cleanup-row").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
					cardSettingRow(tr("settings.workspace.cleanup.row_title"), tr("settings.workspace.cleanup.row_desc"), func() { s.cleanWorkspaceArtifactsButton() })
				})
				s.nodeCleanupDangerRows()
			})
		})
	})
}

func (s *viewState) storageSettingSection() {
	if s.service != nil && s.service.BoundPaths() != nil {
		s.boundPathsSection()
		return
	}
	s.workspaceStorageSection()
}

func (s *viewState) boundPathsSection() {
	t, p := design.TokensOf(), s.service.BoundPaths()
	vStack(t.Space.Rel.Tight, func() {
		ui.Text(tr("settings.dev_paths.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
		for _, row := range [][2]string{{tr("common.source"), p.Source}, {tr("settings.dev_paths.workspace"), p.Workspace}, {tr("settings.dev_paths.results"), p.Results}, {tr("nav.models"), p.Models}, {tr("nav.engines"), p.Engines}} {
			pathKeyValueRow(row[0], row[1])
		}
	})
}

func (s *viewState) workspacePathControls(wsLabel string, minInputW float32) {
	hWrap(design.TokensOf().Space.Rel.Tight, func() {
		studioTextBox(&s.workspace, design.TextBoxOptions{OnSubmit: func() { s.saveWorkspaceSettings(); s.notify() }}).Style(style.Grow(1), style.MinWidth(minInputW)).Label(wsLabel)
		button(tr("browse.button")).Style(style.NoShrink(true)).Label(trf("browse.button_label", "label", wsLabel)).Disabled(s.busy || !s.canBrowse()).OnClick(func() { s.browsePath(&s.workspace, browseWorkspace); s.notify() })
		primaryActionButton(tr("common.save"), s.actionBusy("save-workspace")).Style(style.NoShrink(true)).Disabled(!s.canSaveWorkspace()).OnClick(func() { s.saveWorkspaceSettings(); s.notify() })
	})
}

func (s *viewState) workspaceStorageSection() {
	t, effRoot := design.TokensOf(), emptyText(s.settings.Effective.WorkspaceRoot)
	dirState := directoryStateFor(design.ContextLocale(), s.workspace, s.ready.Workspace, effRoot)
	errMsg, wsLabel := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot)), tr("settings.workspace.label")
	vStack(t.Space.Rel.Tight, func() {
		hRow(t.Space.Rel.Tight, func() {
			lblEl := ui.Text(wsLabel).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			design.TooltipIfTruncated(lblEl, wsLabel, wsLabel, t.Type.Body, true)
			if s.workspaceEdited() {
				smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
			} else if dirState != "" {
				dirEl := tertiaryCaption(dirState).Style(style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(dirEl, dirState, dirState, t.Type.Caption, false)
			}
		}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
		secondaryCaption(tr("settings.workspace.description"))
		s.workspacePathControls(wsLabel, 220)
		stableFieldMessageSlot("", errMsg)
	})
}

func (s *viewState) saveWorkspaceSettings() {
	if !s.canSaveWorkspace() || !s.validateSettings() {
		return
	}
	patch := map[string]json.RawMessage{}
	if s.workspace != emptyText(s.settings.Settings.WorkspaceRoot) {
		patch["workspace_root"], _ = json.Marshal(s.workspace)
	}
	s.applySettingsPatch("save-workspace", patch, tr("settings.workspace.saved"))
}

func (s *viewState) settingsDiscardDialog() {
	confirmAlertDialog(&s.settingsLeaveConfirm, tr("settings.discard.label"), tr("settings.discard.title"), tr("settings.discard.message"), tr("settings.discard.confirm"), tr("settings.discard.cancel"), false,
		func() {
			s.loadSettings(s.settings)
			action := s.pendingNavAction
			s.pendingNavAction = nil
			if action != nil {
				action()
			}
			s.notify()
		},
		func() { s.pendingNavAction = nil; s.notify() },
	)
}

func directoryStateFor(locale, value string, readiness core.DirectoryReadiness, previous string) string {
	switch {
	case value == "" && previous == "":
		return l10n.T(locale, "settings.dir.unconfigured")
	case value == "":
		return l10n.T(locale, "settings.dir.empty_configured")
	case !samePath(value, previous):
		return l10n.T(locale, "settings.workspace.modified_pending_save")
	case readiness.Path == nil || !samePath(value, *readiness.Path):
		return l10n.T(locale, "settings.workspace.pending_check")
	case !readiness.Exists:
		return l10n.T(locale, "settings.dir.not_exists")
	case readiness.Initialized:
		return l10n.T(locale, "settings.dir.initialized")
	default:
		return l10n.T(locale, "settings.dir.exists")
	}
}

func samePath(value, previous string) bool {
	return previous != "" && filepath.Clean(value) == filepath.Clean(previous)
}
