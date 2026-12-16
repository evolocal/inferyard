package core

import (
	"cmp"
	"context"
	"fmt"
	"inferyard/studio/internal/core/version"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var pythonSiteVersionPattern = regexp.MustCompile(`(?i)python3\.(\d+)`)

func CompareEngineVersions(installed, latest string) (int, bool) {
	return version.CompareEngineVersions(installed, latest)
}

func catalogReleasesForUpdate(family EngineFamilyCatalog, dist, platform string) []EngineRelease {
	releases := family.ReleasesForPlatform(platform, false)
	if len(releases) == 0 {
		releases = family.Releases
	}
	d := strings.TrimSpace(dist)
	if d == "" {
		return releases
	}
	var matched []EngineRelease
	for _, rel := range releases {
		if strings.EqualFold(strings.TrimSpace(rel.Distribution), d) {
			matched = append(matched, rel)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return releases
}

func remoteLlamaDistribution(entry registryEntry, ver string) string {
	for _, s := range []string{ver, entry.engine.Version, entry.engine.Distribution, entry.path} {
		if strings.Contains(strings.ToLower(s), "prism") {
			return "PrismML"
		}
	}
	return "ggml-org"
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
	if len(updates) == 0 {
		return 0
	}
	type groupState struct{ hasUpdate, hasCurrent bool }
	groups := map[string]groupState{}
	for name, info := range updates {
		key := engineUpdateGroupKey(name, info)
		st := groups[key]
		if info.HasUpdate {
			st.hasUpdate = true
		} else if engineUpdateAtLatest(info) {
			st.hasCurrent = true
		}
		groups[key] = st
	}
	count := 0
	for _, st := range groups {
		if st.hasUpdate && !st.hasCurrent {
			count++
		}
	}
	return count
}

func markSideBySideLatestInstalled(updates map[string]EngineUpdateInfo) {
	covered := map[string]bool{}
	for name, info := range updates {
		if !info.HasUpdate && engineUpdateAtLatest(info) {
			covered[engineUpdateGroupKey(name, info)] = true
		}
	}
	for name, info := range updates {
		if info.HasUpdate && info.Action != EngineUpdateActionVenv && covered[engineUpdateGroupKey(name, info)] {
			info.LatestInstalled, info.Action = true, EngineUpdateActionNone
			updates[name] = info
		}
	}
}

func mergeRemoteEngineRelease(prev remoteEngineRelease, hasPrev bool, next remoteEngineRelease) remoteEngineRelease {
	if !hasPrev || !strings.EqualFold(strings.TrimSpace(prev.Version), strings.TrimSpace(next.Version)) || len(prev.Assets) == 0 {
		return next
	}
	seen := make(map[string]struct{}, len(next.Assets))
	merged := make([]remoteReleaseAsset, 0, len(next.Assets)+len(prev.Assets))
	add := func(list []remoteReleaseAsset, dedup bool) {
		for _, a := range list {
			if a.URL != "" {
				if dedup {
					if _, ok := seen[a.URL]; ok {
						continue
					}
				}
				seen[a.URL] = struct{}{}
			}
			merged = append(merged, a)
		}
	}
	add(next.Assets, false)
	add(prev.Assets, true)
	next.Assets = merged
	return next
}

func catalogManagedWheelURLs(family EngineFamilyCatalog, releaseID, platform string) []string {
	for _, rel := range family.Releases {
		if releaseID != "" && rel.ID != releaseID {
			continue
		}
		for _, b := range rel.Builds {
			if b.CanManagedVenvInstallOn(platform) && b.ManagedSpec != nil && len(b.ManagedSpec.WheelURLs) > 0 {
				return append([]string(nil), b.ManagedSpec.WheelURLs...)
			}
		}
	}
	return nil
}

func venvPythonMinorFromEntry(entry registryEntry) string {
	if venvRoot := venvRootFromEntry(entry); venvRoot != "" {
		for _, siteDir := range venvSitePackagesDirs(venvRoot) {
			if m := pythonSiteVersionPattern.FindStringSubmatch(filepath.ToSlash(siteDir)); len(m) >= 2 && m[1] != "" {
				return m[1]
			}
		}
	}
	return ""
}

func detectInstalledVenvPythonMinorFromEntries(entries []registryEntry, familyID string) string {
	for _, entry := range entries {
		if version.NormalizeCatalogFamilyID(entry.engine.Family, entry.family, entry.engine.Name, entry.path) != familyID {
			continue
		}
		if minor := venvPythonMinorFromEntry(entry); minor != "" {
			return minor
		}
	}
	return "12"
}

func (s *Service) detectInstalledVenvPythonMinor(familyID string) string {
	return detectInstalledVenvPythonMinorFromEntries(s.registryEngines(), familyID)
}

func matchMacOSVLLMWheel(assets []remoteReleaseAsset, wantMetal bool, pyMinor string) (remoteReleaseAsset, bool) {
	minorStr, targetMinor := version.DefaultPyMinor(pyMinor)
	prefix := "vllm-"
	if wantMetal {
		prefix = "vllm_metal-"
	}
	cpTag := "cp3" + minorStr + "-"
	var exactCP, abi3 []remoteReleaseAsset
	for _, a := range assets {
		lower := strings.ToLower(strings.TrimSpace(a.Name))
		if !strings.HasPrefix(lower, prefix) || !strings.Contains(lower, "macosx_") || !strings.HasSuffix(lower, "_arm64.whl") {
			continue
		}
		if strings.Contains(lower, cpTag) {
			exactCP = append(exactCP, a)
		} else if version.ABI3WheelCompatible(lower, targetMinor) {
			abi3 = append(abi3, a)
		}
	}
	if len(exactCP) > 0 {
		return exactCP[0], true
	}
	if len(abi3) > 0 {
		return abi3[0], true
	}
	return remoteReleaseAsset{}, false
}

type darwinVLLMTarget struct {
	key, repo, minorStr string
}

func normalizedTagVersion(tag string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(tag), "v"))
}

func alternateTagForm(tag string) string {
	if strings.HasPrefix(tag, "v") || strings.HasPrefix(tag, "V") {
		return tag[1:]
	}
	return "v" + tag
}

func buildMatchedDarwinVLLMRelease(vllmRel, metalRel remoteEngineRelease, minorStr string) (remoteEngineRelease, bool) {
	vVer := normalizedTagVersion(vllmRel.Version)
	if vVer == "" || vVer != normalizedTagVersion(metalRel.Version) {
		return remoteEngineRelease{}, false
	}
	coreWheel, okCore := matchMacOSVLLMWheel(vllmRel.Assets, false, minorStr)
	metalWheel, okMetal := matchMacOSVLLMWheel(metalRel.Assets, true, minorStr)
	if !okCore || !okMetal {
		return remoteEngineRelease{}, false
	}
	vllmRel.Distribution = "GitHub"
	vllmRel.WheelURLs = []string{coreWheel.URL, metalWheel.URL}
	return vllmRel, true
}

func (m *engineUpdateManager) releaseFromGitHubPayload(key, family, dist string, p githubReleasePayload) remoteEngineRelease {
	assets := make([]remoteReleaseAsset, 0, len(p.Assets))
	for _, a := range p.Assets {
		dl := strings.TrimSpace(a.BrowserDownloadURL)
		if dl == "" || (!validEngineSource(dl) && !m.opts.AllowInsecureHTTP) {
			continue
		}
		assets = append(assets, remoteReleaseAsset{
			Name: strings.TrimSpace(a.Name), URL: dl, Bytes: a.Size, SHA256: parseGitHubAssetSHA256(a.Digest),
		})
	}
	return remoteEngineRelease{
		Key: key, Family: family, Distribution: dist,
		Version: strings.TrimSpace(p.TagName), ReleaseURL: strings.TrimSpace(p.HTMLURL), Assets: assets,
	}
}

func (m *engineUpdateManager) probeDarwinVLLMTagViaWeb(ctx context.Context, client *http.Client, tgt darwinVLLMTarget, tag string) (remoteEngineRelease, bool) {
	for _, name := range candidateGitHubAssetNames(tgt.repo, tag, "darwin/arm64", tgt.minorStr) {
		dlURL := "https://github.com/" + tgt.repo + "/releases/download/" + tag + "/" + (&url.URL{Path: name}).EscapedPath()
		if size, ok := probeGitHubReleaseAssetHEAD(ctx, client, dlURL); ok {
			return remoteEngineRelease{
				Key: tgt.key, Family: "vllm", Distribution: "GitHub", Version: tag,
				ReleaseURL: "https://github.com/" + tgt.repo + "/releases/tag/" + tag,
				Assets:     []remoteReleaseAsset{{Name: name, URL: dlURL, Bytes: size}},
			}, true
		}
	}
	return remoteEngineRelease{}, false
}

func (m *engineUpdateManager) fetchDarwinVLLMTagOnce(ctx context.Context, client *http.Client, tgt darwinVLLMTarget, cand string) (remoteEngineRelease, int, error) {
	base := strings.TrimRight(m.opts.GitHubAPIBase, "/")
	payload, status, err := m.getGitHubReleasePayload(ctx, client, base+"/repos/"+tgt.repo+"/releases/tags/"+url.PathEscape(cand))
	if err == nil {
		if rel := m.releaseFromGitHubPayload(tgt.key, "vllm", "GitHub", payload); rel.Version != "" {
			return rel, status, nil
		}
		return remoteEngineRelease{}, status, fmt.Errorf("empty tag_name for %s", tgt.repo)
	}
	if isGitHubRateLimitStatus(status) && m.isDefaultGitHubAPI() {
		if rel, ok := m.probeDarwinVLLMTagViaWeb(ctx, client, tgt, cand); ok {
			return rel, http.StatusOK, nil
		}
	}
	return remoteEngineRelease{}, status, err
}

func (m *engineUpdateManager) fetchDarwinVLLMReleaseAtTag(ctx context.Context, client *http.Client, tgt darwinVLLMTarget, tag string) (remoteEngineRelease, error) {
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" {
		return remoteEngineRelease{}, fmt.Errorf("empty release tag for %s", tgt.repo)
	}
	rel, status, err := m.fetchDarwinVLLMTagOnce(ctx, client, tgt, trimmed)
	if err == nil || status != http.StatusNotFound {
		return rel, err
	}
	alt := alternateTagForm(trimmed)
	if alt == "" {
		return remoteEngineRelease{}, err
	}
	rel, _, altErr := m.fetchDarwinVLLMTagOnce(ctx, client, tgt, alt)
	return rel, altErr
}

