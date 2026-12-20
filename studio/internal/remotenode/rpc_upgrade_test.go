package remotenode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func cleanupUpgradedProcess(t *testing.T, agent *Agent) {
	t.Helper()
	t.Cleanup(func() {
		if pid, ticks := agent.LastUpgradedProcess(); pid > 0 {
			if ticks <= 0 {
				ticks, _ = proctree.StartTicks(pid)
			}
			if same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: pid, StartTicks: ticks}); err == nil && same {
				_ = proctree.SignalPID(pid, os.Kill)
			}
		}
	})
}

func makeSignedUpgradeFetcher(ver string, payload []byte) func(context.Context, string, string) ([]byte, error) {
	asset := officialInferyarddAssetName(ver, runtime.GOOS, runtime.GOARCH)
	sumsURL, binURL := officialInferyarddReleaseURLs(ver, asset)
	sum := sha256.Sum256(payload)
	sumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), asset))
	return func(_ context.Context, rawURL, _ string) ([]byte, error) {
		switch rawURL {
		case sumsURL:
			return sumsBody, nil
		case binURL:
			return payload, nil
		default:
			return nil, fmt.Errorf("unexpected url %s", rawURL)
		}
	}
}

func TestNodeCLIUpgradeRejectsActiveJob(t *testing.T) {
	h := startPairedHubHarness(t)
	var fetchCalled atomic.Bool
	agent, err := NewAgent(AgentOptions{
		StateDir:               h.stateDir,
		CLIVersion:             "0.0.45",
		UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, _, _ string) ([]byte, error) {
			fetchCalled.Store(true)
			return nil, errors.New("should not fetch")
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Close() })
	jobDir := filepath.Join(h.stateDir, "jobs", "job-active-1")
	if err := os.MkdirAll(jobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(jobDir, "job.json"), map[string]any{"job_id": "job-active-1", "state": "running"}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{"version": "0.0.46"})
	_, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw)
	if rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("expected run_active, got %+v", rpcErr)
	}
	if fetchCalled.Load() {
		t.Fatal("fetcher must not be called when a job is active")
	}
}

func blockingUpgradeFetcher(started chan struct{}, release <-chan struct{}, msg string) func(context.Context, string, string) ([]byte, error) {
	return func(_ context.Context, _, _ string) ([]byte, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return nil, errors.New(msg)
	}
}

func TestNodeCLIUpgradeRejectsConcurrentUpgrade(t *testing.T) {
	h := startPairedHubHarness(t)
	fetchStarted, releaseFetch := make(chan struct{}, 1), make(chan struct{})
	agent, err := NewAgent(AgentOptions{
		StateDir: h.stateDir, CLIVersion: "0.0.45", UpgradeSkipHostRefresh: true,
		UpgradeFetcher: blockingUpgradeFetcher(fetchStarted, releaseFetch, "simulated network failure"),
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Close() })

	raw, _ := json.Marshal(map[string]any{"version": "0.0.46"})
	firstErrCh := make(chan *remote.RPCError, 1)
	go func() {
		_, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw)
		firstErrCh <- rpcErr
	}()
	select {
	case <-fetchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first upgrade fetch to start")
	}

	if _, secondErr := agent.handleNodeCLIUpgrade(context.Background(), raw); secondErr == nil || secondErr.Code != "upgrade_in_progress" {
		t.Fatalf("expected upgrade_in_progress on concurrent call, got %+v", secondErr)
	}
	close(releaseFetch)
	if firstErr := <-firstErrCh; firstErr == nil || firstErr.Code != "cli_upgrade_failed" {
		t.Fatalf("expected cli_upgrade_failed from first upgrade, got %+v", firstErr)
	}
	if agent.isUpgrading() {
		t.Fatal("upgrading guard must be cleared after failed upgrade")
	}
}

