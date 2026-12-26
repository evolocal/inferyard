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
	workspaceInference   = "inference"
	workspaceBenchmark   = "benchmark"
	settingsTabGeneral   = 0
	settingsTabNetwork   = 1
	settingsTabDesktop   = 2
	settingsTabWorkspace = 3
	settingsTabAbout     = 4
)

func (s *viewState) sidebarRowHeight() float32 {
	if s.shell != nil && s.shell.IsMobile() {
		return sidebar.MobileControlHeight
	}
	return sidebar.ControlHeight
}
func (s *viewState) sidebarFooterButtonSize() float32 {
	if s.shell != nil && s.shell.IsMobile() {
		return sidebar.MobileControlHeight
	}
	return design.TokensOf().Control.SM
}
func (s *viewState) sidebarFooterButtonRadius() float32 {
	if s.shell != nil && s.shell.IsMobile() {
		return sidebar.InsetControlRadius
	}
	return design.TokensOf().Radius.Control
}
func (s *viewState) sidebarFooterIconGlyphSize() float32 {
	if s.shell != nil && s.shell.IsMobile() {
		return sidebar.ControlIconSize
	}
	return 16
}

type navItem struct {
	id, labelKey string
	icon         func() *ui.SVG
}

var (
	navigation = []navItem{
		{"overview", "nav.overview", remixicon.Star}, {"services", "nav.services", remixicon.Server},
		{"models", "nav.models", remixicon.Box}, {"engines", "nav.engines", remixicon.Cpu},
		{"benchmarks", "nav.benchmarks", remixicon.Play}, {"optimize", "nav.optimize", remixicon.SlidersHorizontal},
		{"reports", "nav.reports", remixicon.FileText}, {"leaderboard", "shell.nav.leaderboard", remixicon.Globe},
	}
	inferenceNavigation = navigation[:4]
	benchmarkNavigation = navigation[4:]
)

// --- Workspace Mode & Navigation ---

func isGlobalShellPage(page string) bool {
	return slices.Contains([]string{"settings", "space"}, canonicalPageID(page))
}
func workspaceForPage(page string) string {
	return pick(slices.Contains([]string{"benchmarks", "optimize", "reports", "leaderboard"}, canonicalPageID(page)), workspaceBenchmark, workspaceInference)
}
func (s *viewState) activeWorkspace() string {
	page := canonicalPageID(s.selected)
	return pick(!isGlobalShellPage(page), workspaceForPage(page), pick(s.uiWorkspace == workspaceBenchmark, workspaceBenchmark, workspaceInference))
}
func (s *viewState) rememberPageForWorkspace(page string) {
	emitIf(!isGlobalShellPage(page), func() {
		resolved := canonicalPageID(page)
		s.uiWorkspace = workspaceForPage(resolved)
		*pick(s.uiWorkspace == workspaceBenchmark, &s.lastBenchmarkPage, &s.lastInferencePage) = resolved
	})
}
func (s *viewState) switchWorkspace(ws string) {
	s.clearModelsReturn()
	ws = pick(ws == workspaceBenchmark, workspaceBenchmark, workspaceInference)
	if !isGlobalShellPage(s.selected) && s.activeWorkspace() == ws {
		s.resetActivePage(canonicalPageID(s.selected))
		return
	}
	s.uiWorkspace = ws
	target := "overview"
	if ws == workspaceBenchmark {
		p := canonicalPageID(s.lastBenchmarkPage)
		target = pick(slices.Contains([]string{"benchmarks", "optimize", "reports", "leaderboard"}, p), p, "benchmarks")
	} else if p := canonicalPageID(s.lastInferencePage); p == "chat" {
		target = pick(s.hasRunningChatTargets(), p, "overview")
	} else if slices.Contains([]string{"overview", "services", "models", "engines"}, p) {
		target = p
	}
	s.selectPage(target)
}
func (s *viewState) inferenceWorkspaceActive() bool {
	return len(s.activeManagedServices()) > 0 || len(s.pendingStandalonePreparations()) > 0 || s.activeDownloadCount() > 0 || s.chatIsStreaming()
}
func (s *viewState) benchmarkWorkspaceActive() bool {
	return s.activeQueueActivity().active() || s.optimizeWorkspaceActive() || (s.activeAgentBenchCurrent() != nil && s.activeAgentBenchCurrent().active()) || (!s.remoteView() && s.binding)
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
	return pick(n > 0, fmt.Sprintf("%d", n), ""), n > 0 && live
}
func (s *viewState) workspaceModeSwitcher() {
	t, activeWS, inSettings := design.TokensOf(), s.activeWorkspace(), isGlobalShellPage(s.selected)
	initialWS := pick(inSettings, "", activeWS)
	chosenSig := ui.NewSignal(initialWS)
	trackR, trackPad, iconSz, itemPadX := sidebar.InsetControlRadius, t.Space.Inset.ControlY, float32(14), t.Space.Inset.ControlY
	minH, itemR := max(s.sidebarRowHeight()-trackPad*2, currentTheme().Rem(2.0)), design.ConcentricRadius(trackR, trackPad)
	textThresh := float32(math.Ceil(float64(max(cachedMeasureTextWidth(tr("workspace.inference"), t.Type.Caption, 500, false), cachedMeasureTextWidth(tr("workspace.benchmark"), t.Type.Caption, 500, false))))) + iconSz + t.Space.Rel.Atomic + itemPadX*2
	modes := [2]struct {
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
			item := ui.RadioBase(chosenSig, mode.id).FocusRing(true).FocusRingOffset(-2).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MinHeight(minH), centerXY, style.Padding(0, itemPadX), style.Radius(itemR)).Label(mode.aria)
			guardElementPress(item)
			fg := pick(selected, t.Color.Accent, t.Color.FgSecondary)
			if selected {
				item.Style(style.Background(t.Color.Surface), styleIf(currentPreferences().HighContrast, border1(t.Color.Accent)), design.ButtonTransition(false))
			} else {
				item.Group().Style(style.Background(style.Transparent), style.Hover(style.Background(t.Color.Surface.Mix(t.Color.Canvas, 0.5))), style.Pressed(style.Background(t.Color.Surface.Mix(t.Color.Canvas, 0.25))), design.ButtonTransition(false))
			}
			item.OnClick(s.withNotify(func() { chosenSig.Set(mode.id); s.closeSidebarPopoversExcept(nil); s.switchWorkspace(mode.id) }))
			itemW := item.LayoutBounds().W
			if itemW <= 0 {
				sw := s.shellSidebarWidth()
				if sw <= 0 {
					sw = float32(sidebar.DefaultLeftWidth)
				}
				if winW := currentWindowSize().Width; winW > 0 && winW < sw {
					sw = winW
				}
				itemW = max(float32(0), (sw-sidebar.SidebarOuterPad*2-12)/2)
			}
			iconOnly, txt := itemW > 0 && itemW < textThresh, ui.Element{}
			hoverFG := styleIf(!selected, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
			item.Children(func() {
				hCenter(t.Space.Rel.Atomic, func() {
					remixicon.IconWithHover(mode.icon, iconSz, fg, pick(selected, fg, t.Color.FgPrimary), item)
					emitIf(!iconOnly, func() {
						boxOf(func() {
							txt = capTxt(mode.label, fg, singleMin0, style.FontWeight(500), hoverFG)
						}, style.Basis(boldStableWidth(mode.label, t.Type.Caption)), style.Shrink(1), style.MinWidth(0), style.Align(style.Center))
					})
				}).Style(maxFill, style.MinWidth(0), style.Justify(style.Center))
				emitIf(mode.showDot, func() {
					renderPulsingCornerDot("ws-dot-"+mode.id, 6, 4, t.State.ForKind(mode.dotKind), mode.pulse, 0.5)
				})
			})
			if iconOnly {
				design.Tooltip(item, mode.label)
			} else {
				tooltipOnParentIfTruncated(item, txt, mode.label, t.Type.Caption, 500)
			}
		}
	}).Key("workspace-mode-switcher").Style(style.Direction(style.Horizontal), wFill, style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(trackPad), style.Radius(trackR), style.Background(t.Color.Canvas), border1(pick(currentPreferences().HighContrast, t.Color.BorderDefault, t.Color.BorderSubtle))).Label(tr("workspace.switcher.aria"))
}
func renderPulsingCornerDot(key string, size, offset float32, baseColor style.Color, pulse bool, minAlpha float32) {
	dot := ui.Box().Key(key).Style(style.Position(style.Absolute), style.Top(offset), style.Right(offset), style.Width(size), style.Height(size), noShrink, style.Radius(design.TokensOf().Radius.Full)).PassThrough(true)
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
			ms := (p.Now().UnixMilli()%periodMs + periodMs) % periodMs
			alpha = minAlpha + (1-minAlpha)*float32((1-math.Cos(float64(ms)/float64(periodMs)*2*math.Pi))/2)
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
	case "clients", "apps":
		s.servicesTab = servicesTabClients
		return "services"
	case "device":
		s.openOverviewHardwareDetails()
		return "overview"
	default:
		return canonicalPageID(raw)
	}
}
func (s *viewState) navigateToNow(page, detail string) {
	s.closeMobileShellDrawer()
	emitIf(canonicalPageID(s.selected) != "" && !isGlobalShellPage(s.selected), func() { s.rememberPageForWorkspace(s.selected) })
	resolved := s.resolvePageRedirect(page)
	emitIf(resolved != "reports" && s.openedReport != nil, func() { s.openedReport.releaseSVGStage() })
	emitIf(resolved != "leaderboard", s.releasePelicanSVGStage)
	emitIf(resolved != "models", func() { s.clearModelsReturn(); s.installedFocusModel, s.installedFocusScroll = "", false })
	emitIf(resolved == "models", s.ensureDefaultModelsTab)
	if resolved == "benchmarks" && s.sweepResult != nil && s.sweepResult.openedID != "" {
		s.sweepResult.returnToOptimize = true
		s.sweepResult.returnToReports, s.sweepResult.returnToHistory, s.sweepResult.returnReportRef = false, false, ""
	}
	s.pendingDestructive, s.pendingModelDownload, s.selected, s.detailID, s.promptPage = destructiveRequest{}, nil, resolved, detail, resolved
	s.recordFeedbackEventForNode(s.requestedNodeID(), "nav", resolved)
	s.rememberPageForWorkspace(resolved)
	s.refreshVisibleClientsStatus()
	emitIf(!s.isHeadlessView() && s.loaded && s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery(), func() { s.syncDiscoveryForReadyCLI(s.ready) })
}
func (s *viewState) navigateTo(page, detail string) {
	emitIf(!s.guardLeaveSettings(page, func() { s.navigateToNow(page, detail) }), func() { s.navigateToNow(page, detail) })
}
func (s *viewState) openSettingsTab(tab int) {
	if tab < settingsTabGeneral || tab > settingsTabAbout {
		tab = settingsTabGeneral
	}
	s.settingsTab = tab
	s.navigateTo("settings", "")
}
func (s *viewState) openGeneralSettings() { s.openSettingsTab(settingsTabGeneral) }
func (s *viewState) openNetworkSettings() { s.openSettingsTab(settingsTabNetwork) }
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
func (s *viewState) resetInferenceAssetPage() {
	s.standalone.drawerOpen, s.serviceParams.open, s.serviceUsage.open, s.modelCatalog.drawerOpen = false, false, false, false
	emitIf(s.downloadsUI != nil, func() { s.downloadsUI.modelDrawerOpen, s.downloadsUI.engineDrawerOpen = false, false })
	s.nodes.remoteModelDetails, s.nodes.remoteEngineDetails, s.libraryHwExpanded, s.overviewHwExpanded, s.nodes.hwExpanded = "", "", false, false, false
}
func (s *viewState) resetActivePage(resolved string) {
	clearSpeedAndReport := func() {
		emitIf(s.agentBench != nil, func() { s.agentBench.opened = nil })
		emitIf(s.reportDialogOpen && s.reportChoices.Len() == 0, func() { s.reportDialogOpen = false })
	}
	switch resolved {
	case "benchmarks":
		s.detailID, s.detailCaseID = "", ""
		emitIf(s.sweepResult != nil, func() { s.sweepResult.returnToReports, s.sweepResult.returnReportRef = false, "" })
		s.closeSweep()
		s.benchmarksTab, s.historyFromFlow, s.historyDetailPath = benchmarksTabTasks, false, ""
		emitIf(!s.newTaskPending, func() { s.benchFlowOpen = false })
		clearSpeedAndReport()
	case "optimize":
		s.closeSweep()
	case "reports":
		s.historyDetailPath, s.nodes.compareOpen, s.nodes.comparePickerOpen, s.nodes.reportSyncOpen = "", false, false, false
		emitIf(s.openedReport != nil, func() { s.closeOpenedReport(); s.reportsTab = reportsTabList })
		clearSpeedAndReport()
	case "services":
		s.servicesTab, s.clients.detailOpen = servicesTabServices, false
		s.serviceParams.open, s.serviceUsage.open, s.extCheckDialog.open = false, false, false
	case "chat":
		s.chat.historyOpen, s.chat.paramsOpen, s.chat.autoFollow = false, false, true
		return
	case "models":
		s.clearModelsReturn()
		s.installedFocusModel, s.installedFocusScroll = "", false
		s.ensureDefaultModelsTab()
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
	s.closeMobileShellDrawer()
	resolved := canonicalPageID(id)
	if canonicalPageID(s.selected) == resolved && id == resolved {
		s.resetActivePage(resolved)
		return
	}
	emitIf(!s.guardLeaveSettings(resolved, func() { s.selectPageNow(id) }), func() { s.selectPageNow(id) })
}

// --- Left Sidebar Navigation & Footer ---

func (s *viewState) leftNav() {
	defer s.bindFrameViewState()()
	t, navScroll := design.TokensOf(), *pageStateOr("sidebar-nav-scroll", ui.NewScrollState)
	outer := ui.Column().Lang(uiLang()).Style(fillMin0, style.Padding(sidebar.HeaderHeight(), 0, sidebar.SidebarOuterPad, 0), style.Height(style.Fill))
	if s.shell == nil {
		outer.Role(ui.RoleNavigation).Label(tr("common.shell.sidebar_nav"))
	}
	outer.Children(func() {
		navHost := ui.Column().Key("sidebar-nav-scroll-host").Style(style.Grow(1), style.MinHeight(0), wFill)
		navHost.Children(func() {
			sc := ui.ScrollView().Key("sidebar-nav-scroll").Style(style.Grow(1), style.MinHeight(0), wFill).TrackScroll(navScroll).Scrollbars(false)
			ui.Effect(func() {
				y, maxY, hostH := navScroll.Y(), navScroll.MaxY(), cmp.Or(navHost.Size().Get().Height, float32(240))
				if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, min(float32(0.14), max(float32(0.04), 18/hostH))); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			sc.Children(func() {
				vStack(t.Space.Rel.Group, func() {
					s.nodeSwitcher()
					s.workspaceModeSwitcher()
					if s.service != nil && s.service.BoundPaths() != nil {
						paths := s.service.BoundPaths()
						vStack(t.Space.Rel.Atomic, func() {
							design.Text(tr("shell.nav.dev_env")).Style(style.FontWeight(500), style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.Balance(true))
							tipTrunc(design.Text(paths.SourceLabel).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgSecondary), singleMin0).TruncateMiddle(), paths.SourceLabel, t.Type.ShellDetail, false)
						}).Style(style.MinWidth(0), style.Padding(0, t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY))
					}
					activeWS := s.activeWorkspace()
					keyCol("nav-list-"+activeWS, 0, func() {
						for _, n := range pick(activeWS == workspaceBenchmark, benchmarkNavigation, inferenceNavigation) {
							trailing := pick[func()](n.id == "benchmarks", s.newTaskPlusButton, nil)
							countText, countLive := s.sidebarNavCount(n.id)
							act, upd := "", ""
							if n.id == "engines" {
								if cnt := s.activeEngineInstallCount(); cnt > 0 {
									act = trf("nav.engines.installing", "count", cnt)
								} else if !s.remoteView() && s.engineUpdateStatus.UpdatableCount > 0 {
									upd = trf("nav.engines.updates_available", "count", s.engineUpdateStatus.UpdatableCount)
								}
							} else if n.id == "optimize" && s.optimizeWorkspaceActive() {
								act = tr("sweep.nav.running")
							}
							s.sidebarNavRow(sidebarNavRowSpec{n.id, tr(n.labelKey), countText, act, upd, n.icon, countLive, trailing})
							emitIf(n.id == "overview" && activeWS == workspaceInference, s.renderChatNavRow)
						}
					}).Role(ui.RoleGroup).Label(tr(pick(activeWS == workspaceBenchmark, "workspace.benchmark.aria", "workspace.inference.aria")))
				}).Style(style.PaddingTop(t.Space.Inset.ControlY), style.PaddingBottom(t.Space.Inset.ControlY), style.PaddingStart(sidebar.SidebarOuterPad), style.PaddingEnd(max(sidebar.SidebarOuterPad, scrollbarGutter)))
			})
			design.RenderOverlayScrollbars(navHost, sc, design.OverlayScrollbarOptions{Key: "sidebar-nav", Scroll: navScroll, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Sunken})
		})
		vStack(t.Space.Rel.Tight, func() {
			s.sidebarGlobalActiveTaskPill()
			s.sidebarAccountBar()
			s.sidebarFooterBar()
		}).Style(style.PaddingTop(t.Space.Rel.Tight))
	})
}

