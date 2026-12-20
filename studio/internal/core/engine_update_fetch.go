package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/l10n"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const engineUpdateKVKey = "engine_update_cache.v1"

func (m *engineUpdateManager) cachePath() string {
	if strings.TrimSpace(m.opts.CachePath) != "" {
		return m.opts.CachePath
	}
	if m.service != nil && m.service.settingsPath != "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil || filepath.Clean(m.service.settingsPath) != filepath.Clean(filepath.Join(cfgDir, "InferYard Studio", "settings.json")) {
			return filepath.Join(filepath.Dir(m.service.settingsPath), engineUpdateCacheFileName)
		}
	}
	if cacheDir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(cacheDir, "InferYard Studio", engineUpdateCacheFileName)
	}
	return ""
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
	legacyPath := m.cachePath()
	m.mu.Unlock()

	var raw []byte
	if explicitPath != "" {
		raw, _ = os.ReadFile(explicitPath)
	} else if m.service != nil {
		if val, ok := m.service.getStudioKV(engineUpdateKVKey); ok && val != "" {
			raw = []byte(val)
		} else if legacyPath != "" {
			if legacyRaw, err := os.ReadFile(legacyPath); err == nil && len(legacyRaw) > 0 {
				raw = legacyRaw
				m.service.setStudioKV(engineUpdateKVKey, string(legacyRaw), "")
			}
		}
	} else if legacyPath != "" {
		raw, _ = os.ReadFile(legacyPath)
	}
	var doc engineUpdateDiskCache
	valid := len(raw) > 0 && json.Unmarshal(raw, &doc) == nil && doc.Version == 1 && len(doc.Entries) > 0
	m.mu.Lock()
	defer m.mu.Unlock()
	if valid {
		for k, entry := range doc.Entries {
			if strings.TrimSpace(entry.Version) == "" {
				continue
			}
			if existing, ok := m.remote[k]; !ok || entry.FetchedAt.After(existing.FetchedAt) {
				m.remote[k] = entry
				m.remoteVersion.Add(1)
			}
		}
	}
	m.cacheLoaded = true
}

func (m *engineUpdateManager) saveCacheLocked() {
	doc := engineUpdateDiskCache{Version: 1, Entries: make(map[string]remoteEngineRelease, len(m.remote))}
	for k, v := range m.remote {
		doc.Entries[k] = v
	}
	if explicitPath := strings.TrimSpace(m.opts.CachePath); explicitPath != "" {
		if data, err := json.MarshalIndent(doc, "", "  "); err == nil {
			_ = writeFileAtomicPath(explicitPath, data, 0o700, 0o600)
		}
		return
	}
	if m.service != nil {
		if data, err := json.Marshal(doc); err == nil && m.service.setStudioKV(engineUpdateKVKey, string(data), "") {
			return
		}
	}
	path := m.cachePath()
	if path == "" {
		return
	}
	if data, err := json.MarshalIndent(doc, "", "  "); err == nil {
		_ = writeFileAtomicPath(path, data, 0o700, 0o600)
	}
}

func (m *engineUpdateManager) httpClient() (*http.Client, *ApiError) {
	if m.opts.HTTPClient != nil {
		return m.opts.HTTPClient, nil
	}
	client, err := newProxyHTTPClient(m.service.downloadProxy(), defaultEngineUpdateHTTPTimeout)
	if err != nil {
		return nil, &ApiError{Code: "invalid_proxy", Message: l10n.TR("core.update.err.invalid_proxy")}
	}
	return client, nil
}

func (m *engineUpdateManager) isDefaultGitHubAPI() bool {
	base := strings.TrimRight(strings.TrimSpace(m.opts.GitHubAPIBase), "/")
	return base == "" || strings.EqualFold(base, defaultGitHubAPIBase)
}

func isGitHubRateLimitStatus(status int) bool {
	return status == http.StatusForbidden || status == http.StatusTooManyRequests
}

func isReleaseArchiveName(lower string) bool {
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip")
}

