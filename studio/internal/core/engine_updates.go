package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/embedded"
	"inferyard/internal/engine"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/sysproxy"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	EngineUpdateActionNone, EngineUpdateActionDownload, EngineUpdateActionManaged, EngineUpdateActionVenv, EngineUpdateActionDrawer EngineUpdateAction = "", "download", "managed", "venv", "drawer"
	EngineUpdateCheckIdle, EngineUpdateCheckChecking, EngineUpdateCheckReady, EngineUpdateCheckError                                                   = "idle", "checking", "ready", "error"
)

type (
	EngineUpdateAction string
	EngineUpdateInfo   struct {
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
	EngineUpdateOptions struct {
		HTTPClient                                      *http.Client
		GitHubAPIBase, PyPIAPIBase, CachePath, Platform string
		VerifiedFeedURL, CurrentAppVersion              string
		StartupDelay, CacheTTL                          time.Duration
		DisableBackgroundCheck, AllowInsecureHTTP       bool
		AllowUnverifiedUpstream                         bool
		Now                                             func() time.Time
		ExecUpgrade                                     func(ctx context.Context, name string, args ...string) (CommandOutput, error)
	}
	EngineUpdatesStatus struct {
		State          string                      `json:"state"`
		CheckedAt      *string                     `json:"checked_at,omitempty"`
		UpdatableCount int                         `json:"updatable_count"`
		Error          *ApiError                   `json:"error,omitempty"`
		Updates        map[string]EngineUpdateInfo `json:"updates"`
	}
	remoteReleaseAsset struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		Bytes  int64  `json:"bytes,omitempty"`
		SHA256 string `json:"sha256,omitempty"`
	}
	remoteEngineRelease struct {
		Key          string               `json:"key"`
		Family       string               `json:"family"`
		Distribution string               `json:"distribution,omitempty"`
		ReleaseID    string               `json:"release_id,omitempty"`
		Version      string               `json:"version"`
		ReleaseURL   string               `json:"release_url,omitempty"`
		DownloadURL  string               `json:"download_url,omitempty"`
		WheelURLs    []string             `json:"wheel_urls,omitempty"`
		Packages     []string             `json:"packages,omitempty"`
		Assets       []remoteReleaseAsset `json:"assets,omitempty"`
		Source       string               `json:"source,omitempty"`
		FetchedAt    time.Time            `json:"fetched_at"`
	}
	engineUpdateCacheDoc struct {
		Version int                            `json:"version"`
		Entries map[string]remoteEngineRelease `json:"entries"`
	}
	engineCheckUpstreamTarget struct{ key, family, distribution, platform, pyMinor string }
	replacedEngineTarget      struct {
		name, dir, exePath string
		entry              registryEntry
	}
	engineUpdateEvalInput struct {
		engines                        []registryEntry
		versionByName, defaultPyMinors map[string]string
		checks                         EngineCheckOverview
		remote                         map[string]remoteEngineRelease
		platform, defaultVLLMPyMinor   string
		appVersion                     string
		verifiedCatalog                *enginecatalog.VerifiedCatalog
		paths                          *BoundPaths
		remoteNode                     bool
	}
	engineUpdateManager struct {
		service               *Service
		opts                  EngineUpdateOptions
		mu, cacheLoadMu       sync.Mutex
		cacheLoaded, checking bool
		checkDone             chan struct{}
		state                 string
		checkedAt             *string
		lastErr               *ApiError
		remote                map[string]remoteEngineRelease
		remoteVersion         atomic.Uint64
		binaryVersions        map[string][2]string
		feedETag              string
		feedFetchedAt         time.Time
		feedPayload           []byte
		startupOnce           sync.Once
	}
)

