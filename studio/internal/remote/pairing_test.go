package remote

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func (h *testHub) beginPairingWithTTL(t *testing.T, ttl time.Duration) (PairingSession, *tls.Conn, *bufio.Reader, PairingRequest) {
	t.Helper()
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: ttl})
	must(t, err)
	conn, reader, request := h.requestPairing(t, session, "gpu-node")
	return session, conn, reader, request
}

func (h *testHub) requestPairing(t *testing.T, session PairingSession, hostname string) (*tls.Conn, *bufio.Reader, PairingRequest) {
	t.Helper()
	conn, reader := h.dialTLS(t, nil)
	_, err := io.WriteString(conn, HandshakePairPrefix+"\n")
	must(t, err)
	must(t, writeJSONLine(conn, pairHello{
		Code: session.Code, Hostname: hostname, OS: "linux", Arch: "amd64",
		Platform: "linux/amd64", CLIVersion: "1.2.3", HardwareSummary: "Test GPU",
	}))
	request := h.waitEvent(t, HubEventPairingRequested).Pairing
	if request == nil {
		t.Fatal("missing pairing request")
	}
	return conn, reader, *request
}

func TestPairingApprovalRechecksExpiry(t *testing.T) {
	h := startTestHub(t)
	_, _, reader, request := h.beginPairing(t)
	h.hub.mu.Lock()
	h.hub.pairing.session.ExpiresAt = time.Now().Add(-time.Second)
	h.hub.mu.Unlock()
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: PairingApprove}); !errors.Is(err, ErrPairingExpired) {
		t.Fatalf("approval error = %v", err)
	}
	if resp := decodePairingResponse(t, reader); resp.OK || resp.Error != "pair_rejected" {
		t.Fatalf("expired approval response = %+v", resp)
	}
	if reqs := h.hub.PendingPairingRequests(); len(reqs) != 0 {
		t.Fatalf("expired request remained pending: %+v", reqs)
	}
}

func TestPairingApprovalConsumesCodeForOtherRequests(t *testing.T) {
	h := startTestHub(t)
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	_, firstReader, first := h.requestPairing(t, session, "gpu-one")
	_, secondReader, second := h.requestPairing(t, session, "gpu-two")
	creds, err := h.hub.DecidePairing(PairingDecision{RequestID: first.RequestID, Option: PairingApprove})
	must(t, err)
	if resp := decodePairingResponse(t, firstReader); !resp.OK || resp.NodeID != creds.NodeID {
		t.Fatalf("first response = %+v", resp)
	}
	if resp := decodePairingResponse(t, secondReader); resp.OK || resp.Error != "pair_rejected" {
		t.Fatalf("second response = %+v", resp)
	}
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: second.RequestID, Option: PairingApprove}); !errors.Is(err, ErrPairingExpired) {
		t.Fatalf("second approval error = %v", err)
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("approved pairing code remained active")
	}
	if reqs := h.hub.PendingPairingRequests(); len(reqs) != 0 {
		t.Fatalf("duplicate requests remained pending: %+v", reqs)
	}
}

func TestPairingDisconnectRemovesPendingRequest(t *testing.T) {
	h := startTestHub(t)
	_, conn, _, request := h.beginPairing(t)
	must(t, conn.Close())
	if ev := h.waitEvent(t, HubEventPairingResolved); ev.Pairing == nil || ev.Pairing.RequestID != request.RequestID || ev.Reason != "peer_disconnected" {
		t.Fatalf("disconnect event = %+v", ev)
	}
	if reqs := h.hub.PendingPairingRequests(); len(reqs) != 0 {
		t.Fatalf("disconnected request remained pending: %+v", reqs)
	}
	if _, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: PairingApprove}); !errors.Is(err, ErrPairingExpired) {
		t.Fatalf("disconnected approval error = %v", err)
	}
}

