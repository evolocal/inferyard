package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/BurntSushi/toml"
	"inferyard/internal/cleanup"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/localnode"
	"inferyard/studio/internal/remote"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// --- Core Constants, Build Info & Types ---

var (
	Version       = "dev"
	BuildTime     = ""
	GitCommit     = ""
	readBuildInfo = debug.ReadBuildInfo
)

const (
	DefaultBenchmarkPort = 48857
	ReplayCapacity       = 2048
	HeartbeatInterval    = 15 * time.Second
	ProgressInterval     = 500 * time.Millisecond
	maxCachedFullReports = 6
	maxErrorDetailBytes  = 512

	ThemeSystem      = "system"
	ThemeLight       = "light"
	ThemeDark        = "dark"
	AccentCobalt     = "cobalt"
	AccentIndigo     = "indigo"
	AccentTeal       = "teal"
	AccentTerracotta = "terracotta"
	AccentMono       = "mono"
	FontSizeSmaller  = "smaller"
	FontSizeSmall    = "small"
	FontSizeDefault  = "default"
	FontSizeLarge    = "large"
	FontSizeLarger   = "larger"
	LanguageSystem   = "system"
	LanguageEn       = "en"
	LanguageZhHans   = "zh-Hans"
	ReasoningModeOff = "off"
	ReasoningModeOn  = "on"

	DownloadSourceModelScope   = "modelscope"
	DownloadSourceHuggingFace  = "huggingface"
	HFMirrorEndpoint           = "https://hf-mirror.com"
	NotificationModeAll        = "all"
	NotificationModeErrors     = "errors_only"
	NotificationModeMuted      = "muted"
	ReportEventSourceManual    = "manual"
	ReportEventSourceSweep     = "sweep"
	ReportEventSourceBenchmark = "benchmark"
)

type BuildInfo struct {
	Version, BuildTime, GitCommit string
	Dirty                         bool
}

func CurrentBuildInfo() BuildInfo {
	info := BuildInfo{Version: strings.TrimSpace(Version), BuildTime: strings.TrimSpace(BuildTime), GitCommit: strings.TrimSpace(GitCommit)}
	if info.GitCommit != "" {
		return info
	}
	if bi, ok := readBuildInfo(); ok && bi != nil {
		var modified bool
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				info.GitCommit = strings.TrimSpace(s.Value)
			case "vcs.modified":
				modified = strings.EqualFold(strings.TrimSpace(s.Value), "true")
			}
		}
		info.Dirty = info.GitCommit != "" && modified
	}
	return info
}

type BoundPaths struct {
	Workspace, Results, Models, Engines, Reports, Settings string
	ReadOnlyModels, ReadOnlyEngines                        []string
	Source, WindowTitle, SourceLabel                       string
}

func (p *BoundPaths) clone() *BoundPaths {
	if p == nil {
		return nil
	}
	cp := *p
	cp.ReadOnlyModels, cp.ReadOnlyEngines = slices.Clone(p.ReadOnlyModels), slices.Clone(p.ReadOnlyEngines)
	return &cp
}

func (p *BoundPaths) validate() error {
	all := append(append([]string{p.Workspace, p.Results, p.Models, p.Engines, p.Settings}, p.ReadOnlyModels...), p.ReadOnlyEngines...)
	if strings.TrimSpace(p.Reports) != "" {
		all = append(all, p.Reports)
	}
	for _, v := range all {
		if !filepath.IsAbs(v) || filepath.Clean(v) != v {
			return errors.New("bound paths must be absolute and clean")
		}
		if resolved, err := canonical(v); err != nil || resolved != v {
			return errors.New("bound paths must be canonical")
		}
	}
	return nil
}

func (p *BoundPaths) bind(u UserSettings) UserSettings { u.WorkspaceRoot = ptr(p.Workspace); return u }
func (p *BoundPaths) matches(u UserSettings) bool      { return str(u.WorkspaceRoot) == p.Workspace }
func (s *Service) BoundPaths() *BoundPaths             { return s.paths.clone() }

func validEngineSource(source string) bool {
	u, err := url.Parse(source)
	return err == nil && u.Scheme == "https" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Host != "" && isPrintableASCII(source) && !strings.Contains(u.Path, "..")
}

func isEngineArchive(base string) bool {
	return strings.HasSuffix(base, ".tar.gz") || strings.HasSuffix(base, ".tgz") || strings.HasSuffix(base, ".zip")
}

func EngineRoots(workspace string) []string {
	if workspace == "" {
		return []string{}
	}
	return []string{filepath.Join(workspace, "engines")}
}

func IsEngineDownloadKind(kind string) bool {
	return kind == "engine" || kind == "engine_install" || kind == "polystrata" || kind == ManagedStrataInstallMode || kind == "engine_update"
}

type CommandOutput struct {
	Stdout, Stderr []byte
	ExitCode       int
}

type ApiError struct {
	Code        string         `json:"code"`
	Message     string         `json:"message"`
	Limitations []string       `json:"limitations"`
	Details     map[string]any `json:"details"`
}

func (e *ApiError) Error() string {
	if e == nil {
		return ""
	}
	return cmp.Or(e.Message, e.Code)
}

type InferyardProbe struct {
	Path    *string `json:"path"`
	Version *string `json:"version"`
	Source  string  `json:"source"`
	Status  string  `json:"status"`
}

type StatusResponse struct {
	Status          string         `json:"status"`
	Version         string         `json:"version"`
	Inferyard       InferyardProbe `json:"inferyard"`
	ActiveRunTasks  int64          `json:"active_run_tasks"`
	ActiveDownloads int64          `json:"active_downloads"`
}

type UserSettings struct {
	EngineInstallations []string          `json:"engine_installations,omitempty"`
	DefaultEngines      map[string]string `json:"default_engines,omitempty"`
	DownloadSource      string            `json:"download_source,omitempty"`
	DownloadProxy       *string           `json:"download_proxy,omitempty"`
	UseHFMirror         *bool             `json:"use_hf_mirror,omitempty"`
	Theme               string            `json:"theme,omitempty"`
	Accent              string            `json:"accent,omitempty"`
	FontSize            string            `json:"font_size,omitempty"`
	Language            string            `json:"language,omitempty"`
	ReasoningMode       string            `json:"reasoning_mode,omitempty"`
	MinimizeToTray      bool              `json:"minimize_to_tray,omitempty"`
	KeepServicesOnQuit  *bool             `json:"keep_services_on_quit,omitempty"`
	NotificationMode    string            `json:"notification_mode,omitempty"`
	WorkspaceRoot       *string           `json:"workspace_root"`
	ExtraModelsRoots    []string          `json:"extra_models_roots,omitempty"`
}

type EffectiveSettings struct {
	WorkspaceRoot       *string  `json:"workspace_root"`
	InferyardVersion    *string  `json:"inferyard_version"`
	InferyardStatus     string   `json:"inferyard_status"`
	ResultsRoot         *string  `json:"results_root"`
	ModelsRoot          *string  `json:"models_root"`
	ExtraModelsRoots    []string `json:"extra_models_roots,omitempty"`
	DownloadSource      string   `json:"download_source"`
	DownloadProxy       *string  `json:"download_proxy,omitempty"`
	UseHFMirror         bool     `json:"use_hf_mirror"`
	EffectiveHFEndpoint string   `json:"effective_hf_endpoint"`
	HFEndpointSource    string   `json:"hf_endpoint_source"`
	Theme               string   `json:"theme"`
	Accent              string   `json:"accent"`
	FontSize            string   `json:"font_size"`
	Language            string   `json:"language"`
	ReasoningMode       string   `json:"reasoning_mode"`
	MinimizeToTray      bool     `json:"minimize_to_tray"`
	KeepServicesOnQuit  bool     `json:"keep_services_on_quit"`
	NotificationMode    string   `json:"notification_mode"`
	ReportsRoot         *string  `json:"reports_root"`
}

type SettingsResponse struct {
	Settings  UserSettings      `json:"settings"`
	Effective EffectiveSettings `json:"effective"`
}

type DeviceResponse struct {
	Snapshot             json.RawMessage `json:"snapshot"`
	CapturedAt           *string         `json:"captured_at"`
	HostMemoryCapturedAt *string         `json:"host_memory_captured_at,omitempty"`
	Refreshing           bool            `json:"refreshing"`
	LastError            *ApiError       `json:"last_error"`
}

type ReportListRun struct {
	RunID        string  `json:"run_id"`
	Model        string  `json:"model"`
	Engine       string  `json:"engine,omitempty"`
	BundleLabel  string  `json:"bundle_label"`
	Backend      string  `json:"backend,omitempty"`
	ContextSize  *int64  `json:"context_size,omitempty"`
	Title        *string `json:"title"`
	Quality      ReportQuality
	Categories   []ReportCategory `json:"categories,omitempty"`
	DecodeTPS    *float64         `json:"decode_tps,omitempty"`
	OutputTPS    *float64         `json:"output_tps,omitempty"`
	LatencyP50MS *float64         `json:"latency_p50_ms,omitempty"`
	PeakRSSBytes *float64         `json:"peak_rss_bytes,omitempty"`
}

type ReportSummary struct {
	ReportId     string          `json:"report_id"`
	Path         string          `json:"path"`
	ModifiedAt   *string         `json:"modified_at"`
	RunIds       []string        `json:"run_ids"`
	RunPaths     []*string       `json:"run_paths"`
	RunSummaries []ReportListRun `json:"run_summaries"`
	Unreadable   bool            `json:"unreadable"`
}

type CreateReportRequest struct {
	RunPaths []string `json:"run_paths"`
}

type DownloadResult struct {
	Bytes               int64  `json:"bytes"`
	Sha256              string `json:"sha256"`
	MirrorFallback      bool   `json:"mirror_fallback,omitempty"`
	MirrorFallbackCause string `json:"mirror_fallback_cause,omitempty"`
	MirrorFallbackFrom  string `json:"mirror_fallback_from,omitempty"`
}

type DownloadTask struct {
	Kind               string          `json:"kind"`
	DisplayName        string          `json:"display_name,omitempty"`
	ProgressReason     *string         `json:"progress_reason"`
	EnginePath         *string         `json:"engine_path"`
	TaskId             string          `json:"task_id"`
	State              string          `json:"state"`
	SourceUrl          string          `json:"source_url"`
	RequestedSourceUrl string          `json:"requested_source_url,omitempty"`
	OutName            string          `json:"out_name"`
	OutDir             string          `json:"out_dir"`
	FileName           *string         `json:"file_name"`
	DownloadedBytes    int64           `json:"downloaded_bytes"`
	TotalBytes         *int64          `json:"total_bytes"`
	BytesPerSecond     *float64        `json:"bytes_per_second"`
	Stage              string          `json:"stage,omitempty"`
	Step               *int            `json:"step,omitempty"`
	StepTotal          *int            `json:"step_total,omitempty"`
	Percent            *float64        `json:"percent,omitempty"`
	OverallPercent     *float64        `json:"overall_percent,omitempty"`
	StageStartedAt     string          `json:"stage_started_at,omitempty"`
	Detail             *string         `json:"detail,omitempty"`
	ModelSource        string          `json:"model_source,omitempty"`
	LogPath            *string         `json:"log_path,omitempty"`
	InstallationPath   *string         `json:"installation_path,omitempty"`
	ModelConfigPath    *string         `json:"model_config_path,omitempty"`
	StartedAt          string          `json:"started_at"`
	FinishedAt         *string         `json:"finished_at"`
	Result             *DownloadResult `json:"result"`
	Error              *ApiError       `json:"error"`
	setupBytesSeen     bool
}