func (u EngineUpdateInfo) CanOneClickUpdate() bool {
	return u.HasUpdate && !u.LatestInstalled && (u.Action == EngineUpdateActionDownload || u.Action == EngineUpdateActionManaged || u.Action == EngineUpdateActionVenv)
}
func (u EngineUpdateInfo) IsComponentRepairOnly() bool {
	return u.HasUpdate && !u.LatestInstalled && len(u.MissingComponents) > 0 && engineUpdateAtLatest(u)
}
func CompareEngineVersions(a, b string) (int, bool) { return version.CompareEngineVersions(a, b) }
func containsAnySub(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
func entryRawOrPath(e registryEntry) string { return cmp.Or(strings.TrimSpace(e.rawPath), e.path) }
func engineUpdateManualRequiredErr() *ApiError {
	return errWithMsg("engine_update_manual_required", l10n.TR("core.engine_update.err.manual_required"))
}
func engineUpdatingError() *ApiError {
	return errWithMsg("engine_updating", l10n.TR("core.engine_update.err.engine_updating"))
}
func engineDisplayTitle(famID, fallback string) string {
	if drv, ok := engine.Lookup(famID); ok && strings.TrimSpace(drv.Meta().DisplayName) != "" {
		return strings.TrimSpace(drv.Meta().DisplayName)
	}
	return cmp.Or(strings.TrimSpace(fallback), famID)
}
func newEngineUpdateManager(s *Service, opts EngineUpdateOptions) *engineUpdateManager {
	opts.GitHubAPIBase, opts.PyPIAPIBase = cmp.Or(strings.TrimSpace(opts.GitHubAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_GITHUB_API")), "https://api.github.com"), cmp.Or(strings.TrimSpace(opts.PyPIAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_PYPI_API")), "https://pypi.org")
	opts.VerifiedFeedURL = cmp.Or(strings.TrimSpace(opts.VerifiedFeedURL), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_FEED_URL")), enginecatalog.DefaultVerifiedFeedURL)
	opts.AllowUnverifiedUpstream = opts.AllowUnverifiedUpstream || strings.TrimSpace(os.Getenv("INFERYARD_ALLOW_UNVERIFIED_ENGINE_UPDATES")) == "1"
	opts.AllowInsecureHTTP = opts.AllowInsecureHTTP || isLocalHTTPURL(opts.GitHubAPIBase) || isLocalHTTPURL(opts.PyPIAPIBase) || isLocalHTTPURL(opts.VerifiedFeedURL)
	opts.StartupDelay, opts.CacheTTL, opts.Platform = cmp.Or(opts.StartupDelay, 3*time.Second), cmp.Or(opts.CacheTTL, 6*time.Hour), cmp.Or(strings.TrimSpace(opts.Platform), CurrentPlatform())
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &engineUpdateManager{service: s, opts: opts, state: EngineUpdateCheckIdle, remote: map[string]remoteEngineRelease{}, binaryVersions: map[string][2]string{}}
}
func (m *engineUpdateManager) loadCacheOnce() {
	m.cacheLoadMu.Lock()
	defer m.cacheLoadMu.Unlock()
	if withMu(&m.mu, func() bool { return m.cacheLoaded }) {
		return
	}
	if !m.opts.AllowUnverifiedUpstream {
		m.loadVerifiedFeedCache()
		m.mu.Lock()
		m.cacheLoaded = true
		m.mu.Unlock()
		return
	}
	var raw []byte
	if p := strings.TrimSpace(m.opts.CachePath); p != "" {
		raw, _ = os.ReadFile(p)
	} else if m.service != nil {
		val, _ := m.service.getStudioKV("engine_update_cache.v1")
		raw = []byte(val)
	}
	var doc engineUpdateCacheDoc
	m.mu.Lock()
	if json.Unmarshal(raw, &doc) == nil && doc.Version == 1 {
		for k, e := range doc.Entries {
			if prev, ok := m.remote[k]; strings.TrimSpace(e.Version) != "" && (!ok || e.FetchedAt.After(prev.FetchedAt)) {
				m.remote[k] = e
				m.remoteVersion.Add(1)
			}
		}
	}
	m.cacheLoaded = true
	m.mu.Unlock()
}
func (m *engineUpdateManager) remoteSnapshot() map[string]remoteEngineRelease {
	m.loadCacheOnce()
	if !m.opts.AllowUnverifiedUpstream {
		fetchedAt := withMu(&m.mu, func() time.Time { return m.feedFetchedAt })
		return verifiedCatalogToRemoteReleases(m.activeCatalog(), m.opts.Platform, m.currentAppVersion(), fetchedAt)
	}
	return withMu(&m.mu, func() map[string]remoteEngineRelease { return maps.Clone(m.remote) })
}
func (m *engineUpdateManager) clearBinaryVersion(p string) {
	if m != nil && strings.TrimSpace(p) != "" {
		m.mu.Lock()
		delete(m.binaryVersions, filepath.Clean(p))
		m.mu.Unlock()
	}
}
func (s *Service) EngineUpdatesCacheVersion() uint64 {
	if s != nil && s.engineUpdater != nil {
		return s.engineUpdater.remoteVersion.Load()
	}
	return 0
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
	spec, ok := engine.UpdateSpecOf(family)
	if !ok {
		return
	}
	switch {
	case len(spec.ReleaseDistributions) > 0:
		dist = cmp.Or(dist, "ggml-org")
		seen[family+":"+dist] = engineCheckUpstreamTarget{family + ":" + dist, family, dist, platform, ""}
	case spec.Strategy == engine.UpdateStrategyManagedVenv && len(spec.GitHubRepos) > 0:
		if spec.PyPIPackage == "" {
			if k := version.OMLXCacheKey(platform, pyMinor); k != "" {
				seen[k] = engineCheckUpstreamTarget{k, family, "GitHub", platform, pyMinor}
			}
		} else if k := version.VLLMCacheKey(platform, pyMinor); k != "" {
			seen[k] = engineCheckUpstreamTarget{k, family, "PyPI", platform, pyMinor}
		}
	case spec.Strategy == engine.UpdateStrategyManagedVenv && spec.PyPIPackage != "":
		seen[family] = engineCheckUpstreamTarget{family, family, "PyPI", platform, ""}
	case len(spec.GitHubRepos) > 0:
		owner, _, _ := strings.Cut(spec.GitHubRepos[0], "/")
		seen[family] = engineCheckUpstreamTarget{family, family, cmp.Or(dist, owner), platform, ""}
	}
}
func (s *Service) checkEngineUpdatesInternal(ctx context.Context, manual bool) (EngineUpdatesStatus, *ApiError) {
	m := s.engineUpdater
	m.loadCacheOnce()
	for {
		m.mu.Lock()
		busy, doneCh := m.checking, m.checkDone
		if !busy {
			m.checking, m.checkDone, m.state, m.lastErr = true, make(chan struct{}), EngineUpdateCheckChecking, nil
		}
		m.mu.Unlock()
		if !busy {
			break
		} else if !manual || doneCh == nil {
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
		close(m.checkDone)
		m.checking, m.checkDone = false, nil
		m.mu.Unlock()
	}()
	nowTime := m.opts.Now().UTC()
	var checkErr *ApiError
	if !m.opts.AllowUnverifiedUpstream {
		if fetchErr, apiErr := m.refreshVerifiedFeed(ctx, nowTime, manual); apiErr != nil || fetchErr != nil {
			if apiErr != nil && apiErr.Code == "invalid_proxy" {
				apiErr = errWithMsg("invalid_proxy", l10n.TR("core.update.err.invalid_proxy"))
			}
			checkErr = cmp.Or(apiErr, errWithMsg("engine_update_check_failed", l10n.TR("core.engine_update.err.check_failed")))
		}
	} else {
		regEngines, checks, platform := s.registryEngines(), s.EngineChecks(), cmp.Or(strings.TrimSpace(m.opts.Platform), CurrentPlatform())
		defMinors, seen := map[string]string{}, map[string]engineCheckUpstreamTarget{}
		for _, id := range engine.IDsByStrategy(engine.UpdateStrategyManagedVenv) {
			defMinors[id] = detectInstalledVenvPythonMinorFromEntries(regEngines, id)
		}
		for _, e := range regEngines {
			fam := version.NormalizeCatalogFamilyID(e.engine.Family, e.family, e.engine.Name, e.path)
			spec, hasSpec := engine.UpdateSpecOf(fam)
			if fam == "llama-cpp" {
				addEngineUpstreamTarget(seen, fam, detectLlamaDistribution(e, s.extractInstalledVersion(ctx, e, fam, true), pickStr(checks.Engines[e.engine.Name].State == EngineCheckEligible, checks.Engines[e.engine.Name].Release, "")), platform, "")
			} else if hasSpec && spec.Strategy == engine.UpdateStrategyManagedVenv && len(spec.GitHubRepos) > 0 {
				addEngineUpstreamTarget(seen, fam, "", platform, cmp.Or(venvPythonMinorFromEntry(e), defMinors[fam]))
			} else if fam != "" {
				addEngineUpstreamTarget(seen, fam, "", platform, "")
			}
		}
		for name, el := range checks.Engines {
			if fam := version.NormalizeCatalogFamilyID(el.Family, name); fam != "" {
				addEngineUpstreamTarget(seen, fam, pickStr(fam == "llama-cpp" && ((el.State == EngineCheckEligible && strings.Contains(strings.ToLower(el.Release), "prism")) || strings.Contains(strings.ToLower(name), "prism")), "PrismML", ""), platform, defMinors[fam])
			}
		}
		toFetch := []engineCheckUpstreamTarget(nil)
		m.mu.Lock()
		for _, t := range seen {
			cached, ok := m.remote[t.key]
			if a, matched := matchPolystrataPrebuiltAsset(cached.Assets, t.platform, ""); manual || !ok || (t.family == "polystrata" && (!matched || !isHex64(a.SHA256))) || nowTime.Sub(cached.FetchedAt) >= m.opts.CacheTTL {
				toFetch = append(toFetch, t)
			}
		}
		m.mu.Unlock()
		slices.SortFunc(toFetch, func(a, b engineCheckUpstreamTarget) int { return cmp.Compare(a.key, b.key) })
		if len(toFetch) > 0 {
			if _, firstErr, apiErr := m.fetchAndMergeTargets(ctx, toFetch, nowTime); apiErr != nil || firstErr != nil {
				checkErr = cmp.Or(apiErr, errWithMsg("engine_update_check_failed", l10n.TR("core.engine_update.err.check_failed")))
				if apiErr == nil && firstErr != nil {
					checkErr.Details = map[string]any{"cause": firstErr.Error()}
				}
			}
		}
	}
	m.mu.Lock()
	m.state, m.lastErr, m.checkedAt = pickStr(checkErr == nil, EngineUpdateCheckReady, pickStr(manual, EngineUpdateCheckError, EngineUpdateCheckIdle)), pick(checkErr != nil && manual, checkErr, (*ApiError)(nil)), pick(checkErr == nil, ptr(nowTime.Format(time.RFC3339)), m.checkedAt)
	m.mu.Unlock()
	st := s.EngineUpdateStatus()
	s.Bus.Publish("engine.updates", map[string]any{"status": st, "manual": manual})
	return st, pick(manual, checkErr, (*ApiError)(nil))
}
func (m *engineUpdateManager) fetchAndMergeTargets(ctx context.Context, targets []engineCheckUpstreamTarget, nowTime time.Time) (int, error, *ApiError) {
	if !m.opts.AllowUnverifiedUpstream {
		fetchErr, apiErr := m.refreshVerifiedFeed(ctx, nowTime, true)
		if apiErr != nil {
			if apiErr.Code == "invalid_proxy" {
				apiErr = errWithMsg("invalid_proxy", l10n.TR("core.update.err.invalid_proxy"))
			}
			return 0, nil, apiErr
		}
		if fetchErr != nil {
			return 0, fetchErr, nil
		}
		return 1, nil, nil
	}
	client, cErr := m.opts.HTTPClient, error(nil)
	if client == nil {
		if client, cErr = newProxyHTTPClient(m.service.downloadProxy(), 15*time.Second); cErr != nil {
			return 0, nil, errWithMsg("invalid_proxy", l10n.TR("core.update.err.invalid_proxy"))
		}
	}
	rels, errs := make([]remoteEngineRelease, len(targets)), make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { rels[i], errs[i] = m.fetchUpstreamRelease(ctx, client, t) })
	}
	wg.Wait()
	succeeded, firstErr := 0, error(nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, rel := range rels {
		if errs[i] != nil || strings.TrimSpace(rel.Version) == "" {
			err := errs[i]
			if err == nil {
				err = fmt.Errorf("empty release version for %s", targets[i].key)
			}
			firstErr = cmp.Or(firstErr, err)
		} else {
			rel.FetchedAt = nowTime
			if prev, ok := m.remote[targets[i].key]; ok && strings.EqualFold(strings.TrimSpace(prev.Version), strings.TrimSpace(rel.Version)) {
				for _, a := range prev.Assets {
					if a.URL != "" && !slices.ContainsFunc(rel.Assets, func(cur remoteReleaseAsset) bool { return cur.URL == a.URL }) {
						rel.Assets = append(rel.Assets, a)
					}
				}
			}
			m.remote[targets[i].key], succeeded = rel, succeeded+1
			m.remoteVersion.Add(1)
		}
	}
	if data, err := json.Marshal(engineUpdateCacheDoc{Version: 1, Entries: m.remote}); succeeded > 0 && err == nil {
		if p := strings.TrimSpace(m.opts.CachePath); p != "" {
			_ = writeFileAtomicPath(p, data, 0o700, 0o600)
		} else if m.service != nil {
			m.service.setStudioKV("engine_update_cache.v1", string(data), "")
		}
	}
	return succeeded, firstErr, nil
}
func (m *engineUpdateManager) ghGetJSON(ctx context.Context, client *http.Client, path string, dst any) (int, error) {
	return httpGetJSON(ctx, client, strings.TrimRight(m.opts.GitHubAPIBase, "/")+path, "application/vnd.github+json", "InferYard-Studio/"+Version, 4<<20, dst)
}
func (m *engineUpdateManager) releaseFromGitHubPayload(key, family, dist string, p githubReleasePayload) remoteEngineRelease {
	assets := make([]remoteReleaseAsset, 0, len(p.Assets))
	for _, a := range p.Assets {
		if dl := strings.TrimSpace(a.BrowserDownloadURL); dl != "" && (validEngineSource(dl) || m.opts.AllowInsecureHTTP) {
			h, ok := strings.CutPrefix(strings.TrimSpace(strings.ToLower(a.Digest)), "sha256:")
			assets = append(assets, remoteReleaseAsset{Name: strings.TrimSpace(a.Name), URL: dl, Bytes: a.Size, SHA256: pickStr(ok && isHex64(h), h, "")})
		}
	}
	return remoteEngineRelease{Key: key, Family: family, Distribution: dist, Version: strings.TrimSpace(p.TagName), ReleaseURL: strings.TrimSpace(p.HTMLURL), Assets: assets}
}
func (m *engineUpdateManager) listGHReleases(ctx context.Context, client *http.Client, repo, key, family, dist string, perPage int, stableOnly bool) (out []remoteEngineRelease, err error) {
	var ps []githubReleasePayload
	if _, err = m.ghGetJSON(ctx, client, fmt.Sprintf("/repos/%s/releases?per_page=%d", repo, perPage), &ps); err != nil {
		return nil, err
	}
	for _, p := range ps {
		if !p.Draft && (!stableOnly || !p.Prerelease) && strings.TrimSpace(p.TagName) != "" {
			out = append(out, m.releaseFromGitHubPayload(key, family, dist, p))
		}
	}
	if stableOnly {
		slices.SortStableFunc(out, func(a, b remoteEngineRelease) int {
			c, ok := version.CompareEngineVersions(b.Version, a.Version)
			return pick(ok, c, 0)
		})
	}
	return out, nil
}
func (m *engineUpdateManager) fetchGitHubRelease(ctx context.Context, client *http.Client, key, family, dist, repo string, allowPre bool) (remoteEngineRelease, error) {
	var p githubReleasePayload
	status, err := m.ghGetJSON(ctx, client, "/repos/"+repo+"/releases/latest", &p)
	rel := m.releaseFromGitHubPayload(key, family, dist, p)
	if err != nil || p.Draft {
		if err == nil || status != http.StatusNotFound || !allowPre {
			return remoteEngineRelease{}, cmp.Or(err, fmt.Errorf("draft release"))
		} else if rels, lerr := m.listGHReleases(ctx, client, repo, key, family, dist, 5, false); lerr != nil || len(rels) == 0 {
			return remoteEngineRelease{}, cmp.Or(lerr, fmt.Errorf("no usable release"))
		} else {
			rel = rels[0]
		}
	}
	hasArch := func(r remoteEngineRelease) bool {
		return slices.ContainsFunc(r.Assets, func(a remoteReleaseAsset) bool { return isEngineArchive(strings.ToLower(a.Name)) })
	}
	if family == "llama-cpp" && !hasArch(rel) {
		rels, _ := m.listGHReleases(ctx, client, repo, key, family, dist, 5, false)
		if i := slices.IndexFunc(rels, hasArch); i >= 0 {
			rel = rels[i]
		}
	}
	return rel, pick(rel.Version == "", fmt.Errorf("empty tag_name for %s", repo), error(nil))
}
func (m *engineUpdateManager) fetchUpstreamRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	plat := cmp.Or(strings.TrimSpace(target.platform), strings.TrimSpace(m.opts.Platform), CurrentPlatform())
	spec, ok := engine.UpdateSpecOf(target.family)
	if !ok {
		return remoteEngineRelease{}, fmt.Errorf("unsupported engine target: %s (%s)", target.family, target.platform)
	}
	switch spec.Strategy {
	case engine.UpdateStrategyDirectBinary, engine.UpdateStrategyManagedSetup:
		if len(spec.GitHubRepos) == 0 {
			return remoteEngineRelease{}, fmt.Errorf("no github repo configured for %s", target.family)
		}
		repo := spec.GitHubRepos[0]
		dist, _, _ := strings.Cut(repo, "/")
		if len(spec.ReleaseDistributions) > 0 && strings.EqualFold(target.distribution, "PrismML") {
			dist = "PrismML"
			for _, candidate := range spec.GitHubRepos {
				if strings.Contains(strings.ToLower(candidate), "prism") {
					repo = candidate
					break
				}
			}
		}
		rel, err := m.fetchGitHubRelease(ctx, client, target.key, target.family, dist, repo, len(spec.ReleaseDistributions) == 0)
		if tag := strings.TrimSpace(rel.Version); err == nil && target.family == "polystrata" && tag != "" && !strings.ContainsAny(tag, "/\\ \t\r\n?#") && tag != "." && tag != ".." {
			rel.DownloadURL = "https://github.com/" + repo + "/archive/refs/tags/" + tag + ".tar.gz"
		}
		return rel, err
	case engine.UpdateStrategyManagedVenv:
		if plat == "darwin/arm64" && len(spec.GitHubRepos) > 0 && spec.PyPIPackage != "" {
			minorStr, _ := version.DefaultPyMinor(target.pyMinor)
			norm := func(t string) string { return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(t)), "v") }
			metalRepo := spec.GitHubRepos[0]
			coreRepo := "vllm-project/vllm"
			matchPair := func(vr, mr remoteEngineRelease) (remoteEngineRelease, bool) {
				cw, ok1 := matchMacOSWheel(vr.Assets, "vllm-", "_arm64.whl", minorStr, false)
				mw, ok2 := matchMacOSWheel(mr.Assets, "vllm_metal-", "_arm64.whl", minorStr, false)
				vr.Distribution, vr.WheelURLs = "GitHub", []string{cw.URL, mw.URL}
				return vr, norm(vr.Version) != "" && norm(vr.Version) == norm(mr.Version) && ok1 && ok2
			}
			vr, err := m.fetchGitHubRelease(ctx, client, target.key, target.family, "GitHub", coreRepo, false)
			var mr remoteEngineRelease
			if err == nil {
				mr, err = m.fetchGitHubRelease(ctx, client, target.key+":metal", target.family, "GitHub", metalRepo, false)
			}
			if err != nil {
				return remoteEngineRelease{}, err
			} else if rel, ok := matchPair(vr, mr); ok {
				return rel, nil
			} else if c, ok := version.CompareEngineVersions(vr.Version, mr.Version); ok && c != 0 {
				repo, k, t := pickStr(c > 0, coreRepo, metalRepo), pickStr(c > 0, target.key, target.key+":metal"), strings.TrimSpace(pickStr(c > 0, mr.Version, vr.Version))
				for _, cand := range []string{t, pickStr(strings.HasPrefix(strings.ToLower(t), "v"), t[min(1, len(t)):], "v"+t)} {
					var p githubReleasePayload
					if st, gerr := m.ghGetJSON(ctx, client, "/repos/"+repo+"/releases/tags/"+url.PathEscape(cand), &p); gerr == nil && !p.Draft && strings.TrimSpace(p.TagName) != "" {
						al := m.releaseFromGitHubPayload(k, target.family, "GitHub", p)
						if rel, matched := matchPair(pick(c > 0, al, vr), pick(c > 0, mr, al)); matched {
							return rel, nil
						}
						break
					} else if gerr != nil && st != http.StatusNotFound {
						break
					}
				}
			}
			vList, _ := m.listGHReleases(ctx, client, coreRepo, target.key, target.family, "GitHub", 10, true)
			mList, _ := m.listGHReleases(ctx, client, metalRepo, target.key+":metal", target.family, "GitHub", 10, true)
			for _, r := range vList {
				for _, mr := range mList {
					if matched, ok := matchPair(r, mr); ok {
						return matched, nil
					}
				}
			}
			return remoteEngineRelease{}, fmt.Errorf("missing matched macOS arm64 wheels for vllm %s / vllm-metal %s", vr.Version, mr.Version)
		}
		if spec.PyPIPackage != "" {
			var doc struct{ Info struct{ Version string } }
			pkg := cmp.Or(spec.PyPIPackage, spec.VenvPackage, target.family)
			if _, err := httpGetJSON(ctx, client, strings.TrimRight(m.opts.PyPIAPIBase, "/")+"/pypi/"+pkg+"/json", "application/json", "InferYard-Studio/"+Version, 4<<20, &doc); err != nil {
				return remoteEngineRelease{}, err
			}
			ver := strings.TrimSpace(doc.Info.Version)
			return remoteEngineRelease{Key: target.key, Family: target.family, Distribution: "PyPI", Version: ver, ReleaseURL: fmt.Sprintf("https://pypi.org/project/%s/%s/", pkg, ver)}, pick(ver == "", fmt.Errorf("empty pypi version for %s", pkg), error(nil))
		}
		if plat == "darwin/arm64" && len(spec.GitHubRepos) > 0 {
			minorStr, _ := version.DefaultPyMinor(target.pyMinor)
			pkgPrefix := cmp.Or(spec.VenvPackage, target.family) + "-"
			rels, err := m.listGHReleases(ctx, client, spec.GitHubRepos[0], target.key, target.family, "GitHub", 10, true)
			for _, rel := range rels {
				l := strings.ToLower(strings.TrimSpace(rel.Version))
				sv, svOK := version.ParseSemverVersion(l)
				_, cliPre, cliOK := version.ParseCLISemver(l)
				if w, ok := matchMacOSWheel(rel.Assets, pkgPrefix, ".whl", minorStr, true); !containsAnySub(l, "rc", "dev", "alpha", "beta") && !(cliOK && cliPre) && !(svOK && sv.Pre != "") && ok {
					rel.Version, rel.WheelURLs = strings.TrimPrefix(strings.TrimSpace(rel.Version), cmp.Or(spec.VersionTagPrefix, "v")), []string{w.URL}
					return rel, nil
				}
			}
			return remoteEngineRelease{}, cmp.Or(err, fmt.Errorf("missing stable macOS wheel for %s (cp3%s)", target.family, minorStr))
		}
	}
	return remoteEngineRelease{}, fmt.Errorf("unsupported engine target: %s (%s)", target.family, target.platform)
}
func matchMacOSWheel(assets []remoteReleaseAsset, prefix, suffix, pyMinor string, preferUniversal bool) (remoteReleaseAsset, bool) {
	minorStr, targetMinor := version.DefaultPyMinor(pyMinor)
	cpTag, exactPair, best, has := "cp3"+minorStr+"-", "cp3"+minorStr+"-cp3"+minorStr+"-", [3]remoteReleaseAsset{}, [3]bool{}
	for _, a := range assets {
		if l := strings.ToLower(strings.TrimSpace(a.Name)); strings.HasPrefix(l, prefix) && strings.Contains(l, "macosx_") && strings.HasSuffix(l, suffix) {
			if idx := pick(preferUniversal && strings.Contains(l, exactPair) && strings.Contains(l, "universal2.whl"), 0, pick(strings.Contains(l, cpTag), 1, pick(version.ABI3WheelCompatible(l, targetMinor), 2, -1))); idx >= 0 && !has[idx] {
				best[idx], has[idx] = a, true
			}
		}
	}
	i := slices.Index(has[:], true)
	return best[max(i, 0)], i >= 0
}
func matchLlamaReleaseAsset(assets []remoteReleaseAsset, platform string, wantCUDA bool) (remoteReleaseAsset, bool) {
	type rule struct{ anyOf, allOf, noneOf []string }
	rules := map[string][]rule{
		"darwin/arm64":       {{allOf: []string{"macos-arm64"}, noneOf: []string{"kleidiai"}}, {allOf: []string{"macos-arm64"}}},
		"darwin/amd64":       {{anyOf: []string{"macos-x64", "macos-amd64"}}},
		"linux/arm64":        {{anyOf: []string{"ubuntu-arm64", "linux-arm64"}}},
		"windows/amd64:cuda": {{allOf: []string{"win-cuda-12.4", "x64"}}, {allOf: []string{"win-cuda-12", "x64"}}, {allOf: []string{"win-cuda", "x64"}}},
		"windows/amd64:cpu":  {{allOf: []string{"win-cpu-x64"}}, {allOf: []string{"win-avx2-x64"}}, {allOf: []string{"win-vulkan-x64"}}},
		"linux/amd64:cuda":   {{anyOf: []string{"ubuntu", "linux"}, allOf: []string{"cuda-12.8", "x64"}, noneOf: []string{"arm64"}}, {anyOf: []string{"ubuntu", "linux"}, allOf: []string{"cuda-12.4", "x64"}, noneOf: []string{"arm64"}}, {anyOf: []string{"ubuntu", "linux"}, allOf: []string{"cuda-12", "x64"}, noneOf: []string{"arm64"}}, {anyOf: []string{"ubuntu", "linux"}, allOf: []string{"cuda", "x64"}, noneOf: []string{"arm64"}}},
		"linux/amd64:cpu":    {{anyOf: []string{"ubuntu-x64", "linux-x64"}, noneOf: []string{"rocm", "sycl", "vulkan", "cuda"}}, {anyOf: []string{"ubuntu-x64", "linux-x64"}, noneOf: []string{"cuda", "rocm", "sycl"}}},
	}[pickStr(platform == "windows/amd64" || platform == "linux/amd64", platform+pickStr(wantCUDA, ":cuda", ":cpu"), platform)]
	for _, r := range rules {
		var first remoteReleaseAsset
		for _, a := range assets {
			if l := strings.ToLower(a.Name); isEngineArchive(l) && !containsAnySub(l, "cudart", "xcframework", "source") && (len(r.anyOf) == 0 || containsAnySub(l, r.anyOf...)) && !slices.ContainsFunc(r.allOf, func(s string) bool { return !strings.Contains(l, s) }) && !containsAnySub(l, r.noneOf...) {
				if strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz") {
					return a, true
				}
				first = cmp.Or(first, a)
			}
		}
		if first.Name != "" {
			return first, true
		}
	}
	return remoteReleaseAsset{}, false
}
func matchSplashReleaseAsset(assets []remoteReleaseAsset, platform string) (remoteReleaseAsset, bool) {
	if platform != "darwin/arm64" {
		return remoteReleaseAsset{}, false
	}
	var first remoteReleaseAsset
	for _, a := range assets {
		l := strings.ToLower(strings.TrimSpace(a.Name))
		if isEngineArchive(l) && strings.Contains(l, "splash") && strings.Contains(l, "arm64") && strings.Contains(l, "macos") {
			if strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz") {
				return a, true
			}
			first = cmp.Or(first, a)
		}
	}
	return first, first.Name != ""
}
func resolveEngineExecutablePath(e registryEntry) string {
	if decl, ok := readInstallationDecl(e.installation); e.installation != "" && ok && strings.TrimSpace(decl.Executable) != "" {
		return filepath.Clean(strings.TrimSpace(decl.Executable))
	}
	return pickStr(strings.TrimSpace(e.path) != "", filepath.Clean(strings.TrimSpace(e.path)), "")
}
func readInstallationVersion(instPath string) string {
	decl, ok := readInstallationDecl(instPath)
	ver := strings.TrimSpace(decl.Version)
	if !ok || ver != "" {
		return ver
	}
	for _, r := range uniqueCleanPaths([]string{strings.TrimSpace(decl.WorkingDirectory), filepath.Dir(instPath)}) {
		if decl.Family == "strata" {
			if rec, ok := readStrataRuntimeReceipt(r); ok && strings.TrimSpace(rec.ReleaseVersion) != "" {
				return strings.TrimSpace(rec.ReleaseVersion)
			} else if m := strataReleaseDir.FindStringSubmatch(filepath.Base(r)); ver == "" && m != nil {
				ver = "v" + m[1]
			}
		} else if decl.Family == "polystrata" {
			if v := readPolystrataReceiptVersion(r); v != "" {
				return v
			}
			for _, sub := range polystrataBuildJSONSubpaths() {
				ver = cmp.Or(ver, readBuildJSONVersion(filepath.Join(r, sub)))
			}
		}
	}
	return ver
}
func readPrepareMetaForEntry(e registryEntry, want func(enginePrepareMeta) string) string {
	if bp := resolveEngineExecutablePath(e); bp != "" {
		for _, root := range uniqueCleanPaths([]string{filepath.Dir(bp), filepath.Dir(filepath.Dir(bp))}) {
			if meta, ok := readEnginePrepareMetaCached(filepath.Join(root, "engine-prepare.json")); ok && want(meta) != "" {
				return want(meta)
			}
		}
	}
	return ""
}
func readLlamaPrepareSourceVersion(e registryEntry) string {
	return readPrepareMetaForEntry(e, func(m enginePrepareMeta) string { return version.ExtractTagFromReleaseURL(m.sourceURL) })
}
func venvRootFromExecutablePath(enginePath string) string {
	exe := strings.TrimSpace(enginePath)
	if strings.EqualFold(filepath.Ext(exe), ".json") {
		decl, ok := readInstallationDecl(exe)
		d := strings.TrimSpace(decl.Executable)
		exe = pickStr(ok && d != "", pickStr(filepath.IsAbs(d), d, filepath.Join(filepath.Dir(enginePath), d)), "")
	}
	return engines.VenvRootFromExecutable(exe)
}
func venvRootFromEntry(e registryEntry) string {
	return venvRootFromExecutablePath(resolveEngineExecutablePath(e))
}
func readVenvPackageVersion(e registryEntry, fam string) string {
	if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyManagedVenv {
		return engines.VenvPackageVersion(venvRootFromEntry(e), cmp.Or(spec.VenvPackage, fam))
	}
	return ""
}
func venvPythonPath(e registryEntry) string {
	if vr := venvRootFromEntry(e); vr != "" {
		for _, rel := range pick(runtime.GOOS == "windows", []string{"Scripts/python.exe", "python.exe"}, []string{"bin/python", "bin/python3"}) {
			if info, err := os.Stat(filepath.Join(vr, filepath.FromSlash(rel))); err == nil && !info.IsDir() {
				return filepath.Join(vr, filepath.FromSlash(rel))
			}
		}
		exe := resolveEngineExecutablePath(e)
		return pickStr(strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python"), exe, "")
	}
	return ""
}
func venvPythonMinorFromEntry(e registryEntry) string {
	if vr := venvRootFromEntry(e); vr != "" {
		for _, pat := range []string{"Lib/site-packages", "lib/python*/site-packages", "lib64/python*/site-packages"} {
			matches, _ := filepath.Glob(filepath.Join(vr, filepath.FromSlash(pat)))
			for _, sd := range matches {
				_, rest, ok := strings.Cut(strings.ToLower(filepath.ToSlash(sd)), "python3.")
				if d := strings.TrimSuffix(rest, strings.TrimLeft(rest, "0123456789")); ok && d != "" {
					if info, err := os.Stat(sd); err == nil && info.IsDir() {
						return d
					}
				}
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
	return pickStr(containsAnySub(strings.ToLower(installedVer+" "+eligRel+" "+e.engine.Name+" "+e.displayName+" "+e.path+" "+e.receipt), "prism") || readPrepareMetaForEntry(e, func(m enginePrepareMeta) string { return pickStr(m.hasPrismML, "1", "") }) != "", "PrismML", "ggml-org")
}
func DetectLocalEngineMLXVLMVersion(e EngineAsset) string {
	return cmp.Or(strings.TrimSpace(e.MLXVLMVersion), engines.VenvPackageVersion(cmp.Or(venvRootFromExecutablePath(e.Path), engines.VenvRootFromExecutable(e.Path)), "mlx-vlm"))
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
	if v := readVenvPackageVersion(e, fam); v != "" {
		return v
	} else if spec, ok := engine.UpdateSpecOf(fam); ok && spec.Strategy == engine.UpdateStrategyDirectBinary && readLlamaPrepareSourceVersion(e) != "" {
		return readLlamaPrepareSourceVersion(e)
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
			var rj struct {
				Version string `json:"version"`
			}
			if readJSONFile(filepath.Join(dir, "release.json"), &rj) && strings.TrimSpace(rj.Version) != "" {
				return strings.TrimSpace(rj.Version)
			}
		}
	}
	if rdoc := map[string]any(nil); e.receipt != "" && readJSONFile(e.receipt, &rdoc) && strings.TrimSpace(str(text(rdoc["engine_release"]))) != "" {
		return strings.TrimSpace(str(text(rdoc["engine_release"])))
	}
	for p := range strings.SplitSeq(e.displayName+"·"+e.engine.Name, "·") {
		if seg := strings.TrimSpace(p); version.IsKnownEngineVersion(seg) {
			return seg
		}
	}
	bp := resolveEngineExecutablePath(e)
	info, err := os.Stat(bp)
	updSpec, hasUpdSpec := engine.UpdateSpecOf(fam)
	canProbeBinary := (hasUpdSpec && updSpec.Strategy == engine.UpdateStrategyDirectBinary) || fam == "omlx"
	if !canProbeBinary || bp == "" || err != nil || (fam == "omlx" && strings.HasPrefix(strings.ToLower(filepath.Base(bp)), "python")) {
		return ""
	}
	fp := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
	if s != nil && s.engineUpdater != nil {
		if ent := withMu(&s.engineUpdater.mu, func() [2]string { return s.engineUpdater.binaryVersions[bp] }); ent[0] == fp {
			return ent[1]
		}
	}
	if !allowProbe {
		return ""
	}
	pctx, cancel := context.WithTimeout(normalizeProgressCtx(ctx), 5*time.Second)
	defer cancel()
	raw, _ := exec.CommandContext(pctx, bp, "--version").CombinedOutput()
	ver := ""
	switch fam {
	case "llama-cpp":
		ver = version.ParseLlamaServerVersionOutput(string(raw))
	case "splash":
		ver, _ = engines.ParseSplashVersion(string(raw))
	default:
		for line := range strings.SplitSeq(string(raw), "\n") {
			for _, f := range strings.Fields(pickStr(!strings.Contains(strings.ToLower(line), "python"), line, "")) {
				if _, ok := version.ParseSemverVersion(strings.Trim(f, "(),;:")); ver == "" && ok {
					ver = strings.TrimPrefix(strings.Trim(f, "(),;:"), "v")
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
func engineUpdateCoverageKey(info EngineUpdateInfo) string {
	fam := cmp.Or(info.Family, info.Engine)
	spec, ok := engine.UpdateSpecOf(fam)
	dist := pickStr(ok && len(spec.ReleaseDistributions) > 0, info.Distribution, "")
	return fam + pickStr(dist != "", ":"+dist, "") + pickStr(info.Variant != "", ":"+info.Variant, "")
}
func engineUpdateGroupKey(name string, info EngineUpdateInfo) string {
	k := engineUpdateCoverageKey(info)
	return pickStr(info.Action == EngineUpdateActionVenv, k+":venv:"+name, k)
}
func engineUpdateAtLatest(info EngineUpdateInfo) bool {
	c, ok := version.CompareEngineVersions(info.InstalledVersion, info.LatestVersion)
	return strings.TrimSpace(info.InstalledVersion) != "" && strings.TrimSpace(info.LatestVersion) != "" && ok && c >= 0
}
func countUpdatableEngineTargets(updates map[string]EngineUpdateInfo) (n int) {
	groups := map[string][2]bool{}
	for name, info := range updates {
		k := engineUpdateGroupKey(name, info)
		st := groups[k]
		groups[k] = [2]bool{st[0] || (info.HasUpdate && !info.LatestInstalled), st[1] || (!info.HasUpdate && len(info.MissingComponents) == 0 && engineUpdateAtLatest(info))}
	}
	for _, st := range groups {
		n += pick(st[0] && !st[1], 1, 0)
	}
	return n
}
func evaluateEngineUpdates(in engineUpdateEvalInput) map[string]EngineUpdateInfo {
	cat, activeCat, appVer, entryByName, eligs := DefaultEngineCatalog(), cmp.Or(in.verifiedCatalog, enginecatalog.Active()), cmp.Or(strings.TrimSpace(in.appVersion), embedded.ToolVersion()), make(map[string]registryEntry, len(in.engines)), pick(len(in.checks.Engines) > 0, maps.Clone(in.checks.Engines), map[string]EngineEligibility{})
	for _, e := range in.engines {
		entryByName[e.engine.Name] = e
		if e.engine.Name != "" && !hasKey(eligs, e.engine.Name) {
			eligs[e.engine.Name] = EngineEligibility{Family: e.engine.Family}
		}
	}
	out, covered := map[string]EngineUpdateInfo{}, map[string]bool{}
	for name, elig := range eligs {
		entry, hasEntry := entryByName[name]
		famID := version.NormalizeCatalogFamilyID(elig.Family, entry.engine.Family, entry.family, entry.engine.Name, entry.path, name)
		fam, ok := cat.FamilyByID(famID)
		if famID == "" || !ok {
			continue
		}
		verRel, dist, remKey := pickStr(elig.State == EngineCheckEligible, strings.TrimSpace(elig.Release), ""), "", famID
		if famID == "llama-cpp" {
			hint := cmp.Or(strings.TrimSpace(in.versionByName[name]), strings.TrimSpace(entry.engine.Version))
			if dist = remoteLlamaDistribution(entry, hint); !in.remoteNode {
				dist = detectLlamaDistribution(entry, hint, verRel)
			}
			remKey = "llama-cpp:" + dist
		}
		var mdoc struct{ Mode string }
		wantCUDA := hasEntry && ((in.remoteNode && strings.Contains(strings.ToLower(entry.engine.Distribution), "cuda")) || (!in.remoteNode && (strings.Contains(strings.ToLower(entry.displayName+entry.engine.Name), "cuda") || (entry.receipt != "" && readJSONFile(entry.receipt, &mdoc) && strings.EqualFold(strings.TrimSpace(mdoc.Mode), "cuda")))))
		pyMinor := version.ParsePythonMinor(entry.engine.Python)
		if pyMinor == "" && !in.remoteNode && hasEntry {
			pyMinor = venvPythonMinorFromEntry(entry)
		}
		pyMinor = cmp.Or(pyMinor, strings.TrimSpace(in.defaultPyMinors[famID]), pickStr(famID == "vllm" || len(in.defaultPyMinors) == 0, strings.TrimSpace(in.defaultVLLMPyMinor), ""), "12")
		filterCompatRels := func(rels []EngineRelease) []EngineRelease {
			return slices.DeleteFunc(slices.Clone(rels), func(r EngineRelease) bool {
				return !enginecatalog.MinInferYardVersionSatisfied(appVer, releaseMinInferYardVersion(activeCat, famID, r.ID))
			})
		}
		cands, platRels := []string{strings.TrimSpace(elig.Version), strings.TrimSpace(in.versionByName[name]), strings.TrimSpace(entry.engine.Version), verRel}, filterCompatRels(fam.ReleasesForPlatform(in.platform, false))
		catRels := pick(len(platRels) > 0, platRels, filterCompatRels(fam.Releases))
		if f := slices.DeleteFunc(slices.Clone(catRels), func(r EngineRelease) bool {
			return dist == "" || !strings.EqualFold(strings.TrimSpace(r.Distribution), dist)
		}); len(f) > 0 {
			catRels = f
		}
		installed, latest, relID, hasUpdate, matchedCat := "", "", "", false, false
		for i := 0; i < len(cands) && !matchedCat; i++ {
			if c := cands[i]; c != "" {
				installed = cmp.Or(installed, c)
				for _, r := range catRels {
					if cmpV, ok := version.CompareEngineVersions(c, r.Version); ok {
						if d, ok2 := version.CompareEngineVersions(latest, r.Version); !matchedCat || (ok2 && d < 0) {
							installed, latest, relID, hasUpdate, matchedCat = c, strings.TrimSpace(r.Version), r.ID, cmpV < 0, true
						}
					}
				}
			}
		}
		if i := slices.IndexFunc(catRels, func(r EngineRelease) bool { return strings.TrimSpace(r.Version) != "" }); !matchedCat && i >= 0 {
			latest, relID = strings.TrimSpace(catRels[i].Version), catRels[i].ID
		}
		info := EngineUpdateInfo{Engine: name, Family: famID, InstalledVersion: installed, LatestVersion: latest, ReleaseID: relID, ReleaseURL: fam.ReleasesURL, Distribution: dist, Variant: pickStr(famID == "llama-cpp", pickStr(wantCUDA, "cuda", "cpu"), ""), Source: "catalog", HasUpdate: hasUpdate}
		var catWheels []string
		if i := slices.IndexFunc(fam.Releases, func(r EngineRelease) bool {
			return (relID != "" && r.ID == relID) || (relID == "" && enginecatalog.MinInferYardVersionSatisfied(appVer, releaseMinInferYardVersion(activeCat, famID, r.ID)))
		}); i >= 0 {
			info.ReleaseURL, info.Distribution = fam.Releases[i].ReleaseURL, cmp.Or(info.Distribution, strings.TrimSpace(fam.Releases[i].Distribution))
			for _, b := range fam.Releases[i].Builds {
				if len(catWheels) == 0 && b.CanManagedVenvInstallOn(in.platform) && b.ManagedSpec != nil && len(b.ManagedSpec.WheelURLs) > 0 {
					catWheels = slices.Clone(b.ManagedSpec.WheelURLs)
				}
				if info.DownloadURL == "" && (b.CanDirectDownloadOn(in.platform) || b.AcquireMode == EngineAcquireManagedSetup) && (b.Platform == in.platform || b.Platform == "any") && (fam.ID != "llama-cpp" || wantCUDA == strings.Contains(strings.ToLower(b.Variant+b.Profile), "cuda")) && len(b.Artifacts) > 0 {
					info.DownloadURL, info.AssetName, info.AssetBytes = b.Artifacts[0].URL, b.Artifacts[0].Filename, b.TotalBytes()
					if b.AcquireMode == EngineAcquireDirect && isHex64(b.Artifacts[0].SHA256) {
						info.ArchiveSHA256 = b.Artifacts[0].SHA256
					}
				}
			}
		}
		localVenv, isReadOnly := !in.remoteNode && hasEntry && venvPythonPath(entry) != "", !in.remoteNode && hasEntry && isReadOnlyEnginePath(entry.rawPath, entry.path, in.paths)
		venvReady, installedBackend := (hasEntry && in.remoteNode && entry.engine.InstallMode == "managed_venv" && entry.engine.Deletable) || (localVenv && !isReadOnly), ""
		if art, ok := strataTerminalArtifact(in.platform); famID == "strata" && ok {
			info.ArchiveSHA256 = art.SHA256
		} else if famID == "polystrata" {
			if !in.remoteNode && hasEntry && entry.installation != "" {
				wd, _ := readInstallationDirs(entry.installation)
				installedBackend = readPolystrataBackend(cmp.Or(wd, filepath.Dir(entry.installation)))
			}
			if spec, ok := defaultPolystrataPrebuilt(in.platform); ok && installedBackend != "hip" {
				info.PrebuiltURL, info.PrebuiltSHA256 = spec.URL, spec.SHA256
			}
		} else if famID == "mlx-lm" && hasEntry {
			if (!in.remoteNode && !engines.MLXVLMVersionSatisfied(DetectLocalEngineMLXVLMVersion(entry.publicEngine()))) || (in.remoteNode && !engines.MLXVLMVersionSatisfied(EngineMLXVLMVersion(entry.engine))) {
				info.MissingComponents = append(info.MissingComponents, "mlx-vlm")
			}
			if vr := cmp.Or(venvRootFromEntry(entry), engines.VenvRootFromExecutable(entry.installation)); localVenv && vr != "" && !engines.HasVenvPackage(vr, "tiktoken") {
				info.MissingComponents = append(info.MissingComponents, "tiktoken")
			}
		} else if (famID == "vllm" || famID == "omlx") && info.HasUpdate && ((famID == "vllm" && in.platform != "darwin/arm64") || (in.platform == "darwin/arm64" && pyMinor == "12")) {
			info.WheelURLs = catWheels
		}
		lookupKey := pickStr(famID == "vllm", version.VLLMCacheKey(in.platform, pyMinor), pickStr(famID == "omlx", version.OMLXCacheKey(in.platform, pyMinor), remKey))
		rem, hasRem := in.remote[lookupKey]
		if famID == "llama-cpp" && strings.EqualFold(dist, "PrismML") {
			platKey := pickStr(in.platform == "windows/amd64", "llama-cpp:PrismML:windows/amd64", "llama-cpp:PrismML:unix")
			if pRem, okP := in.remote[platKey]; okP {
				rem, hasRem = pRem, true
			}
		}
		if lRem, hasL := in.remote["vllm"]; famID == "vllm" && hasL && ((in.platform == "darwin/arm64" && len(lRem.WheelURLs) > 0 && version.WheelsMatchPythonMinor(lRem.WheelURLs, pyMinor)) || (in.platform != "darwin/arm64" && len(lRem.WheelURLs) == 0)) && (!hasRem || lRem.FetchedAt.After(rem.FetchedAt)) {
			rem, hasRem = lRem, true
		}
		isHB := false
		if !in.remoteNode && hasEntry {
			bp := resolveEngineExecutablePath(entry)
			res, _ := filepath.EvalSymlinks(bp)
			p1, p2 := filepath.ToSlash(strings.ToLower(filepath.Clean(bp))), pickStr(res != "", filepath.ToSlash(strings.ToLower(filepath.Clean(res))), "")
			isHB = bp != "" && (strings.HasPrefix(p1, "/opt/homebrew/") || strings.HasPrefix(p2, "/opt/homebrew/") || containsAnySub(p1+"\x00"+p2, "/cellar/llama.cpp/", "/cellar/splash/", "/homebrew/cellar/"))
		}
		if remVer := strings.TrimSpace(rem.Version); hasRem && remVer != "" && !(in.platform == "darwin/arm64" && len(rem.WheelURLs) == 0 && (famID == "vllm" || (famID == "omlx" && !isHB))) {
			llamaAsset, hasLlama := matchLlamaReleaseAsset(rem.Assets, in.platform, wantCUDA)
			splashAsset, hasSplash := matchSplashReleaseAsset(rem.Assets, in.platform)
			if ci := slices.IndexFunc(cands, func(c string) bool { _, ok := version.CompareEngineVersions(c, remVer); return c != "" && ok }); (famID != "llama-cpp" || hasLlama || isHB) && (famID != "splash" || hasSplash || isHB) && ci >= 0 {
				cmpVal, _ := version.CompareEngineVersions(cands[ci], remVer)
				if rc, rcOK := version.CompareEngineVersions(info.LatestVersion, remVer); !matchedCat || (info.LatestVersion != "" && rcOK && rc <= 0) {
					info.InstalledVersion, info.LatestVersion, info.HasUpdate, info.Source, info.ReleaseID, info.ReleaseURL, info.Distribution = cands[ci], remVer, cmpVal < 0, cmp.Or(strings.TrimSpace(rem.Source), "remote"), strings.TrimSpace(rem.ReleaseID), cmp.Or(strings.TrimSpace(rem.ReleaseURL), info.ReleaseURL), cmp.Or(strings.TrimSpace(rem.Distribution), info.Distribution)
					if len(rem.WheelURLs) > 0 && in.platform == "darwin/arm64" && wheelsCompatibleWithPythonMinor(rem.WheelURLs, pyMinor) {
						info.WheelURLs = slices.Clone(rem.WheelURLs)
						if len(rem.Packages) > 0 {
							info.Packages = slices.Clone(rem.Packages)
						}
					} else if len(rem.WheelURLs) == 0 && len(rem.Packages) > 0 {
						info.Packages = slices.Clone(rem.Packages)
					}
					if rIdx := slices.IndexFunc(platRels, func(r EngineRelease) bool { return strings.EqualFold(strings.TrimSpace(r.Version), remVer) }); rIdx >= 0 {
						info.ReleaseID = platRels[rIdx].ID
					}
					if famID == "llama-cpp" {
						info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = llamaAsset.URL, llamaAsset.Name, llamaAsset.Bytes, llamaAsset.SHA256
					} else if famID == "splash" && hasSplash {
						info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = splashAsset.URL, splashAsset.Name, splashAsset.Bytes, splashAsset.SHA256
					} else if dl := strings.TrimSpace(rem.DownloadURL); famID == "polystrata" && dl != "" && (info.ReleaseID == "" || info.Source == verifiedFeedSource) {
						pb, ok := matchPolystrataPrebuiltAsset(rem.Assets, in.platform, installedBackend)
						info.DownloadURL, info.PrebuiltURL, info.PrebuiltSHA256, info.AssetName, info.AssetBytes = dl, pickStr(ok, pb.URL, ""), pickStr(ok, pb.SHA256, ""), pickStr(ok, pb.Name, filepath.Base(dl)), pick(ok, pb.Bytes, int64(0))
					} else if famID == "strata" {
						a, ok := matchStrataTerminalAsset(rem.Assets, in.platform)
						info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = pickStr(ok, a.URL, info.DownloadURL), pickStr(ok, a.Name, info.AssetName), pick(ok, a.Bytes, info.AssetBytes), pickStr(ok, a.SHA256, "")
					} else if famID == "ninfer" {
						if a, ok := matchNInferReleaseAsset(rem.Assets, entry); ok {
							info.DownloadURL, info.AssetName, info.AssetBytes, info.ArchiveSHA256 = a.URL, a.Name, a.Bytes, a.SHA256
						}
					}
				}
			}
		}
		info.HasUpdate, info.ReleaseVersion = info.HasUpdate || (len(info.MissingComponents) > 0 && venvReady), info.LatestVersion
		if info.HasUpdate && !info.LatestInstalled {
			info.Action = EngineUpdateActionDrawer
			updSpec, hasUpdSpec := engine.UpdateSpecOf(famID)
			if isHB && (famID == "llama-cpp" || famID == "omlx" || famID == "splash") {
				info.HintCommand = "brew upgrade " + map[string]string{"llama-cpp": "llama.cpp", "omlx": "omlx", "splash": "splash"}[famID]
			} else if ce, ok := CatalogEntryByURL(info.DownloadURL); famID == "llama-cpp" && strings.TrimSpace(info.DownloadURL) != "" && (in.platform != "windows/amd64" || (ok && strings.TrimSpace(ce.Profile) != "")) {
				info.Action = EngineUpdateActionDownload
			} else if famID != "llama-cpp" && hasUpdSpec && updSpec.Strategy == engine.UpdateStrategyDirectBinary && slices.Contains(updSpec.UpgradePlatforms, in.platform) && strings.TrimSpace(info.DownloadURL) != "" {
				info.Action = EngineUpdateActionDownload
			} else if !in.remoteNode && strings.TrimSpace(info.DownloadURL) != "" && ((famID == "polystrata" && strings.TrimSpace(info.PrebuiltURL) != "" && isHex64(info.PrebuiltSHA256)) || (famID == "strata" && isHex64(info.ArchiveSHA256))) {
				info.Action = EngineUpdateActionManaged
			} else if venvReady && (famID == "mlx-lm" || (famID == "vllm" && in.platform != "darwin/arm64" && in.platform != "darwin/amd64") || ((famID == "vllm" || famID == "omlx") && in.platform == "darwin/arm64" && len(info.WheelURLs) > 0)) {
				info.Action = EngineUpdateActionVenv
			}
		}
		out[name] = info
		if !info.HasUpdate && len(info.MissingComponents) == 0 && engineUpdateAtLatest(info) {
			covered[engineUpdateCoverageKey(info)] = true
		}
	}
	for name, info := range out {
		if info.HasUpdate && !info.IsComponentRepairOnly() && covered[engineUpdateCoverageKey(info)] && (info.Action != EngineUpdateActionVenv || entryByName[name].engine.Managed) {
			info.LatestInstalled, info.Action = true, EngineUpdateActionNone
			out[name] = info
		}
	}
	return out
}
func (s *Service) EngineUpdates() map[string]EngineUpdateInfo {
	checks, regEngines, verByName, probeCtx := s.EngineChecks(), s.registryEngines(), map[string]string{}, normalizeProgressCtx(s.ctx)
	for _, e := range regEngines {
		verByName[e.engine.Name] = s.extractInstalledVersion(probeCtx, e, "", false)
	}
	rem, platform, appVer := map[string]remoteEngineRelease(nil), CurrentPlatform(), embedded.ToolVersion()
	var verifiedCat *enginecatalog.VerifiedCatalog
	vllmPy := detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm")
	if s != nil && s.engineUpdater != nil {
		rem = s.engineUpdater.remoteSnapshot()
		platform = cmp.Or(strings.TrimSpace(s.engineUpdater.opts.Platform), platform)
		appVer = s.engineUpdater.currentAppVersion()
		verifiedCat = s.engineUpdater.activeCatalog()
	}
	defaultPyMinors := map[string]string{}
	for _, id := range engine.IDsByStrategy(engine.UpdateStrategyManagedVenv) {
		defaultPyMinors[id] = detectInstalledVenvPythonMinorFromEntries(regEngines, id)
	}
	return evaluateEngineUpdates(engineUpdateEvalInput{
		engines: regEngines, versionByName: verByName, checks: checks, remote: rem,
		platform: platform, appVersion: appVer, verifiedCatalog: verifiedCat,
		paths: s.paths, defaultVLLMPyMinor: vllmPy, defaultPyMinors: defaultPyMinors,
	})
}
func sanitizeEngineUpdateOutName(prefix, ver string) string {
	t := strings.TrimSpace(ver)
	if prefix == "llama-cpp-prism" && len(t) >= 6 && strings.EqualFold(t[:6], "prism-") {
		t = strings.TrimSpace(t[6:])
	}
	clean := strings.Map(func(r rune) rune {
		return pick((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-', r, '-')
	}, t)
	out := strings.Trim(prefix+"-"+clean, "-._")
	return pickStr(clean != "" && ValidDownloadName(out), out, prefix)
}
func readPolystrataBackend(dir string) string {
	for _, sub := range polystrataBuildJSONSubpaths() {
		var doc struct{ Backend string }
		if readJSONFile(filepath.Join(dir, sub), &doc) && slices.Contains([]string{"cuda", "hip", "metal"}, strings.ToLower(strings.TrimSpace(doc.Backend))) {
			return strings.ToLower(strings.TrimSpace(doc.Backend))
		}
	}
	return "auto"
}
func pathWithinRel(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return base != "" && base != "." && filepath.IsAbs(target) && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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
	return s.isLocalOwnerEngineEntryActiveLocked(engineName, entry) || (s.runsActiveLocked() && slices.ContainsFunc(s.runs, func(r *runEntry) bool {
		return r != nil && !terminal(r.Task.State) && ((r.Task.CandidatePath != nil && ((ePath != "" && filepath.Clean(strings.TrimSpace(*r.Task.CandidatePath)) == ePath) || (eInst != "" && filepath.Clean(strings.TrimSpace(*r.Task.CandidatePath)) == eInst))) || (strings.TrimSpace(r.Task.EngineFamily) != "" && strings.EqualFold(r.Task.EngineFamily, entry.engine.Family)))
	}))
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
	return s.localOwnerEngineDirInUseLocked(canonDir) || slices.ContainsFunc(s.runs, func(r *runEntry) bool {
		return r != nil && !terminal(r.Task.State) && r.Task.CandidatePath != nil && inDir(*r.Task.CandidatePath)
	}) || slices.ContainsFunc(s.downloads, func(d *downloadEntry) bool {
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
	} else if !info.HasUpdate || info.LatestInstalled {
		return DownloadTask{}, errWithMsg("engine_up_to_date", l10n.TR("core.engine_update.err.up_to_date"))
	}
	reg := s.registry()
	entry, hasEntry := findRegistryEntry(reg.engines, name)
	title := engineDisplayTitle(info.Family, name)
	switch info.Action {
	case EngineUpdateActionDownload:
		if strings.TrimSpace(info.DownloadURL) == "" {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
		s.refreshLocalOwnerAndLock()
		if spec, okSpec := engine.UpdateSpecOf(info.Family); okSpec && spec.RequiresInUseGuard && hasEntry && s.isEngineActiveLocked(name, entry) {
			s.mu.Unlock()
			return DownloadTask{}, errWithMsg("engine_in_use", l10n.TR("core.engine_update.err.engine_in_use"))
		}
		for _, d := range s.downloads {
			if d.Task.Kind == "engine" && d.Task.State == "downloading" && d.Task.SourceUrl == info.DownloadURL {
				snap := clone(d.Task)
				s.mu.Unlock()
				return snap, nil
			}
		}
		s.mu.Unlock()
		var replaced *replacedEngineTarget
		if hasEntry && entry.installation == "" && strings.TrimSpace(entry.path) != "" && !isSymlinkPath(entry.rawPath) && !isSymlinkPath(entry.path) {
			u := s.userSettings()
			ws := workspaceEnginesRoot(u, s.paths)
			canonWS, err1 := canonical(ws)
			canonAsset, err2 := canonical(entry.path)
			if _, inWS := strictlyInsideAnyRoot(canonAsset, []string{canonWS}); ws != "" && !isSymlinkPath(ws) && err1 == nil && err2 == nil && filepath.IsAbs(canonWS) && inWS {
				assets := make([]EngineAsset, len(reg.engines))
				for i, it := range reg.engines {
					assets[i] = EngineAsset{Name: it.engine.Name, Path: it.path}
				}
				targetDir := resolveEngineDeleteTarget(canonAsset, canonWS, name, assets)
				canonDir, err3 := canonical(targetDir)
				if _, dirInWS := strictlyInsideAnyRoot(canonDir, []string{canonWS}); targetDir != "" && !sameFileOrPath(targetDir, canonAsset) && !sameFileOrPath(targetDir, canonWS) && isNonSymlinkDir(targetDir) && err3 == nil && dirInWS && !overlapsResultsRoot(canonDir, derivedResultsRoot(u, s.paths)) && !slices.ContainsFunc(reg.engines, func(o registryEntry) bool {
					c, e := canonical(o.path)
					return o.path != "" && !sameFileOrPath(o.path, canonAsset) && e == nil && touchesSameOrWithin(canonDir, c)
				}) {
					replaced = &replacedEngineTarget{name: name, dir: canonDir, exePath: resolveEngineExecutablePath(entry), entry: entry}
				}
			}
		}
		outPrefix := pickStr(info.Family == "llama-cpp", pickStr(strings.EqualFold(info.Distribution, "PrismML"), "llama-cpp-prism", "llama-cpp"), cmp.Or(info.Family, "llama-cpp"))
		return s.createEngineDownloadTask(info.DownloadURL, "", sanitizeEngineUpdateOutName(outPrefix, info.LatestVersion), fmt.Sprintf("%s · %s", title, info.LatestVersion), info.AssetBytes, info.ArchiveSHA256, replaced)
	case EngineUpdateActionManaged:
		spec, okSpec := engine.UpdateSpecOf(info.Family)
		if strings.TrimSpace(info.DownloadURL) == "" || !okSpec || spec.Strategy != engine.UpdateStrategyManagedSetup || (info.Family == "strata" && !isHex64(info.ArchiveSHA256)) || (info.Family == "polystrata" && strings.TrimSpace(info.PrebuiltURL) == "") {
			return DownloadTask{}, engineUpdateManualRequiredErr()
		}
		dd, backend, isStrata, replaced := "", "", info.Family == "strata", (*replacedEngineTarget)(nil)
		if hasEntry && entry.installation != "" {
			wd, ddir := readInstallationDirs(entry.installation)
			instDir := cmp.Or(wd, filepath.Dir(entry.installation))
			if !isStrata {
				backend = readPolystrataBackend(instDir)
			}
			if !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) {
				if dd = ddir; !isStrata && (dd == "" || !filepath.IsAbs(dd)) {
					dd = existingPolystrataDataDir(instDir)
				}
				if u := s.userSettings(); strings.TrimSpace(entry.path) != "" {
					if dir, ok := pick(isStrata, managedStrataInstallDir, managedPolystrataInstallDir)(entryRawOrPath(entry), entry.path, workspaceEnginesRoot(u, s.paths), derivedResultsRoot(u, s.paths)); ok {
						replaced = &replacedEngineTarget{name: name, dir: dir, exePath: resolveEngineExecutablePath(entry), entry: entry}
					}
				}
			}
		}
		if isStrata {
			pre, rest, ok := strings.Cut(strings.TrimSuffix(strings.TrimSpace(info.DownloadURL), "/"), "/releases/download/")
			return s.CreateStrataSetup(StrataSetupRequest{DisplayVersion: info.LatestVersion, TerminalURL: info.DownloadURL, TerminalSHA256: info.ArchiveSHA256, FeedURL: pickStr(ok, pre+"/releases/download/"+strings.SplitN(rest, "/", 2)[0], ""), DataDir: dd}, replaced)
		}
		return s.createPolystrataSetupWithRetry(PolystrataSetupRequest{EngineOnly: true, DisplayVersion: info.LatestVersion, Source: info.DownloadURL, PrebuiltSource: info.PrebuiltURL, PrebuiltSHA256: info.PrebuiltSHA256, DataDir: dd, Backend: backend}, sanitizeEngineUpdateOutName("polystrata", info.LatestVersion), replaced, nil, nil)
	case EngineUpdateActionVenv:
		if comp := pickStr(slices.Contains(info.MissingComponents, "mlx-vlm"), "mlx-vlm", pickStr(slices.Contains(info.MissingComponents, "tiktoken"), "tiktoken", "")); info.Family == "mlx-lm" && engineUpdateAtLatest(info) && comp != "" {
			return s.repairLocalMLXComponent(name, comp)
		} else if !hasEntry {
			return DownloadTask{}, Err("not_found")
		}
		spec, _ := engine.UpdateSpecOf(info.Family)
		if venvPy, pkg := venvPythonPath(entry), spec.VenvPackage; !isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) && venvPy != "" && (pkg != "" || len(info.WheelURLs) > 0) {
			return s.startVenvEngineUpgrade(name, entry, info, venvPy, pkg, pickStr(info.InstalledVersion != "" && info.LatestVersion != "", fmt.Sprintf("%s · %s -> %s", title, info.InstalledVersion, info.LatestVersion), fmt.Sprintf("%s · %s", title, info.LatestVersion)))
		}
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
	vp, pub, isVLM := venvPythonPath(entry), entry.publicEngine(), component == "mlx-vlm"
	if version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path) != "mlx-lm" || isReadOnlyEnginePath(entry.rawPath, entry.path, s.paths) || vp == "" {
		return DownloadTask{}, engineUpdateManualRequiredErr()
	} else if (isVLM && engines.MLXVLMVersionSatisfied(DetectLocalEngineMLXVLMVersion(pub))) || (!isVLM && engines.HasVenvPackage(cmp.Or(venvRootFromEntry(entry), engines.VenvRootFromExecutable(entry.installation), engines.VenvRootFromExecutable(vp)), "tiktoken")) {
		return DownloadTask{}, errWithMsg("engine_up_to_date", l10n.TR("core.engine_update.err.up_to_date"))
	}
	ver := cmp.Or(readVenvPackageVersion(entry, "mlx-lm"), strings.TrimSpace(pub.Version), provisioning.MLXLMVersion)
	return s.startVenvEngineUpgrade(name, entry, EngineUpdateInfo{Engine: name, Family: "mlx-lm", InstalledVersion: ver, LatestVersion: ver, Action: EngineUpdateActionVenv, ReleaseURL: pickStr(isVLM, "https://pypi.org/project/mlx-vlm/"+provisioning.MLXVLMVersion+"/", "https://pypi.org/project/tiktoken/"), Packages: pick(isVLM, provisioning.MLXVLMRepairPackages(), provisioning.ManagedVenvInstallPackages("mlx-lm")), WheelURLs: pick(isVLM, provisioning.MLXVLMRepairWheelURLs(), []string(nil))}, vp, "mlx-lm", pickStr(isVLM, "mlx-lm · mlx-vlm "+provisioning.MLXVLMVersion, "mlx-lm · tiktoken"))
}
func (s *Service) RepairMLXVLM(n string) (DownloadTask, *ApiError) {
	return s.repairLocalMLXComponent(n, "mlx-vlm")
}
func (s *Service) RepairMLXTiktoken(n string) (DownloadTask, *ApiError) {
	return s.repairLocalMLXComponent(n, "tiktoken")
}
func (s *Service) startVenvEngineUpgrade(engineName string, entry registryEntry, info EngineUpdateInfo, venvPython, pkg, displayName string) (DownloadTask, *ApiError) {
	s.refreshLocalOwnerAndLock()
	defer s.mu.Unlock()
	if err := s.admitDownloadLocked(); err != nil {
		return DownloadTask{}, err
	} else if s.isEngineActiveLocked(engineName, entry) {
		return DownloadTask{}, errWithMsg("engine_in_use", l10n.TR("core.engine_update.err.engine_in_use"))
	}
	for _, ex := range s.downloads {
		if ex.Task.Kind == "engine_update" && ex.Task.State == "downloading" && ex.Task.OutName == engineName {
			return clone(ex.Task), nil
		}
	}
	ctx, cancel := context.WithCancel(s.ctx)
	d := &downloadEntry{Task: DownloadTask{Kind: "engine_update", DisplayName: displayName, TaskId: uuid(), State: "downloading", Stage: "preparing_uv", SourceUrl: info.ReleaseURL, OutName: engineName, OutDir: venvRootFromEntry(entry), Step: ptr(1), StepTotal: ptr(len(VenvEngineUpdateStages)), StartedAt: now()}, cancel: cancel}
	snap := s.registerDownloadLocked(d)
	s.postSetupWG.Add(1)
	go s.runVenvEngineUpgrade(ctx, d, entry, info, venvPython, pkg)
	return snap, nil
}
func (s *Service) runVenvEngineUpgrade(ctx context.Context, d *downloadEntry, entry registryEntry, info EngineUpdateInfo, venvPython, pkg string) {
	defer s.postSetupWG.Done()
	defer d.cancel()
	ctx = withInstallDownloadSource(sysproxy.WithInstallProxy(ctx, s.downloadProxy()), s.DownloadSource())
	hasMock, specs, execErr, out := s.engineUpdater != nil && s.engineUpdater.opts.ExecUpgrade != nil, append(slices.Clone(info.WheelURLs), info.Packages...), error(nil), CommandOutput{}
	if t := strings.TrimPrefix(strings.TrimSpace(info.LatestVersion), "v"); len(specs) == 0 {
		_, ok := version.ParseSemverVersion(t)
		specs = provisioning.ManagedVenvUpgradePackages(pkg, pickStr(ok, t, ""))
	}
	if !hasMock {
		if staged, cleanup, wheelErr := s.stageManagedInstallWheels(ctx, specs); wheelErr != nil {
			execErr = wheelErr
		} else {
			if cleanup != nil {
				defer cleanup()
			}
			specs = staged
		}
	}
	if execErr == nil && ctx.Err() == nil {
		uvPath := ""
		if hasMock {
			uvPath = FindUV(s.toolsDir())
		} else {
			uvPath, _, _ = s.resolveUVForSetup(ctx, true, venvPython)
		}
		if ctx.Err() == nil {
			s.setManagedEngineStage(d, "installing_packages", 2)
			if !s.beginExec() {
				out, execErr = CommandOutput{ExitCode: inferyard.ExitCancelled}, context.Canceled
			} else {
				cmdName, args, lctx := pickStr(uvPath != "", uvPath, venvPython), pick(uvPath != "", append([]string{"pip", "install", "--python", venvPython, "--upgrade"}, specs...), append([]string{"-m", "pip", "install", "--upgrade"}, specs...)), withInstallLineSink(ctx, s.managedInstallerSink(d))
				if hasMock {
					out, execErr = s.engineUpdater.opts.ExecUpgrade(lctx, cmdName, args...)
				} else if raw, err := installCommandOutput(lctx, cmdName, args...); err == nil {
					out = CommandOutput{Stdout: raw}
				} else if ee, ok := err.(*exec.ExitError); ok {
					out = CommandOutput{Stderr: raw, ExitCode: ee.ExitCode()}
				} else {
					out, execErr = CommandOutput{Stderr: raw, ExitCode: 1}, err
				}
				s.execWG.Done()
			}
		}
	}
	cancelled := ctx.Err() != nil || out.ExitCode == inferyard.ExitCancelled
	failed := !cancelled && (execErr != nil || out.ExitCode != 0)
	if !cancelled && !failed && !s.sealDownloadCommit(ctx, d) {
		cancelled = true
	} else if !cancelled && !failed {
		s.setManagedEngineStage(d, "verifying_installation", 3)
		if entry.installation != "" {
			if receipt, ok := readManagedEngineReceipt(filepath.Dir(entry.installation)); ok && receipt.InstallMode == managedEngineVenvInstallMode {
				receipt.Version = cmp.Or(readVenvPackageVersion(entry, info.Family), strings.TrimSpace(info.LatestVersion), receipt.Version)
				_ = writeManagedEngineReceipt(filepath.Dir(entry.installation), receipt)
			}
		}
		s.engineUpdater.clearBinaryVersion(resolveEngineExecutablePath(entry))
		s.InvalidateEngineChecks()
		s.refreshAfterEngineChange(false)
	}
	s.mu.Lock()
	state, apiErr := "done", (*ApiError)(nil)
	if !d.commitSealed && (cancelled || ctx.Err() != nil) {
		state = "cancelled"
	} else if !d.commitSealed && failed {
		tail, det := summarizeLogTail(cmp.Or(strings.TrimSpace(string(out.Stderr)), string(out.Stdout)), 8), ""
		if execErr != nil {
			det = sanitizeErrorDetail(execErr.Error())
		}
		state, apiErr = "failed", &ApiError{Code: "engine_upgrade_failed", Message: l10n.TR("core.engine_update.err.upgrade_failed"), Details: pick(tail != "", map[string]any{"log_tail": tail}, pick(det != "", map[string]any{"detail": det}, map[string]any(nil)))}
	} else {
		d.Task.Percent = ptr(100.0)
	}
	doneOK := s.finishDownloadTaskLocked(d, state, apiErr)
	s.mu.Unlock()
	if doneOK {
		s.publishEngineUpdatesEvent(false)
	}
}
func (s *Service) cleanupReplacedManagedBinaryEngine(replaced *replacedEngineTarget, newOutDir string) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || !isNonSymlinkDir(replaced.dir) {
		return
	}
	u := s.userSettings()
	ws := workspaceEnginesRoot(u, s.paths)
	canonWS, e1 := canonical(ws)
	canonOld, e2 := canonical(replaced.dir)
	canonNew, e3 := canonical(newOutDir)
	if _, ok := strictlyInsideAnyRoot(canonOld, []string{canonWS}); ws == "" || cmp.Or(e1, e2, e3) != nil || !ok || overlapsResultsRoot(canonOld, derivedResultsRoot(u, s.paths)) || touchesSameOrWithin(canonOld, canonNew) || withinCanonicalDir(canonNew, canonOld) || verifyAssetTreeSafe(canonOld, true) != nil {
		return
	}
	s.refreshLocalOwnerAndLock()
	if s.isEngineActiveLocked(replaced.name, replaced.entry) || s.isEngineDirInUseLocked(canonOld) {
		s.mu.Unlock()
		return
	}
	s.deletingAssets++
	s.mu.Unlock()
	rmErr := os.RemoveAll(canonOld)
	s.mu.Lock()
	if rmErr == nil {
		s.pruneAssetSnapshotLocked("engine", canonOld)
	}
	s.deletingAssets--
	s.mu.Unlock()
	if rmErr == nil {
		s.pruneDefaultEnginePath(canonOld)
		s.engineUpdater.clearBinaryVersion(replaced.exePath)
		s.pruneEngineCheckPaths(func(p string) bool { return touchesSameOrWithin(canonOld, p) })
	}
}
func (s *Service) cleanupReplacedManagedInstallEngine(replaced *replacedEngineTarget, newInstPath string) {
	if replaced == nil || strings.TrimSpace(replaced.dir) == "" || strings.TrimSpace(newInstPath) == "" {
		return
	}
	if canonNew, err := canonical(newInstPath); err == nil && !touchesSameOrWithin(replaced.dir, filepath.Dir(canonNew)) && !withinCanonicalDir(filepath.Dir(canonNew), replaced.dir) {
		eng := replaced.entry.publicEngine()
		if scope, resolve, isPoly, ok := managedDirEngineSpec(eng); ok {
			_, _ = s.uninstallManagedDirEngine(eng, entryRawOrPath(replaced.entry), "", "", scope, resolve, isPoly, replaced)
		}
		s.engineUpdater.clearBinaryVersion(replaced.exePath)
	}
}
