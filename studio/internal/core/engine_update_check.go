package core

import (
	"cmp"
	"context"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	EngineUpdateCheckIdle     = "idle"
	EngineUpdateCheckChecking = "checking"
	EngineUpdateCheckReady    = "ready"
	EngineUpdateCheckError    = "error"

	defaultEngineUpdateStartupDelay = 3 * time.Second
	defaultEngineUpdateCacheTTL     = 6 * time.Hour
	defaultEngineUpdateHTTPTimeout  = 15 * time.Second
	defaultGitHubAPIBase            = "https://api.github.com"
	defaultPyPIAPIBase              = "https://pypi.org"
	engineUpdateCacheFileName       = "engine-update-cache.v1.json"
	maxEngineUpdateResponseBytes    = 4 << 20
)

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

type engineUpdateDiskCache struct {
	Version int                            `json:"version"`
	Entries map[string]remoteEngineRelease `json:"entries"`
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
	binaryVersions map[string]binaryVersionCacheEntry
}

func newEngineUpdateManager(s *Service, opts EngineUpdateOptions) *engineUpdateManager {
	opts.GitHubAPIBase = cmp.Or(strings.TrimSpace(opts.GitHubAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_GITHUB_API")), defaultGitHubAPIBase)
	opts.PyPIAPIBase = cmp.Or(strings.TrimSpace(opts.PyPIAPIBase), strings.TrimSpace(os.Getenv("INFERYARD_ENGINE_UPDATE_PYPI_API")), defaultPyPIAPIBase)
	for _, base := range []string{opts.GitHubAPIBase, opts.PyPIAPIBase} {
		if strings.HasPrefix(base, "http://127.0.0.1:") || strings.HasPrefix(base, "http://localhost:") {
			opts.AllowInsecureHTTP = true
		}
	}
	if opts.StartupDelay <= 0 {
		opts.StartupDelay = defaultEngineUpdateStartupDelay
	}
	if opts.CacheTTL <= 0 {
		opts.CacheTTL = defaultEngineUpdateCacheTTL
	}
	opts.Platform = cmp.Or(strings.TrimSpace(opts.Platform), CurrentPlatform())
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &engineUpdateManager{
		service:        s,
		opts:           opts,
		state:          EngineUpdateCheckIdle,
		remote:         map[string]remoteEngineRelease{},
		binaryVersions: map[string]binaryVersionCacheEntry{},
	}
}

func (m *engineUpdateManager) remoteSnapshot() map[string]remoteEngineRelease {
	m.loadCacheOnce()
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]remoteEngineRelease, len(m.remote))
	for k, v := range m.remote {
		out[k] = v
	}
	return out
}

func (m *engineUpdateManager) clearBinaryVersion(binPath string) {
	if strings.TrimSpace(binPath) == "" {
		return
	}
	m.mu.Lock()
	delete(m.binaryVersions, filepath.Clean(binPath))
	m.mu.Unlock()
}

func (s *Service) StartBackgroundEngineUpdateCheck() {
	if s == nil || s.engineUpdater == nil || s.engineUpdater.opts.DisableBackgroundCheck {
		return
	}
	s.engineUpdater.startupOnce.Do(func() {
		go func() {
			if sleepContext(s.ctx, s.engineUpdater.opts.StartupDelay) {
				_, _ = s.checkEngineUpdatesInternal(s.ctx, false)
			}
		}()
	})
}

func (s *Service) CheckEngineUpdates(ctx context.Context) (EngineUpdatesStatus, *ApiError) {
	if ctx == nil {
		ctx = s.ctx
	}
	return s.checkEngineUpdatesInternal(ctx, true)
}

func (s *Service) EngineUpdateStatus() EngineUpdatesStatus {
	updates := s.EngineUpdates()
	st := EngineUpdatesStatus{State: EngineUpdateCheckIdle, UpdatableCount: countUpdatableEngineTargets(updates), Updates: updates}
	if s == nil || s.engineUpdater == nil {
		return st
	}
	m := s.engineUpdater
	m.loadCacheOnce()
	m.mu.Lock()
	st.State, st.CheckedAt, st.Error = m.state, m.checkedAt, m.lastErr
	m.mu.Unlock()
	return st
}