func (m *engineUpdateManager) listStableDarwinVLLMReleases(ctx context.Context, client *http.Client, tgt darwinVLLMTarget) ([]remoteEngineRelease, error) {
	base := strings.TrimRight(m.opts.GitHubAPIBase, "/")
	var payloads []githubReleasePayload
	if _, err := httpGetJSON(ctx, client, base+"/repos/"+tgt.repo+"/releases?per_page=10", "application/vnd.github+json", "InferYard-Studio/"+Version, maxEngineUpdateResponseBytes, &payloads); err != nil {
		return nil, err
	}
	out := make([]remoteEngineRelease, 0, len(payloads))
	for _, p := range payloads {
		if !p.Draft && !p.Prerelease && strings.TrimSpace(p.TagName) != "" {
			out = append(out, m.releaseFromGitHubPayload(tgt.key, "vllm", "GitHub", p))
		}
	}
	return out, nil
}

func (m *engineUpdateManager) alignDarwinVLLMByLaggingTag(ctx context.Context, client *http.Client, key, minorStr string, pair [2]remoteEngineRelease) (remoteEngineRelease, bool) {
	vllmRel, metalRel := pair[0], pair[1]
	c, ok := version.CompareEngineVersions(vllmRel.Version, metalRel.Version)
	if !ok || c == 0 {
		return remoteEngineRelease{}, false
	}
	if c > 0 {
		tgt := darwinVLLMTarget{key: key, repo: "vllm-project/vllm", minorStr: minorStr}
		aligned, err := m.fetchDarwinVLLMReleaseAtTag(ctx, client, tgt, metalRel.Version)
		if err != nil {
			return remoteEngineRelease{}, false
		}
		return buildMatchedDarwinVLLMRelease(aligned, metalRel, minorStr)
	}
	tgt := darwinVLLMTarget{key: key + ":metal", repo: "vllm-project/vllm-metal", minorStr: minorStr}
	aligned, err := m.fetchDarwinVLLMReleaseAtTag(ctx, client, tgt, vllmRel.Version)
	if err != nil {
		return remoteEngineRelease{}, false
	}
	return buildMatchedDarwinVLLMRelease(vllmRel, aligned, minorStr)
}