func hasArchiveReleaseAsset(assets []remoteReleaseAsset) bool {
	for _, a := range assets {
		if isReleaseArchiveName(strings.ToLower(a.Name)) {
			return true
		}
	}
	return false
}

func doGitHubHEAD(ctx context.Context, baseClient *http.Client, rawURL string, checkRedirect func(*http.Request, []*http.Request) error) (*http.Response, error) {
	c := *baseClient
	c.CheckRedirect = checkRedirect
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "InferYard-Studio/"+Version)
	return c.Do(req)
}

func (m *engineUpdateManager) resolveGitHubLatestTagViaWeb(ctx context.Context, baseClient *http.Client, repo string) (string, string, error) {
	var resolvedTag, resolvedHTML string
	errTagFound := errors.New("tag_found")
	resp, err := doGitHubHEAD(ctx, baseClient, "https://github.com/"+repo+"/releases/latest", func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !strings.EqualFold(req.URL.Scheme, "https") || !strings.EqualFold(req.URL.Hostname(), "github.com") {
			return errors.New("unexpected redirect URL")
		}
		const marker = "/releases/tag/"
		if idx := strings.Index(req.URL.Path, marker); idx >= 0 {
			if tag := strings.Trim(req.URL.Path[idx+len(marker):], "/"); tag != "" && !strings.Contains(tag, "/") {
				resolvedTag, resolvedHTML = tag, "https://github.com/"+repo+"/releases/tag/"+url.PathEscape(tag)
				return errTagFound
			}
		}
		return nil
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if resolvedTag != "" {
		return resolvedTag, resolvedHTML, nil
	}
	if err != nil && !errors.Is(err, errTagFound) {
		return "", "", err
	}
	return "", "", fmt.Errorf("github latest tag redirect unavailable for %s", repo)
}

func probeGitHubReleaseAssetHEAD(ctx context.Context, baseClient *http.Client, assetURL string) (int64, bool) {
	resp, err := doGitHubHEAD(ctx, baseClient, assetURL, func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		host := strings.ToLower(req.URL.Hostname())
		if strings.EqualFold(req.URL.Scheme, "https") && (host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com")) {
			return nil
		}
		return errors.New("disallowed redirect URL")
	})
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, false
	}
	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	return size, true
}

type githubReleaseTarget struct {
	key      string
	family   string
	dist     string
	repo     string
	platform string
	pyMinor  string
}

func llamaGitHubAssetNames(tag, platform string) []string {
	switch platform {
	case "darwin/arm64":
		return []string{"llama-" + tag + "-bin-macos-arm64.tar.gz"}
	case "darwin/amd64":
		return []string{"llama-" + tag + "-bin-macos-x64.tar.gz"}
	case "windows/amd64":
		return []string{"llama-" + tag + "-bin-win-cpu-x64.zip", "llama-" + tag + "-bin-win-cuda-12.4-x64.zip"}
	case "linux/amd64":
		return []string{"llama-" + tag + "-bin-ubuntu-x64.tar.gz", "llama-" + tag + "-bin-ubuntu-x64-cuda.tar.gz"}
	case "linux/arm64":
		return []string{"llama-" + tag + "-bin-ubuntu-arm64.tar.gz"}
	}
	return nil
}

func darwinWheelAssetNames(repo, ver, minorStr string) []string {
	switch repo {
	case "vllm-project/vllm":
		return []string{
			fmt.Sprintf("vllm-%s+cpu-cp3%s-cp3%s-macosx_11_0_arm64.whl", ver, minorStr, minorStr),
			fmt.Sprintf("vllm-%s+cpu-cp38-abi3-macosx_11_0_arm64.whl", ver),
		}
	case "vllm-project/vllm-metal":
		return []string{
			fmt.Sprintf("vllm_metal-%s-cp3%s-cp3%s-macosx_15_0_arm64.whl", ver, minorStr, minorStr),
			fmt.Sprintf("vllm_metal-%s-cp38-abi3-macosx_15_0_arm64.whl", ver),
		}
	case omlxGitHubRepo:
		return []string{fmt.Sprintf("omlx-%s-cp3%s-cp3%s-macosx_15_0_universal2.whl", ver, minorStr, minorStr)}
	}
	return nil
}

