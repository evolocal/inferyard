package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNodeCLIUpgradeRejectsActiveDownload(t *testing.T) {
	h := startPairedHubHarness(t)
	var fetchCalled atomic.Bool
	agent, err := NewAgent(AgentOptions{
		StateDir:      h.stateDir,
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
	defer func() { _ = agent.Close() }()
	raw, _ := json.Marshal(map[string]any{"version": "0.0.46"})

	// 1. Mid-prepare download start blocks upgrade with run_active.
	if rpcErr := agent.beginDownloadStart(); rpcErr != nil {
		t.Fatalf("beginDownloadStart: %+v", rpcErr)
	}
	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw); rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("upgrade while download preparing = %+v, want run_active", rpcErr)
	}
	agent.endDownloadStart()

	// 2. Active in-flight download blocks upgrade with run_active.
	agent.downloads.mu.Lock()
	agent.downloads.downloads["dl-active-1"] = &downloadTask{
		record: DownloadRecord{TaskID: "dl-active-1", State: "downloading"},
	}
	agent.downloads.mu.Unlock()
	t.Cleanup(func() {
		agent.downloads.mu.Lock()
		delete(agent.downloads.downloads, "dl-active-1")
		agent.downloads.mu.Unlock()
	})

	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw); rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("upgrade while download active = %+v, want run_active", rpcErr)
	}
	if fetchCalled.Load() {
		t.Fatal("fetcher must not be called when a download is active")
	}
}

func TestUpgradeRefreshAutostartManifestPureGo(t *testing.T) {
	h := startPairedHubHarness(t)
	laDir := filepath.Join(t.TempDir(), "LaunchAgents")
	plistPath := filepath.Join(laDir, LaunchAgentFilename)
	if err := WriteAutostartMarker(h.stateDir, AutostartResult{Mode: "launch_agent", Path: plistPath}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")

	mgr := &AutostartManager{StateDir: h.stateDir, GOOS: "darwin", Directories: map[string]string{"launch_agents": laDir}}
	agent, err := NewAgent(AgentOptions{
		StateDir:                h.stateDir,
		HubAddrs:                []string{"127.0.0.1:49999", "hub-alt.local:49999"},
		UpgradeSkipHostRefresh:  false,
		AutostartRefreshManager: mgr,
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer func() { _ = agent.Close() }()

	stagedBin := filepath.Join(h.stateDir, "runtime", "1.2.5", "inferyardd")
	agent.refreshAutostartManifestBestEffort(context.Background(), stagedBin)

	rawPlist, err := os.ReadFile(plistPath)
	plistStr := string(rawPlist)
	for _, want := range []string{stagedBin, "<string>--state-dir</string>", h.stateDir, "<string>--hub</string>", "127.0.0.1:49999", "hub-alt.local:49999"} {
		if err != nil || !strings.Contains(plistStr, want) {
			t.Fatalf("refreshed plist missing %q (err=%v):\n%s", want, err, plistStr)
		}
	}
	marker, ok := readAutostartMarkerMap(agent.dbRef, h.stateDir)
	if !ok || stringField(marker, "mode") != "launch_agent" || stringField(marker, "path") != plistPath {
		t.Fatalf("unexpected autostart record in remote-agent.db: ok=%v %+v", ok, marker)
	}
}
