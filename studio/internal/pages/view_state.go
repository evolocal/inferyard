package pages

import (
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type selectionSet[K comparable] struct {
	items map[K]struct{}
}

func (s *selectionSet[K]) Add(k K) {
	if s.items == nil {
		s.items = map[K]struct{}{}
	}
	s.items[k] = struct{}{}
}

func (s *selectionSet[K]) Remove(k K) { delete(s.items, k) }
func (s *selectionSet[K]) Delete(k K) { delete(s.items, k) }
func (s *selectionSet[K]) Has(k K) bool {
	_, ok := s.items[k]
	return ok
}
func (s *selectionSet[K]) Len() int { return len(s.items) }
func (s *selectionSet[K]) Clear()   { clear(s.items) }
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
	windowTitle                                               string
	selected                                                  string
	uiWorkspace, lastInferencePage, lastBenchmarkPage         string
	announcedPage, promptPage                                 string
	announcedErrors                                           map[string]bool
	scrolls                                                   map[string]*ui.ScrollState
	scrollOrder                                               []string
	sidebarServiceOpen, sidebarQueueOpen, sidebarDownloadOpen bool
	pendingNavAction                                          func()
	modelsReturn                                              *modelsReturnTarget
	libraryHwExpanded                                         bool
	overviewHwExpanded                                        bool
}

type servicesViewState struct {
	engineState                 core.EngineState
	managedServices             []core.EngineState
	serveSupported              bool
	serveProbing                bool
	standalone                  standaloneServeState
	discovery                   inferyard.ServiceDiscovery
	discoveryCLI                string
	discoveryError              *core.ApiError
	discovering                 bool
	discoveryLoaded             bool
	recentServices              []core.ServicePreset
	recentServicesExpanded      map[string]bool
	pendingDeletePreset         *core.ServicePreset
	exitedNotice                *core.ServiceExitNotice
	exitedNotices               []core.ServiceExitNotice
	dismissingNoticeIDs         map[string]bool
	dismissingAllNotices        bool
	memorySummary               core.ServiceMemoryBudget
	hwMemoryCache               uiHardwareMemoryCache
	expandedServices            map[string]bool
	serviceLogTargetID          string
	serviceUsage                serviceUsageDrawerState
	serviceParams               serviceParamsDrawerState
	quitDialog                  quitServiceDialogState
	extCheckDialog              extConnCheckDialogState
	pendingExclusivity          string
	pendingExclusivityEvidence  *core.ExclusivityEvidence
	pendingExclusivityServiceID string
	pendingExclusivityEndpoint  string
	pendingExclusivityPID       int64
	pendingExclusivityModel     string
	pendingExclusivityEngine    string
	pendingExclusivityMode      string
	logTails                    logTailCache
	probeServiceConnFunc        func(context.Context, string) core.ExternalConnProbe
	probeEndpointConnFunc       func(context.Context, string) core.ExternalConnProbe
	stopEngineAPI               func() (core.EngineState, *core.ApiError)
	magpie                      magpieConnectState
	detectMagpieFn              func(context.Context) core.MagpieStatus
	openExternalFn              func(string) error
	gatewayStatus               core.GatewayStatus
	gatewayStatusFn             func() core.GatewayStatus
	setCurrentGatewayFn         func(string) bool
	probingReuse                bool
	stoppingForHandoff          bool
	probeReuseSeq               uint64
	engineFailureCleared        string
	processes                   []core.ProcessCandidate
	processesLoading            bool
	processesLoadedAt           time.Time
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
	modelsCache            modelsViewDerivedCache
	modelEvidence          map[string]core.ModelEvidenceSummary
	modelEvidenceLoading   bool
	pendingTaskSelection   *pendingTaskBenchmarkSelection
	enginesDerived         enginesDerivedCache
}

