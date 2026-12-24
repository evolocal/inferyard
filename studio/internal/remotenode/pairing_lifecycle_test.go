package remotenode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestNormalizationCredentialsAndWindowsACLs(t *testing.T) {
	if c, err := NormalizePairCode(" 123-456 "); err != nil || c != "123456" {
		t.Fatalf("NormalizePairCode: %q %v", c, err)
	}
	if _, err := NormalizePairCode("12ab56"); err == nil {
		t.Fatalf("expected invalid pair code error")
	}
	fpHex := strings.Repeat("ab", 32)
	if fp, err := NormalizeFingerprint(strings.ToUpper(fpHex[:4]) + ":" + fpHex[4:]); err != nil || fp != fpHex {
		t.Fatalf("NormalizeFingerprint: %q %v", fp, err)
	}
	if _, err := NormalizeFingerprint("deadbeef"); err == nil {
		t.Fatalf("expected short fingerprint error")
	}
	if addrs, err := NormalizeHubAddrsInput([]string{"127.0.0.1:48855, 127.0.0.1:48855", "[::1]:48856"}); err != nil || len(addrs) != 2 {
		t.Fatalf("NormalizeHubAddrsInput: %v %v", addrs, err)
	}
	if _, err := NormalizeHubAddrsInput([]string{"https://127.0.0.1:48855"}); err == nil {
		t.Fatalf("expected scheme in hub addr to fail")
	}
	if sid, err := ParseWindowsSIDOutput(`"HOST\alice","S-1-5-21-1000"` + "\r\n"); err != nil || sid != "S-1-5-21-1000" {
		t.Fatalf("ParseWindowsSIDOutput: %q %v", sid, err)
	}
	if argv, err := WindowsACLCommand(`C:\state`, "S-1-5-21-1000", true); err != nil || argv[0] != "icacls" || argv[4] != "*S-1-5-21-1000:(OI)(CI)F" {
		t.Fatalf("WindowsACLCommand: %v %v", argv, err)
	}

	// Issue real credentials via remote.Hub to test SavePairing, SPKI pinning, duplicate refusal & Windows ACL rollback.
	hub := startTestHub(t)
	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: 30 * time.Second})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	go func() {
		for range 100 {
			if reqs := hub.PendingPairingRequests(); len(reqs) > 0 {
				_, _ = hub.DecidePairing(remote.PairingDecision{RequestID: reqs[0].RequestID, Option: remote.PairingApprove})
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	stateDir := t.TempDir()
	res, err := Join(context.Background(), JoinOptions{Code: sess.Code, Hubs: []string{hub.Addr()}, CASha256: hub.CASha256(), StateDir: stateDir, NoAutostart: true})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	creds, err := LoadCredentials(stateDir)
	if err != nil || creds.Config.NodeID != res.NodeID {
		t.Fatalf("LoadCredentials: creds=%+v err=%v", creds, err)
	}
	// Tampering ca_sha256 pin must fail LoadCredentials.
	badCfg := creds.Config
	badCfg.CASha256 = strings.Repeat("00", 32)
	_ = writeAtomicPrivateJSON(filepath.Join(stateDir, configFileName), badCfg)
	if _, err := LoadCredentials(stateDir); err == nil {
		t.Fatalf("expected SPKI pin mismatch error on LoadCredentials")
	}
	// Restore and verify SavePairing rejects duplicate credentials & rolls back on Windows ACL error.
	_ = writeAtomicPrivateJSON(filepath.Join(stateDir, configFileName), creds.Config)
	caPEM, _ := os.ReadFile(filepath.Join(stateDir, caCertFileName))
	certPEM, _ := os.ReadFile(filepath.Join(stateDir, clientCertFileName))
	keyPEM, _ := os.ReadFile(filepath.Join(stateDir, clientKeyFileName))
	resp := PairingResponse{OK: true, Decision: "approve", NodeID: res.NodeID, CACertPEM: string(caPEM), ClientCertPEM: string(certPEM), ClientKeyPEM: string(keyPEM), HubAddrs: []string{hub.Addr()}}
	if _, err := SavePairing(stateDir, resp, hub.CASha256(), "none"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected os.ErrExist on duplicate SavePairing, got %v", err)
	}
	aclFailDir := filepath.Join(t.TempDir(), "acl-fail")
	var calls int
	_, err = SavePairing(aclFailDir, resp, hub.CASha256(), "none", savePairingConfig{
		goos: "windows", sid: "S-1-5-21-999",
		runner: func(_ context.Context, _ []string) ([]byte, error) {
			calls++
			if calls == 3 {
				return nil, errors.New("icacls failed")
			}
			return nil, nil
		},
	})
	if err == nil {
		t.Fatalf("expected Windows ACL failure")
	}
	for _, name := range secretCredentialNames {
		if _, sErr := os.Lstat(filepath.Join(aclFailDir, name)); !errors.Is(sErr, os.ErrNotExist) {
			t.Fatalf("rollback left credential file %s", name)
		}
	}
}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "node" {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLANDiscoveryHTTPPairInfoAndJoinReject(t *testing.T) {
	hub, err := remote.NewHub(remote.HubConfig{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0", CandidateHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	defer hub.Close()
	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: 30 * time.Second})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	udpAddr := hub.(interface{ UDPAddr() string }).UDPAddr()
	_, portStr, _ := net.SplitHostPort(udpAddr)
	var udpPort int
	_, _ = fmt.Sscanf(portStr, "%d", &udpPort)

	// 1. UDP LAN discovery verifies HMAC offer and returns hub address + CA SHA-256.
	disc, err := DiscoverHubLAN(context.Background(), sess.Code, DiscoverOptions{Port: udpPort, Timeout: 2 * time.Second, Targets: []string{udpAddr}})
	if err != nil || disc.CASha256 != hub.CASha256() || len(disc.HubAddrs) == 0 {
		t.Fatalf("DiscoverHubLAN: %+v err=%v", disc, err)
	}
	if _, err := DiscoverHubLAN(context.Background(), "000000", DiscoverOptions{Port: udpPort, Timeout: 300 * time.Millisecond, Targets: []string{udpAddr}}); err == nil {
		t.Fatalf("expected wrong code discovery timeout")
	}

	// 2. HTTP /pair-info fallback negotiates CA SHA-256 without explicit pin.
	info, err := FetchPairInfo(context.Background(), []string{hub.Addr()}, sess.Code, 2*time.Second)
	if err != nil || info.CASha256 != hub.CASha256() {
		t.Fatalf("FetchPairInfo: %+v err=%v", info, err)
	}

	// 3. Join with reject decision returns PairingError{Reason:"pair_rejected"} and writes no creds.
	joinDone := make(chan struct{})
	defer close(joinDone)
	go func() {
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			if reqs := hub.PendingPairingRequests(); len(reqs) > 0 {
				_, _ = hub.DecidePairing(remote.PairingDecision{RequestID: reqs[0].RequestID, Option: remote.PairingReject})
				return
			}
			select {
			case <-joinDone:
				return
			case <-ticker.C:
			}
		}
	}()
	rejDir := filepath.Join(t.TempDir(), "rejected")
	_, err = Join(context.Background(), JoinOptions{Code: sess.Code, Hubs: []string{hub.Addr()}, StateDir: rejDir, NoAutostart: true})
	var pe *PairingError
	if !errors.As(err, &pe) || pe.Reason != "pair_rejected" {
		t.Fatalf("expected pair_rejected, got %v", err)
	}
	if _, sErr := os.Stat(filepath.Join(rejDir, configFileName)); !errors.Is(sErr, os.ErrNotExist) {
		t.Fatalf("rejected join must not write credentials")
	}
}

func TestAutostartRenderInstallAndUninstall(t *testing.T) {
	stateDir := t.TempDir()
	cmd := []string{"/opt/bin/inferyardd", "node", "connect", "--state-dir", "/tmp/a & b"}
	plist, err := RenderLaunchAgentPlist(stateDir, cmd)
	if err != nil || !strings.Contains(string(plist), "&amp;") || !strings.Contains(string(plist), LaunchAgentLabel) {
		t.Fatalf("RenderLaunchAgentPlist: %s err=%v", plist, err)
	}
	unit, err := RenderSystemdUnit("/tmp/node%1", []string{"/usr/bin/inferyardd", "$HOME", "100%"})
	if err != nil || !strings.Contains(unit, `"$$HOME"`) || !strings.Contains(unit, `"100%%"`) || !strings.Contains(unit, "WorkingDirectory=/tmp/node%%1") {
		t.Fatalf("RenderSystemdUnit: %s err=%v", unit, err)
	}
	if _, err := RenderSystemdUnit("relative/dir", cmd); err == nil {
		t.Fatalf("expected relative WorkingDirectory to fail")
	}
	fb, err := RenderFallbackScript(stateDir, []string{"/bin/inferyardd", "a'b"})
	if err != nil || !strings.Contains(fb, `'a'\''b'`) {
		t.Fatalf("RenderFallbackScript: %s err=%v", fb, err)
	}
	winCmd, err := WindowsRunCommand(stateDir, "", []string{`C:\Program Files\inferyardd.exe`, `--arg="x"`})
	if err != nil || winCmd[0] != "reg" || !strings.Contains(winCmd[8], `\"x\"`) {
		t.Fatalf("WindowsRunCommand: %v err=%v", winCmd, err)
	}

	var ran [][]string
	runner := func(_ context.Context, argv []string) ([]byte, error) { ran = append(ran, argv); return nil, nil }
	uid := 501
	// Darwin install + marker + uninstall
	laDir := filepath.Join(t.TempDir(), "LaunchAgents")
	dm := &AutostartManager{StateDir: stateDir, GOOS: "darwin", UID: &uid, Runner: runner, Directories: map[string]string{"launch_agents": laDir}}
	dRes, err := dm.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmd})
	if err != nil || dRes.Mode != "launch_agent" || !isPlainRegularFile(dRes.Path) {
		t.Fatalf("darwin Install: %+v err=%v", dRes, err)
	}
	if err := WriteAutostartMarker(stateDir, dRes); err != nil {
		t.Fatalf("WriteAutostartMarker: %v", err)
	}
	if doc, ok := readAutostartMarkerMap(nil, stateDir); !ok || doc["mode"] != "launch_agent" {
		t.Fatalf("readAutostartMarkerMap: %+v ok=%v", doc, ok)
	}
	if _, err := dm.Uninstall(context.Background(), true); err != nil || isPlainRegularFile(dRes.Path) {
		t.Fatalf("darwin Uninstall failed: err=%v", err)
	}

	// Linux systemd + fallback install (ResolveStateDir uses host filepath.Abs, which yields drive-prefixed paths on Windows).
	if runtime.GOOS != "windows" {
		sdDir := filepath.Join(t.TempDir(), "systemd")
		hasSD := true
		lm := &AutostartManager{StateDir: stateDir, GOOS: "linux", HasSystemd: &hasSD, Runner: runner, Directories: map[string]string{"systemd": sdDir}}
		if res, err := lm.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmd}); err != nil || res.Mode != "systemd_user" {
			t.Fatalf("linux systemd Install: %+v err=%v", res, err)
		}
		hasSD = false
		fbDir := filepath.Join(t.TempDir(), "fb")
		lm.HasSystemd, lm.Directories = &hasSD, map[string]string{"fallback": fbDir}
		if res, err := lm.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmd}); err != nil || res.Mode != "background_script" {
			t.Fatalf("linux fallback Install: %+v err=%v", res, err)
		}
	}

	// Windows registry + spawner
	wm := &AutostartManager{
		StateDir: stateDir, GOOS: "windows", Runner: runner,
		Spawner: func(_ string, _ []string) (int, error) { return 4242, nil },
	}
	wRes, err := wm.Install(context.Background(), AutostartInstallOptions{Activate: true, Command: cmd})
	if err != nil || wRes.Mode != "registry_run" || wRes.PID == nil || *wRes.PID != 4242 {
		t.Fatalf("windows Install: %+v err=%v", wRes, err)
	}
	if len(ran) == 0 {
		t.Fatalf("expected autostart commands to run")
	}
}