func TestCandidateHostsFiltersTUNVirtualBridgeLinkLocalDownAndNormalizesMDNS(t *testing.T) {
	ifaces := []candidateInterface{
		{name: "lo0", flags: net.FlagUp | net.FlagLoopback, addrs: []string{"127.0.0.1/8"}},
		{name: "en1", flags: 0, addrs: []string{"192.168.50.9/24"}},
		{name: "docker0", flags: net.FlagUp, addrs: []string{"172.17.0.1/16"}},
		{name: "bridge100", flags: net.FlagUp, addrs: []string{"192.168.64.1/24"}},
		{name: "vEthernet (WSL (Hyper-V firewall))", flags: net.FlagUp, addrs: []string{"172.24.0.1/20"}},
		{name: "vEthernet (Default Switch)", flags: net.FlagUp, addrs: []string{"172.28.16.1/20"}},
		{name: "vEthernet (External Switch)", flags: net.FlagUp, addrs: []string{"192.168.1.105/24"}},
		{name: "en0", flags: net.FlagUp, addrs: []string{
			"198.18.0.1/30", "198.19.10.2/24", "169.254.12.34/16", "192.0.2.10/24",
			"192.168.1.105/24", "192.168.1.105/24", "100.101.2.3/32", "8.8.4.4/32", "fe80::1/64",
		}},
	}
	for _, tc := range []struct {
		name   string
		ifaces []candidateInterface
		host   string
		want   []string
	}{
		{"macOS", ifaces, "dev-mac.local.", []string{"100.101.2.3", "192.168.1.105", "8.8.4.4", "dev-mac.local"}},
		{"linux", nil, "linux-box", []string{"linux-box.local"}},
		{"fqdn", nil, "gpu01.corp.internal", []string{"gpu01.corp.internal"}},
		{"empty", nil, "", []string{"127.0.0.1"}},
	} {
		if got := collectCandidateHosts(tc.ifaces, tc.host); !slices.Equal(got, tc.want) {
			t.Fatalf("collectCandidateHosts(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHubRefreshesServerCertificateWhenCandidateHostsChange(t *testing.T) {
	h := startTestHub(t)
	h.hub.mu.Lock()
	h.hub.cfg.CandidateHosts = []string{"127.0.0.1", "localhost", "gpu-dynamic.local"}
	h.hub.mu.Unlock()
	conn, err := tls.Dial("tcp", h.hub.Addr(), &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: h.hub.ca.pool, ServerName: "gpu-dynamic.local",
	})
	must(t, err)
	_ = conn.Close()
}

func TestPairingSessionLocksOutAfterRepeatedInvalidAttempts(t *testing.T) {
	h := startTestHub(t)
	session, err := h.hub.StartPairingSession(context.Background(), PairingSessionOptions{TTL: time.Minute})
	must(t, err)
	if !strings.HasPrefix(session.CLICommand, "inferyardd node join ") || !strings.Contains(session.CLICommand, "--ca-sha256 "+session.CASha256) {
		t.Fatalf("explicit --hub CLICommand must use inferyardd node join and pin --ca-sha256, got %q", session.CLICommand)
	}
	handler := h.hub.joinHTTPHandler()
	hit404 := func(path string) {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", path, rec.Code)
		}
	}
	for range maxPairingFailures + 2 {
		hit404("/favicon.ico")
	}
	if _, ok := h.hub.ActivePairingSession(); !ok {
		t.Fatal("malformed HTTP path unexpectedly invalidated pairing session")
	}

	wrongCode := "000000"
	if session.Code == wrongCode {
		wrongCode = "000001"
	}
	dupMAC := strings.Repeat("0", 64)
	for range maxPairingFailures + 5 {
		if _, ok := h.hub.verifyAndBuildDiscoveryOffer("0123456789abcdef0123456789abcdef", dupMAC); ok {
			t.Fatal("forged discovery MAC unexpectedly succeeded")
		}
	}
	if _, ok := h.hub.ActivePairingSession(); !ok {
		t.Fatal("retransmitted identical failed probe unexpectedly locked out pairing session")
	}

	for range maxPairingFailures - 3 {
		hit404("/" + wrongCode)
	}
	if _, ok := h.hub.verifyAndBuildDiscoveryOffer("fedcba9876543210fedcba9876543210", dupMAC); ok {
		t.Fatal("forged discovery MAC unexpectedly succeeded")
	}
	if _, ok := h.hub.validPairingCode(wrongCode); ok {
		t.Fatal("wrong TLS pairing code unexpectedly succeeded")
	}
	if _, ok := h.hub.ActivePairingSession(); ok {
		t.Fatal("pairing session stayed active after exceeding maxPairingFailures")
	}
	hit404("/" + session.Code)
}

func TestPairingApprovalAfterHandshakeDeadlineSucceeds(t *testing.T) {
	h := startTestHub(t)
	h.hub.handshakeTTL = 250 * time.Millisecond
	_, _, reader, request := h.beginPairingWithTTL(t, 10*time.Second)
	if wait := time.Until(request.RequestedAt.Add(h.hub.handshakeTTL)) + 50*time.Millisecond; wait > 0 {
		time.Sleep(wait)
	}
	creds, err := h.hub.DecidePairing(PairingDecision{RequestID: request.RequestID, Option: PairingApprove})
	must(t, err)
	if resp := decodePairingResponse(t, reader); !resp.OK || resp.NodeID != creds.NodeID {
		t.Fatalf("slow approval response = %+v, want OK for %s", resp, creds.NodeID)
	}
}

func TestUnixJoinScriptExecutesVerifiesChecksumAndHandlesReadOnlyLocalBin(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix join script execution test runs on darwin/linux")
	}
	asset := fmt.Sprintf("inferyardd-v0.0.46-%s-%s", runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\nprintf 'JOIN_ARGS:%s\\n' \"$*\"\n")
	digest := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(digest[:])

	session := PairingSession{
		Code:           "839204",
		FormattedCode:  "839-204",
		CASha256:       strings.Repeat("cd", 32),
		CandidateAddrs: []string{"127.0.0.1:48860"},
	}

	runStubbed := func(t *testing.T, version, sumsLine string, readOnlyLocal bool) (string, string, string, error) {
		t.Helper()
		root := t.TempDir()
		homeDir := filepath.Join(root, "home")
		stateDir := filepath.Join(root, "state")
		binDir := filepath.Join(root, "stub-bin")
		fixtures := filepath.Join(root, "fixtures")
		for _, dir := range []string{homeDir, binDir, fixtures} {
			must(t, os.MkdirAll(dir, 0o755))
		}
		if readOnlyLocal {
			localDir := filepath.Join(homeDir, ".local")
			must(t, os.MkdirAll(localDir, 0o555))
			t.Cleanup(func() { _ = os.Chmod(localDir, 0o755) })
		}
		must(t, os.WriteFile(filepath.Join(fixtures, asset), payload, 0o644))
		must(t, os.WriteFile(filepath.Join(fixtures, "SHA256SUMS"), []byte(sumsLine+"\n"), 0o644))
		stubCurl := fmt.Sprintf(`#!/bin/sh
set -eu
out=""
url=""
write_url=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    -w) write_url=1; shift 2 ;;
    -o|--output) out="$2"; shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
if [ "$write_url" = "1" ]; then
  printf 'https://github.com/sunny0826/inferyard/releases/tag/v0.0.46'
  exit 0
fi
base=${url##*/}
cp %s/"$base" "$out"
`, shellQuote(fixtures))
		must(t, os.WriteFile(filepath.Join(binDir, "curl"), []byte(stubCurl), 0o755))

		script, err := unixJoinScript(session, version, "modelscope", "")
		must(t, err)
		cmd := exec.Command("sh", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Env = []string{
			"HOME=" + homeDir,
			"INFERYARD_NODE_STATE_DIR=" + stateDir,
			"PATH=" + binDir + ":/usr/bin:/bin",
		}
		out, runErr := cmd.CombinedOutput()
		return string(out), homeDir, stateDir, runErr
	}

	out, homeDir, stateDir, err := runStubbed(t, "latest", sumHex+" *./"+asset, false)
	if err != nil {
		t.Fatalf("expected latest join script to succeed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "JOIN_ARGS:node join --hub 127.0.0.1:48860 --code 839204 --ca-sha256 "+session.CASha256) {
		t.Fatalf("unexpected join output: %s", out)
	}
	installed := filepath.Join(stateDir, "runtime", "0.0.46", "inferyardd")
	info, err := os.Stat(installed)
	must(t, err)
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("installed binary mode = %o, want 0700", info.Mode().Perm())
	}
	if linkTarget, err := os.Readlink(filepath.Join(homeDir, ".local", "bin", "inferyardd")); err != nil || linkTarget != installed {
		t.Fatalf("local bin symlink = %q (err=%v), want %q", linkTarget, err, installed)
	}

	outRO, _, _, errRO := runStubbed(t, "0.0.46", sumHex+"  "+asset, true)
	if errRO != nil || !strings.Contains(outRO, "JOIN_ARGS:node join") {
		t.Fatalf("read-only ~/.local must not break pairing: err=%v out=%s", errRO, outRO)
	}

	_, _, badStateDir, badErr := runStubbed(t, "0.0.46", strings.Repeat("0", 64)+"  "+asset, false)
	if badErr == nil {
		t.Fatal("expected checksum mismatch to fail closed")
	}
	if _, statErr := os.Stat(filepath.Join(badStateDir, "runtime", "0.0.46", "inferyardd")); !os.IsNotExist(statErr) {
		t.Fatalf("tampered binary must not be installed, statErr=%v", statErr)
	}
}

func TestManualUpgradeCommandsUnixAndWindows(t *testing.T) {
	// 1. Windows PowerShell manual upgrade command invariants (runs on all OSes).
	winInstall := ManualUpgradeCommandWindows("v1.2.4", "", false)
	if strings.ContainsAny(winInstall, "\r\n") ||
		!strings.Contains(winInstall, "SHA256SUMS") ||
		!strings.Contains(winInstall, "Get-FileHash") ||
		!strings.Contains(winInstall, "inferyardd-v1.2.4-windows-amd64.exe") ||
		strings.Contains(winInstall, "node connect") ||
		strings.Contains(winInstall, "autostart install") {
		t.Fatalf("unexpected Windows install-only command: %q", winInstall)
	}
	winDefault := ManualUpgradeCommandWindows("1.2.4", "", true)
	if strings.ContainsAny(winDefault, "\r\n") ||
		!strings.Contains(winDefault, "autostart.json") ||
		!strings.Contains(winDefault, "ReparsePoint") ||
		!strings.Contains(winDefault, "& $B node autostart install --state-dir $SD") ||
		!strings.Contains(winDefault, "else { & $B node connect }") {
		t.Fatalf("unexpected Windows default state_dir command: %q", winDefault)
	}
	winCustom := ManualUpgradeCommandWindows("1.2.4", `C:\Users\o'b\my state`, true)
	if strings.ContainsAny(winCustom, "\r\n") ||
		!strings.Contains(winCustom, `$SD='C:\Users\o''b\my state'`) ||
		!strings.Contains(winCustom, "& $B node autostart install --state-dir $SD") ||
		!strings.Contains(winCustom, "else { & $B node connect --state-dir $SD }") {
		t.Fatalf("unexpected Windows custom state_dir command: %q", winCustom)
	}

	// 2. Unix POSIX single-line command execution & checksum verification.
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix manual upgrade execution test runs on darwin/linux")
	}
	const ver = "1.2.4"
	asset := fmt.Sprintf("inferyardd-v%s-%s-%s", ver, runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\nprintf 'UPG_ARGS:%s\\n' \"$*\"\n")
	digest := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(digest[:])

	runUnix := func(t *testing.T, stateDirArg, sumsLine string, startConnect bool) (string, string, string, error) {
		t.Helper()
		root := t.TempDir()
		homeDir := filepath.Join(root, "home")
		envStateDir := filepath.Join(root, "default-state")
		binDir := filepath.Join(root, "stub-bin")
		fixtures := filepath.Join(root, "fixtures")
		for _, dir := range []string{homeDir, binDir, fixtures} {
			must(t, os.MkdirAll(dir, 0o755))
		}
		must(t, os.WriteFile(filepath.Join(fixtures, asset), payload, 0o644))
		must(t, os.WriteFile(filepath.Join(fixtures, "SHA256SUMS"), []byte(sumsLine+"\n"), 0o644))
		stubCurl := fmt.Sprintf(`#!/bin/sh
set -eu
out=""
url=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o|--output) out="$2"; shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
base=${url##*/}
cp %s/"$base" "$out"
`, shellQuote(fixtures))
		must(t, os.WriteFile(filepath.Join(binDir, "curl"), []byte(stubCurl), 0o755))

		cmdStr := ManualUpgradeCommandUnix(ver, stateDirArg, startConnect)
		if strings.ContainsAny(cmdStr, "\r\n") {
			t.Fatalf("manual upgrade command must be single-line: %q", cmdStr)
		}
		if synOut, synErr := exec.Command("sh", "-n", "-c", cmdStr).CombinedOutput(); synErr != nil {
			t.Fatalf("sh -n failed: %v\n%s\ncmd=%s", synErr, string(synOut), cmdStr)
		}
		cmd := exec.Command("sh", "-c", cmdStr)
		cmd.Env = []string{
			"HOME=" + homeDir,
			"INFERYARD_NODE_STATE_DIR=" + envStateDir,
			"PATH=" + binDir + ":/usr/bin:/bin",
		}
		out, err := cmd.CombinedOutput()
		targetStateDir := envStateDir
		if stateDirArg != "" {
			targetStateDir = stateDirArg
		}
		return string(out), homeDir, targetStateDir, err
	}

	// (a) startConnect=false installs & symlinks without starting node connect.
	outInstall, homeInstall, stateInstall, err := runUnix(t, "", sumHex+" *./"+asset, false)
	if err != nil {
		t.Fatalf("install-only manual upgrade failed: %v\n%s", err, outInstall)
	}
	if strings.Contains(outInstall, "UPG_ARGS:") {
		t.Fatalf("install-only command must not run node connect, got %q", outInstall)
	}
	stagedInstall := filepath.Join(stateInstall, "runtime", ver, "inferyardd")
	if info, statErr := os.Stat(stagedInstall); statErr != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("staged binary missing or wrong mode: info=%v err=%v", info, statErr)
	}
	if link, linkErr := os.Readlink(filepath.Join(homeInstall, ".local", "bin", "inferyardd")); linkErr != nil || link != stagedInstall {
		t.Fatalf("symlink = %q (err=%v), want %q", link, linkErr, stagedInstall)
	}

	// (b) startConnect=true without autostart.json runs foreground node connect with exact custom stateDir.
	customDir := filepath.Join(t.TempDir(), "o'b state dir")
	outConn, homeConn, stateConn, err := runUnix(t, customDir, sumHex+"  "+asset, true)
	if err != nil {
		t.Fatalf("connect manual upgrade failed: %v\n%s", err, outConn)
	}
	if !strings.Contains(outConn, "UPG_ARGS:node connect --state-dir "+customDir) {
		t.Fatalf("expected node connect with exact custom stateDir, got %q", outConn)
	}
	stagedConn := filepath.Join(stateConn, "runtime", ver, "inferyardd")
	if link, linkErr := os.Readlink(filepath.Join(homeConn, ".local", "bin", "inferyardd")); linkErr != nil || link != stagedConn {
		t.Fatalf("symlink = %q (err=%v), want %q", link, linkErr, stagedConn)
	}

	// (c) startConnect=true with regular autostart.json refreshes autostart instead of foreground connect.
	must(t, os.WriteFile(filepath.Join(customDir, "autostart.json"), []byte(`{"mode":"launch_agent"}`), 0o600))
	outAuto, _, _, err := runUnix(t, customDir, sumHex+"  "+asset, true)
	if err != nil {
		t.Fatalf("autostart manual upgrade failed: %v\n%s", err, outAuto)
	}
	if !strings.Contains(outAuto, "UPG_ARGS:node autostart install --state-dir "+customDir) {
		t.Fatalf("expected node autostart install when autostart.json exists, got %q", outAuto)
	}

	// (d) Symlinked autostart.json must be ignored (fall back to foreground node connect).
	symDir := filepath.Join(t.TempDir(), "sym-state")
	must(t, os.MkdirAll(symDir, 0o700))
	outsideFile := filepath.Join(t.TempDir(), "fake.json")
	must(t, os.WriteFile(outsideFile, []byte(`{"mode":"launch_agent"}`), 0o600))
	must(t, os.Symlink(outsideFile, filepath.Join(symDir, "autostart.json")))
	outSym, _, _, err := runUnix(t, symDir, sumHex+"  "+asset, true)
	if err != nil || !strings.Contains(outSym, "UPG_ARGS:node connect --state-dir "+symDir) {
		t.Fatalf("symlinked autostart.json must fall back to node connect: err=%v out=%q", err, outSym)
	}

	// (e) Tampered checksum must fail closed without staging binary.
	_, _, badState, badErr := runUnix(t, "", strings.Repeat("0", 64)+"  "+asset, true)
	if badErr == nil {
		t.Fatal("expected tampered checksum to fail closed")
	}
	if _, statErr := os.Stat(filepath.Join(badState, "runtime", ver, "inferyardd")); !os.IsNotExist(statErr) {
		t.Fatalf("tampered binary must not be installed, statErr=%v", statErr)
	}
}
