package pages

import (
	"cmp"
	"context"
	"iter"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

// --- Public Entrypoint & Window Hooks ---

type WindowHooks struct {
	BindTray         func(win *mygo.Window) func(bool) error
	MinimizeToTray   func() error
	RestoreFromTray  func()
	OnLocaleChanged  func(locale string)
	BindTrayControls func(navigate func(page string), requestQuit func())
}

func New(ctx context.Context, service *core.Service, page string, hooks ...WindowHooks) func(core.Event) bool {
	ctx, cancel := context.WithCancel(ctx)
	s, title, initTray := newViewState(ctx, service, page)
	s.bindWindowLifecycle(title, hooks, initTray, cancel)
	s.startEventBusLoop(ctx)
	return s.shouldSuppressOSNotification
}

// --- Core Generic & ViewState Types ---

type selectionSet[K comparable] struct{ items map[K]struct{} }

func (s *selectionSet[K]) Add(k K) {
	if s.items == nil {
		s.items = map[K]struct{}{}
	}
	s.items[k] = struct{}{}
}
func (s *selectionSet[K]) Remove(k K)   { delete(s.items, k) }
func (s *selectionSet[K]) Delete(k K)   { delete(s.items, k) }
func (s *selectionSet[K]) Has(k K) bool { _, ok := s.items[k]; return ok }
func (s *selectionSet[K]) Len() int     { return len(s.items) }
func (s *selectionSet[K]) Clear()       { clear(s.items) }
func (s *selectionSet[K]) All() iter.Seq[K] {
	return func(yield func(K) bool) {
		for k := range s.items {
			if !yield(k) {
				return
			}
		}
	}
}

type navigationViewState struct {
	windowTitle, selected, uiWorkspace, lastInferencePage, lastBenchmarkPage string
	announcedPage, promptPage                                                string
	announcedErrors                                                          map[string]bool
	scrolls                                                                  map[string]*ui.ScrollState
	scrollOrder                                                              []string
	sidebarServiceOpen, sidebarQueueOpen, sidebarDownloadOpen                bool
	pendingNavAction                                                         func()
	modelsReturn                                                             *modelsReturnTarget
	libraryHwExpanded, overviewHwExpanded                                    bool
}

type servicesViewState struct {
	engineState                                             core.EngineState
	managedServices                                         []core.EngineState
	serveSupported, serveProbing                            bool
	standalone                                              standaloneServeState
	discovery                                               inferyard.ServiceDiscovery
	discoveryCLI                                            string
	discoveryError                                          *core.ApiError
	discovering, discoveryLoaded                            bool
	recentServices                                          []core.ServicePreset
	recentServicesExpanded                                  map[string]bool
	pendingDeletePreset                                     *core.ServicePreset
	exitedNotice                                            *core.ServiceExitNotice
	exitedNotices                                           []core.ServiceExitNotice
	dismissingNoticeIDs                                     map[string]bool
	dismissingAllNotices                                    bool
	memorySummary                                           core.ServiceMemoryBudget
	hwMemoryCache                                           uiHardwareMemoryCache
	expandedServices                                        map[string]bool
	serviceLogTargetID                                      string
	serviceUsage                                            serviceUsageDrawerState
	serviceParams                                           serviceParamsDrawerState
	quitDialog                                              quitServiceDialogState
	extCheckDialog                                          extConnCheckDialogState
	pendingExclusivity                                      string
	pendingExclusivityEvidence                              *core.ExclusivityEvidence
	pendingExclusivityServiceID, pendingExclusivityEndpoint string
	pendingExclusivityPID                                   int64
	pendingExclusivityModel, pendingExclusivityEngine       string
	pendingExclusivityMode                                  string
	logTails                                                logTailCache
	probeServiceConnFunc                                    func(context.Context, string) core.ExternalConnProbe
	probeEndpointConnFunc                                   func(context.Context, string) core.ExternalConnProbe
	stopEngineAPI                                           func() (core.EngineState, *core.ApiError)
	magpie                                                  magpieConnectState
	detectMagpieFn                                          func(context.Context) core.MagpieStatus
	openExternalFn                                          func(string) error
	gatewayStatus                                           core.GatewayStatus
	gatewayStatusFn                                         func() core.GatewayStatus
	setCurrentGatewayFn                                     func(string) bool
	probingReuse, stoppingForHandoff                        bool
	probeReuseSeq                                           uint64
	engineFailureCleared                                    string
	processes                                               []core.ProcessCandidate
	processesLoading                                        bool
	processesLoadedAt                                       time.Time
}

type assetsViewState struct {
	registry               core.Registry
	checks                 core.EngineCheckOverview
	lastEngineVerification time.Time
	engineVerifyPending    bool
	skipAutoModelAdopt     bool
	engineCatalog          *core.EngineCatalogRegistry
	engineUpdates          map[string]core.EngineUpdateInfo
	engineUpdateStatus     core.EngineUpdatesStatus
	engineUpdateCheckFn    func(context.Context) (core.EngineUpdatesStatus, *core.ApiError)
	engineUpdateRunFn      func(string) (core.DownloadTask, *core.ApiError)
	setDefaultEngineFn     func(string) (core.SettingsResponse, *core.ApiError)
	wizardOpenRequested    bool
	wizardPresetFamily     string
	downloads              []core.DownloadTask
	downloadsUI            *downloadsUIState
	dismissedDownloadIDs   map[string]string
	modelsTab              int
	modelLibrary           modelLibraryUIState
	modelCatalog           modelCatalogUIState
	modelEvidence          map[string]core.ModelEvidenceSummary
	modelEvidenceLoading   bool
	pendingTaskSelection   *pendingTaskBenchmarkSelection
}

type benchmarksViewState struct {
	speed                                                *speedWorkspace
	benchmarksTab                                        int
	benchFlowOpen, historyFromFlow, newTaskPending       bool
	binding, bindingStale                                bool
	bindingBundle, failedBundle, installationPath        string
	bindFailure                                          *core.ApiError
	initDir, engine, process, bindEndpoint, candidate    string
	candidateInvalid                                     bool
	endpoint, pid, model, lastCandidateEngine            string
	lastCandidateInit                                    bool
	task                                                 benchmarkTask
	selectedBundles                                      map[string]bool
	focusedRun                                           string
	taskCancel                                           context.CancelFunc
	deviceChecked                                        string
	denied                                               map[string]bool
	progress                                             *inferyard.WorkspaceProgress
	runProgress                                          *core.RunProgress
	activeRunDetail, detail                              *core.RunTaskDetail
	tasks                                                []core.RunTask
	history                                              core.RunHistoryResponse
	historyError, detailError                            *core.ApiError
	historyTable, casesTable, samplesTable               pageTableState
	historyQuery, historyStatusFilter, historyDetailPath string
	detailID, detailCaseID, viewedDetailTaskID           string
	requestedDetail                                      string
	detailMu                                             sync.Mutex
	casesTablePage, resourceTablePage                    int
	cancelRun, cancelRound                               func(string) (core.RunTask, *core.ApiError)
	runTasks                                             func() []core.RunTask
}

type sweepsViewState struct {
	sweep               *sweepLauncher
	sweeps              []core.SweepRecord
	sweepsError         *core.ApiError
	sweepsPartial       bool
	sweepResult         *sweepResultState
	requestedSweepID    string
	reportReturnSweepID string
}

type reportsViewState struct {
	reports                                []core.ReportSummary
	reportsError                           *core.ApiError
	reportsTab                             int
	reportsUI                              reportsListUIState
	openedReport                           *reportViewState
	reportExclusivities                    map[string]string
	expandedReportCards                    map[string]bool
	reportLoadSeq                          uint64
	lastManualReportID                     string
	shareCard                              *shareCardDialogState
	shareCardSink                          shareCardSink
	newSVGStage                            func() (svgStageView, error)
	reportDialogOpen, reportDiscardConfirm bool
	reportChoices                          selectionSet[any]
}

type overlaysViewState struct {
	pendingToast, activeToastID string
	pendingToasts               []toastSpec
	flushingToasts              bool
	toastPhase                  int
	notifs                      *notificationCenter
	engineStartToastID          string
	failure                     *core.ApiError
	failurePage                 string
	pendingDestructive          destructiveRequest
	pendingModelDownload        *pendingModelDownloadConfirm
	pendingProcessClose         pendingProcessCloseState
	closeInterferenceProcessFn  func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError)
	resumeSource                *core.RunSummary
	resumeDiscardConfirm        bool
	feedbackDialog              feedbackDialogState
	feedbackEvents              feedbackBreadcrumbRing
	imageLightbox               imageLightboxState
	openDialog                  func(mygo.OpenDialogOptions) ([]string, error)
	captureWindow               func() ([]byte, error)
	readClipboardImage          func() ([]byte, []string)
	browseFailures              map[string]string
}