func TestNodeCLIUpgradeVerificationGuardsAndHandoff(t *testing.T) {
	// URL trust & SHA256SUMS parsing
	if validateTrustedUpgradeURL("https://updates.evolocal.ai/releases/v1.0.0/SHA256SUMS") != nil {
		t.Fatalf("expected trusted primary URL to pass")
	}
	for _, bad := range []string{"http://updates.evolocal.ai/x", "https://evil.example/x", "https://user@github.com/x", "https://github.com/a\nb"} {
		if rpcErr := validateTrustedUpgradeURL(bad); rpcErr == nil || rpcErr.Code != "untrusted_download_host" {
			t.Fatalf("expected untrusted_download_host for %q, got %+v", bad, rpcErr)
		}
	}
	goodHash := strings.Repeat("a", 64)
	if h, err := parseUpgradeSHA256Sums([]byte(goodHash+"  *./bin-x\n"), "bin-x"); err != nil || h != goodHash {
		t.Fatalf("parseUpgradeSHA256Sums: %q %+v", h, err)
	}
	if _, err := parseUpgradeSHA256Sums([]byte(goodHash+"  bin-x\n"+strings.Repeat("b", 64)+"  bin-x\n"), "bin-x"); err == nil || err.Code != "runtime_checksum_mismatch" {
		t.Fatalf("expected conflicting checksum error, got %+v", err)
	}
	if _, err := parseUpgradeSHA256Sums([]byte{0xff, 0xfe}, "bin-x"); err == nil || err.Code != "runtime_checksum_mismatch" {
		t.Fatalf("expected invalid UTF-8 error, got %+v", err)
	}

	// Symlink refusal in stageUpgradeBinary
	if runtime.GOOS != "windows" {
		symState := t.TempDir()
		_ = os.Symlink(t.TempDir(), filepath.Join(symState, "runtime"))
		if _, err := stageUpgradeBinary(symState, "1.2.3", []byte("bin")); err == nil || err.Code != "runtime_symlink_refused" {
			t.Fatalf("expected runtime_symlink_refused, got %+v", err)
		}
	}

	// End-to-end handleNodeCLIUpgrade: primary R2 fails -> GitHub fallback -> spawns self-exiting binary -> autostart handoff.
	hub := startTestHub(t)
	stateDir := t.TempDir()
	pairTestNode(t, hub, stateDir)
	binContent := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		if exe, err := os.Executable(); err == nil {
			binContent, _ = os.ReadFile(exe)
		}
	}
	sum := sha256.Sum256(binContent)
	assetName := fmt.Sprintf("inferyardd-v2.0.0-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	sumsPayload := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName))

	var mu sync.Mutex
	var fetchedURLs []string
	var handoffCmds [][]string
	failChecksum := true
	agent, err := NewAgent(AgentOptions{
		StateDir: stateDir, CLIVersion: "1.0.0", UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			mu.Lock()
			fetchedURLs = append(fetchedURLs, rawURL)
			bad := failChecksum
			mu.Unlock()
			if strings.HasPrefix(rawURL, officialPrimaryReleaseBaseURL) {
				return nil, errors.New("primary R2 unavailable")
			}
			if strings.HasSuffix(rawURL, "/SHA256SUMS") {
				return sumsPayload, nil
			}
			if bad {
				return []byte("corrupted"), nil
			}
			return binContent, nil
		},
		AutostartHandoffRunner: func(_ context.Context, argv []string) error {
			mu.Lock()
			handoffCmds = append(handoffCmds, slices.Clone(argv))
			mu.Unlock()
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer agent.Close()

	// Invalid semver rejected
	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"not-semver"}`)); rpcErr == nil || rpcErr.Code != "invalid_params" {
		t.Fatalf("expected invalid version error, got %+v", rpcErr)
	}
	// Active job blocks upgrade with run_active
	agent.jobsPreparing = 1
	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"2.0.0"}`)); rpcErr == nil || rpcErr.Code != "run_active" {
		t.Fatalf("expected run_active guard, got %+v", rpcErr)
	}
	agent.jobsPreparing = 0

	// Checksum mismatch fails cleanly and releases upgrading guard
	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"2.0.0"}`)); rpcErr == nil || rpcErr.Code != "runtime_checksum_mismatch" {
		t.Fatalf("expected runtime_checksum_mismatch, got %+v", rpcErr)
	}

	// Write a fake systemd_user autostart marker to verify finalizeUpgradeAutostartHandoff
	_ = WriteAutostartMarker(stateDir, AutostartResult{Mode: "systemd_user", Path: "/etc/systemd/user/inferyard-agent.service"})

	mu.Lock()
	failChecksum = false
	mu.Unlock()
	res, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"v2.0.0"}`))
	if rpcErr != nil {
		t.Fatalf("handleNodeCLIUpgrade failed: %+v", rpcErr)
	}
	if m, _ := res.(map[string]any); m["state"] != "restarting" || m["version"] != "2.0.0" {
		t.Fatalf("unexpected upgrade response: %+v", res)
	}
	pid, _ := agent.LastUpgradedProcess()
	if pid <= 0 {
		t.Fatalf("expected upgraded PID > 0")
	}
	t.Cleanup(func() {
		if proc, pErr := os.FindProcess(int(pid)); pErr == nil && proc != nil {
			_, _ = proc.Wait()
		}
		if runtime.GOOS == "windows" {
			staged := filepath.Join(stateDir, "runtime", "2.0.0", "inferyardd.exe")
			for range 50 {
				if err := os.Remove(staged); err == nil || os.IsNotExist(err) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
	agent.finalizeUpgradeAutostartHandoff()
	mu.Lock()
	defer mu.Unlock()
	if len(handoffCmds) != 2 || handoffCmds[0][0] != "systemctl" || handoffCmds[1][2] != "restart" {
		t.Fatalf("unexpected autostart handoff commands: %+v", handoffCmds)
	}
	if !slices.ContainsFunc(fetchedURLs, func(u string) bool { return strings.HasPrefix(u, officialReleaseBaseURL) }) {
		t.Fatalf("expected fallback to GitHub release URL: %v", fetchedURLs)
	}
}

func TestAgentSelfUpgradePreservesPrimaryAndFallbackErrors(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	pairTestNode(t, hub, stateDir)
	agent, err := NewAgent(AgentOptions{
		StateDir: stateDir, CLIVersion: "1.0.0", UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			if strings.HasPrefix(rawURL, officialPrimaryReleaseBaseURL) {
				return nil, errors.New("r2 tls handshake timeout")
			}
			return nil, errors.New("github dial tcp timeout")
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer agent.Close()

	_, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"2.0.0"}`))
	if rpcErr == nil || rpcErr.Code != "cli_upgrade_failed" {
		t.Fatalf("expected cli_upgrade_failed, got %+v", rpcErr)
	}
	if !strings.Contains(rpcErr.Message, "r2 tls handshake timeout") || !strings.Contains(rpcErr.Message, "github dial tcp timeout") {
		t.Fatalf("expected both primary and fallback error causes in message, got %q", rpcErr.Message)
	}

	// Signed CDN redirect query parameters must be stripped from *url.Error before returning RPC messages.
	agentSigned, err := NewAgent(AgentOptions{
		StateDir: stateDir, CLIVersion: "1.0.0", UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			if strings.HasPrefix(rawURL, officialPrimaryReleaseBaseURL) {
				return nil, &url.Error{Op: "Get", URL: rawURL + "?token=primary-secret", Err: errors.New("primary 503")}
			}
			return nil, &url.Error{
				Op:  "Get",
				URL: "https://release-assets.githubusercontent.com/download?sig=SECRET&jwt=" + strings.Repeat("X", 600),
				Err: errors.New("cdn connection failed"),
			}
		},
	})
	if err != nil {
		t.Fatalf("NewAgent(signed): %v", err)
	}
	defer agentSigned.Close()

	_, signedErr := agentSigned.handleNodeCLIUpgrade(context.Background(), json.RawMessage(`{"version":"2.0.0"}`))
	if signedErr == nil || signedErr.Code != "cli_upgrade_failed" {
		t.Fatalf("expected cli_upgrade_failed, got %+v", signedErr)
	}
	for _, secret := range []string{"primary-secret", "sig=SECRET", "jwt=XXX"} {
		if strings.Contains(signedErr.Message, secret) {
			t.Fatalf("upgrade error leaked query parameter %q in %q", secret, signedErr.Message)
		}
	}
	if !strings.Contains(signedErr.Message, "primary 503") || !strings.Contains(signedErr.Message, "cdn connection failed") || !strings.Contains(signedErr.Message, "release-assets.githubusercontent.com") {
		t.Fatalf("expected sanitized host and both error causes, got %q", signedErr.Message)
	}
}