type benchmarksViewState struct {
	speed                                                *speedWorkspace
	benchmarksTab                                        int
	benchFlowOpen                                        bool
	historyFromFlow                                      bool
	newTaskPending                                       bool
	binding                                              bool
	bindingBundle                                        string
	bindingStale                                         bool
	bindFailure                                          *core.ApiError
	failedBundle                                         string
	installationPath                                     string
	initDir, engine, process, bindEndpoint, candidate    string
	candidateInvalid                                     bool
	endpoint, pid                                        string
	model                                                string
	lastCandidateEngine                                  string
	lastCandidateInit                                    bool
	task                                                 benchmarkTask
	selectedBundles                                      map[string]bool
	focusedRun                                           string
	taskCancel                                           context.CancelFunc
	deviceChecked                                        string
	denied                                               map[string]bool
	progress                                             *inferyard.WorkspaceProgress
	runProgress                                          *core.RunProgress
	activeRunDetail                                      *core.RunTaskDetail
	tasks                                                []core.RunTask
	history                                              core.RunHistoryResponse
	historyRunsCache                                     historyRunsCache
	historyError                                         *core.ApiError
	historyTable                                         pageTableState
	historyQuery, historyStatusFilter, historyDetailPath string
	detailID                                             string
	detail                                               *core.RunTaskDetail
	detailError                                          *core.ApiError
	detailMu                                             sync.Mutex
	requestedDetail                                      string
	casesTable, samplesTable                             pageTableState
	casesTablePage, resourceTablePage                    int
	detailCaseID                                         string
	viewedDetailTaskID                                   string
	resourceCache                                        resourceViewCache
	cancelRun                                            func(string) (core.RunTask, *core.ApiError)
	cancelRound                                          func(string) (core.RunTask, *core.ApiError)
	runTasks                                             func() []core.RunTask
}

type sweepsViewState struct {
	sweep               *sweepLauncher
	sweeps              []core.SweepRecord
	sweepsVersion       uint64
	sweepsError         *core.ApiError
	sweepsPartial       bool
	sweepLookupCache    sweepLookupCache
	sweepResult         *sweepResultState
	requestedSweepID    string
	reportReturnSweepID string
}

type reportsViewState struct {
	reports              []core.ReportSummary
	reportsError         *core.ApiError
	reportsTab           int
	reportsUI            reportsListUIState
	openedReport         *reportViewState
	reportExclusivities  map[string]string
	expandedReportCards  map[string]bool
	reportLoadSeq        uint64
	lastManualReportID   string
	shareCard            *shareCardDialogState
	shareCardSink        shareCardSink
	newSVGStage          func() (svgStageView, error)
	reportDialogOpen     bool
	reportDiscardConfirm bool
	reportChoices        selectionSet[any]
}

type overlaysViewState struct {
	pendingToast               string
	pendingToasts              []toastSpec
	flushingToasts             bool
	activeToastID              string
	toastPhase                 int
	notifs                     *notificationCenter
	engineStartToastID         string
	failure                    *core.ApiError
	failurePage                string
	pendingDestructive         destructiveRequest
	pendingModelDownload       *pendingModelDownloadConfirm
	pendingProcessClose        pendingProcessCloseState
	closeInterferenceProcessFn func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError)
	resumeSource               *core.RunSummary
	resumeDiscardConfirm       bool
	feedbackDialog             feedbackDialogState
	feedbackEvents             feedbackBreadcrumbRing
	imageLightbox              imageLightboxState
	openDialog                 func(mygo.OpenDialogOptions) ([]string, error)
	captureWindow              func() ([]byte, error)
	readClipboardImage         func() ([]byte, []string)
	browseFailures             map[string]string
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
	if api == nil {
		return
	}
	s.runtimeRead.guard.Switch(s.requestedNodeID())
	s.ensureNodeSwitchRuntimeHook()
}

func (s *viewState) ensureNodeSwitchRuntimeHook() {
	if s.service == nil || s.nodes.setActiveNodeFn != nil {
		return
	}
	if api := s.nodeReadAPI(); api != nil {
		if svc, ok := api.(*core.Service); ok && svc == s.service {
			s.nodes.setActiveNodeFn = s.setActiveNodeWithRuntimeSync
		}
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
	if s.win == nil && s.updateWindow == nil {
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
	if !commit.valid {
		return false
	}
	return s.runtimeRead.guard.CommitDelta(commit.nodeID, commit.gen, commit.delta)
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

type refreshRuntimeState struct {
	startup               core.Startup
	ready                 core.Readiness
	device                core.DeviceResponse
	loaded                bool
	hydrating             bool
	busy                  bool
	busyAction            string
	refreshing            bool
	refreshFailure        *core.ApiError
	refreshMu             sync.Mutex
	bgRefresh             bgRefreshCache
	staleRetryMu          sync.Mutex
	staleRetryMask        refreshMask
	staleRetryRunning     bool
	snapshotMu            sync.Mutex
	snapshotSeq           uint64
	appliedSnapshotSeq    uint64
	downloadEventGen      atomic.Uint64
	windowHidden          atomic.Bool
	hiddenDirty           atomic.Bool
	hiddenMu              sync.Mutex
	hiddenMask            refreshMask
	hiddenChatDirty       bool
	updateWindow          func(func())
	workRefreshHook       func(refreshMask)
	runtimeRead           runtimeReadState
	lastAutoDeviceRefresh time.Time
}