type runtimeReadState struct {
	mu    sync.RWMutex
	api   core.NodeReadAPI
	guard core.NodeRuntimeGuard
}

type runtimeReadCommit struct {
	valid  bool
	nodeID string
	gen    uint64
	delta  core.RuntimeDelta
}

type refreshRuntimeState struct {
	startup                         core.Startup
	ready                           core.Readiness
	device                          core.DeviceResponse
	loaded, hydrating, busy         bool
	busyAction                      string
	refreshing                      bool
	refreshFailure                  *core.ApiError
	refreshMu                       sync.Mutex
	bgRefresh                       bgRefreshCache
	staleRetryMu                    sync.Mutex
	staleRetryMask                  refreshMask
	staleRetryRunning               bool
	snapshotMu                      sync.Mutex
	snapshotSeq, appliedSnapshotSeq uint64
	downloadEventGen                atomic.Uint64
	windowHidden, hiddenDirty       atomic.Bool
	hiddenMu                        sync.Mutex
	hiddenMask                      refreshMask
	hiddenChatDirty                 bool
	updateWindow                    func(func())
	workRefreshHook                 func(refreshMask)
	runtimeRead                     runtimeReadState
	lastAutoDeviceRefresh           time.Time
}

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

// --- Node Runtime Read Guard ---

func (s *viewState) requestedNodeID() string { return core.CanonicalNodeID(s.nodes.activeID) }

func (s *viewState) nodeReadAPI() core.NodeReadAPI {
	s.runtimeRead.mu.RLock()
	defer s.runtimeRead.mu.RUnlock()
	return s.runtimeRead.api
}

func (s *viewState) bindNodeReadAPI(api core.NodeReadAPI) {
	s.runtimeRead.mu.Lock()
	s.runtimeRead.api = api
	s.runtimeRead.mu.Unlock()
	if api != nil {
		s.runtimeRead.guard.Switch(s.requestedNodeID())
		s.ensureNodeSwitchRuntimeHook()
	}
}

func (s *viewState) ensureNodeSwitchRuntimeHook() {
	if s.service == nil || s.nodes.setActiveNodeFn != nil {
		return
	}
	if svc, ok := s.nodeReadAPI().(*core.Service); ok && svc == s.service {
		s.nodes.setActiveNodeFn = s.setActiveNodeWithRuntimeSync
	}
}

func (s *viewState) ensureNodeReadAPI() core.NodeReadAPI {
	if api := s.nodeReadAPI(); api != nil {
		return api
	}
	if s.service == nil {
		return nil
	}
	s.runtimeRead.mu.Lock()
	if s.runtimeRead.api == nil {
		s.runtimeRead.api = s.service
	}
	api := s.runtimeRead.api
	s.runtimeRead.mu.Unlock()
	s.runtimeRead.guard.EnsureInit(core.CanonicalNodeID(s.service.ActiveViewNodeID()))
	return api
}

func (s *viewState) selectionForRead() (string, uint64) {
	if nodeID, gen := s.runtimeRead.guard.CurrentSelection(); gen > 0 {
		return nodeID, gen
	}
	fallback := core.LocalNodeID
	if s.service != nil {
		fallback = core.CanonicalNodeID(s.service.ActiveViewNodeID())
	}
	return s.runtimeRead.guard.EnsureInit(fallback)
}

func (s *viewState) setActiveNodeWithRuntimeSync(nodeID string) *core.ApiError {
	if s.service == nil {
		return nil
	}
	if err := s.service.SetActiveViewNodeID(nodeID); err != nil {
		return err
	}
	target := core.CanonicalNodeID(nodeID)
	gen := s.runtimeRead.guard.Switch(target)
	api := s.nodeReadAPI()
	if api == nil {
		return nil
	}
	if s.isHeadlessView() {
		if snap, cur, err := api.ReadNodeRuntime(target); err == nil {
			s.runtimeRead.guard.CommitSnapshot(target, gen, snap, cur)
		}
		return nil
	}
	go s.refreshRuntimeForNodeSerialized(target, gen)
	return nil
}