func candidateGitHubAssetNames(repo, tag, platform, pyMinor string) []string {
	ver := strings.TrimPrefix(tag, "v")
	minorStr, _ := version.DefaultPyMinor(pyMinor)
	switch repo {
	case "PrismML-Eng/llama.cpp", "ggml-org/llama.cpp":
		return llamaGitHubAssetNames(tag, platform)
	case "vllm-project/vllm", "vllm-project/vllm-metal", omlxGitHubRepo:
		if platform == "darwin/arm64" {
			return darwinWheelAssetNames(repo, ver, minorStr)
		}
	}
	return nil
}

func (m *engineUpdateManager) fallbackGitHubReleaseViaWeb(ctx context.Context, client *http.Client, target githubReleaseTarget) (remoteEngineRelease, error) {
	tag, htmlURL, err := m.resolveGitHubLatestTagViaWeb(ctx, client, target.repo)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	minorStr, _ := version.DefaultPyMinor(target.pyMinor)
	platform := cmp.Or(strings.TrimSpace(target.platform), strings.TrimSpace(m.opts.Platform), CurrentPlatform())
	var assets []remoteReleaseAsset
	for _, name := range candidateGitHubAssetNames(target.repo, tag, platform, minorStr) {
		dlURL := "https://github.com/" + target.repo + "/releases/download/" + url.PathEscape(tag) + "/" + (&url.URL{Path: name}).EscapedPath()
		if size, ok := probeGitHubReleaseAssetHEAD(ctx, client, dlURL); ok {
			assets = append(assets, remoteReleaseAsset{Name: name, URL: dlURL, Bytes: size})
			if strings.HasPrefix(target.repo, "vllm-project/") || target.repo == omlxGitHubRepo {
				break
			}
		}
	}
	return remoteEngineRelease{Key: target.key, Family: target.family, Distribution: target.dist, Version: tag, ReleaseURL: htmlURL, Assets: assets}, nil
}

func (m *engineUpdateManager) resolveTargetPlatform(raw string) string {
	return cmp.Or(strings.TrimSpace(raw), strings.TrimSpace(m.opts.Platform), CurrentPlatform())
}

func (m *engineUpdateManager) fetchPolystrataRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	rel, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: target.key, family: target.family, dist: "simplexai-labs", repo: "simplexai-labs/PolyStrata", platform: target.platform, pyMinor: target.pyMinor,
	}, true)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	if tag := strings.TrimSpace(rel.Version); tag != "" && !strings.ContainsAny(tag, "/\\ \t\r\n?#") && tag != "." && tag != ".." {
		rel.DownloadURL = "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz"
	}
	return rel, nil
}

func (m *engineUpdateManager) fetchUpstreamRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	switch target.family {
	case "llama-cpp":
		repo, dist := "ggml-org/llama.cpp", "ggml-org"
		if strings.EqualFold(target.distribution, "PrismML") {
			repo, dist = "PrismML-Eng/llama.cpp", "PrismML"
		}
		return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
			key: target.key, family: target.family, dist: dist, repo: repo, platform: target.platform, pyMinor: target.pyMinor,
		}, false)
	case "strata":
		return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
			key: target.key, family: target.family, dist: "Niko1221", repo: "Niko1221/Strata", platform: target.platform, pyMinor: target.pyMinor,
		}, true)
	case "polystrata":
		return m.fetchPolystrataRelease(ctx, client, target)
	case "vllm":
		if m.resolveTargetPlatform(target.platform) == "darwin/arm64" {
			return m.fetchDarwinVLLMRelease(ctx, client, target.key, target.pyMinor)
		}
		return m.fetchPyPIRelease(ctx, client, target.key, target.family, venvPackageInstallName(target.family))
	case "mlx-lm":
		return m.fetchPyPIRelease(ctx, client, target.key, target.family, venvPackageInstallName(target.family))
	case "omlx":
		if m.resolveTargetPlatform(target.platform) == "darwin/arm64" {
			return m.fetchDarwinOMLXRelease(ctx, client, target.key, target.pyMinor)
		}
		return remoteEngineRelease{}, fmt.Errorf("unsupported platform for omlx: %s", target.platform)
	default:
		return remoteEngineRelease{}, fmt.Errorf("unsupported engine family: %s", target.family)
	}
}