type activeTaskSnapshot struct {
	kind         string // "benchmark" | "sweep" | "download"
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
func (s *viewState) sidebarFooterBar() {
	t := design.TokensOf()
	tipRow(t.Space.Rel.Atomic, func() {
		horizontalFadeStrip("sidebar-status", fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true, ArrowWidth: 16, FadeWidth: 18}, func() {
			hShrink(t.Space.Rel.Atomic, s.sidebarStatusArea)
		}).Style(style.Grow(1), style.Shrink(1))
		hShrink(t.Space.Rel.Atomic, func() {
			s.sidebarFooterIconBtn("nav-feedback", tr("feedback.action.sidebar"), remixicon.MessageSquare, false, func() {
				s.closeSidebarPopoversExcept(nil)
				s.closeMobileShellDrawer()
				s.openFeedbackDialogGeneral()
			})
			s.notificationBell(0)
			s.sidebarSettingsIcon()
		})
	}, wFill, style.PaddingStart(sidebar.SidebarOuterPad), style.PaddingEnd(sidebar.SidebarOuterPad)).Key("sidebar-footer-bar")
}
func (s *viewState) sidebarFooterIconBtn(key, label string, icon func() *ui.SVG, active bool, onClick func()) {
	t, sz, rad, glyph := design.TokensOf(), s.sidebarFooterButtonSize(), s.sidebarFooterButtonRadius(), s.sidebarFooterIconGlyphSize()
	fg := pick(active, t.Color.Accent, t.Color.FgSecondary)
	btn := ui.Box().Key(key).FocusRing(true).FocusRingOffset(-2).Style(style.Width(sz), style.Height(sz), style.Radius(rad), centerXY, noShrink, sidebarRowSurfaceStyle(active), style.Y(0), style.Pressed(style.Y(1)), style.Disabled(style.Y(0)), design.ButtonTransition(true)).Role(ui.RoleButton).Focusable().Label(label)
	if active {
		btn.AccessSelected(true).Current(ui.CurrentPage)
	}
	guardElementPress(btn)
	btn.OnClick(s.withNotify(onClick)).Children(func() { remixicon.IconWithHover(icon, glyph, fg, pick(active, fg, t.Color.FgPrimary), btn) })
	design.Tooltip(btn, label)
}
func (s *viewState) sidebarSettingsIcon() {
	s.sidebarFooterIconBtn("nav-settings", tr("nav.settings"), remixicon.Settings, canonicalPageID(s.selected) == "settings", func() {
		s.pendingDestructive = destructiveRequest{}
		s.closeSidebarPopoversExcept(nil)
		s.selectPage("settings")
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
	t, bg, txtFg := design.TokensOf(), design.TokensOf().Color.Canvas, design.TokensOf().Color.FgSecondary
	if countLive {
		sc := design.StateScale(design.StateSuccess)
		bg, txtFg = sc.SubtleBg, sc.Fg
	}
	pillFont := currentTheme().Rem(.80)
	pillMinW := max(float32(20), tabularSampleWidth("99+", pillFont, 600)+t.Space.Inset.MicroX*2)
	ui.Box().Key("sidebar-count-pill").Style(noShrink, style.Height(20), style.MinWidth(pillMinW), centerXY, style.Padding(0, t.Space.Inset.MicroX), style.Radius(t.Radius.SM), style.Background(bg), collapseTransition()).Children(func() {
		txtOf(countText, pillFont, txtFg, tnumSingle, style.FontWeight(600))
	})
}
func (s *viewState) sidebarNavRow(spec sidebarNavRowSpec) {
	t, active, rowH := design.TokensOf(), canonicalPageID(s.selected) == spec.id, s.sidebarRowHeight()
	fg := pick(active, t.Color.Accent, t.Color.FgSecondary)
	renderButton := func(btn, bgTarget ui.Element) {
		emitIf(!active, func() { btn.Group() })
		bgTarget.Style(sidebarRowSurfaceStyle(active), siblingPositionTransition())
		btn.FocusRing(true).FocusRingOffset(-2).Current(pick(active, ui.CurrentPage, ui.CurrentNone)).OnClick(s.withNotify(func() {
			s.pendingDestructive = destructiveRequest{}
			emitIf(spec.id == "benchmarks", func() { s.detailID = "" })
			s.selectPage(spec.id)
		}))
		var txt ui.Element
		btn.Children(func() {
			sidebarIconSlot(func() { remixicon.IconWithHover(spec.icon, sidebar.ControlIconSize, fg, pick(active, fg, t.Color.FgPrimary), btn) })
			txt = bodyTxt(spec.label, fg, growMin0, style.SingleLine(true), style.FontWeight(500), styleIf(!active, style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)), design.ButtonTransition(false)))
			if spec.activity != "" && !active {
				collapseSlot("nav-act-"+spec.id, func() { design.DotLoader(dots.PatternSpinner, 12, t.Color.Active.Fg, "") })
			} else if spec.updateHint != "" {
				design.Tooltip(centeredSlot(14, 14, func() { colorDot(6, t.Color.Active.Solid) }).Key("nav-upd-"+spec.id).Style(collapseTransition()), spec.updateHint)
			}
			renderSidebarCountPill(spec.countText, spec.countLive)
		})
		tooltipOnParentIfTruncated(btn, txt, spec.label, t.Type.Body, 500)
	}
	aria := joinParts(appendNonEmpty(nil, spec.label, spec.countText, cmp.Or(spec.activity, spec.updateHint)))
	if spec.trailing == nil {
		row := ui.Row().Key("nav-"+spec.id).Style(wFill, style.MinHeight(rowH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(0, t.Space.Rel.Tight), style.Radius(sidebar.InsetControlRadius), siblingPositionTransition()).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(aria)
		renderButton(row, row)
		return
	}
	row := ui.Row().Key("nav-"+spec.id).Style(wFill, style.MinHeight(rowH), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.PaddingEnd(t.Space.Inset.ControlY), style.Radius(sidebar.InsetControlRadius), siblingPositionTransition())
	row.Children(func() {
		btn := ui.Row().Key("nav-btn-"+spec.id).Style(growMin0, style.MinHeight(rowH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.PaddingStart(t.Space.Rel.Tight), style.PaddingEnd(t.Space.Inset.ControlY), style.Radius(sidebar.InsetControlRadius)).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(aria)
		renderButton(btn, row)
		spec.trailing()
	})
}
func (s *viewState) benchmarkCreateAction(locale string, onLocal, onRemote func()) (string, func()) {
	if s.remoteView() {
		if !s.activeNode().Online {
			return l10n.T(locale, "nodes.remote.offline"), onRemote
		}
		return pick(s.busy, l10n.T(locale, "models.action.blocked.busy"), ""), onRemote
	}
	return s.newTaskEntryHintFor(locale), onLocal
}
func (s *viewState) newTaskPlusButton() {
	onRemote := func() { s.openRemoteNewBenchmark(); s.navigateTo("benchmarks", "") }
	hint, onCreate := s.benchmarkCreateAction(design.ContextLocale(), s.newBenchmark, onRemote)
	label, sz := tr("shell.nav.new_task"), style.Of(style.Width(24), style.Height(24), style.Padding(0), style.AlignSelf(style.Center))
	if hint == "" {
		iconButton(remixicon.Plus, label, design.IconButtonCompact).Style(sz).OnClick(s.withNotify(func() { emitIf(!s.guardLeaveSettings("benchmarks", onCreate), onCreate) }))
		return
	}
	iconButtonWithTooltip(hint, func() ui.Element {
		return iconButton(remixicon.Plus, "", design.IconButtonCompact).Label(label).Style(sz).Disabled(true)
	})
}
func (s *viewState) newTaskEntryHint() string { return s.newTaskEntryHintFor("") }
func (s *viewState) newTaskEntryHintFor(locale string) string {
	switch {
	case s.environmentMissing():
		return l10n.T(locale, "shell.nav.new_task_hint.env_missing")
	case s.roundWorkActive():
		return l10n.T(locale, "shell.nav.new_task_hint.round_active")
	case canonicalPageID(s.selected) == "benchmarks" && s.benchFlowOpen && s.detailID == "" && s.resumeSource == nil && s.activeAgentBenchCurrent() == nil && s.preparingTask():
		return l10n.T(locale, "shell.nav.new_task_hint.already_preparing")
	}
	return ""
}
func (s *viewState) roundWorkActive() bool {
	if s.busy || s.newTaskPending || s.binding || s.running() != nil || s.queueActivity().active() ||
		(s.engineState.Origin != core.EngineOriginStandalone && (s.engineState.State == "starting" || s.engineState.State == "stopping")) {
		return true
	}
	if cur := s.localAgentBenchCurrent(); cur != nil && cur.active() {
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
func (s *viewState) resetWorkspace() {
	s.clearBenchmark()
	s.agentBench = &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: defaultAgentDriverID(nil)}
	s.sweeps, s.sweepResult, s.strataTune, s.deviceChecked, s.model, s.registry = nil, nil, nil, "", "", core.Registry{}
	s.initDir, s.engine, s.process, s.bindEndpoint, s.candidate = "", "", "", "", ""
	s.candidateInvalid, s.bindingStale, s.cleanArtifactsConfirm = false, false, false
	s.engineState, s.startup, s.processes, s.refreshFailure = core.EngineState{}, core.Startup{}, nil, nil
	s.runProgress, s.progress, s.resumeSource, s.detail, s.endpoint, s.pid, s.detailID = nil, nil, nil, nil, "", "", ""
	lockDo(&s.detailMu, func() { s.requestedDetail = "" })
	s.reportChoices.Clear()
	s.reportDialogOpen, s.reportDiscardConfirm, s.resumeDiscardConfirm, s.settingsLeaveConfirm, s.pendingNavAction = false, false, false, false, nil
	s.clearModelsReturn()
	s.installedFocusModel, s.installedFocusScroll = "", false
	s.servicesTab, s.benchmarksTab, s.reportsTab, s.settingsTab = servicesTabServices, benchmarksTabTasks, reportsTabList, settingsTabGeneral
	s.clients.detailOpen = false
	s.restoreOrDefaultModelsTab()
	s.historyQuery, s.historyStatusFilter, s.historyDetailPath = "", "", ""
	s.reportsUI, s.reports, s.reportsError, s.nodes.unifiedReports, s.nodes.reportsLoaded = reportsListUIState{}, nil, nil, nil, false
	s.resetReportCompare()
	s.closeOpenedReport()
	s.chatResetTransientUI()
	s.denied = map[string]bool{}
}

type benchmarkTask struct {
	lastVerify    time.Time
	stage, report string
	bindings      *benchmarkBindings
	start         startChainResult
	bundles, runs []string
	failure       *core.ApiError
}

func (s *viewState) clearBenchmark() {
	emitIf(s.taskCancel != nil, func() { s.taskCancel(); s.taskCancel = nil })
	s.task = benchmarkTask{}
	s.skipAutoModelAdopt, s.newTaskPending, s.lastCandidateEngine, s.lastCandidateInit = false, false, "", false
	s.selectedBundles, s.focusedRun, s.bindFailure, s.failedBundle = nil, "", nil, ""
}
func defaultSelectedBundles(bundles []inferyard.BundleProgress) map[string]bool {
	selected, hasCore, pickedFirst := map[string]bool{}, slices.ContainsFunc(bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == inferyard.DefaultBundleCore }), false
	for _, b := range bundles {
		pickDefault := b.Bundle != "" && ((hasCore && b.Bundle == inferyard.DefaultBundleCore) || (!hasCore && !pickedFirst))
		selected[b.Bundle], pickedFirst = pickDefault, pickedFirst || pickDefault
	}
	return selected
}
func (s *viewState) checkedBundles() (names []string) {
	if s.progress == nil {
		return nil
	}
	if s.selectedBundles == nil {
		s.selectedBundles = defaultSelectedBundles(s.progress.Bundles)
	}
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
	emitIf(s.sweepResult != nil, func() {
		s.sweepResult.returnToReports, s.sweepResult.returnReportRef, s.sweepResult.returnReportRun = false, "", 0
	})
	s.closeSweep()
	s.benchmarksTab, s.historyDetailPath = benchmarksTabTasks, ""
	emitIf(s.agentBench != nil, func() { s.agentBench.selected, s.agentBench.sweep = false, false })
	if s.newTaskPending {
		return
	}
	emitIf(s.taskCancel != nil, func() { s.taskCancel() })
	s.newTaskPending = true
	finish := func() {
		s.clearBenchmark()
		s.engine, s.model = engine, model
		emitIf(s.agentBench != nil, func() { s.agentBench.current, s.agentBench.opened = nil, nil })
		s.task.stage, s.detailID, s.focusedRun, s.resumeSource, s.failure = "prepare_candidate", "", "", nil, nil
		lockDo(&s.detailMu, func() { s.requestedDetail = "" })
		emitIf(s.openedReport != nil, func() { s.openedReport.releaseSVGStage() })
		s.selected, s.benchFlowOpen = "benchmarks", true
	}
	if s.service == nil && s.cancelRound == nil {
		finish()
		return
	}
	tasks := func() []core.RunTask {
		if s.runTasks != nil {
			return s.runTasks()
		}
		if s.cancelRound != nil {
			return slices.Clone(s.tasks)
		}
		if s.service != nil {
			return s.service.RunTasks()
		}
		return nil
	}
	cancelTask := func(id string) (core.RunTask, *core.ApiError) {
		if s.cancelRound != nil {
			return s.cancelRound(id)
		}
		if s.service != nil {
			return s.service.CancelRun(id)
		}
		return core.RunTask{}, core.Err("internal_error")
	}
	go func() {
		for {
			cancelled, cancelErr := map[string]bool{}, (*core.ApiError)(nil)
			for {
				pending := false
				for _, task := range tasks() {
					if terminal(task.State) {
						continue
					}
					pending = true
					if !cancelled[task.TaskId] {
						if _, e := cancelTask(task.TaskId); e != nil && !slices.ContainsFunc(tasks(), func(latest core.RunTask) bool { return latest.TaskId == task.TaskId && terminal(latest.State) }) {
							cancelErr = e
							break
						}
						cancelled[task.TaskId] = true
					}
				}
				if cancelErr != nil || !pending {
					break
				}
				if !taskWait(s.ctx) {
					cancelErr = core.Err("cancelled")
					break
				}
			}
			if s.ctx.Err() != nil {
				return
			}
			completed := make(chan bool, 1)
			s.updateView(func() {
				switch {
				case s.ctx.Err() != nil:
					completed <- true
				case cancelErr != nil:
					s.newTaskPending, s.failure = false, cancelErr
					completed <- true
				case !s.busy && !slices.ContainsFunc(tasks(), func(t core.RunTask) bool { return !terminal(t.State) }):
					finish()
					completed <- true
				default:
					completed <- false
				}
			})
			select {
			case done := <-completed:
				if done {
					return
				}
			case <-s.ctx.Done():
				return
			}
			if !taskWait(s.ctx) {
				return
			}
		}
	}()
}
func taskWait(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(100 * time.Millisecond):
		return true
	}
}

// --- Page Header Bar ---

type pageHeaderSpec struct {
	title           string
	badges, actions func()
}

func (s *viewState) shellContentTitle(trailingMeta func()) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	if areaW := s.shellContentAreaWidth(); areaW > 0 {
		setContentWidthHint(max(float32(280), areaW-t.Space.Inset.Page*2))
	}
	spec, collapsed := s.activePageHeader(), s.shell != nil && !s.shell.LeftExpanded()
	sidePad := max(float32(0), t.Space.Inset.Page-t.Space.Inset.Surface)
	padAttr := style.Padding(0)
	if s.shell == nil {
		padAttr = style.Padding(0, sidePad, 0, sidePad)
	}
	row := ui.Row().Key("content-title-bar").Lang(uiLang()).Style(wFill, style.MinWidth(0), style.Shrink(1), style.Height(style.Fill), style.Align(style.Center), padAttr, style.Gap(t.Space.Rel.Tight))
	compactHeader := compactForWidth(containerWidth(row, max(float32(280), s.shellContentAreaWidth()-t.Space.Inset.Page*2)), 560)
	design.TooltipGroup(row, func() {
		rowOf(t.Space.Rel.Tight, func() {
			if collapsed {
				if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
					collapseSlot("content-title-back", s.shellLeftHeader)
				}
			}
			keyRow("content-title-main", t.Space.Rel.Tight, func() {
				emitIf(spec.title != "", func() { headerHeading(spec.title) })
				emitIf(spec.badges != nil, spec.badges)
			}, style.Shrink(1), style.MinWidth(0), siblingPositionTransition())
		}, style.Shrink(1), style.MinWidth(0), style.Overflow(style.Clip))
		keyRow("content-title-actions", t.Space.Rel.Atomic, func() {
			emitIf(trailingMeta != nil, func() {
				keyRow("content-title-trailing-meta", t.Space.Rel.Atomic, trailingMeta, noShrink, siblingPositionTransition())
			})
			s.updateHeaderBadgeCompact(compactHeader, spec.actions != nil)
			emitIf(spec.actions != nil, spec.actions)
		}, style.Grow(1), noShrink, style.Justify(style.End))
	})
}
func (s *viewState) activePageHeader() pageHeaderSpec {
	page := canonicalPageID(s.selected)
	if !s.loaded || (s.hydrating && (page == "benchmarks" || page == "reports")) {
		titleKey := map[string]string{
			"benchmarks": pick(s.detailID != "", "shell.page.run_detail", "nav.benchmarks"),
			"chat":       "chat.nav.label", "space": "community.space.title", "settings": "nav.settings",
		}[page]
		if titleKey == "" {
			if idx := slices.IndexFunc(navigation, func(n navItem) bool { return n.id == page }); idx >= 0 {
				titleKey = navigation[idx].labelKey
			}
		}
		return pageHeaderSpec{title: tr(cmp.Or(titleKey, "shell.loading.getting_started"))}
	}
	headers := map[string]func() pageHeaderSpec{
		"chat": func() pageHeaderSpec {
			return pick(s.hasRunningChatTargets(), s.chatPageHeader, s.servicesPageHeader)()
		},
		"services": s.servicesPageHeader, "models": func() pageHeaderSpec { return s.assetPageHeader("nav.models") },
		"engines": func() pageHeaderSpec { return s.assetPageHeader("nav.engines") }, "benchmarks": s.benchmarksPageHeader,
		"optimize": s.optimizePageHeader, "reports": s.reportsPageHeader, "leaderboard": s.leaderboardPageHeader, "space": s.spacePageHeader,
		"settings": func() pageHeaderSpec { return pageHeaderSpec{title: tr("nav.settings")} },
	}
	return pick(headers[page] != nil, headers[page], s.overviewPageHeader)()
}
func (s *viewState) remoteNodeHeaderBadges(node core.NodeSnapshot) func() {
	return func() {
		statusText, statusKind := s.nodeStatusBadge(node)
		tight := compactForWidth(max(float32(320), s.shellContentAreaWidth()), 540)
		smBadge(s.nodeName(node), design.StateNeutral, badgeSoft).Style(styleIf(tight, style.MaxWidth(120)))
		adaptiveStatusBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: badgeDot}, tight).Style(styleIf(!tight, style.MinWidth(nodeStatusBadgeMinWidth())))
	}
}
func (s *viewState) headerStartModelButton(isRemote bool) {
	canOpen, tipKey := s.activeLauncherStatus()
	design.WithDisabledTooltip(pick(tipKey != "", tr(tipKey), ""), func() ui.Element {
		return headerPrimaryCTAButton(remixicon.Plus, tr("common.action.start_model"), "").Disabled(!canOpen || (!isRemote && s.serveProbing) || s.busy)
	}).OnClick(s.withNotify(s.openServiceParamsDrawerForNew))
}
func (s *viewState) servicesPageHeader() pageHeaderSpec {
	isRemote := s.remoteView()
	return pageHeaderSpec{
		title:  tr("nav.services"),
		badges: pick[func()](isRemote, s.remoteNodeHeaderBadges(s.activeNode()), nil),
		actions: func() {
			if s.servicesTab == servicesTabClients {
				headerRefreshIconButton(tr("services.clients.action.recheck"), s.clients.detecting).
					Key("clients-recheck").
					Disabled(s.clients.detecting || s.clients.anyBusy()).
					OnClick(s.act(s.recheckClients))
			}
			s.headerStartModelButton(isRemote)
		},
	}
}
func (s *viewState) assetPageHeader(titleKey string) pageHeaderSpec {
	isRemote, node, reg := s.remoteView(), s.activeNode(), s.activeRegistry()
	if isRemote {
		return pageHeaderSpec{title: tr(titleKey), badges: s.remoteNodeHeaderBadges(node), actions: func() {
			checking := s.nodeChecking(node.Record.NodeID)
			headerRefreshIconButton(tr("nodes.lib.rescan"), checking).Disabled(checking || s.busy).OnClick(s.withNotify(func() { s.probeNodes(node.Record.NodeID, true) }))
			headerPlainIconButton(remixicon.Eye, tr("nodes.action.config")).OnClick(s.withNotify(func() { s.openNodeConfig(node.Record.NodeID) }))
		}}
	}
	return pageHeaderSpec{title: tr(titleKey), actions: func() {
		headerRefreshIconButton(tr("models.action.rescan"), reg.Refreshing || s.refreshing).Disabled(s.busy || reg.Refreshing || s.refreshing).OnClick(s.withNotify(s.refreshAssetsAction))
	}}
}
func (s *viewState) benchmarksPageHeader() pageHeaderSpec {
	if s.detailID != "" {
		return pageHeaderSpec{title: tr("shell.page.run_detail")}
	}
	localTitle := tr(pick(s.localAgentBenchCurrent() != nil, "common.agent_interaction", "dashboard.title"))
	if s.remoteView() {
		if s.benchFlowOpen {
			node := s.activeNode()
			isAgent := s.agentBench != nil && s.agentBench.current != nil && s.agentBench.current.nodeID == node.Record.NodeID
			return pageHeaderSpec{title: tr(pick(isAgent, "common.agent_interaction", "dashboard.title")), badges: s.remoteNodeHeaderBadges(node)}
		}
		if s.benchmarksOwnsOpenedSweep() {
			return s.sweepResultPageHeader()
		}
		return s.benchmarksListPageHeader()
	}
	if s.newTaskPending {
		return pageHeaderSpec{title: localTitle}
	}
	if s.benchmarksOwnsOpenedSweep() {
		return s.sweepResultPageHeader()
	}
	if s.benchFlowOpen && !s.environmentMissing() {
		return pageHeaderSpec{title: localTitle, actions: func() {
			headerPlainIconButton(remixicon.History, tr("reports.tab.history")).OnClick(s.withNotify(func() { s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = true, false, benchmarksTabHistory }))
		}}
	}
	return s.benchmarksListPageHeader()
}
func (s *viewState) headerNewBenchmarkCTA(label string, onLocal, onRemote func()) {
	tip, onClick := s.benchmarkCreateAction(design.ContextLocale(), onLocal, onRemote)
	btn := design.WithDisabledTooltip(tip, func() ui.Element { return headerPrimaryCTAButton(remixicon.Plus, label, "").Disabled(tip != "") })
	emitIf(tip == "" && onClick != nil, func() { btn.OnClick(s.withNotify(onClick)) })
}
func (s *viewState) headerShareCardButton(enabled bool, build func() shareCardSpec) {
	siblingSlot("header-share-card-btn", func() {
		headerPlainIconButton(remixicon.Share, tr("share_card.action.export")).Disabled(!enabled).OnClick(s.withNotify(func() { emitIf(enabled, func() { s.openShareCard(build()) }) }))
	})
}
func (s *viewState) benchmarksListPageHeader() pageHeaderSpec {
	return pageHeaderSpec{
		title: tr("nav.benchmarks"), badges: pick[func()](s.remoteView(), s.remoteNodeHeaderBadges(s.activeNode()), nil),
		actions: func() {
			emitIf(s.hasActiveBenchmarkFlow(), func() {
				keyRow("bench-open-flow-action", design.TokensOf().Space.Rel.Atomic, func() {
					headerPlainIconButton(remixicon.Play, tr("benchmarks.action.open_flow")).OnClick(s.withNotify(func() { s.benchFlowOpen, s.benchmarksTab = true, benchmarksTabTasks }))
				}, collapseTransition())
			})
			headerPlainIconButton(remixicon.SlidersHorizontal, tr("nav.optimize")).Key("benchmarks-header-optimize").OnClick(s.withNotify(func() { s.openOptimizePage("", "", false) }))
			headerActionDivider()
			s.headerNewBenchmarkCTA(tr("benchmarks.action.new"), s.newBenchmark, s.openRemoteNewBenchmark)
		},
	}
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
				smBadge(s.nodeName(node), design.StateNeutral, badgeSoft).Style(styleIf(tight, style.MaxWidth(120)))
			}
			running := rec.State == core.SweepStateRunning
			adaptiveStatusBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeOptions{Size: design.SizeSM, Style: pick(running, badgeDot, badgeSoft), Live: running}, tight).Style(styleIf(!tight, style.MinWidth(sweepStateBadgeMinWidth())))
		},
		actions: func() {
			hasDone := slices.ContainsFunc(rec.Items, func(it core.SweepItem) bool { return it.Status == core.SweepItemDone && it.Metrics != nil })
			s.headerShareCardButton(hasDone, func() shareCardSpec { return buildSweepShareCard(design.ContextLocale(), rec) })
			switch {
			case rec.State == core.SweepStateRunning || r.continuingID == rec.ID:
				keyRow("sweep-header-cancel-action", design.TokensOf().Space.Rel.Atomic, func() {
					headerActionDivider()
					headerDangerIconButton(remixicon.Square, tr("sweep.action.cancel")).Disabled(r.cancellingID == rec.ID).OnClick(s.withNotify(func() { s.cancelSweep(rec.ID) }))
				}, collapseTransition())
			case rec.State == core.SweepStateInterrupted:
				keyRow("sweep-header-continue-action", design.TokensOf().Space.Rel.Atomic, func() {
					headerActionDivider()
					headerPrimaryCTAButton(remixicon.Play, tr("sweep.action.continue"), "").Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).OnClick(s.withNotify(func() { s.continueSweep(rec.ID, false) }))
				}, collapseTransition())
			}
		},
	}
}
func (s *viewState) reportsPageHeader() pageHeaderSpec {
	if s.nodes.compareOpen {
		return pageHeaderSpec{title: tr("nodes.compare.title"), actions: func() {
			cmpData := s.nodes.comparison
			s.headerShareCardButton(cmpData != nil && !s.nodes.compareLoading && s.nodes.compareErr == nil, func() shareCardSpec { return buildCompareShareCard(design.ContextLocale(), cmpData) })
			headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).Disabled(s.nodes.compareLoading || len(s.reportSummaries()) < 2).OnClick(s.withNotify(s.openReportComparePicker))
		}}
	}
	if s.agentBench != nil && s.agentBench.opened != nil {
		r := s.agentBench.opened
		return pageHeaderSpec{title: tr("agent_bench.result.title"), actions: func() {
			s.headerShareCardButton(r.result != nil && r.result.Metrics != nil, func() shareCardSpec {
				return buildAgentBenchShareCard(design.ContextLocale(), r, s.shareCardHardwareForNode(r.nodeID))
			})
			headerPlainIconButton(remixicon.RotateCw, tr("agent_bench.action.new_with_combo")).Disabled(s.busy).OnClick(s.withNotify(func() { s.newAgentBenchTask(r) }))
		}}
	}
	if s.openedReport != nil {
		report, ref := s.openedReport, s.openedReport.reference
		title, loaded, sweepID := trf("reports.detail.title_with_id", "id", displayName(ref)), !report.loading && report.failure == nil && report.index != nil && len(report.index.Runs) > 0, s.findSweepIDForOpenedReport()
		emitIf(loaded, func() { title = reportModel(report.index.Runs[report.run]) })
		return pageHeaderSpec{title: title, actions: func() {
			s.headerShareCardButton(loaded, func() shareCardSpec {
				rNode, _, ok := remoteReportReferenceParts(ref)
				return buildBatchReportShareCard(design.ContextLocale(), report.index.Runs, report.run, s.shareCardHardwareForNode(pick(ok, rNode, core.LocalNodeID)))
			})
			emitIf(sweepID != "", func() {
				collapseSlot("report-open-batch-action", func() {
					headerPlainIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).OnClick(s.withNotify(func() { s.openSweepFromReports(sweepID, ref) }))
				})
			})
			var run core.ReportRun
			canRun := false
			emitIf(loaded, func() {
				run, canRun = report.index.Runs[report.run], s.canRunReportRun(ref, report.index.Runs[report.run])
			})
			headerActionDivider()
			headerPrimaryCTAButton(remixicon.Play, tr("common.action.run_with_config"), "").Disabled(!canRun).OnClick(s.withNotify(func() { emitIf(canRun, func() { s.openServiceParamsFromReportRun(ref, run) }) }))
		}}
	}
	spec := pageHeaderSpec{title: tr("nav.reports")}
	switch s.reportsTab {
	case reportsTabList:
		spec.actions = func() {
			emitIf(len(s.sweeps) > 0, func() {
				keyRow("reports-view-batches-action", 0, func() {
					headerPlainIconButton(remixicon.SlidersHorizontal, tr("reports.action.view_batches")).OnClick(s.withNotify(func() { s.reportsTab = reportsTabSweeps }))
				}, collapseTransition())
			})
			headerPlainIconButton(remixicon.Layers, tr("nodes.compare.action")).Disabled(len(s.reportSummaries()) < 2).OnClick(s.withNotify(s.openReportComparePicker))
			headerActionDivider()
			headerPrimaryCTAButton(remixicon.Plus, tr("reports.dialog.create"), tr("reports.action.create_from_history")).OnClick(s.withNotify(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false }))
		}
	case reportsTabSweeps:
		spec.actions = func() {
			headerRefreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(s.withNotify(s.refreshAction))
			emitIf(len(s.sweeps) > 0, func() {
				keyRow("reports-sweeps-start-action", design.TokensOf().Space.Rel.Atomic, func() {
					headerActionDivider()
					s.headerNewBenchmarkCTA(tr("sweep.action.start"), s.openNewSweepBenchmark, s.openNewSweepBenchmark)
				}, collapseTransition())
			})
		}
	}
	return spec
}