func (s *viewState) captureRuntimeReadLocked(activeID string, expectedGen uint64) runtimeReadCommit {
	api := s.ensureNodeReadAPI()
	if api == nil {
		return runtimeReadCommit{}
	}
	target := core.CanonicalNodeID(activeID)
	gen, cursor, hasSnap, ok := s.runtimeRead.guard.BeginRead(target)
	if !ok || (expectedGen > 0 && gen != expectedGen) {
		return runtimeReadCommit{}
	}
	if !hasSnap {
		snap, snapCursor, err := api.ReadNodeRuntime(target)
		if err != nil {
			return runtimeReadCommit{}
		}
		cp := snap
		return runtimeReadCommit{
			valid: true, nodeID: target, gen: gen,
			delta: core.RuntimeDelta{NodeID: cp.NodeID, Changed: true, ResyncRequired: true, ResyncReason: "initial_sync", NextCursor: snapCursor, Snapshot: &cp},
		}
	}
	delta, err := api.PollRuntimeDelta(target, cursor)
	if err != nil {
		return runtimeReadCommit{}
	}
	return runtimeReadCommit{valid: true, nodeID: target, gen: gen, delta: delta}
}

func (s *viewState) applyRuntimeReadCommit(commit runtimeReadCommit) bool {
	return commit.valid && s.runtimeRead.guard.CommitDelta(commit.nodeID, commit.gen, commit.delta)
}

func (s *viewState) refreshRuntimeForNodeSerialized(nodeID string, gen uint64) {
	api := s.nodeReadAPI()
	if api == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if (s.ctx != nil && s.ctx.Err() != nil) || !s.runtimeRead.guard.Matches(nodeID, gen) {
		return
	}
	snap, cur, err := api.ReadNodeRuntime(nodeID)
	if err != nil || (s.ctx != nil && s.ctx.Err() != nil) || !s.runtimeRead.guard.Matches(nodeID, gen) {
		return
	}
	s.updateViewIfActive(func() { s.runtimeRead.guard.CommitSnapshot(nodeID, gen, snap, cur) })
}

func (s *viewState) pollRuntimeSliceSerialized() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	selNode, selGen := s.selectionForRead()
	commit := s.captureRuntimeReadLocked(selNode, selGen)
	if !commit.valid {
		return
	}
	if !commit.delta.Changed && !commit.delta.ResyncRequired {
		s.applyRuntimeReadCommit(commit)
		return
	}
	s.updateView(func() {
		if s.ctx == nil || s.ctx.Err() == nil {
			s.applyRuntimeReadCommit(commit)
		}
	})
}

// --- Window Initialization, Lifecycle & Event Bus ---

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
		ctx: ctx, service: service,
		navigationViewState: navigationViewState{selected: firstOpen(page, service.FirstRun()), windowTitle: title},
		benchmarksViewState: benchmarksViewState{denied: map[string]bool{}, speed: &speedWorkspace{context: inferyard.ContextSpeed64K}},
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
		if dirty || (s.selected == "reports" && s.openedReport != nil) || (s.selected == "leaderboard" && s.community.leaderboard.lightboxOpen) {
			w.Update(s.notifyAsync)
		}
	})
	design.RefreshSystemScrollbarVisibilityModeAsync(func() { w.Update(s.notifyAsync) })
	offFocus := w.OnFocus(func() { design.RefreshSystemScrollbarVisibilityModeAsync(func() { w.Update(s.notifyAsync) }) })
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

func (s *viewState) bindWindowHooks(w *mygo.Window, hooks []WindowHooks, initialMinimizeToTray bool) func() {
	var localeHook func(string)
	var bindTray func(*mygo.Window) func(bool) error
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
		openLocal := func() { s.clearModelsReturn(); s.selectViewNode(core.LocalNodeID); s.navigateToNow(page, "") }
		if !s.guardLeaveSettings(page, openLocal) {
			openLocal()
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

func (s *viewState) captureBusWakeUpdate(events []core.Event) busWakeUpdate {
	syncNodes, syncReports, openAdd, clearRemoteExcl := nodeEventsPlan(events)
	var nodeSnap nodeStateSnapshot
	if syncNodes {
		nodeSnap = s.captureNodeStateSnapshot(syncReports)
	} else if syncReports {
		nodeSnap = s.captureUnifiedReportsSnapshot()
	}
	return busWakeUpdate{events: events, nodeSnap: nodeSnap, openAdd: openAdd, clearRemoteExcl: clearRemoteExcl}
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
	if update := s.captureBusWakeUpdate(events); update.hasWork() {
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
				if cursor, ok = s.handleEventBusWake(ctx, cursor); !ok {
					return
				}
			}
		}
	}()
}

// --- Async Work & Task Selection ---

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

func (s *viewState) work(fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, refreshAll, fn)
}
func (s *viewState) workWithRefresh(m refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork("", "", false, m, fn)
}
func (s *viewState) workAs(a string, fn func() (string, *core.ApiError)) {
	s.startWork(a, "", false, refreshAll, fn)
}
func (s *viewState) workAsWithRefresh(a string, m refreshMask, fn func() (string, *core.ApiError)) {
	s.startWork(a, "", false, m, fn)
}
func (s *viewState) workAsForNode(a, n string, fn func() (string, *core.ApiError)) {
	s.startWork(a, n, false, refreshAll, fn)
}
func (s *viewState) workDownload(fn func() (string, *core.ApiError)) {
	s.startWork("", "", true, refreshAll, fn)
}
func (s *viewState) actionBusy(action string) bool {
	return s.busy && action != "" && s.busyAction == action
}
func (s *viewState) isHeadlessView() bool { return s.win == nil && s.updateWindow == nil }

func (s *viewState) startWork(action, targetNode string, syncDownloads bool, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	originPage := s.selected
	s.busy, s.busyAction, s.failure, s.failurePage, s.pendingToast = true, action, nil, "", ""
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
		if s.isHeadlessView() {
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

// --- Reactive Shell Hosting & Content View ---

type reactiveSectionKey struct {
	rev, hubRev, streamTick, delayedTick uint64
	leftExpanded                         bool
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
		if hub != nil {
			hub.hasSection = true
			hub.installPressGuard(c)
			s.attachWindowHub(hub)
		}
		var lastKey reactiveSectionKey
		hasLast := false
		ui.DynamicOn(func() reactiveSectionKey {
			k := reactiveSectionKey{rev: s.revSig().Get()}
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
				k.theme, k.prefs, k.size = c.Theme(), c.Preferences(), c.Size().Get()
			}
			if hasLast && hub.deferIfPressHeld() {
				return lastKey
			}
			lastKey, hasLast = k, true
			return k
		}, func(_ reactiveSectionKey) {
			defer s.bindFrameViewState()()
			fn()
		})
	}
}