func (m *engineUpdateManager) fallbackLlamaArchiveRelease(ctx context.Context, client *http.Client, listURL string, target githubReleaseTarget, rel remoteEngineRelease) remoteEngineRelease {
	if target.family != "llama-cpp" || hasArchiveReleaseAsset(rel.Assets) {
		return rel
	}
	alt, err := m.getFirstNonDraftGitHubRelease(ctx, client, listURL, true)
	if err != nil {
		return rel
	}
	altRel := m.releaseFromGitHubPayload(target.key, target.family, target.dist, alt)
	if altRel.Version != "" && hasArchiveReleaseAsset(altRel.Assets) {
		return altRel
	}
	return rel
}

func (m *engineUpdateManager) fetchGitHubRelease(ctx context.Context, client *http.Client, target githubReleaseTarget, allowPrereleaseFallback bool) (remoteEngineRelease, error) {
	base := strings.TrimRight(m.opts.GitHubAPIBase, "/")
	listURL := base + "/repos/" + target.repo + "/releases?per_page=5"
	payload, status, err := m.getGitHubReleasePayload(ctx, client, base+"/repos/"+target.repo+"/releases/latest")
	if err != nil && status == http.StatusNotFound && allowPrereleaseFallback {
		payload, err = m.getFirstNonDraftGitHubRelease(ctx, client, listURL, false)
	}
	if err != nil && isGitHubRateLimitStatus(status) && m.isDefaultGitHubAPI() {
		return m.fallbackGitHubReleaseViaWeb(ctx, client, target)
	}
	if err != nil {
		return remoteEngineRelease{}, err
	}
	rel := m.releaseFromGitHubPayload(target.key, target.family, target.dist, payload)
	rel = m.fallbackLlamaArchiveRelease(ctx, client, listURL, target, rel)
	if rel.Version == "" {
		return remoteEngineRelease{}, fmt.Errorf("empty tag_name for %s", target.repo)
	}
	return rel, nil
}

