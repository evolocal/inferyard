package core

import (
	"context"
	"net/http"
)

const ninferGitHubRepo = "kvmem/kvmem"

func (m *engineUpdateManager) fetchNinferRelease(ctx context.Context, client *http.Client, target engineCheckUpstreamTarget) (remoteEngineRelease, error) {
	return m.fetchGitHubRelease(ctx, client, githubReleaseTarget{
		key: target.key, family: target.family, dist: "KVMem", repo: ninferGitHubRepo, platform: target.platform, pyMinor: target.pyMinor,
	}, true)
}
