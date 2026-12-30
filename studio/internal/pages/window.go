package pages

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type WindowHooks struct {
	BindTray         func(win *mygo.Window) func(bool) error
	MinimizeToTray   func() error
	RestoreFromTray  func()
	OnLocaleChanged  func(locale string)
	BindTrayControls func(navigate func(page string), requestQuit func())
	BindDeepLink     func(open func(rawURL string))
	InitialDeepLink  string
}

func New(ctx context.Context, service *core.Service, page string, hooks ...WindowHooks) func(core.Event) bool {
	ctx, cancel := context.WithCancel(ctx)
	s, title, initTray := newViewState(ctx, service, page)
	s.bindWindowLifecycle(title, hooks, initTray, cancel)
	initialDeepLink := ""
	if len(hooks) > 0 {
		initialDeepLink = hooks[0].InitialDeepLink
		if hooks[0].BindDeepLink != nil {
			hooks[0].BindDeepLink(func(rawURL string) {
				s.updateView(func() { s.handleLaunchDeepLink(rawURL) })
			})
		}
	}
	wake, off, cursor := s.service.Bus.Subscribe()
	go func() {
		defer off()
		s.bootstrap()
		s.hydrateAfterBootstrap()
		if initialDeepLink != "" {
			s.updateView(func() { s.handleLaunchDeepLink(initialDeepLink) })
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				var ok bool
				if cursor, ok = s.handleEventBusWake(ctx, cursor); !ok {
					return
				}
			}
		}
	}()
	return s.shouldSuppressOSNotification
}