func (m *engineUpdateManager) getGitHubReleasePayload(ctx context.Context, client *http.Client, rawURL string) (githubReleasePayload, int, error) {
	var payload githubReleasePayload
	status, err := httpGetJSON(ctx, client, rawURL, "application/vnd.github+json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, &payload)
	if err != nil {
		return githubReleasePayload{}, status, err
	}
	if payload.Draft {
		return githubReleasePayload{}, status, fmt.Errorf("draft release")
	}
	return payload, status, nil
}

func (m *engineUpdateManager) getFirstNonDraftGitHubRelease(ctx context.Context, client *http.Client, rawURL string, requireArchiveAsset bool) (githubReleasePayload, error) {
	var releases []githubReleasePayload
	if _, err := httpGetJSON(ctx, client, rawURL, "application/vnd.github+json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, &releases); err != nil {
		return githubReleasePayload{}, err
	}
	for _, rel := range releases {
		if rel.Draft || strings.TrimSpace(rel.TagName) == "" {
			continue
		}
		if requireArchiveAsset {
			hasArchive := false
			for _, a := range rel.Assets {
				if isEngineArchive(strings.ToLower(strings.TrimSpace(a.Name))) {
					hasArchive = true
					break
				}
			}
			if !hasArchive {
				continue
			}
		}
		return rel, nil
	}
	return githubReleasePayload{}, fmt.Errorf("no usable release")
}

func (m *engineUpdateManager) fetchPyPIRelease(ctx context.Context, client *http.Client, key, family, pkg string) (remoteEngineRelease, error) {
	rawURL := strings.TrimRight(m.opts.PyPIAPIBase, "/") + "/pypi/" + pkg + "/json"
	var doc struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if _, err := httpGetJSON(ctx, client, rawURL, "application/json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, &doc); err != nil {
		return remoteEngineRelease{}, err
	}
	ver := strings.TrimSpace(doc.Info.Version)
	if ver == "" {
		return remoteEngineRelease{}, fmt.Errorf("empty pypi version for %s", pkg)
	}
	return remoteEngineRelease{
		Key: key, Family: family, Distribution: "PyPI", Version: ver,
		ReleaseURL: fmt.Sprintf("https://pypi.org/project/%s/%s/", pkg, ver),
	}, nil
}

func containsAnySub(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func matchLlamaReleaseAsset(assets []remoteReleaseAsset, platform string, wantCUDA bool) (remoteReleaseAsset, bool) {
	var candidates []remoteReleaseAsset
	for _, a := range assets {
		lower := strings.ToLower(a.Name)
		if isReleaseArchiveName(lower) && !containsAnySub(lower, "cudart", "xcframework", "source") {
			candidates = append(candidates, a)
		}
	}
	isTar := func(name string) bool {
		l := strings.ToLower(name)
		return strings.HasSuffix(l, ".tar.gz") || strings.HasSuffix(l, ".tgz")
	}
	pick := func(matchers ...func(string) bool) (remoteReleaseAsset, bool) {
		for _, fn := range matchers {
			var matched []remoteReleaseAsset
			for _, a := range candidates {
				if fn(strings.ToLower(a.Name)) {
					matched = append(matched, a)
				}
			}
			if len(matched) > 0 {
				sort.SliceStable(matched, func(i, j int) bool { return isTar(matched[i].Name) && !isTar(matched[j].Name) })
				return matched[0], true
			}
		}
		return remoteReleaseAsset{}, false
	}
	has := func(sub string) func(string) bool { return func(n string) bool { return strings.Contains(n, sub) } }
	isLinuxX64 := func(n string) bool { return containsAnySub(n, "ubuntu-x64", "linux-x64") }

	switch platform {
	case "darwin/arm64":
		return pick(func(n string) bool { return strings.Contains(n, "macos-arm64") && !strings.Contains(n, "kleidiai") }, has("macos-arm64"))
	case "darwin/amd64":
		return pick(func(n string) bool { return containsAnySub(n, "macos-x64", "macos-amd64") })
	case "windows/amd64":
		if wantCUDA {
			return pick(
				func(n string) bool { return strings.Contains(n, "win-cuda-12.4") && strings.Contains(n, "x64") },
				func(n string) bool { return strings.Contains(n, "win-cuda-12") && strings.Contains(n, "x64") },
				func(n string) bool { return strings.Contains(n, "win-cuda") && strings.Contains(n, "x64") },
			)
		}
		return pick(has("win-cpu-x64"), has("win-avx2-x64"), has("win-vulkan-x64"))
	case "linux/amd64":
		if wantCUDA {
			return pick(
				func(n string) bool { return isLinuxX64(n) && strings.Contains(n, "cuda-12.4") },
				func(n string) bool { return isLinuxX64(n) && strings.Contains(n, "cuda-12") },
				func(n string) bool { return isLinuxX64(n) && strings.Contains(n, "cuda") },
			)
		}
		return pick(
			func(n string) bool { return isLinuxX64(n) && !containsAnySub(n, "rocm", "sycl", "vulkan", "cuda") },
			func(n string) bool { return isLinuxX64(n) && !containsAnySub(n, "cuda", "rocm", "sycl") },
		)
	case "linux/arm64":
		return pick(func(n string) bool { return containsAnySub(n, "ubuntu-arm64", "linux-arm64") })
	default:
		return remoteReleaseAsset{}, false
	}
}