func (s *viewState) contentHost() {
	root := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Width(style.Fill), style.Height(style.Fill))
	root.Children(s.reactiveSectionWith(reactiveSectionOpts{trackStreams: true}, func() { s.renderContentView(false) }))
	design.ApplyRecede(root)
	design.OverlayHost()
}

func pageShellOptions(title, stateKey string, left, content func()) sidebar.ShellOptions {
	return sidebar.ShellOptions{
		Title: title, Width: 1120, Height: 800, MinWidth: 800, MinHeight: 600,
		StateKey: stateKey, LeftWidth: 232, LeftMinWidth: 204, LeftMaxWidth: 320, LeftToggleTrailing: true,
		Left: left, Content: content, Theme: studioTheme,
	}
}

func (s *viewState) shellOptions(title string) sidebar.ShellOptions {
	options := pageShellOptions(title, "inferyard-studio-main", s.reactiveSectionWith(reactiveSectionOpts{}, s.leftNav), s.contentHost)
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
	return ui.Field(label, func() { studioTextBox(value, textBoxSubmitOpts(onSubmit, notifyActiveView)...) })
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
	return cmp.Or(s.shell.LeftWidth(), float32(232))
}

func (s *viewState) shellContentAreaWidth() float32 {
	if winW := ui.Current().Size().Get().Width; winW > 0 {
		return max(float32(280), winW-s.shellSidebarWidth())
	}
	return 520
}

func (s *viewState) contentView() { s.renderContentView(true) }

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
	root.Children(func() { s.renderContentPageContainer(page, swap) })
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
		ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
			detail := design.BeginViewSwapKeyed("pages.benchmarks.detail", s.detailID, pick(s.detailID != "", 1, 0), true)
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
			}, func() { s.stopManagedServiceByID(svcID) })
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
				return tr("onboarding.guide.back_dashboard"), func() { s.historyFromFlow, s.benchFlowOpen, s.benchmarksTab = false, true, benchmarksTabTasks }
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
			return tr("reports.detail.back"), func() { s.closeOpenedReport(); s.reportsTab = reportsTabList }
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
		sidebar.IconButton(remixicon.ArrowLeft(), label).OnClick(func() { onBack(); s.notify() })
	}
}

// --- Bootstrap, Hydration & Masked Background Refresh ---

type bgRefreshCache struct {
	rootsKey       string
	cleanSeq       uint64
	initialized    bool
	bootstrapEpoch uint64
	bootstrapReady core.Readiness
	bootstrapTasks []core.RunTask
	history        core.RunHistoryResponse
	reports        []core.ReportSummary
	progress       *inferyard.WorkspaceProgress
}

type refreshBatch struct {
	epoch                             uint64
	full                              bool
	mask                              refreshMask
	device                            core.DeviceResponse
	tasks                             []core.RunTask
	downloadGen                       uint64
	downloads                         []core.DownloadTask
	sweeps                            []core.SweepRecord
	sweepsPartial, openedSweepFetched bool
	sweepsError, openedSweepErr       *core.ApiError
	openedSweepID                     string
	openedSweep                       core.SweepRecord
	speedTasks                        []core.RunTask
	speedHistoryError                 *core.ApiError
	runProgress                       *core.RunProgress
	activeRunDetail, detail           *core.RunTaskDetail
	id                                string
	detailError                       *core.ApiError
	settings                          core.SettingsResponse
	history                           core.RunHistoryResponse
	reports                           []core.ReportSummary
	unifiedReports                    []core.UnifiedReportSummary
	historyError, reportsError        *core.ApiError
	ready                             core.Readiness
	progress                          core.ProgressResponse
	progressError                     *core.ApiError
	dashboard                         dashboardSnapshot
	registry                          core.Registry
	checks                            core.EngineCheckOverview
	hasChecks, serveSupported         bool
	nodeSnap                          nodeStateSnapshot
	runtimeRead                       runtimeReadCommit
	selectionNode                     string
	selectionGen                      uint64
	updateState                       core.UpdateState
	envState                          core.EnvironmentState
	serviceSnap                       serviceStateSnapshot
	hasEvidence                       bool
	modelEvidence                     map[string]core.ModelEvidenceSummary
	reportExclusivities               map[string]string
	engineUpdates                     map[string]core.EngineUpdateInfo
	engineUpdateStatus                core.EngineUpdatesStatus
}

func refreshRootsKey(eff core.EffectiveSettings) string {
	return emptyText(eff.WorkspaceRoot) + "|" + emptyText(eff.ResultsRoot) + "|" + emptyText(eff.ReportsRoot)
}

func hasUnverifiedLocalEngine(reg core.Registry, checks core.EngineCheckOverview) bool {
	return slices.ContainsFunc(reg.Engines, func(e core.EngineAsset) bool {
		if e.Kind != "local_installation" {
			return false
		}
		chk, ok := checks.Engines[e.Name]
		return !ok || (chk.State != core.EngineCheckEligible && chk.State != core.EngineCheckIneligible)
	})
}

func (s *viewState) applyEngineUpdateStatus(updates map[string]core.EngineUpdateInfo, status core.EngineUpdatesStatus) {
	if updates != nil {
		s.engineUpdates = updates
	}
	if status.State != "" || status.Updates != nil {
		s.engineUpdateStatus = status
	}
}

func syncLocalDeviceIntoNodeSnap(snap *nodeStateSnapshot, device core.DeviceResponse) {
	if !snap.valid || !snap.hasNodeState {
		return
	}
	for i := range snap.snapshots {
		if snap.snapshots[i].Record.NodeID == core.LocalNodeID {
			snap.snapshots[i].DeviceSnapshot = device
			snap.snapshots[i].Refreshing = device.Refreshing || snap.snapshots[i].AssetsSnapshot.AssetsRefreshing
			return
		}
	}
}

