package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/cleanup"
	"inferyard/internal/clientconnect"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/embedded"
	"inferyard/internal/extensions"
	"inferyard/internal/fileio"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/toml"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/internal/localnode"
	"inferyard/studio/internal/remote"
	"math"
	"net"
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

var (
	Version, BuildTime, GitCommit = "dev", "", ""
	readBuildInfo                 = debug.ReadBuildInfo
)

const (
	DefaultBenchmarkPort, ReplayCapacity, maxCachedFullReports, maxErrorDetailBytes = 48857, 2048, 6, 512
	ThemeSystem, ThemeLight, ThemeDark                                              = "system", "light", "dark"
	AccentCobalt, AccentIndigo, AccentTeal, AccentTerracotta, AccentMono            = "cobalt", "indigo", "teal", "terracotta", "mono"
	FontSizeSmaller, FontSizeSmall, FontSizeDefault, FontSizeLarge, FontSizeLarger  = "smaller", "small", "default", "large", "larger"
	LanguageSystem, LanguageEn, LanguageZhHans                                      = "system", "en", "zh-Hans"
	ReasoningModeOff, ReasoningModeOn                                               = "off", "on"
	DownloadSourceModelScope, DownloadSourceHuggingFace, HFMirrorEndpoint           = "modelscope", "huggingface", "https://hf-mirror.com"
	NotificationModeAll, NotificationModeErrors, NotificationModeMuted              = "all", "errors_only", "muted"
	ReportEventSourceManual, ReportEventSourceSweep, ReportEventSourceBenchmark     = "manual", "sweep", "benchmark"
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
		var mod bool
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				info.GitCommit = strings.TrimSpace(s.Value)
			case "vcs.modified":
				mod = strings.EqualFold(strings.TrimSpace(s.Value), "true")
			}
		}
		info.Dirty = info.GitCommit != "" && mod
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
func (s *Service) BoundPaths() *BoundPaths { return s.paths.clone() }
func (s *Service) engineSearchRoots(workspace string) []string {
	if s.paths == nil {
		return EngineRoots(workspace)
	}
	var roots []string
	for _, r := range append([]string{s.paths.Engines}, s.paths.ReadOnlyEngines...) {
		if t := strings.TrimSpace(r); t != "" {
			appendUniqueSamePath(&roots, filepath.Clean(t))
		}
	}
	return roots
}
func validEngineSource(source string) bool {
	u, err := url.Parse(source)
	return err == nil && u.Scheme == "https" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && u.Host != "" && isPrintableASCII(source) && !strings.Contains(u.Path, "..")
}
func isEngineArchive(base string) bool {
	return strings.HasSuffix(base, ".tar.gz") || strings.HasSuffix(base, ".tgz") || strings.HasSuffix(base, ".zip")
}
func EngineRoots(workspace string) []string {
	return pick(workspace == "", []string{}, []string{filepath.Join(workspace, "engines")})
}
func IsEngineDownloadKind(kind string) bool {
	return slices.Contains([]string{"engine", "engine_install", "polystrata", ManagedStrataInstallMode, "engine_update"}, kind)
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
	TSNetEnabled        bool              `json:"tsnet_enabled,omitempty"`
	TSNetControlURL     *string           `json:"tsnet_control_url,omitempty"`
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
	TSNetEnabled        bool     `json:"tsnet_enabled"`
	TSNetControlURL     *string  `json:"tsnet_control_url,omitempty"`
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
	SourceUrl  string `json:"source_url"`
	OutName    string `json:"out_name"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
}

func (t DownloadTask) MarshalJSON() ([]byte, error) {
	type task DownloadTask
	show := t.Kind != "engine" || t.DownloadedBytes > 0 || t.BytesPerSecond != nil || (t.TotalBytes != nil && t.ProgressReason == nil) || t.Percent != nil
	return json.Marshal(struct {
		task
		DownloadedBytes *int64   `json:"downloaded_bytes"`
		BytesPerSecond  *float64 `json:"bytes_per_second"`
	}{task(t), pick(show, &t.DownloadedBytes, (*int64)(nil)), pick(show, t.BytesPerSecond, (*float64)(nil))})
}

type Startup struct {
	Path              string                    `json:"path"`
	Args              []string                  `json:"startup_args"`
	Kind              string                    `json:"kind"`
	Family            string                    `json:"family"`
	Adapter           string                    `json:"adapter,omitempty"`
	Local             bool                      `json:"local"`
	WorkingDirectory  string                    `json:"working_directory"`
	Environment       map[string]string         `json:"environment"`
	Endpoint          string                    `json:"endpoint"`
	ModelPath         string                    `json:"model_path,omitempty"`
	ModelKind         string                    `json:"model_kind,omitempty"`
	ContextSize       int64                     `json:"context_size,omitempty"`
	WebUIDisabled     bool                      `json:"webui_disabled,omitempty"`
	EngineName        string                    `json:"engine_name,omitempty"`
	ModelName         string                    `json:"model_name,omitempty"`
	PresetName        string                    `json:"preset_name,omitempty"`
	ServedModel       string                    `json:"served_model,omitempty"`
	ServiceID         string                    `json:"service_id,omitempty"`
	SweepID           string                    `json:"-"`
	RequestedPort     int                       `json:"requested_port,omitempty"`
	LANAccess         bool                      `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64                   `json:"estimated_memory_gb,omitempty"`
	GPULayers         *int                      `json:"gpu_layers,omitempty"`
	Threads           *int                      `json:"threads,omitempty"`
	ExtraArgs         []string                  `json:"extra_args,omitempty"`
	StrataTuning      *tuning.StrataTuneOverlay `json:"strata_tuning,omitempty"`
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
type Options struct {
	Paths                       *BoundPaths
	ProcessStartTicks           func(int64) (int64, error)
	SignalProcess               func(int64, os.Signal) error
	OrphanStopTimeout           time.Duration
	SettingsPath, HostStatePath string
	EngineStartTimeout          time.Duration
	Update                      UpdateOptions
	EngineUpdate                EngineUpdateOptions
	RemoteHub                   remote.Hub
	LocalNode                   *localnode.DialConfig
	SweepNoiseAssessor          func(tuning.NoiseSignals) tuning.NoiseAssessment
}
type preparingService struct {
	estimatedMemoryGB float64
	gpuLayers         *int
}
type Service struct {
	paths                                                                                                                                                                        *BoundPaths
	Bus                                                                                                                                                                          *EventBus
	mu, settingsMu, checkMu, envExecMu, envMu, progressExecMu, exclusivityMu, presetsMu                                                                                          sync.Mutex
	sweepIOMu                                                                                                                                                                    sync.RWMutex
	ctx                                                                                                                                                                          context.Context
	cancel, envCancel, sweepCancel, strataTuneCancel                                                                                                                             context.CancelFunc
	closing, updateApplying, exitNoticesLoaded, checkSupported, envAutoEnabled, sweepUserCancelled, rebuilding, batchDeleteRefreshPending, batchDeletePublishUpdates, execClosed bool
	shutdownErr                                                                                                                                                                  error
	shutdownOnce, envAutoOnce                                                                                                                                                    sync.Once
	shutdownDone, queueDone, envDone, sweepDone, strataTuneDone, wake, checkSem, reportSem                                                                                       chan struct{}
	settings                                                                                                                                                                     UserSettings
	settingsPath, preferredCurrentTarget, localGatewayErr, checkCLI, activeSweep, activeSweepNode, activeStrataTuneID, hostStatePath                                             string
	services                                                                                                                                                                     map[string]*engineEntry
	orphanedServices                                                                                                                                                             map[string]*orphanEngine
	reservedPorts                                                                                                                                                                map[int]bool
	preparingServices                                                                                                                                                            map[string]preparingService
	startingServices                                                                                                                                                             map[string]chan struct{}
	urlEvalJobs                                                                                                                                                                  map[string]URLEvalJob
	exitNotices                                                                                                                                                                  []ServiceExitNotice
	keepServicesOnShutdown                                                                                                                                                       *bool
	engineTimeout, orphanStopTimeout, adoptPollInterval, runtimeMemInterval, checkRetry                                                                                          time.Duration
	identityReader                                                                                                                                                               func(int64) (int64, error)
	processSignal                                                                                                                                                                func(int64, os.Signal) error
	localGateway                                                                                                                                                                 *LocalGateway
	checks                                                                                                                                                                       map[string]engineCheckEntry
	checkInflight                                                                                                                                                                map[string]bool
	checkNames                                                                                                                                                                   []engineCheckTarget
	checkGeneration, envRunID, deviceGeneration, assetsGen, hostMemoryGen                                                                                                        uint64
	hostMemoryBytes                                                                                                                                                              int64
	checkMutSeq                                                                                                                                                                  atomic.Uint64
	envState                                                                                                                                                                     EnvironmentState
	envWaitHook                                                                                                                                                                  func(uint64)
	sweepTarget                                                                                                                                                                  sweepTarget
	strataTuneJob                                                                                                                                                                *StrataAutoTuneJob
	strataTuneHooks                                                                                                                                                              *StrataAutoTuneHooks
	sweepTiebreakHooks                                                                                                                                                           *SweepTiebreakHooks
	noiseAssessor                                                                                                                                                                func(tuning.NoiseSignals) tuning.NoiseAssessment
	device                                                                                                                                                                       DeviceResponse
	assets                                                                                                                                                                       AssetsState
	history                                                                                                                                                                      RunHistoryResponse
	runs                                                                                                                                                                         []*runEntry
	downloads                                                                                                                                                                    []*downloadEntry
	deletingAssets, batchDeleteRefreshDepth                                                                                                                                      int
	execWG, agentBenchPreparing, postSetupWG                                                                                                                                     sync.WaitGroup
	caches                                                                                                                                                                       serviceCaches
	dbs                                                                                                                                                                          serviceDBs
	updater                                                                                                                                                                      *updateManager
	engineUpdater                                                                                                                                                                *engineUpdateManager
	nodes                                                                                                                                                                        *NodeManager
	localOwner                                                                                                                                                                   *localOwnerBridge
	chat                                                                                                                                                                         *chatStore
}

func (s *Service) withLock(fn func())             { s.mu.Lock(); defer s.mu.Unlock(); fn() }
func withMu[T any](mu *sync.Mutex, fn func() T) T { mu.Lock(); defer mu.Unlock(); return fn() }
func unjson[T any](raw []byte) (v T, ok bool)     { return v, json.Unmarshal(raw, &v) == nil }
func (s *Service) pub(kind string, v any) {
	if s != nil && s.Bus != nil { _ = s.Bus.Publish(kind, v) }
}

func New(ctx context.Context, o Options) (*Service, error) {
	if o.Paths != nil {
		o.Paths = o.Paths.clone()
		all := append(append([]string{o.Paths.Workspace, o.Paths.Results, o.Paths.Models, o.Paths.Engines, o.Paths.Settings}, o.Paths.ReadOnlyModels...), o.Paths.ReadOnlyEngines...)
		if strings.TrimSpace(o.Paths.Reports) != "" {
			all = append(all, o.Paths.Reports)
		}
		for _, v := range all {
			if r, err := canonical(v); !filepath.IsAbs(v) || filepath.Clean(v) != v || err != nil || r != v {
				return nil, errors.New("bound paths must be absolute, clean, and canonical")
			}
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
	var settings UserSettings
	if raw, err := os.ReadFile(o.SettingsPath); err == nil {
		if uErr := json.Unmarshal(raw, &settings); uErr != nil {
			backupPath, backupErr := backupCorruptSettings(o.SettingsPath, raw)
			coreLog().Error("studio_settings_load_failed", "path", o.SettingsPath, "error", uErr, "backup_path", backupPath, "backup_error", backupErr)
			settings = UserSettings{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if o.Paths != nil {
		settings.WorkspaceRoot = ptr(o.Paths.Workspace)
	}
	localOwner, err := connectLocalOwner(ctx, o.LocalNode)
	if err != nil {
		return nil, err
	}
	serviceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s := &Service{
		Bus: NewEventBus(), ctx: serviceCtx, cancel: cancel, shutdownDone: make(chan struct{}), queueDone: make(chan struct{}),
		settings: settings, settingsPath: o.SettingsPath, paths: o.Paths, localOwner: localOwner,
		services: map[string]*engineEntry{}, orphanedServices: map[string]*orphanEngine{}, reservedPorts: map[int]bool{},
		preparingServices: map[string]preparingService{}, startingServices: map[string]chan struct{}{},
		engineTimeout: o.EngineStartTimeout, orphanStopTimeout: o.OrphanStopTimeout, identityReader: o.ProcessStartTicks, processSignal: o.SignalProcess,
		checks: map[string]engineCheckEntry{}, checkInflight: map[string]bool{}, checkSupported: true,
		checkSem: make(chan struct{}, min(max(runtime.GOMAXPROCS(0)/2, 4), 8)), checkRetry: time.Minute,
		noiseAssessor: o.SweepNoiseAssessor, hostStatePath: o.HostStatePath,
		history: RunHistoryResponse{ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}},
		wake:    make(chan struct{}, 1), reportSem: make(chan struct{}, 1),
	}
	s.updater, s.engineUpdater = newUpdateManager(s, o.Update), newEngineUpdateManager(s, o.EngineUpdate)
	s.chat = &chatStore{service: s, hasDB: strings.TrimSpace(o.SettingsPath) != "", client: newStreamingHTTPClient()}
	s.reloadExtensions()
	if s.nodes, err = newNodeManager(s, o.RemoteHub); err != nil {
		_ = localOwner.disconnect(ctx, false)
		cancel()
		return nil, err
	}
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
	s.initLocalEngineRuntime()
	return s, nil
}

func (s *Service) goPostSetup(fn func(context.Context)) {
	if s == nil || fn == nil {
		return
	}
	if ctx := withMu(&s.mu, func() context.Context {
		if s.closing || (s.ctx != nil && s.ctx.Err() != nil) {
			return nil
		}
		s.postSetupWG.Add(1)
		return s.ctx
	}); ctx != nil {
		go func() { defer s.postSetupWG.Done(); fn(ctx) }()
	}
}
func (s *Service) beginExec() bool {
	return withMu(&s.mu, func() bool {
		if !s.execClosed {
			s.execWG.Add(1)
		}
		return !s.execClosed
	})
}
func (s *Service) Closing() bool { return s != nil && withMu(&s.mu, func() bool { return s.closing }) }
func (s *Service) SetKeepServicesOnShutdown(keep bool) {
	s.withLock(func() { s.keepServicesOnShutdown = ptr(keep) })
}
func (s *Service) ShutdownWithOptions(ctx context.Context, stop bool) error {
	s.SetKeepServicesOnShutdown(!stop)
	return s.Shutdown(ctx)
}
func (s *Service) Close() error { return s.Shutdown(context.Background()) }
func (s *Service) Shutdown(ctx context.Context) error {
	s.beginShutdown()
	select {
	case <-s.shutdownDone:
		return withMu(&s.mu, func() error { return s.shutdownErr })
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) beginShutdown() {
	s.shutdownOnce.Do(func() {
		var cancelled []*runEntry
		s.withLock(func() {
			s.closing = true
			for _, t := range s.runs {
				if terminal(t.Task.State) {
					continue
				}
				if t.Task.Queued {
					t.Task.State, t.Task.Queued, t.Task.FinishedAt = "cancelled", false, ptr(now())
					cancelled = append(cancelled, t)
				} else {
					t.Task.State = "cancelling"
				}
				s.state(t)
			}
			s.cancel()
		})
		for _, t := range cancelled {
			s.cleanupRunDirs(t)
		}
		s.CancelEnvironmentSetup()
		if s.chat != nil {
			s.chat.close()
		}
		if s.nodes != nil {
			s.nodes.close()
		}
		go s.finishShutdown()
	})
}

func (s *Service) finishShutdown() {
	s.agentBenchPreparing.Wait()
	<-s.queueDone
	for _, c := range []chan struct{}{withMu(&s.mu, func() chan struct{} { return s.sweepDone }), withMu(&s.mu, func() chan struct{} { return s.strataTuneDone }), withMu(&s.envMu, func() chan struct{} { return s.envDone })} {
		if c != nil {
			<-c
		}
	}
	s.postSetupWG.Wait()
	var waitDones []<-chan struct{}
	var keepStandalone bool
	s.withLock(func() {
		s.execClosed, keepStandalone = true, EffectiveKeepServicesOnQuitValue(s.settings)
		if s.keepServicesOnShutdown != nil {
			keepStandalone = *s.keepServicesOnShutdown
		}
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
			waitDones = append(waitDones, e.done)
		}
		for _, o := range s.orphanedServices {
			if o != nil && o.state.State == "stopping" && o.done != nil {
				waitDones = append(waitDones, o.done)
			}
		}
	})
	s.execWG.Wait()
	var discDone chan error
	if s.localOwner != nil {
		discDone = make(chan error, 1)
		go func() {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			discDone <- s.shutdownLocalOwner(c, keepStandalone)
		}()
	}
	for _, ch := range waitDones {
		<-ch
	}
	if discDone != nil {
		if err := <-discDone; err != nil {
			s.withLock(func() { s.shutdownErr = cmp.Or(s.shutdownErr, err) })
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
	s.dbs.ws.close(true)
	s.dbs.studio.close(true)
	close(s.shutdownDone)
}

func (s *Service) admitRunLocked() *ApiError { return s.admitRunForLocked("") }
func (s *Service) localSweepBlocksLocked(sweepID string) bool {
	return (s.activeSweep != "" && s.activeSweepNode == LocalNodeID && sweepID != s.activeSweep) ||
		(s.activeStrataTuneID != "" && sweepID != s.activeStrataTuneID)
}
func (s *Service) sweepBlocksLocked(sweepID string) *ApiError {
	return pick(s.localSweepBlocksLocked(sweepID), Conflict("sweep_active"), (*ApiError)(nil))
}
func (s *Service) admitRunForLocked(sweepID string) *ApiError {
	if err := cmp.Or(s.sweepBlocksLocked(sweepID), s.admitDownloadLocked()); err != nil {
		return err
	}
	switch {
	case slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
		return d != nil && d.Task.Kind == "engine_update" && d.Task.State == "downloading"
	}):
		return engineUpdatingError()
	case slices.ContainsFunc(s.runs, func(t *runEntry) bool { return t.Task.AgentBench != nil && !terminal(t.Task.State) }):
		return Conflict("agent_bench_preparing")
	case (s.primaryEngineLocked() != nil && s.primaryEngineLocked().state.State == "stopping") || (s.primaryOrphanLocked() != nil && s.primaryOrphanLocked().state.State == "stopping"):
		return Err("engine_stopping")
	}
	return nil
}
func (s *Service) admitDownloadLocked() *ApiError {
	return pick(s.closing, Err("service_closing"), pick(s.updateApplying, Conflict("update_applying"), pick(s.deletingAssets > 0, workspaceBusyError(), (*ApiError)(nil))))
}
func (s *Service) runsActiveLocked() bool {
	return slices.ContainsFunc(s.runs, func(t *runEntry) bool { return !terminal(t.Task.State) })
}
func (s *Service) ConfigDir() string { return filepath.Dir(s.settingsPath) }
func terminal(state string) bool     { return state == "done" || state == "failed" || state == "cancelled" }
func (s *Service) userSettings() UserSettings {
	return withMu(&s.mu, func() UserSettings { return clone(s.settings) })
}
func (s *Service) allModelsRoots(u UserSettings) []string { return activeModelRoots(u, s.paths) }

type settingEnumSpec struct {
	def     string
	lower   bool
	allowed []string
	parse   func(string) (string, bool)
	dst     func(*UserSettings) *string
}

var settingEnums = map[string]settingEnumSpec{
	"download_source":   {def: DownloadSourceHuggingFace, lower: true, allowed: []string{DownloadSourceModelScope}, dst: func(u *UserSettings) *string { return &u.DownloadSource }},
	"theme":             {def: ThemeSystem, allowed: []string{ThemeLight, ThemeDark}, dst: func(u *UserSettings) *string { return &u.Theme }},
	"accent":            {def: AccentCobalt, allowed: []string{AccentIndigo, AccentTeal, AccentTerracotta, AccentMono}, dst: func(u *UserSettings) *string { return &u.Accent }},
	"font_size":         {def: FontSizeDefault, allowed: []string{FontSizeSmaller, FontSizeSmall, FontSizeLarge, FontSizeLarger}, dst: func(u *UserSettings) *string { return &u.FontSize }},
	"language":          {def: LanguageSystem, parse: l10n.ParseLanguageSetting, dst: func(u *UserSettings) *string { return &u.Language }},
	"reasoning_mode":    {def: ReasoningModeOn, allowed: []string{ReasoningModeOff}, dst: func(u *UserSettings) *string { return &u.ReasoningMode }},
	"notification_mode": {def: NotificationModeAll, lower: true, allowed: []string{NotificationModeErrors, NotificationModeMuted}, dst: func(u *UserSettings) *string { return &u.NotificationMode }},
}

func (sp settingEnumSpec) parseVal(raw string) (string, bool) {
	if sp.parse != nil {
		return sp.parse(raw)
	}
	v := pickStr(sp.lower, strings.ToLower(strings.TrimSpace(raw)), strings.TrimSpace(raw))
	if v == "" || v == sp.def {
		return sp.def, true
	}
	ok := slices.Contains(sp.allowed, v)
	return pickStr(ok, v, ""), ok
}
func (sp settingEnumSpec) normalize(raw string) string {
	v, ok := sp.parseVal(raw)
	return pickStr(ok, v, sp.def)
}

func NormalizeTheme(mode string) string    { return settingEnums["theme"].normalize(mode) }
func (s *Service) Theme() string           { return NormalizeTheme(s.userSettings().Theme) }
func NormalizeAccent(accent string) string { return settingEnums["accent"].normalize(accent) }
func (s *Service) Accent() string          { return NormalizeAccent(s.userSettings().Accent) }
func NormalizeFontSize(raw string) string  { return settingEnums["font_size"].normalize(raw) }
func (s *Service) FontSize() string        { return NormalizeFontSize(s.userSettings().FontSize) }
func ParseReasoningMode(raw string) (string, bool) {
	return settingEnums["reasoning_mode"].parseVal(raw)
}
func NormalizeReasoningMode(raw string) string { return settingEnums["reasoning_mode"].normalize(raw) }
func (s *Service) ReasoningMode() string {
	return NormalizeReasoningMode(s.userSettings().ReasoningMode)
}
func NormalizeNotificationMode(raw string) string {
	return settingEnums["notification_mode"].normalize(raw)
}
func (s *Service) NotificationMode() string {
	return NormalizeNotificationMode(s.userSettings().NotificationMode)
}
func NormalizeDownloadSource(raw string) string {
	return settingEnums["download_source"].normalize(raw)
}
func (s *Service) DownloadSource() string {
	return NormalizeDownloadSource(s.userSettings().DownloadSource)
}
func NormalizeInstallMirrorSource(raw string) string {
	return pickStr(strings.EqualFold(strings.TrimSpace(raw), DownloadSourceHuggingFace), DownloadSourceHuggingFace, DownloadSourceModelScope)
}
func (s *Service) UseHFMirror() bool {
	u := s.userSettings()
	return u.UseHFMirror == nil || *u.UseHFMirror
}
func (s *Service) HFMirrorSetting() *bool  { return s.userSettings().UseHFMirror }
func NormalizeLanguage(mode string) string { return l10n.NormalizeLanguage(mode) }
func (s *Service) Language() string        { return NormalizeLanguage(s.userSettings().Language) }
func (s *Service) MinimizeToTray() bool    { return s.userSettings().MinimizeToTray }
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
		if t := strings.TrimSpace(item); !isValidAbsCleanPath(t) {
			return nil, Err("invalid_request")
		} else if c, key := filepath.Clean(t), cleanOrCanonical(filepath.Clean(t)); key != primaryKey && !seen[key] {
			seen[key], out = true, append(out, c)
		}
	}
	return pick(len(out) == 0, []string(nil), out), nil
}

func (s *Service) Settings() SettingsResponse {
	u, p := s.userSettings(), builtinCLIProbe()
	effHF, hfSrc := EffectiveHFEndpointInfo(u.UseHFMirror)
	return SettingsResponse{u, EffectiveSettings{
		WorkspaceRoot: workspaceRoot(u), InferyardVersion: p.Version, InferyardStatus: p.Status,
		ResultsRoot: s.resultsRoot(u), ModelsRoot: s.modelsRoot(u), ExtraModelsRoots: slices.Clone(u.ExtraModelsRoots),
		DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: u.DownloadProxy,
		UseHFMirror: u.UseHFMirror == nil || *u.UseHFMirror, EffectiveHFEndpoint: effHF, HFEndpointSource: hfSrc,
		Theme: NormalizeTheme(u.Theme), Accent: NormalizeAccent(u.Accent), FontSize: NormalizeFontSize(u.FontSize),
		Language: NormalizeLanguage(u.Language), ReasoningMode: NormalizeReasoningMode(u.ReasoningMode),
		MinimizeToTray: u.MinimizeToTray, KeepServicesOnQuit: EffectiveKeepServicesOnQuitValue(u),
		NotificationMode: NormalizeNotificationMode(u.NotificationMode), ReportsRoot: s.reportsRoot(u),
		TSNetEnabled: u.TSNetEnabled, TSNetControlURL: u.TSNetControlURL,
	}}
}

func (s *Service) UpdateSettings(patch map[string]json.RawMessage) (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	u := s.userSettings()
	prevWS, prevSrc, prevProxy, prevMirror := str(workspaceRoot(u)), NormalizeDownloadSource(u.DownloadSource), str(u.DownloadProxy), u.UseHFMirror
	prevTSNet, prevTSCtrl := u.TSNetEnabled, str(u.TSNetControlURL)
	apply := func(k string, v json.RawMessage) *ApiError {
		if (k == "workspace_root" || k == "extra_models_roots") && s.paths != nil {
			return Conflict("paths_bound")
		}
		if sp, ok := settingEnums[k]; ok {
			val, ok := unjson[*string](v)
			if !ok {
				return Err("invalid_request")
			}
			if val == nil {
				*sp.dst(&u) = sp.def
				return nil
			}
			if n, ok := sp.parseVal(*val); ok {
				*sp.dst(&u) = n
				return nil
			}
			return Err("invalid_request")
		}
		switch k {
		case "workspace_root":
			if p, ok := unjson[*string](v); ok && p != nil && filepath.IsAbs(*p) && !strings.ContainsRune(*p, 0) {
				u.WorkspaceRoot = p
				return nil
			}
		case "download_proxy":
			if p, ok := unjson[*string](v); ok {
				if p == nil || strings.TrimSpace(*p) == "" {
					u.DownloadProxy = nil
					return nil
				}
				if t := strings.TrimRight(strings.TrimSpace(*p), "/"); ValidateDownloadProxy(t) {
					u.DownloadProxy = &t
					return nil
				}
			}
		case "use_hf_mirror", "keep_services_on_quit", "minimize_to_tray", "tsnet_enabled":
			if b, ok := unjson[*bool](v); ok {
				if k == "use_hf_mirror" {
					u.UseHFMirror = b
				} else if k == "keep_services_on_quit" {
					u.KeepServicesOnQuit = b
				} else if k == "tsnet_enabled" {
					u.TSNetEnabled = b != nil && *b
				} else {
					u.MinimizeToTray = b != nil && *b
				}
				return nil
			}
		case "tsnet_control_url":
			if p, ok := unjson[*string](v); ok {
				if p == nil || strings.TrimSpace(*p) == "" {
					u.TSNetControlURL = nil
					return nil
				}
				if norm, err := remote.NormalizeTSNetControlURL(*p); err == nil {
					u.TSNetControlURL = &norm
					return nil
				}
			}
		case "extra_models_roots":
			if roots, ok := unjson[[]string](v); ok && roots != nil {
				var err *ApiError
				u.ExtraModelsRoots, err = normalizeExtraModelsRoots(s.modelsRoot(u), roots)
				return err
			}
		}
		return Err("invalid_request")
	}
	var applyErr *ApiError
	if v, ok := patch["workspace_root"]; ok {
		applyErr = apply("workspace_root", v)
	}
	for k, v := range patch {
		if applyErr != nil {
			break
		}
		if k != "workspace_root" {
			applyErr = apply(k, v)
		}
	}
	if applyErr != nil {
		s.settingsMu.Unlock()
		return SettingsResponse{}, applyErr
	}
	wsChanged := str(workspaceRoot(u)) != prevWS
	netChanged := NormalizeDownloadSource(u.DownloadSource) != prevSrc || str(u.DownloadProxy) != prevProxy || (u.UseHFMirror == nil) != (prevMirror == nil) || (u.UseHFMirror != nil && *u.UseHFMirror != *prevMirror)
	tsnetChanged := u.TSNetEnabled != prevTSNet || str(u.TSNetControlURL) != prevTSCtrl
	res, apiErr := s.saveSettings(u)
	s.settingsMu.Unlock()
	if apiErr == nil {
		s.onEnvironmentSettingsChanged(wsChanged, netChanged)
		if tsnetChanged {
			s.applyHubTSNetConfig(remote.TSNetConfig{Enabled: u.TSNetEnabled, ControlURL: str(u.TSNetControlURL)})
		}
	}
	return res, apiErr
}

func (s *Service) saveSettings(u UserSettings) (SettingsResponse, *ApiError) {
	if s.paths != nil && str(u.WorkspaceRoot) != s.paths.Workspace {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	var wsChanged, resChanged, modChanged bool
	if _ = s.localOwner.refreshIfChanged(s.ctx); withMu(&s.mu, func() bool {
		wsChanged = str(workspaceRoot(u)) != str(workspaceRoot(s.settings))
		return wsChanged && (len(s.orphanedServices) > 0 || s.localOwnerHasOrphanLocked() || len(s.preparingServices) > 0 || s.runsActiveLocked() || s.hasActiveServicesLocked())
	}) {
		return SettingsResponse{}, Err("workspace_busy")
	}
	dir := filepath.Dir(s.settingsPath)
	data, _ := json.Marshal(u)
	if os.MkdirAll(dir, 0o700) != nil || os.Chmod(dir, 0o700) != nil || writeFileAtomic(dir, s.settingsPath, data, 0) != nil {
		return SettingsResponse{}, Err("internal_error")
	}
	s.withLock(func() {
		resChanged = str(s.resultsRoot(u)) != str(s.resultsRoot(s.settings))
		modChanged = str(s.modelsRoot(u)) != str(s.modelsRoot(s.settings)) || !slices.Equal(u.ExtraModelsRoots, s.settings.ExtraModelsRoots)
		if modChanged {
			s.deviceGeneration++
			s.assetsGen++
			s.device, s.assets = DeviceResponse{}, AssetsState{}
		}
		if wsChanged {
			s.services, s.orphanedServices, s.exitNotices, s.exitNoticesLoaded = map[string]*engineEntry{}, map[string]*orphanEngine{}, nil, false
		}
		s.settings = u
		if resChanged {
			s.rebuilding, s.history = true, RunHistoryResponse{ResultsRoot: s.resultsRoot(u), ScannedAt: now(), Batches: []BatchSummary{}, StandaloneRuns: []RunSummary{}}
		}
	})
	if wsChanged || resChanged {
		s.caches.clearAll()
	}
	if wsChanged {
		s.closeWorkspaceDBMode(false)
		s.detectEngineOwner()
	}
	if resChanged {
		go s.rebuild(u)
	}
	if modChanged && len(s.allModelsRoots(u)) > 0 {
		s.refreshDeviceAndAssets()
	}
	res := s.Settings()
	s.pub("settings.updated", res)
	return res, nil
}

func (s *Service) mutateExtraModelsRoots(dir string, remove bool) (SettingsResponse, *ApiError) {
	t := strings.TrimSpace(dir)
	if (!remove && !isValidAbsCleanPath(t)) || (remove && (t == "" || strings.ContainsRune(t, 0))) {
		return SettingsResponse{}, Err("invalid_request")
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.paths != nil {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	u := s.userSettings()
	if remove {
		kept := slices.DeleteFunc(slices.Clone(u.ExtraModelsRoots), func(r string) bool { return cleanOrCanonical(r) == cleanOrCanonical(t) })
		u.ExtraModelsRoots = pick(len(kept) == 0, []string(nil), kept)
	} else if roots, err := normalizeExtraModelsRoots(s.modelsRoot(u), append(slices.Clone(u.ExtraModelsRoots), t)); err != nil {
		return SettingsResponse{}, err
	} else {
		u.ExtraModelsRoots = roots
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
	v := strings.TrimPrefix(strings.TrimSpace(Version), "v")
	return InferyardProbe{Status: "ok", Version: optStrPtr(pickStr(v == "" || v == "dev", embedded.ToolVersion(), v)), Source: "builtin"}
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
func workspaceSubdir(u UserSettings, p *BoundPaths, sub string) *string {
	if p != nil {
		if ov := strings.TrimSpace(map[string]string{"results": p.Results, "models": p.Models, "reports": p.Reports}[sub]); ov != "" {
			return ptr(filepath.Clean(ov))
		}
		if sub == "reports" && strings.TrimSpace(p.Workspace) != "" {
			return ptr(filepath.Join(filepath.Clean(p.Workspace), sub))
		}
	}
	if u.WorkspaceRoot == nil || strings.TrimSpace(*u.WorkspaceRoot) == "" {
		return nil
	}
	return ptr(filepath.Join(filepath.Clean(*u.WorkspaceRoot), sub))
}
func derivedResultsRoot(u UserSettings, p *BoundPaths) *string {
	return workspaceSubdir(u, p, "results")
}
func derivedModelsRoot(u UserSettings, p *BoundPaths) *string { return workspaceSubdir(u, p, "models") }
func (s *Service) resultsRoot(u UserSettings) *string         { return workspaceSubdir(u, s.paths, "results") }
func (s *Service) modelsRoot(u UserSettings) *string          { return workspaceSubdir(u, s.paths, "models") }
func (s *Service) reportsRoot(u UserSettings) *string         { return workspaceSubdir(u, s.paths, "reports") }

func isInitializedWorkspace(wsPath string) bool {
	if strings.TrimSpace(wsPath) == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(wsPath, "preparation.json"))
	prep, ok := unjson[struct{ Kind string }](raw)
	return err == nil && ok && prep.Kind == "community_init.v1"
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
	w.Initialized = w.Exists && isInitializedWorkspace(*w.Path)
	res, mod := s.resultsRoot(u), s.modelsRoot(u)
	return Readiness{CLI: builtinCLIProbe(), Workspace: w, Results: dirR(res, res != nil), Models: dirR(mod, mod != nil)}
}
func (s *Service) FirstRun() bool { return s.userSettings().WorkspaceRoot == nil }
func (s *Service) Provision() (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	if s.paths == nil {
		u.WorkspaceRoot = workspaceRoot(u)
	}
	resRoot, modRoot := s.resultsRoot(u), s.modelsRoot(u)
	if (s.paths == nil && u.WorkspaceRoot == nil) || resRoot == nil || modRoot == nil {
		return SettingsResponse{}, Err("internal_error")
	}
	for _, p := range uniqueCleanPaths([]string{*resRoot, *modRoot, workspaceEnginesRoot(u, s.paths)}) {
		if os.MkdirAll(p, 0700) != nil {
			return SettingsResponse{}, Err("internal_error")
		}
	}
	res, err := s.saveSettings(u)
	if err == nil {
		s.pub("sync.reset", map[string]string{"reason": "settings_changed"})
	}
	return res, err
}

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
		"engine_oom": "core.engine.err.oom", "engine_start_timeout": "core.engine.err.start_timeout", "insufficient_disk_space": "device.label.insufficient_disk",
	}
)

func Err(code string) *ApiError {
	if code == "output_name_exhausted" {
		return &ApiError{Code: code, Message: l10n.TR("core.err.output_name_exhausted")}
	}
	return &ApiError{Code: code, Message: pickStr(errCodeMsgKey[code] != "", l10n.TR(errCodeMsgKey[code]), ""), Limitations: []string{}}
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
	w := withMu(&s.mu, s.activeUpdateWorkloadsLocked)
	return StatusResponse{Status: "ok", Version: Version, Inferyard: builtinCLIProbe(), ActiveRunTasks: int64(w.ActiveRuns), ActiveDownloads: int64(w.ActiveDownloads)}
}
func (s *Service) Device() DeviceResponse {
	return withMu(&s.mu, func() DeviceResponse { return clone(s.device) })
}
func SetTestInspectDevice(fn func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error)) func() {
	prev, prevStub := inspectDevice, inspectDeviceStubbed
	inspectDevice, inspectDeviceStubbed = fn, true
	return func() { inspectDevice, inspectDeviceStubbed = prev, prevStub }
}
func (s *Service) beginRefreshLocked(flag *bool) (UserSettings, []string, bool, *ApiError) {
	switch {
	case s.closing || (s.ctx != nil && s.ctx.Err() != nil):
		return UserSettings{}, nil, false, nil
	case *flag:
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
func (s *Service) launchDeviceRefresh(withAssets bool) *ApiError {
	s.mu.Lock()
	if withAssets && (s.assets.AssetsRefreshing || s.device.Refreshing) {
		s.mu.Unlock()
		_ = s.RefreshAssets()
		_ = s.RefreshDevice()
		return nil
	}
	_, roots, ok, apiErr := s.beginRefreshLocked(&s.device.Refreshing)
	if !ok {
		s.mu.Unlock()
		return apiErr
	}
	if withAssets {
		s.assets.AssetsRefreshing = true
	}
	assetsGen, devGen, hostMemGen, capturedAt, ctx, scanFn, inspectFn, needsPrelim := s.assetsGen, s.deviceGeneration, s.hostMemoryGen, now(), s.ctx, scanAssets, inspectDevice, len(s.device.Snapshot) == 0
	s.mu.Unlock()
	var onPrelim func(map[string]any)
	if needsPrelim {
		onPrelim = func(d map[string]any) {
			if raw, err := canonicaljson.MarshalCompact(d); err == nil && len(raw) > 0 {
				s.withLock(func() {
					if devGen == s.deviceGeneration && len(s.device.Snapshot) == 0 {
						s.device.Snapshot, s.device.CapturedAt = raw, ptr(capturedAt)
						s.pub("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": nil})
					}
				})
			}
		}
	}
	go func() {
		defer s.postSetupWG.Done()
		cachedCtx := normalizeProgressCtx(s.withWorkspaceModelCache(ctx))
		var preScanned []map[string]any
		if withAssets {
			snap, parsed, gguf, aErr := runAssetRefreshDetailed(cachedCtx, roots, scanFn)
			s.withLock(func() {
				if assetsGen == s.assetsGen {
					s.assets.AssetsRefreshing, s.assets.AssetsError = false, aErr
					if aErr == nil {
						s.assets.Snapshot, s.assets.Parsed, s.assets.CapturedAt = snap, parsed, ptr(now())
					}
					s.pub("assets.updated", map[string]any{"snapshot": s.assets.Snapshot, "captured_at": s.assets.CapturedAt, "error": s.assets.AssetsError})
				}
			})
			if aErr == nil {
				preScanned = gguf
			}
		}
		var devSnap json.RawMessage
		var devErr *ApiError
		if cachedCtx.Err() != nil {
			devErr = Err("cancelled")
		} else if res, err := inspectFn(cachedCtx, platforms.InspectDeviceOptions{ModelsRoots: roots, NoModelsRoots: len(roots) == 0, OnPreliminary: onPrelim, PreScannedModels: preScanned}); isContextCancelled(cachedCtx, err) {
			devErr = Err("cancelled")
		} else if err != nil || res == nil {
			cause := cmp.Or(err, errors.New("nil device check result"))
			coreLog().Error("studio_device_refresh_failed", "error", cause, "roots_count", len(roots))
			devErr = Err("internal_error")
			attachErrorDetail(devErr, cause.Error())
		} else if res.ExitCode != 0 && res.ExitCode != 2 {
			devErr = cmp.Or(directExitError(res.ExitCode, res.Limitations, res.Details), Err("cli_error"))
		} else {
			valErr := platforms.ValidateDevicePreflightDetails(res.Details)
			raw, marshalErr := canonicaljson.MarshalCompact(res.Details)
			if res.Status == "" || res.Completeness == "" || valErr != nil || marshalErr != nil {
				coreLog().Error("studio_device_refresh_invalid",
					"status", res.Status,
					"completeness", res.Completeness,
					"validation_error", valErr,
					"marshal_error", marshalErr,
				)
				devErr = Err("internal_error")
				if cause := cmp.Or(valErr, marshalErr); cause != nil {
					attachErrorDetail(devErr, cause.Error())
				} else {
					attachErrorDetail(devErr, "incomplete device check response")
				}
			} else {
				devSnap = raw
			}
		}
		s.withLock(func() {
			if devGen == s.deviceGeneration {
				s.device.Refreshing, s.device.LastError = false, devErr
				if devErr == nil {
					devSnap, hostAt := mergeDeviceRefreshSnapshot(devSnap, s.hostMemoryGen != hostMemGen, s.hostMemoryBytes, s.device.HostMemoryCapturedAt)
					s.device.Snapshot, s.device.CapturedAt, s.device.HostMemoryCapturedAt = devSnap, ptr(capturedAt), hostAt
				}
				s.pub("device.updated", map[string]any{"snapshot": s.device.Snapshot, "captured_at": s.device.CapturedAt, "error": devErr})
			}
		})
	}()
	return nil
}
func (s *Service) reloadExtensions() {
	if s == nil {
		return
	}
	extDir := ""
	if strings.TrimSpace(os.Getenv(extensions.EnvExtDir)) == "" && strings.TrimSpace(s.settingsPath) != "" {
		extDir = filepath.Join(filepath.Dir(s.settingsPath), "extensions")
	}
	_, _ = extensions.Reload(extDir)
}

func (s *Service) RefreshDevice() *ApiError {
	s.reloadExtensions()
	return s.launchDeviceRefresh(false)
}
func (s *Service) refreshDeviceAndAssets() {
	if scanAssetsStubbed || inspectDeviceStubbed {
		_ = s.RefreshDevice()
		_ = s.RefreshAssets()
		return
	}
	_ = s.launchDeviceRefresh(true)
}

func (s *Service) Startup(candidate string) (Startup, *ApiError) {
	desc, err := s.DescribeCandidate(s.ctx, candidate)
	return pick(err != nil, Startup{}, startupFromDescription(desc)), err
}
func (s *Service) StartupCached(candidate string) (Startup, *ApiError) { return s.Startup(candidate) }
func startupFromDescription(desc inferyard.CandidateDescription) Startup {
	l := desc.Launch
	res := Startup{
		Kind: l.Kind, Family: desc.Family, Adapter: desc.Adapter, Local: desc.Definition == "local-engine-description.v2",
		WorkingDirectory: str(l.WorkingDirectory), Environment: l.Environment, Endpoint: desc.Endpoint.URL,
		ModelPath: desc.Assets.Model.Path, ModelKind: desc.Assets.Model.Kind, ContextSize: desc.Conditions.ContextSize, Args: []string{},
	}
	if l.Kind == "direct_process" && len(l.Argv) > 0 {
		res.Path, res.Args = l.Argv[0], l.Argv[1:]
	}
	res.ServedModel = defaultServedModelForFamily(res.Family, res.ModelPath, res.Args)
	res.WebUIDisabled = slices.ContainsFunc(res.Args, func(a string) bool { return a == "--no-webui" || strings.HasPrefix(a, "--no-webui=") })
	return res
}
func scanArgFlags(args []string, fn func(key, val string, hasVal bool)) {
	for i := 0; i < len(args); i++ {
		k, v, inline := strings.Cut(args[i], "=")
		ok := inline || i+1 < len(args)
		if !inline && ok {
			v = args[i+1]
		}
		fn(k, v, ok)
	}
}
func extractServedModelFromArgs(args []string) string {
	var served, cfgPath string
	scanArgFlags(args, func(k, v string, ok bool) {
		if ok && slices.Contains([]string{"--alias", "-a", "--served-model-name", "--model-id"}, k) {
			served = cmp.Or(strings.TrimSpace(v), served)
		} else if ok && k == "--config" {
			cfgPath = cmp.Or(strings.TrimSpace(v), cfgPath)
		}
	})
	if served != "" {
		return served
	}
	if raw, ok := readRegularBoundedFile(cfgPath, maxInstallationBytes); ok {
		if cfg, ok := unjson[struct {
			ModelName string `json:"model_name"`
		}](raw); ok {
			return strings.TrimSpace(cfg.ModelName)
		}
	}
	return ""
}
func (s *Service) Processes(ctx context.Context) ([]ProcessCandidate, *ApiError) {
	result := []ProcessCandidate{}
	if runtime.GOOS == "windows" {
		raw, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Get-Process | Select-Object Id,ProcessName | ConvertTo-Json -Compress").Output()
		entries, ok := unjson[[]struct {
			ID   int64  `json:"Id"`
			Name string `json:"ProcessName"`
		}](raw)
		if err != nil || !ok {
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
		if f := strings.Fields(line); len(f) >= 2 {
			if pid, err := strconv.ParseInt(f[0], 10, 64); err == nil && pid > 0 {
				result = append(result, ProcessCandidate{pid, filepath.Base(strings.Join(f[1:], " "))})
			}
		}
	}
	return result, nil
}
func startupAddress(args []string) (host string, port int) {
	scanArgFlags(args, func(k, v string, ok bool) {
		if ok && k == "--host" {
			host = v
		} else if ok && k == "--port" {
			port, _ = strconv.Atoi(v)
		}
	})
	return host, port
}
func explicitPortArg(args []string) (port int, explicit, valid bool) {
	scanArgFlags(args, func(k, v string, ok bool) {
		if k == "--port" {
			explicit, port, valid = true, 0, false
			if p, err := strconv.Atoi(v); ok && err == nil && p > 0 && p <= 65535 {
				port, valid = p, true
			}
		}
	})
	return port, explicit, valid
}
func validateEngineArgsCredentials(args []string) *ApiError {
	for _, arg := range args {
		opt, val, _ := strings.Cut(strings.ToLower(strings.TrimSpace(arg)), "=")
		if slices.Contains([]string{"--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token"}, opt) || strings.HasPrefix(opt, "sk-") || strings.HasPrefix(val, "sk-") || proctree.HasEmbeddedURLCredentials(arg) {
			return Err("engine_credentials_forbidden")
		}
	}
	return nil
}
func isAllowedBindHost(host string, lan bool) bool {
	ip := net.ParseIP(host)
	return host == "127.0.0.1" || host == "::1" || host == "localhost" || (ip != nil && ip.IsLoopback()) || (lan && (host == "0.0.0.0" || host == "::"))
}
func validateStartup(st Startup) (string, int, *ApiError) {
	if err := validateEngineArgsCredentials(st.Args); err != nil {
		return "", 0, err
	}
	host, port := startupAddress(st.Args)
	if st.Local {
		u, err := url.Parse(st.Endpoint)
		fi, statErr := os.Stat(st.WorkingDirectory)
		switch {
		case st.Kind != "direct_process":
			return "", 0, Err("invalid_request")
		case err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !isAllowedBindHost(u.Hostname(), st.LANAccess):
			return "", 0, Err("engine_host_not_loopback")
		case !filepath.IsAbs(st.WorkingDirectory) || statErr != nil || !fi.IsDir():
			return "", 0, Err("engine_working_directory_invalid")
		}
		host, port = u.Hostname(), func() int { p, _ := strconv.Atoi(u.Port()); return p }()
		for k, v := range st.Environment {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) || (k == "HOME" && v != os.Getenv("HOME")) {
				return "", 0, Err("engine_environment_invalid")
			}
		}
	}
	badHost := !isAllowedBindHost(host, st.LANAccess)
	scanArgFlags(st.Args, func(k, v string, ok bool) {
		badHost = badHost || (k == "--host" && (!ok || !isAllowedBindHost(v, st.LANAccess)))
	})
	switch {
	case badHost:
		return "", 0, Err("engine_host_not_loopback")
	case port <= 0 || port > 65535:
		return "", 0, Err("invalid_request")
	case !filepath.IsAbs(st.Path) || !fileio.IsRegularFile(st.Path):
		return "", 0, Err("engine_not_executable")
	}
	if _, err := exec.LookPath(st.Path); err != nil {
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
func CandidateFile(c string) string {
	return pickStr(filepath.Ext(c) == ".toml", c, filepath.Join(c, "candidate.toml"))
}

func (s *Service) BindingAlive(bound string) (bool, *ApiError) {
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return false, Conflict("settings_incomplete")
	}
	p, err := Resolve(*w, bound)
	if err == nil && fileio.IsDir(p) {
		p, err = Resolve(*w, filepath.Join(p, "config.toml"))
	}
	var cfg boundConfigTOML
	switch {
	case err != nil:
		return false, Err("invalid_request")
	case func() bool { _, err = toml.DecodeFile(p, &cfg); return err != nil }():
		return false, Err(pickStr(os.IsNotExist(err), "not_found", "cli_error"))
	case cfg.Endpoint.ServerPID <= 0 || cfg.Endpoint.ProcessStartTicks <= 0:
		return false, Err("cli_error")
	}
	ticks, err := proctree.StartTicks(cfg.Endpoint.ServerPID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return ticks == cfg.Endpoint.ProcessStartTicks, pick(err != nil, Err("service_identity_unreadable"), (*ApiError)(nil))
}
func readConfig(p string) (string, string, string, error) {
	c, r, b, _, _, err := readConfigWithEndpoint(p)
	return c, r, b, err
}
func readConfigWithEndpoint(p string) (string, string, string, int64, int64, error) {
	if !filepath.IsAbs(p) {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	if fileio.IsDir(p) {
		p = filepath.Join(p, "config.toml")
	}
	var cfg boundConfigTOML
	var err error
	if p, err = filepath.EvalSymlinks(p); err != nil {
		return "", "", "", 0, 0, err
	}
	if _, err = toml.DecodeFile(p, &cfg); err != nil {
		return "", "", "", 0, 0, err
	}
	root, bundle, pid, ticks := cfg.Output.Root, cfg.Bundle.Path, cfg.Endpoint.ServerPID, cfg.Endpoint.ProcessStartTicks
	if pid <= 0 || ticks <= 0 || root == "" || bundle == "" {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	absOrRel := func(v string) string { return pickStr(filepath.IsAbs(v), v, filepath.Join(filepath.Dir(p), v)) }
	root, bundle = absOrRel(root), absOrRel(bundle)
	raw, err := os.ReadFile(bundle)
	frozen, ok := unjson[struct {
		ID string `json:"bundle_id"`
	}](raw)
	if err != nil || !ok || frozen.ID == "" {
		return "", "", "", 0, 0, cmp.Or(err, os.ErrInvalid)
	}
	name := strings.TrimSuffix(filepath.Base(bundle), ".json")
	return p, root, pickStr(name == "" || name == filepath.Base(bundle), inferyard.CanonicalBundleName(frozen.ID), name), pid, ticks, nil
}
func readConfigReasoning(configPath string) string {
	var cfg boundConfigTOML
	if _, err := toml.DecodeFile(configPath, &cfg); err == nil {
		if m, ok := ParseReasoningMode(cfg.Generation.ReasoningMode); ok {
			return m
		}
	}
	return ""
}
func readFrozenReasoning(runDir string) string {
	if raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json")); err == nil {
		if m, ok := ParseReasoningMode(str(text(obj(payload(raw, "config")["generation"])["reasoning_mode"]))); ok {
			return m
		}
	}
	return ""
}

func (s *Service) Discover(ctx context.Context) (inferyard.ServiceDiscovery, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.ServiceDiscovery{}, Err("cancelled")
	}
	execRes, err := discoverServices(ctx)
	if isContextCancelled(ctx, err) || err != nil || execRes == nil {
		return inferyard.ServiceDiscovery{}, Err(pickStr(isContextCancelled(ctx, err), "cancelled", "service_discovery_error"))
	}
	result, err := execRes.TypedResult()
	if err != nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_invalid_response")
	}
	gwPort := withMu(&s.mu, func() int {
		if s.localGateway != nil && s.localGateway.Running() {
			return portFromEndpoint(normalizeGatewayBaseURL(s.localGateway.BaseURL()))
		}
		return 0
	})
	result.Services = slices.DeleteFunc(result.Services, func(svc inferyard.DiscoveredService) bool {
		if clientconnect.IsExcludedProcess(svc.ProcessName, "") {
			return true
		}
		if gwPort > 0 {
			svc.Endpoints = slices.DeleteFunc(svc.Endpoints, func(ep inferyard.DiscoveredEndpoint) bool {
				base, ok := normalizeGatewayURL(ep.URL, true, true)
				return ok && portFromEndpoint(base) == gwPort
			})
			return len(svc.Endpoints) == 0
		}
		return false
	})
	if code := map[int]string{2: "cli_blocked", 130: "cancelled", 4: "service_discovery_error"}[execRes.ExitCode]; code != "" {
		e := Err(code)
		e.Limitations = result.Limitations
		return result, e
	}
	return result, nil
}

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
	b.baseID = cmp.Or(b.baseID, b.next)
	if slices.Contains([]string{"run.progress", "run.resources", "services.memory", "device.memory", "chat.updated", "download.progress"}, kind) {
		for i := len(b.ring) - 1; i >= 0; i-- {
			if b.ring[i].Type == kind {
				b.ring = slices.Delete(b.ring, i, i+1)
				break
			}
		}
	}
	b.ring = append(b.ring, Event{b.next, kind, data})
	if len(b.ring) > ReplayCapacity {
		copy(b.ring, b.ring[len(b.ring)-ReplayCapacity:])
		clear(b.ring[ReplayCapacity:])
		b.ring, b.baseID = b.ring[:ReplayCapacity], b.ring[0].ID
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
func (b *EventBus) After(id uint64) ([]Event, bool, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	minID := b.baseID
	if minID == 0 && len(b.ring) > 0 {
		minID = b.ring[0].ID
	}
	if id > b.next || (minID > 0 && id+1 < minID) || (len(b.ring) == 0 && id != b.next) {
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
	return slices.Clone(b.ring[max(0, len(b.ring)-limit):]), b.next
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
	if rv := reflect.ValueOf(v); rv.IsValid() {
		return deepCloneValue(rv).Interface().(T)
	}
	return v
}
func deepCloneValue(v reflect.Value) reflect.Value {
	switch k := v.Kind(); k {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		if k == reflect.Pointer {
			d := reflect.New(v.Type().Elem())
			d.Elem().Set(deepCloneValue(v.Elem()))
			return d
		}
		if k == reflect.Map {
			d := reflect.MakeMapWithSize(v.Type(), v.Len())
			for it := v.MapRange(); it.Next(); {
				d.SetMapIndex(deepCloneValue(it.Key()), deepCloneValue(it.Value()))
			}
			return d
		}
		d := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			d.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return d
	case reflect.Array:
		d := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			d.Index(i).Set(deepCloneValue(v.Index(i)))
		}
		return d
	case reflect.Struct:
		d := reflect.New(v.Type()).Elem()
		d.Set(v)
		for i := range v.NumField() {
			if f := d.Field(i); f.CanSet() && f.Kind() >= reflect.Array && f.Kind() != reflect.Chan && f.Kind() != reflect.Func && f.Kind() != reflect.String && f.Kind() != reflect.UnsafePointer {
				f.Set(deepCloneValue(v.Field(i)))
			}
		}
		return d
	case reflect.Interface:
		if !v.IsNil() {
			return deepCloneValue(v.Elem())
		}
	}
	return v
}

func writeFileAtomicPath(destPath string, payload []byte, dirMode, fileMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(destPath), dirMode); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Dir(destPath), destPath, payload, fileMode)
}
func writeFileAtomic(dir, destPath string, payload []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(dir, ".inferyard-atomic-*.tmp")
	if err != nil {
		return fmt.Errorf("atomic write create_temp %s: %w", destPath, err)
	}
	tmpPath := tmp.Name()
	fail := func(op string, opErr error, closeFirst bool) error {
		if closeFirst {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic write %s %s: %w", op, destPath, opErr)
	}
	if mode != 0 {
		if err = tmp.Chmod(mode); err != nil {
			return fail("chmod", err, true)
		}
	}
	if _, err = tmp.Write(payload); err != nil {
		return fail("write", err, true)
	}
	if err = tmp.Sync(); err != nil {
		return fail("sync", err, true)
	}
	if err = tmp.Close(); err != nil {
		return fail("close", err, false)
	}
	for i := range pick(runtime.GOOS == "windows", 6, 1) {
		if err = os.Rename(tmpPath, destPath); err == nil {
			return nil
		}
		if runtime.GOOS == "windows" && i < 5 {
			time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
		}
	}
	_ = os.Remove(tmpPath)
	return fmt.Errorf("atomic write rename %s: %w", destPath, err)
}
func Resolve(root, p string) (string, error) {
	if root == "" || p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("invalid path")
	}
	r, e := canonical(root)
	if e != nil {
		return "", e
	}
	if p, e = canonical(pickStr(filepath.IsAbs(p), p, filepath.Join(root, p))); e != nil || !fileio.IsWithinRoot(p, r) {
		return "", cmp.Or(e, errors.New("outside root"))
	}
	return p, nil
}
func canonical(p string) (string, error) {
	p = filepath.Clean(p)
	if resolved, e := filepath.EvalSymlinks(p); e == nil {
		return resolved, nil
	} else if !os.IsNotExist(e) || filepath.Dir(p) == p {
		return "", e
	} else if r, pe := canonical(filepath.Dir(p)); pe != nil {
		return "", pe
	} else {
		return filepath.Join(r, filepath.Base(p)), nil
	}
}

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

func cleanRedactedText(s string) string {
	s = strings.Map(func(r rune) rune {
		return pick(r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f)), r, -1)
	},
		strings.ReplaceAll(strings.ReplaceAll(ansiEscapeRe.ReplaceAllString(oscEscapeRe.ReplaceAllString(s, ""), ""), "\r\n", "\n"), "\r", "\n"))
	s = envSecretAssignRe.ReplaceAllString(pemPrivateKeyRe.ReplaceAllString(s, "[REDACTED]"), "${1}=[REDACTED]")
	return strings.ReplaceAll(redaction.RedactSensitiveText(s), "***", "[REDACTED]")
}
func truncateUTF8(s string, maxBytes int, tail bool) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if tail {
		if maxBytes <= 3 {
			return s[len(s)-maxBytes:]
		}
		i := len(s) - (maxBytes - 3)
		for i < len(s) && !utf8.RuneStart(s[i]) {
			i++
		}
		return "..." + strings.TrimLeft(s[i:], " \t\n")
	}
	n := pick(maxBytes <= 3, maxBytes, maxBytes-3)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return pickStr(maxBytes <= 3, s[:n], strings.TrimRight(s[:n], " \t\n")+"...")
}
func truncateUTF8Bytes(s string, maxBytes int) string { return truncateUTF8(s, maxBytes, false) }
func sanitizeErrorDetail(raw string) string {
	return truncateUTF8(strings.TrimSpace(cleanRedactedText(raw)), maxErrorDetailBytes, false)
}
func extractCleanTailLines(raw string, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	var lines []string
	for line := range strings.SplitSeq(cleanRedactedText(raw), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines = append(lines, t)
		}
	}
	return lines[max(0, len(lines)-maxLines):]
}
func summarizeLogTail(raw string, maxLines int) string {
	return strings.Join(summarizeLogTailLines(raw, maxLines), "\n")
}
func summarizeStderr(stderr []byte) string { return summarizeStderrFiltered(stderr, false) }
func summarizeStderrFiltered(stderr []byte, strip bool) string {
	var lines []string
	for line := range strings.SplitSeq(cleanRedactedText(string(stderr)), "\n") {
		if t, l := strings.TrimSpace(line), strings.ToLower(strings.TrimSpace(line)); t != "" && (!strip || (!cliBoilerplate[l] && !strings.HasPrefix(l, "engine check failed: "))) {
			lines = append(lines, t)
		}
	}
	if len(lines) <= 1 {
		return pickStr(len(lines) == 1, truncateUTF8(cmp.Or(lines...), maxErrorDetailBytes, true), "")
	}
	joined := strings.Join(pick(len(lines) > 4, []string{lines[0], lines[1], "...", lines[len(lines)-2], lines[len(lines)-1]}, lines), "\n")
	if len(joined) <= maxErrorDetailBytes {
		return joined
	}
	tp := truncateUTF8(lines[len(lines)-1], (maxErrorDetailBytes*3)/5, true)
	return truncateUTF8(lines[0], maxErrorDetailBytes-len(tp)-5, false) + "\n...\n" + tp
}

func populateDirectExecutionErrorWithStderr(e *ApiError, limitations []string, details map[string]any, stderr []byte) {
	if e == nil {
		return
	}
	if limitations != nil {
		e.Limitations = slices.Clone(limitations)
	}
	if len(details) > 0 {
		san := map[string]any{}
		for _, k := range cliSanitizedStringKeys {
			if c := sanitizeErrorDetail(mapString(details, k)); c != "" {
				san[k] = c
			}
		}
		for _, k := range cliScalarKeys {
			switch v := details[k].(type) {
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
				if c := sanitizeErrorDetail(v); c != "" {
					san[k] = c
				}
			}
		}
		if mapString(san, "detail") == "" {
			f, r := mapString(san, "field"), mapString(san, "reason")
			if d := cmp.Or(mapString(san, "message"), pickStr(f != "" && r != "", sanitizeErrorDetail(f+": "+r), ""), r, mapString(san, "stderr_tail")); d != "" {
				san["detail"] = d
			}
		}
		delete(san, "message")
		if len(san) > 0 {
			e.Details = san
		}
	}
	if strings.TrimSpace(mapString(e.Details, "detail")) == "" && strings.TrimSpace(string(stderr)) != "" {
		if fb := summarizeStderrFiltered(stderr, len(e.Limitations) > 0); fb != "" {
			mapPut(&e.Details, "detail", any(fb))
		}
	}
	preserveModelSecurityError(e, limitations, details)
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
	if c := sanitizeErrorDetail(detail); c != "" {
		e.Details = map[string]any{"detail": c}
	}
	return e
}

type cachedReport struct {
	size, modTime int64
	report        inferyard.StudioReport
}
type serviceCaches struct {
	mu      sync.Mutex
	reports map[string]cachedReport
}

func (c *serviceCaches) clearAll() { c.mu.Lock(); c.reports = nil; c.mu.Unlock() }
func (c *serviceCaches) getReport(key string, size, modTime int64) (inferyard.StudioReport, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.reports[key]; ok && (size < 0 || e.size == size) && e.modTime == modTime {
		return clone(e.report), true
	}
	return inferyard.StudioReport{}, false
}
func (c *serviceCaches) putReport(key string, size, modTime int64, report inferyard.StudioReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reports == nil || len(c.reports) >= maxCachedFullReports {
		c.reports = make(map[string]cachedReport, maxCachedFullReports)
	}
	c.reports[key] = cachedReport{size, modTime, clone(report)}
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
	workers := min(n, max(1, min(runtime.GOMAXPROCS(0), maxWorkers)))
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < n; i = int(next.Add(1) - 1) {
				fn(i)
			}
		})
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
	doc, _ := unjson[struct {
		SourceURL string `json:"source_url"`
		Out       string `json:"out"`
	}](raw)
	return enginePrepareMeta{doc.SourceURL, doc.Out, strings.Contains(strings.ToLower(string(raw)), "prismml")}, true
}

