package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type EngineUpdateAction string

const (
	EngineUpdateActionNone     EngineUpdateAction = ""
	EngineUpdateActionDownload EngineUpdateAction = "download"
	EngineUpdateActionManaged  EngineUpdateAction = "managed"
	EngineUpdateActionVenv     EngineUpdateAction = "venv"
	EngineUpdateActionDrawer   EngineUpdateAction = "drawer"

	EngineUpdateCheckIdle     = "idle"
	EngineUpdateCheckChecking = "checking"
	EngineUpdateCheckReady    = "ready"
	EngineUpdateCheckError    = "error"

	defaultEngineUpdateStartupDelay = 3 * time.Second
	defaultEngineUpdateCacheTTL     = 6 * time.Hour
	defaultEngineUpdateHTTPTimeout  = 15 * time.Second
	defaultGitHubAPIBase            = "https://api.github.com"
	defaultPyPIAPIBase              = "https://pypi.org"
	engineUpdateKVKey               = "engine_update_cache.v1"
	maxEngineUpdateResponseBytes    = 4 << 20
	omlxGitHubRepo                  = "jundot/omlx"
	ninferGitHubRepo                = "kvmem/kvmem"
)

var pythonSiteVersionPattern = regexp.MustCompile(`(?i)python3\.(\d+)`)

type EngineUpdateInfo struct {
	Engine            string             `json:"engine"`
	Family            string             `json:"family,omitempty"`
	InstalledVersion  string             `json:"installed_version"`
	LatestVersion     string             `json:"latest_version"`
	ReleaseID         string             `json:"release_id,omitempty"`
	ReleaseVersion    string             `json:"release_version,omitempty"`
	ReleaseURL        string             `json:"release_url,omitempty"`
	DownloadURL       string             `json:"download_url,omitempty"`
	PrebuiltURL       string             `json:"prebuilt_url,omitempty"`
	PrebuiltSHA256    string             `json:"prebuilt_sha256,omitempty"`
	ArchiveSHA256     string             `json:"archive_sha256,omitempty"`
	WheelURLs         []string           `json:"wheel_urls,omitempty"`
	Packages          []string           `json:"packages,omitempty"`
	AssetName         string             `json:"asset_name,omitempty"`
	AssetBytes        int64              `json:"asset_bytes,omitempty"`
	Distribution      string             `json:"distribution,omitempty"`
	Variant           string             `json:"variant,omitempty"`
	Source            string             `json:"source,omitempty"`
	Action            EngineUpdateAction `json:"action,omitempty"`
	HintCommand       string             `json:"hint_command,omitempty"`
	MissingComponents []string           `json:"missing_components,omitempty"`
	LatestInstalled   bool               `json:"latest_installed,omitempty"`
	HasUpdate         bool               `json:"has_update"`
}

func (u EngineUpdateInfo) CanOneClickUpdate() bool {
	return u.HasUpdate && !u.LatestInstalled && (u.Action == EngineUpdateActionDownload || u.Action == EngineUpdateActionManaged || u.Action == EngineUpdateActionVenv)
}
func (u EngineUpdateInfo) IsComponentRepairOnly() bool {
	return u.HasUpdate && !u.LatestInstalled && len(u.MissingComponents) > 0 && engineUpdateAtLatest(u)
}

type EngineUpdateOptions struct {
	HTTPClient             *http.Client
	GitHubAPIBase          string
	PyPIAPIBase            string
	StartupDelay           time.Duration
	CacheTTL               time.Duration
	CachePath              string
	Platform               string
	DisableBackgroundCheck bool
	AllowInsecureHTTP      bool
	Now                    func() time.Time
	ExecUpgrade            func(ctx context.Context, name string, args ...string) (CommandOutput, error)
}

type EngineUpdatesStatus struct {
	State          string                      `json:"state"`
	CheckedAt      *string                     `json:"checked_at,omitempty"`
	UpdatableCount int                         `json:"updatable_count"`
	Error          *ApiError                   `json:"error,omitempty"`
	Updates        map[string]EngineUpdateInfo `json:"updates"`
}

