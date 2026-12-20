package remotenode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func TestNodeCLIUpgradeRejectsInvalidParams(t *testing.T) {
	invalidVersions := []any{
		nil, "", "   ", "abc", "1.2", "1.2.3-rc1", "1.2.3+meta", "../1.2.3", "v1.2.3/foo", 123,
	}
	for _, badVer := range invalidVersions {
		raw, _ := json.Marshal(map[string]any{"version": badVer})
		if _, _, rpcErr := parseUpgradeParams(raw); rpcErr == nil || rpcErr.Code != "invalid_params" {
			t.Fatalf("parseUpgradeParams(version=%#v) = %+v, want invalid_params", badVer, rpcErr)
		}
	}

	invalidProxies := []any{
		123,
		true,
		"ftp://proxy.test:8080",
		"socks5://proxy.test:1080",
		"http://user:pass@proxy.test:8080",
		"http://proxy.test:8080/path",
		"http://proxy.test:8080?x=1",
		"http://proxy.test:8080#frag",
		"http://proxy.test:8080\r\n",
		"http://proxy.test:",
		"http://proxy.test:70000",
	}
	for _, badProxy := range invalidProxies {
		raw, _ := json.Marshal(map[string]any{"version": "1.2.4", "proxy_origin": badProxy})
		if _, _, rpcErr := parseUpgradeParams(raw); rpcErr == nil || rpcErr.Code != "invalid_params" {
			t.Fatalf("parseUpgradeParams(proxy=%#v) = %+v, want invalid_params", badProxy, rpcErr)
		}
	}

	rawValid, _ := json.Marshal(map[string]any{
		"version":      "v1.2.4",
		"proxy_origin": "http://PROXY.TEST:7890/",
	})
	ver, proxy, rpcErr := parseUpgradeParams(rawValid)
	if rpcErr != nil || ver != "1.2.4" || proxy != "http://proxy.test:7890" {
		t.Fatalf("parseUpgradeParams(valid) = (%q, %q, %+v)", ver, proxy, rpcErr)
	}

	rawEmptyProxy, _ := json.Marshal(map[string]any{"version": "0.0.46", "proxy_origin": ""})
	ver, proxy, rpcErr = parseUpgradeParams(rawEmptyProxy)
	if rpcErr != nil || ver != "0.0.46" || proxy != "" {
		t.Fatalf("parseUpgradeParams(empty proxy) = (%q, %q, %+v)", ver, proxy, rpcErr)
	}
}

func TestNodeCLIUpgradeUntrustedHostAndRedirectRejection(t *testing.T) {
	badURLs := []string{
		"",
		"http://updates.evolocal.ai/releases/v1.2.4/SHA256SUMS",
		"https://user:pass@updates.evolocal.ai/releases/v1.2.4/SHA256SUMS",
		"https://updates.evolocal.ai.evil.com/SHA256SUMS",
		"http://github.com/evolocal/inferyard/releases/download/v1.2.4/SHA256SUMS",
		"https://user:pass@github.com/evolocal/inferyard/releases/download/v1.2.4/SHA256SUMS",
		"https://evil.example.com/SHA256SUMS",
		"https://github.com.evil.com/SHA256SUMS",
		"https://github.com/a\r\nb",
	}
	for _, raw := range badURLs {
		if _, rpcErr := validateTrustedUpgradeURL(raw); rpcErr == nil || rpcErr.Code != "untrusted_download_host" {
			t.Fatalf("validateTrustedUpgradeURL(%q) = %+v, want untrusted_download_host", raw, rpcErr)
		}
	}
	for _, host := range []string{
		"updates.evolocal.ai",
		"github.com",
		"api.github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com",
		"github-releases.githubusercontent.com",
	} {
		if _, rpcErr := validateTrustedUpgradeURL("https://" + host + "/file"); rpcErr != nil {
			t.Fatalf("expected trusted host %s allowed, got %+v", host, rpcErr)
		}
	}

	// Real TLS redirect test: github.com -> evil.example.com must be rejected;
	// github.com -> objects.githubusercontent.com must succeed.
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(k, "")
	}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-evil":
			http.Redirect(w, r, "https://evil.example.com/payload", http.StatusFound)
		case "/redirect-trusted":
			http.Redirect(w, r, "https://objects.githubusercontent.com/payload", http.StatusFound)
		case "/payload":
			_, _ = w.Write([]byte("trusted-payload"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	baseTransport := ts.Client().Transport.(*http.Transport).Clone()
	baseTransport.TLSClientConfig.InsecureSkipVerify = true
	baseTransport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ts.Listener.Addr().String())
	}

	for _, evilURL := range []string{
		"https://github.com/redirect-evil",
		"https://updates.evolocal.ai/redirect-evil",
	} {
		_, err := fetchTrustedUpgradeBytesWithTransport(context.Background(), evilURL, "", baseTransport)
		var rpcErr *remote.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != "untrusted_download_host" {
			t.Fatalf("expected untrusted_download_host on evil redirect from %s, got %v", evilURL, err)
		}
	}

	for _, okURL := range []string{
		"https://github.com/redirect-trusted",
		"https://updates.evolocal.ai/redirect-trusted",
		"https://updates.evolocal.ai/payload",
	} {
		got, err := fetchTrustedUpgradeBytesWithTransport(context.Background(), okURL, "", baseTransport)
		if err != nil || string(got) != "trusted-payload" {
			t.Fatalf("trusted fetch %s failed: got=%q err=%v", okURL, string(got), err)
		}
	}
}

