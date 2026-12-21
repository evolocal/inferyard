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

type stubCurlCfg struct {
	manifestJSON, githubTag, r2Sums, ghSums, asset string
	failManifest, failR2                           bool
	payload                                        []byte
}

func writeStubCurl(t *testing.T, binDir, fixtures, logPath string, cfg stubCurlCfg) {
	t.Helper()
	r2Dir, ghDir := filepath.Join(fixtures, "r2"), filepath.Join(fixtures, "gh")
	for _, d := range []string{r2Dir, ghDir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	must(t, os.WriteFile(filepath.Join(r2Dir, cfg.asset), cfg.payload, 0o644))
	must(t, os.WriteFile(filepath.Join(r2Dir, "SHA256SUMS"), []byte(cfg.r2Sums+"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(ghDir, cfg.asset), cfg.payload, 0o644))
	must(t, os.WriteFile(filepath.Join(ghDir, "SHA256SUMS"), []byte(cfg.ghSums+"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(fixtures, "latest.json"), []byte(cfg.manifestJSON), 0o644))
	boolStr := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	if cfg.githubTag == "" {
		cfg.githubTag = "v0.0.46"
	}
	stub := fmt.Sprintf(`#!/bin/sh
set -eu
out=""; url=""; write_url=0
while [ "$#" -gt 0 ]; do
  case "$1" in -w) write_url=1; shift 2 ;; -o|--output) out="$2"; shift 2 ;; -*) shift ;; *) url="$1"; shift ;; esac
done
printf '%%s\n' "$url" >> %s
if [ "$url" = %s ]; then [ %s = 1 ] && exit 22; cat %s; exit 0; fi
if [ "$write_url" = 1 ]; then printf 'https://github.com/evolocal/inferyard/releases/tag/%s'; exit 0; fi
base=${url##*/}
case "$url" in
  https://updates.evolocal.ai/*) [ %s = 1 ] && exit 22; cp %s/"$base" "$out" ;;
  https://github.com/*) cp %s/"$base" "$out" ;;
  *) exit 22 ;;
esac
`, shellQuote(logPath), shellQuote(inferyardUpdateManifestURL), shellQuote(boolStr(cfg.failManifest)),
		shellQuote(filepath.Join(fixtures, "latest.json")), cfg.githubTag, shellQuote(boolStr(cfg.failR2)),
		shellQuote(r2Dir), shellQuote(ghDir))
	must(t, os.WriteFile(filepath.Join(binDir, "curl"), []byte(stub), 0o755))
}

func TestRenderedScriptsAndManualUpgrades(t *testing.T) {
	session := PairingSession{Code: "839204", FormattedCode: "839-204", CASha256: strings.Repeat("cd", 32), CandidateAddrs: []string{"127.0.0.1:48860"}}
	assertOrder := func(label, s, a, b string) {
		t.Helper()
		if i, j := strings.Index(s, a), strings.Index(s, b); i < 0 || j < 0 || i >= j {
			t.Fatalf("%s: want %q before %q", label, a, b)
		}
	}
	uLatest, wLatest, err := buildJoinScripts(session, "latest", "", "")
	must(t, err)
	assertOrder("uLatest manifest", uLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	assertOrder("uLatest release", uLatest, inferyardPrimaryReleaseDownloadBase, inferyardReleaseDownloadBase)
	assertOrder("wLatest manifest", wLatest, inferyardUpdateManifestURL, inferyardReleaseLatestURL)
	for _, tok := range []string{"UseBasicParsing=$true", "ConvertFrom-Json", "Tls12", "HTTPS_PROXY", "HttpWebRequest", "$Hubs"} {
		if !strings.Contains(wLatest, tok) {
			t.Fatalf("win join missing %q", tok)
		}
	}
	mu := ManualUpgradeCommandUnix("1.2.4", "", true)
	mw := ManualUpgradeCommandWindows("1.2.4", `C:\Users\o'b\state`, true)
	if strings.ContainsAny(mu, "\r\n") || strings.ContainsAny(mw, "\r\n") {
		t.Fatal("manual upgrade commands must be single-line")
	}
	if !strings.Contains(mw, `$SD='C:\Users\o''b\state'`) || !strings.Contains(mw, "ReparsePoint") {
		t.Fatalf("unexpected win manual upgrade: %s", mw)
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		for name, sc := range map[string]string{"join": uLatest, "manual": mu} {
			if out, err := exec.Command("sh", "-n", "-c", sc).CombinedOutput(); err != nil {
				t.Fatalf("sh -n %s: %v\n%s", name, err, out)
			}
		}
	}
	if testing.Short() || (runtime.GOOS != "darwin" && runtime.GOOS != "linux") {
		return
	}

	const ver = "1.2.4"
	asset := fmt.Sprintf("inferyardd-v%s-%s-%s", ver, runtime.GOOS, runtime.GOARCH)
	payload := []byte("#!/bin/sh\nprintf 'ARGS:%s\\n' \"$*\"\n")
	d := sha256.Sum256(payload)
	sumHex, badLine := hex.EncodeToString(d[:]), strings.Repeat("0", 64)+"  "+asset

	run := func(script, customState string, cfg stubCurlCfg) (string, string, string, error) {
		root := t.TempDir()
		home, envState, binDir, fixtures, logPath := filepath.Join(root, "home"), filepath.Join(root, "state"), filepath.Join(root, "bin"), filepath.Join(root, "fix"), filepath.Join(root, "curl.log")
		for _, p := range []string{home, binDir, fixtures} {
			must(t, os.MkdirAll(p, 0o755))
		}
		cfg.asset, cfg.payload, cfg.githubTag = asset, payload, "v"+ver
		writeStubCurl(t, binDir, fixtures, logPath, cfg)
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = []string{"HOME=" + home, "INFERYARD_NODE_STATE_DIR=" + envState, "PATH=" + binDir + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		logBytes, _ := os.ReadFile(logPath)
		target := envState
		if customState != "" {
			target = customState
		}
		return string(out), target, string(logBytes), err
	}

	// Join script R2 primary + GitHub fallback + tampered fail closed.
	out, state, log, err := run(uLatest, "", stubCurlCfg{manifestJSON: `{"tag_name":"v1.2.4"}`, r2Sums: sumHex + " *./" + asset, ghSums: badLine})
	if err != nil || strings.Contains(log, "github.com") || !strings.Contains(out, "ARGS:node join --hub 127.0.0.1:48860 --code 839204") {
		t.Fatalf("R2 join failed: err=%v out=%q log=%q", err, out, log)
	}
	if info, err := os.Stat(filepath.Join(state, "runtime", ver, "inferyardd")); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("installed binary mode/err: %v %v", info, err)
	}
	outFB, _, logFB, errFB := run(uLatest, "", stubCurlCfg{failManifest: true, failR2: true, ghSums: sumHex + "  " + asset})
	if errFB != nil || !strings.Contains(outFB, "ARGS:node join") || !strings.Contains(logFB, inferyardReleaseDownloadBase+ver) {
		t.Fatalf("GitHub fallback failed: %v %q %q", errFB, outFB, logFB)
	}
	_, badState, _, badErr := run(ManualUpgradeCommandUnix(ver, "", true), "", stubCurlCfg{r2Sums: badLine, ghSums: badLine})
	if badErr == nil {
		t.Fatal("tampered binary should fail closed")
	}
	if _, err := os.Stat(filepath.Join(badState, "runtime", ver, "inferyardd")); !os.IsNotExist(err) {
		t.Fatal("tampered binary must not be installed")
	}
	// Regular autostart.json triggers autostart install; symlink falls back to node connect.
	custom := filepath.Join(t.TempDir(), "o'b state")
	must(t, os.MkdirAll(custom, 0o700))
	must(t, os.WriteFile(filepath.Join(custom, "autostart.json"), []byte(`{}`), 0o600))
	outAuto, _, _, err := run(ManualUpgradeCommandUnix(ver, custom, true), custom, stubCurlCfg{r2Sums: sumHex + "  " + asset})
	if err != nil || !strings.Contains(outAuto, "ARGS:node autostart install --state-dir "+custom) {
		t.Fatalf("autostart refresh failed: %v %q", err, outAuto)
	}
	sym := filepath.Join(t.TempDir(), "sym-state")
	must(t, os.MkdirAll(sym, 0o700))
	must(t, os.Symlink(filepath.Join(custom, "autostart.json"), filepath.Join(sym, "autostart.json")))
	outSym, _, _, err := run(ManualUpgradeCommandUnix(ver, sym, true), sym, stubCurlCfg{r2Sums: sumHex + "  " + asset})
	if err != nil || !strings.Contains(outSym, "ARGS:node connect --state-dir "+sym) {
		t.Fatalf("symlink autostart must fall back to node connect: %v %q", err, outSym)
	}
}