// --- Sidebar Status Popovers & Notification Bell ---

type queueActivity struct{ running, waiting int }

func (q queueActivity) active() bool { return q.running+q.waiting > 0 }
func (s *viewState) runtimeQueueState(rt core.NodeRuntimeSlice) (q queueActivity, activeTasks []core.RunTask) {
	localAgent, agentListed := pick[*agentTask](!rt.IsRemote, s.localAgentBenchCurrent(), nil), false
	for _, task := range rt.Tasks {
		if terminal(task.State) {
			continue
		}
		activeTasks = append(activeTasks, task)
		*pick(task.Queued || task.State == "queued", &q.waiting, &q.running)++
		agentListed = agentListed || (localAgent != nil && task.TaskId == localAgent.id)
	}
	emitIf(!agentListed && localAgent != nil && localAgent.active(), func() { *pick(localAgent.stage == agentQueued, &q.waiting, &q.running)++ })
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
	dot, dotPulse, highlight, popNoPadding bool
	kind                             design.StateKind
	progress                         float64
	popWidth                         float32
	leading                          func()
	leadingWith                      func(hovered bool)
	leadingFor                       func(trigger ui.Element)
	onClick                          func()
	open                             *bool
	pop                              func(close func())
}

func (s *viewState) closeSidebarPopoversExcept(keep *bool) {
	for _, flag := range [7]*bool{&s.sidebarEnvOpen, &s.libraryHwExpanded, &s.sidebarServiceOpen, &s.sidebarQueueOpen, &s.sidebarDownloadOpen, &s.nodes.tunnelsOpen, &s.notifications().bellOpen} {
		emitIf(flag != keep, func() { *flag = false })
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
func sidebarCornerBadge(text string, bg style.Color, fixedH bool) {
	t := design.TokensOf()
	h := max(float32(16), singleLineTextHeight(t.Type.ShellDetail)+2)
	boxOf(func() { txtOf(text, t.Type.ShellDetail, solidContrastFg(bg), style.FontWeight(style.Bold), tnumSingle) },
		style.Position(style.Absolute), style.Top(0), style.Right(0), style.MinWidth(h),
		pick(fixedH, style.Height(h), style.MinHeight(h)),
		style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(bg), centerXY)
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
	exitedAlert, runningLike := len(exited) > 0 && len(active) == 0, len(active) > 0 || state == "running" || state == "starting" || state == "stopping"
	transitioning := state == "starting" || state == "stopping" || slices.ContainsFunc(active, func(st core.EngineState) bool { return st.State == "starting" || st.State == "stopping" })
	kind, highlight, label, badgeText := engineStateKind(state), false, "", ""
	var onClick func()
	switch {
	case exitedAlert:
		kind, highlight, onClick = design.StateDanger, true, func() { s.navigateTo("services", "") }
		label, badgeText = pick(len(exited) > 1, trf("sidebar.status.services_exited_count", "count", len(exited)), tr("sidebar.status.service_exited")), pick(len(exited) > 1, fmt.Sprintf("%d", len(exited)), "")
	case len(active) > 1:
		kind, label, badgeText = design.StateSuccess, trf("sidebar.status.services_running_count", "count", len(active)), fmt.Sprintf("%d", len(active))
	case state == "running" || state == "starting" || state == "stopping":
		label = tr("sidebar.status.service_" + state)
	case state == "orphaned" || state == "failed":
		label, highlight = tr("sidebar.status.service_"+state), true
	default:
		label = tr("sidebar.status.service_idle")
	}
	aria := pick(exitedAlert || len(active) > 1, label, trf("shell.header.engine_label", "status", stateLabelFor(design.ContextLocale(), state)))
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-engine-status", label: label, ariaLabel: aria, badgeText: badgeText,
		dot: !exitedAlert && badgeText == "" && runningLike, dotPulse: !exitedAlert && transitioning,
		kind: kind, highlight: highlight, popNoPadding: true, progress: -1, popWidth: currentTheme().Space(92), onClick: onClick,
		leadingWith: func(hovered bool) {
			t := design.TokensOf()
			if exitedAlert || state == "failed" || state == "orphaned" {
				svgGlyph(remixicon.CircleAlert, 15, t.State.ForKind(kind))
				return
			}
			design.Icon(remixicon.Server).Style(style.Width(15), style.Height(15), style.TextColor(pick(hovered || runningLike, t.Color.FgPrimary, t.Color.FgSecondary)), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary))).Role(ui.RoleNone)
		},
		open: &s.sidebarServiceOpen,
		pop: func(close func()) {
			keyCol("sidebar-service-pop-body", 0, func() {
				if len(active) > 1 || (len(active) == 1 && active[0].Origin == core.EngineOriginStandalone) {
					s.sidebarManagedServicesPopover(active, q.active(), close)
				} else {
					s.engineStatusPanel(q.active(), close)
				}
			}, sizeHeightTransition())
		},
	})
}
func sidebarPopoverFooterLink(key, label string, onClick func()) {
	t := design.TokensOf()
	innerR := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
	ui.Box().Key(key).Style(wFill, style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), siblingPositionTransition()).Children(func() {
		btn := applyHoverPressBg(
			ui.ButtonBase().Group().FocusRing(true).FocusRingOffset(-2).Style(
				wFill, style.MinHeight(t.Control.MD), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
				style.Radius(innerR), style.Cursor(style.CursorPointer),
			).Label(label).OnClick(onClick),
			style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false,
		)
		btn.Children(func() {
			fillRow(t.Space.Rel.Tight, func() {
				txtOf(label, t.Type.Caption, t.Color.FgSecondary, style.FontWeight(500), growMin0, style.SingleLine(true), style.Of(hoverPressFg(t.Color.FgPrimary)...))
				design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), noShrink, style.TextColor(t.Color.FgTertiary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary))).Role(ui.RoleNone)
			})
		})
	})
}
func (s *viewState) sidebarManagedServicesPopover(active []core.EngineState, runActive bool, close func()) {
	t, title := design.TokensOf(), trf("sidebar.popover.title", "count", len(active))
	vStack(0, func() {
		hCenter(t.Space.Rel.Tight, func() {
			decorIcon(remixicon.Server, 15, t.Color.Success.Fg)
			heading(title, 3).Style(growMin0)
		}).Style(wFill, style.Padding(t.Space.Inset.NestedX, t.Card.Padding))
		cardDivider()
		ui.Column().Style(wFill, style.Padding(0, t.Card.Padding)).Children(func() {
			verticalFadeScrollBleed("sidebar-svc-list", 320, title, t.Card.Padding, func() {
				staggerColumn("sidebar-status-services-list", 0, func(items *design.StaggerList) {
					for idx, svc := range active {
						idx, svc := idx, svc
						items.Item("sidebar-svc-"+serviceKey(svc), func() {
							modelName := s.serviceModelTitle(svc)
							uiURL, canOpen, _ := serviceWebUIInfo(svc)
							_, hasEndpoint := serviceEndpointDisplay(svc)
							vStack(0, func() {
								emitIf(idx > 0, func() { cardDivider() })
								ui.Column().Style(wFill, style.Padding(t.Space.Inset.NestedX, 0), style.Gap(t.Space.Rel.Tight)).Children(func() {
									hRow(t.Space.Rel.Tight, func() {
										centeredSlot(15, 15, func() { renderBrandModelIcon(s.modelIconHint(modelName), 14) })
										truncTextMiddle(modelName, t.Type.Caption, 600, t.Color.FgPrimary, false).Style(style.Grow(1))
										emitIf(svc.LANAccess, func() { smBadge(tr("services.card.badge.lan"), design.StateWarning, badgeSoft) })
										emitIf(svc.Port > 0, func() { captionNum(fmt.Sprintf(":%d", svc.Port)).Style(singleEnd) })
									}).Style(style.MinWidth(0))
									tipRow(t.Space.Rel.Atomic, func() {
										emitIf(canOpen, func() {
											outlineIconButton(remixicon.ExternalLink, tr("common.web_ui")).Label(tr("common.web_ui") + " · " + modelName).OnClick(s.withNotify(func() { s.openEngineWebUI(uiURL) }))
										})
										emitIf(hasEndpoint, func() {
											outlineIconButton(remixicon.Copy, tr("common.copy")).Label(tr("common.copy") + " · " + modelName).OnClick(s.withNotify(func() { s.copyServiceEndpoint(svc) }))
										})
										ui.Box().Style(style.Grow(1))
										dangerIconButton(remixicon.Square, tr("common.stop")).Label(tr("common.stop") + " · " + modelName).Disabled(!s.serviceStopEnabled(svc, runActive)).
											OnClick(s.withNotify(func() {
												s.pendingDestructive = s.destructiveRequestFor(pick(svc.ServiceID != "", destructiveOption{kind: destructiveStopService, id: svc.ServiceID}, destructiveOption{kind: destructiveStopEngine, id: "header"}))
												close()
											}))
									}, wFill, style.Wrap(true))
								})
							})
						})
					}
				})
			})
		})
		cardDivider()
		sidebarPopoverFooterLink("sidebar-service-open-btn", tr("sidebar.status.open_services"), s.withNotify(func() { s.navigateTo("services", ""); close() }))
	})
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
		leading: func() { sidebarQueueLeading((rt.Online && q.running > 0) || preparing) }, open: &s.sidebarQueueOpen,
		pop: func(close func()) {
			t, loc, queueTitle := design.TokensOf(), design.ContextLocale(), tr("shell.header.task_queue")
			badgeMinW := dotBadgeMinWidth(currentTheme().Rem(.86), t.Space.Rel.Tight*2+2, label, tr("sidebar.status.queue_preparing"), trf("sidebar.status.queue_running", "running", 99), trf("sidebar.status.queue_running_waiting", "running", 99, "waiting", 99))
			statusMinW := min(dotBadgeMinWidth(t.Type.Caption, 0, stateLabelFor(loc, "starting"), stateLabelFor(loc, "running"), stateLabelFor(loc, "cancelling"), l10n.T(loc, "common.task.queued"), l10n.T(loc, "common.task.prep.switching_service"), l10n.T(loc, "common.task.prep.starting_engine"), l10n.T(loc, "common.task.prep.binding")), max(float32(108), c.Theme().Space(30)))
			vStack(t.Space.Rel.Tight, func() {
				hRow(t.Space.Rel.Tight, func() {
					heading(queueTitle, 3).Style(growMin0)
					smBadge(label, design.StateActive, badgeSoft).Style(style.MinWidth(badgeMinW))
				})
				verticalFadeScrollBleed("sidebar-queue-list", 320, queueTitle, t.Card.Padding, func() {
					staggerColumn("sidebar-status-queue-list", 0, func(qItems *design.StaggerList) {
						for idx, raw := range activeTasks {
							idx, task := idx, raw
							qItems.Item("sidebar-queue-"+task.TaskId, func() {
								vStack(0, func() {
									emitIf(idx > 0, func() { cardDivider() })
									isRunning, title := rt.Online && !task.Queued && task.State != "queued", tr("common.agent_interaction")
									if rt.IsRemote {
										task = s.effectiveLiveTask(s.enrichTaskForDisplay(task))
										title = benchmarkTaskTitle(task)
									} else if task.Bundle != nil {
										title = *task.Bundle
									}
									rowOf(t.Space.Rel.Tight, func() {
										queueTaskIndicator(isRunning)
										truncTextMiddle(title, t.Type.Caption, 400, t.Color.FgPrimary, false).Style(style.Grow(1))
										statusLabel := taskLabelFor(loc, task)
										boxOf(func() {
											tipTrunc(capTxt(statusLabel, t.Color.FgSecondary, tnumSingle, style.MinWidth(0), maxFill), statusLabel, t.Type.Caption, false)
										}, style.Width(statusMinW), noShrink, style.Align(style.End), style.Justify(style.Center))
									}, fillMin0, style.Padding(t.Space.Inset.NestedY, 0))
								})
							})
						}
					})
				})
				outlineButton(tr("sidebar.status.open_benchmarks")).Style(style.AlignSelf(style.Start)).OnClick(s.withNotify(func() { s.navigateTo("benchmarks", ""); close() }))
			})
		},
	})
}
func (s *viewState) sidebarDownloadRow() {
	n := s.activeDownloadCount()
	if n <= 0 {
		return
	}
	var total, done int64
	for _, task := range s.downloads {
		if task.State == "downloading" && task.TotalBytes != nil && *task.TotalBytes > 0 {
			total, done = total+*task.TotalBytes, done+task.DownloadedBytes
		}
	}
	pct, label := -1.0, trf("sidebar.status.downloads_active", "count", n)
	emitIf(total > 0, func() { pct = max(0.0, min(1.0, float64(done)/float64(total))) })
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-download-status", label: pick(pct >= 0, fmt.Sprintf("%s · %d%%", label, int(pct*100)), label), ariaLabel: label, badgeText: fmt.Sprintf("%d", n), kind: design.StateActive, progress: pct,
		leadingFor: func(anchor ui.Element) { remixicon.Icon(remixicon.Download, 15, design.TokensOf().State.ForKind(design.StateActive), anchor) }, open: &s.sidebarDownloadOpen,
		pop: func(close func()) {
			ui.Text(label).Style(style.FontFeatures("tnum"))
			button(tr("sidebar.status.open_downloads")).Style(style.AlignSelf(style.Start)).OnClick(s.withNotify(func() { s.navigateTo(s.downloadsPage(), ""); close() }))
		},
	})
}
func (s *viewState) sidebarStatusRow(sp sidebarStatusSpec) {
	t, theme, scale, sz, rad := design.TokensOf(), currentTheme(), design.StateScale(sp.kind), s.sidebarFooterButtonSize(), s.sidebarFooterButtonRadius()
	aria, tip, isOpen := cmp.Or(sp.ariaLabel, sp.label), cmp.Or(sp.label, sp.ariaLabel), sp.open != nil && *sp.open
	hoverBg := t.Color.Surface.Mix(t.Color.Sunken, 0.55)
	pressedBg := t.Color.Surface.Mix(t.Color.Sunken, 0.3)
	anchor := ui.Box().Key(sp.key).Group().FocusRing(true).FocusRingOffset(-2).Style(style.Width(sz), style.Height(sz), style.Radius(rad), centerXY, noShrink,
		style.Background(style.Transparent), style.Y(0),
		style.Pressed(style.Background(pressedBg), style.Y(1)),
		style.Disabled(style.Y(0)),
		pick(sp.highlight, style.Background(scale.SubtleBg), pick(isOpen, style.Background(t.Color.Surface), style.Hover(style.Background(hoverBg)))),
		design.ButtonTransition(true), collapseTransition()).Role(ui.RoleButton).Focusable().Label(aria)
	anchor.OnClick(s.withNotify(func() {
		if sp.onClick != nil {
			s.closeSidebarPopoversExcept(nil)
			sp.onClick()
		} else if sp.open != nil && sp.pop != nil {
			next := !*sp.open
			s.closeSidebarPopoversExcept(sp.open)
			*sp.open = next
		}
	}))
	anchor.Children(func() {
		if sp.leadingFor != nil {
			sp.leadingFor(anchor)
		} else if sp.leadingWith != nil {
			sp.leadingWith(isOpen)
		} else if sp.leading != nil {
			sp.leading()
		}
		if sp.badgeText != "" {
			sidebarCornerBadge(sp.badgeText, firstColor(scale.Solid, t.State.ForKind(sp.kind)), false)
		} else if sp.dot {
			renderPulsingCornerDot("sidebar-status-dot-"+sp.key, 7, 4, t.State.ForKind(sp.kind), sp.dotPulse, 0.55)
		}
		emitIf(sp.progress >= 0, func() {
			boxOf(func() { progressBar(sp.progress, sp.label).Style(style.Height(2)) }, style.Position(style.Absolute), style.Left(t.Space.Inset.ControlY), style.Right(t.Space.Inset.ControlY), style.Bottom(t.Space.Inset.ControlY))
		})
	})
	emitIf(!isOpen, func() { design.Tooltip(anchor, tip) })
	emitIf(sp.open != nil && sp.pop != nil, func() {
		width := cmp.Or(sp.popWidth, theme.Space(78))
		if winW := currentWindowSize().Width; winW > 0 {
			width = min(width, max(float32(220), winW-t.Space.Rel.Chapter))
		}
		studioPopover(anchor, sp.open, popoverMotion{kind: design.MotionMenu, width: width}, func(panel ui.Element) {
			panel.Style(style.Width(width), maxFill,
				styleIf(sp.popNoPadding, style.Of(style.Padding(0), style.Gap(0))),
			).Label(trf("shell.header.status_panel_label", "label", aria))
			popoverBody(panel, func() { sp.pop(func() { *sp.open = false; notifyActiveView() }) })
		}, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: t.Space.Rel.Tight, EdgeMargin: t.Space.Rel.Group})
	})
}
func (s *viewState) notificationBell(maxCanvasWidth float32) {
	t, theme, nc := design.TokensOf(), currentTheme(), s.notifications()
	unread := s.visibleAttentionUnreadCount()
	label := pick(unread > 0, trf("notif.bell_unread", "count", unread), tr("notif.title"))
	ui.Column().Key("notification-bell").Style(noShrink).Children(func() {
		sz, rad, glyph := s.sidebarFooterButtonSize(), s.sidebarFooterButtonRadius(), s.sidebarFooterIconGlyphSize()
		hoverBg, pressedBg := t.Color.Surface.Mix(t.Color.Sunken, 0.55), t.Color.Surface.Mix(t.Color.Sunken, 0.3)
		restFg := pick(unread > 0 || nc.bellOpen, t.Color.FgPrimary, t.Color.FgSecondary)
		anchor := ui.ButtonBase().FocusRing(true).FocusRingOffset(-2).Style(style.Width(sz), style.Height(sz), style.Radius(rad), centerXY,
			style.Background(style.Transparent), style.Y(0),
			style.Hover(style.Background(hoverBg)), style.Pressed(style.Background(pressedBg), style.Y(1)), style.Disabled(style.Y(0)),
			styleIf(nc.bellOpen, style.Background(t.Color.Surface)),
			design.ButtonTransition(true)).Label(label)
		guardElementPress(anchor)
		anchor.Children(func() {
			remixicon.IconWithHover(remixicon.Bell, glyph, restFg, t.Color.FgPrimary, anchor)
			emitIf(unread > 0, func() {
				sidebarCornerBadge(pick(unread > 99, "99+", fmt.Sprintf("%d", unread)), firstColor(design.PaletteFor(theme.Dark).Buttons.DangerSolid, t.Color.Danger.Solid), true)
			})
		})
		anchor.OnClick(s.withNotify(func() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
			emitIf(next, func() { nc.markPassiveRead(); s.syncWindowTitle() })
		}))
		emitIf(!nc.bellOpen, func() { design.Tooltip(anchor, label) })
		popWidth := pick(maxCanvasWidth > 0, min(float32(344), max(float32(200), maxCanvasWidth)), float32(344))
		studioPopover(anchor, &nc.bellOpen, popoverMotion{kind: design.MotionSubmenu, width: popWidth}, func(panel ui.Element) {
			panel.Style(style.Margin(0, 0, 0, t.Space.Rel.Group), style.Padding(0), style.Gap(0), style.Width(popWidth), maxFill).Label(tr("notif.list_label"))
			popoverBody(panel, func() {
				inbox := nc.inboxItems()
				keyCol("notif-inbox-panel", 0, func() {
					hRow(t.Space.Rel.Tight, func() {
						titleText := tr("notif.title")
						tipTrunc(bodyTxt(titleText, t.Color.FgPrimary, style.FontWeight(style.Bold), growMin0, style.SingleLine(true)).Role(ui.RoleHeading).Level(3), titleText, t.Type.Body, true)
						emitIf(len(inbox) > 0, func() {
							inlineButton(design.ButtonGhost, tr("notif.mark_all_read")).OnClick(s.withNotify(s.markAllNotificationsRead))
						})
					}).Style(style.MinHeight(t.Control.SM), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))
					cardDivider()
					if len(inbox) == 0 {
						ui.Column().Style(wFill, centerXY, style.Padding(t.Space.Inset.Page, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Tight)).Children(func() {
							iconTileBox(36, t.Radius.Full, t.Color.Sunken, style.Color{}, remixicon.Bell, 16, t.Color.FgTertiary)
							secondaryCaption(tr("notif.empty"))
						})
						return
					}
					scrollHost, scrollSt := ui.Column().Key("notif-inbox-scroll-host").Style(wFill, style.MaxHeight(380)), *pageStateOr("notif-inbox-scroll-state", ui.NewScrollState)
					scrollHost.Children(func() {
						sc := ui.ScrollView().Key("notif-inbox-scroll").Style(wFill, style.MaxHeight(380)).TrackScroll(scrollSt).Scrollbars(false)
						ui.Effect(func() {
							y, maxY, hostH := scrollSt.Y(), scrollSt.MaxY(), cmp.Or(scrollHost.Size().Get().Height, float32(380))
							if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, min(float32(0.14), max(float32(0.04), 18/hostH))); ok {
								sc.Mask(ui.Mask{Image: g})
							} else {
								sc.Mask()
							}
						})
						now, rowPadX, anchors := time.Now(), max(t.Space.Inset.Surface, scrollbarGutter), make([]scrollGroupAnchor, 0, len(inbox))
						sc.Children(func() {
							staggerColumn("sidebar-notifications-list", 0, func(items *design.StaggerList) {
								for idx, item := range inbox {
									idx, item, lbl := idx, item, recencyGroupLabel(now, item.CreatedAt)
									items.Item("inbox-"+item.ID, func() {
										var rowEl ui.Element
										vStack(0, func() {
											emitIf(idx > 0, func() { cardDivider() })
											rowEl = boxOf(func() { s.notificationCardInner(item, false) }, wFill, style.Padding(t.Space.Inset.NestedX, rowPadX), styleIf(!item.Read && notificationIsAttention(item.Kind, item.NeedsDecision), style.Background(t.Color.Sunken)))
										})
										emitIf(lbl != "", func() { anchors = append(anchors, scrollGroupAnchor{lbl, rowEl}) })
									})
								}
							})
						})
						design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{Key: "notif-inbox", Scroll: scrollSt, Vertical: true, SurfaceColor: t.Color.Elevated, GroupLabel: buildGroupLabelLookup(sc, scrollSt.Y, anchors)})
					})
				}, style.MinHeight(140), sizeHeightTransition())
			})
		}, ui.Placement{Side: ui.SideRight, Align: style.End, EdgeMargin: t.Space.Rel.Group})
	})
}

