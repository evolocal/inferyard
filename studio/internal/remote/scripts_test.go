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

type stubCurlConfig struct {
	manifestJSON   string
	failManifest   bool
	githubTag      string
	r2SumsLine     string
	ghSumsLine     string
	failR2Download bool
	asset          string
	payload        []byte
}

func writeStubCurl(t *testing.T, binDir, fixtures, logPath string, cfg stubCurlConfig) {
	t.Helper()
	r2Dir := filepath.Join(fixtures, "r2")
	ghDir := filepath.Join(fixtures, "gh")
	for _, d := range []string{r2Dir, ghDir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	must(t, os.WriteFile(filepath.Join(r2Dir, cfg.asset), cfg.payload, 0o644))
	must(t, os.WriteFile(filepath.Join(r2Dir, "SHA256SUMS"), []byte(cfg.r2SumsLine+"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(ghDir, cfg.asset), cfg.payload, 0o644))
	must(t, os.WriteFile(filepath.Join(ghDir, "SHA256SUMS"), []byte(cfg.ghSumsLine+"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(fixtures, "latest.json"), []byte(cfg.manifestJSON), 0o644))
	failManifest := "0"
	if cfg.failManifest {
		failManifest = "1"
	}
	failR2 := "0"
	if cfg.failR2Download {
		failR2 = "1"
	}
	ghTag := cfg.githubTag
	if ghTag == "" {
		ghTag = "v0.0.46"
	}
	stub := fmt.Sprintf(`#!/bin/sh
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
printf '%%s\n' "$url" >> %s
if [ "$url" = %s ]; then
  if [ %s = "1" ]; then exit 22; fi
  cat %s
  exit 0
fi
if [ "$write_url" = "1" ]; then
  printf 'https://github.com/evolocal/inferyard/releases/tag/%s'
  exit 0
fi
base=${url##*/}
case "$url" in
  https://updates.evolocal.ai/*)
    if [ %s = "1" ]; then exit 22; fi
    cp %s/"$base" "$out"
    ;;
  https://github.com/*)
    cp %s/"$base" "$out"
    ;;
  *)
    exit 22
    ;;
esac
`, shellQuote(logPath), shellQuote(inferyardUpdateManifestURL), shellQuote(failManifest),
		shellQuote(filepath.Join(fixtures, "latest.json")), ghTag, shellQuote(failR2),
		shellQuote(r2Dir), shellQuote(ghDir))
	must(t, os.WriteFile(filepath.Join(binDir, "curl"), []byte(stub), 0o755))
}

func assertOrderedContains(t *testing.T, label, text, first, second string) {
	t.Helper()
	i := strings.Index(text, first)
	j := strings.Index(text, second)
	if i < 0 || j < 0 || i >= j {
		t.Fatalf("%s: want %q before %q (indices %d, %d)\n%s", label, first, second, i, j, text)
	}
}

func TestRenderedScriptsPreferR2WithGitHubFallback(t *testing.T) {
	session := PairingSession{
		Code:           "839204",
		FormattedCode:  "839-204",
		CASha256:       strings.Repeat("cd", 32),
		CandidateAddrs: []string{"127.0.0.1:48860"},
	}

	unixLatest, err := unixJoinScript(session, "latest", "", "")
	must(t, err)
	assertOrderedContains(t, "unix join latest manifest", unixLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	assertOrderedContains(t, "unix join latest release", unixLatest, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)

	unixPinned, err := unixJoinScript(session, "1.2.4", "", "")
	must(t, err)
	assertOrderedContains(t, "unix join pinned release", unixPinned, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)

	winLatest, err := windowsJoinScript(session, "latest", "", "")
	must(t, err)
	assertOrderedContains(t, "win join latest manifest", winLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	assertOrderedContains(t, "win join latest release", winLatest, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	for _, token := range []string{"UseBasicParsing", "ConvertFrom-Json", "tag_name", "Tls12", "HTTPS_PROXY", "HttpWebRequest"} {
		if !strings.Contains(winLatest, token) {
			t.Fatalf("win join latest missing %q", token)
		}
	}

	winPinned, err := windowsJoinScript(session, "1.2.4", "", "")
	must(t, err)
	assertOrderedContains(t, "win join pinned release", winPinned, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)

	manUnixLatest := ManualUpgradeCommandUnix("", "", true)
	manUnixPinned := ManualUpgradeCommandUnix("1.2.4", "", true)
	if strings.ContainsAny(manUnixLatest, "\r\n") || strings.ContainsAny(manUnixPinned, "\r\n") {
		t.Fatal("ManualUpgradeCommandUnix must be single-line")
	}
	assertOrderedContains(t, "manual unix latest manifest", manUnixLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	assertOrderedContains(t, "manual unix latest release", manUnixLatest, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	assertOrderedContains(t, "manual unix pinned release", manUnixPinned, inferyardPrimaryReleaseDownloadBase+"1.2.4", inferyardReleaseDownloadBase+"1.2.4")

	manWinLatest := ManualUpgradeCommandWindows("", "", true)
	manWinPinned := ManualUpgradeCommandWindows("1.2.4", "", false)
	if strings.ContainsAny(manWinLatest, "\r\n") || strings.ContainsAny(manWinPinned, "\r\n") {
		t.Fatal("ManualUpgradeCommandWindows must be single-line")
	}
	assertOrderedContains(t, "manual win latest manifest", manWinLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	assertOrderedContains(t, "manual win latest release", manWinLatest, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	assertOrderedContains(t, "manual win pinned release", manWinPinned, inferyardPrimaryReleaseDownloadBase+"1.2.4", inferyardReleaseDownloadBase+"1.2.4")
	for _, token := range []string{"UseBasicParsing=$true", "ConvertFrom-Json", "tag_name", "Tls12", "HTTPS_PROXY", "HttpWebRequest"} {
		if !strings.Contains(manWinLatest, token) {
			t.Fatalf("manual win latest missing %q", token)
		}
	}

	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		for name, script := range map[string]string{
			"unixJoinLatest":   unixLatest,
			"unixJoinPinned":   unixPinned,
			"manualUnixLatest": manUnixLatest,
			"manualUnixPinned": manUnixPinned,
		} {
			if out, synErr := exec.Command("sh", "-n", "-c", script).CombinedOutput(); synErr != nil {
				t.Fatalf("sh -n failed for %s: %v\n%s", name, synErr, string(out))
			}
		}
	}
}

func TestUnixJoinScriptExecutesVerifiesChecksumAndHandlesReadOnlyLocalBin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("unix join script execution test runs on darwin/linux")
	}
	asset := fmt.Sprintf("inferyardd-v0.0.46-%s-%s", runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\nprintf 'JOIN_ARGS:%s\\n' \"$*\"\n")
	digest := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(digest[:])
	badSumLine := strings.Repeat("0", 64) + "  " + asset

	session := PairingSession{
		Code:           "839204",
		FormattedCode:  "839-204",
		CASha256:       strings.Repeat("cd", 32),
		CandidateAddrs: []string{"127.0.0.1:48860"},
	}

	runStubbed := func(t *testing.T, version string, cfg stubCurlConfig, readOnlyLocal bool) (string, string, string, string, error) {
		t.Helper()
		root := t.TempDir()
		homeDir := filepath.Join(root, "home")
		stateDir := filepath.Join(root, "state")
		binDir := filepath.Join(root, "stub-bin")
		fixtures := filepath.Join(root, "fixtures")
		logPath := filepath.Join(root, "curl.log")
		for _, dir := range []string{homeDir, binDir, fixtures} {
			must(t, os.MkdirAll(dir, 0o755))
		}
		if readOnlyLocal {
			localDir := filepath.Join(homeDir, ".local")
			must(t, os.MkdirAll(localDir, 0o555))
			t.Cleanup(func() { _ = os.Chmod(localDir, 0o755) })
		}
		cfg.asset = asset
		cfg.payload = payload
		writeStubCurl(t, binDir, fixtures, logPath, cfg)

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
		logBytes, _ := os.ReadFile(logPath)
		return string(out), homeDir, stateDir, string(logBytes), runErr
	}

	// 1. Primary R2 latest.json + R2 download succeeds without contacting GitHub.
	out, homeDir, stateDir, curlLog, err := runStubbed(t, "latest", stubCurlConfig{
		manifestJSON: `{"tag_name": "v0.0.46", "name": "v0.0.46"}`,
		r2SumsLine:   sumHex + " *./" + asset,
		ghSumsLine:   badSumLine,
	}, false)
	if err != nil {
		t.Fatalf("expected R2 latest join script to succeed: %v\n%s", err, out)
	}
	if strings.Contains(curlLog, "github.com") {
		t.Fatalf("primary R2 success must not contact GitHub, curlLog=%s", curlLog)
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

	// 2. Invalid R2 manifest tag + R2 download failure fall back to GitHub.
	outFB, _, _, fbLog, errFB := runStubbed(t, "latest", stubCurlConfig{
		manifestJSON:   `{"tag_name": "v0.0.46-rc1"}`,
		failR2Download: true,
		ghSumsLine:     sumHex + "  " + asset,
	}, false)
	if errFB != nil || !strings.Contains(outFB, "JOIN_ARGS:node join") ||
		!strings.Contains(fbLog, inferyardReleaseLatestURL) || !strings.Contains(fbLog, inferyardReleaseDownloadBase+"0.0.46") {
		t.Fatalf("expected GitHub fallback on R2 manifest/download failure: err=%v out=%s log=%s", errFB, outFB, fbLog)
	}

	// 3. R2 checksum mismatch falls back to GitHub and succeeds.
	outMis, _, _, misLog, errMis := runStubbed(t, "0.0.46", stubCurlConfig{
		r2SumsLine: badSumLine,
		ghSumsLine: sumHex + "  " + asset,
	}, false)
	if errMis != nil || !strings.Contains(outMis, "JOIN_ARGS:node join") || !strings.Contains(misLog, inferyardReleaseDownloadBase+"0.0.46") {
		t.Fatalf("expected GitHub fallback on R2 checksum mismatch: err=%v out=%s log=%s", errMis, outMis, misLog)
	}

	// 4. Read-only ~/.local does not break pairing.
	outRO, _, _, _, errRO := runStubbed(t, "0.0.46", stubCurlConfig{
		r2SumsLine: sumHex + "  " + asset,
		ghSumsLine: sumHex + "  " + asset,
	}, true)
	if errRO != nil || !strings.Contains(outRO, "JOIN_ARGS:node join") {
		t.Fatalf("read-only ~/.local must not break pairing: err=%v out=%s", errRO, outRO)
	}

	// 5. Both R2 and GitHub tampered checksums fail closed without installing.
	_, _, badStateDir, _, badErr := runStubbed(t, "0.0.46", stubCurlConfig{
		r2SumsLine: badSumLine,
		ghSumsLine: badSumLine,
	}, false)
	if badErr == nil {
		t.Fatal("expected checksum mismatch on both sources to fail closed")
	}
	if _, statErr := os.Stat(filepath.Join(badStateDir, "runtime", "0.0.46", "inferyardd")); !os.IsNotExist(statErr) {
		t.Fatalf("tampered binary must not be installed, statErr=%v", statErr)
	}
}

func TestManualUpgradeCommandsUnixAndWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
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
	badSumLine := strings.Repeat("0", 64) + "  " + asset

	runUnix := func(t *testing.T, versionArg, stateDirArg string, cfg stubCurlConfig, startConnect bool) (string, string, string, string, error) {
		t.Helper()
		root := t.TempDir()
		homeDir := filepath.Join(root, "home")
		envStateDir := filepath.Join(root, "default-state")
		binDir := filepath.Join(root, "stub-bin")
		fixtures := filepath.Join(root, "fixtures")
		logPath := filepath.Join(root, "curl.log")
		for _, dir := range []string{homeDir, binDir, fixtures} {
			must(t, os.MkdirAll(dir, 0o755))
		}
		cfg.asset = asset
		cfg.payload = payload
		if cfg.githubTag == "" {
			cfg.githubTag = "v" + ver
		}
		writeStubCurl(t, binDir, fixtures, logPath, cfg)

		cmdStr := ManualUpgradeCommandUnix(versionArg, stateDirArg, startConnect)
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
		logBytes, _ := os.ReadFile(logPath)
		return string(out), homeDir, targetStateDir, string(logBytes), err
	}

	// (a) startConnect=false installs & symlinks via primary R2 without calling GitHub.
	outInstall, homeInstall, stateInstall, installLog, err := runUnix(t, ver, "", stubCurlConfig{
		r2SumsLine: sumHex + " *./" + asset,
		ghSumsLine: badSumLine,
	}, false)
	if err != nil {
		t.Fatalf("install-only manual upgrade failed: %v\n%s", err, outInstall)
	}
	if strings.Contains(installLog, "github.com") {
		t.Fatalf("primary R2 manual upgrade must not hit GitHub, log=%s", installLog)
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
	outConn, homeConn, stateConn, _, err := runUnix(t, ver, customDir, stubCurlConfig{
		r2SumsLine: sumHex + "  " + asset,
	}, true)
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
	outAuto, _, _, _, err := runUnix(t, ver, customDir, stubCurlConfig{
		r2SumsLine: sumHex + "  " + asset,
	}, true)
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
	outSym, _, _, _, err := runUnix(t, ver, symDir, stubCurlConfig{
		r2SumsLine: sumHex + "  " + asset,
	}, true)
	if err != nil || !strings.Contains(outSym, "UPG_ARGS:node connect --state-dir "+symDir) {
		t.Fatalf("symlinked autostart.json must fall back to node connect: err=%v out=%q", err, outSym)
	}

	// (e) Unpinned manual upgrade resolves R2 latest.json, and falls back to GitHub on R2 checksum mismatch.
	outFB, _, _, fbLog, errFB := runUnix(t, "", "", stubCurlConfig{
		manifestJSON: `{"tag_name":"v1.2.4"}`,
		r2SumsLine:   badSumLine,
		ghSumsLine:   sumHex + "  " + asset,
	}, false)
	if errFB != nil || !strings.Contains(fbLog, inferyardUpdateManifestURL) ||
		strings.Contains(fbLog, inferyardReleaseLatestURL) || !strings.Contains(fbLog, inferyardReleaseDownloadBase+ver) {
		t.Fatalf("expected R2 manifest + GitHub binary fallback: err=%v out=%q log=%s", errFB, outFB, fbLog)
	}

	// (f) Unpinned manual upgrade falls back to GitHub /releases/latest + GitHub binary when R2 is down.
	outDown, _, _, downLog, errDown := runUnix(t, "", "", stubCurlConfig{
		failManifest:   true,
		failR2Download: true,
		ghSumsLine:     sumHex + "  " + asset,
	}, false)
	if errDown != nil || !strings.Contains(downLog, inferyardReleaseLatestURL) || !strings.Contains(downLog, inferyardReleaseDownloadBase+ver) {
		t.Fatalf("expected full GitHub fallback when R2 is down: err=%v out=%q log=%s", errDown, outDown, downLog)
	}

	// (g) Tampered checksum on both R2 and GitHub must fail closed without staging binary.
	_, _, badState, _, badErr := runUnix(t, ver, "", stubCurlConfig{
		r2SumsLine: badSumLine,
		ghSumsLine: badSumLine,
	}, true)
	if badErr == nil {
		t.Fatal("expected tampered checksum on both sources to fail closed")
	}
	if _, statErr := os.Stat(filepath.Join(badState, "runtime", ver, "inferyardd")); !os.IsNotExist(statErr) {
		t.Fatalf("tampered binary must not be installed, statErr=%v", statErr)
	}
}
