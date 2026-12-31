package core

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"io"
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

const UpdateIdle, UpdateChecking, UpdateUpToDate, UpdateAvailable, UpdateDownloading, UpdateVerifying, UpdateReadyToApply, UpdateApplying, UpdateError = "idle", "checking", "up_to_date", "available", "downloading", "verifying", "ready_to_apply", "applying", "error"
const defaultUpdateAPIURL, defaultFallbackUpdateAPIURL, DefaultReleasesURL, updateDownloadTimeout = "https://updates.evolocal.ai/latest.json", "https://api.github.com/repos/evolocal/inferyard/releases/latest", "https://github.com/evolocal/inferyard/releases", 15 * time.Minute

var ErrUpdateWorkloadActive, errUpdateUnavailable, errUpdateInvalidURL, errUpdateChecksumMismatch = errors.New("active workloads must be confirmed before applying update"), errors.New("update service unavailable"), errors.New("untrusted update url"), errors.New("update checksum mismatch")
var defaultTrustedUpdateHosts = map[string]bool{"updates.evolocal.ai": true, "api.github.com": true, "github.com": true, "objects.githubusercontent.com": true, "release-assets.githubusercontent.com": true, "github-releases.githubusercontent.com": true}

type (
	githubReleaseAsset struct {
		Name                string `json:"name"`
		BrowserDownloadURL  string `json:"browser_download_url"`
		FallbackDownloadURL string `json:"fallback_download_url,omitempty"`
		Size                int64  `json:"size"`
		Digest              string `json:"digest,omitempty"`
	}
	githubReleasePayload struct {
		TagName     string               `json:"tag_name"`
		Name        string               `json:"name"`
		Body        string               `json:"body"`
		HTMLURL     string               `json:"html_url"`
		Draft       bool                 `json:"draft"`
		Prerelease  bool                 `json:"prerelease"`
		PublishedAt string               `json:"published_at"`
		Assets      []githubReleaseAsset `json:"assets"`
	}
	UpdateRelease struct {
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
	UpdateActiveWorkloads struct {
		ActiveRuns      int `json:"active_runs"`
		ActiveDownloads int `json:"active_downloads"`
	}
	UpdateState struct {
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
	updateInstallTarget struct {
		ExePath, AppPath, InstallDir, BlockCode, BlockMessage string
		CanSelfUpdate                                         bool
	}
	platformApplyPlan struct {
		ArtifactPath, StagingDir, ExePath, AppPath, InstallDir, TargetVersion, ReleaseURL, ErrorRecordPath string
		SkipRelaunch                                                                                       bool
		Shutdown                                                                                           func() error
		RequestQuit, PreserveDir                                                                           func()
		RunCmd                                                                                             func(context.Context, string, ...string) ([]byte, error)
	}
	UpdateOptions struct {
		APIURL, FallbackAPIURL, CurrentVersion, GOOS, GOARCH, StagingRoot                  string
		StartupDelay, CheckTimeout, CheckInterval, CheckRetryDelay, AutoDownloadRetryDelay time.Duration
		AutoDownloadMaxRetries                                                             int
		AllowInsecureHTTP, SkipRelaunch, DisableAutoDownload                               bool
		HTTPClient                                                                         *http.Client
		ExecutablePath                                                                     func() (string, error)
		InspectTarget                                                                      func() updateInstallTarget
		ApplyFunc                                                                          func(context.Context, platformApplyPlan) error
		CommandRunner                                                                      func(context.Context, string, ...string) ([]byte, error)
		RequestQuit                                                                        func()
	}
	updateCheckError struct {
		code, message string
		cause         error
	}
	updateManager struct {
		service                                                       *Service
		opts                                                          UpdateOptions
		allowedHosts                                                  map[string]bool
		mu                                                            sync.Mutex
		state                                                         UpdateState
		opSeq, checkSeq                                               uint64
		cancel                                                        context.CancelFunc
		startupOnce                                                   sync.Once
		stagedDir, stagedArtifact, stagedSHA256, userCancelledVersion string
		applyInFlight, preserveStagingOnExit                          bool
		requestQuit                                                   func()
	}
)

func (w UpdateActiveWorkloads) Any() bool { return w.ActiveRuns > 0 || w.ActiveDownloads > 0 }
func (e *updateCheckError) Error() string { return cmp.Or(e.message, e.code) }
func (e *updateCheckError) Unwrap() error { return e.cause }
func optPositiveInt64(v int64) *int64     { return pick(v > 0, ptr(v), (*int64)(nil)) }
func newUpdateErr(code, key string, cause ...error) *updateCheckError {
	return &updateCheckError{code: code, message: l10n.TR(key), cause: append(cause, nil)[0]}
}
func updateErrCodeMsg(err error, fbCode, fbKey string) (string, string) {
	var ce *updateCheckError
	if errors.As(err, &ce) {
		return ce.code, ce.message
	}
	return fbCode, l10n.TR(fbKey)
}
func classifyUpdateNetErr(ctx context.Context, err error, code, key string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return context.Canceled
	}
	return pick[error](errors.Is(err, errUpdateInvalidURL), newUpdateErr("update_invalid_url", "core.update.err.invalid_url", err), newUpdateErr(code, key, err))
}
func newUpdateManager(s *Service, opts UpdateOptions) *updateManager {
	if opts.APIURL = cmp.Or(strings.TrimSpace(opts.APIURL), strings.TrimSpace(os.Getenv("INFERYARD_APP_UPDATE_URL"))); opts.APIURL == "" {
		opts.APIURL, opts.FallbackAPIURL = defaultUpdateAPIURL, cmp.Or(opts.FallbackAPIURL, defaultFallbackUpdateAPIURL)
	}
	opts.GOOS, opts.GOARCH, opts.StartupDelay, opts.CheckTimeout = cmp.Or(opts.GOOS, runtime.GOOS), cmp.Or(opts.GOARCH, runtime.GOARCH), cmp.Or(opts.StartupDelay, 2*time.Second), cmp.Or(opts.CheckTimeout, 10*time.Second)
	opts.CheckInterval, opts.CheckRetryDelay, opts.AutoDownloadRetryDelay, opts.AutoDownloadMaxRetries = cmp.Or(opts.CheckInterval, 4*time.Hour), cmp.Or(opts.CheckRetryDelay, 15*time.Minute), cmp.Or(opts.AutoDownloadRetryDelay, 30*time.Second), cmp.Or(opts.AutoDownloadMaxRetries, 2)
	opts.ExecutablePath = pick(opts.ExecutablePath != nil, opts.ExecutablePath, os.Executable)
	hosts := clone(defaultTrustedUpdateHosts)
	for i, raw := range []string{opts.APIURL, opts.FallbackAPIURL} {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Host != "" && u.User == nil && u.Hostname() != "" {
			h := strings.ToLower(u.Hostname())
			hosts[h] = true
			opts.AllowInsecureHTTP = opts.AllowInsecureHTTP || (i == 0 && strings.EqualFold(u.Scheme, "http") && (h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback())))
		}
	}
	return &updateManager{service: s, opts: opts, allowedHosts: hosts, requestQuit: opts.RequestQuit, state: UpdateState{State: UpdateIdle, CurrentVersion: cmp.Or(opts.CurrentVersion, Version), CanSelfUpdate: true}}
}
func (m *updateManager) validateURL(raw string) bool {
	t := strings.TrimSpace(raw)
	u, err := url.Parse(t)
	if t == "" || strings.ContainsAny(t, " \t\r\n\x00") || err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil {
		return false
	}
	allowHTTP, hosts := false, defaultTrustedUpdateHosts
	if m != nil {
		allowHTTP, hosts = m.opts.AllowInsecureHTTP, m.allowedHosts
	}
	scheme, h := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	return (scheme == "https" || (scheme == "http" && allowHTTP && (h == "localhost" || (net.ParseIP(h) != nil && net.ParseIP(h).IsLoopback())))) && (len(hosts) == 0 || hosts[h])
}
func (m *updateManager) defaultCtx(ctx context.Context) context.Context {
	if ctx == nil && m.service != nil {
		ctx = m.service.ctx
	}
	return cmp.Or(ctx, context.Background())
}
func (m *updateManager) proxy() string {
	if m.service != nil {
		return m.service.downloadProxy()
	}
	return ""
}
func (m *updateManager) cloneStateLocked() UpdateState {
	out := clone(m.state)
	out.CurrentVersion = cmp.Or(m.opts.CurrentVersion, Version)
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
	c, _ := os.UserCacheDir()
	return cmp.Or(m.opts.StagingRoot, filepath.Join(cmp.Or(strings.TrimSpace(c), os.TempDir()), "InferYard Studio", "updates"))
}
func (m *updateManager) removeStagedLocked() {
	if m.stagedDir != "" {
		_ = os.RemoveAll(m.stagedDir)
	}
	m.stagedDir, m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = "", "", "", false, ""
}
func (m *updateManager) inspectTarget() updateInstallTarget {
	switch {
	case m.opts.InspectTarget != nil:
		return m.opts.InspectTarget()
	case m.service != nil && m.service.paths != nil:
		return updateInstallTarget{BlockCode: "update_dev_mode", BlockMessage: l10n.TR("core.update.err.dev_mode")}
	}
	if exePath, err := m.opts.ExecutablePath(); err == nil && strings.TrimSpace(exePath) != "" {
		return inspectPlatformInstallTarget(exePath)
	}
	return updateInstallTarget{BlockCode: "update_executable_unknown", BlockMessage: l10n.TR("core.update.err.executable_unknown")}
}
func (s *Service) SetUpdateQuitHook(fn func()) {
	if s != nil && s.updater != nil {
		withMu(&s.updater.mu, func() int { s.updater.requestQuit = fn; return 0 })
	}
}
func (s *Service) activeUpdateWorkloadsLocked() (w UpdateActiveWorkloads) {
	for _, r := range s.runs {
		w.ActiveRuns += pick(!terminal(r.Task.State), 1, 0)
	}
	for _, d := range s.downloads {
		w.ActiveDownloads += pick(d.Task.State == "downloading", 1, 0)
	}
	return w
}
func (s *Service) ActiveUpdateWorkloads() UpdateActiveWorkloads {
	if s == nil {
		return UpdateActiveWorkloads{}
	}
	return withMu(&s.mu, s.activeUpdateWorkloadsLocked)
}
func (s *Service) UpdateStatus() UpdateState {
	if s == nil || s.updater == nil {
		return UpdateState{State: UpdateIdle, CurrentVersion: Version}
	}
	w, snap := s.ActiveUpdateWorkloads(), withMu(&s.updater.mu, s.updater.cloneStateLocked)
	if slices.Contains([]string{UpdateAvailable, UpdateReadyToApply, UpdateDownloading, UpdateVerifying}, snap.State) {
		snap.Workloads = w
	}
	return snap
}
func (s *Service) StartBackgroundUpdateCheck() {
	if s == nil || s.updater == nil {
		return
	}
	s.updater.startupOnce.Do(func() {
		m := s.updater
		p := filepath.Join(m.stagingRootDir(), "last-apply-error.json")
		var rec map[string]any
		if raw, err := os.ReadFile(p); err == nil {
			_ = os.Remove(p)
			if json.Unmarshal([]byte(strings.TrimPrefix(string(raw), "\uFEFF")), &rec) == nil {
				m.mu.Lock()
				if m.state.State == UpdateIdle {
					if ver, rawURL := strings.TrimPrefix(strings.TrimSpace(str(text(rec["version"]))), "v"), str(text(rec["release_url"])); ver != "" || m.validateURL(rawURL) {
						m.state.Release = &UpdateRelease{Version: ver, TagName: pickStr(ver != "", "v"+ver, ""), Name: pickStr(ver != "", "v"+ver, ""), ReleaseURL: pickStr(m.validateURL(rawURL), rawURL, "")}
					}
					_, _ = m.setErrorLocked("update_windows_install_failed", l10n.TR("core.update.err.windows_install_incomplete"))
				}
				m.mu.Unlock()
			}
		}
		go func() {
			for sleepContext(s.ctx, m.opts.StartupDelay); s.ctx.Err() == nil; {
				st, err := m.checkForUpdate(s.ctx, false)
				if err == nil {
					m.maybeAutoDownload(s.ctx, st, false)
				} else if !errors.Is(err, context.Canceled) && s.ctx.Err() == nil {
					coreLog().Warn("studio_update_check_failed", "error", err)
				}
				if delay := pick(err != nil && !errors.Is(err, context.Canceled) && m.opts.CheckRetryDelay > 0 && (m.opts.CheckInterval == 0 || m.opts.CheckRetryDelay < m.opts.CheckInterval), m.opts.CheckRetryDelay, m.opts.CheckInterval); delay <= 0 || !sleepContext(s.ctx, delay) {
					return
				}
			}
		}()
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
	m := s.updater
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.State != UpdateApplying && !m.applyInFlight {
		if m.cancel != nil {
			m.cancel()
		}
		m.opSeq, m.checkSeq, m.cancel = m.opSeq+1, 0, nil
		m.removeStagedLocked()
		m.resetToAvailableOrIdleLocked(true)
		m.publishLocked()
	}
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
func (m *updateManager) maybeAutoDownload(ctx context.Context, st UpdateState, async bool) {
	if st.State != UpdateAvailable || !st.CanSelfUpdate || st.Release == nil {
		return
	}
	if async {
		go m.maybeAutoDownload(ctx, st, false)
		return
	}
	canRetry := func(seq uint64) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		r := m.state.Release
		return !m.opts.DisableAutoDownload && !m.applyInFlight && m.state.State == UpdateAvailable && (seq == 0 || m.state.Seq == seq) && m.state.CanSelfUpdate && r != nil && r.Version == st.Release.Version && m.userCancelledVersion != r.Version && r.AssetURL != "" && r.ChecksumsURL != ""
	}
	for attempt, seq, maxR := 0, st.Seq, max(m.opts.AutoDownloadMaxRetries, 0); attempt <= maxR && ctx.Err() == nil && canRetry(seq); attempt++ {
		cur, err := m.downloadUpdateWithSeq(ctx, false, seq)
		var ce *updateCheckError
		if err == nil || errors.Is(err, context.Canceled) || ctx.Err() != nil || attempt >= maxR || (errors.As(err, &ce) && ce.code != "update_download_failed" && ce.code != "update_verify_failed") || !canRetry(cur.Seq) || !sleepContext(ctx, m.opts.AutoDownloadRetryDelay<<min(attempt, 6)) {
			return
		}
		seq = cur.Seq
	}
}
func newProxyHTTPClient(proxyRaw string, timeout time.Duration) (*http.Client, error) {
	tr := &http.Transport{Proxy: sysproxy.FallbackProxyFunc}
	if t := strings.TrimSpace(proxyRaw); t != "" {
		proxyURL, err := url.Parse(t)
		if !ValidateDownloadProxy(t) || err != nil {
			return nil, cmp.Or(err, errors.New("invalid proxy"))
		}
		tr.Proxy = http.ProxyURL(proxyURL)
	}
	return &http.Client{Transport: tr, Timeout: timeout}, nil
}
func httpGetJSON(ctx context.Context, client *http.Client, rawURL, accept, userAgent string, maxBytes int64, dst any) (int, error) {
	status, body, err := httpGetBounded(ctx, client, rawURL, accept, userAgent, maxBytes)
	if err != nil || (status != 0 && status != http.StatusOK) {
		return status, pick(status != 0 && status != http.StatusOK, fmt.Errorf("http status %d", status), err)
	}
	return status, json.Unmarshal(body, dst)
}
func (m *updateManager) httpClient(proxyRaw string, timeout time.Duration) (*http.Client, error) {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient, nil
	}
	c, err := newProxyHTTPClient(proxyRaw, timeout)
	return c, pick[error](err != nil, newUpdateErr("update_invalid_proxy", "core.update.err.invalid_proxy", err), nil)
}
func (m *updateManager) doUpdateGET(ctx context.Context, client *http.Client, rawURL, accept, userAgent string, rangeStart int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for _, h := range [][2]string{{"Accept", accept}, {"User-Agent", userAgent}, {"Range", pickStr(rangeStart > 0, fmt.Sprintf("bytes=%d-", rangeStart), "")}} {
		if h[1] != "" {
			req.Header.Set(h[0], h[1])
		}
	}
	copied, prev := *client, pick(client.CheckRedirect != nil, client.CheckRedirect, func(_ *http.Request, via []*http.Request) error {
		return pick(len(via) >= 10, errors.New("stopped after 10 redirects"), error(nil))
	})
	copied.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		return cmp.Or(prev(r, via), pick(m.validateURL(r.URL.String()), error(nil), fmt.Errorf("%w: %s", errUpdateInvalidURL, r.URL.String())))
	}
	return copied.Do(req)
}
func (m *updateManager) fetchValidated(ctx context.Context, client *http.Client, rawURL, accept, ua string, timeout time.Duration, limit int64) (int, http.Header, []byte, error) {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := m.doUpdateGET(c, client, rawURL, accept, ua, 0)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	var body []byte
	if resp.StatusCode == http.StatusOK {
		body, err = io.ReadAll(io.LimitReader(resp.Body, limit))
	}
	return resp.StatusCode, resp.Header, body, err
}
func (m *updateManager) checkForUpdate(ctx context.Context, manual bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	busy := m.applyInFlight || slices.Contains([]string{UpdateDownloading, UpdateVerifying, UpdateApplying}, m.state.State)
	checking := (m.checkSeq != 0 && m.checkSeq == m.opSeq) || m.state.State == UpdateChecking
	if busy || (!manual && (checking || !slices.Contains([]string{UpdateIdle, UpdateUpToDate, UpdateAvailable}, m.state.State))) {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, pick[error](busy && manual, newUpdateErr("update_busy", "core.update.err.busy"), nil)
	}
	if checking && m.cancel != nil {
		m.cancel()
	}
	prevState, prevArtifact, prevSHA, prevRel := m.state.State, m.stagedArtifact, m.stagedSHA256, cmp.Or(m.state.Release, &UpdateRelease{})
	m.opSeq++
	seq := m.opSeq
	opCtx, cancel := context.WithCancel(ctx)
	m.checkSeq, m.cancel, m.userCancelledVersion = seq, cancel, pickStr(manual, "", m.userCancelledVersion)
	if manual || prevState == UpdateIdle {
		m.state.State, m.state.ManualCheck, m.state.ErrorCode, m.state.ErrorMessage, m.state.Workloads = UpdateChecking, manual, "", "", UpdateActiveWorkloads{}
		m.publishLocked()
	}
	m.mu.Unlock()
	defer cancel()
	rel, newer, checkErr := m.fetchLatestRelease(opCtx, cmp.Or(m.opts.CurrentVersion, Version), m.proxy())
	target, workloads, reuseReady, reusedSize := updateInstallTarget{}, UpdateActiveWorkloads{}, false, int64(0)
	if checkErr == nil && newer {
		target, workloads = m.inspectTarget(), m.service.ActiveUpdateWorkloads()
		if st, err := os.Stat(prevArtifact); prevArtifact != "" && prevSHA != "" && prevRel.Version == rel.Version && prevRel.AssetName == rel.AssetName && err == nil && st.Mode().IsRegular() {
			reuseReady, reusedSize = true, st.Size()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if seq != m.opSeq {
		return m.cloneStateLocked(), opCtx.Err()
	}
	m.checkSeq, m.cancel = 0, nil
	if checkErr != nil {
		if manual {
			m.state.CheckedAt = now()
			snap, _ := m.setErrorLocked(updateErrCodeMsg(checkErr, "update_check_failed", "core.update.err.check_failed"))
			return snap, checkErr
		}
		if m.state.State == UpdateChecking {
			m.state.State, m.state.ErrorCode, m.state.ErrorMessage = UpdateIdle, "", ""
			m.publishLocked()
		}
		return m.cloneStateLocked(), checkErr
	}
	m.state.CheckedAt, m.state.ErrorCode, m.state.ErrorMessage, m.state.BytesPerSecond = now(), "", "", nil
	if !newer {
		m.removeStagedLocked()
		m.state.State, m.state.Release, m.state.DownloadedBytes, m.state.TotalBytes, m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.Workloads = UpdateUpToDate, nil, 0, nil, true, "", UpdateActiveWorkloads{}
	} else if noAsset := target.CanSelfUpdate && (rel.AssetURL == "" || rel.ChecksumsURL == ""); reuseReady && m.stagedArtifact == prevArtifact && m.stagedSHA256 == prevSHA {
		m.state.State, m.state.Release, m.state.Workloads, m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.FallbackPath, m.state.DownloadedBytes, m.state.TotalBytes = UpdateReadyToApply, &rel, workloads, target.CanSelfUpdate && !noAsset, pickStr(noAsset, l10n.TR("core.update.err.no_compatible_asset"), target.BlockMessage), "", reusedSize, optPositiveInt64(cmp.Or(reusedSize, rel.AssetSize))
	} else {
		m.removeStagedLocked()
		m.state.State, m.state.Release, m.state.Workloads, m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.DownloadedBytes, m.state.TotalBytes = UpdateAvailable, &rel, workloads, target.CanSelfUpdate && !noAsset, pickStr(noAsset, l10n.TR("core.update.err.no_compatible_asset"), target.BlockMessage), 0, optPositiveInt64(rel.AssetSize)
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
	var firstErr error
	for _, targetURL := range []string{m.opts.APIURL, m.opts.FallbackAPIURL} {
		if strings.TrimSpace(targetURL) == "" {
			break
		}
		if !m.validateURL(targetURL) {
			firstErr = cmp.Or[error](firstErr, newUpdateErr("update_invalid_url", "core.update.err.invalid_url"))
			continue
		}
		status, hdr, body, err := m.fetchValidated(ctx, client, targetURL, pickStr(strings.HasPrefix(strings.ToLower(strings.TrimSpace(targetURL)), "https://api.github.com/"), "application/vnd.github+json", "application/json"), "InferYard-Studio/"+currentVer.String(), m.opts.CheckTimeout, 4<<20)
		if err != nil && (errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)) {
			return UpdateRelease{}, false, err
		}
		var payload githubReleasePayload
		switch {
		case err != nil:
			firstErr = cmp.Or(firstErr, pick[error](errors.Is(err, context.DeadlineExceeded) && status == 0, newUpdateErr("update_timeout", "core.update.err.check_timeout", err), newUpdateErr("update_network_error", pickStr(status == http.StatusOK, "core.update.err.read_release_failed", "core.update.err.network_error"), err)))
			continue
		case status == http.StatusNotFound:
			continue
		case status == http.StatusTooManyRequests || (status == http.StatusForbidden && (hdr.Get("X-RateLimit-Remaining") == "0" || strings.TrimSpace(hdr.Get("Retry-After")) != "")):
			firstErr = cmp.Or[error](firstErr, newUpdateErr("update_rate_limited", "core.update.err.rate_limited"))
			continue
		case status != http.StatusOK || json.Unmarshal(body, &payload) != nil:
			firstErr = cmp.Or(firstErr, pick[error](status != http.StatusOK, &updateCheckError{code: "update_check_failed", message: l10n.TRf("core.update.err.check_http_status", "status", strconv.Itoa(status))}, newUpdateErr("update_parse_failed", "core.update.err.parse_failed")))
			continue
		}
		latestVer, ok := version.ParseSemver(payload.TagName)
		if payload.Draft || payload.Prerelease || !ok || version.CompareSemver(latestVer, currentVer) <= 0 {
			return UpdateRelease{}, false, nil
		}
		rel := UpdateRelease{Version: latestVer.String(), TagName: payload.TagName, Name: cmp.Or(strings.TrimSpace(payload.Name), "v"+latestVer.String()), Notes: strings.TrimSpace(payload.Body), PublishedAt: payload.PublishedAt, ReleaseURL: pickStr(m.validateURL(payload.HTMLURL), payload.HTMLURL, "")}
		suffix := map[string]string{"darwin/arm64": "darwin-arm64.dmg", "windows/amd64": "windows-amd64.exe", "linux/amd64": "linux-amd64.tar.gz"}[m.opts.GOOS+"/"+m.opts.GOARCH]
		wantAsset := pickStr(rel.Version != "" && suffix != "", fmt.Sprintf("inferyard-studio-v%s-%s", strings.TrimPrefix(rel.Version, "v"), suffix), "")
		resolveFB := func(name, primary, explicit string) string {
			primary, fb := strings.TrimSpace(primary), strings.TrimSpace(explicit)
			if pu, err := url.Parse(primary); fb == "" && targetURL == defaultUpdateAPIURL && m.opts.APIURL == defaultUpdateAPIURL && strings.TrimSpace(rel.TagName) != "" && name != "" && (err != nil || !strings.EqualFold(pu.Scheme, "https") || !strings.EqualFold(pu.Hostname(), "github.com") || (pu.Port() != "" && pu.Port() != "443") || !strings.HasPrefix(strings.ToLower(pu.Path), "/evolocal/inferyard/releases/download/")) {
				fb = DefaultReleasesURL + "/download/" + url.PathEscape(strings.TrimSpace(rel.TagName)) + "/" + url.PathEscape(name)
			}
			return pickStr(fb != "" && fb != primary && m.validateURL(fb), fb, "")
		}
		for _, a := range payload.Assets {
			if pURL := strings.TrimSpace(a.BrowserDownloadURL); m.validateURL(pURL) && wantAsset != "" && a.Name == wantAsset {
				rel.AssetName, rel.AssetURL, rel.AssetSize, rel.FallbackAssetURL = a.Name, pURL, a.Size, resolveFB(a.Name, pURL, a.FallbackDownloadURL)
			} else if m.validateURL(pURL) && a.Name == "SHA256SUMS" {
				rel.ChecksumsURL, rel.FallbackChecksumsURL = pURL, resolveFB(a.Name, pURL, a.FallbackDownloadURL)
			}
		}
		return rel, true, nil
	}
	return UpdateRelease{}, false, firstErr
}
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return pickStr(err == nil, fmt.Sprintf("%x", h.Sum(nil)), ""), err
}
func (m *updateManager) downloadUpdateWithSeq(ctx context.Context, manual bool, expectedSeq uint64) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	busy := m.applyInFlight || slices.Contains([]string{UpdateChecking, UpdateDownloading, UpdateVerifying, UpdateApplying}, m.state.State)
	noop := (expectedSeq != 0 && (m.state.Seq != expectedSeq || m.state.State != UpdateAvailable)) || (m.state.State == UpdateReadyToApply && m.stagedArtifact != "" && regularFileExists(m.stagedArtifact))
	if busy || noop || m.state.Release == nil {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, pick[error](busy, newUpdateErr("update_busy", "core.update.err.busy"), pick[error](noop, nil, newUpdateErr("update_not_available", "core.update.err.not_available")))
	}
	rel := *m.state.Release
	if miss := rel.AssetName == "" || !m.validateURL(rel.AssetURL); miss || !m.validateURL(rel.ChecksumsURL) {
		snap, err := m.setErrorLocked(pickStr(miss, "update_asset_missing", "update_checksums_missing"), l10n.TR(pickStr(miss, "core.update.err.asset_missing", "core.update.err.checksums_missing")))
		m.mu.Unlock()
		return snap, err
	}
	if m.cancel != nil {
		m.cancel()
	}
	slug := cmp.Or(strings.Map(func(r rune) rune {
		return pick((r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '.' || r == '-' || r == '_', r, '_')
	}, strings.TrimSpace(rel.Version)), "unknown")
	baseDir := m.stagingRootDir()
	rest, cutOK := strings.CutPrefix(filepath.Base(m.stagedDir), "update-v"+slug+"-")
	if _, err := strconv.ParseUint(rest, 10, 64); m.stagedDir == "" || filepath.Clean(filepath.Dir(m.stagedDir)) != filepath.Clean(baseDir) || !cutOK || err != nil {
		m.removeStagedLocked()
	}
	m.opSeq++
	seq := m.opSeq
	opCtx, cancel := context.WithCancel(ctx)
	stagingDir := cmp.Or(m.stagedDir, filepath.Join(baseDir, fmt.Sprintf("update-v%s-%d", slug, seq)))
	partPath, final, ua := filepath.Join(stagingDir, rel.AssetName+".part"), filepath.Join(stagingDir, rel.AssetName), "InferYard-Studio/"+strings.TrimPrefix(cmp.Or(m.opts.CurrentVersion, Version), "v")
	m.cancel, m.checkSeq, m.userCancelledVersion, m.stagedDir, m.stagedArtifact, m.stagedSHA256, m.preserveStagingOnExit, m.state.FallbackPath = cancel, 0, pickStr(manual, "", m.userCancelledVersion), stagingDir, "", "", false, ""
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes, m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage = UpdateDownloading, 0, optPositiveInt64(rel.AssetSize), nil, "", ""
	m.publishLocked()
	m.mu.Unlock()
	defer cancel()
	fail := func(err error) (UpdateState, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if seq != m.opSeq {
			if stagingDir != "" && stagingDir != m.stagedDir {
				_ = os.RemoveAll(stagingDir)
			}
			return m.cloneStateLocked(), err
		}
		var ce *updateCheckError
		m.cancel = nil
		if st, sErr := os.Stat(partPath); stagingDir != "" && opCtx.Err() == nil && !errors.Is(err, context.Canceled) && errors.As(err, &ce) && ce.code == "update_download_failed" && sErr == nil && st.Mode().IsRegular() && st.Size() > 0 {
			m.stagedDir, m.stagedArtifact, m.stagedSHA256 = stagingDir, "", ""
		} else {
			_ = os.RemoveAll(stagingDir)
			m.removeStagedLocked()
		}
		if !manual || errors.Is(err, context.Canceled) || opCtx.Err() != nil {
			m.resetToAvailableOrIdleLocked(false)
			m.publishLocked()
			return m.cloneStateLocked(), err
		}
		m.state.DownloadedBytes, m.state.BytesPerSecond = 0, nil
		snap, _ := m.setErrorLocked(updateErrCodeMsg(err, "update_download_failed", "core.update.err.download_failed"))
		return snap, err
	}
	if err := cmp.Or(os.MkdirAll(baseDir, 0o700), os.MkdirAll(stagingDir, 0o700)); err != nil {
		return fail(newUpdateErr("update_staging_failed", "core.update.err.staging_dir_failed", err))
	}
	_ = os.Remove(final)
	client, err := m.httpClient(m.proxy(), updateDownloadTimeout)
	if err != nil {
		return fail(err)
	}
	expectedHex := ""
	for i, u := range []string{rel.ChecksumsURL, strings.TrimSpace(rel.FallbackChecksumsURL)} {
		if i == 1 && (err == nil || errors.Is(err, context.Canceled) || opCtx.Err() != nil || u == "" || u == strings.TrimSpace(rel.ChecksumsURL) || !m.validateURL(u)) {
			break
		}
		status, _, raw, fErr := m.fetchValidated(opCtx, client, u, "", ua, 30*time.Second, (1<<20)+1)
		switch {
		case fErr != nil:
			err = classifyUpdateNetErr(opCtx, fErr, "update_verify_failed", pickStr(status == http.StatusOK, "core.update.err.verify_read_failed", "core.update.err.verify_download_failed"))
		case status != http.StatusOK:
			err = &updateCheckError{code: "update_verify_failed", message: l10n.TRf("core.update.err.verify_http_status", "status", strconv.Itoa(status))}
		case len(raw) > 1<<20:
			err = newUpdateErr("update_verify_failed", "core.update.err.verify_read_failed", fmt.Errorf("SHA256SUMS exceeds %d bytes", 1<<20))
		default:
			found := ""
			for line := range strings.SplitSeq(string(raw), "\n") {
				if f := strings.Fields(strings.TrimSuffix(line, "\r")); len(f) >= 2 && !strings.HasPrefix(f[0], "#") && isHex64(strings.ToLower(f[0])) && strings.TrimPrefix(strings.TrimPrefix(f[1], "*"), "./") == rel.AssetName {
					if sum := strings.ToLower(f[0]); found != "" && found != sum {
						found = ""
						break
					}
					found = strings.ToLower(f[0])
				}
			}
			expectedHex, err = found, pick[error](found != "", nil, newUpdateErr("update_checksum_missing", "core.update.err.checksum_missing"))
		}
	}
	if err != nil {
		return fail(err)
	}
	var totalBytes int64
	var dlErr error
	for i, targetURL := range []string{rel.AssetURL, strings.TrimSpace(rel.FallbackAssetURL)} {
		if i == 1 {
			if dlErr == nil || errors.Is(dlErr, context.Canceled) || opCtx.Err() != nil || targetURL == "" || targetURL == strings.TrimSpace(rel.AssetURL) || !m.validateURL(targetURL) {
				break
			}
			_ = os.Remove(partPath)
		}
		offset := int64(0)
		if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			offset = st.Size()
		}
		resp, err := m.doUpdateGET(opCtx, client, targetURL, "", ua, offset)
		if err == nil && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
			_, _, offset = resp.Body.Close(), os.Remove(partPath), 0
			resp, err = m.doUpdateGET(opCtx, client, targetURL, "", ua, 0)
		}
		if err != nil {
			dlErr = classifyUpdateNetErr(opCtx, err, "update_download_failed", "core.update.err.download_interrupted")
			continue
		}
		flags, total := os.O_CREATE|os.O_WRONLY|os.O_TRUNC, max(int64(0), resp.ContentLength)
		if resp.StatusCode == http.StatusPartialContent && offset > 0 && strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)) {
			flags, total = os.O_CREATE|os.O_WRONLY|os.O_APPEND, pick(resp.ContentLength > 0, offset+resp.ContentLength, total)
		} else if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			offset = 0
		} else {
			_ = resp.Body.Close()
			dlErr = &updateCheckError{code: "update_download_failed", message: l10n.TRf("core.update.err.download_http_status", "status", strconv.Itoa(resp.StatusCode))}
			continue
		}
		f, err := os.OpenFile(partPath, flags, 0o600)
		if err != nil {
			_ = resp.Body.Close()
			return fail(newUpdateErr("update_staging_failed", "core.update.err.temp_file_open_failed", err))
		}
		downloaded, startedAt, lastEmit, buf, rErr := offset, time.Now(), time.Time{}, make([]byte, 64*1024), error(nil)
		for n := 0; rErr == nil; {
			if n, rErr = resp.Body.Read(buf); n > 0 {
				if _, wErr := f.Write(buf[:n]); wErr != nil {
					_, _ = f.Close(), resp.Body.Close()
					return fail(newUpdateErr("update_staging_failed", "core.update.err.temp_file_write_failed", wErr))
				}
				downloaded += int64(n)
				if nowT := time.Now(); lastEmit.IsZero() || nowT.Sub(lastEmit) >= 250*time.Millisecond || (total > 0 && downloaded >= total) {
					lastEmit = nowT
					m.mu.Lock()
					if seq == m.opSeq {
						elapsed := nowT.Sub(startedAt).Seconds()
						m.state.DownloadedBytes, m.state.BytesPerSecond, m.state.TotalBytes = downloaded, pick(elapsed > 0 && downloaded > offset, ptr(float64(downloaded-offset)/elapsed), (*float64)(nil)), cmp.Or(optPositiveInt64(cmp.Or(total, rel.AssetSize)), m.state.TotalBytes)
						m.publishLocked()
					}
					m.mu.Unlock()
				}
			}
		}
		_ = resp.Body.Close()
		if rErr != io.EOF {
			_ = f.Close()
			dlErr = classifyUpdateNetErr(opCtx, rErr, "update_download_failed", "core.update.err.download_interrupted")
			continue
		}
		if err := cmp.Or(f.Sync(), f.Close()); err != nil {
			return fail(newUpdateErr("update_staging_failed", "core.update.err.temp_file_sync_failed", err))
		}
		if actualHex, err := sha256File(partPath); err != nil {
			return fail(newUpdateErr("update_staging_failed", "core.update.err.temp_file_open_failed", err))
		} else if subtle.ConstantTimeCompare([]byte(actualHex), []byte(expectedHex)) != 1 {
			_ = os.Remove(partPath)
			dlErr = newUpdateErr("update_checksum_mismatch", "core.update.err.download_checksum_mismatch", errUpdateChecksumMismatch)
			continue
		}
		if err := os.Rename(partPath, final); err != nil {
			return fail(newUpdateErr("update_staging_failed", "core.update.err.staging_finalize_failed", err))
		}
		totalBytes, dlErr = downloaded, nil
		break
	}
	if dlErr != nil {
		return fail(dlErr)
	}
	workloads := m.service.ActiveUpdateWorkloads()
	m.mu.Lock()
	defer m.mu.Unlock()
	if seq != m.opSeq {
		if stagingDir != "" && stagingDir != m.stagedDir {
			_ = os.RemoveAll(stagingDir)
		}
		return m.cloneStateLocked(), context.Canceled
	}
	m.cancel, m.stagedArtifact, m.stagedSHA256 = nil, final, expectedHex
	m.state.State, m.state.DownloadedBytes, m.state.TotalBytes, m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage, m.state.Workloads = UpdateReadyToApply, totalBytes, ptr(totalBytes), nil, "", "", workloads
	m.publishLocked()
	return m.cloneStateLocked(), nil
}
func (m *updateManager) resetToAvailableOrIdleLocked(recordCancel bool) {
	m.state.DownloadedBytes, m.state.BytesPerSecond, m.state.ErrorCode, m.state.ErrorMessage, m.state.State, m.state.TotalBytes = 0, nil, "", "", UpdateIdle, nil
	if r := m.state.Release; r != nil {
		m.userCancelledVersion, m.state.State, m.state.TotalBytes = pickStr(recordCancel, r.Version, m.userCancelledVersion), UpdateAvailable, optPositiveInt64(r.AssetSize)
	}
}
func (m *updateManager) applyUpdate(ctx context.Context, confirmStopWorkloads bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	if busy := m.state.State == UpdateApplying || m.applyInFlight; busy || m.state.State != UpdateReadyToApply || m.stagedArtifact == "" {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr(pickStr(busy, "update_busy", "update_not_ready"), pickStr(busy, "core.update.err.applying_busy", "core.update.err.not_ready"))
	}
	m.applyInFlight = true
	rel := cmp.Or(m.state.Release, &UpdateRelease{})
	artifact, stagingDir, expectedSHA, quitFn, frozeService := m.stagedArtifact, m.stagedDir, m.stagedSHA256, m.requestQuit, false
	m.mu.Unlock()
	defer func() {
		withMu(&m.mu, func() int { m.applyInFlight = false; return 0 })
		if frozeService && m.service != nil {
			withMu(&m.service.mu, func() int { m.service.updateApplying = false; return 0 })
		}
	}()
	if !regularFileExists(artifact) {
		return m.failApplyLocked("update_artifact_missing", l10n.TR("core.update.err.artifact_missing"), true, "")
	}
	if actualSHA, err := sha256File(artifact); expectedSHA == "" || err != nil || subtle.ConstantTimeCompare([]byte(actualSHA), []byte(expectedSHA)) != 1 {
		return m.failApplyLocked("update_checksum_mismatch", l10n.TR("core.update.err.apply_checksum_mismatch"), true, "")
	}
	var workloads UpdateActiveWorkloads
	var admitErr error
	if m.service != nil {
		m.service.mu.Lock()
		if m.service.closing || m.service.updateApplying {
			admitErr = pick(m.service.closing, Err("service_closing"), Conflict("update_applying"))
		} else if workloads = m.service.activeUpdateWorkloadsLocked(); workloads.Any() && !confirmStopWorkloads {
			admitErr = ErrUpdateWorkloadActive
		} else {
			m.service.updateApplying, frozeService = true, true
		}
		m.service.mu.Unlock()
	}
	if admitErr != nil {
		return withMu(&m.mu, func() UpdateState {
			if admitErr == ErrUpdateWorkloadActive && m.state.State == UpdateReadyToApply {
				m.state.Workloads = workloads
				m.publishLocked()
			}
			return m.cloneStateLocked()
		}), admitErr
	}
	target := m.inspectTarget()
	m.mu.Lock()
	if !target.CanSelfUpdate || target.BlockCode != "" {
		msg := cmp.Or(target.BlockMessage, l10n.TR("core.update.err.path_unwritable_generic"))
		m.state.CanSelfUpdate, m.state.SelfUpdateBlock, m.state.Workloads, m.state.FallbackPath = false, msg, workloads, artifact
		snap, err := m.setErrorLocked(cmp.Or(target.BlockCode, "update_path_unwritable"), msg)
		m.mu.Unlock()
		return snap, err
	}
	if m.state.State != UpdateReadyToApply || m.stagedArtifact != artifact {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		return snap, newUpdateErr("update_busy", "core.update.err.state_changed")
	}
	m.opSeq++
	m.state.State, m.state.ErrorCode, m.state.ErrorMessage, m.state.Workloads, m.state.CanSelfUpdate, m.state.SelfUpdateBlock = UpdateApplying, "", "", UpdateActiveWorkloads{}, true, ""
	m.publishLocked()
	m.mu.Unlock()
	plan := platformApplyPlan{
		ArtifactPath: artifact, StagingDir: stagingDir, ExePath: target.ExePath, AppPath: target.AppPath, InstallDir: target.InstallDir, TargetVersion: rel.Version, ReleaseURL: rel.ReleaseURL,
		ErrorRecordPath: filepath.Join(pickStr(stagingDir != "", filepath.Dir(stagingDir), m.stagingRootDir()), "last-apply-error.json"), SkipRelaunch: m.opts.SkipRelaunch,
		RunCmd: pick(m.opts.CommandRunner != nil, m.opts.CommandRunner, func(c context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(c, name, args...).CombinedOutput()
		}),
		RequestQuit: pick(quitFn != nil, quitFn, func() {}), PreserveDir: func() { withMu(&m.mu, func() int { m.preserveStagingOnExit = true; return 0 }) },
		Shutdown: func() error {
			if m.service == nil {
				return nil
			}
			sCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			return m.service.Shutdown(sCtx)
		},
	}
	if applyErr := pick(m.opts.ApplyFunc != nil, m.opts.ApplyFunc, applyPlatformUpdate)(ctx, plan); applyErr != nil {
		code, msg := updateErrCodeMsg(applyErr, "update_apply_failed", "core.update.err.apply_failed")
		drop := slices.Contains([]string{"update_dmg_invalid", "update_dmg_attach_failed", "update_extract_failed", "update_artifact_missing"}, code) || !regularFileExists(artifact)
		snap, _ := m.failApplyLocked(code, msg, drop, pickStr(!drop, artifact, ""))
		return snap, applyErr
	}
	frozeService = false
	return withMu(&m.mu, m.cloneStateLocked), nil
}
func (m *updateManager) failApplyLocked(code, msg string, drop bool, fallback string) (UpdateState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.preserveStagingOnExit, m.state.FallbackPath = false, fallback
	if drop {
		m.removeStagedLocked()
	}
	return m.setErrorLocked(code, msg)
}
func checkDirWritable(dir string) error {
	if info, err := os.Stat(strings.TrimSpace(dir)); strings.TrimSpace(dir) == "" || err != nil || !info.IsDir() {
		return cmp.Or(err, fmt.Errorf("not a directory: %s", dir))
	}
	probe, err := os.CreateTemp(dir, ".inferyard-write-probe-*")
	if err == nil {
		_, _ = probe.Close(), os.Remove(probe.Name())
	}
	return err
}
func inspectWritableDirInstallTarget(exePath string) updateInstallTarget {
	dir := filepath.Dir(exePath)
	ok := checkDirWritable(dir) == nil
	return updateInstallTarget{ExePath: exePath, InstallDir: dir, CanSelfUpdate: ok, BlockCode: pickStr(ok, "", "update_path_unwritable"), BlockMessage: pickStr(ok, "", l10n.TR("core.update.err.install_dir_unwritable"))}
}
func requireWritableInstallDir(plan platformApplyPlan) (string, error) {
	dir := cmp.Or(plan.InstallDir, filepath.Dir(plan.ExePath))
	err := checkDirWritable(dir)
	return pickStr(err == nil, dir, ""), pick[error](err != nil, newUpdateErr("update_path_unwritable", "core.update.err.install_dir_unwritable", err), nil)
}
func resolveDarwinAppBundle(exePath string) (string, string, string) {
	resolved, err := filepath.EvalSymlinks(exePath)
	resolved = pickStr(err == nil, resolved, exePath)
	if strings.Contains(exePath, "/AppTranslocation/") || strings.Contains(resolved, "/AppTranslocation/") {
		return "", "update_app_translocated", l10n.TR("core.update.err.darwin_translocated")
	}
	appDir := filepath.Dir(filepath.Dir(filepath.Dir(resolved)))
	if filepath.Base(filepath.Dir(resolved)) != "MacOS" || filepath.Base(filepath.Dir(filepath.Dir(resolved))) != "Contents" || !strings.HasSuffix(filepath.Base(appDir), ".app") {
		return "", "update_not_app_bundle", l10n.TR("core.update.err.darwin_not_app_bundle")
	}
	for _, p := range [][2]string{{filepath.Dir(appDir), "core.update.err.darwin_dir_unwritable"}, {appDir, "core.update.err.darwin_bundle_unwritable"}} {
		if checkDirWritable(p[0]) != nil {
			return "", "update_path_unwritable", l10n.TR(p[1])
		}
	}
	return appDir, "", ""
}
func extractUpdateTarGz(archivePath, destDir string) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr, cleanDest, entries, totalBytes := tar.NewReader(gz), filepath.Clean(destDir), 0, int64(0)
	const maxBytes = 512 << 20
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if entries++; err != nil || entries > 500 {
			return "", cmp.Or(err, errors.New("archive contains too many entries"))
		}
		cleanName := filepath.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if cleanName == "." || cleanName == "" {
			continue
		}
		target := filepath.Join(cleanDest, cleanName)
		if filepath.IsAbs(cleanName) || cleanName == ".." || strings.HasPrefix(cleanName, ".."+string(filepath.Separator)) || strings.ContainsRune(cleanName, 0) || !withinCanonicalDir(cleanDest, target) {
			return "", fmt.Errorf("unsafe archive entry path: %s", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeDir && (hdr.Typeflag != tar.TypeReg || hdr.Size < 0 || totalBytes > maxBytes || hdr.Size > maxBytes-totalBytes) {
			return "", fmt.Errorf("invalid archive entry: %s", hdr.Name)
		}
		if err := os.MkdirAll(pickStr(hdr.Typeflag == tar.TypeDir, target, filepath.Dir(target)), 0o755); err != nil {
			return "", err
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, cmp.Or(os.FileMode(hdr.Mode)&0o777, os.FileMode(0o644)))
		if err != nil {
			return "", err
		}
		written, copyErr := io.Copy(out, io.LimitReader(tr, min(hdr.Size, maxBytes-totalBytes)+1))
		if err := cmp.Or(copyErr, out.Close()); err != nil || written != hdr.Size {
			return "", cmp.Or(err, fmt.Errorf("truncated archive entry: %s", hdr.Name))
		}
		totalBytes += written
	}
	if regularFileExists(filepath.Join(cleanDest, "inferyard-studio")) {
		return cleanDest, nil
	}
	dirEntries, _ := os.ReadDir(cleanDest)
	for _, e := range dirEntries {
		if e.IsDir() && regularFileExists(filepath.Join(cleanDest, e.Name(), "inferyard-studio")) {
			return filepath.Join(cleanDest, e.Name()), nil
		}
	}
	return "", errors.New("extracted archive does not contain inferyard-studio executable")
}
func applyLinuxExtracted(extractedRoot, exePath string) (err error) {
	type repl struct{ src, dst, staged, backup string }
	targetDir, repls := filepath.Dir(exePath), []repl{{src: filepath.Join(extractedRoot, "inferyard-studio"), dst: exePath}}
	if err = checkDirWritable(targetDir); err != nil {
		return newUpdateErr("update_path_unwritable", "core.update.err.linux_dir_unwritable", err)
	}
	for _, name := range []string{"inferyard", "inferyardd"} {
		if src := filepath.Join(extractedRoot, name); regularFileExists(src) {
			repls = append(repls, repl{src: src, dst: filepath.Join(targetDir, name)})
		}
	}
	defer func() {
		for _, r := range repls {
			_, _ = os.Remove(r.staged), os.Remove(r.backup)
		}
	}()
	for i := range repls {
		if repls[i].staged, err = stageCopyFile(repls[i].src, repls[i].dst, 0o755); err == nil {
			if info, sErr := os.Lstat(repls[i].dst); sErr == nil && info.Mode().IsRegular() {
				repls[i].backup, err = stageCopyFile(repls[i].dst, repls[i].dst, info.Mode().Perm())
			}
		}
		if err != nil {
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
	}
	for i := range repls {
		if err := os.Rename(repls[i].staged, repls[i].dst); err != nil {
			for j := i - 1; j >= 0; j-- {
				if repls[j].backup != "" {
					_, repls[j].backup = os.Rename(repls[j].backup, repls[j].dst), ""
				} else {
					_ = os.Remove(repls[j].dst)
				}
			}
			return newUpdateErr("update_apply_failed", "core.update.err.linux_replace_binary_failed", err)
		}
		repls[i].staged = ""
	}
	for _, c := range []string{"LICENSE", "THIRD_PARTY_NOTICES.txt", "README.txt", "icon.png", "catalog.bundle.json"} {
		if tmp, err := stageCopyFile(filepath.Join(extractedRoot, c), filepath.Join(targetDir, c), 0o644); err == nil && os.Rename(tmp, filepath.Join(targetDir, c)) != nil {
			_ = os.Remove(tmp)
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
	if _, err = io.Copy(tmp, src); err != nil || cmp.Or(tmp.Sync(), tmp.Close(), os.Chmod(tmp.Name(), mode)) != nil {
		_, _ = tmp.Close(), os.Remove(tmp.Name())
		return "", cmp.Or(err, errors.New("stage copy failed"))
	}
	return tmp.Name(), nil
}
func windowsUpdateScriptContent() string {
	return `param([int]$TargetPid,[string]$InstallerPath,[string]$InstallDir,[string]$StagingDir,[string]$LaunchExe,[string]$ErrorRecordPath,[string]$TargetVersion,[string]$ReleaseURL)
$deadline = [DateTime]::UtcNow.AddSeconds(60)
while ([DateTime]::UtcNow -lt $deadline) { if (-not (Get-Process -Id $TargetPid -ErrorAction SilentlyContinue)) { break }; Start-Sleep -Milliseconds 150 }
$exitCode = -1
try {
  $daemonExe = Join-Path $InstallDir 'bin\inferyardd.exe'; if (Test-Path -LiteralPath $daemonExe -PathType Leaf) { try { & $daemonExe node shutdown --reason studio_update *> $null; if ($LASTEXITCODE -eq 0) { $dd = [DateTime]::UtcNow.AddSeconds(5); while ([DateTime]::UtcNow -lt $dd) { if (-not (Get-Process -Name inferyardd -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $daemonExe })) { break }; Start-Sleep -Milliseconds 100 } } } catch {} }; $res = Start-Process -FilePath $InstallerPath -ArgumentList @('/SP-','/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART',('/DIR="'+$InstallDir+'"')) -Wait -PassThru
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