func TestNodeCLIUpgradeBlocksConcurrentJobStartAndMutatingRPCs(t *testing.T) {
	h := startPairedHubHarness(t)
	fetchStarted, releaseFetch := make(chan struct{}, 1), make(chan struct{})
	agent, err := NewAgent(AgentOptions{
		StateDir: h.stateDir, CLIVersion: "0.0.45", UpgradeSkipHostRefresh: true,
		UpgradeFetcher: blockingUpgradeFetcher(fetchStarted, releaseFetch, "blocked upgrade aborted"),
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Close() })

	rawUpgrade, _ := json.Marshal(map[string]any{"version": "1.2.4"})
	upgradeDone := make(chan *remote.RPCError, 1)
	go func() {
		_, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), rawUpgrade)
		upgradeDone <- rpcErr
	}()
	select {
	case <-fetchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for upgrade download to start")
	}

	ctx := context.Background()
	emptyObj := json.RawMessage(`{}`)
	if _, rpcErr := agent.handleJobStart(ctx, emptyObj); rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
		t.Fatalf("concurrent job.start = %+v, want upgrade_in_progress", rpcErr)
	}
	if entries, readErr := os.ReadDir(filepath.Join(h.stateDir, "jobs")); readErr == nil && len(entries) != 0 {
		t.Fatalf("job.start during upgrade must create zero job dirs, found %v", entries)
	}
	for _, tc := range []struct {
		name string
		call func() *remote.RPCError
	}{
		{"node.download.start", func() *remote.RPCError { _, e := agent.handleDownloadStart(emptyObj); return e }},
		{"service.start", func() *remote.RPCError { _, e := agent.handleServiceStart(ctx, emptyObj); return e }},
		{"node.asset.delete", func() *remote.RPCError { _, e := agent.handleAssetDelete(emptyObj); return e }},
		{"workspace.clean", func() *remote.RPCError { _, e := agent.handleWorkspaceClean(emptyObj); return e }},
		{"node.workspace.set", func() *remote.RPCError { _, e := agent.handleWorkspaceSet(emptyObj); return e }},
	} {
		if rpcErr := tc.call(); rpcErr == nil || rpcErr.Code != "upgrade_in_progress" {
			t.Fatalf("%s during upgrade = %+v, want upgrade_in_progress", tc.name, rpcErr)
		}
	}

	close(releaseFetch)
	if firstErr := <-upgradeDone; firstErr == nil || firstErr.Code != "cli_upgrade_failed" {
		t.Fatalf("expected cli_upgrade_failed after aborting fetch, got %+v", firstErr)
	}

	// Reverse direction: upgrade must be rejected while job.start is mid-prepare.
	if rpcErr := agent.beginJobStart(); rpcErr != nil {
		t.Fatalf("beginJobStart after upgrade settled: %+v", rpcErr)
	}
	if _, rpcErr := agent.handleNodeCLIUpgrade(ctx, rawUpgrade); rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("upgrade while job preparing = %+v, want run_active", rpcErr)
	}
	agent.endJobStart()
}