type remoteReleaseAsset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Bytes  int64  `json:"bytes,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type remoteEngineRelease struct {
	Key          string               `json:"key"`
	Family       string               `json:"family"`
	Distribution string               `json:"distribution,omitempty"`
	Version      string               `json:"version"`
	ReleaseURL   string               `json:"release_url,omitempty"`
	DownloadURL  string               `json:"download_url,omitempty"`
	WheelURLs    []string             `json:"wheel_urls,omitempty"`
	Assets       []remoteReleaseAsset `json:"assets,omitempty"`
	FetchedAt    time.Time            `json:"fetched_at"`
}

type engineCheckUpstreamTarget struct{ key, family, distribution, platform, pyMinor string }
type githubReleaseTarget struct{ key, family, dist, repo, platform, pyMinor string }
type replacedEngineTarget struct {
	name, dir, exePath string
	entry              registryEntry
}

type engineUpdateManager struct {
	service        *Service
	opts           EngineUpdateOptions
	mu             sync.Mutex
	startupOnce    sync.Once
	cacheLoadMu    sync.Mutex
	cacheLoaded    bool
	checking       bool
	checkDone      chan struct{}
	state          string
	checkedAt      *string
	lastErr        *ApiError
	remote         map[string]remoteEngineRelease
	remoteVersion  atomic.Uint64
	binaryVersions map[string][2]string
}

func CompareEngineVersions(installed, latest string) (int, bool) {
	return version.CompareEngineVersions(installed, latest)
}
func containsAnySub(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
func entryRawOrPath(e registryEntry) string { return cmp.Or(strings.TrimSpace(e.rawPath), e.path) }
func engineUpdateManualRequiredErr() *ApiError {
	return &ApiError{Code: "engine_update_manual_required", Message: l10n.TR("core.engine_update.err.manual_required")}
}
func engineUpdatingError() *ApiError {
	return &ApiError{Code: "engine_updating", Message: l10n.TR("core.engine_update.err.engine_updating")}
}

// --- Manager Lifecycle & Cache ---

func newEngineUpdateManager(s *Service, opts EngineUpdateOptions) *engineUpdateManager {
	opts.GitHubAPIBase = cmp.Or(strings.TrimSpace(opts.GitHubAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_GITHUB_API")), defaultGitHubAPIBase)
	opts.PyPIAPIBase = cmp.Or(strings.TrimSpace(opts.PyPIAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_PYPI_API")), defaultPyPIAPIBase)
	for _, b := range []string{opts.GitHubAPIBase, opts.PyPIAPIBase} {
		if strings.HasPrefix(b, "http://127.0.0.1:") || strings.HasPrefix(b, "http://localhost:") {
			opts.AllowInsecureHTTP = true
		}
	}
	opts.StartupDelay, opts.CacheTTL = cmp.Or(opts.StartupDelay, defaultEngineUpdateStartupDelay), cmp.Or(opts.CacheTTL, defaultEngineUpdateCacheTTL)
	opts.Platform = cmp.Or(strings.TrimSpace(opts.Platform), CurrentPlatform())
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &engineUpdateManager{service: s, opts: opts, state: EngineUpdateCheckIdle, remote: map[string]remoteEngineRelease{}, binaryVersions: map[string][2]string{}}
}

func (m *engineUpdateManager) loadCacheOnce() {
	m.cacheLoadMu.Lock()
	defer m.cacheLoadMu.Unlock()
	m.mu.Lock()
	if m.cacheLoaded {
		m.mu.Unlock()
		return
	}
	explicitPath := strings.TrimSpace(m.opts.CachePath)
	m.mu.Unlock()
	var raw []byte
	if explicitPath != "" {
		raw, _ = os.ReadFile(explicitPath)
	} else if m.service != nil {
		if val, ok := m.service.getStudioKV(engineUpdateKVKey); ok && val != "" {
			raw = []byte(val)
		}
	}
	var doc struct {
		Version int                            `json:"version"`
		Entries map[string]remoteEngineRelease `json:"entries"`
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(raw) > 0 && json.Unmarshal(raw, &doc) == nil && doc.Version == 1 {
		for k, e := range doc.Entries {
			if strings.TrimSpace(e.Version) != "" {
				if prev, ok := m.remote[k]; !ok || e.FetchedAt.After(prev.FetchedAt) {
					m.remote[k] = e
					m.remoteVersion.Add(1)
				}
			}
		}
	}
	m.cacheLoaded = true
}

func (m *engineUpdateManager) remoteSnapshot() map[string]remoteEngineRelease {
	m.loadCacheOnce()
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.remote)
}

func (m *engineUpdateManager) httpClient() (*http.Client, *ApiError) {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient, nil
	}
	c, err := newProxyHTTPClient(m.service.downloadProxy(), defaultEngineUpdateHTTPTimeout)
	if err != nil {
		return nil, &ApiError{Code: "invalid_proxy", Message: l10n.TR("core.update.err.invalid_proxy")}
	}
	return c, nil
}

func (m *engineUpdateManager) clearBinaryVersion(binPath string) {
	if strings.TrimSpace(binPath) != "" {
		m.mu.Lock()
		delete(m.binaryVersions, filepath.Clean(binPath))
		m.mu.Unlock()
	}
}

func (s *Service) EngineUpdatesCacheVersion() uint64 {
	if s == nil || s.engineUpdater == nil {
		return 0
	}
	return s.engineUpdater.remoteVersion.Load()
}

func (s *Service) StartBackgroundEngineUpdateCheck() {
	if s != nil && s.engineUpdater != nil && !s.engineUpdater.opts.DisableBackgroundCheck {
		s.engineUpdater.startupOnce.Do(func() {
			go func() {
				if sleepContext(s.ctx, s.engineUpdater.opts.StartupDelay) {
					_, _ = s.checkEngineUpdatesInternal(s.ctx, false)
				}
			}()
		})
	}
}

func (s *Service) CheckEngineUpdates(ctx context.Context) (EngineUpdatesStatus, *ApiError) {
	return s.checkEngineUpdatesInternal(cmp.Or[context.Context](ctx, s.ctx), true)
}

func (s *Service) EngineUpdateStatus() EngineUpdatesStatus {
	updates := s.EngineUpdates()
	st := EngineUpdatesStatus{State: EngineUpdateCheckIdle, UpdatableCount: countUpdatableEngineTargets(updates), Updates: updates}
	if s != nil && s.engineUpdater != nil {
		s.engineUpdater.loadCacheOnce()
		s.engineUpdater.mu.Lock()
		st.State, st.CheckedAt, st.Error = s.engineUpdater.state, s.engineUpdater.checkedAt, s.engineUpdater.lastErr
		s.engineUpdater.mu.Unlock()
	}
	return st
}

func (s *Service) publishEngineUpdatesEvent(manual bool) {
	s.Bus.Publish("engine.updates", map[string]any{"status": s.EngineUpdateStatus(), "manual": manual})
}

func addEngineUpstreamTarget(seen map[string]engineCheckUpstreamTarget, family, dist, platform, pyMinor string) {
	switch family {
	case "llama-cpp":
		dist = cmp.Or(dist, "ggml-org")
		seen["llama-cpp:"+dist] = engineCheckUpstreamTarget{"llama-cpp:" + dist, family, dist, platform, ""}
	case "polystrata":
		seen["polystrata"] = engineCheckUpstreamTarget{"polystrata", "polystrata", "simplexai-labs", platform, ""}
	case "strata":
		seen["strata"] = engineCheckUpstreamTarget{"strata", "strata", "Niko1221", platform, ""}
	case "mlx-lm":
		seen["mlx-lm"] = engineCheckUpstreamTarget{"mlx-lm", "mlx-lm", "PyPI", platform, ""}
	case "omlx":
		if k := version.OMLXCacheKey(platform, pyMinor); k != "" {
			seen[k] = engineCheckUpstreamTarget{k, "omlx", "GitHub", platform, pyMinor}
		}
	case "vllm":
		k := version.VLLMCacheKey(platform, pyMinor)
		seen[k] = engineCheckUpstreamTarget{k, "vllm", "PyPI", platform, pyMinor}
	case "ninfer":
		seen["ninfer"] = engineCheckUpstreamTarget{"ninfer", "ninfer", "KVMem", platform, ""}
	}
}

func (s *Service) checkEngineUpdatesInternal(ctx context.Context, manual bool) (EngineUpdatesStatus, *ApiError) {
	m := s.engineUpdater
	m.loadCacheOnce()
	for {
		m.mu.Lock()
		if !m.checking {
			m.checking, m.checkDone, m.state, m.lastErr = true, make(chan struct{}), EngineUpdateCheckChecking, nil
			m.mu.Unlock()
			break
		}
		doneCh := m.checkDone
		m.mu.Unlock()
		if !manual || doneCh == nil {
			return s.EngineUpdateStatus(), nil
		}
		select {
		case <-ctx.Done():
			return s.EngineUpdateStatus(), Err("cancelled")
		case <-doneCh:
		}
	}
	if manual {
		s.publishEngineUpdatesEvent(true)
	}
	defer func() {
		m.mu.Lock()
		m.checking = false
		if m.checkDone != nil {
			close(m.checkDone)
			m.checkDone = nil
		}
		m.mu.Unlock()
	}()
	finish := func(apiErr *ApiError, at time.Time) (EngineUpdatesStatus, *ApiError) {
		m.mu.Lock()
		if apiErr == nil {
			nowStr := at.Format(time.RFC3339)
			m.state, m.checkedAt, m.lastErr = EngineUpdateCheckReady, &nowStr, nil
		} else if manual {
			m.state, m.lastErr = EngineUpdateCheckError, apiErr
		} else {
			m.state = EngineUpdateCheckIdle
		}
		m.mu.Unlock()
		st := s.EngineUpdateStatus()
		s.publishEngineUpdatesEvent(manual)
		if !manual {
			return st, nil
		}
		return st, apiErr
	}
	regEngines, checks := s.registryEngines(), s.EngineChecks()
	platform := cmp.Or(strings.TrimSpace(m.opts.Platform), CurrentPlatform())
	defMinors := map[string]string{"vllm": detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm"), "omlx": detectInstalledVenvPythonMinorFromEntries(regEngines, "omlx")}
	seen := map[string]engineCheckUpstreamTarget{}
	for _, e := range regEngines {
		fam := version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path)
		if fam == "" {
			continue
		}
		verRel := pickStr(checks.Engines[e.engine.Name].State == EngineCheckEligible, checks.Engines[e.engine.Name].Release, "")
		dist, pyMinor := "", ""
		if fam == "llama-cpp" {
			dist = detectLlamaDistribution(e, s.extractInstalledVersion(ctx, e, fam, true), verRel)
		} else if fam == "omlx" || fam == "vllm" {
			pyMinor = cmp.Or(venvPythonMinorFromEntry(e), defMinors[fam])
		}
		addEngineUpstreamTarget(seen, fam, dist, platform, pyMinor)
	}
	for name, el := range checks.Engines {
		if fam := version.NormalizeCatalogFamilyID(el.Family, name); fam != "" {
			dist := pickStr(fam == "llama-cpp" && ((el.State == EngineCheckEligible && strings.Contains(strings.ToLower(el.Release), "prism")) || strings.Contains(strings.ToLower(name), "prism")), "PrismML", "")
			addEngineUpstreamTarget(seen, fam, dist, platform, defMinors[fam])
		}
	}
	nowTime := m.opts.Now().UTC()
	var toFetch []engineCheckUpstreamTarget
	m.mu.Lock()
	for _, t := range seen {
		cached, ok := m.remote[t.key]
		pbOK := t.family != "polystrata"
		if !pbOK {
			a, matched := matchPolystrataPrebuiltAsset(cached.Assets, t.platform, "")
			pbOK = matched && isHex64(a.SHA256)
		}
		if manual || !ok || !pbOK || nowTime.Sub(cached.FetchedAt) >= m.opts.CacheTTL {
			toFetch = append(toFetch, t)
		}
	}
	m.mu.Unlock()
	sort.Slice(toFetch, func(i, j int) bool { return toFetch[i].key < toFetch[j].key })
	if len(toFetch) > 0 {
		succeeded, firstErr, apiErr := m.fetchAndMergeTargets(ctx, toFetch, nowTime)
		if apiErr != nil {
			return finish(apiErr, nowTime)
		}
		if succeeded == 0 && firstErr != nil {
			return finish(&ApiError{Code: "engine_update_check_failed", Message: l10n.TR("core.engine_update.err.check_failed")}, nowTime)
		}
	}
	return finish(nil, nowTime)
}

func (m *engineUpdateManager) fetchAndMergeTargets(ctx context.Context, targets []engineCheckUpstreamTarget, nowTime time.Time) (int, error, *ApiError) {
	client, apiErr := m.httpClient()
	if apiErr != nil {
		return 0, nil, apiErr
	}
	type resItem struct {
		target engineCheckUpstreamTarget
		rel    remoteEngineRelease
		err    error
	}
	results := make([]resItem, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { rel, err := m.fetchUpstreamRelease(ctx, client, t); results[i] = resItem{t, rel, err} })
	}
	wg.Wait()
	succeeded, firstErr := 0, error(nil)
	m.mu.Lock()
	for _, r := range results {
		if r.err != nil {
			firstErr = cmp.Or(firstErr, r.err)
			continue
		}
		if strings.TrimSpace(r.rel.Version) != "" {
			r.rel.FetchedAt = nowTime
			if prev, hasPrev := m.remote[r.target.key]; hasPrev && strings.EqualFold(strings.TrimSpace(prev.Version), strings.TrimSpace(r.rel.Version)) {
				for _, a := range prev.Assets {
					if a.URL != "" && !slices.ContainsFunc(r.rel.Assets, func(cur remoteReleaseAsset) bool { return cur.URL == a.URL }) {
						r.rel.Assets = append(r.rel.Assets, a)
					}
				}
			}
			m.remote[r.target.key] = r.rel
			m.remoteVersion.Add(1)
			succeeded++
		}
	}
	if succeeded > 0 {
		doc := struct {
			Version int                            `json:"version"`
			Entries map[string]remoteEngineRelease `json:"entries"`
		}{Version: 1, Entries: m.remote}
		if explicitPath := strings.TrimSpace(m.opts.CachePath); explicitPath != "" {
			if data, err := json.MarshalIndent(doc, "", "  "); err == nil {
				_ = writeFileAtomicPath(explicitPath, data, 0o700, 0o600)
			}
		} else if m.service != nil {
			if data, err := json.Marshal(doc); err == nil {
				m.service.setStudioKV(engineUpdateKVKey, string(data), "")
			}
		}
	}
	m.mu.Unlock()
	return succeeded, firstErr, nil
}

// --- Upstream Release Fetchers ---

func isReleaseArchiveName(lower string) bool {
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip")
}

func (m *engineUpdateManager) ghGetJSON(ctx context.Context, client *http.Client, path string, dst any) (int, error) {
	return httpGetJSON(ctx, client, strings.TrimRight(m.opts.GitHubAPIBase, "/")+path, "application/vnd.github+json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, dst)
}

func (m *engineUpdateManager) releaseFromGitHubPayload(key, family, dist string, p githubReleasePayload) remoteEngineRelease {
	assets := make([]remoteReleaseAsset, 0, len(p.Assets))
	for _, a := range p.Assets {
		if dl := strings.TrimSpace(a.BrowserDownloadURL); dl != "" && (validEngineSource(dl) || m.opts.AllowInsecureHTTP) {
			sha := ""
			if h, ok := strings.CutPrefix(strings.TrimSpace(strings.ToLower(a.Digest)), "sha256:"); ok && isHex64(h) {
				sha = h
			}
			assets = append(assets, remoteReleaseAsset{Name: strings.TrimSpace(a.Name), URL: dl, Bytes: a.Size, SHA256: sha})
		}
	}
	return remoteEngineRelease{Key: key, Family: family, Distribution: dist, Version: strings.TrimSpace(p.TagName), ReleaseURL: strings.TrimSpace(p.HTMLURL), Assets: assets}
}

func (m *engineUpdateManager) fetchGitHubRelease(ctx context.Context, client *http.Client, target githubReleaseTarget, allowPre bool) (remoteEngineRelease, error) {
	getFirst := func(requireArchive bool) (githubReleasePayload, error) {
		var rels []githubReleasePayload
		if _, err := m.ghGetJSON(ctx, client, "/repos/"+target.repo+"/releases?per_page=5", &rels); err != nil {
			return githubReleasePayload{}, err
		}
		for _, r := range rels {
			if !r.Draft && strings.TrimSpace(r.TagName) != "" && (!requireArchive || slices.ContainsFunc(r.Assets, func(a githubReleaseAsset) bool { return isEngineArchive(strings.ToLower(strings.TrimSpace(a.Name))) })) {
				return r, nil
			}
		}
		return githubReleasePayload{}, fmt.Errorf("no usable release")
	}
	var payload githubReleasePayload
	status, err := m.ghGetJSON(ctx, client, "/repos/"+target.repo+"/releases/latest", &payload)
	if err == nil && payload.Draft {
		err = fmt.Errorf("draft release")
	}
	if err != nil && status == http.StatusNotFound && allowPre {
		payload, err = getFirst(false)
	}
	if err != nil {
		return remoteEngineRelease{}, err
	}
	rel := m.releaseFromGitHubPayload(target.key, target.family, target.dist, payload)
	if target.family == "llama-cpp" && !slices.ContainsFunc(rel.Assets, func(a remoteReleaseAsset) bool { return isReleaseArchiveName(strings.ToLower(a.Name)) }) {
		if alt, aerr := getFirst(true); aerr == nil {
			if altRel := m.releaseFromGitHubPayload(target.key, target.family, target.dist, alt); altRel.Version != "" {
				rel = altRel
			}
		}
	}
	if rel.Version == "" {
		return remoteEngineRelease{}, fmt.Errorf("empty tag_name for %s", target.repo)
	}
	return rel, nil
}

func (m *engineUpdateManager) fetchUpstreamRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	plat := cmp.Or(strings.TrimSpace(target.platform), strings.TrimSpace(m.opts.Platform), CurrentPlatform())
	switch target.family {
	case "llama-cpp":
		prism := strings.EqualFold(target.distribution, "PrismML")
		return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{target.key, target.family, pickStr(prism, "PrismML", "ggml-org"), pickStr(prism, "PrismML-Eng/llama.cpp", "ggml-org/llama.cpp"), target.platform, target.pyMinor}, false)
	case "strata":
		return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{target.key, target.family, "Niko1221", strataGitHubRepo, target.platform, target.pyMinor}, true)
	case "polystrata":
		rel, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{target.key, target.family, "simplexai-labs", "simplexai-labs/PolyStrata", target.platform, target.pyMinor}, true)
		if err == nil {
			if tag := strings.TrimSpace(rel.Version); tag != "" && !strings.ContainsAny(tag, "/\\ \t\r\n?#") && tag != "." && tag != ".." {
				rel.DownloadURL = "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz"
			}
		}
		return rel, err
	case "ninfer":
		return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{target.key, target.family, "KVMem", ninferGitHubRepo, target.platform, target.pyMinor}, true)
	case "vllm":
		if plat == "darwin/arm64" {
			return m.fetchDarwinVLLMRelease(ctx, client, target.key, target.pyMinor)
		}
		return m.fetchPyPIRelease(ctx, client, target.key, target.family, venvPackageInstallName(target.family))
	case "mlx-lm":
		return m.fetchPyPIRelease(ctx, client, target.key, target.family, venvPackageInstallName(target.family))
	case "omlx":
		if plat == "darwin/arm64" {
			return m.fetchDarwinOMLXRelease(ctx, client, target.key, target.pyMinor)
		}
		return remoteEngineRelease{}, fmt.Errorf("unsupported platform for omlx: %s", target.platform)
	}
	return remoteEngineRelease{}, fmt.Errorf("unsupported engine family: %s", target.family)
}

func (m *engineUpdateManager) fetchPyPIRelease(ctx context.Context, client *http.Client, key, family, pkg string) (remoteEngineRelease, error) {
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if _, err := httpGetJSON(ctx, client, strings.TrimRight(m.opts.PyPIAPIBase, "/")+"/pypi/"+pkg+"/json", "application/json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, &doc); err != nil {
		return remoteEngineRelease{}, err
	}
	if ver := strings.TrimSpace(doc.Info.Version); ver != "" {
		return remoteEngineRelease{Key: key, Family: family, Distribution: "PyPI", Version: ver, ReleaseURL: fmt.Sprintf("https://pypi.org/project/%s/%s/", pkg, ver)}, nil
	}
	return remoteEngineRelease{}, fmt.Errorf("empty pypi version for %s", pkg)
}

func matchMacOSWheel(assets []remoteReleaseAsset, prefix, suffix, pyMinor string, preferUniversal bool) (remoteReleaseAsset, bool) {
	minorStr, targetMinor := version.DefaultPyMinor(pyMinor)
	cpTag, exactPair := "cp3"+minorStr+"-", "cp3"+minorStr+"-cp3"+minorStr+"-"
	var exactPref, exactCP, abi3 []remoteReleaseAsset
	for _, a := range assets {
		l := strings.ToLower(strings.TrimSpace(a.Name))
		if !strings.HasPrefix(l, prefix) || !strings.Contains(l, "macosx_") || !strings.HasSuffix(l, suffix) {
			continue
		}
		if preferUniversal && strings.Contains(l, exactPair) && strings.Contains(l, "universal2.whl") {
			exactPref = append(exactPref, a)
		} else if strings.Contains(l, cpTag) {
			exactCP = append(exactCP, a)
		} else if version.ABI3WheelCompatible(l, targetMinor) {
			abi3 = append(abi3, a)
		}
	}
	for _, g := range [][]remoteReleaseAsset{exactPref, exactCP, abi3} {
		if len(g) > 0 {
			return g[0], true
		}
	}
	return remoteReleaseAsset{}, false
}

func (m *engineUpdateManager) listStableGitHubReleases(ctx context.Context, client *http.Client, repo, key, family string) ([]remoteEngineRelease, error) {
	var ps []githubReleasePayload
	if _, err := m.ghGetJSON(ctx, client, "/repos/"+repo+"/releases?per_page=10", &ps); err != nil {
		return nil, err
	}
	var out []remoteEngineRelease
	for _, p := range ps {
		if !p.Draft && !p.Prerelease && strings.TrimSpace(p.TagName) != "" {
			out = append(out, m.releaseFromGitHubPayload(key, family, "GitHub", p))
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		c, ok := version.CompareEngineVersions(out[i].Version, out[j].Version)
		return ok && c > 0
	})
	return out, nil
}

func (m *engineUpdateManager) fetchDarwinOMLXRelease(ctx context.Context, client *http.Client, key, pyMinor string) (remoteEngineRelease, error) {
	minorStr, _ := version.DefaultPyMinor(pyMinor)
	rels, err := m.listStableGitHubReleases(ctx, client, omlxGitHubRepo, key, "omlx")
	if err != nil {
		return remoteEngineRelease{}, err
	}
	for _, rel := range rels {
		l := strings.ToLower(strings.TrimSpace(rel.Version))
		sv, svOK := version.ParseSemverVersion(l)
		_, cliPre, cliOK := version.ParseCLISemver(l)
		if l == "" || containsAnySub(l, "rc", "dev", "alpha", "beta") || (cliOK && cliPre) || (svOK && sv.Pre != "") {
			continue
		}
		if w, ok := matchMacOSWheel(rel.Assets, "omlx-", ".whl", minorStr, true); ok {
			rel.Version, rel.WheelURLs = strings.TrimPrefix(strings.TrimSpace(rel.Version), "v"), []string{w.URL}
			return rel, nil
		}
	}
	return remoteEngineRelease{}, fmt.Errorf("missing stable macOS wheel for omlx (cp3%s)", minorStr)
}

func (m *engineUpdateManager) fetchDarwinVLLMRelease(ctx context.Context, client *http.Client, key, pyMinor string) (remoteEngineRelease, error) {
	minorStr, _ := version.DefaultPyMinor(pyMinor)
	norm := func(t string) string { return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(t)), "v") }
	buildMatched := func(vr, mr remoteEngineRelease) (remoteEngineRelease, bool) {
		if norm(vr.Version) == "" || norm(vr.Version) != norm(mr.Version) {
			return remoteEngineRelease{}, false
		}
		cw, ok1 := matchMacOSWheel(vr.Assets, "vllm-", "_arm64.whl", minorStr, false)
		mw, ok2 := matchMacOSWheel(mr.Assets, "vllm_metal-", "_arm64.whl", minorStr, false)
		if !ok1 || !ok2 {
			return remoteEngineRelease{}, false
		}
		vr.Distribution, vr.WheelURLs = "GitHub", []string{cw.URL, mw.URL}
		return vr, true
	}
	fetchTag := func(repo, k, tag string) (remoteEngineRelease, error) {
		alt := pickStr(strings.HasPrefix(strings.ToLower(tag), "v"), tag[1:], "v"+tag)
		for _, cand := range []string{strings.TrimSpace(tag), alt} {
			var p githubReleasePayload
			if cand != "" {
				if st, err := m.ghGetJSON(ctx, client, "/repos/"+repo+"/releases/tags/"+url.PathEscape(cand), &p); err == nil && !p.Draft {
					if r := m.releaseFromGitHubPayload(k, "vllm", "GitHub", p); r.Version != "" {
						return r, nil
					}
				} else if st != http.StatusNotFound {
					return remoteEngineRelease{}, err
				}
			}
		}
		return remoteEngineRelease{}, fmt.Errorf("tag not found: %s", tag)
	}
	vr, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{key, "vllm", "GitHub", "vllm-project/vllm", "darwin/arm64", minorStr}, false)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	mr, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{key + ":metal", "vllm", "GitHub", "vllm-project/vllm-metal", "darwin/arm64", minorStr}, false)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	if rel, ok := buildMatched(vr, mr); ok {
		return rel, nil
	}
	if c, ok := version.CompareEngineVersions(vr.Version, mr.Version); ok && c != 0 {
		if c > 0 {
			if al, err := fetchTag("vllm-project/vllm", key, mr.Version); err == nil {
				if rel, ok := buildMatched(al, mr); ok {
					return rel, nil
				}
			}
		} else if al, err := fetchTag("vllm-project/vllm-metal", key+":metal", vr.Version); err == nil {
			if rel, ok := buildMatched(vr, al); ok {
				return rel, nil
			}
		}
	}
	vList, _ := m.listStableGitHubReleases(ctx, client, "vllm-project/vllm", key, "vllm")
	mList, _ := m.listStableGitHubReleases(ctx, client, "vllm-project/vllm-metal", key+":metal", "vllm")
	mByVer := map[string]remoteEngineRelease{}
	for _, r := range mList {
		if n := norm(r.Version); n != "" && mByVer[n].Version == "" {
			mByVer[n] = r
		}
	}
	for _, r := range vList {
		if matched, ok := buildMatched(r, mByVer[norm(r.Version)]); ok {
			return matched, nil
		}
	}
	return remoteEngineRelease{}, fmt.Errorf("missing matched macOS arm64 wheels for vllm %s / vllm-metal %s", vr.Version, mr.Version)
}

func matchLlamaReleaseAsset(assets []remoteReleaseAsset, platform string, wantCUDA bool) (remoteReleaseAsset, bool) {
	var cands []remoteReleaseAsset
	for _, a := range assets {
		if l := strings.ToLower(a.Name); isReleaseArchiveName(l) && !containsAnySub(l, "cudart", "xcframework", "source") {
			cands = append(cands, a)
		}
	}
	pick := func(matchers ...func(string) bool) (remoteReleaseAsset, bool) {
		for _, fn := range matchers {
			var matched []remoteReleaseAsset
			for _, a := range cands {
				if fn(strings.ToLower(a.Name)) {
					matched = append(matched, a)
				}
			}
			if len(matched) > 0 {
				isTar := func(n string) bool {
					l := strings.ToLower(n)
					return strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz")
				}
				sort.SliceStable(matched, func(i, j int) bool { return isTar(matched[i].Name) && !isTar(matched[j].Name) })
				return matched[0], true
			}
		}
		return remoteReleaseAsset{}, false
	}
	has := func(sub string) func(string) bool { return func(n string) bool { return strings.Contains(n, sub) } }
	isLinX64 := func(n string) bool { return containsAnySub(n, "ubuntu-x64", "linux-x64") }
	switch platform {
	case "darwin/arm64":
		return pick(func(n string) bool { return strings.Contains(n, "macos-arm64") && !strings.Contains(n, "kleidiai") }, has("macos-arm64"))
	case "darwin/amd64":
		return pick(func(n string) bool { return containsAnySub(n, "macos-x64", "macos-amd64") })
	case "windows/amd64":
		if wantCUDA {
			return pick(func(n string) bool { return strings.Contains(n, "win-cuda-12.4") && strings.Contains(n, "x64") }, func(n string) bool { return strings.Contains(n, "win-cuda-12") && strings.Contains(n, "x64") }, func(n string) bool { return strings.Contains(n, "win-cuda") && strings.Contains(n, "x64") })
		}
		return pick(has("win-cpu-x64"), has("win-avx2-x64"), has("win-vulkan-x64"))
	case "linux/amd64":
		if wantCUDA {
			return pick(func(n string) bool { return isLinX64(n) && strings.Contains(n, "cuda-12.4") }, func(n string) bool { return isLinX64(n) && strings.Contains(n, "cuda-12") }, func(n string) bool { return isLinX64(n) && strings.Contains(n, "cuda") })
		}
		return pick(func(n string) bool { return isLinX64(n) && !containsAnySub(n, "rocm", "sycl", "vulkan", "cuda") }, func(n string) bool { return isLinX64(n) && !containsAnySub(n, "cuda", "rocm", "sycl") })
	case "linux/arm64":
		return pick(func(n string) bool { return containsAnySub(n, "ubuntu-arm64", "linux-arm64") })
	}
	return remoteReleaseAsset{}, false
}

// --- Version Detection & Evaluation ---

func resolveEngineExecutablePath(e registryEntry) string {
	if e.installation != "" {
		if decl, ok := readInstallationDecl(e.installation); ok && strings.TrimSpace(decl.Executable) != "" {
			return filepath.Clean(strings.TrimSpace(decl.Executable))
		}
	}
	if p := strings.TrimSpace(e.path); p != "" {
		return filepath.Clean(p)
	}
	return ""
}

func readInstallationVersion(instPath string) string {
	decl, ok := readInstallationDecl(instPath)
	if !ok {
		return ""
	}
	if v := strings.TrimSpace(decl.Version); v != "" {
		return v
	}
	roots := uniqueCleanPaths([]string{strings.TrimSpace(decl.WorkingDirectory), filepath.Dir(instPath)})
	if decl.Family == "strata" {
		for _, r := range roots {
			if rec, ok := readStrataRuntimeReceipt(r); ok && strings.TrimSpace(rec.ReleaseVersion) != "" {
				return strings.TrimSpace(rec.ReleaseVersion)
			}
		}
		for _, r := range roots {
			if m := strataReleaseDir.FindStringSubmatch(filepath.Base(strings.TrimSpace(r))); m != nil {
				return "v" + m[1]
			}
		}
		return ""
	}
	if decl.Family == "polystrata" {
		for _, r := range roots {
			if ver := readPolystrataReceiptVersion(r); ver != "" {
				return ver
			}
		}
		for _, r := range roots {
			for _, sub := range polystrataBuildJSONSubpaths() {
				if ver := readBuildJSONVersion(filepath.Join(r, sub)); ver != "" {
					return ver
				}
			}
		}
	}
	return ""
}

func readLlamaPrepareSourceVersion(e registryEntry) string {
	if bp := resolveEngineExecutablePath(e); bp != "" {
		dir := filepath.Dir(bp)
		for _, root := range uniqueCleanPaths([]string{dir, filepath.Dir(dir)}) {
			if meta, ok := readEnginePrepareMetaCached(filepath.Join(root, "engine-prepare.json")); ok && strings.TrimSpace(meta.sourceURL) != "" {
				if tag := version.ExtractTagFromReleaseURL(meta.sourceURL); tag != "" {
					return tag
				}
			}
		}
	}
	return ""
}

func venvPackageInstallName(fam string) string {
	if spec, ok := inferyard.UpdateSpecOf(fam); ok {
		return spec.VenvPackage
	}
	if fam == "mlx-lm" || fam == "omlx" || fam == "vllm" {
		return fam
	}
	return ""
}

func venvRootFromExecutablePath(enginePath string) string {
	exe := strings.TrimSpace(enginePath)
	if exe == "" {
		return ""
	}
	if strings.EqualFold(filepath.Ext(exe), ".json") {
		decl, ok := readInstallationDecl(exe)
		if !ok || strings.TrimSpace(decl.Executable) == "" {
			return ""
		}
		exe = strings.TrimSpace(decl.Executable)
		if !filepath.IsAbs(exe) {
			exe = filepath.Join(filepath.Dir(enginePath), exe)
		}
	}
	if b := strings.ToLower(filepath.Base(filepath.Dir(exe))); b == "bin" || b == "scripts" {
		return filepath.Dir(filepath.Dir(exe))
	}
	return ""
}

func venvRootFromEntry(e registryEntry) string {
	return venvRootFromExecutablePath(resolveEngineExecutablePath(e))
}

func readVenvPackageVersion(e registryEntry, fam string) string {
	if vr := venvRootFromEntry(e); vr != "" && slices.Contains([]string{"mlx-lm", "omlx", "vllm"}, fam) {
		return engines.VenvPackageVersion(vr, fam)
	}
	return ""
}

func venvPythonPath(e registryEntry) string {
	vr := venvRootFromEntry(e)
	if vr == "" {
		return ""
	}
	cands := pick(runtime.GOOS == "windows", []string{filepath.Join(vr, "Scripts", "python.exe"), filepath.Join(vr, "python.exe")}, []string{filepath.Join(vr, "bin", "python"), filepath.Join(vr, "bin", "python3")})
	for _, c := range cands {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	if exe := resolveEngineExecutablePath(e); strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python") {
		return exe
	}
	return ""
}

func venvPythonMinorFromEntry(e registryEntry) string {
	vr := venvRootFromEntry(e)
	if vr == "" {
		return ""
	}
	dirs := []string{filepath.Join(vr, "Lib", "site-packages")}
	for _, lib := range []string{"lib", "lib64"} {
		matches, _ := filepath.Glob(filepath.Join(vr, lib, "python*", "site-packages"))
		dirs = append(dirs, matches...)
	}
	for _, sd := range uniqueCleanPaths(dirs) {
		if info, err := os.Stat(sd); err == nil && info.IsDir() {
			if m := pythonSiteVersionPattern.FindStringSubmatch(filepath.ToSlash(sd)); len(m) >= 2 && m[1] != "" {
				return m[1]
			}
		}
	}
	return ""
}

func detectInstalledVenvPythonMinorFromEntries(entries []registryEntry, fam string) string {
	for _, e := range entries {
		if version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path) == fam {
			if m := venvPythonMinorFromEntry(e); m != "" {
				return m
			}
		}
	}
	return "12"
}

func remoteLlamaDistribution(e registryEntry, ver string) string {
	return pickStr(containsAnySub(strings.ToLower(ver+" "+e.engine.Version+" "+e.engine.Distribution+" "+e.path), "prism"), "PrismML", "ggml-org")
}

func detectLlamaDistribution(e registryEntry, installedVer, eligRel string) string {
	if containsAnySub(strings.ToLower(installedVer+" "+eligRel+" "+e.engine.Name+" "+e.displayName+" "+e.path+" "+e.receipt), "prism") {
		return "PrismML"
	}
	if bp := resolveEngineExecutablePath(e); bp != "" {
		for _, root := range uniqueCleanPaths([]string{filepath.Dir(bp), filepath.Dir(filepath.Dir(bp))}) {
			if meta, ok := readEnginePrepareMetaCached(filepath.Join(root, "engine-prepare.json")); ok && meta.hasPrismML {
				return "PrismML"
			}
		}
	}
	return "ggml-org"
}

func DetectLocalEngineMLXVLMVersion(e EngineAsset) string {
	if v := strings.TrimSpace(e.MLXVLMVersion); v != "" {
		return v
	}
	if vr := cmp.Or(venvRootFromExecutablePath(e.Path), engines.VenvRootFromExecutable(e.Path)); vr != "" {
		return engines.VenvPackageVersion(vr, "mlx-vlm")
	}
	return ""
}

func EngineMLXVLMVersion(e EngineAsset) string { return strings.TrimSpace(e.MLXVLMVersion) }
func EngineHasMLXVLM(e EngineAsset) bool {
	return engines.MLXVLMVersionSatisfied(EngineMLXVLMVersion(e))
}
func EngineNeedsMLXVLMRepair(e EngineAsset) bool {
	return strings.EqualFold(strings.TrimSpace(e.Family), "mlx-lm") && !EngineHasMLXVLM(e)
}

func (s *Service) extractInstalledVersion(ctx context.Context, e registryEntry, fam string, allowProbe bool) string {
	fam = cmp.Or(fam, version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path))
	if fam == "llama-cpp" || fam == "ninfer" {
		if v := readLlamaPrepareSourceVersion(e); v != "" {
			return v
		}
	}
	if fam == "mlx-lm" || fam == "vllm" || fam == "omlx" {
		if v := readVenvPackageVersion(e, fam); v != "" {
			return v
		}
	}
	if e.installation != "" {
		if v := readInstallationVersion(e.installation); v != "" {
			return v
		}
	} else if e.path != "" {
		for _, dir := range uniqueCleanPaths([]string{filepath.Dir(e.path), filepath.Dir(filepath.Dir(e.path))}) {
			if r, ok := readManagedEngineReceipt(dir); ok && strings.TrimSpace(r.Version) != "" {
				return strings.TrimSpace(r.Version)
			}
		}
	}
	if e.receipt != "" {
		var doc struct {
			EngineRelease string `json:"engine_release"`
		}
		if raw, err := os.ReadFile(e.receipt); err == nil && json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.EngineRelease) != "" {
			return strings.TrimSpace(doc.EngineRelease)
		}
	}
	for _, c := range []string{e.displayName, e.engine.Name} {
		for p := range strings.SplitSeq(c, "·") {
			if seg := strings.TrimSpace(p); version.IsKnownEngineVersion(seg) {
				return seg
			}
		}
	}
	bp := resolveEngineExecutablePath(e)
	if (fam != "llama-cpp" && fam != "omlx") || bp == "" || (fam == "omlx" && strings.HasPrefix(strings.ToLower(filepath.Base(bp)), "python")) {
		return ""
	}
	info, err := os.Stat(bp)
	if err != nil {
		return ""
	}
	fp := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
	if s != nil && s.engineUpdater != nil {
		s.engineUpdater.mu.Lock()
		ent, ok := s.engineUpdater.binaryVersions[bp]
		s.engineUpdater.mu.Unlock()
		if ok && ent[0] == fp {
			return ent[1]
		}
	}
	if !allowProbe {
		return ""
	}
	pctx, cancel := context.WithTimeout(cmp.Or[context.Context](ctx, context.Background()), 5*time.Second)
	defer cancel()
	raw, _ := exec.CommandContext(pctx, bp, "--version").CombinedOutput()
	ver := ""
	if fam == "llama-cpp" {
		ver = version.ParseLlamaServerVersionOutput(string(raw))
	} else {
		for line := range strings.SplitSeq(string(raw), "\n") {
			if t := strings.TrimSpace(line); t != "" && !strings.Contains(strings.ToLower(t), "python") {
				for _, f := range strings.Fields(t) {
					if c := strings.Trim(f, "(),;:"); func() bool { _, ok := version.ParseSemverVersion(c); return ok }() {
						ver = strings.TrimPrefix(c, "v")
						break
					}
				}
				if ver != "" {
					break
				}
			}
		}
	}
	if s != nil && s.engineUpdater != nil {
		s.engineUpdater.mu.Lock()
		s.engineUpdater.binaryVersions[bp] = [2]string{fp, ver}
		s.engineUpdater.mu.Unlock()
	}
	return ver
}

type engineUpdateEvalInput struct {
	engines            []registryEntry
	versionByName      map[string]string
	checks             EngineCheckOverview
	remote             map[string]remoteEngineRelease
	platform           string
	remoteNode         bool
	defaultVLLMPyMinor string
	defaultPyMinors    map[string]string
}

func engineUpdateGroupKey(name string, info EngineUpdateInfo) string {
	k := cmp.Or(info.Family, info.Engine)
	if info.Distribution != "" {
		k += ":" + info.Distribution
	}
	if info.Variant != "" {
		k += ":" + info.Variant
	}
	if info.Action == EngineUpdateActionVenv {
		k += ":venv:" + name
	}
	return k
}

func engineUpdateAtLatest(info EngineUpdateInfo) bool {
	if strings.TrimSpace(info.InstalledVersion) == "" || strings.TrimSpace(info.LatestVersion) == "" {
		return false
	}
	c, ok := version.CompareEngineVersions(info.InstalledVersion, info.LatestVersion)
	return ok && c >= 0
}

func countUpdatableEngineTargets(updates map[string]EngineUpdateInfo) int {
	groups := map[string][2]bool{}
	for name, info := range updates {
		k := engineUpdateGroupKey(name, info)
		st := groups[k]
		if info.HasUpdate {
			st[0] = true
		} else if engineUpdateAtLatest(info) {
			st[1] = true
		}
		groups[k] = st
	}
	n := 0
	for _, st := range groups {
		if st[0] && !st[1] {
			n++
		}
	}
	return n
}

func evaluateEngineUpdates(in engineUpdateEvalInput) map[string]EngineUpdateInfo {
	cat := DefaultEngineCatalog()
	entryByName, famByName := make(map[string]registryEntry, len(in.engines)), make(map[string]string, len(in.engines))
	for _, e := range in.engines {
		entryByName[e.engine.Name] = e
		if f := version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path); f != "" {
			famByName[e.engine.Name] = f
		}
	}
	evalOne := func(name string, elig EngineEligibility) (EngineUpdateInfo, bool) {
		famID := version.NormalizeCatalogFamilyID(elig.Family, famByName[name], name)
		fam, ok := cat.FamilyByID(famID)
		if famID == "" || !ok {
			return EngineUpdateInfo{}, false
		}
		entry, hasEntry := entryByName[name]
		verRel := pickStr(elig.State == EngineCheckEligible, strings.TrimSpace(elig.Release), "")
		dist, remKey := "", famID
		if famID == "llama-cpp" {
			hint := cmp.Or(strings.TrimSpace(in.versionByName[name]), strings.TrimSpace(entry.engine.Version))
			dist = pickStr(in.remoteNode, remoteLlamaDistribution(entry, hint), detectLlamaDistribution(entry, hint, verRel))
			remKey = "llama-cpp:" + dist
		}
		wantCUDA := false
		if hasEntry {
			if in.remoteNode {
				wantCUDA = strings.Contains(strings.ToLower(entry.engine.Distribution), "cuda")
			} else {
				wantCUDA = strings.Contains(strings.ToLower(entry.displayName+entry.engine.Name), "cuda")
				if !wantCUDA && entry.receipt != "" {
					var doc struct{ Mode string }
					if raw, err := os.ReadFile(entry.receipt); err == nil && json.Unmarshal(raw, &doc) == nil && strings.EqualFold(strings.TrimSpace(doc.Mode), "cuda") {
						wantCUDA = true
					}
				}
			}
		}
		defPy := strings.TrimSpace(in.defaultPyMinors[famID])
		if defPy == "" && (famID == "vllm" || len(in.defaultPyMinors) == 0) {
			defPy = strings.TrimSpace(in.defaultVLLMPyMinor)
		}
		pyMinor := cmp.Or(version.ParsePythonMinor(entry.engine.Python), pickStr(!in.remoteNode && hasEntry, venvPythonMinorFromEntry(entry), ""), defPy, "12")
		cands := []string{strings.TrimSpace(elig.Version), strings.TrimSpace(in.versionByName[name]), strings.TrimSpace(entry.engine.Version), verRel}

		platRels := fam.ReleasesForPlatform(in.platform, false)
		catRels := pick(len(platRels) > 0, platRels, fam.Releases)
		if d := strings.TrimSpace(dist); d != "" {
			if filtered := slices.DeleteFunc(slices.Clone(catRels), func(r EngineRelease) bool { return !strings.EqualFold(strings.TrimSpace(r.Distribution), d) }); len(filtered) > 0 {
				catRels = filtered
			}
		}
		var installed, latest, relID string
		var hasUpdate, matchedCat bool
		for _, c := range cands {
			if c == "" {
				continue
			}
			installed = cmp.Or(installed, c)
			var bestV, bestID string
			for _, r := range catRels {
				rv := strings.TrimSpace(r.Version)
				if _, ok := version.CompareEngineVersions(c, rv); rv != "" && ok {
					if bestV == "" || func() bool { cmpV, ok2 := version.CompareEngineVersions(bestV, rv); return ok2 && cmpV < 0 }() {
						bestV, bestID = rv, r.ID
					}
				}
			}
			if bestV != "" {
				cmpV, ok := version.CompareEngineVersions(c, bestV)
				installed, latest, relID, hasUpdate, matchedCat = c, bestV, bestID, ok && cmpV < 0, true
				break
			}
		}
		if !matchedCat {
			if i := slices.IndexFunc(catRels, func(r EngineRelease) bool { return strings.TrimSpace(r.Version) != "" }); i >= 0 {
				latest, relID = strings.TrimSpace(catRels[i].Version), catRels[i].ID
			}
		}
		info := EngineUpdateInfo{
			Engine: name, Family: famID, InstalledVersion: installed, LatestVersion: latest, ReleaseID: relID, ReleaseURL: fam.ReleasesURL,
			Distribution: dist, Variant: pickStr(famID == "llama-cpp", pickStr(wantCUDA, "cuda", "cpu"), ""), Source: "catalog", HasUpdate: hasUpdate,
		}
		for _, rel := range fam.Releases {
			if relID != "" && rel.ID != relID {
				continue
			}
			info.ReleaseURL = rel.ReleaseURL
			for _, b := range rel.Builds {
				if (b.CanDirectDownloadOn(in.platform) || b.AcquireMode == EngineAcquireManagedSetup) && (b.Platform == in.platform || b.Platform == "any") &&
					(fam.ID != "llama-cpp" || wantCUDA == strings.Contains(strings.ToLower(b.Variant+b.Profile), "cuda")) && len(b.Artifacts) > 0 {
					info.DownloadURL, info.AssetName, info.AssetBytes = b.Artifacts[0].URL, b.Artifacts[0].Filename, b.TotalBytes()
					break
				}
			}
			break
		}
		venvReady := hasEntry && ((in.remoteNode && entry.engine.InstallMode == "managed_venv" && entry.engine.Deletable) || (!in.remoteNode && venvPythonPath(entry) != ""))
		installedBackend := ""
		catWheels := func(rID string) []string {
			for _, r := range fam.Releases {
				if rID == "" || r.ID == rID {
					for _, b := range r.Builds {
						if b.CanManagedVenvInstallOn(in.platform) && b.ManagedSpec != nil && len(b.ManagedSpec.WheelURLs) > 0 {
							return slices.Clone(b.ManagedSpec.WheelURLs)
						}
					}
				}
			}
			return nil
		}
		switch famID {
		case "strata":
			if art, ok := strataTerminalArtifact(in.platform); ok {
				info.ArchiveSHA256 = art.SHA256
			}
		case "polystrata":
			if !in.remoteNode && hasEntry && entry.installation != "" {
				wd, _ := readInstallationDirs(entry.installation)
				installedBackend = readPolystrataBackend(cmp.Or(wd, filepath.Dir(entry.installation)))
			}
			if spec, ok := defaultPolystrataPrebuilt(in.platform); ok && installedBackend != "hip" {
				info.PrebuiltURL, info.PrebuiltSHA256 = spec.URL, spec.SHA256
			}
		case "mlx-lm":
			if hasEntry {
				if !engines.MLXVLMVersionSatisfied(pickStr(in.remoteNode, EngineMLXVLMVersion(entry.engine), DetectLocalEngineMLXVLMVersion(entry.publicEngine()))) {
					info.MissingComponents = append(info.MissingComponents, "mlx-vlm")
				}
				if !in.remoteNode && venvReady {
					if vr := cmp.Or(venvRootFromEntry(entry), engines.VenvRootFromExecutable(entry.installation)); vr != "" && !engines.HasVenvPackage(vr, "tiktoken") {
						info.MissingComponents = append(info.MissingComponents, "tiktoken")
					}
				}
			}
		case "vllm":
			if info.HasUpdate && (in.platform != "darwin/arm64" || pyMinor == "12") {
				info.WheelURLs = catWheels(info.ReleaseID)
			}
		case "omlx":
			if info.HasUpdate && in.platform == "darwin/arm64" && pyMinor == "12" {
				info.WheelURLs = catWheels(info.ReleaseID)
			}
		}
		var rem remoteEngineRelease
		var hasRem bool
		switch famID {
		case "vllm":
			cRem, hasC := in.remote[version.VLLMCacheKey(in.platform, pyMinor)]
			lRem, hasL := in.remote["vllm"]
			lOK := hasL && ((in.platform == "darwin/arm64" && len(lRem.WheelURLs) > 0 && version.WheelsMatchPythonMinor(lRem.WheelURLs, pyMinor)) || (in.platform != "darwin/arm64" && len(lRem.WheelURLs) == 0))
			if lOK && (!hasC || lRem.FetchedAt.After(cRem.FetchedAt)) {
				rem, hasRem = lRem, true
			} else if hasC {
				rem, hasRem = cRem, true
			}
		case "omlx":
			if k := version.OMLXCacheKey(in.platform, pyMinor); k != "" {
				rem, hasRem = in.remote[k]
			}
		default:
			rem, hasRem = in.remote[remKey]
		}
		isHB := false
		if !in.remoteNode && hasEntry {
			if bp := resolveEngineExecutablePath(entry); bp != "" {
				cands := []string{filepath.Clean(bp)}
				if res, err := filepath.EvalSymlinks(bp); err == nil && res != "" {
					cands = append(cands, filepath.Clean(res))
				}
				isHB = slices.ContainsFunc(cands, func(c string) bool {
					sl := filepath.ToSlash(strings.ToLower(c))
					return strings.HasPrefix(sl, "/opt/homebrew/") || containsAnySub(sl, "/cellar/llama.cpp/", "/homebrew/cellar/")
				})
			}
		}
		missingWheels := in.platform == "darwin/arm64" && len(rem.WheelURLs) == 0 && (famID == "vllm" || (famID == "omlx" && !isHB))
		if remVer := strings.TrimSpace(rem.Version); hasRem && remVer != "" && !missingWheels {
			llamaAsset, hasLlamaAsset := remoteReleaseAsset{}, false
			if famID == "llama-cpp" {
				llamaAsset, hasLlamaAsset = matchLlamaReleaseAsset(rem.Assets, in.platform, wantCUDA)
			}
			if famID != "llama-cpp" || hasLlamaAsset || isHB {
				for _, c := range cands {
					cmpVal, comp := version.CompareEngineVersions(c, remVer)
					if c == "" || !comp {
						continue
					}
					prefer := !matchedCat
					if matchedCat && info.LatestVersion != "" {
						rc, ok := version.CompareEngineVersions(info.LatestVersion, remVer)
						prefer = ok && rc <= 0
					}
					if prefer {
						info.InstalledVersion, info.LatestVersion, info.HasUpdate, info.Source, info.ReleaseID = c, remVer, cmpVal < 0, "remote", ""
						if rIdx := slices.IndexFunc(platRels, func(r EngineRelease) bool { return strings.EqualFold(strings.TrimSpace(r.Version), remVer) }); rIdx >= 0 {
							info.ReleaseID = platRels[rIdx].ID
						}
						info.ReleaseURL, info.Distribution = cmp.Or(strings.TrimSpace(rem.ReleaseURL), info.ReleaseURL), cmp.Or(strings.TrimSpace(rem.Distribution), info.Distribution)
						if len(rem.WheelURLs) > 0 && in.platform == "darwin/arm64" {
							info.WheelURLs = slices.Clone(rem.WheelURLs)
						}
						switch famID {
						case "llama-cpp":
							info.DownloadURL, info.AssetName, info.AssetBytes = llamaAsset.URL, llamaAsset.Name, llamaAsset.Bytes
						case "polystrata":
							if dl := strings.TrimSpace(rem.DownloadURL); info.ReleaseID == "" && dl != "" {
								info.DownloadURL, info.AssetName, info.AssetBytes, info.PrebuiltURL, info.PrebuiltSHA256 = dl, filepath.Base(dl), 0, "", ""
								if pb, ok := matchPolystrataPrebuiltAsset(rem.Assets, in.platform, installedBackend); ok {
									info.PrebuiltURL, info.PrebuiltSHA256, info.AssetName, info.AssetBytes = pb.URL, pb.SHA256, pb.Name, pb.Bytes
								}
							}
						case "strata":
							info.ArchiveSHA256 = ""
							if a, ok := matchStrataTerminalAsset(rem.Assets, in.platform); ok {
								info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = a.URL, a.Name, a.Bytes, a.SHA256
							}
						}
					}
					break
				}
			}
		}
		if len(info.MissingComponents) > 0 && venvReady {
			info.HasUpdate = true
		}
		info.ReleaseVersion = info.LatestVersion
		if info.HasUpdate && !info.LatestInstalled {
			info.Action = EngineUpdateActionDrawer
			switch famID {
			case "llama-cpp":
				if isHB {
					info.HintCommand = "brew upgrade llama.cpp"
				} else if strings.TrimSpace(info.DownloadURL) != "" {
					if ce, ok := CatalogEntryByURL(info.DownloadURL); in.platform != "windows/amd64" || (ok && strings.TrimSpace(ce.Profile) != "") {
						info.Action = EngineUpdateActionDownload
					}
				}
			case "polystrata":
				if !in.remoteNode && strings.TrimSpace(info.PrebuiltURL) != "" && strings.TrimSpace(info.DownloadURL) != "" && isHex64(info.PrebuiltSHA256) {
					info.Action = EngineUpdateActionManaged
				}
			case "strata":
				if !in.remoteNode && strings.TrimSpace(info.DownloadURL) != "" && isHex64(info.ArchiveSHA256) {
					info.Action = EngineUpdateActionManaged
				}
			case "mlx-lm", "vllm":
				if venvReady && (famID == "mlx-lm" || (in.platform != "darwin/arm64" && in.platform != "darwin/amd64") || (in.platform == "darwin/arm64" && len(info.WheelURLs) > 0)) {
					info.Action = EngineUpdateActionVenv
				}
			case "omlx":
				if isHB {
					info.HintCommand = "brew upgrade omlx"
				} else if venvReady && in.platform == "darwin/arm64" && len(info.WheelURLs) > 0 {
					info.Action = EngineUpdateActionVenv
				}
			}
		}
		return info, true
	}

	out := map[string]EngineUpdateInfo{}
	for name, el := range in.checks.Engines {
		if info, ok := evalOne(name, el); ok {
			out[name] = info
		}
	}
	for _, e := range in.engines {
		if e.engine.Name != "" && !hasKey(out, e.engine.Name) {
			if info, ok := evalOne(e.engine.Name, EngineEligibility{Family: e.engine.Family}); ok {
				out[e.engine.Name] = info
			}
		}
	}
	covered := map[string]bool{}
	for name, info := range out {
		if !info.HasUpdate && engineUpdateAtLatest(info) {
			covered[engineUpdateGroupKey(name, info)] = true
		}
	}
	for name, info := range out {
		if info.HasUpdate && info.Action != EngineUpdateActionVenv && covered[engineUpdateGroupKey(name, info)] {
			info.LatestInstalled, info.Action = true, EngineUpdateActionNone
			out[name] = info
		}
	}
	return out
}

func (s *Service) EngineUpdates() map[string]EngineUpdateInfo {
	checks, regEngines := s.EngineChecks(), s.registryEngines()
	verByName, probeCtx := make(map[string]string, len(regEngines)), cmp.Or[context.Context](s.ctx, context.Background())
	for _, e := range regEngines {
		if v := s.extractInstalledVersion(probeCtx, e, "", false); v != "" {
			verByName[e.engine.Name] = v
		}
	}
	var rem map[string]remoteEngineRelease
	platform := CurrentPlatform()
	if s != nil && s.engineUpdater != nil {
		rem, platform = s.engineUpdater.remoteSnapshot(), cmp.Or(strings.TrimSpace(s.engineUpdater.opts.Platform), platform)
	}
	vllmPy := detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm")
	updates := evaluateEngineUpdates(engineUpdateEvalInput{
		engines: regEngines, versionByName: verByName, checks: checks, remote: rem, platform: platform,
		defaultVLLMPyMinor: vllmPy, defaultPyMinors: map[string]string{"vllm": vllmPy, "omlx": detectInstalledVenvPythonMinorFromEntries(regEngines, "omlx")},
	})
	if s.paths != nil && len(s.paths.ReadOnlyEngines) > 0 {
		for _, e := range regEngines {
			if isReadOnlyEnginePath(e.rawPath, e.path, s.paths) {
				if info, ok := updates[e.engine.Name]; ok && info.Action == EngineUpdateActionVenv {
					info.Action = EngineUpdateActionDrawer
					updates[e.engine.Name] = info
				}
			}
		}
	}
	return updates
}

// --- Engine Update Actions, Venv Upgrade, Repairs & Replaced Cleanup ---

func sanitizeEngineUpdateOutName(prefix, ver string) string {
	t := strings.TrimSpace(ver)
	if prefix == "llama-cpp-prism" && len(t) >= 6 && strings.EqualFold(t[:6], "prism-") {
		t = strings.TrimSpace(t[6:])
	}
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, t)
	if out := strings.Trim(prefix+"-"+clean, "-._"); clean != "" && ValidDownloadName(out) {
		return out
	}
	return prefix
}

func readPolystrataBackend(dir string) string {
	for _, sub := range polystrataBuildJSONSubpaths() {
		var doc struct{ Backend string }
		if raw, err := os.ReadFile(filepath.Join(dir, sub)); err == nil && json.Unmarshal(raw, &doc) == nil {
			if b := strings.ToLower(strings.TrimSpace(doc.Backend)); b == "cuda" || b == "hip" || b == "metal" {
				return b
			}
		}
	}
	return "auto"
}

func pathWithinRel(base, target string) bool {
	if base == "" || base == "." || !filepath.IsAbs(target) {
		return false
	}
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Service) isEngineActiveLocked(engineName string, entry registryEntry) bool {
	eExe, ePath, eInst, eVenv := filepath.Clean(strings.TrimSpace(resolveEngineExecutablePath(entry))), filepath.Clean(strings.TrimSpace(entry.path)), filepath.Clean(strings.TrimSpace(entry.installation)), filepath.Clean(strings.TrimSpace(venvRootFromEntry(entry)))
	matches := func(raw string) bool {
		c := filepath.Clean(strings.TrimSpace(raw))
		return c != "" && c != "." && ((eExe != "" && c == eExe) || (ePath != "" && c == ePath) || (eInst != "" && c == eInst) || pathWithinRel(eVenv, c))
	}
	for _, svc := range s.services {
		if svc != nil && isActiveServiceState(svc.state.State) && (strings.TrimSpace(svc.state.EngineName) == engineName || matches(svc.state.Executable) || (svc.cmd != nil && matches(svc.cmd.Path))) {
			return true
		}
	}
	if s.runsActiveLocked() {
		for _, r := range s.runs {
			if r != nil && !terminal(r.Task.State) {
				if r.Task.CandidatePath != nil {
					if c := filepath.Clean(strings.TrimSpace(*r.Task.CandidatePath)); (ePath != "" && c == ePath) || (eInst != "" && c == eInst) {
						return true
					}
				}
				if strings.TrimSpace(r.Task.EngineFamily) != "" && strings.EqualFold(r.Task.EngineFamily, entry.engine.Family) {
					return true
				}
			}
		}
	}
	return false
}

func (s *Service) isEngineDirInUseLocked(canonDir string) bool {
	inDir := func(raw string) bool {
		t := strings.TrimSpace(raw)
		return t != "" && filepath.IsAbs(t) && (touchesSameOrWithin(canonDir, filepath.Clean(t)) || touchesSameOrWithin(canonDir, cleanOrCanonical(t)))
	}
	for _, svc := range s.services {
		if svc != nil && isActiveServiceState(svc.state.State) && (inDir(svc.state.Executable) || (svc.cmd != nil && inDir(svc.cmd.Path))) {
			return true
		}
	}
	return slices.ContainsFunc(s.runs, func(r *runEntry) bool {
		return r != nil && !terminal(r.Task.State) && r.Task.CandidatePath != nil && inDir(*r.Task.CandidatePath)
	}) ||
		slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
			return d != nil && d.Task.State == "downloading" && ((d.Task.InstallationPath != nil && inDir(*d.Task.InstallationPath)) || inDir(d.Task.OutDir))
		})
}

func (s *Service) UpdateEngine(engineName string) (DownloadTask, *ApiError) {
	name := strings.TrimSpace(engineName)
	if name == "" {
		return DownloadTask{}, Err("invalid_request")
	}
	info, ok := s.EngineUpdates()[name]
	if !ok {
		return DownloadTask{}, Err("not_found")
	}
	if !info.HasUpdate || info.LatestInstalled {
		return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	reg := s.registry()
	entry, hasEntry := findRegistryEntry(reg.engines, name)
	title := cmp.Or(strings.TrimSpace(name), info.Family)
	if drv, ok := engine.Lookup(info.Family); ok && strings.TrimSpace(drv.Meta().DisplayName) != "" {
		title = strings.TrimSpace(drv.Meta().DisplayName)
	} else if t := map[string]string{"llama-cpp": "llama.cpp", "polystrata": "PolyStrata", "strata": "Strata", "mlx-lm": "mlx-lm", "omlx": "oMLX", "vllm": "vLLM", "ninfer": "NInfer"}[info.Family]; t != "" {
		title = t
	}
	switch info.Action {
	case EngineUpdateActionDownload:
		if strings.TrimSpace(info.DownloadURL) == "" {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
		s.mu.Lock()
		for _, d := range s.downloads {
			if d.Task.Kind == "engine" && d.Task.State == "downloading" && d.Task.SourceUrl == info.DownloadURL {
				snap := clone(d.Task)
				s.mu.Unlock()
				return snap, nil
			}
		}
		s.mu.Unlock()
		prefix := pickStr(strings.EqualFold(info.Distribution, "PrismML"), "llama-cpp-prism", "llama-cpp")
		var replaced *replacedEngineTarget
		if hasEntry && entry.installation == "" {
			replaced = s.resolveReplacedManagedBinaryTarget(name, entry, reg.engines)
		}
		return s.createEngineDownloadTask(info.DownloadURL, "", sanitizeEngineUpdateOutName(prefix, info.LatestVersion), fmt.Sprintf("%s · %s", title, info.LatestVersion), info.AssetBytes, replaced)
	case EngineUpdateActionManaged:
		if info.Family == "strata" {
			if strings.TrimSpace(info.DownloadURL) == "" || !isHex64(info.ArchiveSHA256) {
				return DownloadTask{}, engineUpdateManualRequiredErr()
			}
			var dd string
			var replaced *replacedEngineTarget
			if hasEntry && entry.installation != "" && !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
				_, dd = readInstallationDirs(entry.installation)
				replaced = s.resolveReplacedManagedInstallTarget(name, entry, managedStrataInstallDir)
			}
			feedURL := ""
			if t := strings.TrimSuffix(strings.TrimSpace(info.DownloadURL), "/"); strings.Contains(t, "/releases/download/") {
				p := strings.Index(t, "/releases/download/") + len("/releases/download/")
				feedURL = t[:p] + strings.SplitN(t[p:], "/", 2)[0]
			}
			return s.CreateStrataSetup(StrataSetupRequest{DisplayVersion: info.LatestVersion, TerminalURL: info.DownloadURL, TerminalSHA256: info.ArchiveSHA256, FeedURL: feedURL, DataDir: dd}, replaced)
		}
		if info.Family == "polystrata" {
			if strings.TrimSpace(info.DownloadURL) == "" || strings.TrimSpace(info.PrebuiltURL) == "" {
				return DownloadTask{}, engineUpdateManualRequiredErr()
			}
			var dd, backend string
			var replaced *replacedEngineTarget
			if hasEntry && entry.installation != "" {
				wd, ddir := readInstallationDirs(entry.installation)
				instDir := cmp.Or(wd, filepath.Dir(entry.installation))
				backend = readPolystrataBackend(instDir)
				if !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
					dd = ddir
					if dd == "" || !filepath.IsAbs(dd) {
						dd = existingPolystrataDataDir(instDir)
					}
					replaced = s.resolveReplacedManagedInstallTarget(name, entry, managedPolystrataInstallDir)
				}
			}
			return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{EngineOnly: true, DisplayVersion: info.LatestVersion, Source: info.DownloadURL, PrebuiltSource: info.PrebuiltURL, PrebuiltSHA256: info.PrebuiltSHA256, DataDir: dd, Backend: backend}, sanitizeEngineUpdateOutName("polystrata", info.LatestVersion), replaced, nil, nil)
		}
	case EngineUpdateActionVenv:
		if info.Family == "mlx-lm" && engineUpdateAtLatest(info) {
			if slices.Contains(info.MissingComponents, "mlx-vlm") {
				return s.RepairMLXVLM(name)
			}
			if slices.Contains(info.MissingComponents, "tiktoken") {
				return s.RepairMLXTiktoken(name)
			}
		}
		if !hasEntry {
			return DownloadTask{}, Err("not_found")
		}
		if isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
		venvPy, pkg := venvPythonPath(entry), venvPackageInstallName(info.Family)
		if venvPy == "" || (pkg == "" && len(info.WheelURLs) == 0) {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
		disp := fmt.Sprintf("%s · %s", title, info.LatestVersion)
		if info.InstalledVersion != "" && info.LatestVersion != "" {
			disp = fmt.Sprintf("%s · %s -> %s", title, info.InstalledVersion, info.LatestVersion)
		}
		return s.startVenvEngineUpgrade(name, entry, info, venvPy, pkg, disp)
	}
	return DownloadTask{}, engineUpdateManualRequiredErr()
}

func (s *Service) repairLocalMLXComponent(engineName, component string) (DownloadTask, *ApiError) {
	name := strings.TrimSpace(engineName)
	if name == "" {
		return DownloadTask{}, Err("invalid_request")
	}
	entry, found := findRegistryEntry(s.registry().engines, name)
	if !found {
		return DownloadTask{}, Err("not_found")
	}
	vp := venvPythonPath(entry)
	if version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path) != "mlx-lm" || isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) || vp == "" {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	}
	pub := entry.publicEngine()
	ver := cmp.Or(readVenvPackageVersion(entry, "mlx-lm"), strings.TrimSpace(pub.Version), provisioning.MLXLMVersion)
	info := EngineUpdateInfo{Engine: name, Family: "mlx-lm", InstalledVersion: ver, LatestVersion: ver, Action: EngineUpdateActionVenv}
	if component == "mlx-vlm" {
		if engines.MLXVLMVersionSatisfied(DetectLocalEngineMLXVLMVersion(pub)) {
			return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
		}
		info.ReleaseURL, info.WheelURLs, info.Packages = "https://pypi.org/project/mlx-vlm/"+provisioning.MLXVLMVersion+"/", provisioning.MLXVLMRepairWheelURLs(), provisioning.MLXVLMRepairPackages()
		return s.startVenvEngineUpgrade(name, entry, info, vp, "mlx-lm", fmt.Sprintf("mlx-lm · mlx-vlm %s", provisioning.MLXVLMVersion))
	}
	if vr := cmp.Or(venvRootFromEntry(entry), engines.VenvRootFromExecutable(entry.installation), engines.VenvRootFromExecutable(vp)); vr != "" && engines.HasVenvPackage(vr, "tiktoken") {
		return DownloadTask{}, &ApiError{Code: "engine_up_to_date", Message: l10n.TR("core.engine_update.err.up_to_date")}
	}
	info.ReleaseURL, info.Packages = "https://pypi.org/project/tiktoken/", provisioning.ManagedVenvInstallPackages("mlx-lm")
	return s.startVenvEngineUpgrade(name, entry, info, vp, "mlx-lm", "mlx-lm · tiktoken")
}

func (s *Service) RepairMLXVLM(engineName string) (DownloadTask, *ApiError) {
	return s.repairLocalMLXComponent(engineName, "mlx-vlm")
}
func (s *Service) RepairMLXTiktoken(engineName string) (DownloadTask, *ApiError) {
	return s.repairLocalMLXComponent(engineName, "tiktoken")
}

func (s *Service) startVenvEngineUpgrade(engineName string, entry registryEntry, info EngineUpdateInfo, venvPython, pkg, displayName string) (DownloadTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admitDownloadLocked(); err != nil {
		return DownloadTask{}, err
	}
	if s.isEngineActiveLocked(engineName, entry) {
		return DownloadTask{}, &ApiError{Code: "engine_in_use", Message: l10n.TR("core.engine_update.err.engine_in_use")}
	}
	for _, ex := range s.downloads {
		if ex.Task.Kind == "engine_update" && ex.Task.State == "downloading" && ex.Task.OutName == engineName {
			return clone(ex.Task), nil
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{
		Task: DownloadTask{
			Kind: "engine_update", DisplayName: displayName, TaskId: uuid(), State: "downloading", Stage: "preparing_uv",
			SourceUrl: info.ReleaseURL, OutName: engineName, OutDir: venvRootFromEntry(entry),
			Step: ptr(1), StepTotal: ptr(len(VenvEngineUpdateStages)), StartedAt: now(),
		},
		cancel: cancel,
	}
	advanceDownloadProgress(&d.Task, d.Task)
	s.downloads = append(s.downloads, d)
	s.Bus.Publish("download.state", map[string]any{"task": clone(d.Task)})
	s.postSetupWG.Add(1)
	go s.runVenvEngineUpgrade(ctx, d, entry, info, venvPython, pkg)
	return clone(d.Task), nil
}

func (s *Service) runVenvEngineUpgrade(ctx context.Context, d *downloadEntry, entry registryEntry, info EngineUpdateInfo, venvPython, pkg string) {
	defer s.postSetupWG.Done()
	defer d.cancel()
	ctx = withInstallDownloadSource(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), s.DownloadSource())
	hasMock := s.engineUpdater != nil && s.engineUpdater.opts.ExecUpgrade != nil
	var specs []string
	if len(info.WheelURLs) > 0 || len(info.Packages) > 0 {
		specs = append(slices.Clone(info.WheelURLs), info.Packages...)
	} else {
		ver := ""
		if t := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); t != "" {
			if _, ok := version.ParseSemverVersion(t); ok {
				ver = t
			}
		}
		specs = provisioning.ManagedVenvUpgradePackages(pkg, ver)
	}
	var execErr error
	if !hasMock {
		staged, cleanup, wheelErr := s.stageManagedInstallWheels(ctx, specs)
		if cleanup != nil {
			defer cleanup()
		}
		if wheelErr != nil {
			execErr = errors.New(wheelErr.Error())
		} else {
			specs = staged
		}
	}
	var out CommandOutput
	if execErr == nil && ctx.Err() == nil {
		toolsDir := s.toolsDir()
		var uvPath string
		if hasMock {
			uvPath = FindUV(toolsDir)
		} else if s.beginExec() {
			uvPath, _ = managedEngineFindUV(ctx, toolsDir)
			s.execWG.Done()
		}
		if uvPath == "" && !hasMock && toolsDir != "" {
			hasPip := false
			if s.beginExec() {
				pctx, pcancel := context.WithTimeout(ctx, 5*time.Second)
				cmd := exec.CommandContext(pctx, venvPython, "-m", "pip", "--version")
				proctree.ConfigureSubprocessGroup(cmd)
				hasPip = cmd.Run() == nil
				pcancel()
				s.execWG.Done()
			}
			if !hasPip {
				if dlUV, failure := managedEngineDownloadUV(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), toolsDir); failure == nil {
					uvPath = dlUV
				}
			}
		}
		cmdName, args := venvPython, append([]string{"-m", "pip", "install", "--upgrade"}, specs...)
		if uvPath != "" {
			cmdName, args = uvPath, append([]string{"pip", "install", "--python", venvPython, "--upgrade"}, specs...)
		}
		if ctx.Err() == nil {
			s.setManagedEngineStage(d, "installing_packages", 2)
			out, execErr = s.runVenvUpgradeCommand(withInstallLineSink(ctx, s.managedInstallerSink(d)), hasMock, cmdName, args)
		}
	}
	cancelled := ctx.Err() != nil || out.ExitCode == inferyard.ExitCancelled
	failed := !cancelled && (execErr != nil || out.ExitCode != 0)
	if !cancelled && !failed && !s.sealDownloadCommit(ctx, d) {
		cancelled = true
	}
	if !cancelled && !failed {
		s.setManagedEngineStage(d, "verifying_installation", 3)
		if entry.installation != "" {
			instDir := filepath.Dir(entry.installation)
			if receipt, ok := readManagedEngineReceipt(instDir); ok && receipt.InstallMode == managedEngineVenvInstallMode {
				receipt.Version = cmp.Or(readVenvPackageVersion(entry, info.Family), strings.TrimSpace(info.LatestVersion), receipt.Version)
				_ = writeManagedEngineReceipt(instDir, receipt)
			}
		}
		if s.engineUpdater != nil {
			s.engineUpdater.clearBinaryVersion(resolveEngineExecutablePath(entry))
		}
		s.InvalidateEngineChecks()
		s.VerifyEngines()
		_ = s.RefreshAssets()
	}
	s.mu.Lock()
	if !d.commitSealed && ctx.Err() != nil {
		cancelled = true
	}
	prev := d.Task
	d.Task.FinishedAt, d.Task.Stage = ptr(now()), ""
	switch {
	case !d.commitSealed && cancelled:
		d.Task.State = "cancelled"
	case !d.commitSealed && failed:
		d.Task.State = "failed"
		rawOut := cmp.Or(strings.TrimSpace(string(out.Stderr)), string(out.Stdout))
		var details map[string]any
		if tail := summarizeLogTail(rawOut, 8); tail != "" {
			details = map[string]any{"log_tail": tail}
		} else if execErr != nil {
			if det := sanitizeErrorDetail(execErr.Error()); det != "" {
				details = map[string]any{"detail": det}
			}
		}
		d.Task.Error = &ApiError{Code: "engine_upgrade_failed", Message: l10n.TR("core.engine_update.err.upgrade_failed"), Details: details}
	default:
		d.Task.State, d.Task.Percent = "done", ptr(100.0)
		advanceDownloadProgress(&d.Task, prev)
	}
	doneOK, snap := d.Task.State == "done", clone(d.Task)
	s.pruneTerminalDownloadsLocked()
	s.mu.Unlock()
	if doneOK {
		s.publishEngineUpdatesEvent(false)
	}
	s.Bus.Publish("download.state", map[string]any{"task": snap})
}

func (s *Service) runVenvUpgradeCommand(ctx context.Context, hasMock bool, cmdName string, args []string) (CommandOutput, error) {
	if !s.beginExec() {
		return CommandOutput{ExitCode: inferyard.ExitCancelled}, context.Canceled
	}
	defer s.execWG.Done()
	if hasMock {
		return s.engineUpdater.opts.ExecUpgrade(ctx, cmdName, args...)
	}
	cmd := exec.CommandContext(ctx, cmdName, args...)
	proctree.ConfigureSubprocessGroup(cmd)
	proxy, source := cmp.Or(sysproxy.InstallProxyFromContext(ctx), s.downloadProxy()), cmp.Or(installDownloadSourceFromContext(ctx), s.DownloadSource())
	env := sysproxy.StripInstallColorEnv(sysproxy.ApplyInstallProxyConfigEnv(os.Environ(), sysproxy.EffectiveSubprocessConfig(proxy)))
	cmd.Env = append(provisioning.SanitizeInstallGitEnv(applyInstallMirrorEnv(env, source, proxy)), "PYTHONUNBUFFERED=1")
	var stdout, stderr strings.Builder
	var err error
	if sink := installLineSinkFromContext(ctx); sink != nil {
		splits := provisioning.NewLineSplitWriters(2, sink)
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&stdout, splits[0]), io.MultiWriter(&stderr, splits[1])
		err = cmd.Run()
		splits[0].Flush()
		splits[1].Flush()
	} else {
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
	}
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code, err = ee.ExitCode(), nil
		} else {
			code = 1
		}
	}
	return CommandOutput{Stdout: []byte(stdout.String()), Stderr: []byte(stderr.String()), ExitCode: code}, err
}

func (s *Service) resolveReplacedManagedBinaryTarget(name string, entry registryEntry, allEngines []registryEntry) *replacedEngineTarget {
	if entry.installation != "" || strings.TrimSpace(entry.path) == "" || isSymlinkPath(entry.rawPath) || isSymlinkPath(entry.path) {
		return nil
	}
	u := s.userSettings()
	ws := workspaceEnginesRoot(u, s.paths)
	canonWS, err1 := canonical(ws)
	canonAsset, err2 := canonical(entry.path)
	if ws == "" || isSymlinkPath(ws) || err1 != nil || err2 != nil || !filepath.IsAbs(canonWS) {
		return nil
	}
	if _, ok := strictlyInsideAnyRoot(canonAsset, []string{canonWS}); !ok {
		return nil
	}
	assets := make([]EngineAsset, len(allEngines))
	for i, it := range allEngines {
		assets[i] = EngineAsset{Name: it.engine.Name, Path: it.path}
	}
	targetDir := resolveEngineDeleteTarget(canonAsset, canonWS, name, assets)
	if targetDir == "" || sameFileOrPath(targetDir, canonAsset) || sameFileOrPath(targetDir, canonWS) || !isNonSymlinkDir(targetDir) {
		return nil
	}
	canonDir, err := canonical(targetDir)
	if err != nil || overlapsResultsRoot(canonDir, derivedResultsRoot(u, s.paths)) {
		return nil
	}
	if _, ok := strictlyInsideAnyRoot(canonDir, []string{canonWS}); !ok {
		return nil
	}
	if slices.ContainsFunc(allEngines, func(o registryEntry) bool {
		c, e := canonical(o.path)
		return o.path != "" && !sameFileOrPath(o.path, canonAsset) && e == nil && touchesSameOrWithin(canonDir, c)
	}) {
		return nil
	}
	return &replacedEngineTarget{name: name, dir: canonDir, exePath: resolveEngineExecutablePath(entry), entry: entry}
}

func (s *Service) cleanupReplacedManagedBinaryEngine(replaced *replacedEngineTarget, newOutDir string) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || !isNonSymlinkDir(replaced.dir) {
		return
	}
	u := s.userSettings()
	ws := workspaceEnginesRoot(u, s.paths)
	canonWS, err1 := canonical(ws)
	canonOld, err2 := canonical(replaced.dir)
	canonNew, err3 := canonical(newOutDir)
	if ws == "" || err1 != nil || err2 != nil || err3 != nil || overlapsResultsRoot(canonOld, derivedResultsRoot(u, s.paths)) ||
		touchesSameOrWithin(canonOld, canonNew) || withinCanonicalDir(canonNew, canonOld) || verifyAssetTreeSafe(canonOld, true) != nil {
		return
	}
	if _, ok := strictlyInsideAnyRoot(canonOld, []string{canonWS}); !ok {
		return
	}
	s.mu.Lock()
	if s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(canonOld) {
		s.mu.Unlock()
		return
	}
	s.deletingAssets++
	s.mu.Unlock()
	rmErr := os.RemoveAll(canonOld)
	if rmErr == nil {
		_ = removeEngineManifestEntry(canonOld)
	}
	s.mu.Lock()
	if rmErr == nil {
		s.pruneAssetSnapshotLocked("engine", canonOld)
	}
	s.deletingAssets--
	s.mu.Unlock()
	if rmErr != nil {
		return
	}
	s.pruneDefaultEnginePath(canonOld)
	if s.engineUpdater != nil && replaced.exePath != "" {
		s.engineUpdater.clearBinaryVersion(replaced.exePath)
	}
	s.pruneEngineCheckPaths(func(p string) bool { return touchesSameOrWithin(canonOld, p) })
}

func (s *Service) resolveReplacedManagedInstallTarget(name string, entry registryEntry, resolveDir func(string, string, string, *string) (string, bool)) *replacedEngineTarget {
	if entry.installation == "" || strings.TrimSpace(entry.path) == "" {
		return nil
	}
	u := s.userSettings()
	if dir, ok := resolveDir(entryRawOrPath(entry), entry.path, workspaceEnginesRoot(u, s.paths), derivedResultsRoot(u, s.paths)); ok {
		return &replacedEngineTarget{name: name, dir: dir, exePath: resolveEngineExecutablePath(entry), entry: entry}
	}
	return nil
}

func (s *Service) cleanupReplacedManagedInstallEngine(replaced *replacedEngineTarget, newInstPath string, delFn func(*replacedEngineTarget)) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || strings.TrimSpace(newInstPath) == "" {
		return
	}
	if canonNew, err := canonical(newInstPath); err == nil {
		if newDir := filepath.Dir(canonNew); !touchesSameOrWithin(replaced.dir, newDir) && !withinCanonicalDir(newDir, replaced.dir) {
			delFn(replaced)
			if s.engineUpdater != nil && replaced.exePath != "" {
				s.engineUpdater.clearBinaryVersion(replaced.exePath)
			}
		}
	}
}