var workspaceArtifactDirs = []string{"candidates", "bound", "results", "reports", "agent-bench-operations", "sweeps"}

func (s *Service) withCleanupLock(fn func() ([]string, *ApiError)) (WorkspaceCleanupResult, *ApiError) {
	_ = s.localOwner.refreshIfChanged(s.ctx)
	if err := withMu(&s.mu, func() *ApiError {
		if s.closing {
			return Err("service_closing")
		} else if len(s.orphanedServices) > 0 || s.localOwnerHasOrphanLocked() || len(s.preparingServices) > 0 || s.deletingAssets > 0 || s.activeSweep != "" || s.runsActiveLocked() {
			return Err("run_active")
		}
		s.deletingAssets++
		return nil
	}); err != nil {
		return WorkspaceCleanupResult{}, err
	}
	defer s.withLock(func() { s.deletingAssets-- })
	removed, err := fn()
	return pick(err != nil, WorkspaceCleanupResult{}, WorkspaceCleanupResult{Removed: removed}), err
}
func statCleanDir(p string) (bool, *ApiError) {
	st, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	ok := err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0
	return ok, pick(!ok, Err("io_error"), (*ApiError)(nil))
}

func (s *Service) CleanWorkspaceArtifacts() (WorkspaceCleanupResult, *ApiError) {
	return s.withCleanupLock(func() ([]string, *ApiError) {
		lockPath := pickStr(strings.TrimSpace(s.hostStatePath) != "", filepath.Join(filepath.Dir(s.hostStatePath), hostlock.LockFileName), "")
		if cleanup.CheckHostLockIdle(lockPath) != nil {
			return nil, Err("run_active")
		}
		u, paths, ws := s.userSettings(), s.BoundPaths(), s.currentWorkspaceRoot()
		extResults, extReports := strings.TrimSpace(str(s.resultsRoot(u))), strings.TrimSpace(str(s.reportsRoot(u)))
		if ws == "" && extResults == "" && extReports == "" {
			return nil, Err("settings_incomplete")
		}
		wsEngines := workspaceEnginesRoot(u, paths)
		var protected []string
		for _, r := range append(append(append(activeModelRoots(u, paths), readOnlyEngineRoots(paths)...), registeredInstallationProtectedPaths(u, paths, wsEngines)...), wsEngines) {
			if res := cleanOrCanonical(r); strings.TrimSpace(r) != "" && filepath.IsAbs(res) {
				appendUniqueSamePath(&protected, res)
			}
		}
		overlapsProt := func(c string) bool {
			return slices.ContainsFunc(protected, func(r string) bool {
				return sameFileOrPath(c, r) || pathWithinDirSameFS(r, c) || pathWithinDirSameFS(c, r)
			})
		}
		removed, canonWS, wsPresent := []string{}, "", false
		s.sweepIOMu.Lock()
		defer s.sweepIOMu.Unlock()
		if ws != "" {
			wsPath := filepath.Clean(ws)
			if exists, serr := statCleanDir(wsPath); serr != nil {
				return nil, serr
			} else if exists {
				cWS, cErr := canonical(wsPath)
				if cErr != nil || !filepath.IsAbs(cWS) || !isInitializedWorkspace(wsPath) {
					return nil, Err(pickStr(cErr != nil || !filepath.IsAbs(cWS), "io_error", "settings_incomplete"))
				}
				canonWS, wsPresent = cWS, true
				for _, sub := range append(slices.Clone(workspaceArtifactDirs), filepath.Join("logs", "agent-bench-tasks")) {
					if p := filepath.Join(wsPath, sub); fileio.ExistsLstat(p) {
						if cP, err := canonical(p); err != nil || overlapsProt(cP) {
							return nil, Err("io_error")
						}
					}
				}
				res, err := cleanup.Run(cleanup.Options{Workspace: wsPath, Scope: cleanup.ScopeAll, Yes: true, HostLockPath: lockPath, ProcessStartTicks: s.runtimeStartTicksFn()})
				if err != nil {
					if be, ok := cleanup.IsBlocked(err); ok {
						if code := map[string]string{"run_active": "run_active", "workspace_uninitialized": "settings_incomplete", "host_state_dirty": "host_lock_dirty"}[be.Code]; code != "" {
							return nil, Err(code)
						}
					}
					return nil, Err("io_error")
				}
				removed = append(removed, res.Removed...)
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
			cDir, cErr := canonical(dirPath)
			if err != nil || st.Mode()&os.ModeSymlink != 0 || cErr != nil || !filepath.IsAbs(cDir) || overlapsProt(cDir) {
				return nil, Err("io_error")
			}
			if (wsPresent && (sameFileOrPath(cDir, canonWS) || pathWithinDirSameFS(canonWS, cDir))) || !appendUniqueSamePath(&seenExt, cDir) {
				continue
			}
			entries, err := os.ReadDir(dirPath)
			if err != nil {
				return nil, Err("io_error")
			}
			for _, ent := range entries {
				if child := filepath.Join(dirPath, ent.Name()); isSymlinkPath(child) || os.RemoveAll(child) != nil {
					return nil, Err("io_error")
				} else {
					removed = append(removed, child)
				}
			}
		}
		s.caches.clearAll()
		if n := withMu(&s.mu, func() int {
			s.history = RunHistoryResponse{}
			before := len(s.runs)
			s.runs = slices.DeleteFunc(s.runs, func(r *runEntry) bool { return r == nil || terminal(r.Task.State) })
			return before - len(s.runs)
		}); n > 0 {
			s.pub("run.cleaned", map[string]any{"removed": n})
		}
		return removed, nil
	})
}

func (s *Service) CleanRemoteReportCache(nodeIDs ...string) (WorkspaceCleanupResult, *ApiError) {
	if len(nodeIDs) > 1 || (len(nodeIDs) == 1 && nodeIDs[0] != "" && !validNodeID(nodeIDs[0])) {
		return WorkspaceCleanupResult{}, Err("invalid_request")
	}
	nodeID := pickStr(len(nodeIDs) == 1, cmp.Or(nodeIDs...), "")
	return s.withCleanupLock(func() ([]string, *ApiError) {
		root, err := s.remoteReportsRoot()
		if err != nil {
			return nil, err
		}
		target := pickStr(nodeID != "", filepath.Join(root, nodeID), root)
		exists, serr := statCleanDir(target)
		if serr != nil || (nodeID != "" && ((exists && !isNonSymlinkDir(root)) || (!exists && func() bool { _, e := statCleanDir(root); return e != nil }()))) {
			return nil, Err("io_error")
		}
		scopeKey, removed, deleted := s.remoteReportsScopeKey(), []string{}, 0
		if err := s.withStudioDB(false, func(ctx context.Context, sdb *studioDB) error {
			delErr := sdb.writeTx(ctx, func(tx *sql.Tx) error {
				res, e := tx.ExecContext(ctx, `DELETE FROM remote_reports_cache WHERE scope_key = ? AND (? = '' OR node_id = ?);`, scopeKey, nodeID, nodeID)
				if e == nil {
					if n, _ := res.RowsAffected(); n > 0 {
						deleted = int(n)
					}
				}
				return e
			})
			s.evictReportCachePrefix(remoteDBCacheKeyPrefix + scopeKey + "/" + pickStr(nodeID != "", nodeID+"/", ""))
			return delErr
		}); err != nil {
			return nil, Err("io_error")
		}
		if deleted > 0 {
			removed = append(removed, target)
		}
		if exists {
			if os.RemoveAll(target) != nil {
				return nil, Err("io_error")
			}
			s.evictReportCachePrefix(filepath.Clean(target))
			if canon, err := canonical(target); err == nil {
				s.evictReportCachePrefix(canon)
			}
			removed = appendUniqueStr(removed, target)
		}
		return removed, nil
	})
}