func (s *viewState) bootstrap() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	settingsEpoch, envState := s.settingsSequence(), s.service.EnvironmentStatus()
	ready, settings := s.service.Readiness(), s.service.Settings()
	downloadGen, tasks, downloads := s.downloadEventGen.Load(), s.service.RunTasks(), s.service.Downloads()
	updateState := s.service.UpdateStatus()
	selNode, selGen := s.selectionForRead()
	var (
		sweeps             []core.SweepRecord
		sweepsSkipped      int
		sweepsErr          *core.ApiError
		registry           core.Registry
		engineUpdateStatus core.EngineUpdatesStatus
		checks             core.EngineCheckOverview
		svcSnap            serviceStateSnapshot
		nodeSnap           nodeStateSnapshot
		rtSync             runtimeReadCommit
		chatSnap           core.ChatSnapshot
		wg                 sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		registry = s.service.Registry()
		engineUpdateStatus = s.service.EngineUpdateStatus()
		checks = s.service.EngineChecks()
	}()
	go func() {
		defer wg.Done()
		sweeps, sweepsSkipped, sweepsErr = s.service.ListSweepsStatus()
	}()
	go func() {
		defer wg.Done()
		svcSnap = s.captureServiceStateSnapshot()
		nodeSnap = s.captureNodeStateSnapshotFor(false, selNode, selGen)
		rtSync = s.captureRuntimeReadLocked(selNode, selGen)
		chatSnap = s.service.ChatSnapshot()
	}()
	wg.Wait()
	device := s.service.Device()
	syncLocalDeviceIntoNodeSnap(&nodeSnap, device)
	if s.ctx.Err() != nil {
		return
	}
	s.bgRefresh = bgRefreshCache{
		rootsKey: refreshRootsKey(settings.Effective), cleanSeq: s.cleanArtifactsSeq.Load(),
		initialized: true, bootstrapEpoch: settingsEpoch, bootstrapReady: ready, bootstrapTasks: tasks,
	}
	serveSupported := s.service.ServeSupported(s.ctx)
	eagerVerify := ready.CLI.Status == "ok" && s.win != nil && hasUnverifiedLocalEngine(registry, checks)
	s.updateView(func() {
		if (s.ctx != nil && s.ctx.Err() != nil) || !s.refreshBatchCurrent(settingsEpoch) || s.loaded {
			return
		}
		s.ready = ready
		s.applyNodeStateSnapshot(nodeSnap)
		s.ensureNodeSwitchRuntimeHook()
		s.applyRuntimeReadCommit(rtSync)
		s.applySettings(settings)
		s.device, s.tasks = device, tasks
		if downloadGen == s.downloadEventGen.Load() {
			s.downloads = downloads
		}
		s.sweepsError, s.sweepsPartial = sweepsErr, sweepsErr == nil && sweepsSkipped > 0
		s.sweeps = pick[[]core.SweepRecord](sweepsErr == nil, sweeps, nil)
		s.registry, s.checks = registry, checks
		s.reconcileSelectedEngine("")
		s.reconcileSelectedModel("")
		if s.engine == "" {
			s.model = ""
		}
		s.applyServiceStateSnapshot(svcSnap)
		s.applyChatSnapshot(chatSnap)
		s.applyUpdateState(updateState)
		s.applyEnvironmentState(envState)
		s.applyEngineUpdateStatus(engineUpdateStatus.Updates, engineUpdateStatus)
		if s.initDir == "" {
			s.initDir = emptyText(ready.Workspace.Path)
		}
		if eagerVerify {
			s.lastEngineVerification = time.Now()
		}
		s.serveSupported, s.serveProbing, s.hydrating, s.refreshing, s.loaded = serveSupported, false, true, true, true
	})
	if eagerVerify && s.win != nil {
		go s.service.VerifyEngines()
	}
}

func (s *viewState) hydrateAfterBootstrap() {
	if s.service == nil {
		return
	}
	s.refreshMu.Lock()
	if s.ctx == nil || s.ctx.Err() != nil {
		s.refreshMu.Unlock()
		return
	}
	if !s.bgRefresh.initialized || s.settingsSequence() != s.bgRefresh.bootstrapEpoch {
		s.refreshMu.Unlock()
		s.refreshMask(refreshAll)
		return
	}
	epoch, ready, tasks := s.bgRefresh.bootstrapEpoch, s.bgRefresh.bootstrapReady, s.bgRefresh.bootstrapTasks
	s.detailMu.Lock()
	reqID, reqSweep := s.requestedDetail, s.requestedSweepID
	s.detailMu.Unlock()
	batch := refreshBatch{epoch: epoch, mask: refreshHistory | refreshReports | refreshProgress, ready: ready, tasks: tasks, id: reqID, openedSweepID: reqSweep}
	needProgress := activeRunTask(tasks) == nil
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); batch.speedTasks, batch.speedHistoryError = s.service.ContextSpeedHistory() }()
	go func() { defer wg.Done(); batch.history, batch.historyError = s.service.History() }()
	go func() { defer wg.Done(); s.collectRefreshReportsStage(&batch) }()
	if needProgress && ready.CLI.Status == "ok" && ready.Workspace.Initialized {
		wg.Add(1)
		go func() { defer wg.Done(); batch.progress, batch.progressError = s.service.ProgressCached(s.ctx) }()
	}
	if reqID != "" || activeRunTask(tasks) != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.collectRefreshTaskDetails(&batch) }()
	}
	wg.Wait()
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)
	s.refreshMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	svc := s.service
	s.updateView(func() {
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		s.refreshing = false
		if !s.refreshBatchCurrent(batch.epoch) {
			if svc != nil && !s.isHeadlessView() {
				s.scheduleStaleRefreshRetry(refreshAll)
			}
			return
		}
		if batch.activeRunDetail != nil || batch.detail != nil || batch.detailError != nil {
			s.applyHydratedTaskDetails(batch)
		}
		s.applyRefreshHistoryAndReports(batch, batch.mask)
		s.progress = batch.progress.Progress
		s.applyDashboard(batch.dashboard, batch.progressError)
		s.hydrating, s.loaded = false, true
		s.syncDiscoveryForReadyCLI(batch.ready)
		if svc != nil && s.shouldVerifyEngines(false, s.engineVerifyVisible(), time.Now()) {
			go svc.VerifyEngines()
		}
	})
}

func (s *viewState) refresh(full bool) {
	s.refreshMask(pick(full, refreshAll, refreshCore|refreshProgress))
}