type CreateDownloadRequest struct {
	SourceUrl string `json:"source_url"`
	OutName   string `json:"out_name"`
}

func (t DownloadTask) MarshalJSON() ([]byte, error) {
	type task DownloadTask
	var downloaded *int64
	var rate *float64
	if t.Kind != "engine" || t.DownloadedBytes > 0 || t.BytesPerSecond != nil || (t.TotalBytes != nil && t.ProgressReason == nil) || t.Percent != nil {
		downloaded, rate = &t.DownloadedBytes, t.BytesPerSecond
	}
	return json.Marshal(struct {
		task
		DownloadedBytes *int64   `json:"downloaded_bytes"`
		BytesPerSecond  *float64 `json:"bytes_per_second"`
	}{task(t), downloaded, rate})
}

type Startup struct {
	Path              string            `json:"path"`
	Args              []string          `json:"startup_args"`
	Kind              string            `json:"kind"`
	Family            string            `json:"family"`
	Adapter           string            `json:"adapter,omitempty"`
	Local             bool              `json:"local"`
	WorkingDirectory  string            `json:"working_directory"`
	Environment       map[string]string `json:"environment"`
	Endpoint          string            `json:"endpoint"`
	ModelPath         string            `json:"model_path,omitempty"`
	ModelKind         string            `json:"model_kind,omitempty"`
	ContextSize       int64             `json:"context_size,omitempty"`
	WebUIDisabled     bool              `json:"webui_disabled,omitempty"`
	EngineName        string            `json:"engine_name,omitempty"`
	ModelName         string            `json:"model_name,omitempty"`
	PresetName        string            `json:"preset_name,omitempty"`
	ServedModel       string            `json:"served_model,omitempty"`
	ServiceID         string            `json:"service_id,omitempty"`
	SweepID           string            `json:"-"`
	RequestedPort     int               `json:"requested_port,omitempty"`
	LANAccess         bool              `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64           `json:"estimated_memory_gb,omitempty"`
	GPULayers         *int              `json:"gpu_layers,omitempty"`
	Threads           *int              `json:"threads,omitempty"`
	ExtraArgs         []string          `json:"extra_args,omitempty"`
}

type ProcessCandidate struct {
	PID  int64  `json:"pid"`
	Name string `json:"name"`
}

type DirectoryReadiness struct {
	Path        *string `json:"path"`
	Configured  bool    `json:"configured"`
	Exists      bool    `json:"exists"`
	Initialized bool    `json:"initialized"`
}

type Readiness struct {
	CLI       InferyardProbe     `json:"cli"`
	Workspace DirectoryReadiness `json:"workspace"`
	Results   DirectoryReadiness `json:"results"`
	Models    DirectoryReadiness `json:"models"`
}

type WorkspaceCleanupResult struct {
	Removed []string `json:"removed"`
}

// --- Service State & Lifecycle ---

type Options struct {
	Paths              *BoundPaths
	ProcessStartTicks  func(int64) (int64, error)
	SignalProcess      func(int64, os.Signal) error
	OrphanStopTimeout  time.Duration
	SettingsPath       string
	HostStatePath      string
	EngineStartTimeout time.Duration
	Update             UpdateOptions
	EngineUpdate       EngineUpdateOptions
	RemoteHub          remote.Hub
	LocalNode          *localnode.DialConfig
	SweepNoiseAssessor func(tuning.NoiseSignals) tuning.NoiseAssessment
}

type preparingService struct {
	estimatedMemoryGB float64
	gpuLayers         *int
}

type Service struct {
	paths *BoundPaths
	Bus   *EventBus
	mu    sync.Mutex

	ctx            context.Context
	cancel         context.CancelFunc
	closing        bool
	updateApplying bool
	shutdownErr    error
	shutdownOnce   sync.Once
	shutdownDone   chan struct{}
	queueDone      chan struct{}

	settingsMu   sync.Mutex
	settings     UserSettings
	settingsPath string

	orphan                 *orphanEngine
	services               map[string]*engineEntry
	orphanedServices       map[string]*orphanEngine
	reservedPorts          map[int]bool
	preparingServices      map[string]preparingService
	startingEngineDone     chan struct{}
	startingServices       map[string]chan struct{}
	exitNotices            []ServiceExitNotice
	exitNoticesLoaded      bool
	keepServicesOnShutdown *bool
	engineTimeout          time.Duration
	orphanStopTimeout      time.Duration
	adoptPollInterval      time.Duration
	runtimeMemInterval     time.Duration
	identityReader         func(int64) (int64, error)
	processSignal          func(int64, os.Signal) error

	preferredCurrentTarget string
	localGateway           *LocalGateway
	localGatewayErr        string

	checkMu         sync.Mutex
	checks          map[string]engineCheckEntry
	checkInflight   map[string]bool
	checkNames      []engineCheckTarget
	checkCLI        string
	checkGeneration uint64
	checkMutSeq     atomic.Uint64
	checkSupported  bool
	checkSem        chan struct{}
	checkRetry      time.Duration

	envExecMu      sync.Mutex
	envMu          sync.Mutex
	envState       EnvironmentState
	envCancel      context.CancelFunc
	envDone        chan struct{}
	envRunID       uint64
	envWaitHook    func(uint64)
	envAutoOnce    sync.Once
	envAutoEnabled bool

	sweepIOMu          sync.RWMutex
	activeSweep        string
	activeSweepNode    string
	sweepCancel        context.CancelFunc
	sweepUserCancelled bool
	sweepDone          chan struct{}
	sweepTarget        sweepTarget
	noiseAssessor      func(tuning.NoiseSignals) tuning.NoiseAssessment

	device                    DeviceResponse
	deviceGeneration          uint64
	assets                    AssetsState
	assetsGen                 uint64
	history                   RunHistoryResponse
	rebuilding                bool
	runs                      []*runEntry
	downloads                 []*downloadEntry
	deletingAssets            int
	batchDeleteRefreshDepth   int
	batchDeleteRefreshPending bool
	batchDeletePublishUpdates bool
	wake                      chan struct{}
	hostStatePath             string
	progressExecMu            sync.Mutex
	exclusivityMu             sync.Mutex
	reportSem                 chan struct{}
	presetsMu                 sync.Mutex

	execMu          sync.RWMutex
	registryRootsFn func(string) []string
	execClosed      bool
	execWG          sync.WaitGroup
	speedPreparing  sync.WaitGroup
	postSetupWG     sync.WaitGroup

	caches        serviceCaches
	dbs           serviceDBs
	updater       *updateManager
	engineUpdater *engineUpdateManager
	nodes         *NodeManager
	localOwner    *localOwnerBridge
	chat          *chatStore
}

func New(ctx context.Context, o Options) (*Service, error) {
	if o.Paths != nil {
		o.Paths = o.Paths.clone()
		if err := o.Paths.validate(); err != nil {
			return nil, err
		}
		o.SettingsPath = o.Paths.Settings
	}
	if o.SettingsPath == "" {
		d, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		o.SettingsPath = filepath.Join(d, "InferYard Studio", "settings.json")
	}
	serviceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	var settings UserSettings
	if raw, err := os.ReadFile(o.SettingsPath); err == nil {
		if json.Unmarshal(raw, &settings) != nil {
			log.Print("settings: invalid JSON or field types; using defaults")
			settings = UserSettings{}
		}
	} else if !os.IsNotExist(err) {
		cancel()
		return nil, err
	}
	localOwner, err := connectLocalOwner(ctx, o.LocalNode)
	if err != nil {
		cancel()
		return nil, err
	}
	workers := min(max(runtime.GOMAXPROCS(0)/2, 4), 8)
	s := &Service{
		Bus: NewEventBus(), ctx: serviceCtx, cancel: cancel,
		shutdownDone: make(chan struct{}), queueDone: make(chan struct{}),
		settings: settings, settingsPath: o.SettingsPath, paths: o.Paths, localOwner: localOwner,
		services: map[string]*engineEntry{}, orphanedServices: map[string]*orphanEngine{},
		reservedPorts: map[int]bool{}, preparingServices: map[string]preparingService{},
		startingServices: map[string]chan struct{}{},
		engineTimeout:    o.EngineStartTimeout, orphanStopTimeout: o.OrphanStopTimeout,
		identityReader: o.ProcessStartTicks, processSignal: o.SignalProcess,
		checks: map[string]engineCheckEntry{}, checkInflight: map[string]bool{}, checkSupported: true,
		checkSem: make(chan struct{}, workers), checkRetry: time.Minute,
		noiseAssessor: o.SweepNoiseAssessor,
		history:       RunHistoryResponse{ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}},
		wake:          make(chan struct{}, 1), hostStatePath: o.HostStatePath, reportSem: make(chan struct{}, 1),
	}
	s.updater, s.engineUpdater = newUpdateManager(s, o.Update), newEngineUpdateManager(s, o.EngineUpdate)
	s.chat = &chatStore{service: s, hasDB: strings.TrimSpace(o.SettingsPath) != "", client: &http.Client{Transport: &http.Transport{IdleConnTimeout: chatDefaultClientIdle}}}
	if s.paths != nil {
		s.settings = s.paths.bind(s.settings)
		s.registryRootsFn = func(string) []string {
			var roots []string
			for _, r := range append([]string{s.paths.Engines}, s.paths.ReadOnlyEngines...) {
				if t := strings.TrimSpace(r); t != "" {
					appendUniqueSamePath(&roots, filepath.Clean(t))
				}
			}
			return roots
		}
	}
	nodes, err := newNodeManager(s, o.RemoteHub)
	if err != nil {
		_ = localOwner.disconnect(ctx, false)
		cancel()
		return nil, err
	}
	s.nodes = nodes
	go s.runQueue()
	go func() {
		select {
		case <-ctx.Done():
			s.beginShutdown()
		case <-s.shutdownDone:
		}
	}()
	if s.modelsRoot(s.settings) != nil {
		s.refreshDeviceAndAssets()
	}
	s.detectEngineOwner()
	return s, nil
}

func (s *Service) getRegistryRoots() func(string) []string {
	s.execMu.RLock()
	fn := s.registryRootsFn
	s.execMu.RUnlock()
	return fn
}

func (s *Service) goPostSetup(fn func(context.Context)) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
		s.mu.Unlock()
		return
	}
	s.postSetupWG.Add(1)
	ctx := s.ctx
	s.mu.Unlock()
	go func() { defer s.postSetupWG.Done(); fn(ctx) }()
}

func (s *Service) beginExec() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.execClosed {
		return false
	}
	s.execWG.Add(1)
	return true
}

func (s *Service) Closing() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *Service) SetKeepServicesOnShutdown(keep bool) {
	s.mu.Lock()
	s.keepServicesOnShutdown = ptr(keep)
	s.mu.Unlock()
}

func (s *Service) ShutdownWithOptions(ctx context.Context, stopServices bool) error {
	s.SetKeepServicesOnShutdown(!stopServices)
	return s.Shutdown(ctx)
}

func (s *Service) Close() error { return s.Shutdown(context.Background()) }

func (s *Service) Shutdown(ctx context.Context) error {
	s.beginShutdown()
	select {
	case <-s.shutdownDone:
		s.mu.Lock()
		err := s.shutdownErr
		s.mu.Unlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) beginShutdown() {
	s.shutdownOnce.Do(func() {
		var cancelledQueued []*runEntry
		s.mu.Lock()
		s.closing = true
		for _, t := range s.runs {
			if terminal(t.Task.State) {
				continue
			}
			if t.Task.Queued {
				t.Task.State, t.Task.Queued, t.Task.FinishedAt = "cancelled", false, ptr(now())
				cancelledQueued = append(cancelledQueued, t)
			} else {
				t.Task.State = "cancelling"
			}
			s.state(t)
		}
		s.cancel()
		s.mu.Unlock()
		for _, t := range cancelledQueued {
			s.cleanupQueuedRun(t)
		}
		s.CancelEnvironmentSetup()
		if s.chat != nil {
			s.chat.close()
		}
		if s.nodes != nil {
			s.nodes.close()
		}
		go func() {
			s.speedPreparing.Wait()
			<-s.queueDone
			s.mu.Lock()
			sweepDone := s.sweepDone
			s.mu.Unlock()
			if sweepDone != nil {
				<-sweepDone
			}
			s.envMu.Lock()
			envDone := s.envDone
			s.envMu.Unlock()
			if envDone != nil {
				<-envDone
			}
			s.postSetupWG.Wait()
			s.mu.Lock()
			s.execClosed = true
			keepStandalone := EffectiveKeepServicesOnQuitValue(s.settings)
			if s.keepServicesOnShutdown != nil {
				keepStandalone = *s.keepServicesOnShutdown
			}
			var waitEntries []*engineEntry
			seen := map[*engineEntry]bool{}
			for _, e := range s.services {
				if e == nil || seen[e] {
					continue
				}
				seen[e] = true
				if normalizeEngineOrigin(e.state.Origin) == EngineOriginStandalone && keepStandalone && (e.state.State == "starting" || e.state.State == "running") {
					if e.detach != nil {
						select {
						case <-e.detach:
						default:
							close(e.detach)
						}
					}
				} else {
					s.stopEngineLocked(e)
				}
				waitEntries = append(waitEntries, e)
			}
			var orphanDones []<-chan struct{}
			addOrphan := func(o *orphanEngine) {
				if o != nil && o.state.State == "stopping" && o.done != nil {
					orphanDones = append(orphanDones, o.done)
				}
			}
			addOrphan(s.orphan)
			for _, o := range s.orphanedServices {
				addOrphan(o)
			}
			s.mu.Unlock()
			s.execWG.Wait()
			var discDone chan error
			if s.localOwner != nil {
				discDone = make(chan error, 1)
				go func() {
					discCtx, discCancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer discCancel()
					discDone <- s.localOwner.disconnect(discCtx, !keepStandalone)
				}()
			}
			for _, e := range waitEntries {
				<-e.done
			}
			for _, done := range orphanDones {
				<-done
			}
			if discDone != nil {
				if err := <-discDone; err != nil {
					s.mu.Lock()
					s.shutdownErr = cmp.Or(s.shutdownErr, err)
					s.mu.Unlock()
				}
			}
			if s.updater != nil {
				s.updater.mu.Lock()
				if s.updater.cancel != nil {
					s.updater.cancel()
					s.updater.cancel = nil
				}
				if !s.updater.preserveStagingOnExit {
					s.updater.removeStagedLocked()
				}
				s.updater.mu.Unlock()
			}
			s.closeWorkspaceDBMode(true)
			s.dbs.studioMu.Lock()
			s.dbs.studioClosed = true
			sdb := s.dbs.studioDB
			s.dbs.studioDB, s.dbs.studioPath = nil, ""
			s.dbs.studioMu.Unlock()
			if sdb != nil {
				_ = sdb.Close()
			}
			close(s.shutdownDone)
		}()
	})
}

func (s *Service) admitRunLocked() *ApiError { return s.admitRunForLocked("") }
func (s *Service) localSweepBlocksLocked(sweepID string) bool {
	return s.activeSweep != "" && s.activeSweepNode == LocalNodeID && sweepID != s.activeSweep
}
func (s *Service) sweepBlocksLocked(sweepID string) *ApiError {
	if s.localSweepBlocksLocked(sweepID) {
		return Conflict("sweep_active")
	}
	return nil
}

func (s *Service) admitRunForLocked(sweepID string) *ApiError {
	if s.localSweepBlocksLocked(sweepID) {
		return Conflict("sweep_active")
	}
	if apiErr := s.admitDownloadLocked(); apiErr != nil {
		return apiErr
	}
	if slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
		return d != nil && d.Task.Kind == "engine_update" && d.Task.State == "downloading"
	}) {
		return engineUpdatingError()
	}
	for _, t := range s.runs {
		if t.Task.ContextSpeed != nil && !terminal(t.Task.State) {
			return Conflict("context_speed_preparing")
		}
	}
	if primary := s.primaryEngineLocked(); (primary != nil && primary.state.State == "stopping") || (s.orphan != nil && s.orphan.state.State == "stopping") {
		return Err("engine_stopping")
	}
	return nil
}

func (s *Service) admitDownloadLocked() *ApiError {
	switch {
	case s.closing:
		return Err("service_closing")
	case s.updateApplying:
		return Conflict("update_applying")
	case s.deletingAssets > 0:
		return workspaceBusyError()
	}
	return nil
}

func (s *Service) runsActiveLocked() bool {
	return slices.ContainsFunc(s.runs, func(t *runEntry) bool { return !terminal(t.Task.State) })
}

func (s *Service) ConfigDir() string { return filepath.Dir(s.settingsPath) }
func terminal(state string) bool     { return state == "done" || state == "failed" || state == "cancelled" }

// --- Settings, Readiness & Provisioning ---

func (s *Service) userSettings() UserSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.settings)
}

func (s *Service) allModelsRoots(u UserSettings) []string { return activeModelRoots(u, s.paths) }

func parseSettingEnum(raw, def string, lower bool, allowed ...string) (string, bool) {
	v := strings.TrimSpace(raw)
	if lower {
		v = strings.ToLower(v)
	}
	if v == "" || v == def {
		return def, true
	}
	if slices.Contains(allowed, v) {
		return v, true
	}
	return "", false
}

func normalizeSettingEnum(raw, def string, parse func(string) (string, bool)) string {
	if n, ok := parse(raw); ok {
		return n
	}
	return def
}

func parseThemeSetting(raw string) (string, bool) {
	return parseSettingEnum(raw, ThemeSystem, false, ThemeLight, ThemeDark)
}
func NormalizeTheme(mode string) string {
	return normalizeSettingEnum(mode, ThemeSystem, parseThemeSetting)
}
func (s *Service) Theme() string { return NormalizeTheme(s.userSettings().Theme) }
func parseAccentSetting(raw string) (string, bool) {
	return parseSettingEnum(raw, AccentCobalt, false, AccentIndigo, AccentTeal, AccentTerracotta, AccentMono)
}
func NormalizeAccent(accent string) string {
	return normalizeSettingEnum(accent, AccentCobalt, parseAccentSetting)
}
func (s *Service) Accent() string { return NormalizeAccent(s.userSettings().Accent) }
func ParseFontSize(raw string) (string, bool) {
	return parseSettingEnum(raw, FontSizeDefault, false, FontSizeSmaller, FontSizeSmall, FontSizeLarge, FontSizeLarger)
}
func NormalizeFontSize(raw string) string {
	return normalizeSettingEnum(raw, FontSizeDefault, ParseFontSize)
}
func (s *Service) FontSize() string { return NormalizeFontSize(s.userSettings().FontSize) }
func ParseReasoningMode(raw string) (string, bool) {
	return parseSettingEnum(raw, ReasoningModeOn, false, ReasoningModeOff)
}
func NormalizeReasoningMode(raw string) string {
	return normalizeSettingEnum(raw, ReasoningModeOn, ParseReasoningMode)
}
func (s *Service) ReasoningMode() string {
	return NormalizeReasoningMode(s.userSettings().ReasoningMode)
}
func ParseNotificationMode(raw string) (string, bool) {
	return parseSettingEnum(raw, NotificationModeAll, true, NotificationModeErrors, NotificationModeMuted)
}
func NormalizeNotificationMode(raw string) string {
	return normalizeSettingEnum(raw, NotificationModeAll, ParseNotificationMode)
}
func (s *Service) NotificationMode() string {
	return NormalizeNotificationMode(s.userSettings().NotificationMode)
}
func ParseDownloadSource(raw string) (string, bool) {
	return parseSettingEnum(raw, DownloadSourceHuggingFace, true, DownloadSourceModelScope)
}
func NormalizeDownloadSource(raw string) string {
	return normalizeSettingEnum(raw, DownloadSourceHuggingFace, ParseDownloadSource)
}
func (s *Service) DownloadSource() string {
	return NormalizeDownloadSource(s.userSettings().DownloadSource)
}
func ParseInstallMirrorSource(raw string) (string, bool) {
	return parseSettingEnum(raw, DownloadSourceModelScope, true, DownloadSourceHuggingFace)
}
func NormalizeInstallMirrorSource(raw string) string {
	return normalizeSettingEnum(raw, DownloadSourceModelScope, ParseInstallMirrorSource)
}
func EffectiveUseHFMirrorValue(u UserSettings) bool { return u.UseHFMirror == nil || *u.UseHFMirror }
func (s *Service) UseHFMirror() bool                { return EffectiveUseHFMirrorValue(s.userSettings()) }
func (s *Service) HFMirrorSetting() *bool           { return s.userSettings().UseHFMirror }
func NormalizeLanguage(mode string) string          { return l10n.NormalizeLanguage(mode) }
func (s *Service) Language() string                 { return NormalizeLanguage(s.userSettings().Language) }
func (s *Service) MinimizeToTray() bool             { return s.userSettings().MinimizeToTray }
func EffectiveKeepServicesOnQuitValue(u UserSettings) bool {
	return u.KeepServicesOnQuit == nil || *u.KeepServicesOnQuit
}
func (s *Service) EffectiveKeepServicesOnQuit() bool {
	return EffectiveKeepServicesOnQuitValue(s.userSettings())
}

func normalizeExtraModelsRoots(primary *string, raw []string) ([]string, *ApiError) {
	if raw == nil {
		return nil, Err("invalid_request")
	}
	primaryKey, seen, out := cleanOrCanonical(str(primary)), map[string]bool{}, make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if !isValidAbsCleanPath(trimmed) {
			return nil, Err("invalid_request")
		}
		clean := filepath.Clean(trimmed)
		if key := cleanOrCanonical(clean); key != primaryKey && !seen[key] {
			seen[key] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (s *Service) Settings() SettingsResponse {
	u, p := s.userSettings(), builtinCLIProbe()
	effHF, hfSrc := EffectiveHFEndpointInfo(u.UseHFMirror)
	return SettingsResponse{u, EffectiveSettings{
		WorkspaceRoot: workspaceRoot(u), InferyardVersion: p.Version, InferyardStatus: p.Status,
		ResultsRoot: s.resultsRoot(u), ModelsRoot: s.modelsRoot(u), ExtraModelsRoots: append([]string(nil), u.ExtraModelsRoots...),
		DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: u.DownloadProxy,
		UseHFMirror: EffectiveUseHFMirrorValue(u), EffectiveHFEndpoint: effHF, HFEndpointSource: hfSrc,
		Theme: NormalizeTheme(u.Theme), Accent: NormalizeAccent(u.Accent), FontSize: NormalizeFontSize(u.FontSize),
		Language: NormalizeLanguage(u.Language), ReasoningMode: NormalizeReasoningMode(u.ReasoningMode),
		MinimizeToTray: u.MinimizeToTray, KeepServicesOnQuit: EffectiveKeepServicesOnQuitValue(u),
		NotificationMode: NormalizeNotificationMode(u.NotificationMode), ReportsRoot: s.reportsRoot(u),
	}}
}

func (s *Service) UpdateSettings(patch map[string]json.RawMessage) (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	enumPatches := map[string]struct {
		def   string
		parse func(string) (string, bool)
		dst   func(*UserSettings) *string
	}{
		"download_source":   {DownloadSourceHuggingFace, ParseDownloadSource, func(u *UserSettings) *string { return &u.DownloadSource }},
		"theme":             {ThemeSystem, parseThemeSetting, func(u *UserSettings) *string { return &u.Theme }},
		"accent":            {AccentCobalt, parseAccentSetting, func(u *UserSettings) *string { return &u.Accent }},
		"font_size":         {FontSizeDefault, ParseFontSize, func(u *UserSettings) *string { return &u.FontSize }},
		"language":          {LanguageSystem, l10n.ParseLanguageSetting, func(u *UserSettings) *string { return &u.Language }},
		"reasoning_mode":    {ReasoningModeOn, ParseReasoningMode, func(u *UserSettings) *string { return &u.ReasoningMode }},
		"notification_mode": {NotificationModeAll, ParseNotificationMode, func(u *UserSettings) *string { return &u.NotificationMode }},
	}
	u := s.userSettings()
	prevWS, prevSrc, prevProxy, prevMirror := str(workspaceRoot(u)), NormalizeDownloadSource(u.DownloadSource), str(u.DownloadProxy), u.UseHFMirror
	// Apply workspace_root first so extra_models_roots sees the updated modelsRoot.
	ordered := make([]string, 0, len(patch))
	for k := range patch {
		if k == "workspace_root" || k == "extra_models_roots" {
			if s.paths != nil {
				s.settingsMu.Unlock()
				return SettingsResponse{}, Conflict("paths_bound")
			}
		} else if _, isEnum := enumPatches[k]; !isEnum && k != "download_proxy" && k != "use_hf_mirror" && k != "minimize_to_tray" && k != "keep_services_on_quit" {
			s.settingsMu.Unlock()
			return SettingsResponse{}, Err("invalid_request")
		}
		if k != "workspace_root" {
			ordered = append(ordered, k)
		}
	}
	if _, hasWS := patch["workspace_root"]; hasWS {
		ordered = append([]string{"workspace_root"}, ordered...)
	}
	var patchErr *ApiError
	for _, k := range ordered {
		v := patch[k]
		if spec, isEnum := enumPatches[k]; isEnum {
			var val *string
			if json.Unmarshal(v, &val) != nil {
				patchErr = Err("invalid_request")
			} else if val == nil {
				*spec.dst(&u) = spec.def
			} else if n, ok := spec.parse(*val); !ok {
				patchErr = Err("invalid_request")
			} else {
				*spec.dst(&u) = n
			}
		} else {
			switch k {
			case "workspace_root":
				var p *string
				if json.Unmarshal(v, &p) != nil || p == nil || !filepath.IsAbs(*p) || strings.ContainsRune(*p, 0) {
					patchErr = Err("invalid_request")
				} else {
					u.WorkspaceRoot = p
				}
			case "download_proxy":
				var proxy *string
				if json.Unmarshal(v, &proxy) != nil {
					patchErr = Err("invalid_request")
				} else if proxy == nil || strings.TrimSpace(*proxy) == "" {
					u.DownloadProxy = nil
				} else if trimmed := strings.TrimRight(strings.TrimSpace(*proxy), "/"); !ValidateDownloadProxy(trimmed) {
					patchErr = Err("invalid_request")
				} else {
					u.DownloadProxy = &trimmed
				}
			case "use_hf_mirror", "keep_services_on_quit", "minimize_to_tray":
				var b *bool
				if json.Unmarshal(v, &b) != nil {
					patchErr = Err("invalid_request")
				} else if k == "use_hf_mirror" {
					u.UseHFMirror = b
				} else if k == "keep_services_on_quit" {
					u.KeepServicesOnQuit = b
				} else {
					u.MinimizeToTray = b != nil && *b
				}
			case "extra_models_roots":
				var roots []string
				if json.Unmarshal(v, &roots) != nil || roots == nil {
					patchErr = Err("invalid_request")
				} else {
					u.ExtraModelsRoots, patchErr = normalizeExtraModelsRoots(s.modelsRoot(u), roots)
				}
			}
		}
		if patchErr != nil {
			s.settingsMu.Unlock()
			return SettingsResponse{}, patchErr
		}
	}
	res, apiErr := s.saveSettings(u)
	wsChanged := str(workspaceRoot(u)) != prevWS
	mirrorEq := (u.UseHFMirror == nil && prevMirror == nil) || (u.UseHFMirror != nil && prevMirror != nil && *u.UseHFMirror == *prevMirror)
	netChanged := NormalizeDownloadSource(u.DownloadSource) != prevSrc || str(u.DownloadProxy) != prevProxy || !mirrorEq
	s.settingsMu.Unlock()
	if apiErr == nil {
		s.onEnvironmentSettingsChanged(wsChanged, netChanged)
	}
	return res, apiErr
}

func (s *Service) saveSettings(u UserSettings) (SettingsResponse, *ApiError) {
	if s.paths != nil && !s.paths.matches(u) {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	s.mu.Lock()
	workspaceChanged := str(workspaceRoot(u)) != str(workspaceRoot(s.settings))
	busy := s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 || s.runsActiveLocked() || s.hasActiveServicesLocked()
	s.mu.Unlock()
	if workspaceChanged && busy {
		return SettingsResponse{}, Err("workspace_busy")
	}
	settingsDir := filepath.Dir(s.settingsPath)
	data, _ := json.Marshal(u)
	if os.MkdirAll(settingsDir, 0o700) != nil || os.Chmod(settingsDir, 0o700) != nil || writeFileAtomic(settingsDir, s.settingsPath, data, 0) != nil {
		return SettingsResponse{}, Err("internal_error")
	}
	s.mu.Lock()
	resultsChanged := str(s.resultsRoot(u)) != str(s.resultsRoot(s.settings))
	modelsChanged := str(s.modelsRoot(u)) != str(s.modelsRoot(s.settings)) || !slices.Equal(u.ExtraModelsRoots, s.settings.ExtraModelsRoots)
	if modelsChanged {
		s.deviceGeneration++
		s.device = DeviceResponse{}
		s.assetsGen++
		s.assets = AssetsState{}
	}
	if workspaceChanged {
		s.services, s.orphanedServices = map[string]*engineEntry{}, map[string]*orphanEngine{}
		s.exitNotices, s.exitNoticesLoaded = nil, false
	}
	s.settings = u
	if resultsChanged {
		s.rebuilding = true
		s.history = RunHistoryResponse{ResultsRoot: s.resultsRoot(u), ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}}
	}
	s.mu.Unlock()
	if workspaceChanged || resultsChanged {
		s.caches.clearAll()
	}
	if workspaceChanged {
		s.closeWorkspaceDBMode(false)
		s.detectEngineOwner()
	}
	if resultsChanged {
		go s.rebuild(u)
	}
	if modelsChanged && len(s.allModelsRoots(u)) > 0 {
		s.refreshDeviceAndAssets()
	}
	res := s.Settings()
	_ = s.Bus.Publish("settings.updated", res)
	return res, nil
}

func (s *Service) mutateExtraModelsRoots(dir string, remove bool) (SettingsResponse, *ApiError) {
	trimmed := strings.TrimSpace(dir)
	if (!remove && !isValidAbsCleanPath(trimmed)) || (remove && (trimmed == "" || strings.ContainsRune(trimmed, 0))) {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.paths != nil {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	u := s.userSettings()
	if remove {
		targetKey := cleanOrCanonical(trimmed)
		kept := slices.DeleteFunc(slices.Clone(u.ExtraModelsRoots), func(root string) bool { return cleanOrCanonical(root) == targetKey })
		u.ExtraModelsRoots = pick(len(kept) == 0, []string(nil), kept)
	} else {
		var err *ApiError
		if u.ExtraModelsRoots, err = normalizeExtraModelsRoots(s.modelsRoot(u), append(slices.Clone(u.ExtraModelsRoots), trimmed)); err != nil {
			return SettingsResponse{}, err
		}
	}
	return s.saveSettings(u)
}

func (s *Service) AddExtraModelsRoot(dir string) (SettingsResponse, *ApiError) {
	return s.mutateExtraModelsRoots(dir, false)
}
func (s *Service) RemoveExtraModelsRoot(dir string) (SettingsResponse, *ApiError) {
	return s.mutateExtraModelsRoots(dir, true)
}

func builtinCLIProbe() InferyardProbe {
	ver := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	if ver == "" || ver == "dev" {
		ver = embedded.ToolVersion()
	}
	var verPtr *string
	if ver != "" {
		verPtr = ptr(ver)
	}
	return InferyardProbe{Status: "ok", Version: verPtr, Source: "builtin"}
}

func workspaceRoot(u UserSettings) *string {
	if u.WorkspaceRoot != nil {
		return u.WorkspaceRoot
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return ptr(filepath.Join(home, ".inferyard", "workspace"))
	}
	return nil
}

func derivedWorkspaceSubdir(override string, u UserSettings, sub string) *string {
	if strings.TrimSpace(override) != "" {
		return ptr(filepath.Clean(override))
	}
	if u.WorkspaceRoot == nil || strings.TrimSpace(*u.WorkspaceRoot) == "" {
		return nil
	}
	return ptr(filepath.Join(filepath.Clean(*u.WorkspaceRoot), sub))
}
func derivedResultsRoot(u UserSettings, p *BoundPaths) *string {
	var ov string
	if p != nil {
		ov = p.Results
	}
	return derivedWorkspaceSubdir(ov, u, "results")
}
func derivedModelsRoot(u UserSettings, p *BoundPaths) *string {
	var ov string
	if p != nil {
		ov = p.Models
	}
	return derivedWorkspaceSubdir(ov, u, "models")
}
func (s *Service) resultsRoot(u UserSettings) *string { return derivedResultsRoot(u, s.paths) }
func (s *Service) modelsRoot(u UserSettings) *string  { return derivedModelsRoot(u, s.paths) }
func (s *Service) reportsRoot(u UserSettings) *string {
	if s.paths != nil {
		if r := strings.TrimSpace(s.paths.Reports); r != "" {
			return ptr(filepath.Clean(r))
		}
		if ws := strings.TrimSpace(s.paths.Workspace); ws != "" {
			return ptr(filepath.Join(filepath.Clean(ws), "reports"))
		}
	}
	return derivedWorkspaceSubdir("", u, "reports")
}

func isInitializedWorkspace(wsPath string) bool {
	if strings.TrimSpace(wsPath) == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(wsPath, "preparation.json"))
	var prep struct {
		Kind string `json:"kind"`
	}
	return err == nil && json.Unmarshal(raw, &prep) == nil && prep.Kind == "community_init.v1"
}

func (s *Service) Readiness() Readiness {
	dirR := func(p *string, cfg bool) DirectoryReadiness {
		r := DirectoryReadiness{Path: p, Configured: cfg}
		if p != nil {
			st, err := os.Stat(*p)
			r.Exists = err == nil && st.IsDir()
		}
		return r
	}
	u := s.userSettings()
	w := dirR(workspaceRoot(u), u.WorkspaceRoot != nil)
	if w.Exists {
		w.Initialized = isInitializedWorkspace(*w.Path)
	}
	results, models := s.resultsRoot(u), s.modelsRoot(u)
	return Readiness{CLI: builtinCLIProbe(), Workspace: w, Results: dirR(results, results != nil), Models: dirR(models, models != nil)}
}

func (s *Service) FirstRun() bool { return s.userSettings().WorkspaceRoot == nil }

func (s *Service) Provision() (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	if s.paths == nil {
		if u.WorkspaceRoot = workspaceRoot(u); u.WorkspaceRoot == nil {
			return SettingsResponse{}, Err("internal_error")
		}
	}
	results, models := s.resultsRoot(u), s.modelsRoot(u)
	if results == nil || models == nil {
		return SettingsResponse{}, Err("internal_error")
	}
	dirs := []string{*results, *models}
	if eng := workspaceEnginesRoot(u, s.paths); eng != "" {
		dirs = append(dirs, eng)
	}
	for _, p := range dirs {
		if os.MkdirAll(p, 0700) != nil {
			return SettingsResponse{}, Err("internal_error")
		}
	}
	res, err := s.saveSettings(u)
	if err == nil {
		s.Bus.Publish("sync.reset", map[string]string{"reason": "settings_changed"})
	}
	return res, err
}

// --- Status, Device Refresh & Errors ---

var (
	inspectDevice          = platforms.InspectDevice
	inspectDeviceStubbed   bool
	discoverServices       = platforms.DiscoverServices
	reservePortFunc        = func(port int) (int, error) { return listenTCPPort("127.0.0.1", port) }
	reservePortOnHostFunc  = listenPortOnHost
	processReservedPortsMu sync.Mutex
	processReservedPorts   = map[int]bool{}
	errCodeMsgKey          = map[string]string{
		"invalid_request": "core.err.invalid_request", "not_found": "core.err.not_found", "conflict": "core.err.conflict",
		"cli_blocked": "core.err.cli_blocked", "internal_error": "core.err.internal_error", "cli_error": "core.err.cli_error",
		"cli_unavailable": "core.err.cli_unavailable", "cli_outdated": "core.err.cli_outdated", "node_offline": "core.err.node_offline",
		"node_platform_unknown": "core.err.node_platform_unknown", "remote_rpc_failed": "core.err.remote_rpc_failed",
	}
)

func Err(code string) *ApiError {
	if code == "output_name_exhausted" {
		return &ApiError{Code: code, Message: l10n.TR("core.err.output_name_exhausted")}
	}
	msg := ""
	if key, ok := errCodeMsgKey[code]; ok {
		msg = l10n.TR(key)
	}
	return &ApiError{Code: code, Message: msg, Limitations: []string{}}
}

func Conflict(reason string) *ApiError {
	e := Err("conflict")
	e.Details = map[string]any{"reason": reason}
	if reason == "output_exists" {
		e.Message = l10n.TR("core.err.output_exists")
	}
	return e
}

func (s *Service) Status() StatusResponse {
	p := builtinCLIProbe()
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.activeUpdateWorkloadsLocked()
	return StatusResponse{Status: "ok", Version: Version, Inferyard: p, ActiveRunTasks: int64(w.ActiveRuns), ActiveDownloads: int64(w.ActiveDownloads)}
}

func (s *Service) Device() DeviceResponse { s.mu.Lock(); defer s.mu.Unlock(); return clone(s.device) }

func SetTestInspectDevice(fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error)) func() {
	prev, prevStubbed := inspectDevice, inspectDeviceStubbed
	inspectDevice, inspectDeviceStubbed = fn, true
	return func() { inspectDevice, inspectDeviceStubbed = prev, prevStubbed }
}

func (s *Service) beginRefreshLocked(flag *bool) (UserSettings, []string, bool, *ApiError) {
	if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
		return UserSettings{}, nil, false, nil
	}
	if *flag {
		return UserSettings{}, nil, false, Conflict("refresh_in_progress")
	}
	u := clone(s.settings)
	roots := s.allModelsRoots(u)
	if len(roots) == 0 {
		return UserSettings{}, nil, false, Conflict("settings_incomplete")
	}
	*flag = true
	s.postSetupWG.Add(1)
	return u, roots, true, nil
}

func runDeviceRefreshWithModels(
	ctx context.Context, roots []string, preScanned []map[string]any,
	fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error),
	onPreliminary func(json.RawMessage),
) (json.RawMessage, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	var hook func(map[string]any)
	if onPreliminary != nil {
		hook = func(details map[string]any) {
			if raw, err := canonicaljson.MarshalCompact(details); err == nil && len(raw) > 0 {
				onPreliminary(raw)
			}
		}
	}
	execRes, err := fn(ctx, platforms.InspectDeviceOptions{ModelsRoots: roots, NoModelsRoots: len(roots) == 0, OnPreliminary: hook, PreScannedModels: preScanned})
	if isContextCancelled(ctx, err) {
		return nil, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return nil, Err("internal_error")
	}
	if execRes.ExitCode != 0 && execRes.ExitCode != 2 {
		return nil, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	if execRes.Status == "" || execRes.Completeness == "" || platforms.ValidateDevicePreflightDetails(execRes.Details) != nil {
		return nil, Err("internal_error")
	}
	raw, err := canonicaljson.MarshalCompact(execRes.Details)
	if err != nil {
		return nil, Err("internal_error")
	}
	return raw, nil
}

func (s *Service) makeDevicePreliminaryHook(gen uint64, capturedAt string, needsPrelim bool) func(json.RawMessage) {
	if !needsPrelim {
		return nil
	}
	return func(prelim json.RawMessage) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if gen != s.deviceGeneration || len(s.device.Snapshot) > 0 {
			return
		}
		s.device.Snapshot, s.device.CapturedAt = prelim, ptr(capturedAt)
		s.Bus.Publish("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": nil})
	}
}

func (s *Service) commitDeviceRefresh(gen uint64, capturedAt string, snapshot json.RawMessage, failure *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gen != s.deviceGeneration {
		return
	}
	s.device.Refreshing, s.device.LastError = false, failure
	if failure == nil {
		s.device.Snapshot, s.device.CapturedAt, s.device.HostMemoryCapturedAt = snapshot, ptr(capturedAt), nil
	}
	s.Bus.Publish("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": failure})
}

func (s *Service) RefreshDevice() *ApiError {
	s.mu.Lock()
	_, roots, ok, apiErr := s.beginRefreshLocked(&s.device.Refreshing)
	if !ok {
		s.mu.Unlock()
		return apiErr
	}
	gen, capturedAt, ctx, fn, needsPrelim := s.deviceGeneration, now(), s.ctx, inspectDevice, len(s.device.Snapshot) == 0
	s.mu.Unlock()
	onPrelim := s.makeDevicePreliminaryHook(gen, capturedAt, needsPrelim)
	go func() {
		defer s.postSetupWG.Done()
		snapshot, failure := runDeviceRefreshWithModels(s.withWorkspaceModelCache(ctx), roots, nil, fn, onPrelim)
		s.commitDeviceRefresh(gen, capturedAt, snapshot, failure)
	}()
	return nil
}

func (s *Service) refreshDeviceAndAssets() {
	if scanAssetsStubbed || inspectDeviceStubbed {
		_ = s.RefreshDevice()
		_ = s.RefreshAssets()
		return
	}
	s.mu.Lock()
	if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
		s.mu.Unlock()
		return
	}
	if s.assets.AssetsRefreshing || s.device.Refreshing {
		s.mu.Unlock()
		_ = s.RefreshAssets()
		_ = s.RefreshDevice()
		return
	}
	roots := s.allModelsRoots(clone(s.settings))
	if len(roots) == 0 {
		s.mu.Unlock()
		return
	}
	s.assets.AssetsRefreshing, s.device.Refreshing = true, true
	s.postSetupWG.Add(1)
	assetsGen, deviceGen, capturedAt, ctx := s.assetsGen, s.deviceGeneration, now(), s.ctx
	scanFn, inspectFn, needsPrelim := scanAssets, inspectDevice, len(s.device.Snapshot) == 0
	s.mu.Unlock()

	onPrelim := s.makeDevicePreliminaryHook(deviceGen, capturedAt, needsPrelim)
	go func() {
		defer s.postSetupWG.Done()
		cachedCtx := s.withWorkspaceModelCache(ctx)
		assetSnap, parsed, ggufModels, assetFailure := runAssetRefreshDetailed(cachedCtx, roots, scanFn)
		s.mu.Lock()
		if assetsGen == s.assetsGen {
			s.assets.AssetsRefreshing = false
			if assetFailure == nil {
				s.assets.Snapshot, s.assets.Parsed, s.assets.CapturedAt, s.assets.AssetsError = assetSnap, parsed, ptr(now()), nil
			} else {
				s.assets.AssetsError = assetFailure
			}
			s.Bus.Publish("assets.updated", map[string]any{"snapshot": s.assets.Snapshot, "captured_at": s.assets.CapturedAt, "error": s.assets.AssetsError})
		}
		s.mu.Unlock()
		var preScanned []map[string]any
		if assetFailure == nil {
			preScanned = ggufModels
		}
		devSnap, devFailure := runDeviceRefreshWithModels(cachedCtx, roots, preScanned, inspectFn, onPrelim)
		s.commitDeviceRefresh(deviceGen, capturedAt, devSnap, devFailure)
	}()
}

// --- Startup, Processes, Binding & Discovery ---

func (s *Service) Startup(candidate string) (Startup, *ApiError) {
	desc, failure := s.DescribeCandidate(s.ctx, candidate)
	if failure != nil {
		return Startup{}, failure
	}
	return startupFromDescription(desc), nil
}

func (s *Service) StartupCached(candidate string) (Startup, *ApiError) { return s.Startup(candidate) }

func startupFromDescription(desc inferyard.CandidateDescription) Startup {
	launch := desc.Launch
	res := Startup{
		Kind: launch.Kind, Family: desc.Family, Adapter: desc.Adapter,
		Local: desc.Definition == "local-engine-description.v2", WorkingDirectory: str(launch.WorkingDirectory),
		Environment: launch.Environment, Endpoint: desc.Endpoint.URL, ModelPath: desc.Assets.Model.Path,
		ModelKind: desc.Assets.Model.Kind, ContextSize: desc.Conditions.ContextSize, Args: []string{},
	}
	if launch.Kind == "direct_process" {
		res.Path, res.Args = launch.Argv[0], launch.Argv[1:]
	}
	res.ServedModel = defaultServedModelForFamily(res.Family, res.ModelPath, res.Args)
	res.WebUIDisabled = slices.ContainsFunc(res.Args, func(a string) bool { return a == "--no-webui" || strings.HasPrefix(a, "--no-webui=") })
	return res
}

func extractServedModelFromArgs(args []string) string {
	var served, configPath string
	for i := 0; i < len(args); i++ {
		key, val, inline := strings.Cut(args[i], "=")
		switch key {
		case "--alias", "-a", "--served-model-name", "--model-id":
			if !inline && i+1 < len(args) {
				i++
				val = args[i]
			}
			if t := strings.TrimSpace(val); t != "" {
				served = t
			}
		case "--config":
			if !inline && i+1 < len(args) {
				i++
				val = args[i]
			}
			if t := strings.TrimSpace(val); t != "" {
				configPath = t
			}
		}
	}
	if served != "" {
		return served
	}
	if configPath != "" {
		if info, err := os.Stat(configPath); err == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
			if raw, err := os.ReadFile(configPath); err == nil {
				var cfg struct {
					ModelName string `json:"model_name"`
				}
				if json.Unmarshal(raw, &cfg) == nil {
					return strings.TrimSpace(cfg.ModelName)
				}
			}
		}
	}
	return ""
}

func (s *Service) Processes(ctx context.Context) ([]ProcessCandidate, *ApiError) {
	result := []ProcessCandidate{}
	if runtime.GOOS == "windows" {
		raw, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Get-Process | Select-Object Id,ProcessName | ConvertTo-Json -Compress").Output()
		var entries []struct {
			ID   int64  `json:"Id"`
			Name string `json:"ProcessName"`
		}
		if err != nil || json.Unmarshal(raw, &entries) != nil {
			return nil, Err("internal_error")
		}
		for _, p := range entries {
			if p.ID > 0 {
				result = append(result, ProcessCandidate{p.ID, p.Name})
			}
		}
		return result, nil
	}
	raw, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, Err("internal_error")
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if pid, err := strconv.ParseInt(fields[0], 10, 64); err == nil && pid > 0 {
				result = append(result, ProcessCandidate{pid, filepath.Base(strings.Join(fields[1:], " "))})
			}
		}
	}
	return result, nil
}

func startupAddress(args []string) (string, int) {
	host, port := "", 0
	for i, arg := range args {
		key, val, inline := strings.Cut(arg, "=")
		if !inline && i+1 < len(args) {
			val = args[i+1]
		}
		if key == "--host" {
			host = val
		} else if key == "--port" {
			port, _ = strconv.Atoi(val)
		}
	}
	return host, port
}

func explicitPortArg(args []string) (port int, explicit, valid bool) {
	for i, arg := range args {
		key, val, inline := strings.Cut(arg, "=")
		if key != "--port" {
			continue
		}
		explicit = true
		if !inline {
			if i+1 >= len(args) {
				return 0, true, false
			}
			val = args[i+1]
		}
		p, err := strconv.Atoi(val)
		if err != nil || p <= 0 || p > 65535 {
			return 0, true, false
		}
		port, valid = p, true
	}
	return port, explicit, valid
}

func validateEngineArgsCredentials(args []string) *ApiError {
	for _, arg := range args {
		option, val, _ := strings.Cut(strings.ToLower(strings.TrimSpace(arg)), "=")
		switch option {
		case "--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token":
			return Err("engine_credentials_forbidden")
		}
		if strings.HasPrefix(option, "sk-") || strings.HasPrefix(val, "sk-") || proctree.HasEmbeddedURLCredentials(arg) {
			return Err("engine_credentials_forbidden")
		}
	}
	return nil
}

func isAllowedBindHost(host string, lanAccess bool) bool {
	if host == "127.0.0.1" || host == "::1" || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return lanAccess && (host == "0.0.0.0" || host == "::")
}

func validateStartup(startup Startup) (string, int, *ApiError) {
	if apiErr := validateEngineArgsCredentials(startup.Args); apiErr != nil {
		return "", 0, apiErr
	}
	host, port := startupAddress(startup.Args)
	if startup.Local {
		if startup.Kind != "direct_process" {
			return "", 0, Err("invalid_request")
		}
		u, err := url.Parse(startup.Endpoint)
		if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !isAllowedBindHost(u.Hostname(), startup.LANAccess) {
			return "", 0, Err("engine_host_not_loopback")
		}
		host = u.Hostname()
		port, _ = strconv.Atoi(u.Port())
		if st, err := os.Stat(startup.WorkingDirectory); !filepath.IsAbs(startup.WorkingDirectory) || err != nil || !st.IsDir() {
			return "", 0, Err("engine_working_directory_invalid")
		}
		for k, v := range startup.Environment {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) || (k == "HOME" && v != os.Getenv("HOME")) {
				return "", 0, Err("engine_environment_invalid")
			}
		}
	}
	if !isAllowedBindHost(host, startup.LANAccess) {
		return "", 0, Err("engine_host_not_loopback")
	}
	for i, arg := range startup.Args {
		if key, val, inline := strings.Cut(arg, "="); key == "--host" {
			if !inline && i+1 < len(startup.Args) {
				val = startup.Args[i+1]
			}
			if !isAllowedBindHost(val, startup.LANAccess) {
				return "", 0, Err("engine_host_not_loopback")
			}
		}
	}
	if port <= 0 || port > 65535 {
		return "", 0, Err("invalid_request")
	}
	if st, err := os.Stat(startup.Path); err != nil || !st.Mode().IsRegular() || !filepath.IsAbs(startup.Path) {
		return "", 0, Err("engine_not_executable")
	}
	if _, err := exec.LookPath(startup.Path); err != nil {
		return "", 0, Err("engine_not_executable")
	}
	return host, port, nil
}

type boundConfigTOML struct {
	Output struct {
		Root string `toml:"root"`
	} `toml:"output"`
	Bundle struct {
		Path string `toml:"path"`
	} `toml:"bundle"`
	Generation struct {
		ReasoningMode string `toml:"reasoning_mode"`
	} `toml:"generation"`
	Endpoint struct {
		ServerPID         int64 `toml:"server_pid"`
		ProcessStartTicks int64 `toml:"process_start_ticks"`
	} `toml:"endpoint"`
}

func BindArgs(candidate, out string, pid int64, endpoint string) ([]string, *ApiError) {
	if candidate == "" || out == "" || pid <= 0 || endpoint == "" {
		return nil, Err("invalid_request")
	}
	return []string{"config", "bind", "--candidate", CandidateFile(candidate), "--pid", strconv.FormatInt(pid, 10), "--endpoint", endpoint, "--out", out}, nil
}

func CandidateFile(candidate string) string {
	if filepath.Ext(candidate) == ".toml" {
		return candidate
	}
	return filepath.Join(candidate, "candidate.toml")
}

func (s *Service) BindingAlive(bound string) (bool, *ApiError) {
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return false, Conflict("settings_incomplete")
	}
	p, err := Resolve(*w, bound)
	if err != nil {
		return false, Err("invalid_request")
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		p = filepath.Join(p, "config.toml")
	}
	if p, err = Resolve(*w, p); err != nil {
		return false, Err("invalid_request")
	}
	var cfg boundConfigTOML
	if _, err := toml.DecodeFile(p, &cfg); err != nil {
		if os.IsNotExist(err) {
			return false, Err("not_found")
		}
		return false, Err("cli_error")
	}
	if cfg.Endpoint.ServerPID <= 0 || cfg.Endpoint.ProcessStartTicks <= 0 {
		return false, Err("cli_error")
	}
	ticks, err := proctree.StartTicks(cfg.Endpoint.ServerPID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, Err("service_identity_unreadable")
	}
	return ticks == cfg.Endpoint.ProcessStartTicks, nil
}

func readConfig(p string) (string, string, string, error) {
	cfgPath, root, bundle, _, _, err := readConfigWithEndpoint(p)
	return cfgPath, root, bundle, err
}

func readConfigWithEndpoint(p string) (string, string, string, int64, int64, error) {
	if !filepath.IsAbs(p) {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	if st, e := os.Stat(p); e == nil && st.IsDir() {
		p = filepath.Join(p, "config.toml")
	}
	p, e := filepath.EvalSymlinks(p)
	if e != nil {
		return "", "", "", 0, 0, e
	}
	var cfg boundConfigTOML
	if _, err := toml.DecodeFile(p, &cfg); err != nil {
		return "", "", "", 0, 0, err
	}
	root, bundle, pid, ticks := cfg.Output.Root, cfg.Bundle.Path, cfg.Endpoint.ServerPID, cfg.Endpoint.ProcessStartTicks
	if pid <= 0 || ticks <= 0 || root == "" || bundle == "" {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(filepath.Dir(p), root)
	}
	if !filepath.IsAbs(bundle) {
		bundle = filepath.Join(filepath.Dir(p), bundle)
	}
	bundleRaw, err := os.ReadFile(bundle)
	var frozen struct {
		ID string `json:"bundle_id"`
	}
	if err != nil || json.Unmarshal(bundleRaw, &frozen) != nil || frozen.ID == "" {
		return "", "", "", 0, 0, cmp.Or(err, os.ErrInvalid)
	}
	bundleName := strings.TrimSuffix(filepath.Base(bundle), ".json")
	if bundleName == "" || bundleName == filepath.Base(bundle) {
		bundleName = inferyard.CanonicalBundleName(frozen.ID)
	}
	return p, root, bundleName, pid, ticks, nil
}

func readConfigReasoning(configPath string) string {
	var cfg boundConfigTOML
	if _, err := toml.DecodeFile(configPath, &cfg); err == nil {
		if parsed, ok := ParseReasoningMode(cfg.Generation.ReasoningMode); ok {
			return parsed
		}
	}
	return ""
}

func readFrozenReasoning(runDir string) string {
	if raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json")); err == nil {
		if gen := obj(payload(raw, "config")["generation"]); gen != nil {
			if parsed, ok := ParseReasoningMode(str(text(gen["reasoning_mode"]))); ok {
				return parsed
			}
		}
	}
	return ""
}

func (s *Service) Discover(ctx context.Context) (inferyard.ServiceDiscovery, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.ServiceDiscovery{}, Err("cancelled")
	}
	execRes, err := discoverServices(ctx)
	if isContextCancelled(ctx, err) {
		return inferyard.ServiceDiscovery{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_error")
	}
	result, err := execRes.TypedResult()
	if err != nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_invalid_response")
	}
	var gwPort int
	s.mu.Lock()
	if gw := s.localGateway; gw != nil && gw.Running() {
		gwPort = portFromEndpoint(normalizeGatewayBaseURL(gw.BaseURL()))
	}
	s.mu.Unlock()
	kept := make([]inferyard.DiscoveredService, 0, len(result.Services))
	for _, svc := range result.Services {
		stem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(svc.ProcessName)), ".exe")
		if stem == "magpie" || strings.HasPrefix(stem, "magpie-") || strings.HasPrefix(stem, "magpie_") || strings.HasPrefix(stem, "magpie ") {
			continue
		}
		if gwPort > 0 {
			svc.Endpoints = slices.DeleteFunc(svc.Endpoints, func(ep inferyard.DiscoveredEndpoint) bool {
				base, ok := normalizeLoopbackHTTPBaseURL(ep.URL, true)
				return ok && portFromEndpoint(base) == gwPort
			})
			if len(svc.Endpoints) == 0 {
				continue
			}
		}
		kept = append(kept, svc)
	}
	result.Services = kept
	if code := map[int]string{2: "cli_blocked", 130: "cancelled", 4: "service_discovery_error"}[execRes.ExitCode]; code != "" {
		e := Err(code)
		e.Limitations = result.Limitations
		return result, e
	}
	return result, nil
}

// --- EventBus, Path Resolution, Cloning & Atomic I/O ---

type Event struct {
	ID   uint64
	Type string
	Data json.RawMessage
}

type EventBus struct {
	mu           sync.Mutex
	next, baseID uint64
	ring         []Event
	wake         map[chan struct{}]struct{}
}

func NewEventBus() *EventBus {
	return &EventBus{next: uint64(time.Now().UnixNano()), wake: map[chan struct{}]struct{}{}}
}

func (b *EventBus) Publish(kind string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	if b.baseID == 0 {
		b.baseID = b.next
	}
	switch kind {
	case "run.progress", "run.resources", "services.memory", "device.memory", "chat.updated", "download.progress":
		for i := len(b.ring) - 1; i >= 0; i-- {
			if b.ring[i].Type == kind {
				b.ring = slices.Delete(b.ring, i, i+1)
				break
			}
		}
	}
	b.ring = append(b.ring, Event{b.next, kind, data})
	if len(b.ring) > ReplayCapacity {
		excess := len(b.ring) - ReplayCapacity
		copy(b.ring, b.ring[excess:])
		clear(b.ring[ReplayCapacity:])
		b.ring = b.ring[:ReplayCapacity]
		b.baseID = b.ring[0].ID
	}
	for ch := range b.wake {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return nil
}

func (b *EventBus) Subscribe() (<-chan struct{}, func(), uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch := make(chan struct{}, 1)
	b.wake[ch] = struct{}{}
	return ch, func() { b.mu.Lock(); delete(b.wake, ch); b.mu.Unlock() }, b.next
}

func (b *EventBus) Since(id uint64) ([]Event, bool, uint64) { return b.since(id, true) }
func (b *EventBus) After(id uint64) ([]Event, bool, uint64) { return b.since(id, false) }

func (b *EventBus) since(id uint64, strict bool) ([]Event, bool, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	minID := b.baseID
	if minID == 0 && len(b.ring) > 0 {
		minID = b.ring[0].ID
	}
	if id > b.next || (minID > 0 && id < minID && (strict || id+1 < minID)) || (len(b.ring) == 0 && id != b.next) {
		return nil, true, b.next
	}
	out := []Event{}
	for _, e := range b.ring {
		if e.ID > id {
			out = append(out, e)
		}
	}
	return out, false, b.next
}

func (b *EventBus) Recent(limit int) ([]Event, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if limit <= 0 || len(b.ring) == 0 {
		return []Event{}, b.next
	}
	start := max(0, len(b.ring)-limit)
	out := make([]Event, len(b.ring)-start)
	copy(out, b.ring[start:])
	return out, b.next
}

func ptr[T any](v T) *T { return &v }
func cloneValPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func uuid() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6], b[8] = (b[6]&15)|64, (b[8]&63)|128
	return hex.EncodeToString(b[:])
}

func clone[T any](v T) T {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v
	}
	return deepCloneValue(rv).Interface().(T)
}

func deepCloneValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.New(v.Type().Elem())
		dst.Elem().Set(deepCloneValue(v.Elem()))
		return dst
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			dst.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return dst
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		dst := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			dst.SetMapIndex(deepCloneValue(it.Key()), deepCloneValue(it.Value()))
		}
		return dst
	case reflect.Struct:
		dst := reflect.New(v.Type()).Elem()
		dst.Set(v)
		for i := range v.NumField() {
			if f := dst.Field(i); f.CanSet() && f.Kind() >= reflect.Array && f.Kind() != reflect.Chan && f.Kind() != reflect.Func && f.Kind() != reflect.String && f.Kind() != reflect.UnsafePointer {
				f.Set(deepCloneValue(v.Field(i)))
			}
		}
		return dst
	case reflect.Array:
		dst := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			dst.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return dst
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		return deepCloneValue(v.Elem())
	}
	return v
}

func writeFileAtomic(dir, destPath string, payload []byte, mode os.FileMode) error {
	return writeFileTempCommit(dir, destPath, payload, mode, false)
}

func writeFileAtomicPath(destPath string, payload []byte, dirMode, fileMode os.FileMode) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	return writeFileTempCommit(dir, destPath, payload, fileMode, false)
}

func writeFileTempCommit(dir, destPath string, payload []byte, mode os.FileMode, exclusive bool) error {
	tmp, err := os.CreateTemp(dir, ".inferyard-atomic-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpPath) }
	if (mode != 0 && tmp.Chmod(mode) != nil) || func() bool { _, e := tmp.Write(payload); return e != nil }() || tmp.Sync() != nil {
		cleanup()
		return cmp.Or(err, os.ErrInvalid)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if exclusive {
		err = os.Link(tmpPath, destPath)
		_ = os.Remove(tmpPath)
		return err
	}
	var renameErr error
	for i := range pick(runtime.GOOS == "windows", 6, 1) {
		if renameErr = os.Rename(tmpPath, destPath); renameErr == nil {
			return nil
		}
		if runtime.GOOS == "windows" && i < 5 {
			time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
		}
	}
	_ = os.Remove(tmpPath)
	return renameErr
}

func Resolve(root, p string) (string, error) {
	if root == "" || p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	root, e := canonical(root)
	if e != nil {
		return "", e
	}
	p, e = canonical(p)
	if e != nil {
		return "", e
	}
	if rel, err := filepath.Rel(root, p); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("outside root")
	}
	return p, nil
}

func canonical(p string) (string, error) {
	p = filepath.Clean(p)
	if resolved, e := filepath.EvalSymlinks(p); e == nil {
		return resolved, nil
	} else if !os.IsNotExist(e) {
		return "", e
	} else if parent := filepath.Dir(p); parent == p {
		return "", e
	} else if r, pe := canonical(parent); pe != nil {
		return "", pe
	} else {
		return filepath.Join(r, filepath.Base(p)), nil
	}
}

// --- Error Redaction & Summarization ---

var (
	oscEscapeRe       = regexp.MustCompile("(?:\x1b\\]|\u009d)[^\x07\x1b\u009c\u009d]*(?:\x07|\x1b\\\\|\u009c)")
	ansiEscapeRe      = regexp.MustCompile("(?:\x1b\\[|\u009b)[0-9;?]*[ -/]*[@-~]")
	pemPrivateKeyRe   = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`)
	envSecretAssignRe = regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:API_KEY|TOKEN|SECRET|PASSWORD)[A-Z0-9_]*)\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"?|'(?:\\[\s\S]|[^'\\])*'?|\S+)`)
	cliBoilerplate    = map[string]bool{
		"preflight blocked; verify configuration, identity and service readiness": true,
		"evidence integrity or storage error":                                     true, "local input/output error; check file accessibility": true,
		"internal tool error": true, "cancelled": true,
	}
	cliSanitizedStringKeys = []string{"failure_stage", "failure_cause", "field", "reason", "detail", "message", "model_type", "required_package", "min_version", "installed_version", "stderr_tail", "cleanup_warning", "artifact", "log_path"}
	cliScalarKeys          = []string{"requested_context_size", "max_context_size", "saved_version", "exit_code", "timed_out"}
)

