package pages

import (
	"cmp"
	"context"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
)

type busWakeUpdate struct {
	events          []core.Event
	nodeSnap        nodeStateSnapshot
	openAdd         bool
	clearRemoteExcl bool
}

func (u busWakeUpdate) hasWork() bool {
	return len(u.events) > 0 || u.nodeSnap.valid || u.openAdd || u.clearRemoteExcl
}

func newViewState(ctx context.Context, service *core.Service, page string) (*viewState, string, bool) {
	title := "InferYard Studio"
	if paths := service.BoundPaths(); paths != nil {
		title = paths.WindowTitle
	}
	initTheme, initAccent, initFont, initLang := service.Theme(), service.Accent(), service.FontSize(), service.Language()
	initReason, initSource, initTray, initKeep := service.ReasoningMode(), service.DownloadSource(), service.MinimizeToTray(), service.EffectiveKeepServicesOnQuit()
	initHFMirror, initNotifMode := service.UseHFMirror(), service.NotificationMode()
	initHFEndpoint, initHFSource := core.EffectiveHFEndpointInfo(service.HFMirrorSetting())
	syncNativeTheme(initTheme)
	design.SetDefaultAccent(initAccent)
	setActiveFontSize(initFont)
	syncStartupNativeLocale(initLang)
	s := &viewState{
		ctx:     ctx,
		service: service,
		navigationViewState: navigationViewState{
			selected:    firstOpen(page, service.FirstRun()),
			windowTitle: title,
		},
		benchmarksViewState: benchmarksViewState{
			denied: map[string]bool{},
			speed:  &speedWorkspace{context: inferyard.ContextSpeed64K},
		},
		settingsViewState: settingsViewState{
			downloadSource: initSource, useHFMirror: initHFMirror, themeMode: initTheme, appliedThemeMode: initTheme,
			accentMode: initAccent, fontSizeMode: initFont, languageMode: initLang, appliedLanguageMode: initLang,
			reasoningMode: initReason, minimizeToTray: initTray, keepServicesOnQuit: initKeep, notificationMode: initNotifMode,
			settings: core.SettingsResponse{
				Settings:  core.UserSettings{DownloadSource: initSource, Theme: initTheme, Accent: initAccent, FontSize: initFont, Language: initLang, ReasoningMode: initReason, MinimizeToTray: initTray, NotificationMode: initNotifMode},
				Effective: core.EffectiveSettings{DownloadSource: initSource, UseHFMirror: initHFMirror, EffectiveHFEndpoint: initHFEndpoint, HFEndpointSource: initHFSource, Theme: initTheme, Accent: initAccent, FontSize: initFont, Language: initLang, ReasoningMode: initReason, MinimizeToTray: initTray, KeepServicesOnQuit: initKeep, NotificationMode: initNotifMode},
			},
		},
	}
	if service != nil {
		s.bindNodeReadAPI(service)
	}
	return s, title, initTray
}

func (s *viewState) bindWindowLifecycle(title string, hooks []WindowHooks, initTray bool, cancel context.CancelFunc) {
	shell := sidebar.NewShell(s.shellOptions(title))
	w := shell.Window()
	s.shell, s.win = shell, w
	offLocale := s.bindWindowHooks(w, hooks, initTray)
	offHide := w.OnHide(func() {
		s.windowHidden.Store(true)
		if s.openedReport != nil {
			s.openedReport.releaseSVGStage()
		}
		s.releasePelicanSVGStage()
	})
	offShow := w.OnShow(func() {
		s.windowHidden.Store(false)
		pendingMask, chatDirty, dirty := s.takeHiddenPending()
		if (pendingMask != refreshNone || chatDirty) && s.service != nil {
			go s.flushHiddenCatchUp(pendingMask, chatDirty)
			return
		}
		if dirty ||
			(s.selected == "reports" && s.openedReport != nil) ||
			(s.selected == "leaderboard" && s.community.leaderboard.lightboxOpen) {
			w.Update(s.notifyAsync)
		}
	})
	design.RefreshSystemScrollbarVisibilityModeAsync(func() { w.Update(s.notifyAsync) })
	offFocus := w.OnFocus(func() {
		design.RefreshSystemScrollbarVisibilityModeAsync(func() { w.Update(s.notifyAsync) })
	})
	offBeforeQuit := mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { s.quitDialog.appQuitting = true })
	offQuitCanceled := mygo.App.OnQuitCanceled(func() { s.quitDialog.appQuitting = false })
	offClose := w.OnClose(s.handleWindowClose)
	w.OnClosed(func() {
		offBeforeQuit()
		offQuitCanceled()
		offClose()
		offFocus()
		offHide()
		offShow()
		s.closeOpenedReport()
		offLocale()
		s.clearHFMirrorProbe()
		cancel()
		s.waitHFMirrorPersist()
		s.waitMinimizeToTrayPersist()
		s.waitKeepServicesPersist()
		s.waitNotificationModePersist()
	})
}

