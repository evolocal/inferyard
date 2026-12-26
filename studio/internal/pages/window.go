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
	"inferyard/internal/clientconnect"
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

// --- Core Generic & ViewState Types ---

type selectionSet[K comparable] struct{ items map[K]struct{} }

func (s *selectionSet[K]) Add(k K) {
	emitIf(s.items == nil, func() { s.items = map[K]struct{}{} })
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
func runBatch(fns ...func()) {
	var wg sync.WaitGroup
	wg.Add(len(fns))
	for _, fn := range fns {
		go func(f func()) { defer wg.Done(); f() }(fn)
	}
	wg.Wait()
}

type navigationViewState struct {
	windowTitle, selected, uiWorkspace, lastInferencePage, lastBenchmarkPage, announcedPage, promptPage string
	initSidebarCollapsed                                                                                bool
	initSidebarWidth                                                                                    int
	sidebarSaveMu                                                                                       sync.Mutex
	sidebarSavePending                                                                                  core.SidebarPrefs
	sidebarSaveDirty, sidebarSaveRunning                                                                bool
	announcedErrors                                                                                     map[string]bool
	scrolls                                                                                             map[string]*ui.ScrollState
	scrollOrder                                                                                         []string
	sidebarServiceOpen, sidebarQueueOpen, sidebarDownloadOpen, libraryHwExpanded, overviewHwExpanded    bool
	pendingNavAction                                                                                    func()
	modelsReturn                                                                                        *modelsReturnTarget
}
type servicesViewState struct {
	servicesTab                                                                                                                          int
	engineState                                                                                                                          core.EngineState
	managedServices                                                                                                                      []core.EngineState
	serveSupported, serveProbing, discovering, discoveryLoaded, dismissingAllNotices, probingReuse, stoppingForHandoff, processesLoading bool
	standalone                                                                                                                           standaloneServeState
	discovery                                                                                                                            inferyard.ServiceDiscovery
	discoveryCLI, serviceLogTargetID, pendingExclusivity, pendingExclusivityServiceID, pendingExclusivityEndpoint                        string
	pendingExclusivityModel, pendingExclusivityEngine, pendingExclusivityMode, engineFailureCleared                                      string
	discoveryError                                                                                                                       *core.ApiError
	recentServices                                                                                                                       []core.ServicePreset
	recentServicesExpanded, dismissingNoticeIDs, expandedServices                                                                        map[string]bool
	pendingDeletePreset                                                                                                                  *core.ServicePreset
	exitedNotice                                                                                                                         *core.ServiceExitNotice
	exitedNotices                                                                                                                        []core.ServiceExitNotice
	memorySummary                                                                                                                        core.ServiceMemoryBudget
	hwMemoryCache                                                                                                                        uiHardwareMemoryCache
	serviceUsage                                                                                                                         serviceUsageDrawerState
	serviceParams                                                                                                                        serviceParamsDrawerState
	quitDialog                                                                                                                           quitServiceDialogState
	extCheckDialog                                                                                                                       extConnCheckDialogState
	pendingExclusivityEvidence                                                                                                           *core.ExclusivityEvidence
	pendingExclusivityPID                                                                                                                int64
	logTails                                                                                                                             logTailCache
	probeServiceConnFunc, probeEndpointConnFunc                                                                                          func(context.Context, string) core.ExternalConnProbe
	stopEngineAPI                                                                                                                        func() (core.EngineState, *core.ApiError)
	clients                                                                                                                              clientConnectState
	detectClientsFn                                                                                                                      func(context.Context) []core.ClientStatus
	applyClientFn                                                                                                                        func(context.Context, string) (core.ClientApplyResult, *core.ApiError)
	applyClientWithModelFn                                                                                                               func(context.Context, string, string) (core.ClientApplyResult, *core.ApiError)
	restoreClientFn                                                                                                                      func(context.Context, string) (core.ClientRestoreResult, *core.ApiError)
	launchClientPlanFn                                                                                                                   func(context.Context, string, clientconnect.LaunchOptions) (core.ClientLaunchPlan, *core.ApiError)
	launchClientFn                                                                                                                       func([]string) error
	openExternalFn                                                                                                                       func(string) error
	gatewayStatus                                                                                                                        core.GatewayStatus
	gatewayStatusFn                                                                                                                      func() core.GatewayStatus
	setCurrentGatewayFn                                                                                                                  func(string) bool
	probeReuseSeq                                                                                                                        uint64
	processes                                                                                                                            []core.ProcessCandidate
	processesLoadedAt                                                                                                                    time.Time
}
type assetsViewState struct {
	registry                                                                           core.Registry
	checks                                                                             core.EngineCheckOverview
	lastEngineVerification                                                             time.Time
	engineVerifyPending, skipAutoModelAdopt, wizardOpenRequested, modelEvidenceLoading bool
	engineCatalog                                                                      *core.EngineCatalogRegistry
	engineUpdates                                                                      map[string]core.EngineUpdateInfo
	engineUpdateStatus                                                                 core.EngineUpdatesStatus
	engineUpdateCheckFn                                                                func(context.Context) (core.EngineUpdatesStatus, *core.ApiError)
	engineUpdateRunFn                                                                  func(string) (core.DownloadTask, *core.ApiError)
	setDefaultEngineFn                                                                 func(string) (core.SettingsResponse, *core.ApiError)
	wizardPresetFamily                                                                 string
	downloads                                                                          []core.DownloadTask
	downloadsUI                                                                        *downloadsUIState
	downloadOrigins                                                                    downloadOriginTracker
	dismissedDownloadIDs                                                               map[string]string
	modelsTab                                                                          int
	modelsTabByNode                                                                    map[string]int
	modelsTabManual                                                                    map[string]bool
	modelsTabInitialized                                                               map[string]bool
	installedFocusModel                                                                string
	installedFocusScroll                                                               bool
	modelLibrary                                                                       modelLibraryUIState
	modelCatalog                                                                       modelCatalogUIState
	modelEvidence                                                                      map[string]core.ModelEvidenceSummary
	pendingTaskSelection                                                               *pendingTaskBenchmarkSelection
}
type benchmarksViewState struct {
	agentBench                                                                                                        *agentBenchWorkspace
	benchmarksTab, casesTablePage, resourceTablePage                                                                  int
	benchFlowOpen, historyFromFlow, newTaskPending, binding, bindingStale, candidateInvalid, lastCandidateInit        bool
	bindingBundle, failedBundle, installationPath, initDir, engine, process, bindEndpoint, candidate                  string
	endpoint, pid, model, lastCandidateEngine, focusedRun, deviceChecked                                              string
	historyQuery, historyStatusFilter, historyDetailPath, detailID, detailCaseID, viewedDetailTaskID, requestedDetail string
	bindFailure, historyError, detailError                                                                            *core.ApiError
	task                                                                                                              benchmarkTask
	selectedBundles, denied                                                                                           map[string]bool
	taskCancel                                                                                                        context.CancelFunc
	progress                                                                                                          *inferyard.WorkspaceProgress
	runProgress                                                                                                       *core.RunProgress
	activeRunDetail, detail                                                                                           *core.RunTaskDetail
	tasks                                                                                                             []core.RunTask
	history                                                                                                           core.RunHistoryResponse
	historyTable, casesTable, samplesTable                                                                            pageTableState
	detailMu                                                                                                          sync.Mutex
	cancelRun, cancelRound                                                                                            func(string) (core.RunTask, *core.ApiError)
	runTasks                                                                                                          func() []core.RunTask
}
type sweepsViewState struct {
	sweep                                 *sweepLauncher
	sweeps                                []core.SweepRecord
	sweepsError                           *core.ApiError
	sweepsPartial                         bool
	sweepResult                           *sweepResultState
	strataTune                            *strataTuneUIState
	requestedSweepID, reportReturnSweepID string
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
	pendingToast, activeToastID, engineStartToastID, failurePage string
	pendingToasts                                                []toastSpec
	flushingToasts, resumeDiscardConfirm                         bool
	toastPhase                                                   int
	notifs                                                       *notificationCenter
	failure                                                      *core.ApiError
	pendingDestructive                                           destructiveRequest
	pendingModelDownload                                         *pendingModelDownloadConfirm
	pendingProcessClose                                          pendingProcessCloseState
	closeInterferenceProcessFn                                   func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError)
	resumeSource                                                 *core.RunSummary
	feedbackDialog                                               feedbackDialogState
	feedbackEvents                                               feedbackBreadcrumbRing
	imageLightbox                                                imageLightboxState
	openDialog                                                   func(mygo.OpenDialogOptions) ([]string, error)
	captureWindow                                                func() ([]byte, error)
	readClipboardImage                                           func() ([]byte, []string)
	browseFailures                                               map[string]string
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
	startup                                                                 core.Startup
	ready                                                                   core.Readiness
	device                                                                  core.DeviceResponse
	loaded, hydrating, busy, refreshing, staleRetryRunning, hiddenChatDirty bool
	busyAction                                                              string
	refreshFailure                                                          *core.ApiError
	refreshMu, staleRetryMu, snapshotMu, hiddenMu                           sync.Mutex
	bgRefresh                                                               bgRefreshCache
	staleRetryMask, hiddenMask                                              refreshMask
	snapshotSeq, appliedSnapshotSeq                                         uint64
	downloadEventGen                                                        atomic.Uint64
	windowHidden, hiddenDirty                                               atomic.Bool
	updateWindow                                                            func(func())
	workRefreshHook                                                         func(refreshMask)
	runtimeRead                                                             runtimeReadState
	lastAutoDeviceRefresh                                                   time.Time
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
	emitIf(api != nil, func() { s.runtimeRead.guard.Switch(s.requestedNodeID()); s.ensureNodeSwitchRuntimeHook() })
}
func (s *viewState) ensureNodeSwitchRuntimeHook() {
	emitIf(s.service != nil && s.nodes.setActiveNodeFn == nil, func() {
		if svc, ok := s.nodeReadAPI().(*core.Service); ok && svc == s.service {
			s.nodes.setActiveNodeFn = s.setActiveNodeWithRuntimeSync
		}
	})
}
func (s *viewState) selectionForRead() (string, uint64) {
	if nodeID, gen := s.runtimeRead.guard.CurrentSelection(); gen > 0 {
		return nodeID, gen
	}
	fallback := core.LocalNodeID
	emitIf(s.service != nil, func() { fallback = core.CanonicalNodeID(s.service.ActiveViewNodeID()) })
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
	gen, api := s.runtimeRead.guard.Switch(target), s.nodeReadAPI()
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
	api := s.nodeReadAPI()
	if api == nil && s.service != nil {
		s.runtimeRead.mu.Lock()
		emitIf(s.runtimeRead.api == nil, func() { s.runtimeRead.api = s.service })
		api = s.runtimeRead.api
		s.runtimeRead.mu.Unlock()
		s.runtimeRead.guard.EnsureInit(core.CanonicalNodeID(s.service.ActiveViewNodeID()))
	}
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
		return runtimeReadCommit{true, target, gen, core.RuntimeDelta{NodeID: snap.NodeID, Changed: true, ResyncRequired: true, ResyncReason: "initial_sync", NextCursor: snapCursor, Snapshot: &snap}}
	}
	delta, err := api.PollRuntimeDelta(target, cursor)
	return pick(err == nil, runtimeReadCommit{true, target, gen, delta}, runtimeReadCommit{})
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
	commit := s.captureRuntimeReadLocked(s.selectionForRead())
	if !commit.valid {
		return
	}
	if !commit.delta.Changed && !commit.delta.ResyncRequired {
		s.applyRuntimeReadCommit(commit)
		return
	}
	s.updateView(func() { emitIf(s.ctx == nil || s.ctx.Err() == nil, func() { s.applyRuntimeReadCommit(commit) }) })
}