func indexReleasesByVersion(list []remoteEngineRelease) map[string]remoteEngineRelease {
	byVer := make(map[string]remoteEngineRelease, len(list))
	for _, rel := range list {
		if norm := normalizedTagVersion(rel.Version); norm != "" {
			if _, exists := byVer[norm]; !exists {
				byVer[norm] = rel
			}
		}
	}
	return byVer
}

func (m *engineUpdateManager) alignDarwinVLLMFromHistory(ctx context.Context, client *http.Client, key, minorStr string) (remoteEngineRelease, bool) {
	vllmList, vErr := m.listStableDarwinVLLMReleases(ctx, client, darwinVLLMTarget{key: key, repo: "vllm-project/vllm", minorStr: minorStr})
	metalList, mErr := m.listStableDarwinVLLMReleases(ctx, client, darwinVLLMTarget{key: key + ":metal", repo: "vllm-project/vllm-metal", minorStr: minorStr})
	if vErr != nil || mErr != nil || len(vllmList) == 0 || len(metalList) == 0 {
		return remoteEngineRelease{}, false
	}
	metalByVer := indexReleasesByVersion(metalList)
	sort.SliceStable(vllmList, func(i, j int) bool {
		c, ok := version.CompareEngineVersions(vllmList[i].Version, vllmList[j].Version)
		return ok && c > 0
	})
	for _, vr := range vllmList {
		mr, ok := metalByVer[normalizedTagVersion(vr.Version)]
		if !ok {
			continue
		}
		if rel, matched := buildMatchedDarwinVLLMRelease(vr, mr, minorStr); matched {
			return rel, true
		}
	}
	return remoteEngineRelease{}, false
}

