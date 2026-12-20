package core

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	updateProgressInterval        = 250 * time.Millisecond
	updateDownloadTimeout         = 15 * time.Minute
	updateVerifyTimeout           = 30 * time.Second
	updateErrorRecordFile         = "last-apply-error.json"
	maxUpdateTarEntries           = 500
	maxUpdateTarBytes             = 512 << 20
)

var (
	ErrUpdateWorkloadActive   = errors.New("active workloads must be confirmed before applying update")
	errUpdateUnavailable      = errors.New("update service unavailable")
	errUpdateInvalidURL       = errors.New("untrusted update url")
	errUpdateChecksumMismatch = errors.New("update checksum mismatch")
	defaultTrustedUpdateHosts = map[string]bool{
		"updates.evolocal.ai": true, "api.github.com": true, "github.com": true,
		"objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true, "github-releases.githubusercontent.com": true,
	}
)

type githubReleaseAsset struct {
	Name                string `json:"name"`
	BrowserDownloadURL  string `json:"browser_download_url"`
	FallbackDownloadURL string `json:"fallback_download_url,omitempty"`
	Size                int64  `json:"size"`
	Digest              string `json:"digest,omitempty"`
}

type githubReleasePayload struct {
	TagName     string               `json:"tag_name"`
	Name        string               `json:"name"`
	Body        string               `json:"body"`
	HTMLURL     string               `json:"html_url"`
	Draft       bool                 `json:"draft"`
	Prerelease  bool                 `json:"prerelease"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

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
	RequestQuit, PreserveDir                               func()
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

type updateCheckError struct {
	code, message string
	cause         error
}

func (e *updateCheckError) Error() string { return cmp.Or(e.message, e.code) }
func (e *updateCheckError) Unwrap() error { return e.cause }

func newUpdateErr(code, l10nKey string, cause ...error) *updateCheckError {
	e := &updateCheckError{code: code, message: l10n.TR(l10nKey)}
	if len(cause) > 0 {
		e.cause = cause[0]
	}
	return e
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

func optPositiveInt64(v int64) *int64 {
	if v > 0 {
		return ptr(v)
	}
	return nil
}

func isLoopbackUpdateHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func validateUpdateURLWithHosts(raw string, allowInsecureHTTP bool, allowedHosts map[string]bool) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return false
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if scheme == "http" {
		if !allowInsecureHTTP || !isLoopbackUpdateHost(host) {
			return false
		}
	} else if scheme != "https" {
		return false
	}
	return len(allowedHosts) == 0 || allowedHosts[host]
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
	if u, err := url.Parse(opts.APIURL); err == nil && u.Host != "" && u.User == nil && strings.EqualFold(u.Scheme, "http") && isLoopbackUpdateHost(u.Hostname()) {
		opts.AllowInsecureHTTP = true
	}
	opts.GOOS, opts.GOARCH = cmp.Or(opts.GOOS, runtime.GOOS), cmp.Or(opts.GOARCH, runtime.GOARCH)
	opts.StartupDelay = cmp.Or(opts.StartupDelay, defaultUpdateStartupDelay)
	opts.CheckTimeout = cmp.Or(opts.CheckTimeout, defaultUpdateCheckTimeout)
	opts.CheckInterval = cmp.Or(opts.CheckInterval, defaultUpdateCheckInterval)
	opts.CheckRetryDelay = cmp.Or(opts.CheckRetryDelay, defaultUpdateCheckRetryDelay)
	opts.AutoDownloadRetryDelay = cmp.Or(opts.AutoDownloadRetryDelay, defaultAutoDownloadRetryDelay)
	opts.AutoDownloadMaxRetries = cmp.Or(opts.AutoDownloadMaxRetries, defaultAutoDownloadMaxRetries)
	if opts.ExecutablePath == nil {
		opts.ExecutablePath = os.Executable
	}
	hosts := make(map[string]bool, len(defaultTrustedUpdateHosts)+2)
	for h := range defaultTrustedUpdateHosts {
		hosts[h] = true
	}
	for _, raw := range []string{opts.APIURL, opts.FallbackAPIURL} {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" && u.User == nil && u.Hostname() != "" {
			hosts[strings.ToLower(u.Hostname())] = true
		}
	}
	return &updateManager{
		service: s, opts: opts, allowedHosts: hosts, requestQuit: opts.RequestQuit,
		state: UpdateState{State: UpdateIdle, CurrentVersion: cmp.Or(opts.CurrentVersion, Version), CanSelfUpdate: true},
	}
}

func (m *updateManager) validateURL(raw string) bool {
	if m == nil {
		return validateUpdateURLWithHosts(raw, false, defaultTrustedUpdateHosts)
	}
	return validateUpdateURLWithHosts(raw, m.opts.AllowInsecureHTTP, m.allowedHosts)
}

func (m *updateManager) defaultCtx(ctx context.Context) context.Context {
	var svcCtx context.Context
	if m.service != nil {
		svcCtx = m.service.ctx
	}
	return cmp.Or(ctx, svcCtx, context.Background())
}
func (m *updateManager) proxy() string {
	if m.service != nil {
		return m.service.downloadProxy()
	}
	return ""
}
func (m *updateManager) currentVersionLocked() string { return cmp.Or(m.opts.CurrentVersion, Version) }
func (m *updateManager) cloneStateLocked() UpdateState {
	out := clone(m.state)
	out.CurrentVersion = m.currentVersionLocked()
	return out
}

func (m *updateManager) publishLocked() {
	m.state.Seq++
	if m.service != nil && m.service.Bus != nil {
		_ = m.service.Bus.Publish("update.state", map[string]any{"update": m.cloneStateLocked()})
	}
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
	cacheDir, _ := os.UserCacheDir()
	return filepath.Join(cmp.Or(strings.TrimSpace(cacheDir), os.TempDir()), "InferYard Studio", "updates")
}

func (m *updateManager) removeStagedLocked() {
	if m.stagedDir != "" {
		_ = os.RemoveAll(m.stagedDir)
	}
	m.stagedDir, m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = "", "", "", false, ""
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

// --- Service Public API ---

func (s *Service) SetUpdateQuitHook(fn func()) {
	if s != nil && s.updater != nil {
		s.updater.mu.Lock()
		s.updater.requestQuit = fn
		s.updater.mu.Unlock()
	}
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
	w := s.activeUpdateWorkloadsLocked()
	if w.Any() && !confirmStop {
		return w, nil, false
	}
	s.updateApplying = true
	return w, nil, true
}

func (s *Service) UpdateStatus() UpdateState {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}
	}
	w := s.ActiveUpdateWorkloads()
	s.updater.mu.Lock()
	defer s.updater.mu.Unlock()
	snap := s.updater.cloneStateLocked()
	if snap.State == UpdateAvailable || snap.State == UpdateReadyToApply || snap.State == UpdateDownloading || snap.State == UpdateVerifying {
		snap.Workloads = w
	}
	return snap
}

func (s *Service) StartBackgroundUpdateCheck() {
	if s != nil && s.updater != nil {
		s.updater.startupOnce.Do(func() {
			_ = s.updater.consumePendingApplyError()
			go s.updater.runBackgroundLoop(s.ctx)
		})
	}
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
	m := s.updater
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.State == UpdateApplying || m.applyInFlight {
		return m.cloneStateLocked()
	}
	m.opSeq++
	m.checkSeq = 0
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.removeStagedLocked()
	m.resetToAvailableOrIdleLocked(true)
	m.publishLocked()
	return m.cloneStateLocked()
}

func (s *Service) ApplyUpdate(ctx context.Context, confirmStopWorkloads bool) (UpdateState, error) {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}, errUpdateUnavailable
	}
	return s.updater.applyUpdate(ctx, confirmStopWorkloads)
}

func (s *Service) StartOneClickUpdate() {
	if s != nil && s.updater != nil {
		go func() {
			if st, err := s.updater.downloadUpdateWithSeq(s.ctx, true, 0); err == nil && st.State == UpdateReadyToApply {
				_, _ = s.updater.applyUpdate(s.ctx, false)
			}
		}()
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return ctx.Err() == nil
	}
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
		delay := m.opts.CheckInterval
		if delay < 0 {
			return
		}
		if err != nil && !errors.Is(err, context.Canceled) && m.opts.CheckRetryDelay > 0 && (delay == 0 || m.opts.CheckRetryDelay < delay) {
			delay = m.opts.CheckRetryDelay
		}
		if delay <= 0 || !sleepContext(ctx, delay) {
			return
		}
	}
}

func (m *updateManager) maybeAutoDownload(ctx context.Context, st UpdateState, async bool) {
	if m.opts.DisableAutoDownload || st.State != UpdateAvailable || !st.CanSelfUpdate || st.Release == nil || st.Release.AssetURL == "" || st.Release.ChecksumsURL == "" {
		return
	}
	m.mu.Lock()
	cancelledVer := m.userCancelledVersion
	m.mu.Unlock()
	if cancelledVer == st.Release.Version {
		return
	}
	run := func() {
		maxRetries, seq, targetVer := max(m.opts.AutoDownloadMaxRetries, 0), st.Seq, st.Release.Version
		for attempt := 0; attempt <= maxRetries && ctx.Err() == nil; attempt++ {
			cur, err := m.downloadUpdateWithSeq(ctx, false, seq)
			if err == nil || errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return
			}
			var ce *updateCheckError
			retryable := !errors.As(err, &ce) || ce.code == "update_download_failed" || ce.code == "update_verify_failed"
			if attempt >= maxRetries || !retryable || !m.canContinueAutoDownload(targetVer, cur.Seq) ||
				!sleepContext(ctx, m.opts.AutoDownloadRetryDelay<<min(attempt, 6)) || !m.canContinueAutoDownload(targetVer, cur.Seq) {
				return
			}
			seq = cur.Seq
		}
	}
	if async {
		go run()
	} else {
		run()
	}
}

func (m *updateManager) canContinueAutoDownload(targetVer string, expectedSeq uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.opts.DisableAutoDownload && !m.applyInFlight && m.state.State == UpdateAvailable && m.state.Seq == expectedSeq &&
		m.state.CanSelfUpdate && m.state.Release != nil && (targetVer == "" || m.state.Release.Version == targetVer) &&
		m.userCancelledVersion != m.state.Release.Version && m.state.Release.AssetURL != "" && m.state.Release.ChecksumsURL != ""
}

// --- HTTP & Release Checking ---

func newProxyHTTPClient(proxyRaw string, timeout time.Duration) (*http.Client, error) {
	tr := &http.Transport{Proxy: sysproxy.FallbackProxyFunc}
	if trimmed := strings.TrimSpace(proxyRaw); trimmed != "" {
		if !ValidateDownloadProxy(trimmed) {
			return nil, errors.New("invalid proxy")
		}
		proxyURL, err := url.Parse(trimmed)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{Transport: tr, Timeout: timeout}, nil
}

func httpGetJSON(ctx context.Context, client *http.Client, rawURL, accept, userAgent string, maxBytes int64, dst any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("http status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, json.Unmarshal(body, dst)
}

func (m *updateManager) httpClient(proxyRaw string, timeout time.Duration) (*http.Client, error) {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient, nil
	}
	client, err := newProxyHTTPClient(proxyRaw, timeout)
	if err != nil {
		return nil, newUpdateErr("update_invalid_proxy", "core.update.err.invalid_proxy", err)
	}
	return client, nil
}

func (m *updateManager) wrapUpdateRedirectClient(base *http.Client) *http.Client {
	copied := *base
	prev := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prev != nil {
			if err := prev(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !m.validateURL(req.URL.String()) {
			return fmt.Errorf("%w: %s", errUpdateInvalidURL, req.URL.String())
		}
		return nil
	}
	return &copied
}

func (m *updateManager) checkForUpdate(ctx context.Context, manual bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	if m.applyInFlight || m.state.State == UpdateDownloading || m.state.State == UpdateVerifying || m.state.State == UpdateApplying {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		if !manual {
			return snap, nil
		}
		return snap, newUpdateErr("update_busy", "core.update.err.busy")
	}
	if (m.checkSeq != 0 && m.checkSeq == m.opSeq) || m.state.State == UpdateChecking {
		if !manual {
			snap := m.cloneStateLocked()
			m.mu.Unlock()
			return snap, nil
		}
		if m.cancel != nil {
			m.cancel()
			m.cancel = nil
		}
	} else if !manual && m.state.State != UpdateIdle && m.state.State != UpdateUpToDate && m.state.State != UpdateAvailable {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, nil
	}
	if manual {
		m.userCancelledVersion = ""
	}
	prevState, prevArtifact, prevSHA := m.state.State, m.stagedArtifact, m.stagedSHA256
	var prevVer, prevAsset string
	if m.state.Release != nil {
		prevVer, prevAsset = m.state.Release.Version, m.state.Release.AssetName
	}
	m.opSeq++
	seq := m.opSeq
	m.checkSeq = seq
	opCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	currentVerStr := m.currentVersionLocked()
	if manual || prevState == UpdateIdle {
		m.state.State, m.state.ManualCheck, m.state.ErrorCode, m.state.ErrorMessage = UpdateChecking, manual, "", ""
		m.state.Workloads = UpdateActiveWorkloads{}
		m.publishLocked()
	}
	m.mu.Unlock()
	defer cancel()

	rel, newer, checkErr := m.fetchLatestRelease(opCtx, currentVerStr, m.proxy())
	var target updateInstallTarget
	var workloads UpdateActiveWorkloads
	var reuseReady bool
	var reusedSize int64
	if checkErr == nil && newer {
		target = m.inspectTarget()
		if m.service != nil {
			workloads = m.service.ActiveUpdateWorkloads()
		}
		if prevArtifact != "" && prevSHA != "" && prevVer == rel.Version && prevAsset == rel.AssetName {
			if st, err := os.Stat(prevArtifact); err == nil && st.Mode().IsRegular() {
				reuseReady, reusedSize = true, st.Size()
			}
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if seq != m.opSeq {
		return m.cloneStateLocked(), opCtx.Err()
	}
	m.checkSeq, m.cancel = 0, nil
	if checkErr != nil {
		if !manual {
			if m.state.State == UpdateChecking {
				m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateIdle, "", ""
				m.publishLocked()
			}
			return m.cloneStateLocked(), checkErr
		}
		code, msg := "update_check_failed", l10n.TR("core.update.err.check_failed")
		var ce *updateCheckError
		if errors.As(checkErr, &ce) {
			code, msg = ce.code, ce.message
		}
		m.state.CheckedAt = now()
		snap, _ := m.setErrorLocked(code, msg)
		return snap, checkErr
	}
	m.state.CheckedAt, m.state.ErrorCode, m.state.ErrorMessage = now(), "", ""
	if !newer {
		m.removeStagedLocked()
		m.state.State, m.state.Release, m.state.DownloadedBytes, m.state.TotalBytes, m.state.BytesPerSecond = UpdateUpToDate, nil, 0, nil, nil
		m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.Workloads = true, "", UpdateActiveWorkloads{}
		m.publishLocked()
		return m.cloneStateLocked(), nil
	}
	m.state.Release, m.state.BytesPerSecond, m.state.Workloads = &rel, nil, workloads
	m.state.CanSelfUpdate, m.state.SelfUpdateBlock = target.CanSelfUpdate, target.BlockMessage
	if m.state.CanSelfUpdate && (rel.AssetURL == "" || rel.ChecksumsURL == "") {
		m.state.CanSelfUpdate, m.state.SelfUpdateBlock = false, l10n.TR("core.update.err.no_compatible_asset")
	}
	if reuseReady && m.stagedArtifact == prevArtifact && m.stagedSHA256 == prevSHA {
		m.state.State, m.state.FallbackPath, m.state.DownloadedBytes = UpdateReadyToApply, "", reusedSize
		m.state.TotalBytes = optPositiveInt64(cmp.Or(reusedSize, rel.AssetSize))
	} else {
		m.removeStagedLocked()
		m.state.State, m.state.DownloadedBytes, m.state.TotalBytes = UpdateAvailable, 0, optPositiveInt64(rel.AssetSize)
	}
	m.publishLocked()
	return m.cloneStateLocked(), nil
}

func (m *updateManager) fetchLatestRelease(ctx context.Context, currentVerRaw, proxyRaw string) (UpdateRelease, bool, error) {
	currentVer, ok := version.ParseSemver(currentVerRaw)
	if !ok {
		return UpdateRelease{}, false, &updateCheckError{code: "update_version_invalid", message: l10n.TRf("core.update.err.version_invalid", "version", strconv.Quote(currentVerRaw))}
	}
	client, err := m.httpClient(proxyRaw, m.opts.CheckTimeout)
	if err != nil {
		return UpdateRelease{}, false, err
	}
	call := func(u string) (UpdateRelease, bool, bool, error) {
		c, cancel := context.WithTimeout(ctx, m.opts.CheckTimeout)
		defer cancel()
		return m.fetchReleaseFromURL(c, client, u, currentVer)
	}
	rel, newer, notFound, err := call(m.opts.APIURL)
	if (err == nil && !notFound) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) || strings.TrimSpace(m.opts.FallbackAPIURL) == "" {
		return rel, newer, err
	}
	fbRel, fbNewer, fbNotFound, fbErr := call(m.opts.FallbackAPIURL)
	if fbErr == nil {
		return pick(fbNotFound, UpdateRelease{}, fbRel), !fbNotFound && fbNewer, nil
	}
	return UpdateRelease{}, false, cmp.Or(err, fbErr)
}

func (m *updateManager) resolveFallbackDownloadURL(targetURL, tag, assetName, primaryURL, explicitFallback string) string {
	primary, fallback := strings.TrimSpace(primaryURL), strings.TrimSpace(explicitFallback)
	if fallback != "" {
		if m.validateURL(fallback) && fallback != primary {
			return fallback
		}
		return ""
	}
	if targetURL != defaultUpdateAPIURL || m.opts.APIURL != defaultUpdateAPIURL || strings.TrimSpace(tag) == "" || assetName == "" {
		return ""
	}
	if u, err := url.Parse(primary); err == nil && strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), "github.com") &&
		(u.Port() == "" || u.Port() == "443") && strings.HasPrefix(strings.ToLower(u.Path), "/evolocal/inferyard/releases/download/") {
		return ""
	}
	synthesized := DefaultReleasesURL + "/download/" + url.PathEscape(strings.TrimSpace(tag)) + "/" + url.PathEscape(assetName)
	if !m.validateURL(synthesized) || synthesized == primary {
		return ""
	}
	return synthesized
}

func (m *updateManager) fetchReleaseFromURL(ctx context.Context, client *http.Client, targetURL string, currentVer version.Semver) (UpdateRelease, bool, bool, error) {
	if !m.validateURL(targetURL) {
		return UpdateRelease{}, false, false, newUpdateErr("update_invalid_url", "core.update.err.invalid_url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return UpdateRelease{}, false, false, newUpdateErr("update_check_failed", "core.update.err.check_request_failed", err)
	}
	accept := "application/json"
	if u, err := url.Parse(strings.TrimSpace(targetURL)); err == nil && strings.EqualFold(u.Hostname(), "api.github.com") {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "InferYard-Studio/"+currentVer.String())

	resp, err := m.wrapUpdateRedirectClient(client).Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return UpdateRelease{}, false, false, err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return UpdateRelease{}, false, false, newUpdateErr("update_timeout", "core.update.err.check_timeout", err)
		}
		return UpdateRelease{}, false, false, newUpdateErr("update_network_error", "core.update.err.network_error", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return UpdateRelease{}, false, true, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || strings.TrimSpace(resp.Header.Get("Retry-After")) != "")) {
		return UpdateRelease{}, false, false, newUpdateErr("update_rate_limited", "core.update.err.rate_limited")
	}
	if resp.StatusCode != http.StatusOK {
		return UpdateRelease{}, false, false, &updateCheckError{code: "update_check_failed", message: l10n.TRf("core.update.err.check_http_status", "status", strconv.Itoa(resp.StatusCode))}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return UpdateRelease{}, false, false, newUpdateErr("update_network_error", "core.update.err.read_release_failed", err)
	}
	var payload githubReleasePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return UpdateRelease{}, false, false, newUpdateErr("update_parse_failed", "core.update.err.parse_failed", err)
	}
	latestVer, ok := version.ParseSemver(payload.TagName)
	if payload.Draft || payload.Prerelease || !ok || version.CompareSemver(latestVer, currentVer) <= 0 {
		return UpdateRelease{}, false, false, nil
	}
	rel := UpdateRelease{
		Version: latestVer.String(), TagName: payload.TagName,
		Name:  cmp.Or(strings.TrimSpace(payload.Name), "v"+latestVer.String()),
		Notes: strings.TrimSpace(payload.Body), PublishedAt: payload.PublishedAt,
	}
	if m.validateURL(payload.HTMLURL) {
		rel.ReleaseURL = payload.HTMLURL
	}
	suffix := map[string]string{"darwin/arm64": "darwin-arm64.dmg", "windows/amd64": "windows-amd64.exe", "linux/amd64": "linux-amd64.tar.gz"}[m.opts.GOOS+"/"+m.opts.GOARCH]
	wantAsset := pickStr(rel.Version != "" && suffix != "", fmt.Sprintf("inferyard-studio-v%s-%s", strings.TrimPrefix(rel.Version, "v"), suffix), "")
	for _, asset := range payload.Assets {
		primaryURL := strings.TrimSpace(asset.BrowserDownloadURL)
		if !m.validateURL(primaryURL) {
			continue
		}
		if wantAsset != "" && asset.Name == wantAsset {
			rel.AssetName, rel.AssetURL, rel.AssetSize = asset.Name, primaryURL, asset.Size
			rel.FallbackAssetURL = m.resolveFallbackDownloadURL(targetURL, rel.TagName, asset.Name, primaryURL, asset.FallbackDownloadURL)
		} else if asset.Name == "SHA256SUMS" {
			rel.ChecksumsURL = primaryURL
			rel.FallbackChecksumsURL = m.resolveFallbackDownloadURL(targetURL, rel.TagName, asset.Name, primaryURL, asset.FallbackDownloadURL)
		}
	}
	return rel, true, false, nil
}

// --- Stdlib HTTP Range Download & SHA256 Verification ---

type updateDownloadSession struct {
	seq                                     uint64
	opCtx                                   context.Context
	cancel                                  context.CancelFunc
	rel                                     UpdateRelease
	currentVer, stagingDir, partPath, final string
}

func parseSHA256Sums(content, targetName string) (string, bool) {
	scanner, found := bufio.NewScanner(strings.NewReader(content)), ""
	for scanner.Scan() {
		fields := strings.Fields(strings.TrimSpace(strings.TrimSuffix(scanner.Text(), "\r")))
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		sum := strings.ToLower(fields[0])
		if !isHex64(sum) || strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./") != targetName {
			continue
		}
		if found != "" && found != sum {
			return "", false
		}
		found = sum
	}
	return found, scanner.Err() == nil && found != ""
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cleanUpdateVersionSlug(ver string) string {
	return cmp.Or(strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(ver)), "unknown")
}

func (m *updateManager) downloadUpdateWithSeq(ctx context.Context, manual bool, expectedSeq uint64) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	if m.applyInFlight || m.state.State == UpdateChecking || m.state.State == UpdateDownloading || m.state.State == UpdateVerifying || m.state.State == UpdateApplying {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.busy")
	}
	if (expectedSeq != 0 && (m.state.Seq != expectedSeq || m.state.State != UpdateAvailable)) ||
		(m.state.State == UpdateReadyToApply && m.stagedArtifact != "" && regularFileExists(m.stagedArtifact)) {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, nil
	}
	if m.state.Release == nil {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_not_available", "core.update.err.not_available")
	}
	rel := *m.state.Release
	if rel.AssetName == "" || !m.validateURL(rel.AssetURL) {
		snap, err := m.setErrorLocked("update_asset_missing", l10n.TR("core.update.err.asset_missing"))
		m.mu.Unlock()
		return snap, err
	}
	if !m.validateURL(rel.ChecksumsURL) {
		snap, err := m.setErrorLocked("update_checksums_missing", l10n.TR("core.update.err.checksums_missing"))
		m.mu.Unlock()
		return snap, err
	}
	if manual {
		m.userCancelledVersion = ""
	}
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	reuseDir, baseDir := "", m.stagingRootDir()
	if m.stagedDir != "" && filepath.Clean(filepath.Dir(m.stagedDir)) == filepath.Clean(baseDir) {
		if rest, ok := strings.CutPrefix(filepath.Base(m.stagedDir), "update-v"+cleanUpdateVersionSlug(rel.Version)+"-"); ok {
			if _, err := strconv.ParseUint(rest, 10, 64); err == nil {
				reuseDir = m.stagedDir
			}
		}
	}
	if reuseDir == "" && m.stagedDir != "" {
		m.removeStagedLocked()
	}
	m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = "", "", false, ""
	m.opSeq++
	m.checkSeq = 0
	opCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	sess := updateDownloadSession{seq: m.opSeq, opCtx: opCtx, cancel: cancel, rel: rel, currentVer: m.currentVersionLocked(), stagingDir: reuseDir}
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes = UpdateDownloading, 0, optPositiveInt64(rel.AssetSize)
	m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage = nil, "", ""
	m.publishLocked()
	if sess.stagingDir == "" {
		sess.stagingDir = filepath.Join(baseDir, fmt.Sprintf("update-v%s-%d", cleanUpdateVersionSlug(rel.Version), sess.seq))
	}
	sess.partPath, sess.final = filepath.Join(sess.stagingDir, rel.AssetName+".part"), filepath.Join(sess.stagingDir, rel.AssetName)
	m.stagedDir = sess.stagingDir
	m.mu.Unlock()
	defer cancel()

	if err := cmp.Or(os.MkdirAll(baseDir, 0o700), os.MkdirAll(sess.stagingDir, 0o700)); err != nil {
		return m.failDownload(sess, manual, newUpdateErr("update_staging_failed", "core.update.err.staging_dir_failed", err))
	}
	_ = os.Remove(sess.final)

	proxy := m.proxy()
	expectedHex, err := m.fetchExpectedChecksum(sess.opCtx, sess.rel, sess.currentVer, proxy)
	if err != nil {
		return m.failDownload(sess, manual, err)
	}
	client, err := m.httpClient(proxy, updateDownloadTimeout)
	if err != nil {
		return m.failDownload(sess, manual, err)
	}
	totalBytes, isFileIO, dlErr := m.downloadArtifactHTTP(sess, client, sess.rel.AssetURL, expectedHex)
	if dlErr != nil && !isFileIO && !errors.Is(dlErr, context.Canceled) && sess.opCtx.Err() == nil {
		if fbURL := m.validFallbackURL(sess.rel.AssetURL, sess.rel.FallbackAssetURL); fbURL != "" {
			_ = os.Remove(sess.partPath)
			totalBytes, _, dlErr = m.downloadArtifactHTTP(sess, client, fbURL, expectedHex)
		}
	}
	if dlErr != nil {
		return m.failDownload(sess, manual, dlErr)
	}
	var workloads UpdateActiveWorkloads
	if m.service != nil {
		workloads = m.service.ActiveUpdateWorkloads()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.seq != m.opSeq {
		if sess.stagingDir != "" && sess.stagingDir != m.stagedDir {
			_ = os.RemoveAll(sess.stagingDir)
		}
		return m.cloneStateLocked(), context.Canceled
	}
	m.cancel, m.stagedArtifact, m.stagedSHA256 = nil, sess.final, expectedHex
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes = UpdateReadyToApply, totalBytes, ptr(totalBytes)
	m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage, m.state.Workloads = nil, "", "", workloads
	m.publishLocked()
	return m.cloneStateLocked(), nil
}

func (m *updateManager) validFallbackURL(primary, fallback string) string {
	p, f := strings.TrimSpace(primary), strings.TrimSpace(fallback)
	if f == "" || f == p || !m.validateURL(f) {
		return ""
	}
	return f
}

func (m *updateManager) fetchExpectedChecksum(ctx context.Context, rel UpdateRelease, currentVer, proxy string) (string, error) {
	client, err := m.httpClient(proxy, updateVerifyTimeout)
	if err != nil {
		return "", err
	}
	call := func(u string) (string, error) {
		c, cancel := context.WithTimeout(ctx, updateVerifyTimeout)
		defer cancel()
		return m.fetchExpectedChecksumFromURL(c, client, u, rel.AssetName, currentVer)
	}
	expectedHex, err := call(rel.ChecksumsURL)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return expectedHex, err
	}
	if fbURL := m.validFallbackURL(rel.ChecksumsURL, rel.FallbackChecksumsURL); fbURL != "" {
		return call(fbURL)
	}
	return "", err
}

func (m *updateManager) fetchExpectedChecksumFromURL(ctx context.Context, client *http.Client, checksumsURL, assetName, currentVer string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_request_failed", err)
	}
	req.Header.Set("User-Agent", "InferYard-Studio/"+strings.TrimPrefix(currentVer, "v"))
	resp, err := m.wrapUpdateRedirectClient(client).Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return "", context.Canceled
		}
		if errors.Is(err, errUpdateInvalidURL) {
			return "", newUpdateErr("update_invalid_url", "core.update.err.invalid_url", err)
		}
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_download_failed", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &updateCheckError{code: "update_verify_failed", message: l10n.TRf("core.update.err.verify_http_status", "status", strconv.Itoa(resp.StatusCode))}
	}
	const maxBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", pick[error](errors.Is(err, context.Canceled) || ctx.Err() != nil, context.Canceled, newUpdateErr("update_verify_failed", "core.update.err.verify_read_failed", err))
	}
	if int64(len(raw)) > maxBytes {
		return "", newUpdateErr("update_verify_failed", "core.update.err.verify_read_failed", fmt.Errorf("SHA256SUMS exceeds %d bytes", maxBytes))
	}
	if expectedHex, ok := parseSHA256Sums(string(raw), assetName); ok {
		return expectedHex, nil
	}
	return "", newUpdateErr("update_checksum_missing", "core.update.err.checksum_missing")
}

func (m *updateManager) downloadArtifactHTTP(sess updateDownloadSession, client *http.Client, targetURL, wantSHA string) (int64, bool, error) {
	if !m.validateURL(targetURL) {
		return 0, false, newUpdateErr("update_invalid_url", "core.update.err.invalid_url", errUpdateInvalidURL)
	}
	var offset int64
	if st, err := os.Stat(sess.partPath); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
		offset = st.Size()
	}
	doReq := func(rangeStart int64) (*http.Response, error) {
		req, err := http.NewRequestWithContext(sess.opCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, newUpdateErr("update_download_failed", "core.update.err.download_interrupted", err)
		}
		req.Header.Set("User-Agent", "InferYard-Studio/"+strings.TrimPrefix(sess.currentVer, "v"))
		if rangeStart > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeStart))
		}
		resp, err := m.wrapUpdateRedirectClient(client).Do(req)
		if err != nil {
			if errors.Is(err, context.Canceled) || sess.opCtx.Err() != nil {
				return nil, context.Canceled
			}
			if errors.Is(err, errUpdateInvalidURL) {
				return nil, newUpdateErr("update_invalid_url", "core.update.err.invalid_url", err)
			}
			return nil, newUpdateErr("update_download_failed", "core.update.err.download_interrupted", err)
		}
		return resp, nil
	}
	resp, err := doReq(offset)
	if err != nil {
		return 0, false, err
	}
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
		resp.Body.Close()
		_ = os.Remove(sess.partPath)
		offset = 0
		if resp, err = doReq(0); err != nil {
			return 0, false, err
		}
	}
	defer resp.Body.Close()

	flags, totalBytes := os.O_CREATE|os.O_WRONLY|os.O_TRUNC, max(int64(0), resp.ContentLength)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if offset > 0 && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)) {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
			if resp.ContentLength > 0 {
				totalBytes = offset + resp.ContentLength
			}
		} else {
			offset = 0
		}
	case http.StatusOK:
		offset = 0
	default:
		return 0, false, &updateCheckError{code: "update_download_failed", message: l10n.TRf("core.update.err.download_http_status", "status", strconv.Itoa(resp.StatusCode))}
	}
	f, err := os.OpenFile(sess.partPath, flags, 0o600)
	if err != nil {
		return 0, true, newUpdateErr("update_staging_failed", "core.update.err.temp_file_open_failed", err)
	}
	downloaded, startedAt, lastEmit, buf := offset, time.Now(), time.Time{}, make([]byte, 64*1024)
	for {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				_ = f.Close()
				return 0, true, newUpdateErr("update_staging_failed", "core.update.err.temp_file_write_failed", wErr)
			}
			downloaded += int64(n)
			if nowT := time.Now(); lastEmit.IsZero() || nowT.Sub(lastEmit) >= updateProgressInterval || (totalBytes > 0 && downloaded >= totalBytes) {
				lastEmit = nowT
				var rate *float64
				if elapsed := nowT.Sub(startedAt).Seconds(); elapsed > 0 && downloaded > offset {
					rate = ptr(float64(downloaded-offset) / elapsed)
				}
				m.mu.Lock()
				if sess.seq == m.opSeq {
					m.state.DownloadedBytes, m.state.BytesPerSecond = downloaded, rate
					if tot := optPositiveInt64(cmp.Or(totalBytes, sess.rel.AssetSize)); tot != nil {
						m.state.TotalBytes = tot
					}
					m.publishLocked()
				}
				m.mu.Unlock()
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = f.Close()
			if errors.Is(rErr, context.Canceled) || sess.opCtx.Err() != nil {
				return 0, false, context.Canceled
			}
			return 0, false, newUpdateErr("update_download_failed", "core.update.err.download_interrupted", rErr)
		}
	}
	if err := cmp.Or(f.Sync(), f.Close()); err != nil {
		return 0, true, newUpdateErr("update_staging_failed", "core.update.err.temp_file_sync_failed", err)
	}
	actualHex, err := sha256File(sess.partPath)
	if err != nil {
		return 0, true, newUpdateErr("update_staging_failed", "core.update.err.temp_file_open_failed", err)
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToLower(actualHex)), []byte(strings.ToLower(wantSHA))) != 1 {
		_ = os.Remove(sess.partPath)
		return 0, false, newUpdateErr("update_checksum_mismatch", "core.update.err.download_checksum_mismatch", errUpdateChecksumMismatch)
	}
	if err := os.Rename(sess.partPath, sess.final); err != nil {
		return 0, true, newUpdateErr("update_staging_failed", "core.update.err.staging_finalize_failed", err)
	}
	return downloaded, false, nil
}

func (m *updateManager) resetToAvailableOrIdleLocked(recordCancel bool) {
	m.state.DownloadedBytes, m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage = 0, nil, "", ""
	if m.state.Release != nil {
		if recordCancel {
			m.userCancelledVersion = m.state.Release.Version
		}
		m.state.State, m.state.TotalBytes = UpdateAvailable, optPositiveInt64(m.state.Release.AssetSize)
		return
	}
	m.state.State, m.state.TotalBytes = UpdateIdle, nil
}

func (m *updateManager) failDownload(sess updateDownloadSession, manual bool, err error) (UpdateState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess.seq != m.opSeq {
		if sess.stagingDir != "" && sess.stagingDir != m.stagedDir {
			_ = os.RemoveAll(sess.stagingDir)
		}
		return m.cloneStateLocked(), err
	}
	var ce *updateCheckError
	keepPartial := sess.stagingDir != "" && sess.partPath != "" && sess.opCtx.Err() == nil && !errors.Is(err, context.Canceled) &&
		errors.As(err, &ce) && ce.code == "update_download_failed" && func() bool {
		st, e := os.Stat(sess.partPath)
		return e == nil && st.Mode().IsRegular() && st.Size() > 0
	}()
	if !keepPartial && sess.stagingDir != "" {
		_ = os.RemoveAll(sess.stagingDir)
	}
	m.cancel = nil
	if keepPartial {
		m.stagedDir, m.stagedArtifact, m.stagedSHA256 = sess.stagingDir, "", ""
	} else {
		m.removeStagedLocked()
	}
	if !manual || errors.Is(err, context.Canceled) || sess.opCtx.Err() != nil {
		m.resetToAvailableOrIdleLocked(false)
		m.publishLocked()
		return m.cloneStateLocked(), err
	}
	code, msg := "update_download_failed", l10n.TR("core.update.err.download_failed")
	if errors.As(err, &ce) {
		code, msg = ce.code, ce.message
	}
	m.state.DownloadedBytes, m.state.BytesPerSecond = 0, nil
	snap, _ := m.setErrorLocked(code, msg)
	return snap, err
}

// --- Apply Update & Platform Helpers ---

func (m *updateManager) applyUpdate(ctx context.Context, confirmStopWorkloads bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	if m.state.State == UpdateApplying || m.applyInFlight {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.applying_busy")
	}
	if m.state.State != UpdateReadyToApply || m.stagedArtifact == "" {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_not_ready", "core.update.err.not_ready")
	}
	m.applyInFlight = true
	artifact, stagingDir, expectedSHA := m.stagedArtifact, m.stagedDir, m.stagedSHA256
	var targetVer, releaseURL string
	if m.state.Release != nil {
		targetVer, releaseURL = m.state.Release.Version, m.state.Release.ReleaseURL
	}
	quitFn, runCmd, applyFn, skipRelaunch := m.requestQuit, m.opts.CommandRunner, m.opts.ApplyFunc, m.opts.SkipRelaunch
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.applyInFlight = false; m.mu.Unlock() }()

	failAndRemove := func(code, l10nKey string) (UpdateState, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.removeStagedLocked()
		return m.setErrorLocked(code, l10n.TR(l10nKey))
	}
	if !regularFileExists(artifact) {
		return failAndRemove("update_artifact_missing", "core.update.err.artifact_missing")
	}
	if actualSHA, err := sha256File(artifact); expectedSHA == "" || err != nil || subtle.ConstantTimeCompare([]byte(actualSHA), []byte(expectedSHA)) != 1 {
		return failAndRemove("update_checksum_mismatch", "core.update.err.apply_checksum_mismatch")
	}
	workloads, apiErr, admitted := m.service.beginUpdateApplyAdmission(confirmStopWorkloads)
	if apiErr != nil || !admitted {
		m.mu.Lock()
		defer m.mu.Unlock()
		if apiErr == nil && m.state.State == UpdateReadyToApply {
			m.state.Workloads = workloads
			m.publishLocked()
		}
		return m.cloneStateLocked(), cmp.Or[error](apiErr, ErrUpdateWorkloadActive)
	}
	keepAdmissionFrozen := false
	defer func() {
		if !keepAdmissionFrozen && m.service != nil {
			m.service.mu.Lock()
			m.service.updateApplying = false
			m.service.mu.Unlock()
		}
	}()
	target := m.inspectTarget()
	if !target.CanSelfUpdate || target.BlockCode != "" {
		msg, code := cmp.Or(target.BlockMessage, l10n.TR("core.update.err.path_unwritable_generic")), cmp.Or(target.BlockCode, "update_path_unwritable")
		m.mu.Lock()
		defer m.mu.Unlock()
		m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.Workloads, m.state.FallbackPath = false, msg, workloads, artifact
		return m.setErrorLocked(code, msg)
	}
	m.mu.Lock()
	if m.state.State != UpdateReadyToApply || m.stagedArtifact != artifact {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.state_changed")
	}
	m.opSeq++
	m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateApplying, "", ""
	m.state.Workloads, m.state.CanSelfUpdate, m.state.SelfUpdateBlock = UpdateActiveWorkloads{}, true, ""
	m.publishLocked()
	m.mu.Unlock()
	if runCmd == nil {
		runCmd = func(c context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(c, name, args...).CombinedOutput()
		}
	}
	errRecordDir := pickStr(stagingDir != "", filepath.Dir(stagingDir), m.stagingRootDir())
	plan := platformApplyPlan{
		ArtifactPath: artifact, StagingDir: stagingDir, ExePath: target.ExePath, AppPath: target.AppPath, InstallDir: target.InstallDir,
		TargetVersion: targetVer, ReleaseURL: releaseURL, ErrorRecordPath: filepath.Join(errRecordDir, updateErrorRecordFile),
		SkipRelaunch: skipRelaunch, RunCmd: runCmd,
		Shutdown: func() error {
			if m.service == nil {
				return nil
			}
			sCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			return m.service.Shutdown(sCtx)
		},
		RequestQuit: func() {
			if quitFn != nil {
				quitFn()
			}
		},
		PreserveDir: func() { m.mu.Lock(); m.preserveStagingOnExit = true; m.mu.Unlock() },
	}
	applyErr := applyPlatformUpdate(ctx, plan)
	if applyFn != nil {
		applyErr = applyFn(ctx, plan)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if applyErr != nil {
		m.preserveStagingOnExit = false
		code, msg := "update_apply_failed", l10n.TR("core.update.err.apply_failed")
		var ce *updateCheckError
		if errors.As(applyErr, &ce) {
			code, msg = ce.code, ce.message
		}
		if !slices.Contains([]string{"update_dmg_invalid", "update_dmg_attach_failed", "update_extract_failed", "update_artifact_missing"}, code) && regularFileExists(artifact) {
			m.state.FallbackPath = artifact
		} else {
			m.removeStagedLocked()
		}
		snap, _ := m.setErrorLocked(code, msg)
		return snap, applyErr
	}
	keepAdmissionFrozen = true
	return m.cloneStateLocked(), nil
}

func (m *updateManager) consumePendingApplyError() bool {
	path := filepath.Join(m.stagingRootDir(), updateErrorRecordFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	_ = os.Remove(path)
	var rec struct {
		Version    string `json:"version"`
		ReleaseURL string `json:"release_url"`
		ExitCode   int    `json:"exit_code"`
	}
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")), &rec) != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.State != UpdateIdle {
		return false
	}
	ver, urlOK := strings.TrimPrefix(strings.TrimSpace(rec.Version), "v"), m.validateURL(rec.ReleaseURL)
	if ver != "" || urlOK {
		rel := UpdateRelease{Version: ver}
		if ver != "" {
			rel.TagName, rel.Name = "v"+ver, "v"+ver
		}
		if urlOK {
			rel.ReleaseURL = rec.ReleaseURL
		}
		m.state.Release = &rel
	}
	_, _ = m.setErrorLocked("update_windows_install_failed", l10n.TR("core.update.err.windows_install_incomplete"))
	return true
}

func checkDirWritable(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("empty directory")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return cmp.Or(err, fmt.Errorf("not a directory: %s", dir))
	}
	probe, err := os.CreateTemp(dir, ".inferyard-write-probe-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

func inspectWritableDirInstallTarget(exePath string) updateInstallTarget {
	installDir := filepath.Dir(exePath)
	if checkDirWritable(installDir) != nil {
		return updateInstallTarget{ExePath: exePath, InstallDir: installDir, BlockCode: "update_path_unwritable", BlockMessage: l10n.TR("core.update.err.install_dir_unwritable")}
	}
	return updateInstallTarget{ExePath: exePath, InstallDir: installDir, CanSelfUpdate: true}
}

func requireWritableInstallDir(plan platformApplyPlan) (string, error) {
	installDir := cmp.Or(plan.InstallDir, filepath.Dir(plan.ExePath))
	if err := checkDirWritable(installDir); err != nil {
		return "", newUpdateErr("update_path_unwritable", "core.update.err.install_dir_unwritable", err)
	}
	return installDir, nil
}

func resolveDarwinAppBundle(exePath string) (string, string, string) {
	resolved := exePath
	if eval, err := filepath.EvalSymlinks(exePath); err == nil {
		resolved = eval
	}
	if strings.Contains(exePath, "/AppTranslocation/") || strings.Contains(resolved, "/AppTranslocation/") {
		return "", "update_app_translocated", l10n.TR("core.update.err.darwin_translocated")
	}
	macosDir, contentsDir, appDir := filepath.Dir(resolved), filepath.Dir(filepath.Dir(resolved)), filepath.Dir(filepath.Dir(filepath.Dir(resolved)))
	if filepath.Base(macosDir) != "MacOS" || filepath.Base(contentsDir) != "Contents" || !strings.HasSuffix(filepath.Base(appDir), ".app") {
		return "", "update_not_app_bundle", l10n.TR("core.update.err.darwin_not_app_bundle")
	}
	if checkDirWritable(filepath.Dir(appDir)) != nil {
		return "", "update_path_unwritable", l10n.TR("core.update.err.darwin_dir_unwritable")
	}
	if checkDirWritable(appDir) != nil {
		return "", "update_path_unwritable", l10n.TR("core.update.err.darwin_bundle_unwritable")
	}
	return appDir, "", ""
}

func extractUpdateTarGz(archivePath, destDir string) (string, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()

	tr, cleanDest, entries, totalBytes := tar.NewReader(gz), filepath.Clean(destDir), 0, int64(0)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if entries++; entries > maxUpdateTarEntries {
			return "", errors.New("archive contains too many entries")
		}
		cleanName := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if cleanName == "." || cleanName == "" {
			continue
		}
		if filepath.IsAbs(cleanName) || cleanName == ".." || strings.HasPrefix(cleanName, ".."+string(filepath.Separator)) || strings.ContainsRune(cleanName, 0) {
			return "", fmt.Errorf("unsafe archive entry path: %s", hdr.Name)
		}
		target := filepath.Join(cleanDest, cleanName)
		if !withinCanonicalDir(cleanDest, target) {
			return "", fmt.Errorf("archive path escapes destination: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || totalBytes > maxUpdateTarBytes || hdr.Size > maxUpdateTarBytes-totalBytes {
				return "", errors.New("archive exceeds maximum allowed size")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, cmp.Or(os.FileMode(hdr.Mode)&0o777, os.FileMode(0o644)))
			if err != nil {
				return "", err
			}
			written, copyErr := io.Copy(out, io.LimitReader(tr, min(hdr.Size, maxUpdateTarBytes-totalBytes)+1))
			if err := cmp.Or(copyErr, out.Close()); err != nil {
				return "", err
			}
			if written != hdr.Size {
				return "", fmt.Errorf("truncated archive entry: %s", hdr.Name)
			}
			totalBytes += written
		default:
			return "", fmt.Errorf("unsupported archive entry type for %s", hdr.Name)
		}
	}
	if regularFileExists(filepath.Join(cleanDest, "inferyard-studio")) {
		return cleanDest, nil
	}
	if dirEntries, err := os.ReadDir(cleanDest); err == nil {
		for _, entry := range dirEntries {
			if entry.IsDir() {
				if cand := filepath.Join(cleanDest, entry.Name()); regularFileExists(filepath.Join(cand, "inferyard-studio")) {
					return cand, nil
				}
			}
		}
	}
	return "", errors.New("extracted archive does not contain inferyard-studio executable")
}

func applyLinuxExtracted(extractedRoot, exePath string) error {
	targetDir := filepath.Dir(exePath)
	if err := checkDirWritable(targetDir); err != nil {
		return newUpdateErr("update_path_unwritable", "core.update.err.linux_dir_unwritable", err)
	}
	type repl struct {
		src, dst, staged, backup string
		existed, replaced        bool
	}
	repls := []repl{{src: filepath.Join(extractedRoot, "inferyard-studio"), dst: exePath}}
	if cliSrc := filepath.Join(extractedRoot, "inferyard"); regularFileExists(cliSrc) {
		repls = append(repls, repl{src: cliSrc, dst: filepath.Join(targetDir, "inferyard")})
	}
	defer func() {
		for _, r := range repls {
			for _, p := range []string{r.staged, r.backup} {
				if p != "" {
					_ = os.Remove(p)
				}
			}
		}
	}()
	for i := range repls {
		staged, err := stageCopyFile(repls[i].src, repls[i].dst, 0o755)
		if err != nil {
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
		repls[i].staged = staged
		if info, err := os.Lstat(repls[i].dst); err == nil && info.Mode().IsRegular() {
			bak, err := stageCopyFile(repls[i].dst, repls[i].dst, info.Mode().Perm())
			if err != nil {
				return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
			}
			repls[i].backup, repls[i].existed = bak, true
		}
	}
	for i := range repls {
		if err := os.Rename(repls[i].staged, repls[i].dst); err != nil {
			for j := i - 1; j >= 0; j-- {
				if repls[j].replaced {
					if repls[j].existed && repls[j].backup != "" {
						_ = os.Rename(repls[j].backup, repls[j].dst)
						repls[j].backup = ""
					} else if !repls[j].existed {
						_ = os.Remove(repls[j].dst)
					}
				}
			}
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
		repls[i].staged, repls[i].replaced = "", true
	}
	for _, companion := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "README.txt", "icon.png", "catalog.bundle.json"} {
		if src, dst := filepath.Join(extractedRoot, companion), filepath.Join(targetDir, companion); regularFileExists(src) {
			if tmp, err := stageCopyFile(src, dst, 0o644); err == nil && os.Rename(tmp, dst) != nil {
				_ = os.Remove(tmp)
			}
		}
	}
	return nil
}

func stageCopyFile(srcPath, dstPath string, mode os.FileMode) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".update-*")
	if err != nil {
		return "", err
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := cmp.Or(tmp.Sync(), tmp.Close(), os.Chmod(tmpPath, mode)); err != nil {
		return "", err
	}
	cleanup = false
	return tmpPath, nil
}

func windowsUpdateScriptContent() string {
	return `param([int]$TargetPid,[string]$InstallerPath,[string]$InstallDir,[string]$StagingDir,[string]$LaunchExe,[string]$ErrorRecordPath,[string]$TargetVersion,[string]$ReleaseURL)
$deadline = [DateTime]::UtcNow.AddSeconds(60)
while ([DateTime]::UtcNow -lt $deadline) { if (-not (Get-Process -Id $TargetPid -ErrorAction SilentlyContinue)) { break }; Start-Sleep -Milliseconds 150 }
$exitCode = -1
try {
  $res = Start-Process -FilePath $InstallerPath -ArgumentList @('/SP-','/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART',('/DIR="'+$InstallDir+'"')) -Wait -PassThru
  if ($null -ne $res) { $exitCode = [int]$res.ExitCode }
} catch { $exitCode = -1 } finally {
  if ($exitCode -ne 0 -and $ErrorRecordPath) {
    try { [System.IO.File]::WriteAllText($ErrorRecordPath, (@{ version=$TargetVersion; release_url=$ReleaseURL; exit_code=$exitCode } | ConvertTo-Json -Compress), [System.Text.UTF8Encoding]::new($false)) } catch {}
  }
  if ($StagingDir -and (Test-Path -LiteralPath $StagingDir)) { Remove-Item -LiteralPath $StagingDir -Recurse -Force -ErrorAction SilentlyContinue }
  if ($LaunchExe -and (Test-Path -LiteralPath $LaunchExe -PathType Leaf)) { Start-Process -FilePath $LaunchExe | Out-Null }
  if ($PSCommandPath -and (Test-Path -LiteralPath $PSCommandPath)) { Remove-Item -LiteralPath $PSCommandPath -Force -ErrorAction SilentlyContinue }
}
`
}
