package provisioning

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
)

func TestPrepareStrataReceiptUsesPromotedRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("macOS fixture uses POSIX executables")
	}
	t.Setenv(EngineMirrorBaseEnvVar, "off")
	root := t.TempDir()
	_, rel := enginecatalog.Embedded().MustTrack("strata")
	build, _ := rel.FindBuild("darwin/arm64", "")
	artifact, _ := build.PrimaryArtifact()
	path := writeTestTarGz(t, filepath.Join(root, artifact.Filename), []tarSpec{
		{name: "bin/strata", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
		{name: "serve/server.py", body: "# serve"},
		{name: "python/bin/python3", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
	})
	archive, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const promoted = "v9.2.40"
	wantSHA := sha256Hex(archive)
	wantURL := strings.Replace(artifact.URL, "/"+rel.Version+"/", "/"+promoted+"/", 1)
	raw := bytes.ReplaceAll(embedded.VerifiedEnginesJSON(), []byte(artifact.URL), []byte(wantURL))
	raw = bytes.ReplaceAll(raw, []byte(artifact.SHA256), []byte(wantSHA))
	raw = bytes.ReplaceAll(raw, []byte(`"version": "`+rel.Version+`"`), []byte(`"version": "`+promoted+`"`))
	live, err := enginecatalog.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	enginecatalog.SetLive(live)
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	out := filepath.Join(root, "install")
	_, err = PrepareStrata(t.Context(), StrataPrepareOptions{
		OutDir: out, TerminalSource: wantURL, ExpectedSHA256: wantSHA, SkipEngine: true,
		PlatformInfo: &[2]string{"Darwin", "arm64"},
		DiskFreeFn:   func(string) (int64, error) { return 200 << 30, nil },
		SignRunner:   func(context.Context, []string) (int, string, error) { return 0, "", nil },
		Client: newMockClient(t, func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != wantURL {
				t.Errorf("archive source = %q, want %q", req.URL, wantURL)
			}
			return httpResp(req, http.StatusOK, string(archive), nil), nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt := readStrictJSONMap(filepath.Join(out, RuntimeReceiptName))
	if receipt["release_version"] != promoted || receipt["source"] != wantURL || receipt["archive_sha256"] != wantSHA {
		t.Fatalf("receipt = %v; want release %q, source %q, SHA-256 %q", receipt, promoted, wantURL, wantSHA)
	}
}

func writeFakeScript(t *testing.T, p, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPythonVenvDiscoveryAndManagedVenv(t *testing.T) {
	san := strings.Join(SanitizeInstallGitEnv([]string{"PATH=/bin", "GIT_SSH_COMMAND=evil", "GIT_CONFIG_PARAMETERS=x", "SSH_ASKPASS=/bad"}), "\n")
	if strings.Contains(san, "GIT_SSH_COMMAND") || strings.Contains(san, "GIT_CONFIG_PARAMETERS") || strings.Contains(san, "SSH_ASKPASS") || !strings.Contains(san, "GIT_TERMINAL_PROMPT=0") {
		t.Fatalf("SanitizeInstallGitEnv=%s", san)
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake scripts")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	py311 := writeFakeScript(t, filepath.Join(binDir, "python3.11"), "#!/bin/sh\necho 3.11\n")
	py312 := writeFakeScript(t, filepath.Join(binDir, "python3.12"), "#!/bin/sh\necho 3.12\n")
	py315 := writeFakeScript(t, filepath.Join(binDir, "python3"), "#!/bin/sh\necho 3.15\n")
	verMap := map[string]*[2]int{py311: {3, 11}, py312: {3, 12}, py315: {3, 15}}
	probe := func(p string) (*[2]int, bool) { return verMap[p], verMap[p] != nil }

	// Prefers 3.12 over 3.11; falls back to 3.11 when 3.12 lacks venv
	creator, blockers := resolvePolystrataVenvCreator(context.Background(), psPythonOpts{
		system: "Linux", env: map[string]string{"PATH": binDir},
		venvCheck: func(p string) bool { return p == py311 }, versionProbe: probe,
	})
	if len(blockers) != 0 || creator == nil || creator.executable != py311 {
		t.Fatalf("creator=%+v blockers=%v", creator, blockers)
	}
	// Unsupported explicit python 3.15 rejected
	if c, b := resolvePolystrataVenvCreator(context.Background(), psPythonOpts{
		system: "Linux", venvPython: py315, env: map[string]string{"PATH": binDir},
		venvCheck: func(string) bool { return true }, versionProbe: probe,
	}); c != nil || len(b) == 0 || b[0]["code"] != "polystrata_python_unsupported" {
		t.Fatalf("expected unsupported 3.15 blocker, got c=%v b=%v", c, b)
	}
	// uv on PATH wins over python discovery
	uvPath := writeFakeScript(t, filepath.Join(binDir, "uv"), "#!/bin/sh\necho 'uv 0.5.0'\n")
	if c, b := resolvePolystrataVenvCreator(context.Background(), psPythonOpts{
		system: "Linux", env: map[string]string{"PATH": binDir},
	}); len(b) != 0 || c == nil || c.kind != "uv" || c.executable != uvPath {
		t.Fatalf("expected uv priority, got c=%+v b=%v", c, b)
	}

	// PrepareManagedVenv: fresh install, companion dedup, receipt, upgrade preserving installed_at, rollback on failure
	argsLog := filepath.Join(dir, "uv.log")
	fakeUV := writeFakeScript(t, filepath.Join(dir, "fake-uv"), `#!/bin/sh
echo "$@" >> "`+argsLog+`"
if [ "$1" = "venv" ]; then
  vdir="$4"
  mkdir -p "$vdir/bin" "$vdir/lib/python3.12/site-packages"
  printf '#!/bin/sh\necho ok\n' > "$vdir/bin/python3"
  chmod +x "$vdir/bin/python3"
  echo "home = /usr/bin" > "$vdir/pyvenv.cfg"
  exit 0
fi
if [ "$1" = "pip" ]; then
  vpy=""
  for a in "$@"; do
    if [ "$prev" = "--python" ]; then vpy="$a"; fi
    prev="$a"
  done
  case "$*" in *failpkg*) exit 1 ;; esac
  vdir="$(dirname "$(dirname "$vpy")")"
  di="$vdir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info"
  mkdir -p "$di"
  printf 'Name: mlx-lm\nVersion: 0.32.2\n' > "$di/METADATA"
  exit 0
fi
`)
	out := filepath.Join(dir, "mlx-engine")
	res, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: out, Family: "mlx-lm", UVPath: fakeUV, Packages: []string{"mlx-lm==0.32.2"},
	})
	if err != nil || res["version"] != "0.32.2" {
		t.Fatalf("PrepareManagedVenv=%v err=%v", res, err)
	}
	if err := ValidateManagedVenvTarget(out, "mlx-lm"); err != nil {
		t.Fatalf("ValidateManagedVenvTarget: %v", err)
	}
	logTxt, _ := os.ReadFile(argsLog)
	if !strings.Contains(string(logTxt), "tiktoken") {
		t.Fatalf("expected mlx-lm companion tiktoken in uv args: %s", logTxt)
	}
	rcpt1 := ReadManagedEngineReceipt(out)
	if rcpt1 == nil || rcpt1["installed_at"] == "" {
		t.Fatalf("missing initial receipt: %v", rcpt1)
	}
	// Upgrade preserves installed_at
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: out, Family: "mlx-lm", UVPath: fakeUV, Upgrade: true, Packages: []string{"mlx-lm==0.32.2", "tiktoken"},
	}); err != nil {
		t.Fatalf("upgrade failed: %v", err)
	}
	if rcpt2 := ReadManagedEngineReceipt(out); rcpt2 == nil || rcpt2["installed_at"] != rcpt1["installed_at"] {
		t.Fatalf("upgrade did not preserve installed_at: %v vs %v", rcpt2, rcpt1)
	}
	// Failure cleans up freshly created target directory
	failOut := filepath.Join(dir, "fail-engine")
	if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{
		OutDir: failOut, Family: "mlx-lm", UVPath: fakeUV, Packages: []string{"failpkg"},
	}); err == nil {
		t.Fatal("expected failure")
	}
	if _, err := os.Stat(failOut); !os.IsNotExist(err) {
		t.Fatalf("expected rollback removal of %s", failOut)
	}
}

func syntheticExecHeader(sys, arch string) []byte {
	switch sys {
	case "Darwin":
		b := make([]byte, 32)
		binary.LittleEndian.PutUint32(b[0:4], 0xfeedfacf)
		cpu := uint32(0x01000007)
		if arch == "arm64" {
			cpu = 0x0100000c
		}
		binary.LittleEndian.PutUint32(b[4:8], cpu)
		return b
	case "Linux":
		b := make([]byte, 64)
		copy(b[:4], "\x7fELF")
		b[4], b[5], b[6] = 2, 1, 1
		binary.LittleEndian.PutUint16(b[16:18], 2)
		mach := uint16(62)
		if arch == "arm64" {
			mach = 183
		}
		binary.LittleEndian.PutUint16(b[18:20], mach)
		binary.LittleEndian.PutUint32(b[20:24], 1)
		return b
	default:
		b := make([]byte, 0x100)
		copy(b[:2], "MZ")
		binary.LittleEndian.PutUint32(b[0x3c:0x40], 0x80)
		copy(b[0x80:0x84], "PE\x00\x00")
		binary.LittleEndian.PutUint16(b[0x84:0x86], 0x8664)
		return b
	}
}

func TestPolystrataBinaryCompatAndPreflightBlockers(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ file, sys, okArch, badArch string }{
		{"macho", "Darwin", "arm64", "x64"}, {"elf", "Linux", "x64", "arm64"}, {"win.exe", "Windows", "x64", "arm64"},
	} {
		p := filepath.Join(dir, tc.file)
		_ = os.WriteFile(p, syntheticExecHeader(tc.sys, tc.okArch), 0o755)
		if !isCompatiblePolystrataBinary(p, tc.sys, tc.okArch) || isCompatiblePolystrataBinary(p, tc.sys, tc.badArch) {
			t.Fatalf("%s compat failed", tc.sys)
		}
	}
	srcTar := writeTestTarGz(t, filepath.Join(dir, "ps.tar.gz"), []tarSpec{{name: "setup.py", body: ""}, {name: "serve/server.py", body: ""}})
	oldMac := "14.5"
	for _, tc := range []struct {
		name string
		opts PolystrataPrepareOptions
		want string
	}{
		{"bad_plat", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Linux", "arm64"}}, "polystrata_platform_unsupported"},
		{"bad_backend", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Darwin", "arm64"}, Backend: "cuda", MacOSVersion: ptr("15.2")}, "polystrata_backend_unsupported"},
		{"old_macos", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Darwin", "arm64"}, MacOSVersion: &oldMac, EngineOnly: true, PrebuiltSource: srcTar}, "polystrata_macos_too_old"},
		{"cred_env", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Darwin", "arm64"}, MacOSVersion: ptr("15.2"), EngineOnly: true, PrebuiltSource: srcTar, Env: map[string]string{"HF_ENDPOINT": "https://u:p@hf-mirror.com"}}, "polystrata_credentialed_env_url"},
		{"old_nvidia", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Linux", "x64"}, EngineOnly: true, PrebuiltSource: srcTar, GPUProbe: func(context.Context, string) map[string]any {
			return map[string]any{"devices": []map[string]any{{"vendor": "nvidia", "driver_version": "550.12"}}}
		}}, "polystrata_nvidia_driver_too_old"},
		{"low_disk", PolystrataPrepareOptions{PlatformInfo: &[2]string{"Darwin", "arm64"}, MacOSVersion: ptr("15.2"), EngineOnly: true, PrebuiltSource: srcTar, DiskFreeFn: func(string) (int64, error) { return 1024, nil }}, "polystrata_disk_insufficient"},
	} {
		o := tc.opts
		o.OutDir, o.Source = filepath.Join(dir, "out-"+tc.name), srcTar
		if o.Env == nil {
			o.Env = map[string]string{"PATH": ""}
		}
		if o.DiskFreeFn == nil {
			o.DiskFreeFn = func(string) (int64, error) { return 100 << 30, nil }
		}
		_, err := PreparePolystrata(context.Background(), o)
		pe, ok := err.(*PreparationError)
		if !ok {
			t.Fatalf("%s: got err=%v", tc.name, err)
		}
		blockers, _ := pe.Details["blockers"].([]map[string]any)
		if !slices.ContainsFunc(blockers, func(b map[string]any) bool { return b["code"] == tc.want }) {
			t.Errorf("%s: blockers=%v want code %q", tc.name, blockers, tc.want)
		}
	}
}

func TestPolystrataAndStrataEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake scripts")
	}
	dir, plat := t.TempDir(), NativePlatform()
	pbTar := writeTestTarGz(t, filepath.Join(dir, "pb.tar.gz"), []tarSpec{
		{name: "pb/strata-poly", body: string(syntheticExecHeader(plat.System, plat.Arch)), mode: 0o755},
		{name: "pb/BUILD.json", body: `{"version":"v0.2.20-poly.5","backend":"metal"}`},
	})
	srcTar := writeTestTarGz(t, filepath.Join(dir, "ps.tar.gz"), []tarSpec{
		{name: "PolyStrata/setup.py", body: "# fake"}, {name: "PolyStrata/serve/server.py", body: "# fake"}, {name: "PolyStrata/requirements.txt", body: "fastapi\n"},
	})
	psOut, psData := filepath.Join(dir, "ps-install"), filepath.Join(dir, "ps-data")
	ggufFile := writeMinimalGGUF(t, filepath.Join(dir, "m.gguf"), "gemma4", "{{ prompt }}")
	fakePyBody := "#!/bin/sh\nif [ \"$1\" = \"-c\" ]; then printf '3.12\\n%s\\n' \"$0\"; exit 0; fi\nif [ \"$1\" = \"-u\" ]; then\n  if [ \"$SLEEP_FOREVER\" = \"1\" ]; then sleep 30; exit 0; fi\n  cfg=\"" + psOut + "/strata-test.json\"\n  printf '{\"exe\":\"engine-poly/strata-poly\",\"args\":[\"--model\",\"" + ggufFile + "\"]}\\n' > \"$cfg\"\n  printf '{\"event\":\"progress\",\"done_bytes\":50,\"total_bytes\":100,\"label\":\"m.gguf\"}\\n'\n  printf '{\"event\":\"done\",\"run_config\":\"%s\"}\\n' \"$cfg\"\nfi\n"
	fakePy := writeFakeScript(t, filepath.Join(dir, "fake-python3"), fakePyBody)
	res, err := PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: psOut, DataDir: psData, Source: srcTar, EngineOnly: true, PrebuiltSource: pbTar,
		PlatformInfo: &[2]string{plat.System, plat.Arch}, MacOSVersion: ptr("15.2"),
		GPUProbe: func(context.Context, string) map[string]any {
			return map[string]any{"devices": []map[string]any{{"vendor": "nvidia", "driver_version": "580.1"}}}
		},
		DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
		Env:        map[string]string{"PATH": ""}, Python: fakePy, LinuxVenvCheck: func(string) bool { return true },
		VenvCreatorFn: func(out string) (string, error) {
			vd := filepath.Join(out, ".venv")
			_ = os.MkdirAll(filepath.Join(vd, "bin"), 0o755)
			_ = os.WriteFile(filepath.Join(vd, "pyvenv.cfg"), []byte("home = /usr\n"), 0o644)
			return writeFakeScript(t, filepath.Join(vd, "bin", "python"), fakePyBody), nil
		},
		PipInstallerFn: func(string, string, []string) error { return nil },
	})
	if err != nil || res["engine_only"] != true || res["ready_to_run"] != true {
		t.Fatalf("PreparePolystrata=%v err=%v", res, err)
	}
	instPath := res["installation_path"].(string)
	acqRes, err := AcquirePolystrataModel(context.Background(), PolystrataModelAcquireOptions{
		InstallationPath: instPath, Family: "llama", ModelSize: "8b", DataDir: psData,
		PlatformInfo: &[2]string{plat.System, plat.Arch}, XcodeCLTCheck: func() bool { return true },
		DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
		Env:        map[string]string{"HF_ENDPOINT": "https://hf-mirror.com", "HF_TOKEN": "secret"},
	})
	psDataReal, _ := filepath.EvalSymlinks(psData)
	if err != nil || !strings.HasPrefix(acqRes["model_config_path"].(string), psDataReal) {
		t.Fatalf("AcquirePolystrataModel=%v err=%v", acqRes, err)
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	_, cErr := AcquirePolystrataModel(cancelCtx, PolystrataModelAcquireOptions{
		InstallationPath: instPath, Family: "llama", ModelSize: "8b", DataDir: psData,
		PlatformInfo: &[2]string{plat.System, plat.Arch}, XcodeCLTCheck: func() bool { return true },
		DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil }, Env: map[string]string{"SLEEP_FOREVER": "1"},
	})
	requirePrepReason(t, cErr, "polystrata_setup_cancelled")

	strataTar := writeTestTarGz(t, filepath.Join(dir, "strata-control-0.1.74-macos-arm64.tar.gz"), []tarSpec{
		{name: "bin/strata", body: "#!/bin/sh\nexit 0\n", mode: 0o755}, {name: "serve/server.py", body: "# serve"}, {name: "python/bin/python3", body: "#!/bin/sh\nexit 0\n", mode: 0o755},
	})
	strataOut := filepath.Join(dir, "strata-out")
	sRes, err := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: strataOut, TerminalSource: strataTar, SkipEngine: true,
		PlatformInfo: &[2]string{"Darwin", "arm64"}, DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
		SignRunner: func(context.Context, []string) (int, string, error) { return 0, "ok", nil },
	})
	if err != nil || sRes["terminal_version"] != "0.1.74" {
		t.Fatalf("PrepareStrata=%v err=%v", sRes, err)
	}
	// Resume reuse must still enforce strataCheckFeed (e.g. anti-replay) without deleting existing dir.
	resumeCheckCalls := 0
	_, replayResumeErr := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: strataOut, TerminalSource: strataTar, SkipEngine: true, Resume: true,
		PlatformInfo: &[2]string{"Darwin", "arm64"}, DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
		SignRunner: func(context.Context, []string) (int, string, error) {
			resumeCheckCalls++
			return 1, "feed sequence is 143, the accepted one is 159; refusing a replayed feed", nil
		},
	})
	requirePrepReason(t, replayResumeErr, "strata_feed_replayed")
	if resumeCheckCalls != 1 {
		t.Fatalf("expected strataCheckFeed called once on resume, got %d", resumeCheckCalls)
	}
	if pe, ok := replayResumeErr.(*PreparationError); !ok || pe.Details["failure_stage"] != "downloading_runtime" {
		t.Fatalf("resume replay: expected failure_stage=downloading_runtime, got %+v", replayResumeErr)
	}
	if _, statErr := os.Lstat(filepath.Join(strataOut, RuntimeReceiptName)); statErr != nil {
		t.Fatalf("resume replay must preserve existing directory and receipt: %v", statErr)
	}
	okResumeRes, okResumeErr := PrepareStrata(context.Background(), StrataPrepareOptions{
		OutDir: strataOut, TerminalSource: strataTar, SkipEngine: true, Resume: true,
		PlatformInfo: &[2]string{"Darwin", "arm64"}, DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
		SignRunner: func(context.Context, []string) (int, string, error) {
			resumeCheckCalls++
			return 0, "ok", nil
		},
	})
	if okResumeErr != nil || okResumeRes["resumed"] != true || resumeCheckCalls != 2 {
		t.Fatalf("expected resumed PrepareStrata ok with check call #2, res=%v err=%v calls=%d", okResumeRes, okResumeErr, resumeCheckCalls)
	}
	for _, tc := range []struct {
		name, outDir, signOut, wantReason string
	}{
		{"bad-sig", "strata-bad-sig", "bad signature", "strata_feed_signature_invalid"},
		{"replayed", "strata-replayed", "feed sequence is 143, the accepted one is 159; refusing a replayed feed", "strata_feed_replayed"},
		{"check-failed", "strata-check-failed", "http 503 service unavailable", "strata_feed_check_failed"},
	} {
		outDir := filepath.Join(dir, tc.outDir)
		_, e := PrepareStrata(context.Background(), StrataPrepareOptions{
			OutDir: outDir, TerminalSource: strataTar, SkipEngine: true,
			PlatformInfo: &[2]string{"Darwin", "arm64"}, DiskFreeFn: func(string) (int64, error) { return 200 << 30, nil },
			SignRunner: func(context.Context, []string) (int, string, error) { return 1, tc.signOut, nil },
		})
		requirePrepReason(t, e, tc.wantReason)
		if pe, ok := e.(*PreparationError); !ok || pe.Details["failure_stage"] != "downloading_runtime" {
			t.Fatalf("%s: expected failure_stage=downloading_runtime, got %+v", tc.name, e)
		}
		if _, statErr := os.Lstat(outDir); !os.IsNotExist(statErr) {
			t.Fatalf("%s: expected failed fresh outDir %s cleaned up, statErr=%v", tc.name, outDir, statErr)
		}
	}
	winDir := filepath.Join(dir, "win-strata")
	_ = os.MkdirAll(filepath.Join(winDir, "terminal"), 0o755)
	strataLinkCurrent(winDir, "0.1.74", "Windows")
	if _, err := os.Lstat(filepath.Join(winDir, "terminal", "current")); !os.IsNotExist(err) {
		t.Fatal("strataLinkCurrent must be a no-op on Windows")
	}
}

