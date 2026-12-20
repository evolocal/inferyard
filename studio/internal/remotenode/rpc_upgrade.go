package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

const autostartRefreshTimeout = 15 * time.Second

// LastUpgradedProcess returns the PID and start ticks of the most recently
// spawned upgraded inferyardd child process, if any.
func (a *Agent) LastUpgradedProcess() (int64, int64) {
	return a.upgradedPID.Load(), a.upgradedStartTicks.Load()
}

func (a *Agent) handleNodeCLIUpgrade(ctx context.Context, rawParams json.RawMessage) (any, *remote.RPCError) {
	ver, proxyOrigin, rpcErr := parseUpgradeParams(rawParams)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := a.tryBeginUpgrade(); rpcErr != nil {
		return nil, rpcErr
	}
	succeeded := false
	defer func() {
		if !succeeded {
			a.endUpgrade()
		}
	}()

	binBytes, rpcErr := a.downloadVerifiedUpgradeBinary(ctx, ver, proxyOrigin)
	if rpcErr != nil {
		return nil, rpcErr
	}
	stagedBin, rpcErr := stageUpgradeBinary(a.creds.StateDir, ver, binBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	a.refreshUserBinEntryBestEffort(stagedBin, binBytes)
	a.refreshAutostartManifestBestEffort(ctx, stagedBin)
	a.recordPendingAutostartHandoff()
	if rpcErr := a.spawnUpgradedAgent(stagedBin); rpcErr != nil {
		return nil, rpcErr
	}
	succeeded = true
	return map[string]any{"state": "restarting", "version": ver}, nil
}

func (a *Agent) downloadVerifiedUpgradeBinary(ctx context.Context, ver, proxyOrigin string) ([]byte, *remote.RPCError) {
	assetName := officialInferyarddAssetName(ver, runtime.GOOS, runtime.GOARCH)
	candidates := officialInferyarddReleaseURLCandidates(ver, assetName)
	var lastErr *remote.RPCError
	for _, candidate := range candidates {
		if ctx != nil && ctx.Err() != nil {
			return nil, &remote.RPCError{Code: "cancelled", Message: "request cancelled"}
		}
		binBytes, rpcErr := a.downloadVerifiedUpgradeBinaryFromURLs(ctx, candidate.sumsURL, candidate.binURL, assetName, proxyOrigin)
		if rpcErr == nil {
			return binBytes, nil
		}
		lastErr = rpcErr
		if rpcErr.Code == "cancelled" || (ctx != nil && ctx.Err() != nil) {
			return nil, rpcErr
		}
	}
	return nil, lastErr
}

func (a *Agent) downloadVerifiedUpgradeBinaryFromURLs(ctx context.Context, sumsURL, binURL, assetName, proxyOrigin string) ([]byte, *remote.RPCError) {
	sumsBytes, rpcErr := a.fetchUpgradeResource(ctx, sumsURL, proxyOrigin)
	if rpcErr != nil {
		return nil, rpcErr
	}
	expectedDigest, rpcErr := parseUpgradeSHA256Sums(sumsBytes, assetName)
	if rpcErr != nil {
		return nil, rpcErr
	}
	binBytes, rpcErr := a.fetchUpgradeResource(ctx, binURL, proxyOrigin)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := verifyUpgradeSHA256(binBytes, expectedDigest, assetName); rpcErr != nil {
		return nil, rpcErr
	}
	return binBytes, nil
}

func (a *Agent) fetchUpgradeResource(ctx context.Context, rawURL, proxyOrigin string) ([]byte, *remote.RPCError) {
	if _, rpcErr := validateTrustedUpgradeURL(rawURL); rpcErr != nil {
		return nil, rpcErr
	}
	fetcher := fetchTrustedUpgradeBytes
	if a.opts.UpgradeFetcher != nil {
		fetcher = a.opts.UpgradeFetcher
	}
	data, err := fetcher(ctx, rawURL, proxyOrigin)
	if err != nil {
		return nil, classifyUpgradeFetchError(ctx, err)
	}
	if int64(len(data)) > maxUpgradeBinaryBytes {
		return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "downloaded runtime exceeds maximum allowed size"}
	}
	return data, nil
}

func (a *Agent) refreshUserBinEntryBestEffort(stagedBin string, binBytes []byte) {
	refreshUserBinEntryBestEffort(a.creds.StateDir, stagedBin, binBytes, a.opts.UpgradeSkipHostRefresh)
}

func (a *Agent) refreshAutostartManifestBestEffort(ctx context.Context, stagedBin string) {
	if a.opts.UpgradeSkipHostRefresh || !a.autostartInstalled() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	refreshCtx, cancel := context.WithTimeout(ctx, autostartRefreshTimeout)
	defer cancel()
	mgr := a.opts.AutostartRefreshManager
	if mgr == nil {
		mgr = NewAutostartManager(a.creds.StateDir)
	}
	res, err := mgr.Install(refreshCtx, AutostartInstallOptions{
		Activate: mgr.targetGOOS() == "windows",
		Command:  append([]string{stagedBin}, a.buildUpgradedAgentArgs()...),
		NoSpawn:  true,
	})
	if err != nil {
		return
	}
	_ = WriteAutostartMarker(a.creds.StateDir, res)
}

func (a *Agent) buildUpgradedAgentArgs() []string {
	args := []string{"node", "connect", "--state-dir", a.creds.StateDir}
	if len(a.opts.HubAddrs) == 0 {
		return args
	}
	for _, addr := range a.hubAddrs {
		args = append(args, "--hub", addr)
	}
	return args
}

func (a *Agent) spawnUpgradedAgent(stagedBin string) *remote.RPCError {
	cmd := exec.Command(stagedBin, a.buildUpgradedAgentArgs()...)
	cmd.Env = os.Environ()
	cmd.Stdin = nil
	configureDetachedUpgradeCmd(cmd)
	if err := cmd.Start(); err != nil {
		return &remote.RPCError{Code: "cli_upgrade_failed", Message: err.Error()}
	}
	pid := int64(cmd.Process.Pid)
	a.upgradedPID.Store(pid)
	if ticks, err := proctree.StartTicks(pid); err == nil && ticks > 0 {
		a.upgradedStartTicks.Store(ticks)
	} else {
		a.upgradedStartTicks.Store(0)
	}
	go func() {
		_ = cmd.Wait()
		if !a.superseded.Load() {
			a.endUpgrade()
		}
	}()
	return nil
}