func TestNodeCLIUpgradeSucceedsWithoutPythonOrUV(t *testing.T) {
	h := startPairedHubHarness(t)
	t.Setenv("PATH", "")
	t.Setenv(StateDirEnvVar, "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())

	const targetVer = "1.2.4"
	var binBytes []byte
	var argsFile string
	if runtime.GOOS != "windows" {
		argsFile = filepath.Join(t.TempDir(), "spawned-args.txt")
		absExe, err := filepath.Abs(os.Args[0])
		if err != nil {
			t.Fatalf("abs test exe: %v", err)
		}
		t.Setenv(sleepHelperEnv, "1")
		binBytes = []byte(fmt.Sprintf(
			"#!/bin/sh\nfor a in \"$@\"; do echo \"$a\"; done > %s\nexec %s\n",
			shellSingleQuote(argsFile), shellSingleQuote(absExe),
		))
	} else {
		binBytes = fakeUpgradeExecBytes(t)
	}

	agent, err := NewAgent(AgentOptions{
		StateDir:               h.stateDir,
		CLIVersion:             "0.0.46",
		UpgradeSkipHostRefresh: false,
		UpgradeFetcher:         makeSignedUpgradeFetcher(targetVer, binBytes),
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Close() })
	cleanupUpgradedProcess(t, agent)

	raw, _ := json.Marshal(map[string]any{"version": targetVer})
	res, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw)
	if rpcErr != nil {
		t.Fatalf("handleNodeCLIUpgrade without Python/uv failed: %+v", rpcErr)
	}
	resMap, ok := res.(map[string]any)
	if !ok || resMap["state"] != "restarting" || resMap["version"] != targetVer {
		t.Fatalf("unexpected upgrade response: %#v", res)
	}

	stagedBin := filepath.Join(h.stateDir, "runtime", targetVer, inferyarddBinaryName(runtime.GOOS))
	if info, statErr := os.Lstat(stagedBin); statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("expected regular staged binary at %s, info=%v err=%v", stagedBin, info, statErr)
	}
	pid, ticks := agent.LastUpgradedProcess()
	if pid <= 0 {
		t.Fatalf("expected spawned upgraded PID > 0, got pid=%d ticks=%d", pid, ticks)
	}
	wantArgs := []string{"node", "connect", "--state-dir", h.stateDir}
	if got := agent.buildUpgradedAgentArgs(); !slices.Equal(got, wantArgs) {
		t.Fatalf("spawn args = %v, want %v", got, wantArgs)
	}
	if argsFile != "" {
		deadline := time.Now().Add(3 * time.Second)
		var gotArgs []string
		for time.Now().Before(deadline) {
			if data, readErr := os.ReadFile(argsFile); readErr == nil && len(strings.TrimSpace(string(data))) > 0 {
				gotArgs = strings.Split(strings.TrimRight(string(data), "\n"), "\n")
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !slices.Equal(gotArgs, wantArgs) {
			t.Fatalf("spawned process argv = %v, want %v", gotArgs, wantArgs)
		}
	}
}

func fakeUpgradeExecBytes(t *testing.T) []byte {
	t.Helper()
	if runtime.GOOS != "windows" {
		return []byte("#!/bin/sh\nsleep 30\n")
	}
	t.Setenv(sleepHelperEnv, "1")
	data, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatalf("read test executable for windows upgrade helper: %v", err)
	}
	return data
}