func TestWorkspaceInitSyncAndExportConfigAssets(t *testing.T) {
	origPlat := requirePlatformFn
	t.Cleanup(func() { requirePlatformFn = origPlat })
	requirePlatformFn = func(...PlatformPair) (PlatformPair, error) { return PlatformPair{"Linux", "x64"}, nil }

	dir := t.TempDir()
	ws := filepath.Join(dir, "ws")
	res, err := InitWorkspace(context.Background(), InitWorkspaceOptions{OutDir: ws})
	if err != nil || res["bundle"] == "" {
		t.Fatalf("InitWorkspace=%v err=%v", res, err)
	}
	// Regression guard: preparation.json must be non-empty valid JSON!
	prepRaw, err := os.ReadFile(filepath.Join(ws, "preparation.json"))
	if err != nil || len(prepRaw) == 0 {
		t.Fatalf("preparation.json empty or unreadable: len=%d err=%v", len(prepRaw), err)
	}
	var prepDoc map[string]any
	if err := json.Unmarshal(prepRaw, &prepDoc); err != nil || prepDoc["kind"] != communityInitKind {
		t.Fatalf("invalid preparation.json: %v", err)
	}
	// SyncWorkspaceBundles refreshes unmodified builtin bundle and preserves manual edits
	bPath := res["bundle_path"].(string)
	origBytes, _ := os.ReadFile(bPath)
	// Simulate outdated builtin bundle matching recorded SHA -> should refresh
	stale := []byte(`{"stale":true}`)
	_ = os.WriteFile(bPath, stale, 0o644)
	prepDoc["bundle_sha256"] = sha256Hex(stale)
	prepDoc["bundles"].([]any)[0].(map[string]any)["bundle_sha256"] = sha256Hex(stale)
	rawPrep, _ := marshalIndentedJSON(prepDoc)
	_ = os.WriteFile(filepath.Join(ws, "preparation.json"), rawPrep, 0o644)
	if !SyncWorkspaceBundlePath(bPath) {
		t.Fatal("expected SyncWorkspaceBundlePath to refresh stale builtin bundle")
	}
	if cur, _ := os.ReadFile(bPath); !bytes.Equal(cur, origBytes) {
		t.Fatal("expected builtin bundle to be restored")
	}
	// Manual user edit (SHA differs from recorded) must NOT be overwritten
	manual := []byte(`{"manual":"edit"}`)
	_ = os.WriteFile(bPath, manual, 0o644)
	_ = SyncWorkspaceBundles(ws)
	if cur, _ := os.ReadFile(bPath); !bytes.Equal(cur, manual) {
		t.Fatal("SyncWorkspaceBundles overwrote manual user edit")
	}

	// ExportConfigAssets: GGUF chat template + engine shared libraries
	engDir := filepath.Join(dir, "eng")
	_ = os.MkdirAll(engDir, 0o755)
	engBin := filepath.Join(engDir, "llama-server")
	_ = os.WriteFile(engBin, []byte("BIN"), 0o755)
	_ = os.WriteFile(filepath.Join(engDir, "libggml.so.0"), []byte("SO"), 0o644)
	gguf := writeMinimalGGUF(t, filepath.Join(dir, "m.gguf"), "llama", "{{ bos_token }}{{ prompt }}")
	cfgOut := filepath.Join(dir, "cfg-assets")
	cfgRes, err := ExportConfigAssets(context.Background(), ConfigAssetsOptions{ModelPath: gguf, EnginePath: engBin, OutDir: cfgOut})
	if err != nil {
		t.Fatalf("ExportConfigAssets: %v", err)
	}
	libs := cfgRes["libraries"].(map[string]any)
	if libs["llama-server"] == "" || libs["libggml.so.0"] == "" {
		t.Fatalf("unexpected libraries manifest: %v", libs)
	}
}