// --- App Self-Update Badge, Settings Row & Dialog ---

var openUpdatePathFunc = core.OpenPathInOS
var updateCheckErrorCodes = map[string]bool{
	"update_check_failed": true, "update_network_error": true, "update_timeout": true, "update_rate_limited": true,
	"update_parse_failed": true, "update_invalid_proxy": true, "update_invalid_url": true, "update_version_invalid": true,
}

func updateBadgePresentationFor(locale string, st core.UpdateState) (string, design.StateKind, func() *ui.SVG, bool) {
	switch st.State {
	case core.UpdateAvailable:
		if st.Release != nil && st.Release.Version != "" {
			return l10n.Tf(locale, "update.badge.available_version", "version", st.Release.Version), design.StateActive, remixicon.ArrowUp, false
		}
		return l10n.T(locale, "update.badge.available"), design.StateActive, remixicon.ArrowUp, false
	case core.UpdateDownloading:
		if st.TotalBytes != nil && *st.TotalBytes > 0 && st.DownloadedBytes >= 0 {
			return l10n.Tf(locale, "update.badge.downloading_pct", "pct", fmt.Sprintf("%.0f", min(100.0, float64(st.DownloadedBytes)*100/float64(*st.TotalBytes)))), design.StateActive, remixicon.Download, true
		}
		return l10n.T(locale, "update.badge.downloading"), design.StateActive, remixicon.Download, true
	case core.UpdateVerifying, core.UpdateApplying:
		return l10n.T(locale, pick(st.State == core.UpdateVerifying, "update.badge.verifying", "update.badge.applying")), design.StateActive, remixicon.RefreshCw, true
	case core.UpdateError:
		if st.Release != nil {
			return l10n.T(locale, "update.badge.error"), design.StateDanger, remixicon.CircleAlert, false
		}
	}
	return "", design.StateNeutral, remixicon.Info, false
}
func updateSettingsStatusFor(locale string, st core.UpdateState) (string, design.StateKind) {
	relVer := func(withVer, plain string) string {
		if st.Release != nil {
			return l10n.Tf(locale, withVer, "version", st.Release.Version)
		}
		return l10n.T(locale, plain)
	}
	switch st.State {
	case core.UpdateChecking:
		return pick(st.ManualCheck, l10n.T(locale, "update.status.checking"), ""), pick(st.ManualCheck, design.StateActive, design.StateNeutral)
	case core.UpdateUpToDate:
		return l10n.T(locale, "update.status.up_to_date"), design.StateSuccess
	case core.UpdateAvailable:
		return relVer("update.status.available_version", "update.badge.available"), design.StateActive
	case core.UpdateDownloading:
		return l10n.Tf(locale, "update.status.downloading", "progress", formatUpdateProgress(st)), design.StateActive
	case core.UpdateVerifying, core.UpdateApplying:
		return l10n.T(locale, pick(st.State == core.UpdateVerifying, "update.status.verifying", "update.status.applying")), design.StateActive
	case core.UpdateReadyToApply:
		return relVer("update.status.ready_version", "update.status.ready"), design.StateSuccess
	case core.UpdateError:
		return cmp.Or(st.ErrorMessage, l10n.T(locale, "update.status.check_failed")), design.StateDanger
	}
	return "", design.StateNeutral
}
func formatUpdateProgress(st core.UpdateState) string {
	done := formatBytes(&st.DownloadedBytes)
	emitIf(st.TotalBytes != nil && *st.TotalBytes > 0, func() { done += " / " + formatBytes(st.TotalBytes) })
	emitIf(st.BytesPerSecond != nil && *st.BytesPerSecond > 0, func() { bps := int64(*st.BytesPerSecond); done += " · " + formatBytes(&bps) + "/s" })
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
	}
	return ""
}
func updateReleaseURL(rel *core.UpdateRelease) string {
	if rel != nil && strings.HasPrefix(strings.TrimSpace(rel.ReleaseURL), "https://") {
		return strings.TrimSpace(rel.ReleaseURL)
	}
	return ""
}
func (s *viewState) applyUpdateState(next core.UpdateState) {
	emitIf(next.State != "" && (s.updateState.State == "" || next.Seq >= s.updateState.Seq), func() { s.updateState = next })
}
func (s *viewState) currentUpdateState() core.UpdateState {
	st := s.updateState
	st.CurrentVersion, st.State = cmp.Or(st.CurrentVersion, core.Version), cmp.Or(st.State, core.UpdateIdle)
	return st
}
func (s *viewState) effectiveUpdateWorkloads() core.UpdateActiveWorkloads {
	w := s.updateState.Workloads
	emitIf(s.queueActivity().active(), func() { q := s.queueActivity(); w.ActiveRuns = max(w.ActiveRuns, q.running+q.waiting) })
	w.ActiveDownloads = max(w.ActiveDownloads, s.activeDownloadCount())
	return w
}
func (s *viewState) runUpdateRPC(call func(context.Context) (core.UpdateState, error), onDone func(core.UpdateState, error)) {
	if s.updateRPCBusy || call == nil {
		return
	}
	ctx := s.nodeContext()
	s.updateRPCBusy = true
	go func() {
		st, err := call(ctx)
		s.runOnUI(func() {
			s.updateRPCBusy = false
			s.applyUpdateState(st)
			emitIf(onDone != nil, func() { onDone(st, err) })
		})
	}()
}
func (s *viewState) triggerUpdateCheck() {
	fn := s.updateCheckFn
	emitIf(fn == nil && s.service != nil, func() { fn = s.service.CheckForUpdate })
	s.runUpdateRPC(fn, nil)
}
func (s *viewState) triggerUpdateStart() {
	fn := s.updateStartFn
	emitIf(fn == nil && s.service != nil, func() { fn = s.service.StartOneClickUpdate })
	emitIf(fn != nil, fn)
}
func (s *viewState) triggerUpdateCancel() {
	fn := s.updateCancelFn
	emitIf(fn == nil && s.service != nil, func() { fn = s.service.CancelUpdate })
	emitIf(fn != nil, func() { s.applyUpdateState(fn()) })
}
func (s *viewState) triggerUpdateApply(confirmStop bool) {
	fn := s.updateApplyFn
	emitIf(fn == nil && s.service != nil, func() { fn = s.service.ApplyUpdate })
	emitIf(fn != nil, func() {
		s.runUpdateRPC(func(ctx context.Context) (core.UpdateState, error) { return fn(ctx, confirmStop) }, func(st core.UpdateState, err error) {
			emitIf(errors.Is(err, core.ErrUpdateWorkloadActive) || st.State == core.UpdateError, func() { s.updateDialogOpen = true })
		})
	})
}
func (s *viewState) openUpdateURL(rawURL string) {
	if rawURL = strings.TrimSpace(rawURL); strings.HasPrefix(rawURL, "https://") {
		ui.Current().OpenURLThen(rawURL, func(err error) {
			emitIf(err != nil, func() { s.enqueueErrorToast(l10n.TR("update.toast.release_open_failed")) })
		})
	}
}
func updateDotSpec(st core.UpdateState) (dots.PatternName, float64, style.Color, bool) {
	t := design.TokensOf()
	switch st.State {
	case core.UpdateChecking:
		return dots.PatternRadar, 0, t.Color.Active.Solid, true
	case core.UpdateDownloading:
		v := progressValue(st.DownloadedBytes, st.TotalBytes)
		return pick(v >= 0, dots.PatternProgressRing, dots.PatternOrbit), max(0, v), t.Color.Active.Solid, true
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
	}
	return "", 0, style.Transparent, false
}
func (s *viewState) updateHeaderBadgeCompact(compact, withDivider bool) {
	st, t, loc := s.currentUpdateState(), design.TokensOf(), design.ContextLocale()
	if st.State == core.UpdateReadyToApply {
		tooltip := l10n.T(loc, "update.tooltip.restart_to_update")
		if st.Release != nil {
			if ver := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v"); ver != "" {
				tooltip = l10n.Tf(loc, "update.tooltip.restart_to_update_version", "version", ver)
			}
		}
		label, m, sc, dark := tr("update.action.restart_to_update"), design.TactileButtonMetricsFor(design.SizeMD), design.StateScale(design.StateSuccess), currentTheme().Dark
		var vt design.TactileVariantTokens
		switch {
		case currentPreferences().HighContrast:
			vt = design.TactileLightTintedTokens(sc.SubtleBg, t.Color.SurfaceHover, t.Color.SurfacePressed, sc.Border, sc.Border, sc.Border, sc.Fg, dark)
		case dark:
			vt = design.TactileLightTintedTokens(t.Color.Surface.Mix(sc.Solid, .18), t.Color.Surface.Mix(sc.Solid, .27), t.Color.Surface.Mix(sc.Solid, .35), sc.Solid.Alpha(.50), sc.Solid.Alpha(.68), sc.Solid.Alpha(.82), sc.Solid.Mix(t.Color.FgPrimary, .32), true)
		default:
			vt = design.TactileLightTintedTokens(t.Color.Surface.Mix(sc.Solid, .09), t.Color.Surface.Mix(sc.Solid, .16), t.Color.Surface.Mix(sc.Solid, .24), sc.Solid.Alpha(.36), sc.Solid.Alpha(.52), sc.Solid.Alpha(.66), sc.Solid.Mix(t.Color.FgPrimary, .22), false)
		}
		keyRow("update-header-slot", t.Space.Rel.Atomic, func() {
			b := ui.ButtonBase().Key("update-header-restart").Style(style.Height(m.Height), noShrink, style.AlignSelf(style.Center), centerXY, styleIf(compact, style.Width(m.Height))).Label(pick(compact, tooltip, label)).Disabled(s.updateRPCBusy)
			emitIf(!compact, func() { applyButtonOpticalPaddingWithMetrics(b, m, buttonIconLeading) })
			fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
			b.Children(func() {
				if compact {
					remixicon.Icon(remixicon.RotateCw, m.IconSize, fg, b)
				} else {
					rowOf(m.IconGap, func() {
						remixicon.Icon(remixicon.RotateCw, m.IconSize, fg, b)
						txtOf(label, m.LabelSize, fg, style.FontWeight(600), style.SingleLine(true)).Role(ui.RoleNone)
					})
				}
			})
			design.Tooltip(b, tooltip)
			b.OnClick(s.withNotify(func() {
				if s.updateRPCBusy {
					return
				}
				emitIf(s.service != nil, func() { s.updateState.Workloads = s.service.ActiveUpdateWorkloads() })
				if s.effectiveUpdateWorkloads().Any() {
					s.updateDialogOpen = true
					return
				}
				s.triggerUpdateApply(false)
			}))
			emitIf(withDivider, headerActionDivider)
		}, noShrink, collapseTransition())
		return
	}
	label, kind, icon, animated := updateBadgePresentationFor(loc, st)
	if label == "" {
		return
	}
	color, iconSlot := t.State.ForKind(kind), currentTheme().Space(4)
	renderGlyph := func() {
		if animated {
			if pat, val, dotCol, ok := updateDotSpec(st); ok {
				design.DotProgressMorph("update-header-dots", pat, val, 14, dotCol, "")
			}
		} else {
			design.Icon(icon).Style(style.Width(iconSlot), style.Height(iconSlot), style.TextColor(color))
		}
	}
	keyRow("update-header-slot", t.Space.Rel.Atomic, func() {
		m := design.TactileButtonMetricsFor(design.SizeMD)
		m.Radius = t.Radius.SM
		b := ui.ButtonBase().Key("update-header-badge").Style(style.Height(m.Height), noShrink, style.AlignSelf(style.Center), centerXY).Label(label)
		applyTactileButtonMaterial(b, design.TactileGhostTokens(currentTheme().Dark), m)
		if compact {
			b.Style(style.Width(m.Height), style.Padding(0)).Children(renderGlyph)
			design.Tooltip(b, label)
		} else {
			maxLabelW := dotBadgeMinWidth(t.Type.Caption, 0, label, tr("update.badge.downloading"), trf("update.badge.downloading_pct", "pct", 100), tr("update.badge.verifying"), tr("update.badge.applying"))
			b.Style(style.Padding(0, t.Space.Inset.ControlCompact), style.MinWidth(maxLabelW+iconSlot+t.Space.Rel.Atomic+t.Space.Inset.ControlCompact*2)).Children(func() {
				hCenter(t.Space.Rel.Atomic, func() { centeredSlot(iconSlot, iconSlot, renderGlyph); capTxt(label, color, tnumSingle) })
			})
		}
		b.OnClick(s.flagClick(&s.updateDialogOpen, true))
		emitIf(withDivider, headerActionDivider)
	}, noShrink, collapseTransition())
}
func updateExternalButton(label string) ui.Element {
	return trailingIconButton(design.ButtonOutline, label, remixicon.ArrowUpRight).Style(style.Cursor(style.CursorPointer))
}
func (s *viewState) updateSettingRow() {
	st, t := s.currentUpdateState(), design.TokensOf()
	versionText := tr("update.current_version") + " v" + strings.TrimPrefix(st.CurrentVersion, "v")
	cliText, cliKind, cliHighlighted := "", design.StateNeutral, false
	if ver := strings.TrimPrefix(strings.TrimSpace(emptyText(s.ready.CLI.Version)), "v"); ver != "" {
		cliHighlighted = s.ready.CLI.Status == "outdated"
		cliText, cliKind = trf(pick(!cliHighlighted && s.ready.CLI.Source == "builtin", "common.builtin_core_version", "common.cli_version"), "version", ver), pick(cliHighlighted, design.StateWarning, design.StateNeutral)
	} else if s.ready.CLI.Status == "not_found" {
		cliText, cliKind, cliHighlighted = tr("update.cli_not_installed"), design.StateWarning, true
	}
	statusText, statusKind := updateSettingsStatusFor(design.ContextLocale(), st)
	busy := s.updateRPCBusy || st.State == core.UpdateChecking || st.State == core.UpdateDownloading || st.State == core.UpdateVerifying || st.State == core.UpdateApplying
	hasDetail := st.Release != nil || st.State == core.UpdateReadyToApply || st.State == core.UpdateError
	outerRow := ui.Row().Key("update-setting-row").Style(wFill, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section), sizeHeightTransition())
	outerW := containerWidth(outerRow, 0)
	subFallback := pick(outerW >= 480, max(float32(180), outerW-260-t.Space.Rel.Section), outerW)
	outerRow.Children(func() {
		lineH := captionLineHeight()
		ui.Column().Style(style.Grow(1), style.MinWidth(180), maxFill, style.Gap(t.Space.Rel.Atomic)).Children(func() {
			balancedText(tr("update.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
			subRow := ui.Row().Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			sep := pick(compactForWidth(containerWidth(subRow, subFallback), 420), "", "· ")
			subRow.Children(func() {
				tipTrunc(captionNum(versionText).Style(singleMin0), versionText, t.Type.Caption, false)
				emitIf(cliText != "", func() {
					design.TooltipIfTruncated(capTxt(sep+cliText, pick(cliHighlighted, t.State.ForKind(cliKind), t.Color.FgSecondary), tnumSingle, style.MinWidth(0)), sep+cliText, cliText, t.Type.Caption, false)
				})
			})
			ui.Box().Key("update-setting-status-slot").Style(fillMin0, style.MinHeight(lineH), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
				if statusText != "" {
					tipTrunc(capTxt(statusText, t.State.ForKind(statusKind), tnumSingle, style.MinWidth(0)), statusText, t.Type.Caption, false)
				} else {
					ui.Box().Style(style.Height(lineH))
				}
			})
		})
		keyRow("update-setting-actions", t.Space.Rel.Tight, func() {
			emitIf(hasDetail, func() {
				collapseSlot("update-setting-view-btn", func() { outlineButton(tr("update.action.view")).OnClick(s.flagClick(&s.updateDialogOpen, true)) })
			})
			ui.Box().Key("update-setting-check-btn").Style(noShrink).Children(func() {
				button(tr("update.action.check")).Disabled(busy).OnClick(s.withNotify(func() { s.updateDialogOpen = true; s.triggerUpdateCheck() }))
			})
			ui.Box().Key("update-setting-changelog-btn").Style(noShrink).Children(func() {
				updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(cmp.Or(updateReleaseURL(st.Release), core.DefaultReleasesURL)) })
			})
		}, maxFill, style.MinWidth(0), style.Wrap(true))
	})
}
func (s *viewState) updateDialog() {
	st, loc, title := s.currentUpdateState(), design.ContextLocale(), tr("update.title")
	studioDialogWidth(&s.updateDialogOpen, design.DialogOptions{Label: title, DisableBackdropClose: st.State == core.UpdateApplying, DisableEscapeClose: st.State == core.UpdateApplying}, currentTheme().Space(125), func(panel ui.Element) {
		panel.Key("update-dialog")
		workloads, t := s.effectiveUpdateWorkloads(), design.TokensOf()
		showWorkloads := workloads.Any() && (st.State == core.UpdateAvailable || st.State == core.UpdateDownloading || st.State == core.UpdateVerifying || st.State == core.UpdateReadyToApply)
		design.DialogScrollScaffold("update-dialog-scroll",
			func() {
				hRow(t.Space.Rel.Tight, func() {
					if pat, val, dotCol, ok := updateDotSpec(st); ok {
						centeredSlot(18, 18, func() {
							design.DotMatrix(design.DotMatrixOptions{Key: "update-dialog-status-dots", Pattern: pat, Lattice: dots.LatticeCircle, Size: 18, Grid: design.DotStatusGrid(18), Color: dotCol, Value: val, Enter: true, Morph: dots.MorphFly, Decorative: true})
						})
					}
					tipTrunc(heading(title, 2).Style(growMin0, style.SingleLine(true)), title, t.Type.CardTitle, true)
					curVer := "v" + strings.TrimPrefix(st.CurrentVersion, "v")
					if st.Release != nil {
						capTxt(curVer+" → v"+st.Release.Version, t.Color.Active.Fg, tnumSingle, noShrink)
					} else {
						captionNum(curVer).Style(noShrink)
					}
				}).Style(style.MinWidth(0))
			},
			func() {
				releaseURL := updateReleaseURL(st.Release)
				collapseReveal("update-changelog-wrap", releaseURL != "", 0, func() {
					ver, published := strings.TrimPrefix(strings.TrimSpace(st.Release.Version), "v"), ""
					if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(st.Release.PublishedAt)); err == nil {
						published = parsed.UTC().Format("2006-01-02")
					}
					cTitle := pick(ver != "", trf("update.changelog.title_version", "version", ver), tr("update.changelog.title"))
					cSub := pick(published != "", trf("update.changelog.subtitle_dated", "date", published), tr("update.changelog.subtitle"))
					ui.Row().Key("update-changelog-card").Style(wFill, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
						rowOf(t.Space.Rel.Tight, func() {
							svgGlyph(remixicon.FileText, 15, t.Color.FgSecondary)
							vGrow(t.Space.Rel.Atomic, func() {
								balancedText(cTitle).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary))
								capTxt(cSub, t.Color.FgSecondary, style.Pretty(true))
							})
						}, growMin0)
						updateExternalButton(tr("update.action.open_release")).OnClick(func() { s.openUpdateURL(releaseURL) })
					})
				})
				compactNoticeReveal("update-workloads-wrap", showWorkloads, 0, design.StateWarning, formatUpdateWorkloadWarningFor(loc, workloads))
				hasStateBody := st.State != core.UpdateAvailable || (!st.CanSelfUpdate && st.SelfUpdateBlock != "")
				collapseReveal("update-dialog-state-body", hasStateBody, t.Space.Rel.Tight, func() {
					switch st.State {
					case core.UpdateIdle, core.UpdateUpToDate:
						prettyText(tr(pick(st.State == core.UpdateUpToDate, "update.dialog.up_to_date_msg", "update.dialog.idle_msg"))).Style(style.TextColor(t.Color.FgSecondary))
					case core.UpdateChecking:
						progressBar(-1, tr("update.progress.checking"))
						secondaryCaption(tr("update.dialog.checking_msg"))
					case core.UpdateAvailable:
						compactNotice(design.StateInfo, st.SelfUpdateBlock)
					case core.UpdateDownloading:
						progressBar(progressValue(st.DownloadedBytes, st.TotalBytes), tr("update.progress.downloading"))
						captionNum(formatUpdateProgress(st))
					case core.UpdateVerifying:
						progressBar(-1, tr("update.progress.verifying"))
						secondaryCaption(tr("update.dialog.verifying_msg"))
					case core.UpdateReadyToApply:
						progressBar(1, tr("update.progress.downloading"))
						if statusText, statusKind := updateSettingsStatusFor(loc, st); statusText != "" {
							capTxt(statusText, t.State.ForKind(statusKind), style.FontFeatures("tnum"))
						}
					case core.UpdateApplying:
						progressBar(-1, tr("update.progress.applying"))
						secondaryCaption(tr("update.status.applying"))
					case core.UpdateError:
						compactNotice(design.StateDanger, cmp.Or(st.ErrorMessage, tr("update.dialog.error_fallback")))
					}
				})
			},
			pick(st.State != core.UpdateApplying, func() {
				emitIf(st.State != core.UpdateVerifying, func() {
					ui.Box().Key("update-footer-dismiss").Style(noShrink).Children(func() {
						button(tr(pick(st.State == core.UpdateReadyToApply, "update.action.later", "common.close"))).OnClick(s.flagClick(&s.updateDialogOpen, false))
					})
				})
				ui.Box().Style(style.Grow(1), style.MinHeight(t.Control.MD))
				footerRow := func(children func()) {
					keyRow("update-footer-actions", t.Space.Rel.Tight, children, noShrink, siblingPositionTransition())
				}
				switch st.State {
				case core.UpdateIdle, core.UpdateUpToDate:
					footerRow(func() {
						updateExternalButton(tr("update.prompt.view_changelog")).OnClick(func() { s.openUpdateURL(core.DefaultReleasesURL) })
						primaryButton(tr("update.action.check")).Disabled(s.updateRPCBusy).OnClick(s.withNotify(s.triggerUpdateCheck))
					})
				case core.UpdateAvailable:
					emitIf(st.CanSelfUpdate && st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != "", func() {
						footerRow(func() { primaryButton(tr("update.action.update_now")).OnClick(s.withNotify(s.triggerUpdateStart)) })
					})
				case core.UpdateDownloading, core.UpdateVerifying:
					footerRow(func() {
						button(tr(pick(st.State == core.UpdateDownloading, "common.action.cancel_download", "common.cancel"))).OnClick(s.withNotify(s.triggerUpdateCancel))
					})
				case core.UpdateReadyToApply:
					footerRow(func() {
						stop := workloads.Any()
						btn := morphingLabelButton("update-apply-btn", pick(stop, design.ButtonGhost, design.ButtonPrimary), design.SizeMD, tr(pick(stop, "update.action.stop_and_install", "update.action.update_and_restart"))).Disabled(s.updateRPCBusy)
						emitIf(stop, func() {
							theme, danger := currentTheme(), t.State.Danger
							bp := design.PaletteFor(theme.Dark).Buttons
							usePal := bp.DangerBg.A > 0 && !currentPreferences().HighContrast
							bg, fg, bdr, hov, press := pick(usePal, bp.DangerBg, theme.Surface.Mix(danger, .10)), pick(usePal, bp.DangerFg, danger.Mix(theme.Text, .2)), pick(usePal, bp.DangerBorder, danger.Alpha(.7)), pick(usePal, bp.DangerHover, theme.Surface.Mix(danger, .18)), pick(usePal, bp.DangerPressed, theme.Surface.Mix(danger, .28))
							btn.Style(style.Background(bg), style.TextColor(fg), border1(bdr), style.Disabled(style.Background(bg), style.BorderColor(bdr), style.TextColor(fg)))
							design.ApplyDeferredButtonFace(btn, t.Radius.SM, hov, press, bdr, bdr)
						})
						btn.OnClick(s.withNotify(func() { s.triggerUpdateApply(stop) }))
					})
				case core.UpdateError:
					footerRow(func() {
						emitIf(st.FallbackPath != "", func() {
							outlineButton(tr("update.action.open_package")).OnClick(func() {
								emitIf(strings.TrimSpace(st.FallbackPath) != "" && openUpdatePathFunc(st.FallbackPath) != nil, func() { s.enqueueErrorToast(l10n.TR("update.toast.package_open_failed")) })
							})
						})
						primaryButton(tr("common.retry")).Disabled(s.updateRPCBusy).OnClick(s.withNotify(func() {
							if st.Release != nil && st.Release.AssetURL != "" && st.Release.ChecksumsURL != "" && !updateCheckErrorCodes[st.ErrorCode] {
								s.triggerUpdateStart()
							} else {
								s.triggerUpdateCheck()
							}
						}))
					})
				}
			}, nil),
		)
	})
}