func (s *viewState) captureBusWakeUpdate(events []core.Event) busWakeUpdate {
	syncNodes, syncReports, openAdd, clearRemoteExcl := nodeEventsPlan(events)
	var nodeSnap nodeStateSnapshot
	if syncNodes {
		nodeSnap = s.captureNodeStateSnapshot(syncReports)
	} else if syncReports {
		nodeSnap = s.captureUnifiedReportsSnapshot()
	}
	return busWakeUpdate{
		events: events, nodeSnap: nodeSnap,
		openAdd: openAdd, clearRemoteExcl: clearRemoteExcl,
	}
}

func (s *viewState) applyBusWakeUpdate(ctx context.Context, u busWakeUpdate) {
	if ctx.Err() != nil {
		return
	}
	if len(u.events) > 0 {
		s.ingestCoreEvents(u.events)
	}
	if u.openAdd {
		s.nodes.addOpen = true
	}
	if u.clearRemoteExcl {
		s.nodes.remoteReportExclusivities = nil
	}
	s.applyNodeStateSnapshot(u.nodeSnap)
}

func (s *viewState) handleEventBusWake(ctx context.Context, cursor uint64) (uint64, bool) {
	events, reset, next := s.service.Bus.After(cursor)
	if len(events) > 0 {
		s.recordBusEventsForFeedback(events)
	}
	if s.windowHidden.Load() {
		if len(events) > 0 || reset {
			s.recordHiddenWake(events, reset)
		}
		return next, true
	}
	update := s.captureBusWakeUpdate(events)
	if update.hasWork() {
		if ctx.Err() != nil {
			return next, false
		}
		s.updateView(func() { s.applyBusWakeUpdate(ctx, update) })
	}
	if mask := refreshMaskFor(events, reset); mask != refreshNone {
		s.refreshMask(mask)
	} else if len(events) > 0 && eventsNeedRuntimeSlicePoll(events) {
		s.pollRuntimeSliceSerialized()
	}
	return next, true
}

func (s *viewState) startEventBusLoop(ctx context.Context) {
	wake, off, cursor := s.service.Bus.Subscribe()
	go func() {
		defer off()
		s.bootstrap()
		s.hydrateAfterBootstrap()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				var ok bool
				cursor, ok = s.handleEventBusWake(ctx, cursor)
				if !ok {
					return
				}
			}
		}
	}()
}

func New(ctx context.Context, service *core.Service, page string, hooks ...WindowHooks) func(core.Event) bool {
	ctx, cancel := context.WithCancel(ctx)
	s, title, initTray := newViewState(ctx, service, page)
	s.bindWindowLifecycle(title, hooks, initTray, cancel)
	s.startEventBusLoop(ctx)
	return s.shouldSuppressOSNotification
}

func firstOpen(page string, _ bool) string {
	return pick(strings.TrimPrefix(page, "/") != "", pageID(page), "overview")
}