func stripControlChars(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(ansiEscapeRe.ReplaceAllString(oscEscapeRe.ReplaceAllString(s, ""), ""), "\r\n", "\n"), "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f)) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func redactSensitiveText(s string) string {
	s = envSecretAssignRe.ReplaceAllString(pemPrivateKeyRe.ReplaceAllString(s, "[REDACTED]"), "${1}=[REDACTED]")
	return strings.ReplaceAll(redaction.RedactSensitiveText(s), "***", "[REDACTED]")
}

func truncateUTF8(s string, maxBytes int, tail bool) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	trimHead := func(n int) string {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n]
	}
	if maxBytes <= 3 {
		return pickStr(tail, s[len(s)-maxBytes:], trimHead(maxBytes))
	}
	if tail {
		start := len(s) - (maxBytes - 3)
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return "..." + strings.TrimLeft(s[start:], " \t\n")
	}
	return strings.TrimRight(trimHead(maxBytes-3), " \t\n") + "..."
}

func truncateUTF8Bytes(s string, maxBytes int) string { return truncateUTF8(s, maxBytes, false) }

func sanitizeErrorDetail(raw string) string {
	if cleaned := strings.TrimSpace(stripControlChars(raw)); cleaned != "" {
		return truncateUTF8(strings.TrimSpace(redactSensitiveText(cleaned)), maxErrorDetailBytes, false)
	}
	return ""
}

