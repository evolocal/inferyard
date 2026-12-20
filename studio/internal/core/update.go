package core

import (
	"cmp"
	"context"
	"errors"
	"inferyard/studio/internal/l10n"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	UpdateIdle         = "idle"
	UpdateChecking     = "checking"
	UpdateUpToDate     = "up_to_date"
	UpdateAvailable    = "available"
	UpdateDownloading  = "downloading"
	UpdateVerifying    = "verifying"
	UpdateReadyToApply = "ready_to_apply"
	UpdateApplying     = "applying"
	UpdateError        = "error"

	defaultUpdateAPIURL           = "https://updates.evolocal.ai/latest.json"
	defaultFallbackUpdateAPIURL   = "https://api.github.com/repos/evolocal/inferyard/releases/latest"
	DefaultReleasesURL            = "https://github.com/evolocal/inferyard/releases"
	defaultUpdateStartupDelay     = 2 * time.Second
	defaultUpdateCheckTimeout     = 10 * time.Second
	defaultUpdateCheckInterval    = 4 * time.Hour
	defaultUpdateCheckRetryDelay  = 15 * time.Minute
	defaultAutoDownloadRetryDelay = 30 * time.Second
	defaultAutoDownloadMaxRetries = 2
)

var (
	ErrUpdateWorkloadActive = errors.New("active workloads must be confirmed before applying update")
	errUpdateUnavailable    = errors.New("update service unavailable")
)

type UpdateRelease struct {
	Version              string `json:"version"`
	TagName              string `json:"tag_name"`
	Name                 string `json:"name"`
	Notes                string `json:"notes"`
	ReleaseURL           string `json:"release_url"`
	PublishedAt          string `json:"published_at,omitempty"`
	AssetName            string `json:"asset_name,omitempty"`
	AssetURL             string `json:"asset_url,omitempty"`
	FallbackAssetURL     string `json:"fallback_asset_url,omitempty"`
	AssetSize            int64  `json:"asset_size,omitempty"`
	ChecksumsURL         string `json:"checksums_url,omitempty"`
	FallbackChecksumsURL string `json:"fallback_checksums_url,omitempty"`
}

type UpdateActiveWorkloads struct {
	ActiveRuns      int `json:"active_runs"`
	ActiveDownloads int `json:"active_downloads"`
}

func (w UpdateActiveWorkloads) Any() bool { return w.ActiveRuns > 0 || w.ActiveDownloads > 0 }

type UpdateState struct {
	Seq             uint64                `json:"seq,omitempty"`
	State           string                `json:"state"`
	CurrentVersion  string                `json:"current_version"`
	Release         *UpdateRelease        `json:"release,omitempty"`
	DownloadedBytes int64                 `json:"downloaded_bytes,omitempty"`
	TotalBytes      *int64                `json:"total_bytes,omitempty"`
	BytesPerSecond  *float64              `json:"bytes_per_second,omitempty"`
	CheckedAt       string                `json:"checked_at,omitempty"`
	ManualCheck     bool                  `json:"manual_check,omitempty"`
	ErrorCode       string                `json:"error_code,omitempty"`
	ErrorMessage    string                `json:"error_message,omitempty"`
	FallbackPath    string                `json:"fallback_path,omitempty"`
	CanSelfUpdate   bool                  `json:"can_self_update"`
	SelfUpdateBlock string                `json:"self_update_block,omitempty"`
	Workloads       UpdateActiveWorkloads `json:"workloads"`
}

type updateInstallTarget struct {
	ExePath, AppPath, InstallDir string
	CanSelfUpdate                bool
	BlockCode, BlockMessage      string
}

type platformApplyPlan struct {
	ArtifactPath, StagingDir, ExePath, AppPath, InstallDir string
	TargetVersion, ReleaseURL, ErrorRecordPath             string
	SkipRelaunch                                           bool
	Shutdown                                               func() error
	RequestQuit                                            func()
	PreserveDir                                            func()
	RunCmd                                                 func(context.Context, string, ...string) ([]byte, error)
}

type UpdateOptions struct {
	APIURL, FallbackAPIURL, CurrentVersion, GOOS, GOARCH, StagingRoot string
	StartupDelay, CheckTimeout, CheckInterval, CheckRetryDelay        time.Duration
	AutoDownloadRetryDelay                                            time.Duration
	AutoDownloadMaxRetries                                            int
	AllowInsecureHTTP, SkipRelaunch, DisableAutoDownload              bool
	HTTPClient                                                        *http.Client
	ExecutablePath                                                    func() (string, error)
	InspectTarget                                                     func() updateInstallTarget
	ApplyFunc                                                         func(context.Context, platformApplyPlan) error
	CommandRunner                                                     func(context.Context, string, ...string) ([]byte, error)
	RequestQuit                                                       func()
}

