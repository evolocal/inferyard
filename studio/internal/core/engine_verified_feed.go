package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
	"inferyard/studio/internal/core/version"
)

const (
	verifiedFeedSource           = "verified_feed"
	verifiedFeedCacheKVKey       = "verified_engine_feed.v1"
	verifiedFeedMaxBytes   int64 = 4 << 20
)

type verifiedEngineFeedCacheDoc struct {
	Version   int             `json:"version"`
	FeedURL   string          `json:"feed_url,omitempty"`
	ETag      string          `json:"etag,omitempty"`
	FetchedAt time.Time       `json:"fetched_at"`
	Payload   json.RawMessage `json:"payload"`
}

func isLocalHTTPURL(raw string) bool {
	t := strings.TrimSpace(raw)
	return strings.HasPrefix(t, "http://127.0.0.1:") || strings.HasPrefix(t, "http://localhost:") || strings.HasPrefix(t, "http://[::1]:")
}

func isVerifiedFeedDisabled(raw string) bool {
	return slices.Contains([]string{"off", "disabled", "none"}, strings.ToLower(strings.TrimSpace(raw)))
}

func validateVerifiedFeedURL(raw string, allowInsecureHTTP bool) bool {
	t := strings.TrimSpace(raw)
	u, err := url.Parse(t)
	if t == "" || !isPrintableASCII(t) || err != nil || u.User != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	return (scheme == "https" && host != "") || (allowInsecureHTTP && scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1"))
}

func minInferYardVersionSatisfied(currentVersion, minVersion string) bool {
	req := strings.TrimSpace(minVersion)
	if req == "" {
		return true
	}
	cur := cmp.Or(strings.TrimSpace(currentVersion), embedded.ToolVersion())
	if c, ok := version.CompareEngineVersions(cur, req); ok {
		return c >= 0
	}
	_, reqOK := version.ParseSemverVersion(req)
	return !reqOK
}

func releaseMinInferYardVersion(cat *enginecatalog.VerifiedCatalog, famID, releaseID string) string {
	if cat == nil || strings.TrimSpace(releaseID) == "" {
		return ""
	}
	fam, ok := cat.Family(famID)
	if !ok {
		return ""
	}
	for _, rel := range fam.Releases {
		if rel.ID == releaseID {
			return rel.MinInferYardVersion
		}
	}
	return ""
}

func wheelsCompatibleWithPythonMinor(urls []string, pyMinor string) bool {
	if len(urls) == 0 {
		return false
	}
	minorStr, targetMinor := version.DefaultPyMinor(pyMinor)
	cpDash, cpDot := "cp3"+minorStr+"-", "cp3"+minorStr+"."
	for _, u := range urls {
		lower := strings.ToLower(strings.TrimSpace(u))
		if strings.Contains(lower, "-py3-none-") || strings.Contains(lower, ".py3-none-") || strings.Contains(lower, "-py2.py3-none-") {
			continue
		}
		if !strings.Contains(lower, cpDash) && !strings.Contains(lower, cpDot) && !version.ABI3WheelCompatible(lower, targetMinor) {
			return false
		}
	}
	return true
}

func matchNInferReleaseAsset(assets []remoteReleaseAsset, entry registryEntry) (remoteReleaseAsset, bool) {
	if len(assets) == 0 {
		return remoteReleaseAsset{}, false
	}
	winArchives := make([]remoteReleaseAsset, 0, len(assets))
	for _, a := range assets {
		low := strings.ToLower(strings.TrimSpace(a.Name))
		if strings.HasSuffix(low, ".sha256") || strings.HasSuffix(low, ".txt") || strings.Contains(low, "linux") {
			continue
		}
		if strings.HasSuffix(low, ".7z.001") || strings.HasSuffix(low, ".7z") || strings.HasSuffix(low, ".zip") {
			winArchives = append(winArchives, a)
		}
	}
	if len(winArchives) == 0 {
		return remoteReleaseAsset{}, false
	}
	hay := strings.ToLower(strings.Join([]string{entry.displayName, entry.engine.Name, entry.path, entry.receipt}, " "))
	wantRTX50 := containsAnySub(hay, "rtx50", "rtx 50", "rtx-50", "nvidia-50", "cuda13.4", "sm120", "120a")
	findSub := func(sub string) (remoteReleaseAsset, bool) {
		for _, a := range winArchives {
			if strings.Contains(strings.ToLower(a.Name), sub) {
				return a, true
			}
		}
		return remoteReleaseAsset{}, false
	}
	if wantRTX50 {
		if a, ok := findSub("cuda13.4-sm"); ok {
			return a, true
		}
		if a, ok := findSub("nvidia-50"); ok {
			return a, true
		}
	}
	if a, ok := findSub("cuda12.9-sm"); ok {
		return a, true
	}
	for _, series := range []string{"40", "30", "20", "50"} {
		if containsAnySub(hay, "rtx"+series, "rtx "+series, "rtx-"+series, "nvidia-"+series) {
			if a, ok := findSub("nvidia-" + series); ok {
				return a, true
			}
		}
	}
	return winArchives[0], true
}

func artifactToRemote(art enginecatalog.Artifact) remoteReleaseAsset {
	return remoteReleaseAsset{Name: art.Filename, URL: art.URL, Bytes: art.Bytes, SHA256: art.SHA256}
}

func primaryBuildAssets(rel enginecatalog.EngineRelease) []remoteReleaseAsset {
	assets := make([]remoteReleaseAsset, 0, len(rel.Builds))
	for _, b := range rel.Builds {
		if art, ok := b.PrimaryArtifact(); ok {
			assets = append(assets, artifactToRemote(art))
		}
	}
	return assets
}

func buildArtifactsAsRemote(b enginecatalog.EngineBuild) []remoteReleaseAsset {
	assets := make([]remoteReleaseAsset, 0, len(b.Artifacts))
	for _, art := range b.Artifacts {
		assets = append(assets, artifactToRemote(art))
	}
	return assets
}

func verifiedCatalogToRemoteReleases(cat *enginecatalog.VerifiedCatalog, platform, appVersion string, fetchedAt time.Time) map[string]remoteEngineRelease {
	out := map[string]remoteEngineRelease{}
	if cat == nil {
		return out
	}
	plat, appVer := cmp.Or(strings.TrimSpace(platform), CurrentPlatform()), cmp.Or(strings.TrimSpace(appVersion), embedded.ToolVersion())
	compat := func(rel enginecatalog.EngineRelease) bool { return minInferYardVersionSatisfied(appVer, rel.MinInferYardVersion) }
	mkRel := func(key, fam, fbDist string, rel enginecatalog.EngineRelease, dlURL string, wheels, pkgs []string, assets []remoteReleaseAsset) remoteEngineRelease {
		return remoteEngineRelease{
			Key: key, Family: fam, Distribution: cmp.Or(strings.TrimSpace(rel.Distribution), fbDist),
			ReleaseID: rel.ID, Version: strings.TrimSpace(rel.Version), ReleaseURL: strings.TrimSpace(rel.ReleaseURL),
			DownloadURL: dlURL, WheelURLs: wheels, Packages: pkgs, Assets: assets, Source: verifiedFeedSource, FetchedAt: fetchedAt,
		}
	}

	if _, rel, ok := cat.Track("llama-cpp-upstream"); ok && compat(rel) {
		out["llama-cpp:ggml-org"] = mkRel("llama-cpp:ggml-org", "llama-cpp", "ggml-org", rel, "", nil, nil, primaryBuildAssets(rel))
	}
	if _, rel, ok := cat.Track("llama-cpp-prism"); ok && compat(rel) {
		out["llama-cpp:PrismML:unix"] = mkRel("llama-cpp:PrismML:unix", "llama-cpp", "PrismML", rel, "", nil, nil, primaryBuildAssets(rel))
		if plat != "windows/amd64" {
			out["llama-cpp:PrismML"] = mkRel("llama-cpp:PrismML", "llama-cpp", "PrismML", rel, "", nil, nil, primaryBuildAssets(rel))
		}
	}
	if _, rel, ok := cat.Track("llama-cpp-prism-win"); ok && compat(rel) {
		out["llama-cpp:PrismML:windows/amd64"] = mkRel("llama-cpp:PrismML:windows/amd64", "llama-cpp", "PrismML", rel, "", nil, nil, primaryBuildAssets(rel))
		if plat == "windows/amd64" {
			out["llama-cpp:PrismML"] = mkRel("llama-cpp:PrismML", "llama-cpp", "PrismML", rel, "", nil, nil, primaryBuildAssets(rel))
		}
	}

	if _, rel, ok := cat.Track("mlx-lm"); ok && compat(rel) {
		var wheels, pkgs []string
		var assets []remoteReleaseAsset
		if b, found := rel.FindBuild("darwin/arm64", ""); found {
			wheels, assets = b.WheelURLs(), buildArtifactsAsRemote(b)
			if b.ManagedVenv != nil {
				pkgs = append(slices.Clone(b.ManagedVenv.Packages), b.ManagedVenv.CompanionPackages...)
			}
		}
		out["mlx-lm"] = mkRel("mlx-lm", "mlx-lm", "PyPI", rel, "", wheels, pkgs, assets)
	}

	if _, rel, ok := cat.Track("vllm"); ok && compat(rel) {
		for _, b := range rel.Builds {
			pyMinor := "12"
			if b.ManagedVenv != nil {
				pyMinor = cmp.Or(version.ParsePythonMinor(b.ManagedVenv.Python), "12")
			}
			if b.Platform == "darwin/arm64" {
				key := version.VLLMCacheKey("darwin/arm64", pyMinor)
				var pkgs []string
				if b.ManagedVenv != nil && len(b.ManagedVenv.Packages) > 0 {
					pkgs = slices.Clone(b.ManagedVenv.Packages)
				}
				out[key] = mkRel(key, "vllm", "GitHub", rel, "", b.WheelURLs(), pkgs, buildArtifactsAsRemote(b))
			} else if b.Platform == "linux/amd64" && b.ManagedVenv != nil {
				key := version.VLLMCacheKey(b.Platform, "")
				pkgs := slices.Clone(b.ManagedVenv.Packages)
				if len(pkgs) == 0 && strings.TrimSpace(rel.Version) != "" {
					pkgs = []string{"vllm==" + strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")}
				}
				out[key] = mkRel(key, "vllm", "PyPI", rel, "", nil, pkgs, nil)
			}
		}
	}

	if _, rel, ok := cat.Track("omlx"); ok && compat(rel) {
		for _, b := range rel.Builds {
			if b.Platform != "darwin/arm64" {
				continue
			}
			pyMinor := "12"
			if b.ManagedVenv != nil {
				pyMinor = cmp.Or(version.ParsePythonMinor(b.ManagedVenv.Python), "12")
			}
			key := version.OMLXCacheKey("darwin/arm64", pyMinor)
			out[key] = mkRel(key, "omlx", "GitHub", rel, "", b.WheelURLs(), nil, buildArtifactsAsRemote(b))
		}
	}

	if _, rel, ok := cat.Track("polystrata"); ok && compat(rel) {
		dlURL := ""
		if rel.Source != nil {
			dlURL = strings.TrimSpace(rel.Source.URL)
		}
		out["polystrata"] = mkRel("polystrata", "polystrata", "simplexai-labs", rel, dlURL, nil, nil, primaryBuildAssets(rel))
	}
	if _, rel, ok := cat.Track("strata"); ok && compat(rel) {
		out["strata"] = mkRel("strata", "strata", "Niko1221", rel, "", nil, nil, primaryBuildAssets(rel))
	}
	if _, rel, ok := cat.Track("ninfer"); ok && compat(rel) {
		out["ninfer"] = mkRel("ninfer", "ninfer", "iamwavecut", rel, "", nil, nil, primaryBuildAssets(rel))
	}
	if _, rel, ok := cat.Track("splash"); ok && compat(rel) {
		out["splash"] = mkRel("splash", "splash", "incoai", rel, "", nil, nil, primaryBuildAssets(rel))
	}
	return out
}

func (m *engineUpdateManager) currentAppVersion() string {
	return cmp.Or(strings.TrimSpace(m.opts.CurrentAppVersion), embedded.ToolVersion())
}

func (m *engineUpdateManager) activeCatalog() *enginecatalog.VerifiedCatalog {
	if isVerifiedFeedDisabled(m.opts.VerifiedFeedURL) {
		return enginecatalog.Embedded()
	}
	return enginecatalog.Active()
}

func (m *engineUpdateManager) applyCompatibleCatalog(cat *enginecatalog.VerifiedCatalog) (*enginecatalog.VerifiedCatalog, error) {
	appVer := m.currentAppVersion()
	compat, err := cat.FilterCompatible(enginecatalog.Active(), func(minVer string) bool {
		return minInferYardVersionSatisfied(appVer, minVer)
	})
	if err != nil {
		return nil, err
	}
	enginecatalog.SetLive(compat)
	return compat, nil
}

func (m *engineUpdateManager) loadVerifiedFeedCache() {
	if isVerifiedFeedDisabled(m.opts.VerifiedFeedURL) {
		return
	}
	var raw []byte
	if p := strings.TrimSpace(m.opts.CachePath); p != "" {
		raw, _ = os.ReadFile(p)
	} else if m.service != nil {
		val, _ := m.service.getStudioKV(verifiedFeedCacheKVKey)
		raw = []byte(val)
	}
	var doc verifiedEngineFeedCacheDoc
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || len(doc.Payload) == 0 || (doc.FeedURL != "" && doc.FeedURL != m.opts.VerifiedFeedURL) {
		return
	}
	cat, err := enginecatalog.Parse(doc.Payload)
	if err != nil {
		return
	}
	compat, err := m.applyCompatibleCatalog(cat)
	if err != nil {
		return
	}
	mapped := verifiedCatalogToRemoteReleases(compat, m.opts.Platform, m.currentAppVersion(), doc.FetchedAt)
	m.mu.Lock()
	m.feedETag, m.feedFetchedAt, m.feedPayload, m.remote = strings.TrimSpace(doc.ETag), doc.FetchedAt, slices.Clone(doc.Payload), mapped
	m.remoteVersion.Add(1)
	m.mu.Unlock()
}

func (m *engineUpdateManager) saveVerifiedFeedCache(doc verifiedEngineFeedCacheDoc) {
	data, err := json.Marshal(doc)
	if err != nil {
		return
	}
	if p := strings.TrimSpace(m.opts.CachePath); p != "" {
		_ = writeFileAtomicPath(p, data, 0o700, 0o600)
	} else if m.service != nil {
		m.service.setStudioKV(verifiedFeedCacheKVKey, string(data), "")
	}
}

func (m *engineUpdateManager) httpGetVerifiedFeed(ctx context.Context, client *http.Client, feedURL, etag string) (int, []byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "InferYard-Studio/"+Version)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	copied, prevRedirect := *client, client.CheckRedirect
	copied.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if prevRedirect != nil {
			if err := prevRedirect(r, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !validateVerifiedFeedURL(r.URL.String(), m.opts.AllowInsecureHTTP) {
			return fmt.Errorf("disallowed verified feed redirect: %s", r.URL.String())
		}
		return nil
	}
	resp, err := copied.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, verifiedFeedMaxBytes+1))
	if err != nil {
		return resp.StatusCode, nil, "", err
	}
	if int64(len(body)) > verifiedFeedMaxBytes {
		return resp.StatusCode, nil, "", fmt.Errorf("verified engine feed exceeds %d bytes", verifiedFeedMaxBytes)
	}
	return resp.StatusCode, body, strings.TrimSpace(resp.Header.Get("ETag")), nil
}