func (s *viewState) refreshMask(mask refreshMask) {
	if s.service == nil || mask == refreshNone {
		return
	}
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	selNode, selGen := s.selectionForRead()
	batch := refreshBatch{epoch: s.settingsSequence(), mask: mask, hasChecks: true, selectionNode: selNode, selectionGen: selGen}
	s.updateView(func() { s.refreshing = true })
	s.collectRefreshSettingsAndStatus(&batch)
	batch.downloadGen = s.downloadEventGen.Load()
	batch.tasks, batch.downloads = s.service.RunTasks(), s.service.Downloads()
	s.detailMu.Lock()
	batch.id, batch.openedSweepID = s.requestedDetail, s.requestedSweepID
	s.detailMu.Unlock()
	cachedProgress := s.bgRefresh.progress
	needProgress := mask&refreshProgress != 0 && (activeRunTask(batch.tasks) == nil || cachedProgress == nil)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.collectRefreshSweepsAndDetails(&batch) }()
	go func() { defer wg.Done(); s.collectRefreshProgressAndRuntimeStage(&batch, needProgress, cachedProgress) }()
	if mask&(refreshRegistry|refreshEngineVfy) != 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if mask&refreshRegistry != 0 {
				_ = s.service.Registry()
			}
			st := s.service.EngineUpdateStatus()
			batch.engineUpdates, batch.engineUpdateStatus = st.Updates, st
		}()
	}
	if mask&refreshHistory != 0 {
		wg.Add(2)
		go func() { defer wg.Done(); batch.speedTasks, batch.speedHistoryError = s.service.ContextSpeedHistory() }()
		go func() { defer wg.Done(); batch.history, batch.historyError = s.service.History() }()
	}
	if mask&refreshReports != 0 {
		wg.Add(1)
		go func() { defer wg.Done(); s.collectRefreshReportsStage(&batch) }()
	}
	wg.Wait()
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)
	if s.ctx.Err() != nil {
		return
	}
	batch.device = s.service.Device()
	syncLocalDeviceIntoNodeSnap(&batch.nodeSnap, batch.device)
	svc := s.service
	s.updateView(func() { s.commitRefreshBatch(batch, svc) })
}

func (s *viewState) collectRefreshSweepsAndDetails(b *refreshBatch) {
	sweeps, skipped, err := s.service.ListSweepsStatus()
	b.sweeps, b.sweepsPartial, b.sweepsError = sweeps, err == nil && skipped > 0, err
	if b.sweepsError == nil && b.openedSweepID != "" {
		idx := slices.IndexFunc(b.sweeps, func(rec core.SweepRecord) bool { return rec.ID == b.openedSweepID })
		if idx < 0 || sweepNeedsQualityBackfill(b.sweeps[idx]) {
			b.openedSweep, b.openedSweepErr = s.service.LoadSweep(b.openedSweepID)
			b.openedSweepFetched = true
		}
	}
	s.collectRefreshTaskDetails(b)
}

func (s *viewState) collectRefreshTaskDetails(b *refreshBatch) {
	if b.id != "" {
		if d, e := s.service.RunDetail(b.id); e == nil {
			b.detail = &d
		} else {
			b.detailError = e
		}
	}
	active := activeRunTask(b.tasks)
	if active == nil {
		return
	}
	if active.TaskId == b.id && b.detail != nil {
		b.activeRunDetail, b.runProgress = b.detail, b.detail.Progress
	} else if d, e := s.service.RunDetail(active.TaskId); e == nil {
		b.activeRunDetail, b.runProgress = &d, d.Progress
	}
}

func (s *viewState) collectRefreshSettingsAndStatus(b *refreshBatch) {
	b.settings = s.service.Settings()
	rootsKey, cleanSeq := refreshRootsKey(b.settings.Effective), s.cleanArtifactsSeq.Load()
	if !s.bgRefresh.initialized || s.bgRefresh.rootsKey != rootsKey || s.bgRefresh.cleanSeq != cleanSeq {
		s.bgRefresh = bgRefreshCache{rootsKey: rootsKey, cleanSeq: cleanSeq, initialized: true}
	}
	b.updateState, b.envState, b.ready = s.service.UpdateStatus(), s.service.EnvironmentStatus(), s.service.Readiness()
}

func (s *viewState) collectRefreshReportsStage(b *refreshBatch) {
	b.unifiedReports, b.reportsError = s.service.AllReports()
	b.reports = localReportSummaries(b.unifiedReports)
	if b.reportsError == nil {
		b.reportExclusivities = s.service.ReportExclusivities(b.reports)
	}
}

func (s *viewState) collectRefreshProgressAndRuntimeStage(b *refreshBatch, needProgress bool, cachedProgress *inferyard.WorkspaceProgress) {
	if needProgress {
		if b.ready.CLI.Status == "ok" && b.ready.Workspace.Initialized {
			b.progress, b.progressError = s.service.ProgressCached(s.ctx)
		}
	} else {
		b.progress.Progress = cachedProgress
	}
	b.serveSupported, b.serviceSnap = s.service.ServeSupported(s.ctx), s.captureServiceStateSnapshot()
	b.nodeSnap, b.checks = s.captureNodeStateSnapshotFor(false, b.selectionNode, b.selectionGen), s.service.EngineChecks()
	b.runtimeRead = s.captureRuntimeReadLocked(b.selectionNode, b.selectionGen)
}

func (s *viewState) commitBgRefreshStage(b *refreshBatch, needProgress bool) {
	if b.mask&refreshHistory != 0 {
		s.bgRefresh.history = pick(b.historyError == nil, b.history, core.RunHistoryResponse{})
	}
	if b.mask&refreshReports != 0 {
		s.bgRefresh.reports = pick[[]core.ReportSummary](b.reportsError == nil, b.reports, nil)
	}
	if needProgress {
		s.bgRefresh.progress = pick[*inferyard.WorkspaceProgress](b.progressError == nil, b.progress.Progress, nil)
	}
}

func (s *viewState) collectRefreshRegistryEvidenceWith(b *refreshBatch, effHistory core.RunHistoryResponse, effReports []core.ReportSummary) {
	if b.mask&refreshRegistry != 0 {
		b.registry, b.modelEvidence = s.service.RegistryAndEvidence(effReports, effHistory)
		b.hasEvidence = true
	} else if (b.mask&refreshReports != 0 && b.reportsError == nil) || (b.mask&refreshHistory != 0 && b.historyError == nil) {
		b.modelEvidence, b.hasEvidence = s.service.ModelBenchmarkEvidenceWith(effReports, effHistory), true
	}
}