func TestNodeCLIUpgradeChecksumMismatchAndConflictingSumsFailClosed(t *testing.T) {
	h := startPairedHubHarness(t)
	const targetVer = "1.2.4"
	asset := officialInferyarddAssetName(targetVer, runtime.GOOS, runtime.GOARCH)
	candidates := officialInferyarddReleaseURLCandidates(targetVer, asset)

	goodBytes := []byte("real-binary-payload")
	goodSum := sha256.Sum256(goodBytes)
	goodHex := hex.EncodeToString(goodSum[:])
	badHex := strings.Repeat("a", 64)

	// 1. Checksum mismatch across all sources must fail closed without creating staged binary.
	var fetchedURLs []string
	agentMismatch, err := NewAgent(AgentOptions{
		StateDir:               h.stateDir,
		CLIVersion:             "0.0.45",
		UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			fetchedURLs = append(fetchedURLs, rawURL)
			for _, c := range candidates {
				switch rawURL {
				case c.sumsURL:
					return []byte(fmt.Sprintf("%s  ./%s\n", badHex, asset)), nil
				case c.binURL:
					return goodBytes, nil
				}
			}
			return nil, fmt.Errorf("unexpected url %s", rawURL)
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agentMismatch.Close() })
	raw, _ := json.Marshal(map[string]any{"version": targetVer})
	_, rpcErr := agentMismatch.handleNodeCLIUpgrade(context.Background(), raw)
	if rpcErr == nil || rpcErr.Code != "runtime_checksum_mismatch" {
		t.Fatalf("expected runtime_checksum_mismatch, got %+v", rpcErr)
	}
	if len(fetchedURLs) != len(candidates)*2 {
		t.Fatalf("expected primary+fallback checksum attempts (%d calls), got %v", len(candidates)*2, fetchedURLs)
	}
	if _, statErr := os.Lstat(filepath.Join(h.stateDir, "runtime", targetVer)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("staged dir must not be written on checksum mismatch, statErr=%v", statErr)
	}

	// 2. Conflicting duplicate entries in SHA256SUMS must be rejected.
	conflicting := fmt.Sprintf("%s  *%s\r\n%s  ./%s\r\n", goodHex, asset, badHex, asset)
	if _, sumErr := parseUpgradeSHA256Sums([]byte(conflicting), asset); sumErr == nil || sumErr.Code != "runtime_checksum_mismatch" {
		t.Fatalf("expected runtime_checksum_mismatch for conflicting sums, got %+v", sumErr)
	}

	// 3. Missing asset in SHA256SUMS must fail closed.
	missing := fmt.Sprintf("# comment\n%s  other-asset\n", goodHex)
	if _, sumErr := parseUpgradeSHA256Sums([]byte(missing), asset); sumErr == nil || sumErr.Code != "cli_upgrade_failed" {
		t.Fatalf("expected cli_upgrade_failed for missing asset, got %+v", sumErr)
	}

	// 4. Valid CRLF + binary asterisk prefix parses cleanly.
	validSums := fmt.Sprintf("# release sums\r\n%s  *%s\r\n", strings.ToUpper(goodHex), asset)
	parsed, sumErr := parseUpgradeSHA256Sums([]byte(validSums), asset)
	if sumErr != nil || parsed != goodHex {
		t.Fatalf("parseUpgradeSHA256Sums valid = (%q, %+v), want %q", parsed, sumErr, goodHex)
	}
}