// --- Window Initialization, Lifecycle & Event Bus ---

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
func (s *viewState) loadSidebarPrefs() {
	if s.service == nil {
		return
	}
	prefs := s.service.SidebarPrefs()
	s.initSidebarCollapsed = prefs.Collapsed
	s.initSidebarWidth = int(prefs.Width)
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
		s.updateView(func() {
			emitIf(ctx.Err() == nil, func() {
				emitIf(len(events) > 0, func() { s.ingestCoreEvents(events) })
				emitIf(openAdd, func() { s.nodes.addOpen = true })
				emitIf(clearRemoteExcl, func() { s.nodes.remoteReportExclusivities = nil })
				s.applyNodeStateSnapshot(nodeSnap)
			})
		})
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

// --- Async Work & Task Selection ---

var canonicalPageMap = map[string]string{
	"overview": "overview", "chat": "chat", "services": "services", "models": "models", "engines": "engines",
	"benchmarks": "benchmarks", "optimize": "optimize", "reports": "reports", "leaderboard": "leaderboard", "space": "space", "settings": "settings",
	"me": "space", "dashboard": "benchmarks", "library": "models", "downloads": "models",
}

func canonicalPageID(page string) string {
	return cmp.Or(canonicalPageMap[strings.TrimPrefix(strings.TrimSpace(page), "/")], "overview")
}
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
		emitIf(syncDownloads && s.service != nil, func() { downloads = s.service.Downloads() })
		if s.isHeadlessView() {
			return
		}
		s.updateView(func() {
			emitIf(downloads != nil, func() { s.downloadEventGen.Add(1); s.downloads = downloads })
			s.busy, s.busyAction, s.pendingToast = false, "", ""
			if targetNode != "" && s.activeNodeID() != targetNode {
				return
			}
			s.failure, s.failurePage = e, pick(e != nil, cmp.Or(originPage, s.selected), "")
			emitIf(e == nil && message != "", func() { s.enqueueStatusToast(message) })
		})
		if s.workRefreshHook != nil {
			s.workRefreshHook(mask)
		} else if s.win != nil {
			s.refreshMask(mask)
		}
	}()
}
func (s *viewState) resetDetailViewState() {
	s.casesTablePage, s.resourceTablePage, s.detailCaseID = 0, 0, ""
	for _, sel := range [2]*int{s.casesTable.Selected, s.samplesTable.Selected} {
		emitIf(sel != nil, func() { *sel = -1 })
	}
}
func (s *viewState) syncViewedDetailTask(id string) {
	emitIf(s.viewedDetailTaskID != id, func() { s.resetDetailViewState(); s.viewedDetailTaskID = id })
}
func (s *viewState) selectTask(id string) {
	if s.remoteView() {
		s.selectRemoteTask(id)
		return
	}
	s.syncViewedDetailTask(id)
	if active := s.running(); active != nil && active.TaskId == id {
		s.selected, s.benchFlowOpen, s.detailID = "benchmarks", true, ""
		emitIf(s.task.stage == "done", func() { s.task.stage = "" })
		if s.service != nil {
			if d, e := s.service.RunDetail(id); e == nil {
				s.activeRunDetail, s.runProgress = &d, d.Progress
			}
		}
		return
	}
	s.detailID = id
	lockDo(&s.detailMu, func() { s.requestedDetail = id })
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
func (s *viewState) shellOptions(title string) sidebar.ShellOptions {
	initW := s.initSidebarWidth
	if initW <= 0 {
		initW = sidebar.DefaultLeftWidth
	}
	return sidebar.ShellOptions{
		Title: title, Width: 1120, Height: 800, MinWidth: 360, MinHeight: 600,
		StateKey: "inferyard-studio-main",
		LeftCollapsed: s.initSidebarCollapsed,
		LeftWidth: initW, LeftMinWidth: sidebar.DefaultLeftMinWidth, LeftMaxWidth: sidebar.DefaultLeftMaxWidth, LeftToggleTrailing: true,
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
func (s *viewState) refreshAction() { emitIf(!s.busy, func() { go s.refresh(true) }) }
func textBoxSubmitOpts(onSubmit, notify func()) []design.TextBoxOptions {
	return pick[[]design.TextBoxOptions](onSubmit != nil, []design.TextBoxOptions{{OnSubmit: func() { onSubmit(); notify() }}}, nil)
}
func validatedPathField(s *viewState, label, description, errMsg string, value *string, spec browseSpec, onSubmit func()) ui.Element {
	return validatedField(validatedFieldOptions{
		Label: label, Description: description, Error: errMsg,
		Input: func() {
			hRow(design.TokensOf().Space.Rel.Tight, func() {
				studioTextBox(value, textBoxSubmitOpts(onSubmit, s.notify)...).Style(growMin0)
				button(tr("browse.button")).Style(noShrink).Label(trf("browse.button_label", "label", label)).Disabled(s.busy || !s.canBrowse()).OnClick(s.withNotify(func() { s.browsePath(value, spec) }))
			})
		},
	})
}
func field(label string, value *string) *ui.FieldElement {
	return ui.Field(label, func() { studioTextBox(value) })
}
func text(p *string) string { return cmp.Or(emptyText(p), l10n.TR("common.missing")) }
func emptyText(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func terminal(state string) bool { return state == "done" || state == "failed" || state == "cancelled" }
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
func (s *viewState) contentView() { s.renderContentView(true) }
func (s *viewState) renderContentView(withRecede bool) {
	defer s.bindFrameViewState()()
	t := design.TokensOf()
	if areaW := s.shellContentAreaWidth(); areaW > 0 {
		setContentWidthHint(max(float32(280), areaW-t.Space.Inset.Page*2))
	}
	page := canonicalPageID(s.selected)
	emitIf(page == "chat" && s.loaded && !s.hasRunningChatTargets(), func() { s.selected, page = "services", "services" })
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
		s.updateDialog, s.modelDownloadConfirmDialog, s.nodesDialogs, s.renderFeedbackDialog,
		s.renderPelicanLightboxDialog, s.renderSpaceConfirmDialogs, s.renderImageLightboxDialog, s.studioNotifications, studioToasts,
	} {
		fn()
	}
	emitIf(withRecede, func() { design.ApplyRecede(root) })
	s.streams.FlushFrame()
}
func (s *viewState) benchmarksOwnsOpenedSweep() bool {
	return !s.benchFlowOpen && s.sweepResult != nil && s.sweepResult.openedID != "" && !s.sweepResult.returnToOptimize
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
			key := "benchmarks.action.back_list"
			emitIf(s.sweepResult != nil && s.sweepResult.returnToReports, func() {
				key = pick(s.sweepResult.returnReportRef != "", "reports.detail.back_to_report", pick(s.sweepResult.returnReportsTab == reportsTabSweeps, "reports.sweeps.back", "reports.detail.back"))
			})
			return tr(key), func() { s.closeSweep() }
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
			key := "reports.sweeps.back"
			emitIf(s.sweepResult != nil && s.sweepResult.returnToReports, func() {
				key = pick(s.sweepResult.returnReportRef != "", "reports.detail.back_to_report", pick(s.sweepResult.returnReportsTab == reportsTabSweeps, "reports.sweeps.back", "reports.detail.back"))
			})
			return tr(key), func() { s.closeSweep() }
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
func (s *viewState) shellLeftHeader() {
	defer s.bindFrameViewState()()
	if label, onBack := s.activeBackAction(); label != "" && onBack != nil {
		sidebar.IconButton(remixicon.ArrowLeft(), label).OnClick(s.withNotify(onBack))
	}
}

// --- Bootstrap, Hydration & Masked Background Refresh ---

type bgRefreshCache struct {
	rootsKey                 string
	cleanSeq, bootstrapEpoch uint64
	initialized              bool
	bootstrapReady           core.Readiness
	bootstrapTasks           []core.RunTask
	history                  core.RunHistoryResponse
	reports                  []core.ReportSummary
	progress                 *inferyard.WorkspaceProgress
}
type refreshBatch struct {
	epoch, downloadGen, selectionGen                                                                       uint64
	full, sweepsPartial, openedSweepFetched, hasChecks, serveSupported, hasEvidence                        bool
	mask                                                                                                   refreshMask
	device                                                                                                 core.DeviceResponse
	tasks, agentBenchTasks                                                                                      []core.RunTask
	downloads                                                                                                   []core.DownloadTask
	sweeps                                                                                                      []core.SweepRecord
	sweepsError, openedSweepErr, agentBenchHistoryError, detailError, historyError, reportsError, progressError *core.ApiError
	openedSweepID, id, selectionNode                                                                       string
	openedSweep                                                                                            core.SweepRecord
	runProgress                                                                                            *core.RunProgress
	activeRunDetail, detail                                                                                *core.RunTaskDetail
	settings                                                                                               core.SettingsResponse
	history                                                                                                core.RunHistoryResponse
	reports                                                                                                []core.ReportSummary
	unifiedReports                                                                                         []core.UnifiedReportSummary
	ready                                                                                                  core.Readiness
	progress                                                                                               core.ProgressResponse
	dashboard                                                                                              dashboardSnapshot
	registry                                                                                               core.Registry
	checks                                                                                                 core.EngineCheckOverview
	nodeSnap                                                                                               nodeStateSnapshot
	runtimeRead                                                                                            runtimeReadCommit
	updateState                                                                                            core.UpdateState
	envState                                                                                               core.EnvironmentState
	serviceSnap                                                                                            serviceStateSnapshot
	modelEvidence                                                                                          map[string]core.ModelEvidenceSummary
	reportExclusivities                                                                                    map[string]string
	engineUpdates                                                                                          map[string]core.EngineUpdateInfo
	engineUpdateStatus                                                                                     core.EngineUpdatesStatus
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
	emitIf(updates != nil, func() { s.engineUpdates = updates })
	emitIf(status.State != "" || status.Updates != nil, func() { s.engineUpdateStatus = status })
}
func syncLocalDeviceIntoNodeSnap(snap *nodeStateSnapshot, device core.DeviceResponse) {
	if !snap.valid || !snap.hasNodeState {
		return
	}
	for i := range snap.snapshots {
		if snap.snapshots[i].Record.NodeID == core.LocalNodeID {
			snap.snapshots[i].DeviceSnapshot, snap.snapshots[i].Refreshing = device, device.Refreshing || snap.snapshots[i].AssetsSnapshot.AssetsRefreshing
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
	settingsEpoch, envState, ready, settings := s.settingsSequence(), s.service.EnvironmentStatus(), s.service.Readiness(), s.service.Settings()
	downloadGen, tasks, downloads, updateState := s.downloadEventGen.Load(), s.service.RunTasks(), s.service.Downloads(), s.service.UpdateStatus()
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
	)
	runBatch(
		func() {
			registry, engineUpdateStatus, checks = s.service.Registry(), s.service.EngineUpdateStatus(), s.service.EngineChecks()
		},
		func() { sweeps, sweepsSkipped, sweepsErr = s.service.ListSweepsStatus() },
		func() {
			svcSnap, nodeSnap, rtSync, chatSnap = s.captureServiceStateSnapshot(), s.captureNodeStateSnapshotFor(false, selNode, selGen), s.captureRuntimeReadLocked(selNode, selGen), s.service.ChatSnapshot()
		},
	)
	device := s.service.Device()
	syncLocalDeviceIntoNodeSnap(&nodeSnap, device)
	if s.ctx.Err() != nil {
		return
	}
	s.bgRefresh = bgRefreshCache{rootsKey: refreshRootsKey(settings.Effective), cleanSeq: s.cleanArtifactsSeq.Load(), initialized: true, bootstrapEpoch: settingsEpoch, bootstrapReady: ready, bootstrapTasks: tasks}
	serveSupported, eagerVerify := s.service.ServeSupported(s.ctx), ready.CLI.Status == "ok" && s.win != nil && hasUnverifiedLocalEngine(registry, checks)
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
		emitIf(downloadGen == s.downloadEventGen.Load(), func() { s.downloads = downloads })
		s.sweepsError, s.sweepsPartial, s.sweeps = sweepsErr, sweepsErr == nil && sweepsSkipped > 0, pick[[]core.SweepRecord](sweepsErr == nil, sweeps, nil)
		s.registry, s.checks = registry, checks
		s.reconcileSelectedEngine("")
		s.reconcileSelectedModel("")
		emitIf(s.engine == "", func() { s.model = "" })
		s.applyServiceStateSnapshot(svcSnap)
		s.applyChatSnapshot(chatSnap)
		s.applyUpdateState(updateState)
		s.applyEnvironmentState(envState)
		s.applyEngineUpdateStatus(engineUpdateStatus.Updates, engineUpdateStatus)
		s.initDir = cmp.Or(s.initDir, emptyText(ready.Workspace.Path))
		emitIf(eagerVerify, func() { s.lastEngineVerification = time.Now() })
		s.serveSupported, s.serveProbing, s.hydrating, s.refreshing, s.loaded = serveSupported, false, true, true, true
	})
	emitIf(eagerVerify && s.win != nil, func() { go s.service.VerifyEngines() })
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
	var reqID, reqSweep string
	lockDo(&s.detailMu, func() { reqID, reqSweep = s.requestedDetail, s.requestedSweepID })
	batch := refreshBatch{epoch: epoch, mask: refreshHistory | refreshReports | refreshProgress, ready: ready, tasks: tasks, id: reqID, openedSweepID: reqSweep}
	needProgress := activeRunTask(tasks) == nil
	jobs := []func(){
		func() { batch.agentBenchTasks, batch.agentBenchHistoryError = s.service.AgentBenchHistory() },
		func() { batch.history, batch.historyError = s.service.History() },
		func() { s.collectRefreshReportsStage(&batch) },
	}
	emitIf(needProgress && ready.CLI.Status == "ok" && ready.Workspace.Initialized, func() {
		jobs = append(jobs, func() { batch.progress, batch.progressError = s.service.ProgressCached(s.ctx) })
	})
	emitIf(reqID != "" || activeRunTask(tasks) != nil, func() { jobs = append(jobs, func() { s.collectRefreshTaskDetails(&batch) }) })
	runBatch(jobs...)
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
			emitIf(svc != nil && !s.isHeadlessView(), func() { s.scheduleStaleRefreshRetry(refreshAll) })
			return
		}
		emitIf(batch.activeRunDetail != nil || batch.detail != nil || batch.detailError != nil, func() { s.applyHydratedTaskDetails(batch) })
		s.applyRefreshHistoryAndReports(batch, batch.mask)
		s.progress = batch.progress.Progress
		s.applyDashboard(batch.dashboard, batch.progressError)
		s.hydrating, s.loaded = false, true
		s.syncDiscoveryForReadyCLI(batch.ready)
		emitIf(svc != nil && s.shouldVerifyEngines(false, s.engineVerifyVisible(), time.Now()), func() { go svc.VerifyEngines() })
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
	batch.settings = s.service.Settings()
	if rootsKey, cleanSeq := refreshRootsKey(batch.settings.Effective), s.cleanArtifactsSeq.Load(); !s.bgRefresh.initialized || s.bgRefresh.rootsKey != rootsKey || s.bgRefresh.cleanSeq != cleanSeq {
		s.bgRefresh = bgRefreshCache{rootsKey: rootsKey, cleanSeq: cleanSeq, initialized: true}
	}
	batch.updateState, batch.envState, batch.ready = s.service.UpdateStatus(), s.service.EnvironmentStatus(), s.service.Readiness()
	batch.downloadGen, batch.tasks, batch.downloads = s.downloadEventGen.Load(), s.service.RunTasks(), s.service.Downloads()
	lockDo(&s.detailMu, func() { batch.id, batch.openedSweepID = s.requestedDetail, s.requestedSweepID })
	cachedProgress := s.bgRefresh.progress
	needProgress := mask&refreshProgress != 0 && (activeRunTask(batch.tasks) == nil || cachedProgress == nil)
	jobs := []func(){
		func() { s.collectRefreshSweepsAndDetails(&batch) },
		func() {
			if needProgress {
				if batch.ready.CLI.Status == "ok" && batch.ready.Workspace.Initialized {
					batch.progress, batch.progressError = s.service.ProgressCached(s.ctx)
				}
			} else {
				batch.progress.Progress = cachedProgress
			}
			batch.serveSupported, batch.serviceSnap = s.service.ServeSupported(s.ctx), s.captureServiceStateSnapshot()
			batch.nodeSnap, batch.checks = s.captureNodeStateSnapshotFor(false, batch.selectionNode, batch.selectionGen), s.service.EngineChecks()
			batch.runtimeRead = s.captureRuntimeReadLocked(batch.selectionNode, batch.selectionGen)
		},
	}
	emitIf(mask&(refreshRegistry|refreshEngineVfy) != 0, func() {
		jobs = append(jobs, func() {
			emitIf(mask&refreshRegistry != 0, func() { _ = s.service.Registry() })
			st := s.service.EngineUpdateStatus()
			batch.engineUpdates, batch.engineUpdateStatus = st.Updates, st
		})
	})
	emitIf(mask&refreshHistory != 0, func() {
		jobs = append(jobs, func() { batch.agentBenchTasks, batch.agentBenchHistoryError = s.service.AgentBenchHistory() }, func() { batch.history, batch.historyError = s.service.History() })
	})
	emitIf(mask&refreshReports != 0, func() { jobs = append(jobs, func() { s.collectRefreshReportsStage(&batch) }) })
	runBatch(jobs...)
	s.commitBgRefreshStage(&batch, needProgress)
	s.collectRefreshRegistryAndDashboard(&batch)
	if s.ctx.Err() != nil {
		return
	}
	batch.device = s.service.Device()
	syncLocalDeviceIntoNodeSnap(&batch.nodeSnap, batch.device)
	svc := s.service
	s.updateView(func() {
		if s.ctx != nil && s.ctx.Err() != nil {
			return
		}
		s.refreshing = false
		effMask := pick(batch.full && batch.mask == refreshNone, refreshAll, batch.mask)
		if !s.applyRefreshBatch(batch) {
			emitIf(effMask != refreshNone && svc != nil && !s.isHeadlessView(), func() { s.scheduleStaleRefreshRetry(effMask) })
			return
		}
		emitIf(effMask&refreshEngineVfy != 0 && svc != nil && s.shouldVerifyEngines(effMask == refreshAll, s.engineVerifyVisible(), time.Now()), func() { go svc.VerifyEngines() })
	})
}
func (s *viewState) collectRefreshSweepsAndDetails(b *refreshBatch) {
	sweeps, skipped, err := s.service.ListSweepsStatus()
	b.sweeps, b.sweepsPartial, b.sweepsError = sweeps, err == nil && skipped > 0, err
	if b.sweepsError == nil && b.openedSweepID != "" {
		if idx := slices.IndexFunc(b.sweeps, func(rec core.SweepRecord) bool { return rec.ID == b.openedSweepID }); idx < 0 || sweepNeedsQualityBackfill(b.sweeps[idx]) {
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
	if active := activeRunTask(b.tasks); active != nil {
		if active.TaskId == b.id && b.detail != nil {
			b.activeRunDetail, b.runProgress = b.detail, b.detail.Progress
		} else if d, e := s.service.RunDetail(active.TaskId); e == nil {
			b.activeRunDetail, b.runProgress = &d, d.Progress
		}
	}
}
func (s *viewState) collectRefreshReportsStage(b *refreshBatch) {
	b.unifiedReports, b.reportsError = s.service.AllReports()
	b.reports = localReportSummaries(b.unifiedReports)
	emitIf(b.reportsError == nil, func() { b.reportExclusivities = s.service.ReportExclusivities(b.reports) })
}
func (s *viewState) commitBgRefreshStage(b *refreshBatch, needProgress bool) {
	emitIf(b.mask&refreshHistory != 0, func() { s.bgRefresh.history = pick(b.historyError == nil, b.history, core.RunHistoryResponse{}) })
	emitIf(b.mask&refreshReports != 0, func() { s.bgRefresh.reports = pick[[]core.ReportSummary](b.reportsError == nil, b.reports, nil) })
	emitIf(needProgress, func() {
		s.bgRefresh.progress = pick[*inferyard.WorkspaceProgress](b.progressError == nil, b.progress.Progress, nil)
	})
}
func (s *viewState) collectRefreshRegistryAndDashboard(b *refreshBatch) {
	effHistory, effReports, prog := s.bgRefresh.history, s.bgRefresh.reports, b.progress.Progress
	collectEvidence := func() {
		if b.mask&refreshRegistry != 0 {
			b.registry, b.modelEvidence = s.service.RegistryAndEvidence(effReports, effHistory)
			b.hasEvidence = true
		} else if (b.mask&refreshReports != 0 && b.reportsError == nil) || (b.mask&refreshHistory != 0 && b.historyError == nil) {
			b.modelEvidence, b.hasEvidence = s.service.ModelBenchmarkEvidenceWith(effReports, effHistory), true
		}
	}
	if b.mask&refreshRegistry != 0 && prog != nil {
		runBatch(collectEvidence, func() { b.dashboard = s.readDashboard(prog) })
		return
	}
	collectEvidence()
	b.dashboard = s.readDashboard(prog)
}
func (s *viewState) scheduleStaleRefreshRetry(mask refreshMask) {
	if mask == refreshNone || s.service == nil || s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	var start bool
	lockDo(&s.staleRetryMu, func() { s.staleRetryMask |= mask; start, s.staleRetryRunning = !s.staleRetryRunning, true })
	if start {
		go func() {
			for {
				var next refreshMask
				done := false
				lockDo(&s.staleRetryMu, func() {
					next, s.staleRetryMask = s.staleRetryMask, refreshNone
					if next == refreshNone || s.ctx == nil || s.ctx.Err() != nil {
						s.staleRetryRunning, done = false, true
					}
				})
				if done {
					return
				}
				s.refreshMask(next)
			}
		}()
	}
}
func (s *viewState) engineVerifyVisible() bool {
	switch canonicalPageID(s.selected) {
	case "overview", "models", "engines", "optimize":
		return true
	case "services":
		return s.serviceParams.open || s.standalone.drawerOpen || hasUnverifiedLocalEngine(s.registry, s.checks)
	case "benchmarks":
		return s.task.stage == "prepare_candidate" || (s.progress != nil && !s.progress.DefaultScopeComplete &&
			(s.progress.NextAction == "prepare_candidate" || (s.progress.NextAction == "device_check" && s.skipsLegacyDevicePreflight())))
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
	emitIf(s.detailID == "" && runTaskDetailID(b.activeRunDetail) != prevActiveID, func() { s.resetDetailViewState(); s.viewedDetailTaskID = runTaskDetailID(b.activeRunDetail) })
	emitIf(s.detailID == b.id, func() { emitIf(b.detailError == nil, func() { s.detail = b.detail }); s.detailError = b.detailError })
}
func (s *viewState) reconcileOpenedSweeps(b refreshBatch) {
	prevOpened, hadPrevOpened, prevLoadErr, oid := core.SweepRecord{}, false, s.sweepResult != nil && s.sweepResult.loadError != nil, s.openedSweepID()
	emitIf(oid != "", func() { prevOpened, hadPrevOpened = s.findSweepRecord(oid) })
	s.sweeps = b.sweeps
	if oid == "" || s.service == nil {
		return
	}
	applyLoaded := func(loaded core.SweepRecord, loadErr *core.ApiError, setError bool) {
		if loadErr != nil {
			emitIf(setError, func() { s.sweepResultUI().loadError = loadErr })
			return
		}
		emitIf(setError, func() { s.sweepResultUI().loadError = nil })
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
			s.updateViewIfActive(func() { emitIf(s.openedSweepID() == targetID, func() { applyLoaded(loaded, loadErr, setError) }) })
		}()
	}
	rec, found := s.findSweepRecord(oid)
	if !found {
		loadOpened(true)
		return
	}
	s.sweepResultUI().loadError = nil
	emitIf(hadPrevOpened, func() { preserveSweepQualityBackfill(&rec, prevOpened); s.upsertSweepRecord(rec) })
	emitIf((prevLoadErr || !hadPrevOpened) && sweepNeedsQualityBackfill(rec), func() { loadOpened(false) })
}
func (s *viewState) applyRefreshBatch(b refreshBatch) bool {
	if !s.refreshBatchCurrent(b.epoch) {
		return false
	}
	mask := pick(b.full && b.mask == refreshNone, refreshAll, b.mask)
	s.device, s.tasks = b.device, b.tasks
	emitIf(b.downloadGen == s.downloadEventGen.Load(), func() { s.downloads = b.downloads })
	s.sweepsError, s.sweepsPartial = b.sweepsError, b.sweepsPartial
	if b.sweepsError == nil {
		s.reconcileOpenedSweeps(b)
	} else {
		s.sweeps = nil
	}
	s.applyHydratedTaskDetails(b)
	s.applySettings(b.settings)
	s.applyRefreshHistoryAndReports(b, mask)
	emitIf(mask&refreshRegistry != 0, func() { s.applyRefreshRegistry(b) })
	s.applyRefreshNodeAndProgress(b, mask)
	emitIf(mask&(refreshHistory|refreshReports) == (refreshHistory|refreshReports), func() { s.hydrating = false })
	s.loaded = true
	s.syncDiscoveryForReadyCLI(b.ready)
	return true
}
func (s *viewState) applyRefreshHistoryAndReports(b refreshBatch, mask refreshMask) {
	if mask&refreshHistory != 0 {
		emitIf(b.agentBenchHistoryError == nil, func() { s.syncAgentBenchTasks(b.agentBenchTasks) })
		emitIf(b.historyError == nil, func() { s.history = b.history })
		s.historyError = b.historyError
	} else {
		s.syncLiveAgentBenchCurrent(b.tasks)
	}
	emitIf(mask&refreshReports != 0, func() {
		emitIf(b.reportsError == nil, func() { s.reports, s.nodes.unifiedReports, s.nodes.reportsLoaded = b.reports, b.unifiedReports, true })
		s.reportsError = b.reportsError
		emitIf(b.reportExclusivities != nil, func() { s.reportExclusivities = b.reportExclusivities })
	})
	emitIf((b.hasEvidence || b.full) && b.modelEvidence != nil, func() { s.modelEvidence = b.modelEvidence })
}
func (s *viewState) applyRefreshRegistry(b refreshBatch) {
	if s.remoteView() {
		s.registry = b.registry
		return
	}
	prevEng, prevModel, prevEngPath, prevModelPath := s.engine, s.model, s.selectedEnginePath(), s.selectedModelPath()
	s.registry = b.registry
	emitIf(!s.applyPendingTaskBenchmarkSelection(prevEng, prevModel, prevEngPath, prevModelPath), func() {
		s.reconcileSelectedEngine(prevEngPath)
		s.reconcileSelectedModel(prevModelPath)
		emitIf(s.engine == "", func() { s.model = "" })
	})
	s.consumePendingDeepLinkRecipeIfReady()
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
	emitIf(b.selectionGen == 0 || s.runtimeRead.guard.Matches(b.selectionNode, b.selectionGen), func() { s.applyRuntimeReadCommit(b.runtimeRead) })
	if mask&refreshProgress != 0 {
		s.progress = b.progress.Progress
		s.applyDashboard(b.dashboard, b.progressError)
	} else if s.progress != nil {
		if b.dashboard.failure == nil {
			emitIf(s.candidateInvalid, func() { s.refreshFailure = nil })
			s.startup, s.bindingStale, s.candidateInvalid = b.dashboard.startup, b.dashboard.stale, false
		} else if b.dashboard.candidateInvalid && sameCandidatePath(b.dashboard.candidate, s.candidate) {
			s.startup, s.bindingStale, s.candidateInvalid, s.refreshFailure = b.dashboard.startup, b.dashboard.stale, true, b.dashboard.failure
		}
	}
	emitIf(b.hasChecks, func() { s.checks = b.checks })
	emitIf(!b.hasChecks && s.service != nil && s.isHeadlessView(), func() { s.checks = s.service.EngineChecks() })
	s.serveSupported, s.serveProbing = b.serveSupported, false
	s.applyServiceStateSnapshot(b.serviceSnap)
	s.applyUpdateState(b.updateState)
	s.applyEnvironmentState(b.envState)
}
func (s *viewState) pageNeedsDiscovery() bool {
	return slices.Contains([]string{"services", "benchmarks", "chat", "models", "engines"}, canonicalPageID(s.selected))
}
func (s *viewState) syncDiscoveryForReadyCLI(ready core.Readiness) {
	emitIf(emptyText(ready.CLI.Path)+"|"+emptyText(ready.CLI.Version)+"|"+ready.CLI.Status != s.discoveryCLI, func() {
		s.discoveryCLI, s.discoveryLoaded = emptyText(ready.CLI.Path)+"|"+emptyText(ready.CLI.Version)+"|"+ready.CLI.Status, false
	})
	emitIf(s.service != nil && !s.discoveryLoaded && !s.discovering && s.pageNeedsDiscovery(), s.refreshDiscovery)
}