func TestProgressEmitterInstallerAndParsers(t *testing.T) {
	var buf bytes.Buffer
	var events []TransferProgress
	now := time.Unix(1000, 0)
	em := NewProgressEmitter(&buf, func(ev TransferProgress) { events = append(events, ev) })
	em.nowFunc = func() time.Time { return now }
	em.SetMinInterval(200 * time.Millisecond)

	em.Emit("downloading", 100, ptr(int64(1000)), nil, nil, nil, "file\n\x00a", false)
	now = now.Add(50 * time.Millisecond)
	em.Emit("downloading", 200, ptr(int64(1000)), nil, nil, nil, "throttled", false)
	now = now.Add(950 * time.Millisecond)
	em.Emit("downloading", 1100, ptr(int64(1000)), nil, nil, nil, "rate", false)
	if len(events) != 2 || events[0].Detail != "file a" || events[1].BytesPerSecond == nil || *events[1].BytesPerSecond != 1000 {
		t.Fatalf("events=%+v", events)
	}
	// InstallerProgress uv & pip
	var ip InstallerProgress
	if u := ip.Feed("   "); u.Kind != InstallerLineIgnored {
		t.Fatalf("expected ignored blank line, got %+v", u)
	}
	u1 := ip.Feed("Resolved 2 packages in 10ms")
	u2 := ip.Feed("Downloaded foo")
	u3 := ip.Feed("Installed 2 packages in 5ms")
	if u1.Percent == nil || *u1.Percent != 5 || u2.Percent == nil || *u2.Percent <= 5 || u3.Percent == nil || *u3.Percent != 100 {
		t.Fatalf("installer progress u1=%+v u2=%+v u3=%+v", u1, u2, u3)
	}
	// PolyStrata text + JSONL parsers
	st, step := parsePolystrataSetupLine("=== Step 5: Downloading model ===", "setup_engine", ptr(3), em)
	if st != "downloading_model" || step == nil || *step != 4 {
		t.Fatalf("step line=(%q,%v)", st, step)
	}
	st, _ = parsePolystrataSetupLine("model.gguf: 1.0 / 2.0 GiB (50.0%)", st, step, em)
	if st != "downloading_model" {
		t.Fatalf("download line stage=%q", st)
	}
	jp := parsePolystrataSetupJSONLLine(`{"event":"error","message":"no space","hint":"free disk","needed_bytes":500}`, "downloading_model", ptr(2), em, 3)
	if !jp.Matched || !strings.Contains(jp.ErrorDetail, "no space") || jp.ErrorMeta["required_bytes"] != int64(500) {
		t.Fatalf("jsonl error=%+v", jp)
	}
	// LineSplitWriter splits CR/LF and flushes remainder
	var lines []string
	w := NewLineSplitWriters(1, func(s string) { lines = append(lines, s) })[0]
	_, _ = w.Write([]byte("a\rb\nc"))
	w.Flush()
	if strings.Join(lines, "|") != "a|b|c" {
		t.Fatalf("LineSplitWriter=%v", lines)
	}
}