type updateManager struct {
	service                                 *Service
	opts                                    UpdateOptions
	allowedHosts                            map[string]bool
	mu                                      sync.Mutex
	state                                   UpdateState
	opSeq, checkSeq                         uint64
	cancel                                  context.CancelFunc
	startupOnce                             sync.Once
	stagedDir, stagedArtifact, stagedSHA256 string
	applyInFlight, preserveStagingOnExit    bool
	userCancelledVersion                    string
	requestQuit                             func()
}

func newUpdateErr(code, l10nKey string, cause ...error) *updateCheckError {
	var err error
	if len(cause) > 0 {
		err = cause[0]
	}
	return &updateCheckError{code: code, message: l10n.TR(l10nKey), cause: err}
}

func optPositiveInt64(v int64) *int64 {
	if v > 0 {
		return ptr(v)
	}
	return nil
}

func newUpdateManager(s *Service, opts UpdateOptions) *updateManager {
	if opts.APIURL = strings.TrimSpace(opts.APIURL); opts.APIURL == "" {
		if envURL := strings.TrimSpace(os.Getenv("INFERYARD_APP_UPDATE_URL")); envURL != "" {
			opts.APIURL = envURL
		} else {
			opts.APIURL = defaultUpdateAPIURL
			opts.FallbackAPIURL = cmp.Or(opts.FallbackAPIURL, defaultFallbackUpdateAPIURL)
		}
	}
	if isLoopbackUpdateURL(opts.APIURL) {
		opts.AllowInsecureHTTP = true
	}
	opts.GOOS = cmp.Or(opts.GOOS, runtime.GOOS)
	opts.GOARCH = cmp.Or(opts.GOARCH, runtime.GOARCH)
	opts.StartupDelay = cmp.Or(opts.StartupDelay, defaultUpdateStartupDelay)
	opts.CheckTimeout = cmp.Or(opts.CheckTimeout, defaultUpdateCheckTimeout)
	opts.CheckInterval = cmp.Or(opts.CheckInterval, defaultUpdateCheckInterval)
	opts.CheckRetryDelay = cmp.Or(opts.CheckRetryDelay, defaultUpdateCheckRetryDelay)
	opts.AutoDownloadRetryDelay = cmp.Or(opts.AutoDownloadRetryDelay, defaultAutoDownloadRetryDelay)
	opts.AutoDownloadMaxRetries = cmp.Or(opts.AutoDownloadMaxRetries, defaultAutoDownloadMaxRetries)
	if opts.ExecutablePath == nil {
		opts.ExecutablePath = os.Executable
	}
	return &updateManager{
		service: s, opts: opts, allowedHosts: buildUpdateAllowedHosts(opts.APIURL, opts.FallbackAPIURL), requestQuit: opts.RequestQuit,
		state: UpdateState{State: UpdateIdle, CurrentVersion: cmp.Or(opts.CurrentVersion, Version), CanSelfUpdate: true},
	}
}

var defaultTrustedUpdateHosts = map[string]bool{
	"updates.evolocal.ai":                   true,
	"api.github.com":                        true,
	"github.com":                            true,
	"objects.githubusercontent.com":         true,
	"release-assets.githubusercontent.com":  true,
	"github-releases.githubusercontent.com": true,
}

func isLoopbackUpdateHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func isLoopbackUpdateURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") && isLoopbackUpdateHost(u.Hostname())
}

func buildUpdateAllowedHosts(configuredURLs ...string) map[string]bool {
	hosts := make(map[string]bool, len(defaultTrustedUpdateHosts)+len(configuredURLs))
	for h := range defaultTrustedUpdateHosts {
		hosts[h] = true
	}
	for _, raw := range configuredURLs {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" || u.User != nil {
			continue
		}
		if h := strings.ToLower(u.Hostname()); h != "" {
			hosts[h] = true
		}
	}
	return hosts
}

func (m *updateManager) defaultCtx(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	if m.service != nil && m.service.ctx != nil {
		return m.service.ctx
	}
	return context.Background()
}

func (m *updateManager) proxy() string {
	if m.service != nil {
		return m.service.downloadProxy()
	}
	return ""
}

func (m *updateManager) currentVersionLocked() string { return cmp.Or(m.opts.CurrentVersion, Version) }