func (s *viewState) collectRefreshRegistryAndDashboard(b *refreshBatch) {
	effHistory, effReports, prog := s.bgRefresh.history, s.bgRefresh.reports, b.progress.Progress
	if b.mask&refreshRegistry != 0 && prog != nil {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); s.collectRefreshRegistryEvidenceWith(b, effHistory, effReports) }()
		go func() { defer wg.Done(); b.dashboard = s.readDashboard(prog) }()
		wg.Wait()
		return
	}
	s.collectRefreshRegistryEvidenceWith(b, effHistory, effReports)
	b.dashboard = s.readDashboard(prog)
}

func (s *viewState) commitRefreshBatch(batch refreshBatch, svc *core.Service) {
	if s.ctx != nil && s.ctx.Err() != nil {
		return
	}
	s.refreshing = false
	mask := effectiveRefreshMask(batch)
	if !s.applyRefreshBatch(batch) {
		if mask != refreshNone && svc != nil && !s.isHeadlessView() {
			s.scheduleStaleRefreshRetry(mask)
		}
		return
	}
	if mask&refreshEngineVfy != 0 && svc != nil && s.shouldVerifyEngines(mask == refreshAll, s.engineVerifyVisible(), time.Now()) {
		go svc.VerifyEngines()
	}
}

func (s *viewState) scheduleStaleRefreshRetry(mask refreshMask) {
	if mask == refreshNone || s.service == nil || s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	s.staleRetryMu.Lock()
	s.staleRetryMask |= mask
	start := !s.staleRetryRunning
	s.staleRetryRunning = true
	s.staleRetryMu.Unlock()
	if start {
		go s.drainStaleRefreshRetries()
	}
}

func (s *viewState) drainStaleRefreshRetries() {
	for {
		s.staleRetryMu.Lock()
		mask := s.staleRetryMask
		s.staleRetryMask = refreshNone
		if mask == refreshNone || s.ctx == nil || s.ctx.Err() != nil {
			s.staleRetryRunning = false
			s.staleRetryMu.Unlock()
			return
		}
		s.staleRetryMu.Unlock()
		s.refreshMask(mask)
	}
}

func (s *viewState) benchmarkNeedsEngineVerify() bool {
	if s.task.stage == "prepare_candidate" {
		return true
	}
	return s.progress != nil && !s.progress.DefaultScopeComplete &&
		(s.progress.NextAction == "prepare_candidate" || (s.progress.NextAction == "device_check" && s.skipsLegacyDevicePreflight()))
}

func (s *viewState) engineVerifyVisible() bool {
	switch canonicalPageID(s.selected) {
	case "overview", "models", "engines":
		return true
	case "services":
		return s.serviceParams.open || s.standalone.drawerOpen || hasUnverifiedLocalEngine(s.registry, s.checks)
	case "benchmarks":
		return s.benchmarkNeedsEngineVerify()
	default:
		return false
	}
}

func runTaskDetailID(detail *core.RunTaskDetail) string {
	if detail == nil {
		return ""
	}
	return detail.Task.TaskId
}

func (s *viewState) applyHydratedTaskDetails(b refreshBatch) {
	prevActiveID := runTaskDetailID(s.activeRunDetail)
	s.runProgress, s.activeRunDetail = b.runProgress, b.activeRunDetail
	if s.detailID == "" {
		if nextActiveID := runTaskDetailID(b.activeRunDetail); nextActiveID != prevActiveID {
			s.resetDetailViewState()
			s.viewedDetailTaskID = nextActiveID
		}
	}
	if s.detailID == b.id {
		if b.detailError == nil {
			s.detail = b.detail
		}
		s.detailError = b.detailError
	}
}

func (s *viewState) reconcileOpenedSweeps(b refreshBatch) {
	prevOpened, hadPrevOpened := core.SweepRecord{}, false
	prevLoadErr := s.sweepResult != nil && s.sweepResult.loadError != nil
	oid := s.openedSweepID()
	if oid != "" {
		prevOpened, hadPrevOpened = s.findSweepRecord(oid)
	}
	s.sweeps = b.sweeps
	if oid == "" || s.service == nil {
		return
	}
	applyLoaded := func(loaded core.SweepRecord, loadErr *core.ApiError, setError bool) {
		if loadErr != nil {
			if setError {
				s.sweepResultUI().loadError = loadErr
			}
			return
		}
		if setError {
			s.sweepResultUI().loadError = nil
		}
		s.upsertSweepRecord(loaded)
	}
	loadOpened := func(setError bool) {
		if b.openedSweepFetched && b.openedSweepID == oid {
			applyLoaded(b.openedSweep, b.openedSweepErr, setError)
			return
		}
		if s.isHeadlessView() {
			loaded, loadErr := s.service.LoadSweep(oid)
			applyLoaded(loaded, loadErr, setError)
			return
		}
		svc, targetID := s.service, oid
		go func() {
			loaded, loadErr := svc.LoadSweep(targetID)
			s.updateViewIfActive(func() {
				if s.openedSweepID() == targetID {
					applyLoaded(loaded, loadErr, setError)
				}
			})
		}()
	}
	rec, found := s.findSweepRecord(oid)
	if !found {
		loadOpened(true)
		return
	}
	s.sweepResultUI().loadError = nil
	if hadPrevOpened {
		preserveSweepQualityBackfill(&rec, prevOpened)
		s.upsertSweepRecord(rec)
	}
	if (prevLoadErr || !hadPrevOpened) && sweepNeedsQualityBackfill(rec) {
		loadOpened(false)
	}
}

func effectiveRefreshMask(b refreshBatch) refreshMask {
	return pick(b.full && b.mask == refreshNone, refreshAll, b.mask)
}