// --- Settings Root Shell & Workspace Storage ---

type settingDraft struct{ workspace, downloadProxy string }

func (s *viewState) settingsDraft() settingDraft           { return settingDraft{s.workspace, s.downloadProxy} }
func (s *viewState) refreshBatchCurrent(epoch uint64) bool { return epoch == s.settingsSequence() }
func (s *viewState) workspaceEdited() bool {
	return s.workspace != emptyText(s.settings.Effective.WorkspaceRoot)
}
func (s *viewState) canSaveWorkspace() bool {
	return s.settingsLoaded && !s.busy && (s.workspaceEdited() || s.settings.Settings.WorkspaceRoot == nil) && settingsPathError(s.workspace, emptyText(s.settings.Effective.WorkspaceRoot)) == ""
}
func (s *viewState) settingsUnsaved() bool {
	return s.settingsLoaded && (s.proxyEdited() || ((s.service == nil || s.service.BoundPaths() == nil) && s.workspaceEdited()))
}
func (s *viewState) loadSettings(v core.SettingsResponse) {
	s.loadThemeSettings(v)
	s.loadLanguageSettings(v)
	s.loadReasoningSettings(v)
	s.loadTraySettings(v)
	s.workspace = cmp.Or(emptyText(v.Settings.WorkspaceRoot), emptyText(v.Effective.WorkspaceRoot))
	s.loadDownloadSourceSettings(v)
	s.loadHFMirrorSettings(v)
	s.loadProxySettings(v)
}
func (s *viewState) persistSettings(patch map[string]json.RawMessage, submitted settingDraft, message string) (string, *core.ApiError) {
	v, e := s.service.UpdateSettings(patch)
	if e == nil {
		s.bumpSettingsEpoch()
		s.runOnUI(func() {
			prevWS := emptyText(s.settings.Effective.WorkspaceRoot)
			s.settings = v
			if _, ok := patch["workspace_root"]; ok {
				emitIf(s.workspace == submitted.workspace, func() {
					s.workspace = cmp.Or(emptyText(v.Settings.WorkspaceRoot), emptyText(v.Effective.WorkspaceRoot))
				})
				emitIf(emptyText(v.Effective.WorkspaceRoot) != prevWS, s.resetWorkspace)
			}
			s.syncSavedProxy(patch, submitted, v)
		})
	}
	return message, e
}
func (s *viewState) applySettings(value core.SettingsResponse) {
	updateForm := !s.settingsLoaded || !(s.workspaceEdited() || s.proxyEdited())
	emitIf(emptyText(s.settings.Effective.WorkspaceRoot) != emptyText(value.Effective.WorkspaceRoot), s.resetWorkspace)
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
	emitIf(s.settingsTab < settingsTabGeneral || s.settingsTab > settingsTabAbout, func() { s.settingsTab = settingsTabGeneral })
	tabs := [5]func(){s.generalSettingsView, s.networkSettingsView, s.desktopSettingsView, s.workspaceSettingsView, s.aboutSettingsView}
	ui.Column().Key("settings-tabs").Style(style.Gap(design.TokensOf().Space.Rel.Section)).Children(func() {
		s.pageUnderlineTabs(
			&s.settingsTab,
			tr("settings.tab.general"),
			tr("settings.tab.network"),
			tr("settings.tab.desktop"),
			tr("settings.tab.workspace"),
			tr("settings.tab.about"),
		)
		design.TabPanel("settings", s.settingsTab, design.TokensOf().Space.Rel.Section, tabs[s.settingsTab])
	})
}
func settingsGroupedSection(key, titleKey string, body func()) {
	renderPageLandmarkSection(key, tr(titleKey), func() { groupedSection(tr(titleKey), nil, body) })
}
func (s *viewState) generalSettingsView() {
	t := design.TokensOf()
	keyCol("settings-general-sections", t.Space.Rel.Section, func() {
		settingsGroupedSection("settings-display-section", "settings.group.display", func() {
			s.appearanceSettingRows()
			cardDivider()
			s.languageSettingRow()
			cardDivider()
			s.reasoningModeSettingRow()
		})
		renderPageLandmarkSection("settings-community-lm", tr("settings.group.community"), s.settingsCommunitySection)
	})
}
func (s *viewState) networkSettingsView() {
	t := design.TokensOf()
	keyCol("settings-network-sections", t.Space.Rel.Section, func() {
		settingsGroupedSection("settings-downloads-section", "settings.group.downloads", func() {
			s.downloadSourceSettingRow()
			cardDivider()
			s.hfMirrorSettingRow()
		})
		settingsGroupedSection("settings-connectivity-section", "settings.group.connectivity", func() {
			keyCol("settings-network-proxy", 0, s.proxySettingRows, siblingPositionTransition())
			cardDivider()
			s.tsnetSettingRow()
		})
	})
}
func (s *viewState) desktopSettingsView() {
	t := design.TokensOf()
	keyCol("settings-desktop-sections", t.Space.Rel.Section, func() {
		settingsGroupedSection("settings-desktop-behavior-section", "settings.group.desktop_behavior", s.traySettingRows)
		settingsGroupedSection("settings-cli-updates-section", "settings.group.cli_updates", func() {
			s.cliSettingRow()
			cardDivider()
			s.updateSettingRow()
		})
	})
}
func (s *viewState) workspaceSettingsView() {
	t := design.TokensOf()
	keyCol("settings-workspace-sections", t.Space.Rel.Section, func() {
		settingsGroupedSection("settings-storage-section", "settings.group.workspace_path", func() {
			if s.service != nil && s.service.BoundPaths() != nil {
				p := s.service.BoundPaths()
				vStack(t.Space.Rel.Tight, func() {
					bodyTxt(tr("settings.dev_paths.title"), t.Color.FgPrimary, style.FontWeight(600))
					for _, row := range [5][2]string{{tr("common.source"), p.Source}, {tr("settings.dev_paths.workspace"), p.Workspace}, {tr("settings.dev_paths.results"), p.Results}, {tr("nav.models"), p.Models}, {tr("nav.engines"), p.Engines}} {
						pathKeyValueRow(row[0], row[1])
					}
				})
				return
			}
			effRoot, wsLabel, loc := emptyText(s.settings.Effective.WorkspaceRoot), tr("settings.workspace.label"), design.ContextLocale()
			dirKey := "settings.dir.exists"
			switch rd := s.ready.Workspace; {
			case s.workspace == "" && effRoot == "":
				dirKey = "settings.dir.unconfigured"
			case s.workspace == "":
				dirKey = "settings.dir.empty_configured"
			case !samePath(s.workspace, effRoot):
				dirKey = "settings.workspace.modified_pending_save"
			case rd.Path == nil || !samePath(s.workspace, *rd.Path):
				dirKey = "settings.workspace.pending_check"
			case !rd.Exists:
				dirKey = "settings.dir.not_exists"
			case rd.Initialized:
				dirKey = "settings.dir.initialized"
			}
			dirState := l10n.T(loc, dirKey)
			vStack(t.Space.Rel.Tight, func() {
				hRow(t.Space.Rel.Tight, func() {
					tipTrunc(bodyTxt(wsLabel, t.Color.FgPrimary, style.FontWeight(600), growMin0, style.SingleLine(true)), wsLabel, t.Type.Body, true)
					if s.workspaceEdited() {
						smBadge(tr("common.unsaved_changes"), design.StateWarning, badgeSoft)
					} else if dirState != "" {
						tipTrunc(tertiaryCaption(dirState).Style(singleMin0), dirState, t.Type.Caption, false)
					}
				}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
				secondaryCaption(tr("settings.workspace.description"))
				s.workspacePathControls(wsLabel, 220)
				wsErr := s.browseError(browseWorkspace.key, settingsPathError(s.workspace, effRoot))
				collapseReveal("settings-workspace-err", wsErr != "", 0, func() {
					prettyText(wsErr).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg)).Role(ui.RoleAlert)
				})
			})
		})
		renderPageLandmarkSection("settings-danger-section", tr("settings.group.danger"), func() {
			dangerSection(tr("settings.group.danger"), func() {
				keyCol("settings-workspace-cleanup-row", 0, func() {
					cardSettingRow(tr("settings.workspace.cleanup.row_title"), tr("settings.workspace.cleanup.row_desc"), s.cleanWorkspaceArtifactsButton)
				}, siblingPositionTransition())
				s.nodeCleanupDangerRows()
			})
		})
	})
}
func (s *viewState) workspacePathControls(wsLabel string, minInputW float32) {
	t, save := design.TokensOf(), s.withNotify(s.saveWorkspaceSettings)
	hWrap(t.Space.Rel.Tight, func() {
		studioTextBox(&s.workspace, design.TextBoxOptions{OnSubmit: save}).Style(style.Grow(1), style.MinWidth(minInputW)).Label(wsLabel)
		hShrink(t.Space.Rel.Tight, func() {
			button(tr("browse.button")).Style(noShrink).Label(trf("browse.button_label", "label", wsLabel)).Disabled(s.busy || !s.canBrowse()).OnClick(s.withNotify(func() { s.browsePath(&s.workspace, browseWorkspace) }))
			pick(s.workspaceEdited(), primaryActionButton, secondaryActionButton)(tr("common.save"), s.actionBusy("save-workspace")).Style(noShrink).Disabled(!s.canSaveWorkspace()).OnClick(save)
		})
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
		s.withNotify(func() {
			s.loadSettings(s.settings)
			act := s.pendingNavAction
			s.pendingNavAction = nil
			emitIf(act != nil, act)
		}),
		s.withNotify(func() { s.pendingNavAction = nil }))
}
func samePath(value, previous string) bool {
	return previous != "" && filepath.Clean(value) == filepath.Clean(previous)
}