func (s *Service) publishEngineUpdatesEvent(manual bool) {
	s.Bus.Publish("engine.updates", map[string]any{"status": s.EngineUpdateStatus(), "manual": manual})
}

type engineCheckUpstreamTarget struct {
	key, family, distribution, platform, pyMinor string
}

func addEngineUpstreamTarget(seen map[string]engineCheckUpstreamTarget, family, dist, platform, pyMinor string) {
	switch family {
	case "llama-cpp":
		dist = cmp.Or(dist, "ggml-org")
		key := "llama-cpp:" + dist
		seen[key] = engineCheckUpstreamTarget{key: key, family: family, distribution: dist, platform: platform}
	case "polystrata":
		seen["polystrata"] = engineCheckUpstreamTarget{key: "polystrata", family: "polystrata", distribution: "simplexai-labs", platform: platform}
	case "strata":
		seen["strata"] = engineCheckUpstreamTarget{key: "strata", family: "strata", distribution: "Niko1221", platform: platform}
	case "mlx-lm":
		seen["mlx-lm"] = engineCheckUpstreamTarget{key: "mlx-lm", family: "mlx-lm", distribution: "PyPI", platform: platform}
	case "omlx":
		if key := version.OMLXCacheKey(platform, pyMinor); key != "" {
			seen[key] = engineCheckUpstreamTarget{key: key, family: "omlx", distribution: "GitHub", platform: platform, pyMinor: pyMinor}
		}
	case "vllm":
		key := version.VLLMCacheKey(platform, pyMinor)
		seen[key] = engineCheckUpstreamTarget{key: key, family: "vllm", distribution: "PyPI", platform: platform, pyMinor: pyMinor}
	case "ninfer":
		seen["ninfer"] = engineCheckUpstreamTarget{key: "ninfer", family: "ninfer", distribution: "KVMem", platform: platform}
	}
}

func (m *engineUpdateManager) fetchAndMergeTargets(ctx context.Context, targets []engineCheckUpstreamTarget, nowTime time.Time) (int, error, *ApiError) {
	client, apiErr := m.httpClient()
	if apiErr != nil {
		return 0, nil, apiErr
	}
	type fetchResult struct {
		target  engineCheckUpstreamTarget
		release remoteEngineRelease
		err     error
	}
	results := make([]fetchResult, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			rel, err := m.fetchUpstreamRelease(ctx, client, target)
			results[i] = fetchResult{target: target, release: rel, err: err}
		})
	}
	wg.Wait()

	succeeded := 0
	var firstErr error
	m.mu.Lock()
	for _, res := range results {
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
			}
			continue
		}
		if strings.TrimSpace(res.release.Version) != "" {
			res.release.FetchedAt = nowTime
			prev, hasPrev := m.remote[res.target.key]
			m.remote[res.target.key] = mergeRemoteEngineRelease(prev, hasPrev, res.release)
			m.remoteVersion.Add(1)
			succeeded++
		}
	}
	if succeeded > 0 {
		m.saveCacheLocked()
	}
	m.mu.Unlock()
	return succeeded, firstErr, nil
}

type upstreamTargetCollector struct {
	seen          map[string]engineCheckUpstreamTarget
	checks        EngineCheckOverview
	platform      string
	probeBinaries bool
	defaultMinors map[string]string
}

func (s *Service) collectUpstreamTargetFromEntry(ctx context.Context, col *upstreamTargetCollector, entry registryEntry) {
	fam := version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path)
	if fam == "" {
		return
	}
	verifiedRelease, installed, dist := "", "", ""
	if elig := col.checks.Engines[entry.engine.Name]; elig.State == EngineCheckEligible {
		verifiedRelease = elig.Release
	}
	if col.probeBinaries {
		installed = s.extractInstalledVersion(ctx, entry, fam, true)
	}
	if fam == "llama-cpp" {
		dist = detectLlamaDistribution(entry, installed, verifiedRelease)
	}
	pyMinor := ""
	if fam == "omlx" || fam == "vllm" {
		pyMinor = cmp.Or(venvPythonMinorFromEntry(entry), col.defaultMinors[fam])
	}
	addEngineUpstreamTarget(col.seen, fam, dist, col.platform, pyMinor)
}