func (s *viewState) applyRefreshBatch(b refreshBatch) bool {
	if !s.refreshBatchCurrent(b.epoch) {
		return false
	}
	mask := effectiveRefreshMask(b)
	s.device, s.tasks = b.device, b.tasks
	if b.downloadGen == s.downloadEventGen.Load() {
		s.downloads = b.downloads
	}
	s.sweepsError, s.sweepsPartial = b.sweepsError, b.sweepsPartial
	if b.sweepsError == nil {
		s.reconcileOpenedSweeps(b)
	} else {
		s.sweeps = nil
	}
	s.applyHydratedTaskDetails(b)
	s.applySettings(b.settings)
	s.applyRefreshHistoryAndReports(b, mask)
	if mask&refreshRegistry != 0 {
		s.applyRefreshRegistry(b)
	}
	s.applyRefreshNodeAndProgress(b, mask)
	if mask&(refreshHistory|refreshReports) == (refreshHistory | refreshReports) {
		s.hydrating = false
	}
	s.loaded = true
	s.syncDiscoveryForReadyCLI(b.ready)
	return true
}

func (s *viewState) applyRefreshHistoryAndReports(b refreshBatch, mask refreshMask) {
	if mask&refreshHistory != 0 {
		if b.speedHistoryError == nil {
			s.syncSpeedTasks(b.speedTasks)
		}
		if b.historyError == nil {
			s.history = b.history
		}
		s.historyError = b.historyError
	} else {
		s.syncLiveSpeedCurrent(b.tasks)
	}
	if mask&refreshReports != 0 {
		if b.reportsError == nil {
			s.reports, s.nodes.unifiedReports, s.nodes.reportsLoaded = b.reports, b.unifiedReports, true
		}
		s.reportsError = b.reportsError
		if b.reportExclusivities != nil {
			s.reportExclusivities = b.reportExclusivities
		}
	}
	if (b.hasEvidence || b.full) && b.modelEvidence != nil {
		s.modelEvidence = b.modelEvidence
	}
}

func (s *viewState) applyRefreshRegistry(b refreshBatch) {
	if s.remoteView() {
		s.registry = b.registry
		return
	}
	prevEng, prevModel := s.engine, s.model
	prevEngPath, prevModelPath := s.selectedEnginePath(), s.selectedModelPath()
	s.registry = b.registry
	if !s.applyPendingTaskBenchmarkSelection(prevEng, prevModel, prevEngPath, prevModelPath) {
		s.reconcileSelectedEngine(prevEngPath)
		s.reconcileSelectedModel(prevModelPath)
		if s.engine == "" {
			s.model = ""
		}
	}
}

func (s *viewState) applyRefreshNodeAndProgress(b refreshBatch, mask refreshMask) {
	s.applyEngineUpdateStatus(b.engineUpdates, b.engineUpdateStatus)
	s.ready = b.ready
	if b.nodeSnap.valid {
		s.applyNodeStateSnapshot(b.nodeSnap)
	} else if s.isHeadlessView() {
		s.syncNodeState()
	}
	s.ensureNodeSwitchRuntimeHook()
	if b.selectionGen == 0 || s.runtimeRead.guard.Matches(b.selectionNode, b.selectionGen) {
		s.applyRuntimeReadCommit(b.runtimeRead)
	}
	if mask&refreshProgress != 0 {
		s.progress = b.progress.Progress
		s.applyDashboard(b.dashboard, b.progressError)
	} else if s.progress != nil {
		if b.dashboard.failure == nil {
			if s.candidateInvalid {
				s.refreshFailure = nil
			}
			s.startup, s.bindingStale, s.candidateInvalid = b.dashboard.startup, b.dashboard.stale, false
		} else if b.dashboard.candidateInvalid && sameCandidatePath(b.dashboard.candidate, s.candidate) {
			s.startup, s.bindingStale, s.candidateInvalid, s.refreshFailure = b.dashboard.startup, b.dashboard.stale, true, b.dashboard.failure
		}
	}
	if b.hasChecks {
		s.checks = b.checks
	} else if s.service != nil && s.isHeadlessView() {
		s.checks = s.service.EngineChecks()
	}
	s.serveSupported, s.serveProbing = b.serveSupported, false
	s.applyServiceStateSnapshot(b.serviceSnap)
	s.applyUpdateState(b.updateState)
	s.applyEnvironmentState(b.envState)
}

func (s *viewState) pageNeedsDiscovery() bool {
	switch canonicalPageID(s.selected) {
	case "services", "benchmarks", "chat":
		return true
	default:
		return false
	}
}

func (s *viewState) syncDiscoveryForReadyCLI(ready core.Readiness) {
	if cliKey := emptyText(ready.CLI.Path) + "|" + emptyText(ready.CLI.Version) + "|" + ready.CLI.Status; cliKey != s.discoveryCLI {
		s.discoveryCLI, s.discoveryLoaded = cliKey, false
	}
	if s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery() {
		s.refreshDiscovery()
	}
}

func eventsNeedRuntimeSlicePoll(events []core.Event) bool {
	for _, ev := range events {
		switch ev.Type {
		case "node.updated", "node.switched", "node.service.updated", "node.service.exited", "service.exit", "job.updated":
			return true
		case "node.job.updated":
			if !nodeJobEventProgressOnly(ev.Data) {
				return true
			}
		}
	}
	return false
}

func (s *viewState) recordHiddenWake(events []core.Event, reset bool) {
	mask := refreshMaskFor(events, reset)
	if mask == refreshNone {
		mask = refreshCore
	}
	chatDirty := false
	for _, ev := range events {
		if ev.Type == "chat.updated" {
			chatDirty = true
		}
		if ev.Type == "remote_report.imported" || (ev.Type == "node.job.updated" && nodeJobEventTerminal(ev.Data)) {
			mask |= refreshReports
		}
	}
	s.hiddenMu.Lock()
	s.hiddenMask |= mask
	if chatDirty {
		s.hiddenChatDirty = true
	}
	s.hiddenMu.Unlock()
	s.hiddenDirty.Store(true)
}

func (s *viewState) takeHiddenPending() (refreshMask, bool, bool) {
	s.hiddenMu.Lock()
	mask, chatDirty := s.hiddenMask, s.hiddenChatDirty
	s.hiddenMask, s.hiddenChatDirty = refreshNone, false
	s.hiddenMu.Unlock()
	return mask, chatDirty, s.hiddenDirty.Swap(false)
}

func (s *viewState) flushHiddenCatchUp(mask refreshMask, chatDirty bool) {
	if s.service == nil || (s.ctx != nil && s.ctx.Err() != nil) {
		return
	}
	if chatDirty {
		snap := s.service.ChatSnapshot()
		s.updateViewIfActive(func() { s.applyChatSnapshot(snap) })
	}
	if mask != refreshNone {
		s.refreshMask(mask)
	}
}