func TestNodeCLIUpgradeLaunchAgentHandoffOnSupersede(t *testing.T) {
	h := startPairedHubHarness(t)
	plistPath := filepath.Join(t.TempDir(), "io.inferyard.agent.plist")
	if err := os.WriteFile(plistPath, []byte("<plist version=\"1.0\"><dict/></plist>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicPrivateJSON(filepath.Join(h.stateDir, "autostart.json"), map[string]any{"mode": "launch_agent", "path": plistPath}); err != nil {
		t.Fatal(err)
	}

	const targetVer = "1.2.4"
	var mu sync.Mutex
	var handoffCalls [][]string
	oldAgent, err := NewAgent(AgentOptions{
		StateDir:               h.stateDir,
		CLIVersion:             "0.0.46",
		InitialBackoff:         15 * time.Millisecond,
		UpgradeSkipHostRefresh: true,
		UpgradeFetcher:         makeSignedUpgradeFetcher(targetVer, fakeUpgradeExecBytes(t)),
		AutostartHandoffRunner: func(_ context.Context, argv []string) error {
			mu.Lock()
			handoffCalls = append(handoffCalls, slices.Clone(argv))
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewAgent(old): %v", err)
	}
	cleanupUpgradedProcess(t, oldAgent)

	oldCtx, cancelOld := context.WithCancel(context.Background())
	oldDone := make(chan error, 1)
	oldExited := make(chan struct{})
	go func() {
		defer close(oldExited)
		oldDone <- oldAgent.Run(oldCtx)
	}()
	t.Cleanup(func() { cancelOld(); <-oldExited })
	waitDirectVersion(t, h.hub, h.nodeID, "0.0.46")

	peer, ok := h.hub.Peer(h.nodeID)
	if !ok {
		t.Fatal("expected old peer online")
	}
	var upgRes map[string]any
	if err := peer.Call(context.Background(), remote.MethodNodeCLIUpgrade, map[string]any{"version": targetVer}, &upgRes); err != nil {
		t.Fatalf("node.cli_upgrade failed: %v", err)
	}
	if upgRes["state"] != "restarting" || upgRes["version"] != targetVer {
		t.Fatalf("unexpected upgrade response: %+v", upgRes)
	}
	mu.Lock()
	preCalls := len(handoffCalls)
	mu.Unlock()
	if preCalls != 0 {
		t.Fatalf("autostart handoff must not run before supersede, got %v", handoffCalls)
	}

	replacement, err := NewAgent(AgentOptions{StateDir: h.stateDir, CLIVersion: targetVer, InitialBackoff: 15 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewAgent(replacement): %v", err)
	}
	replCtx, cancelRepl := context.WithCancel(context.Background())
	replDone := make(chan struct{})
	go func() { defer close(replDone); _ = replacement.Run(replCtx) }()
	t.Cleanup(func() { cancelRepl(); <-replDone })

	select {
	case runErr := <-oldDone:
		if runErr != nil {
			t.Fatalf("expected superseded oldAgent to exit nil, got %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for superseded oldAgent exit")
	}

	wantLint := []string{"plutil", "-lint", plistPath}
	uid := os.Getuid()
	quoted := shellSingleQuote(plistPath)
	wantReload := []string{"/bin/sh", "-c", fmt.Sprintf(
		"trap '' TERM HUP; launchctl bootout gui/%d %s >/dev/null 2>&1 || true; launchctl bootstrap gui/%d %s",
		uid, quoted, uid, quoted,
	)}
	mu.Lock()
	gotCalls := slices.Clone(handoffCalls)
	mu.Unlock()
	if len(gotCalls) != 2 || !slices.Equal(gotCalls[0], wantLint) || !slices.Equal(gotCalls[1], wantReload) {
		t.Fatalf("handoff calls = %#v, want [%#v, %#v]", gotCalls, wantLint, wantReload)
	}

	// Verify plutil -lint failure aborts launchctl reload, and systemd_user runs daemon-reload + restart.
	var lintFailCalls [][]string
	lintFailAgent := &Agent{
		opts: AgentOptions{AutostartHandoffRunner: func(_ context.Context, argv []string) error {
			lintFailCalls = append(lintFailCalls, slices.Clone(argv))
			return errors.New("invalid plist")
		}},
		pendingHandoff: &pendingAutostartHandoff{mode: "launch_agent", path: plistPath},
	}
	lintFailAgent.finalizeUpgradeAutostartHandoff()
	if len(lintFailCalls) != 1 || !slices.Equal(lintFailCalls[0], wantLint) {
		t.Fatalf("failed plutil -lint must skip launchctl reload, got %#v", lintFailCalls)
	}

	var systemdCalls [][]string
	systemdAgent := &Agent{
		opts: AgentOptions{AutostartHandoffRunner: func(_ context.Context, argv []string) error {
			systemdCalls = append(systemdCalls, slices.Clone(argv))
			return nil
		}},
		pendingHandoff: &pendingAutostartHandoff{mode: "systemd_user", path: "/home/u/.config/systemd/user/inferyard-agent.service"},
	}
	systemdAgent.finalizeUpgradeAutostartHandoff()
	wantDaemonReload := []string{"systemctl", "--user", "daemon-reload"}
	wantRestart := []string{"systemctl", "--user", "restart", "inferyard-agent.service"}
	if len(systemdCalls) != 2 || !slices.Equal(systemdCalls[0], wantDaemonReload) || !slices.Equal(systemdCalls[1], wantRestart) {
		t.Fatalf("systemd handoff calls = %#v, want [%#v, %#v]", systemdCalls, wantDaemonReload, wantRestart)
	}
}

func TestNodeCLIUpgradePrimaryR2AndGitHubFallback(t *testing.T) {
	const targetVer = "1.2.4"
	asset := officialInferyarddAssetName(targetVer, runtime.GOOS, runtime.GOARCH)
	cands := officialInferyarddReleaseURLCandidates(targetVer, asset)
	if len(cands) != 2 || !strings.HasPrefix(cands[0].sumsURL, officialPrimaryReleaseBaseURL+"/") ||
		!strings.HasPrefix(cands[1].sumsURL, officialReleaseBaseURL+"/") {
		t.Fatalf("unexpected release URL candidates: %+v", cands)
	}
	r2, gh := cands[0], cands[1]
	goodBin := []byte("verified-inferyardd-payload")
	goodSum := sha256.Sum256(goodBin)
	goodSums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(goodSum[:]), asset))
	badSums := []byte(fmt.Sprintf("%s  %s\n", strings.Repeat("0", 64), asset))

	cases := []struct {
		name       string
		r2SumsErr  error
		r2BinErr   error
		r2BadSums  bool
		cancelOnR2 bool
		failGH     bool
		wantCode   string
		wantURLs   []string
	}{
		{"primary_r2_succeeds_without_fallback", nil, nil, false, false, false, "", []string{r2.sumsURL, r2.binURL}},
		{"r2_http_404_falls_back_to_github", &remote.RPCError{Code: "cli_upgrade_failed", Message: "download returned HTTP 404"}, nil, false, false, false, "", []string{r2.sumsURL, gh.sumsURL, gh.binURL}},
		{"r2_binary_http_500_falls_back_to_github", nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "download returned HTTP 500"}, false, false, false, "", []string{r2.sumsURL, r2.binURL, gh.sumsURL, gh.binURL}},
		{"r2_network_error_falls_back_to_github", errors.New("dial tcp: connection refused"), nil, false, false, false, "", []string{r2.sumsURL, gh.sumsURL, gh.binURL}},
		{"r2_checksum_mismatch_falls_back_to_github", nil, nil, true, false, false, "", []string{r2.sumsURL, r2.binURL, gh.sumsURL, gh.binURL}},
		{"both_fail_returns_fallback_error", errors.New("r2 offline"), nil, false, false, true, "cli_upgrade_failed", []string{r2.sumsURL, gh.sumsURL}},
		{"context_cancelled_skips_fallback", context.Canceled, nil, false, true, false, "cancelled", []string{r2.sumsURL}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var gotURLs []string
			agent := &Agent{opts: AgentOptions{UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
				gotURLs = append(gotURLs, rawURL)
				switch rawURL {
				case r2.sumsURL:
					if tc.cancelOnR2 {
						cancel()
					}
					if tc.r2SumsErr != nil {
						return nil, tc.r2SumsErr
					}
					if tc.r2BadSums {
						return badSums, nil
					}
					return goodSums, nil
				case r2.binURL:
					if tc.r2BinErr != nil {
						return nil, tc.r2BinErr
					}
					return goodBin, nil
				case gh.sumsURL:
					if tc.failGH {
						return nil, &remote.RPCError{Code: "cli_upgrade_failed", Message: "github HTTP 503"}
					}
					return goodSums, nil
				case gh.binURL:
					return goodBin, nil
				default:
					return nil, fmt.Errorf("unexpected url %s", rawURL)
				}
			}}}
			gotBin, rpcErr := agent.downloadVerifiedUpgradeBinary(ctx, targetVer, "")
			if !slices.Equal(gotURLs, tc.wantURLs) {
				t.Fatalf("fetched URLs = %v, want %v", gotURLs, tc.wantURLs)
			}
			if tc.wantCode != "" {
				if rpcErr == nil || rpcErr.Code != tc.wantCode {
					t.Fatalf("err = %+v, want code %q", rpcErr, tc.wantCode)
				}
				return
			}
			if rpcErr != nil || string(gotBin) != string(goodBin) {
				t.Fatalf("downloadVerifiedUpgradeBinary = (%q, %+v), want good binary", string(gotBin), rpcErr)
			}
		})
	}
}