func canonicalPageID(page string) string {
	switch page = strings.TrimPrefix(strings.TrimSpace(page), "/"); page {
	case "overview", "chat", "services", "models", "engines", "benchmarks", "reports", "leaderboard", "space", "settings":
		return page
	case "me":
		return "space"
	case "dashboard":
		return "benchmarks"
	case "library", "downloads":
		return "models"
	default:
		return "overview"
	}
}

func pageID(page string) string { return canonicalPageID(page) }

type viewState struct {
	ctx       context.Context
	service   *core.Service
	shell     *sidebar.Shell
	win       *mygo.Window
	hubMu     sync.Mutex
	uiRev     *ui.Signal[uint64]
	boundHubs []*windowSignalHub

	navigationViewState
	settingsViewState
	cliLink   cliLinkUIState
	community communityUIState
	nodes     nodeViewState
	chat      chatViewState
	streams   design.StreamRegistry
	servicesViewState
	assetsViewState
	benchmarksViewState
	sweepsViewState
	reportsViewState
	overlaysViewState
	refreshRuntimeState
}

func (s *viewState) work(fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, refreshAll, fn)
}
func (s *viewState) workWithRefresh(mask refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, mask, fn)
}
func (s *viewState) workAs(action string, fn func() (string, *core.ApiError)) {
	s.startWork(action, "", false, refreshAll, fn)
}
func (s *viewState) workAsWithRefresh(action string, mask refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork(action, "", false, mask, fn)
}
func (s *viewState) workAsForNode(action, targetNode string, fn func() (string, *core.ApiError)) {
	s.startWork(action, targetNode, false, refreshAll, fn)
}
func (s *viewState) workDownload(fn func() (string, *core.ApiError)) {
	s.startWork("", "", true, refreshAll, fn)
}

func (s *viewState) startWork(action, targetNode string, syncDownloads bool, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	originPage := s.selected
	s.busy, s.busyAction = true, action
	s.failure, s.failurePage, s.pendingToast = nil, "", ""
	s.notify()
	go func() {
		message, e := fn()
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		var downloads []core.DownloadTask
		if syncDownloads && s.service != nil {
			downloads = s.service.Downloads()
		}
		if s.updateWindow == nil && s.win == nil {
			return
		}
		s.updateView(func() {
			if downloads != nil {
				s.downloadEventGen.Add(1)
				s.downloads = downloads
			}
			s.finishWorkOnTarget(originPage, targetNode, message, e)
		})
		if s.workRefreshHook != nil {
			s.workRefreshHook(mask)
		} else if s.win != nil {
			s.refreshMask(mask)
		}
	}()
}

func (s *viewState) actionBusy(action string) bool {
	return s.busy && action != "" && s.busyAction == action
}

func (s *viewState) finishWorkOnTarget(originPage, targetNode, message string, e *core.ApiError) {
	s.busy, s.busyAction, s.pendingToast = false, "", ""
	if targetNode != "" && s.activeNodeID() != targetNode {
		return
	}
	s.failure = e
	s.failurePage = pick(e != nil, cmp.Or(originPage, s.selected), "")
	if e == nil && message != "" {
		s.enqueueStatusToast(message)
	}
}

func (s *viewState) resetDetailViewState() {
	s.casesTablePage, s.resourceTablePage, s.detailCaseID = 0, 0, ""
	if s.casesTable.Selected != nil {
		*s.casesTable.Selected = -1
	}
	if s.samplesTable.Selected != nil {
		*s.samplesTable.Selected = -1
	}
}

func (s *viewState) syncViewedDetailTask(id string) {
	if s.viewedDetailTaskID != id {
		s.resetDetailViewState()
		s.viewedDetailTaskID = id
	}
}

func (s *viewState) selectTask(id string) {
	if s.remoteView() {
		s.selectRemoteTask(id)
		return
	}
	s.syncViewedDetailTask(id)
	if active := s.running(); active != nil && active.TaskId == id {
		s.selected, s.benchFlowOpen, s.detailID = "benchmarks", true, ""
		if s.task.stage == "done" {
			s.task.stage = ""
		}
		if s.service != nil {
			if d, e := s.service.RunDetail(id); e == nil {
				s.activeRunDetail, s.runProgress = &d, d.Progress
			}
		}
		return
	}
	s.detailID = id
	s.detailMu.Lock()
	s.requestedDetail = id
	s.detailMu.Unlock()
	if s.service == nil {
		s.detail, s.detailError = nil, nil
		return
	}
	if d, e := s.service.RunDetail(id); e == nil {
		s.detail, s.detailError = &d, nil
	} else {
		s.detail, s.detailError = nil, e
	}
}

