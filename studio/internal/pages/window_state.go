package pages

import (
	"cmp"
	"context"
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/internal/community"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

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
	urlEvalStatus                                                                      urlEvalStatusState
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
	benchFlowOpen, historyFromFlow, newTaskPending, binding, bindingStale, candidateInvalid, lastCandidateInit, benchForceMemoryOverride bool
	bindingBundle, failedBundle, installationPath, initDir, engine, process, bindEndpoint, candidate, benchForceMemoryKey                string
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
	pendingBenchmarkRecipe                                                                                            *community.DeepLinkBenchmarkTarget
	pendingDeepLinkNodeID                                                                                             string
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
	securityModal                                                modelSecurityModalState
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
	eventWake                                                               eventWakeCoalescer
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