func newViewState(ctx context.Context, service *core.Service, page string) (*viewState, string, bool) {
	title := "InferYard Studio"
	emitIf(service.BoundPaths() != nil, func() { title = service.BoundPaths().WindowTitle })
	initTheme, initAccent, initFont, initLang := service.Theme(), service.Accent(), service.FontSize(), service.Language()
	initReason, initSource, initTray, initKeep := service.ReasoningMode(), service.DownloadSource(), service.MinimizeToTray(), service.EffectiveKeepServicesOnQuit()
	initHFMirror, initNotifMode := service.UseHFMirror(), service.NotificationMode()
	initHFEndpoint, initHFSource := core.EffectiveHFEndpointInfo(service.HFMirrorSetting())
	syncNativeTheme(initTheme)
	design.SetDefaultAccent(initAccent)
	setActiveFontSize(initFont)
	syncStartupNativeLocale(initLang)
	s := &viewState{
		ctx: ctx, service: service,
		navigationViewState: navigationViewState{selected: pick(strings.TrimPrefix(page, "/") != "", canonicalPageID(page), "overview"), windowTitle: title},
		benchmarksViewState: benchmarksViewState{denied: map[string]bool{}, agentBench: &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: defaultAgentDriverID(nil)}},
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
	s.loadSidebarPrefs()
	if raw := strings.TrimPrefix(strings.TrimSpace(page), "/"); raw == "clients" || raw == "apps" {
		s.selected, s.servicesTab = "services", servicesTabClients
	}
	emitIf(service != nil, func() { s.bindNodeReadAPI(service) })
	return s, title, initTray
}
func (s *viewState) bindWindowLifecycle(title string, hooks []WindowHooks, initTray bool, cancel context.CancelFunc) {
	s.shell = sidebar.NewShell(s.shellOptions(title))
	w := s.shell.Window()
	s.win = w
	var localeHook func(string)
	var bindTray func(*mygo.Window) func(bool) error
	emitIf(len(hooks) > 0, func() {
		h := hooks[0]
		s.minimizeToTrayNow, s.restoreFromTray, localeHook, bindTray = h.MinimizeToTray, h.RestoreFromTray, h.OnLocaleChanged, h.BindTray
		emitIf(h.BindTrayControls != nil, func() { h.BindTrayControls(s.navigateFromTray, s.requestTrayQuit) })
	})
	if bindTray != nil {
		s.appliedMinimizeToTray, s.applyMinimizeToTray = false, bindTray(w)
		_ = s.syncMinimizeToTrayIfNeeded()
	} else {
		s.appliedMinimizeToTray = initTray
	}
	offLocale := mygo.App.OnLocaleChanged(func(locale string) { emitIf(localeHook != nil, func() { localeHook(locale) }); go s.refresh(true) })
	offHide := w.OnHide(func() {
		s.windowHidden.Store(true)
		emitIf(s.openedReport != nil, func() { s.openedReport.releaseSVGStage() })
		s.releasePelicanSVGStage()
	})
	offShow := w.OnShow(func() {
		s.windowHidden.Store(false)
		var pendingMask refreshMask
		var chatDirty bool
		lockDo(&s.hiddenMu, func() {
			pendingMask, chatDirty, s.hiddenMask, s.hiddenChatDirty = s.hiddenMask, s.hiddenChatDirty, refreshNone, false
		})
		dirty := s.hiddenDirty.Swap(false)
		if (pendingMask != refreshNone || chatDirty) && s.service != nil {
			go func() {
				if s.service == nil || (s.ctx != nil && s.ctx.Err() != nil) {
					return
				}
				emitIf(chatDirty, func() { snap := s.service.ChatSnapshot(); s.updateViewIfActive(func() { s.applyChatSnapshot(snap) }) })
				emitIf(pendingMask != refreshNone, func() { s.refreshMask(pendingMask) })
			}()
			return
		}
		emitIf(dirty || (s.selected == "reports" && s.openedReport != nil) || (s.selected == "leaderboard" && s.community.leaderboard.lightboxOpen), func() { w.Update(s.notifyAsync) })
	})
	refreshScrollbars := func() { design.RefreshSystemScrollbarVisibilityModeAsync(func() { w.Update(s.notifyAsync) }) }
	refreshScrollbars()
	offs := [14]func(){
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { s.quitDialog.appQuitting = true }),
		mygo.App.OnQuitCanceled(func() { s.quitDialog.appQuitting = false }),
		w.OnClose(s.handleWindowClose), w.OnFocus(func() { refreshScrollbars(); s.runOnUI(s.refreshClientsOnFocus) }), offHide, offShow, s.closeOpenedReport, offLocale,
		s.clearHFMirrorProbe, cancel, s.waitHFMirrorPersist, s.waitMinimizeToTrayPersist, s.waitKeepServicesPersist, s.waitNotificationModePersist,
	}
	w.OnClosed(func() {
		for _, off := range offs {
			off()
		}
	})
}
func (s *viewState) navigateFromTray(page string) {
	s.runOnUI(func() {
		openLocal := func() { s.clearModelsReturn(); s.selectViewNode(core.LocalNodeID); s.navigateToNow(page, "") }
		emitIf(!s.guardLeaveSettings(page, openLocal), openLocal)
	})
}
func (s *viewState) restoreAndFocusWindow() {
	if s.restoreFromTray != nil {
		s.restoreFromTray()
	} else if s.win != nil {
		emitIf(s.win.IsMinimized(), s.win.Restore)
		emitIf(!s.win.IsVisible(), s.win.Show)
		s.win.Focus()
		mygo.App.Focus()
	}
	emitIf(s.win != nil, func() { s.win.Update(s.notify) })
}
func (s *viewState) handleEventBusWake(ctx context.Context, cursor uint64) (uint64, bool) {
	events, reset, next := s.service.Bus.After(cursor)
	emitIf(len(events) > 0, func() { s.recordBusEventsForFeedback(events) })
	if s.windowHidden.Load() {
		emitIf(len(events) > 0 || reset, func() {
			mask, chatDirty := cmp.Or(refreshMaskFor(events, reset), refreshCore), false
			for _, ev := range events {
				chatDirty = chatDirty || ev.Type == "chat.updated"
				emitIf(ev.Type == "remote_report.imported" || (ev.Type == "node.job.updated" && nodeJobEventTerminal(ev.Data)), func() { mask |= refreshReports })
			}
			lockDo(&s.hiddenMu, func() { s.hiddenMask |= mask; s.hiddenChatDirty = s.hiddenChatDirty || chatDirty })
			s.hiddenDirty.Store(true)
		})
		return next, true
	}
	syncNodes, syncReports, openAdd, clearRemoteExcl := nodeEventsPlan(events)
	var nodeSnap nodeStateSnapshot
	emitIf(syncNodes, func() { nodeSnap = s.captureNodeStateSnapshot(syncReports) })
	emitIf(!syncNodes && syncReports, func() { nodeSnap = s.captureUnifiedReportsSnapshot() })
	if len(events) > 0 || nodeSnap.valid || openAdd || clearRemoteExcl {
		if ctx.Err() != nil {
			return next, false
		}
		s.enqueueEventWakeUpdate(ctx, events, nodeSnap, openAdd, clearRemoteExcl)
	}
	if mask := refreshMaskFor(events, reset); mask != refreshNone {
		s.refreshMask(mask)
	} else if slices.ContainsFunc(events, func(ev core.Event) bool {
		return slices.Contains([]string{"node.updated", "node.switched", "node.service.updated", "node.service.exited", "service.exit", "job.updated"}, ev.Type) || (ev.Type == "node.job.updated" && !nodeJobEventProgressOnly(ev.Data))
	}) {
		s.pollRuntimeSliceSerialized()
	}
	return next, true
}
func (s *viewState) shellOptions(title string) sidebar.ShellOptions {
	initW := s.initSidebarWidth
	if initW <= 0 {
		initW = sidebar.DefaultLeftWidth
	}
	return sidebar.ShellOptions{
		Title: title, Width: 1400, Height: 880, MinWidth: 360, MinHeight: 600,
		StateKey:      "inferyard-studio-main",
		LeftCollapsed: s.initSidebarCollapsed,
		LeftWidth:     initW, LeftMinWidth: sidebar.DefaultLeftMinWidth, LeftMaxWidth: sidebar.DefaultLeftMaxWidth, LeftToggleTrailing: true,
		Left:         s.reactiveSectionWith(reactiveSectionOpts{trackSidebar: true}, s.leftNav),
		LeftHeader:   s.reactiveSectionWith(reactiveSectionOpts{}, s.shellLeftHeader),
		ContentTitle: s.reactiveSectionWith(reactiveSectionOpts{trackSidebar: true}, func() { s.shellContentTitle(nil) }),
		Content: func() {
			root := ui.Column().Style(growMin0, wFill, style.Height(style.Fill))
			root.Children(s.reactiveSectionWith(reactiveSectionOpts{trackStreams: true, trackSidebar: true}, func() { s.renderContentView(false) }))
			design.ApplyRecede(root)
		},
		OnLeftStateChange: func(collapsed bool, width float32) {
			s.initSidebarCollapsed, s.initSidebarWidth = collapsed, int(width)
			if s.service == nil {
				return
			}
			prefs := core.SidebarPrefs{Collapsed: collapsed, Width: width}
			if s.isHeadlessView() {
				s.service.SaveSidebarPrefs(prefs)
				return
			}
			s.sidebarSaveMu.Lock()
			s.sidebarSavePending = prefs
			s.sidebarSaveDirty = true
			startWorker := !s.sidebarSaveRunning
			if startWorker {
				s.sidebarSaveRunning = true
			}
			s.sidebarSaveMu.Unlock()
			if startWorker {
				svc := s.service
				go s.drainSidebarPrefsSave(svc)
			}
		},
		Theme: func() *ui.Theme {
			s.revSig().Get()
			if hub := activeWindowHub(); hub != nil {
				hub.rev.Get()
			}
			return s.themeFor()
		},
	}
}
func (s *viewState) drainSidebarPrefsSave(svc *core.Service) {
	for {
		s.sidebarSaveMu.Lock()
		if !s.sidebarSaveDirty {
			s.sidebarSaveRunning = false
			s.sidebarSaveMu.Unlock()
			return
		}
		next := s.sidebarSavePending
		s.sidebarSaveDirty = false
		s.sidebarSaveMu.Unlock()
		svc.SaveSidebarPrefs(next)
	}
}
func (s *viewState) closeMobileShellDrawer() {
	emitIf(s.shell != nil && s.shell.MobileDrawerOpen(), func() { s.shell.CloseMobileDrawer() })
}
func (s *viewState) view() {
	design.OverlayHost()
	s.reactiveSection(func() {
		t := design.TokensOf()
		hdrBar := func(fn func(), pad style.Attr) {
			rowOf(0, fn, style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Height(sidebar.HeaderHeight()), pad)
		}
		ui.Row().Lang(uiLang()).Style(wFill, style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
			boxOf(func() {
				s.leftNav()
				hdrBar(func() { ui.Spacer(); s.shellLeftHeader() }, style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.NestedY, t.Space.Inset.Surface))
			}, style.Width(sidebar.DefaultLeftWidth), noShrink, style.Height(style.Fill))
			boxOf(func() {
				s.contentView()
				hdrBar(func() { s.shellContentTitle(nil) }, style.Padding(t.Space.Inset.NestedY, t.Space.Inset.Surface))
			}, growMin0, style.Height(style.Fill))
		})
	})()
}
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
func (s *viewState) shellSidebarWidth() float32 {
	if s.shell == nil {
		return float32(sidebar.DefaultLeftWidth)
	}
	return s.shell.EffectiveSidebarWidth()
}
func (s *viewState) shellContentAreaWidth() float32 {
	if winW := ui.Current().Size().Get().Width; winW > 0 {
		if s.shell != nil {
			startInset := sidebar.InsetGap
			if sw := s.shell.EffectiveSidebarWidth(); sw > 0 {
				startInset = sw
			}
			endInset := sidebar.InsetGap
			if s.shell.SecondPaneDocked() {
				endInset += s.shell.SecondPaneWidth() + sidebar.InsetGap
			}
			return max(float32(280), winW-startInset-endInset-2)
		}
		return max(float32(280), winW-s.shellSidebarWidth())
	}
	return 520
}
func (s *viewState) shellLeftHeader() {
	defer s.bindFrameViewState()()
	if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
		sidebar.IconButton(remixicon.ArrowLeft(), label).OnClick(s.withNotify(onBack))
	}
}