func (m *updateManager) publishLocked() {
	m.state.Seq++
	if m.service != nil && m.service.Bus != nil {
		_ = m.service.Bus.Publish("update.state", map[string]any{"update": m.cloneStateLocked()})
	}
}

func (m *updateManager) cloneStateLocked() UpdateState {
	out := clone(m.state)
	out.CurrentVersion = m.currentVersionLocked()
	return out
}

func (m *updateManager) setErrorLocked(code, msg string) (UpdateState, error) {
	m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateError, code, msg
	m.publishLocked()
	return m.cloneStateLocked(), &updateCheckError{code: code, message: msg}
}

func (m *updateManager) stagingRootDir() string {
	if m.opts.StagingRoot != "" {
		return m.opts.StagingRoot
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil || strings.TrimSpace(cacheDir) == "" {
		cacheDir = os.TempDir()
	}
	return filepath.Join(cacheDir, "InferYard Studio", "updates")
}

func (m *updateManager) stagingBaseDir() (string, error) {
	root := m.stagingRootDir()
	return root, os.MkdirAll(root, 0o700)
}

func (m *updateManager) removeStagedLocked() {
	if m.stagedDir != "" {
		_ = os.RemoveAll(m.stagedDir)
	}
	m.stagedDir, m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = "", "", "", false, ""
}

func (m *updateManager) cleanupOnShutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if !m.preserveStagingOnExit {
		m.removeStagedLocked()
	}
}

func (m *updateManager) inspectTarget() updateInstallTarget {
	if m.opts.InspectTarget != nil {
		return m.opts.InspectTarget()
	}
	if m.service != nil && m.service.paths != nil {
		return updateInstallTarget{BlockCode: "update_dev_mode", BlockMessage: l10n.TR("core.update.err.dev_mode")}
	}
	exePath, err := m.opts.ExecutablePath()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return updateInstallTarget{BlockCode: "update_executable_unknown", BlockMessage: l10n.TR("core.update.err.executable_unknown")}
	}
	return inspectPlatformInstallTarget(exePath)
}

func (s *Service) SetUpdateQuitHook(fn func()) {
	if s == nil || s.updater == nil {
		return
	}
	s.updater.mu.Lock()
	s.updater.requestQuit = fn
	s.updater.mu.Unlock()
}

func (s *Service) activeUpdateWorkloadsLocked() UpdateActiveWorkloads {
	var w UpdateActiveWorkloads
	for _, r := range s.runs {
		if !terminal(r.Task.State) {
			w.ActiveRuns++
		}
	}
	for _, d := range s.downloads {
		if d.Task.State == "downloading" {
			w.ActiveDownloads++
		}
	}
	return w
}

func (s *Service) ActiveUpdateWorkloads() UpdateActiveWorkloads {
	if s == nil {
		return UpdateActiveWorkloads{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeUpdateWorkloadsLocked()
}

func (s *Service) beginUpdateApplyAdmission(confirmStop bool) (UpdateActiveWorkloads, *ApiError, bool) {
	if s == nil {
		return UpdateActiveWorkloads{}, nil, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return UpdateActiveWorkloads{}, Err("service_closing"), false
	}
	if s.updateApplying {
		return UpdateActiveWorkloads{}, Conflict("update_applying"), false
	}
	workloads := s.activeUpdateWorkloadsLocked()
	if workloads.Any() && !confirmStop {
		return workloads, nil, false
	}
	s.updateApplying = true
	return workloads, nil, true
}

func (s *Service) endUpdateApplyAdmission() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.updateApplying = false
	s.mu.Unlock()
}

func (s *Service) UpdateStatus() UpdateState {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}
	}
	workloads := s.ActiveUpdateWorkloads()
	m := s.updater
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := m.cloneStateLocked()
	switch snap.State {
	case UpdateAvailable, UpdateReadyToApply, UpdateDownloading, UpdateVerifying:
		snap.Workloads = workloads
	}
	return snap
}

func (s *Service) StartBackgroundUpdateCheck() {
	if s == nil || s.updater == nil {
		return
	}
	m := s.updater
	m.startupOnce.Do(func() {
		_ = m.consumePendingApplyError()
		go m.runBackgroundLoop(s.ctx)
	})
}

func (s *Service) CheckForUpdate(ctx context.Context) (UpdateState, error) {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}, errUpdateUnavailable
	}
	st, err := s.updater.checkForUpdate(ctx, true)
	if err == nil {
		s.updater.maybeAutoDownload(s.ctx, st, true)
	}
	return st, err
}

func (s *Service) CancelUpdate() UpdateState {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}
	}
	return s.updater.cancelUpdate()
}

