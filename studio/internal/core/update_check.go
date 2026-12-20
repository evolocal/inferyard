package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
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

type updateCheckError struct {
	code, message string
	cause         error
}

func (e *updateCheckError) Error() string { return cmp.Or(e.message, e.code) }
func (e *updateCheckError) Unwrap() error { return e.cause }

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func expectedUpdateAssetName(version, goos, goarch string) (string, bool) {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return "", false
	}
	suffix, ok := map[string]string{
		"darwin/arm64": "darwin-arm64.dmg", "windows/amd64": "windows-amd64.exe", "linux/amd64": "linux-amd64.tar.gz",
	}[goos+"/"+goarch]
	if !ok {
		return "", false
	}
	return fmt.Sprintf("inferyard-studio-v%s-%s", v, suffix), true
}

func validateUpdateURL(raw string, allowInsecureHTTP bool) bool {
	return validateUpdateURLWithHosts(raw, allowInsecureHTTP, defaultTrustedUpdateHosts)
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
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if scheme == "http" {
		if !allowInsecureHTTP || !isLoopbackUpdateHost(host) {
			return false
		}
	} else if scheme != "https" {
		return false
	}
	if len(allowedHosts) > 0 && !allowedHosts[host] {
		return false
	}
	return true
}

func (m *updateManager) validateURL(raw string) bool {
	if m == nil {
		return validateUpdateURL(raw, false)
	}
	return validateUpdateURLWithHosts(raw, m.opts.AllowInsecureHTTP, m.allowedHosts)
}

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

func (m *updateManager) checkForUpdate(ctx context.Context, manual bool) (UpdateState, error) {
	ctx = m.defaultCtx(ctx)
	m.mu.Lock()
	busyReturn := func() (UpdateState, error) {
		snap := m.cloneStateLocked()
		m.mu.Unlock()
		if !manual {
			return snap, nil
		}
		return snap, newUpdateErr("update_busy", "core.update.err.busy")
	}
	if m.applyInFlight {
		return busyReturn()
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
	}
	switch m.state.State {
	case UpdateDownloading, UpdateVerifying, UpdateApplying:
		return busyReturn()
	default:
		if !manual && m.state.State != UpdateIdle && m.state.State != UpdateUpToDate && m.state.State != UpdateAvailable {
			snap := m.cloneStateLocked()
			m.mu.Unlock()
			return snap, nil
		}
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
			if st, statErr := os.Stat(prevArtifact); statErr == nil && st.Mode().IsRegular() {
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
		var ce *updateCheckError
		code, msg := "update_check_failed", l10n.TR("core.update.err.check_failed")
		if errors.As(checkErr, &ce) {
			code, msg = ce.code, ce.message
		}
		m.state.State, m.state.CheckedAt, m.state.ErrorCode, m.state.ErrorMessage = UpdateError, now(), code, msg
		m.publishLocked()
		return m.cloneStateLocked(), checkErr
	}

	m.state.CheckedAt, m.state.ErrorCode, m.state.ErrorMessage = now(), "", ""
	if !newer {
		m.removeStagedLocked()
		m.state.State, m.state.Release = UpdateUpToDate, nil
		m.state.DownloadedBytes, m.state.TotalBytes, m.state.BytesPerSecond = 0, nil, nil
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
		return UpdateRelease{}, false, &updateCheckError{
			code:    "update_version_invalid",
			message: l10n.TRf("core.update.err.version_invalid", "version", strconv.Quote(currentVerRaw)),
		}
	}
	client, err := m.httpClient(proxyRaw, m.opts.CheckTimeout)
	if err != nil {
		return UpdateRelease{}, false, err
	}

	primaryCtx, primaryCancel := context.WithTimeout(ctx, m.opts.CheckTimeout)
	rel, newer, notFound, err := m.fetchReleaseFromURL(primaryCtx, client, m.opts.APIURL, currentVer)
	primaryCancel()
	if (err == nil && !notFound) || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return rel, newer, err
	}
	if strings.TrimSpace(m.opts.FallbackAPIURL) == "" {
		if notFound {
			return UpdateRelease{}, false, nil
		}
		return UpdateRelease{}, false, err
	}
	fbCtx, fbCancel := context.WithTimeout(ctx, m.opts.CheckTimeout)
	fbRel, fbNewer, fbNotFound, fbErr := m.fetchReleaseFromURL(fbCtx, client, m.opts.FallbackAPIURL, currentVer)
	fbCancel()
	if fbErr == nil {
		if fbNotFound {
			return UpdateRelease{}, false, nil
		}
		return fbRel, fbNewer, nil
	}
	if err != nil {
		return UpdateRelease{}, false, err
	}
	return UpdateRelease{}, false, fbErr
}

