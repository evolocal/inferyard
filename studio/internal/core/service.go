package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/localnode"
	"inferyard/studio/internal/remote"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

var Version = "dev"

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

// Service coordinates Studio's local and remote runtime state.
// Mutable domain state and lock discipline are partitioned into single-owner
// components defined in service_state.go.
type Service struct {
	paths            *BoundPaths
	Bus              *EventBus
	mu               sync.Mutex
	serviceLifecycle // Lifecycle context, closing flag, shutdown/queue coordination.
	settingsState    // User settings, settingsMu, and settings file path.
	engineRuntime    // Local primary engine, managed services, orphans, and process hooks.
	gatewayRuntime   // Built-in loopback OpenAI gateway and current route preference.
	engineCheckState // Engine eligibility verification cache and concurrency gate.
	envSetupState    // Environment provisioning orchestration.
	sweepRuntime     // Active Config Sweep coordination and sweep store I/O lock.
	workspaceRuntime // Local device, assets, history, runs, downloads, presets, exclusivity.
	execRuntime      // Registry scan hooks and shutdown waitgroups.
	caches           serviceCaches
	dbs              serviceDBs
	updater          *updateManager
	engineUpdater    *engineUpdateManager
	nodes            *NodeManager
	localOwner       *localOwnerBridge
	chat             *chatStore
}

func prepareServiceOptions(o *Options) error {
	if o.Paths != nil {
		o.Paths = o.Paths.clone()
		if err := o.Paths.validate(); err != nil {
			return err
		}
		o.SettingsPath = o.Paths.Settings
	}
	if o.SettingsPath == "" {
		d, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		o.SettingsPath = filepath.Join(d, "InferYard Studio", "settings.json")
	}
	return nil
}

func loadInitialUserSettings(path string) (UserSettings, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return UserSettings{}, nil
	}
	if err != nil {
		return UserSettings{}, err
	}
	var settings UserSettings
	if json.Unmarshal(raw, &settings) != nil {
		log.Print("settings: invalid JSON or field types; using defaults")
		return UserSettings{}, nil
	}
	return settings, nil
}

func newServiceStruct(serviceCtx context.Context, cancel context.CancelFunc, o Options, settings UserSettings, localOwner *localOwnerBridge) *Service {
	s := &Service{
		Bus:              NewEventBus(),
		serviceLifecycle: serviceLifecycle{ctx: serviceCtx, cancel: cancel, shutdownDone: make(chan struct{}), queueDone: make(chan struct{})},
		settingsState:    settingsState{settings: settings, settingsPath: o.SettingsPath},
		engineRuntime:    newEngineRuntime(o),
		engineCheckState: newEngineCheckState(),
		sweepRuntime:     sweepRuntime{noiseAssessor: o.SweepNoiseAssessor},
		workspaceRuntime: newWorkspaceRuntime(o.HostStatePath),
		paths:            o.Paths,
		localOwner:       localOwner,
	}
	s.updater, s.engineUpdater = newUpdateManager(s, o.Update), newEngineUpdateManager(s, o.EngineUpdate)
	s.chat = newChatStore(s, o.SettingsPath)
	if s.paths != nil {
		s.settings = s.paths.bind(s.settings)
		s.registryRootsFn = func(string) []string { return allEngineScanRoots(s.paths) }
	}
	return s
}

func New(ctx context.Context, o Options) (*Service, error) {
	if err := prepareServiceOptions(&o); err != nil {
		return nil, err
	}
	serviceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	settings, err := loadInitialUserSettings(o.SettingsPath)
	if err != nil {
		cancel()
		return nil, err
	}
	localOwner, err := connectLocalOwner(ctx, o.LocalNode)
	if err != nil {
		cancel()
		return nil, err
	}
	s := newServiceStruct(serviceCtx, cancel, o, settings, localOwner)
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

func (s *Service) setRegistryRoots(fn func(string) []string) {
	s.execMu.Lock()
	s.registryRootsFn = fn
	s.execMu.Unlock()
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
	go func() {
		defer s.postSetupWG.Done()
		fn(ctx)
	}()
}

func (s *Service) userSettings() UserSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.settings)
}

func (s *Service) Settings() SettingsResponse {
	u := s.userSettings()
	p := builtinCLIProbe()
	effHFEndpoint, hfEndpointSource := EffectiveHFEndpointInfo(u.UseHFMirror)
	return SettingsResponse{u, EffectiveSettings{
		WorkspaceRoot: workspaceRoot(u), InferyardVersion: p.Version, InferyardStatus: p.Status,
		ResultsRoot: s.resultsRoot(u), ModelsRoot: s.modelsRoot(u), ExtraModelsRoots: append([]string(nil), u.ExtraModelsRoots...),
		DownloadSource: NormalizeDownloadSource(u.DownloadSource), DownloadProxy: u.DownloadProxy, UseHFMirror: EffectiveUseHFMirrorValue(u),
		EffectiveHFEndpoint: effHFEndpoint, HFEndpointSource: hfEndpointSource,
		Theme: NormalizeTheme(u.Theme), Accent: NormalizeAccent(u.Accent), FontSize: NormalizeFontSize(u.FontSize),
		Language: NormalizeLanguage(u.Language), ReasoningMode: NormalizeReasoningMode(u.ReasoningMode),
		MinimizeToTray: u.MinimizeToTray, KeepServicesOnQuit: EffectiveKeepServicesOnQuitValue(u),
		NotificationMode: NormalizeNotificationMode(u.NotificationMode), ReportsRoot: s.reportsRoot(u),
	}}
}