func (s *Service) ApplyUpdate(ctx context.Context, confirmStopWorkloads bool) (UpdateState, error) {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}, errUpdateUnavailable
	}
	return s.updater.applyUpdate(ctx, confirmStopWorkloads)
}

func (s *Service) StartOneClickUpdate() {
	if s == nil || s.updater == nil {
		return
	}
	m := s.updater
	go func() {
		if state, err := m.downloadUpdate(s.ctx, true); err == nil && state.State == UpdateReadyToApply {
			_, _ = m.applyUpdate(s.ctx, false)
		}
	}()
}

func (s *Service) cleanupUpdateStagingOnShutdown() {
	if s != nil && s.updater != nil {
		s.updater.cleanupOnShutdown()
	}
}

func (m *updateManager) nextBackgroundCheckDelay(checkErr error) time.Duration {
	if m.opts.CheckInterval < 0 {
		return 0
	}
	if checkErr != nil && !errors.Is(checkErr, context.Canceled) {
		if retry := m.opts.CheckRetryDelay; retry > 0 && (m.opts.CheckInterval == 0 || retry < m.opts.CheckInterval) {
			return retry
		}
	}
	return m.opts.CheckInterval
}

func (m *updateManager) runBackgroundLoop(ctx context.Context) {
	if !sleepContext(ctx, m.opts.StartupDelay) {
		return
	}
	for ctx.Err() == nil {
		st, err := m.checkForUpdate(ctx, false)
		if err != nil {
			if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
				log.Printf("update: background check failed: %v", err)
			}
		} else {
			m.maybeAutoDownload(ctx, st, false)
		}
		nextDelay := m.nextBackgroundCheckDelay(err)
		if nextDelay <= 0 || !sleepContext(ctx, nextDelay) {
			return
		}
	}
}

func (m *updateManager) shouldAutoDownload(st UpdateState) bool {
	if m.opts.DisableAutoDownload || st.State != UpdateAvailable || !st.CanSelfUpdate ||
		st.Release == nil || st.Release.AssetURL == "" || st.Release.ChecksumsURL == "" {
		return false
	}
	m.mu.Lock()
	cancelledVer := m.userCancelledVersion
	m.mu.Unlock()
	return cancelledVer == "" || cancelledVer != st.Release.Version
}

func (m *updateManager) maybeAutoDownload(ctx context.Context, st UpdateState, async bool) {
	if !m.shouldAutoDownload(st) {
		return
	}
	run := func() { m.runAutoDownloadWithRetry(ctx, st.Seq, st.Release.Version) }
	if async {
		go run()
		return
	}
	run()
}

func (m *updateManager) runAutoDownloadWithRetry(ctx context.Context, expectedSeq uint64, targetVersion string) {
	maxRetries := max(m.opts.AutoDownloadMaxRetries, 0)
	seq := expectedSeq
	for attempt := 0; attempt <= maxRetries && ctx.Err() == nil; attempt++ {
		st, err := m.downloadUpdateWithSeq(ctx, false, seq)
		if err == nil || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return
		}
		log.Printf("update: background auto-download attempt %d/%d failed: %v", attempt+1, maxRetries+1, err)
		if attempt >= maxRetries || !isRetryableAutoDownloadError(err) || !m.canContinueAutoDownloadRetry(targetVersion, st.Seq) {
			return
		}
		if !sleepContext(ctx, m.autoDownloadRetryDelay(attempt)) || !m.canContinueAutoDownloadRetry(targetVersion, st.Seq) {
			return
		}
		seq = st.Seq
	}
}

func (m *updateManager) canContinueAutoDownloadRetry(targetVersion string, expectedSeq uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.opts.DisableAutoDownload || m.applyInFlight || m.state.State != UpdateAvailable ||
		m.state.Seq != expectedSeq || !m.state.CanSelfUpdate || m.state.Release == nil {
		return false
	}
	if (targetVersion != "" && m.state.Release.Version != targetVersion) ||
		(m.userCancelledVersion != "" && m.userCancelledVersion == m.state.Release.Version) {
		return false
	}
	return m.state.Release.AssetURL != "" && m.state.Release.ChecksumsURL != ""
}

func (m *updateManager) autoDownloadRetryDelay(attempt int) time.Duration {
	if m.opts.AutoDownloadRetryDelay <= 0 {
		return 0
	}
	return m.opts.AutoDownloadRetryDelay << min(attempt, 6)
}

func isRetryableAutoDownloadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ce *updateCheckError
	if errors.As(err, &ce) {
		return ce.code == "update_download_failed" || ce.code == "update_verify_failed"
	}
	return true
}