func defaultGitHubReleaseDownloadURL(tag, assetName string) string {
	return DefaultReleasesURL + "/download/" + url.PathEscape(tag) + "/" + url.PathEscape(assetName)
}

func isOfficialGitHubReleaseDownloadURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	port := u.Port()
	return strings.EqualFold(u.Scheme, "https") &&
		strings.EqualFold(u.Hostname(), "github.com") &&
		(port == "" || port == "443") &&
		strings.HasPrefix(strings.ToLower(u.Path), "/evolocal/inferyard/releases/download/")
}

func (m *updateManager) resolveFallbackDownloadURL(targetURL, tag, assetName, primaryURL, explicitFallback string) string {
	primary := strings.TrimSpace(primaryURL)
	fallback := strings.TrimSpace(explicitFallback)
	if fallback != "" {
		if m.validateURL(fallback) && fallback != primary {
			return fallback
		}
		return ""
	}
	if targetURL != defaultUpdateAPIURL || m.opts.APIURL != defaultUpdateAPIURL {
		return ""
	}
	if isOfficialGitHubReleaseDownloadURL(primary) {
		return ""
	}
	cleanTag := strings.TrimSpace(tag)
	if cleanTag == "" || assetName == "" {
		return ""
	}
	synthesized := defaultGitHubReleaseDownloadURL(cleanTag, assetName)
	if !m.validateURL(synthesized) || synthesized == primary {
		return ""
	}
	return synthesized
}

func acceptHeaderForUpdateURL(raw string) string {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && strings.EqualFold(u.Hostname(), "api.github.com") {
		return "application/vnd.github+json"
	}
	return "application/json"
}

func (m *updateManager) fetchReleaseFromURL(ctx context.Context, client *http.Client, targetURL string, currentVer version.Semver) (UpdateRelease, bool, bool, error) {
	if !m.validateURL(targetURL) {
		return UpdateRelease{}, false, false, newUpdateErr("update_invalid_url", "core.update.err.invalid_url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return UpdateRelease{}, false, false, newUpdateErr("update_check_failed", "core.update.err.check_request_failed", err)
	}
	req.Header.Set("Accept", acceptHeaderForUpdateURL(targetURL))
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
	if resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && (resp.Header.Get("X-RateLimit-Remaining") == "0" || strings.TrimSpace(resp.Header.Get("Retry-After")) != "")) {
		return UpdateRelease{}, false, false, newUpdateErr("update_rate_limited", "core.update.err.rate_limited")
	}
	if resp.StatusCode != http.StatusOK {
		return UpdateRelease{}, false, false, &updateCheckError{
			code:    "update_check_failed",
			message: l10n.TRf("core.update.err.check_http_status", "status", strconv.Itoa(resp.StatusCode)),
		}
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
	wantAsset, hasAssetName := expectedUpdateAssetName(rel.Version, m.opts.GOOS, m.opts.GOARCH)
	for _, asset := range payload.Assets {
		primaryURL := strings.TrimSpace(asset.BrowserDownloadURL)
		if !m.validateURL(primaryURL) {
			continue
		}
		if hasAssetName && asset.Name == wantAsset {
			rel.AssetName, rel.AssetURL, rel.AssetSize = asset.Name, primaryURL, asset.Size
			rel.FallbackAssetURL = m.resolveFallbackDownloadURL(targetURL, rel.TagName, asset.Name, primaryURL, asset.FallbackDownloadURL)
		} else if asset.Name == "SHA256SUMS" {
			rel.ChecksumsURL = primaryURL
			rel.FallbackChecksumsURL = m.resolveFallbackDownloadURL(targetURL, rel.TagName, asset.Name, primaryURL, asset.FallbackDownloadURL)
		}
	}
	return rel, true, false, nil
}