func (m *engineUpdateManager) fetchDarwinVLLMRelease(ctx context.Context, client *http.Client, key, pyMinor string) (remoteEngineRelease, error) {
	minorStr, _ := version.DefaultPyMinor(pyMinor)
	vllmRel, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: key, family: "vllm", dist: "GitHub", repo: "vllm-project/vllm", platform: "darwin/arm64", pyMinor: minorStr,
	}, false)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	metalRel, err := m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: key + ":metal", family: "vllm", dist: "GitHub", repo: "vllm-project/vllm-metal", platform: "darwin/arm64", pyMinor: minorStr,
	}, false)
	if err != nil {
		return remoteEngineRelease{}, err
	}
	if rel, ok := buildMatchedDarwinVLLMRelease(vllmRel, metalRel, minorStr); ok {
		return rel, nil
	}
	if rel, ok := m.alignDarwinVLLMByLaggingTag(ctx, client, key, minorStr, [2]remoteEngineRelease{vllmRel, metalRel}); ok {
		return rel, nil
	}
	if rel, ok := m.alignDarwinVLLMFromHistory(ctx, client, key, minorStr); ok {
		return rel, nil
	}
	if normalizedTagVersion(vllmRel.Version) == "" || normalizedTagVersion(vllmRel.Version) != normalizedTagVersion(metalRel.Version) {
		return remoteEngineRelease{}, fmt.Errorf("vllm (%s) and vllm-metal (%s) tag mismatch", vllmRel.Version, metalRel.Version)
	}
	return remoteEngineRelease{}, fmt.Errorf("missing macOS arm64 wheels for vllm %s (cp3%s)", vllmRel.Version, minorStr)
}