func TestNodeCLIUpgradeRefusesSymlinkUnderRuntime(t *testing.T) {
	outside := t.TempDir()
	stateDir := t.TempDir()
	runtimeLink := filepath.Join(stateDir, "runtime")
	if err := os.Symlink(outside, runtimeLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatalf("create runtime symlink: %v", err)
	}
	if _, rpcErr := stageUpgradeBinary(stateDir, "1.2.4", []byte("bin")); rpcErr == nil || rpcErr.Code != "runtime_symlink_refused" {
		t.Fatalf("expected runtime_symlink_refused for runtime symlink, got %+v", rpcErr)
	}
	entries, _ := os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("upgrade must not write through runtime symlink, outside=%v", entries)
	}

	// Also refuse symlink at runtime/<ver>.
	stateDir2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stateDir2, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(stateDir2, "runtime", "1.2.4")); err != nil {
		t.Fatalf("create version symlink: %v", err)
	}
	if _, rpcErr := stageUpgradeBinary(stateDir2, "1.2.4", []byte("bin")); rpcErr == nil || rpcErr.Code != "runtime_symlink_refused" {
		t.Fatalf("expected runtime_symlink_refused for version dir symlink, got %+v", rpcErr)
	}
	entries, _ = os.ReadDir(outside)
	if len(entries) != 0 {
		t.Fatalf("upgrade must not write through version symlink, outside=%v", entries)
	}
}

func TestNodeCLIUpgradeRefreshesUserLocalBinSymlinkAndPreservesUnrelated(t *testing.T) {
	if runtime.GOOS == "windows" {
		localAppData := t.TempDir()
		t.Setenv("LOCALAPPDATA", localAppData)
		destDir := filepath.Join(localAppData, "inferyard", "bin")
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}
		destPath := filepath.Join(destDir, "inferyardd.exe")
		if err := os.WriteFile(destPath, []byte("old-1.2.3"), 0o700); err != nil {
			t.Fatal(err)
		}
		refreshWindowsUserBinEntry([]byte("new-1.2.4"), true)
		got, err := os.ReadFile(destPath)
		if err != nil || string(got) != "new-1.2.4" {
			t.Fatalf("Windows user bin not refreshed: got=%q err=%v", string(got), err)
		}
		return
	}

	h := startPairedHubHarness(t)
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	// Stage fake 1.2.3 binary inside stateDir/runtime and symlink ~/.local/bin/inferyardd -> it.
	oldBin := filepath.Join(h.stateDir, "runtime", "1.2.3", "inferyardd")
	if err := os.MkdirAll(filepath.Dir(oldBin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\necho 'inferyardd 1.2.3'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	localBinDir := filepath.Join(fakeHome, ".local", "bin")
	if err := os.MkdirAll(localBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(localBinDir, "inferyardd")
	if err := os.Symlink(oldBin, linkPath); err != nil {
		t.Fatal(err)
	}

	const targetVer = "1.2.4"
	asset := officialInferyarddAssetName(targetVer, runtime.GOOS, runtime.GOARCH)
	sumsURL, binURL := officialInferyarddReleaseURLs(targetVer, asset)
	newPayload := []byte("#!/bin/sh\nif [ \"${1:-}\" = \"--version\" ]; then echo 'inferyardd 1.2.4'; exit 0; fi\nsleep 30\n")
	sum := sha256.Sum256(newPayload)
	sumsBody := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), asset))

	agent, err := NewAgent(AgentOptions{
		StateDir:      h.stateDir,
		CLIVersion:             "1.2.3",
		UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			switch rawURL {
			case sumsURL:
				return sumsBody, nil
			case binURL:
				return newPayload, nil
			default:
				return nil, fmt.Errorf("unexpected url %s", rawURL)
			}
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	t.Cleanup(func() { _ = agent.Close() })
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

	raw, _ := json.Marshal(map[string]any{"version": targetVer})
	if _, rpcErr := agent.handleNodeCLIUpgrade(context.Background(), raw); rpcErr != nil {
		t.Fatalf("handleNodeCLIUpgrade: %+v", rpcErr)
	}

	wantStaged := filepath.Join(h.stateDir, "runtime", targetVer, "inferyardd")
	gotLink, err := os.Readlink(linkPath)
	if err != nil || gotLink != wantStaged {
		t.Fatalf("~/.local/bin/inferyardd symlink = %q (err=%v), want %q", gotLink, err, wantStaged)
	}
	out, err := exec.Command(linkPath, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "1.2.4") {
		t.Fatalf("running refreshed ~/.local/bin/inferyardd --version = (%q, %v), want 1.2.4", string(out), err)
	}

	// An unrelated symlink pointing outside stateDir/runtime must NOT be touched.
	unrelatedBin := filepath.Join(t.TempDir(), "custom-inferyardd")
	if err := os.WriteFile(unrelatedBin, []byte("#!/bin/sh\necho custom\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelatedBin, linkPath); err != nil {
		t.Fatal(err)
	}
	refreshUserBinEntryBestEffort(h.stateDir, wantStaged, newPayload, true)
	gotUnrelated, err := os.Readlink(linkPath)
	if err != nil || gotUnrelated != unrelatedBin {
		t.Fatalf("unrelated symlink was modified: got %q (err=%v), want %q", gotUnrelated, err, unrelatedBin)
	}
}
