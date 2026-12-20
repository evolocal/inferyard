package core

import (
	"cmp"
	"context"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
)

const strataGitHubRepo = "Niko1221/Strata"

func (m *engineUpdateManager) fetchStrataRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: target.key, family: target.family, dist: "Niko1221", repo: strataGitHubRepo, platform: target.platform, pyMinor: target.pyMinor,
	}, true)
}

func strataTerminalArtifact(platform string) (EngineArtifact, bool) {
	family, ok := DefaultEngineCatalog().FamilyByID("strata")
	if !ok {
		return EngineArtifact{}, false
	}
	for _, rel := range family.Releases {
		for _, build := range rel.BuildsForPlatform(platform) {
			for _, artifact := range build.Artifacts {
				if artifact.Role == "engine" {
					return artifact, true
				}
			}
		}
	}
	return EngineArtifact{}, false
}

func matchStrataTerminalAsset(assets []remoteReleaseAsset, platform string) (remoteReleaseAsset, bool) {
	markers := map[string][]string{
		"darwin/arm64": {"macos-arm64"}, "linux/amd64": {"linux-x86_64"}, "windows/amd64": {"windows-x86_64"},
	}
	var best *remoteReleaseAsset
	for _, a := range assets {
		name := strings.ToLower(cmp.Or(strings.TrimSpace(a.Name), path.Base(strings.TrimSpace(a.URL))))
		if !strings.HasPrefix(name, "strata-control-") || !(strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".zip")) {
			continue
		}
		if !slices.ContainsFunc(markers[strings.TrimSpace(platform)], func(m string) bool { return strings.Contains(name, m) }) {
			continue
		}
		if best == nil || newerStrataAsset(a, *best) {
			best = &a
		}
	}
	if best == nil {
		return remoteReleaseAsset{}, false
	}
	return *best, true
}

func newerStrataAsset(candidate, current remoteReleaseAsset) bool {
	parse := func(name string) []int {
		rest := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "strata-control-")
		var out []int
		for part := range strings.SplitSeq(strings.SplitN(rest, "-", 2)[0], ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	a, b := parse(candidate.Name), parse(current.Name)
	if a == nil || b == nil {
		return false
	}
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return len(a) > len(b)
}
