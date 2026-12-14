package remote

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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
  printf 'https://github.com/evolocal/inferyard/releases/tag/v0.0.46'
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