type reactiveSectionKey struct {
	rev          uint64
	hubRev       uint64
	streamTick   uint64
	delayedTick  uint64
	leftExpanded bool
	theme        *ui.Theme
	prefs        ui.Preferences
	size         ui.Size
}

type reactiveSectionOpts struct {
	trackStreams bool
	trackSidebar bool
}

func (s *viewState) reactiveSection(fn func()) func() {
	return s.reactiveSectionWith(reactiveSectionOpts{trackStreams: true}, fn)
}

func (s *viewState) reactiveSectionWith(opts reactiveSectionOpts, fn func()) func() {
	return func() {
		c := safeCurrentContext()
		hub := activeWindowHub()
		delayedTick := design.DelayedTick()
		if hub != nil {
			hub.hasSection = true
			hub.installPressGuard(c)
			s.attachWindowHub(hub)
		}
		var lastKey reactiveSectionKey
		hasLast := false
		ui.DynamicOn(func() reactiveSectionKey {
			k := reactiveSectionKey{
				rev: s.revSig().Get(),
			}
			if opts.trackStreams {
				k.streamTick = s.streams.Tick().Get()
			}
			if opts.trackSidebar && s.shell != nil {
				k.leftExpanded = s.shell.LeftExpanded()
			}
			if hub != nil {
				k.hubRev = hub.rev.Get()
			}
			if delayedTick != nil {
				k.delayedTick = delayedTick.Get()
			}
			if c != nil {
				k.theme = c.Theme()
				k.prefs = c.Preferences()
				k.size = c.Size().Get()
			}
			if hasLast && hub.deferIfPressHeld() {
				return lastKey
			}
			lastKey = k
			hasLast = true
			return k
		}, func(_ reactiveSectionKey) {
			defer s.bindFrameViewState()()
			fn()
		})
	}
}

func (s *viewState) contentHost() {
	root := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Width(style.Fill), style.Height(style.Fill))
	root.Children(s.reactiveSectionWith(reactiveSectionOpts{trackStreams: true}, func() {
		s.renderContentView(false)
	}))
	design.ApplyRecede(root)
	design.OverlayHost()
}

func (s *viewState) shellOptions(title string) sidebar.ShellOptions {
	options := pageShellOptions(
		title,
		"inferyard-studio-main",
		s.reactiveSectionWith(reactiveSectionOpts{}, s.leftNav),
		s.contentHost,
	)
	options.LeftHeader = s.reactiveSectionWith(reactiveSectionOpts{}, s.shellLeftHeader)
	options.ContentTitle = s.reactiveSectionWith(reactiveSectionOpts{trackSidebar: true}, func() { s.shellContentTitle(nil) })
	options.Theme = func() *ui.Theme {
		s.revSig().Get()
		if hub := activeWindowHub(); hub != nil {
			hub.rev.Get()
		}
		return s.themeFor()
	}
	return options
}

func (s *viewState) view() {
	design.OverlayHost()
	s.reactiveSection(func() {
		t := design.TokensOf()
		ui.Row().Lang(uiLang()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
			ui.Box().Style(style.Width(232), style.NoShrink(true), style.Height(style.Fill)).Children(func() {
				s.leftNav()
				ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Height(sidebar.HeaderHeight()), style.Align(style.Center), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.Surface)).Children(func() {
					ui.Spacer()
					s.shellLeftHeader()
				})
			})
			ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
				s.contentView()
				ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Height(sidebar.HeaderHeight()), style.Align(style.Center), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.Surface)).Children(func() { s.shellContentTitle(nil) })
			})
		})
	})()
}