func (m *engineUpdateManager) refreshVerifiedFeed(ctx context.Context, nowTime time.Time, force bool) (error, *ApiError) {
	if isVerifiedFeedDisabled(m.opts.VerifiedFeedURL) {
		enginecatalog.SetLive(nil)
		mapped := verifiedCatalogToRemoteReleases(enginecatalog.Embedded(), m.opts.Platform, m.currentAppVersion(), nowTime)
		m.mu.Lock()
		m.remote = mapped
		m.remoteVersion.Add(1)
		m.mu.Unlock()
		return nil, nil
	}
	if !validateVerifiedFeedURL(m.opts.VerifiedFeedURL, m.opts.AllowInsecureHTTP) {
		return fmt.Errorf("invalid verified engine feed URL: %s", m.opts.VerifiedFeedURL), nil
	}
	m.mu.Lock()
	etag, fetchedAt, hasCached := m.feedETag, m.feedFetchedAt, len(m.feedPayload) > 0
	m.mu.Unlock()
	if !force && !fetchedAt.IsZero() && nowTime.Sub(fetchedAt) < m.opts.CacheTTL {
		mapped := verifiedCatalogToRemoteReleases(m.activeCatalog(), m.opts.Platform, m.currentAppVersion(), fetchedAt)
		m.mu.Lock()
		m.remote = mapped
		m.mu.Unlock()
		return nil, nil
	}
	client := m.opts.HTTPClient
	if client == nil {
		proxy := ""
		if m.service != nil {
			proxy = m.service.downloadProxy()
		}
		var cErr error
		if client, cErr = newProxyHTTPClient(proxy, 15*time.Second); cErr != nil {
			return nil, errWithMsg("invalid_proxy", "invalid download proxy")
		}
	}
	sendETag := pickStr(hasCached, etag, "")
	status, body, respETag, err := m.httpGetVerifiedFeed(ctx, client, m.opts.VerifiedFeedURL, sendETag)
	if err != nil {
		return err, nil
	}
	if status == http.StatusNotModified && sendETag != "" {
		m.mu.Lock()
		m.feedFetchedAt, m.feedETag = nowTime, cmp.Or(respETag, m.feedETag)
		doc := verifiedEngineFeedCacheDoc{Version: 1, FeedURL: m.opts.VerifiedFeedURL, ETag: m.feedETag, FetchedAt: nowTime, Payload: json.RawMessage(slices.Clone(m.feedPayload))}
		m.remote = verifiedCatalogToRemoteReleases(enginecatalog.Active(), m.opts.Platform, m.currentAppVersion(), nowTime)
		m.mu.Unlock()
		m.saveVerifiedFeedCache(doc)
		return nil, nil
	}
	if status != http.StatusOK {
		return fmt.Errorf("verified engine feed http status %d", status), nil
	}
	cat, err := enginecatalog.Parse(body)
	if err != nil {
		return err, nil
	}
	compat, err := m.applyCompatibleCatalog(cat)
	if err != nil {
		return err, nil
	}
	mapped := verifiedCatalogToRemoteReleases(compat, m.opts.Platform, m.currentAppVersion(), nowTime)
	doc := verifiedEngineFeedCacheDoc{Version: 1, FeedURL: m.opts.VerifiedFeedURL, ETag: respETag, FetchedAt: nowTime, Payload: json.RawMessage(slices.Clone(body))}
	m.mu.Lock()
	m.feedETag, m.feedFetchedAt, m.feedPayload, m.remote = respETag, nowTime, slices.Clone(body), mapped
	m.remoteVersion.Add(1)
	m.mu.Unlock()
	m.saveVerifiedFeedCache(doc)
	return nil, nil
}