func collectUpstreamTargetFromCheck(col *upstreamTargetCollector, name string, elig EngineEligibility) {
	fam := version.NormalizeCatalogFamilyID(elig.Family, name)
	if fam == "" {
		return
	}
	dist := ""
	isPrism := (elig.State == EngineCheckEligible && strings.Contains(strings.ToLower(elig.Release), "prism")) ||
		strings.Contains(strings.ToLower(name), "prism")
	if fam == "llama-cpp" && isPrism {
		dist = "PrismML"
	}
	pyMinor := col.defaultMinors[fam]
	addEngineUpstreamTarget(col.seen, fam, dist, col.platform, pyMinor)
}

func (s *Service) collectInstalledUpstreamTargets(ctx context.Context, probeBinaries bool) []engineCheckUpstreamTarget {
	regEngines, checks := s.registryEngines(), s.EngineChecks()
	platform := CurrentPlatform()
	if s != nil && s.engineUpdater != nil && strings.TrimSpace(s.engineUpdater.opts.Platform) != "" {
		platform = s.engineUpdater.opts.Platform
	}
	col := &upstreamTargetCollector{
		seen: map[string]engineCheckUpstreamTarget{}, checks: checks, platform: platform, probeBinaries: probeBinaries,
		defaultMinors: map[string]string{
			"vllm": detectInstalledVenvPythonMinorFromEntries(regEngines, "vllm"),
			"omlx": detectInstalledVenvPythonMinorFromEntries(regEngines, "omlx"),
		},
	}
	for _, entry := range regEngines {
		s.collectUpstreamTargetFromEntry(ctx, col, entry)
	}
	for name, elig := range checks.Engines {
		collectUpstreamTargetFromCheck(col, name, elig)
	}
	return sortedUpstreamTargets(col.seen)
}

func (s *Service) EngineUpdatesCacheVersion() uint64 {
	if s == nil || s.engineUpdater == nil {
		return 0
	}
	return s.engineUpdater.remoteVersion.Load()
}

func sortedUpstreamTargets(seen map[string]engineCheckUpstreamTarget) []engineCheckUpstreamTarget {
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]engineCheckUpstreamTarget, 0, len(keys))
	for _, k := range keys {
		out = append(out, seen[k])
	}
	return out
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

	finishReady := func(at time.Time) (EngineUpdatesStatus, *ApiError) {
		nowStr := at.Format(time.RFC3339)
		m.mu.Lock()
		m.state, m.checkedAt, m.lastErr = EngineUpdateCheckReady, &nowStr, nil
		m.mu.Unlock()
		status := s.EngineUpdateStatus()
		s.publishEngineUpdatesEvent(manual)
		return status, nil
	}
	finishErr := func(apiErr *ApiError) (EngineUpdatesStatus, *ApiError) {
		m.mu.Lock()
		if manual {
			m.state, m.lastErr = EngineUpdateCheckError, apiErr
		} else {
			m.state = EngineUpdateCheckIdle
		}
		m.mu.Unlock()
		status := s.EngineUpdateStatus()
		s.publishEngineUpdatesEvent(manual)
		if manual {
			return status, apiErr
		}
		return status, nil
	}

	targets := s.collectInstalledUpstreamTargets(ctx, true)
	nowTime := m.opts.Now().UTC()
	if len(targets) == 0 {
		return finishReady(nowTime)
	}
	var toFetch []engineCheckUpstreamTarget
	m.mu.Lock()
	for _, target := range targets {
		cached, ok := m.remote[target.key]
		staleDigest := target.family == "polystrata" && ok && !remotePolystrataHasPrebuiltDigest(cached, target.platform)
		if !manual && ok && !staleDigest && nowTime.Sub(cached.FetchedAt) < m.opts.CacheTTL {
			continue
		}
		toFetch = append(toFetch, target)
	}
	m.mu.Unlock()
	if len(toFetch) == 0 {
		return finishReady(nowTime)
	}

	succeeded, firstErr, apiErr := m.fetchAndMergeTargets(ctx, toFetch, nowTime)
	if apiErr != nil {
		return finishErr(apiErr)
	}
	if succeeded == 0 && firstErr != nil {
		return finishErr(&ApiError{Code: "engine_update_check_failed", Message: l10n.TR("core.engine_update.err.check_failed")})
	}
	return finishReady(nowTime)
}