func (s *Service) validateSettingsPatchKeys(patch map[string]json.RawMessage) *ApiError {
	for k := range patch {
		if !isAllowedSettingKey(k, false) {
			return Err("invalid_request")
		}
		if s.paths != nil && !isAllowedSettingKey(k, true) {
			return Conflict("paths_bound")
		}
	}
	return nil
}

func patchPathSettings(u *UserSettings, patch map[string]json.RawMessage) *ApiError {
	v, ok := patch["workspace_root"]
	if !ok {
		return nil
	}
	var p *string
	if json.Unmarshal(v, &p) != nil || p == nil || !filepath.IsAbs(*p) || strings.ContainsRune(*p, 0) {
		return Err("invalid_request")
	}
	u.WorkspaceRoot = p
	return nil
}

func (s *Service) UpdateSettings(patch map[string]json.RawMessage) (SettingsResponse, *ApiError) {
	s.settingsMu.Lock()
	if apiErr := s.validateSettingsPatchKeys(patch); apiErr != nil {
		s.settingsMu.Unlock()
		return SettingsResponse{}, apiErr
	}
	u := s.userSettings()
	prevWorkspace := str(workspaceRoot(u))
	prevSource, prevProxy, prevHFMirror := NormalizeDownloadSource(u.DownloadSource), str(u.DownloadProxy), u.UseHFMirror
	if apiErr := patchPathSettings(&u, patch); apiErr != nil {
		s.settingsMu.Unlock()
		return SettingsResponse{}, apiErr
	}
	for _, k := range []string{"extra_models_roots", "download_source", "download_proxy", "use_hf_mirror", "theme", "accent", "font_size", "language", "reasoning_mode", "minimize_to_tray", "keep_services_on_quit", "notification_mode"} {
		if v, ok := patch[k]; ok {
			if _, apiErr := s.applySettingsPatchExtra(&u, k, v); apiErr != nil {
				s.settingsMu.Unlock()
				return SettingsResponse{}, apiErr
			}
		}
	}
	res, apiErr := s.saveSettings(u)
	wsChanged := str(workspaceRoot(u)) != prevWorkspace
	netChanged := NormalizeDownloadSource(u.DownloadSource) != prevSource || str(u.DownloadProxy) != prevProxy || !boolPtrEqual(u.UseHFMirror, prevHFMirror)
	s.settingsMu.Unlock()
	if apiErr == nil {
		s.onEnvironmentSettingsChanged(wsChanged, netChanged)
	}
	return res, apiErr
}

func (s *Service) workspaceBusyLocked() bool {
	return s.orphan != nil || len(s.orphanedServices) > 0 || len(s.preparingServices) > 0 ||
		s.runsActiveLocked() || s.hasActiveServicesLocked()
}

func (s *Service) writeSettingsFile(u UserSettings) *ApiError {
	settingsDir := filepath.Dir(s.settingsPath)
	if err := os.MkdirAll(settingsDir, 0o700); err != nil {
		return Err("internal_error")
	}
	if err := os.Chmod(settingsDir, 0o700); err != nil {
		return Err("internal_error")
	}
	data, _ := json.Marshal(u)
	if err := writeFileAtomic(settingsDir, s.settingsPath, data, 0); err != nil {
		return Err("internal_error")
	}
	return nil
}

func (s *Service) applySavedSettingsLocked(u UserSettings, workspaceChanged bool) (resultsChanged, modelsChanged bool) {
	resultsChanged = str(s.resultsRoot(u)) != str(s.resultsRoot(s.settings))
	modelsChanged = str(s.modelsRoot(u)) != str(s.modelsRoot(s.settings)) || !slices.Equal(u.ExtraModelsRoots, s.settings.ExtraModelsRoots)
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
	return resultsChanged, modelsChanged
}

func (s *Service) saveSettings(u UserSettings) (SettingsResponse, *ApiError) {
	if s.paths != nil && !s.paths.matches(u) {
		return SettingsResponse{}, Conflict("paths_bound")
	}
	s.mu.Lock()
	workspaceChanged := str(workspaceRoot(u)) != str(workspaceRoot(s.settings))
	if workspaceChanged && s.workspaceBusyLocked() {
		s.mu.Unlock()
		return SettingsResponse{}, Err("workspace_busy")
	}
	s.mu.Unlock()
	if apiErr := s.writeSettingsFile(u); apiErr != nil {
		return SettingsResponse{}, apiErr
	}
	s.mu.Lock()
	resultsChanged, modelsChanged := s.applySavedSettingsLocked(u, workspaceChanged)
	s.mu.Unlock()
	if workspaceChanged || resultsChanged {
		s.caches.clearAll()
	}
	if workspaceChanged {
		s.closeWorkspaceDB()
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