func extractCleanTailLines(raw string, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	var lines []string
	for line := range strings.SplitSeq(redactSensitiveText(stripControlChars(raw)), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

func summarizeLogTailLines(raw string, maxLines int) []string {
	lines := extractCleanTailLines(raw, maxLines)
	if len(lines) == 0 {
		return nil
	}
	var out []string
	for line := range strings.SplitSeq(truncateUTF8(strings.Join(lines, "\n"), maxErrorDetailBytes, true), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func summarizeLogTail(raw string, maxLines int) string {
	return strings.Join(summarizeLogTailLines(raw, maxLines), "\n")
}

func summarizeStderr(stderr []byte) string { return summarizeStderrFiltered(stderr, false) }

func summarizeStderrFiltered(stderr []byte, stripBoilerplate bool) string {
	var lines []string
	for line := range strings.SplitSeq(redactSensitiveText(stripControlChars(string(stderr))), "\n") {
		if t, lower := strings.TrimSpace(line), strings.ToLower(strings.TrimSpace(line)); t != "" && (!stripBoilerplate || (!cliBoilerplate[lower] && !strings.HasPrefix(lower, "engine check failed: "))) {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return truncateUTF8(lines[0], maxErrorDetailBytes, true)
	}
	joined := strings.Join(lines, "\n")
	if len(lines) > 4 {
		joined = strings.Join([]string{lines[0], lines[1], "...", lines[len(lines)-2], lines[len(lines)-1]}, "\n")
	}
	if len(joined) <= maxErrorDetailBytes {
		return joined
	}
	tailPart := truncateUTF8(lines[len(lines)-1], (maxErrorDetailBytes*3)/5, true)
	return truncateUTF8(lines[0], maxErrorDetailBytes-len(tailPart)-5, false) + "\n...\n" + tailPart
}

func sanitizeCLIDetailsMap(parsed map[string]any) map[string]any {
	if len(parsed) == 0 {
		return nil
	}
	san := map[string]any{}
	for _, k := range cliSanitizedStringKeys {
		if v, ok := parsed[k].(string); ok {
			if clean := sanitizeErrorDetail(v); clean != "" {
				san[k] = clean
			}
		}
	}
	for _, k := range cliScalarKeys {
		switch v := parsed[k].(type) {
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				san[k] = v
			}
		case json.Number:
			if f, err := v.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				san[k] = f
			}
		case int, int64, bool:
			san[k] = v
		case string:
			if clean := sanitizeErrorDetail(v); clean != "" {
				san[k] = clean
			}
		}
	}
	if detail, _ := san["detail"].(string); detail == "" {
		field, _ := san["field"].(string)
		reason, _ := san["reason"].(string)
		msg, _ := san["message"].(string)
		stderrTail, _ := san["stderr_tail"].(string)
		if d := cmp.Or(msg, pickStr(field != "" && reason != "", sanitizeErrorDetail(field+": "+reason), ""), reason, stderrTail); d != "" {
			san["detail"] = d
		}
	}
	delete(san, "message")
	if len(san) == 0 {
		return nil
	}
	return san
}

func populateDirectExecutionErrorWithStderr(e *ApiError, limitations []string, details map[string]any, stderr []byte) {
	if e == nil {
		return
	}
	if limitations != nil {
		e.Limitations = append([]string(nil), limitations...)
	}
	if clean := sanitizeCLIDetailsMap(details); len(clean) > 0 {
		e.Details = clean
	}
	if existing, _ := e.Details["detail"].(string); strings.TrimSpace(existing) == "" && strings.TrimSpace(string(stderr)) != "" {
		if fb := summarizeStderrFiltered(stderr, len(e.Limitations) > 0); fb != "" {
			if e.Details == nil {
				e.Details = map[string]any{}
			}
			e.Details["detail"] = fb
		}
	}
}

func populateDirectExecutionError(e *ApiError, limitations []string, details map[string]any) {
	populateDirectExecutionErrorWithStderr(e, limitations, details, nil)
}

func directExitError(exitCode int, limitations []string, details map[string]any) *ApiError {
	if exitCode == 0 || exitCode == 3 {
		return nil
	}
	e := Err(pickStr(exitCode == inferyard.ExitCancelled, "cancelled", pickStr(exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error")))
	populateDirectExecutionError(e, limitations, details)
	return e
}

func apiErrorWithDetail(code, detail string) *ApiError {
	e := Err(code)
	if cleaned := sanitizeErrorDetail(detail); cleaned != "" {
		e.Details = map[string]any{"detail": cleaned}
	}
	return e
}

// --- Compact Service Cache & Shared Helpers ---

type cachedReport struct {
	size, modTime int64
	report        inferyard.StudioReport
}

type serviceCaches struct {
	mu      sync.Mutex
	reports map[string]cachedReport
}

func (c *serviceCaches) clearAll() {
	c.mu.Lock()
	c.reports = nil
	c.mu.Unlock()
}

func (c *serviceCaches) getReport(key string, size, modTime int64) (inferyard.StudioReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.reports[key]
	if !ok || (size >= 0 && entry.size != size) || entry.modTime != modTime {
		return inferyard.StudioReport{}, false
	}
	return clone(entry.report), true
}

func (c *serviceCaches) putReport(key string, size, modTime int64, report inferyard.StudioReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reports == nil || len(c.reports) >= maxCachedFullReports {
		c.reports = make(map[string]cachedReport, maxCachedFullReports)
	}
	c.reports[key] = cachedReport{size: size, modTime: modTime, report: clone(report)}
}

func (s *Service) evictStudioReportCache(cleanPath string) {
	s.caches.mu.Lock()
	delete(s.caches.reports, reportCacheKey(cleanPath))
	delete(s.caches.reports, filepath.Clean(cleanPath))
	s.caches.mu.Unlock()
}

func (s *Service) evictReportCachePrefix(prefix string) {
	s.caches.mu.Lock()
	for k := range s.caches.reports {
		if k == prefix || strings.HasPrefix(k, prefix) {
			delete(s.caches.reports, k)
		}
	}
	s.caches.mu.Unlock()
}

func runParallelBounded(n, maxWorkers int, fn func(i int)) {
	if n <= 0 {
		return
	}
	workers := min(n, max(1, min(runtime.GOMAXPROCS(0), maxWorkers)))
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if i := int(next.Add(1) - 1); i >= n {
					return
				} else {
					fn(i)
				}
			}
		}()
	}
	wg.Wait()
}

type enginePrepareMeta struct {
	sourceURL, out string
	hasPrismML     bool
}

func readEnginePrepareMetaCached(preparePath string) (enginePrepareMeta, bool) {
	raw, err := os.ReadFile(filepath.Clean(preparePath))
	if err != nil {
		return enginePrepareMeta{}, false
	}
	var doc struct {
		SourceURL string `json:"source_url"`
		Out       string `json:"out"`
	}
	_ = json.Unmarshal(raw, &doc)
	return enginePrepareMeta{sourceURL: doc.SourceURL, out: doc.Out, hasPrismML: strings.Contains(strings.ToLower(string(raw)), "prismml")}, true
}

// --- Workspace Artifact & Remote Report Cleanup (Thin Over internal/cleanup) ---

var workspaceArtifactDirs = []string{"candidates", "bound", "results", "reports", "context-speed-operations", "sweeps"}

func (s *Service) acquireCleanupLock() *ApiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return Err("service_closing")
	}
	if s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 || s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() {
		return Err("run_active")
	}
	s.deletingAssets++
	return nil
}

func (s *Service) CleanWorkspaceArtifacts() (WorkspaceCleanupResult, *ApiError) {
	if apiErr := s.acquireCleanupLock(); apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	defer func() { s.mu.Lock(); s.deletingAssets--; s.mu.Unlock() }()
	lockPath := pickStr(strings.TrimSpace(s.hostStatePath) != "", filepath.Join(filepath.Dir(s.hostStatePath), hostlock.LockFileName), "")
	if cleanup.CheckHostLockIdle(lockPath) != nil {
		return WorkspaceCleanupResult{}, Err("run_active")
	}
	u, paths, ws := s.userSettings(), s.BoundPaths(), s.currentWorkspaceRoot()
	extResults, extReports := strings.TrimSpace(str(s.resultsRoot(u))), strings.TrimSpace(str(s.reportsRoot(u)))
	if ws == "" && extResults == "" && extReports == "" {
		return WorkspaceCleanupResult{}, Err("settings_incomplete")
	}
	wsEngines := workspaceEnginesRoot(u, paths)
	rawProt := append(append(activeModelRoots(u, paths), readOnlyEngineRoots(paths)...), registeredInstallationProtectedPaths(u, paths, wsEngines)...)
	if wsEngines != "" {
		rawProt = append(rawProt, wsEngines)
	}
	var protectedRoots []string
	for _, r := range rawProt {
		if resolved := cleanOrCanonical(r); strings.TrimSpace(r) != "" && filepath.IsAbs(resolved) {
			appendUniqueSamePath(&protectedRoots, resolved)
		}
	}
	overlapsProt := func(canonTarget string) bool {
		return slices.ContainsFunc(protectedRoots, func(root string) bool {
			return sameFileOrPath(canonTarget, root) || pathWithinDirSameFS(root, canonTarget) || pathWithinDirSameFS(canonTarget, root)
		})
	}
	removed, canonWS, wsPresent := []string{}, "", false
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()

	if ws != "" {
		wsPath := filepath.Clean(ws)
		if info, err := os.Lstat(wsPath); err == nil {
			cWS, cErr := canonical(wsPath)
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || cErr != nil || !filepath.IsAbs(cWS) {
				return WorkspaceCleanupResult{}, Err("io_error")
			}
			if !isInitializedWorkspace(wsPath) {
				return WorkspaceCleanupResult{}, Err("settings_incomplete")
			}
			canonWS, wsPresent = cWS, true
			for _, sub := range append(slices.Clone(workspaceArtifactDirs), filepath.Join("logs", "context-speed-tasks")) {
				if p := filepath.Join(wsPath, sub); func() bool { _, e := os.Lstat(p); return e == nil }() {
					if cP, err := canonical(p); err != nil || overlapsProt(cP) {
						return WorkspaceCleanupResult{}, Err("io_error")
					}
				}
			}
			res, err := cleanup.Run(cleanup.Options{Workspace: wsPath, Scope: cleanup.ScopeAll, Yes: true, HostLockPath: lockPath, ProcessStartTicks: s.runtimeProcessStartTicksFn()})
			if err != nil {
				if be, ok := cleanup.IsBlocked(err); ok {
					if code := map[string]string{"run_active": "run_active", "workspace_uninitialized": "settings_incomplete"}[be.Code]; code != "" {
						return WorkspaceCleanupResult{}, Err(code)
					}
				}
				return WorkspaceCleanupResult{}, Err("io_error")
			}
			removed = append(removed, res.Removed...)
		} else if !os.IsNotExist(err) {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
	}

	var seenExt []string
	for _, ext := range []string{extResults, extReports} {
		if ext == "" {
			continue
		}
		dirPath := filepath.Clean(ext)
		st, err := os.Lstat(dirPath)
		if os.IsNotExist(err) || (err == nil && st.Mode()&os.ModeSymlink == 0 && !st.IsDir()) {
			continue
		}
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
		canonDir, cErr := canonical(dirPath)
		if cErr != nil || !filepath.IsAbs(canonDir) || overlapsProt(canonDir) {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
		if (wsPresent && (sameFileOrPath(canonDir, canonWS) || pathWithinDirSameFS(canonWS, canonDir))) || !appendUniqueSamePath(&seenExt, canonDir) {
			continue
		}
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
		for _, entry := range entries {
			child := filepath.Join(dirPath, entry.Name())
			if isSymlinkPath(child) || os.RemoveAll(child) != nil {
				return WorkspaceCleanupResult{}, Err("io_error")
			}
			removed = append(removed, child)
		}
	}

	s.caches.clearAll()
	s.mu.Lock()
	s.history = RunHistoryResponse{}
	beforeRuns := len(s.runs)
	s.runs = slices.DeleteFunc(s.runs, func(r *runEntry) bool { return r == nil || terminal(r.Task.State) })
	removedRuns := beforeRuns - len(s.runs)
	s.mu.Unlock()
	if removedRuns > 0 && s.Bus != nil {
		_ = s.Bus.Publish("run.cleaned", map[string]any{"removed": removedRuns})
	}
	return WorkspaceCleanupResult{Removed: removed}, nil
}

func (s *Service) CleanRemoteReportCache(nodeIDs ...string) (WorkspaceCleanupResult, *ApiError) {
	if len(nodeIDs) > 1 || (len(nodeIDs) == 1 && nodeIDs[0] != "" && !validNodeID(nodeIDs[0])) {
		return WorkspaceCleanupResult{}, Err("invalid_request")
	}
	nodeID := ""
	if len(nodeIDs) == 1 {
		nodeID = nodeIDs[0]
	}
	if apiErr := s.acquireCleanupLock(); apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	defer func() { s.mu.Lock(); s.deletingAssets--; s.mu.Unlock() }()
	root, apiErr := s.remoteReportsRoot()
	if apiErr != nil {
		return WorkspaceCleanupResult{}, apiErr
	}
	target := pickStr(nodeID != "", filepath.Join(root, nodeID), root)
	info, err := os.Lstat(target)
	targetExists := err == nil
	if (err != nil && !os.IsNotExist(err)) || (targetExists && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0 || (nodeID != "" && !isNonSymlinkDir(root)))) {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	if nodeID != "" && !targetExists {
		if rInfo, rErr := os.Lstat(root); (rErr == nil && (!rInfo.IsDir() || rInfo.Mode()&os.ModeSymlink != 0)) || (rErr != nil && !os.IsNotExist(rErr)) {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
	}
	scopeKey, removed, deleted := s.remoteReportsScopeKey(), []string{}, 0
	if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
		q, args := `DELETE FROM remote_reports_cache WHERE scope_key = ?;`, []any{scopeKey}
		if nodeID != "" {
			q, args = `DELETE FROM remote_reports_cache WHERE scope_key = ? AND node_id = ?;`, []any{scopeKey, nodeID}
		}
		delErr := sdb.writeTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, q, args...)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					deleted = int(n)
				}
			}
			return err
		})
		s.evictReportCachePrefix(remoteDBCacheKeyPrefix + scopeKey + "/" + pickStr(nodeID != "", nodeID+"/", ""))
		return delErr
	}); err != nil {
		return WorkspaceCleanupResult{}, Err("io_error")
	}
	if deleted > 0 {
		removed = append(removed, target)
	}
	if targetExists {
		if os.RemoveAll(target) != nil {
			return WorkspaceCleanupResult{}, Err("io_error")
		}
		s.evictReportCachePrefix(filepath.Clean(target))
		if canon, err := canonical(target); err == nil {
			s.evictReportCachePrefix(canon)
		}
		removed = appendUniqueStr(removed, target)
	}
	return WorkspaceCleanupResult{Removed: removed}, nil
}
