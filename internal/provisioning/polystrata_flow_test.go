package provisioning

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPolystrataEngineOnlyAndModelAcquireEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake venv wrapper")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for fake setup.py")
	}
	tmp := t.TempDir()
	diskOK := func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }
	linGPU := func(context.Context, string) map[string]any {
		return map[string]any{"devices": []map[string]any{{"vendor": "nvidia", "driver_version": "580.65"}}}
	}
	lin := [2]string{"Linux", "x64"}
	fakeSetup := `import json, os, sys
from pathlib import Path
args = sys.argv[1:]
assert "--output" in args and "jsonl" in args, args
assert os.environ.get("STRATA_SOURCE") == "modelscope"
assert "modelscope.cn" in os.environ.get("NO_PROXY", "")
data_dir = Path(args[args.index("--data-dir") + 1])
root = Path(__file__).resolve().parent.parent
print(json.dumps({"schema_version": 1, "event": "step", "title": "Download model"}), flush=True)
print(json.dumps({"schema_version": 1, "event": "progress", "label": "Q2_0.gguf", "done_bytes": 512, "total_bytes": 1024}), flush=True)
print("human stderr", file=sys.stderr, flush=True)
eng = root / "engine" / "build-metal"
eng.mkdir(parents=True, exist_ok=True)
exe = eng / "strata"
exe.write_text("#!/bin/sh\nexit 0\n")
exe.chmod(0o755)
pack = data_dir / "packs" / "q2_0"
pack.mkdir(parents=True, exist_ok=True)
cfg = root / "terminal" / "strata-q2_0.json"
cfg.write_text(json.dumps({"exe": str(exe), "cwd": str(root / "engine"), "args": ["--pack", str(pack), "--max-context", "32768"], "model_name": "qwen-q2_0"}))
print(json.dumps({"schema_version": 1, "event": "done", "run_config": str(cfg)}), flush=True)
`
	srcTar := makePolystrataSourceTar(t, filepath.Join(tmp, "src.tar.gz"), fakeSetup)
	prebuiltZip := writeTestZip(t, filepath.Join(tmp, "strata-poly-linux-x64-cuda13.zip"), []testTarItem{
		{name: "pkg/strata-poly", body: makeFakeELF(62, false), exec: true},
		{name: "pkg/BUILD.json", body: []byte(`{"version":"0.2.20"}`)},
	})
	outDir := filepath.Join(tmp, "engines", "ps-linux")
	_ = os.MkdirAll(filepath.Dir(outDir), 0o755)
	dataDir := filepath.Join(tmp, "data")
	var pipWheels []string
	engRes, err := PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: outDir, DataDir: dataDir, Source: srcTar, EngineOnly: true,
		PrebuiltSource: prebuiltZip, Backend: "auto", PlatformInfo: &lin,
		GPUProbe: linGPU, DiskFreeFn: diskOK,
		VenvCreatorFn: func(o string) (string, error) { return makeFakePolystrataVenv(t, o, "Linux"), nil },
		PipInstallerFn: func(_ string, _ string, extra []string) error {
			pipWheels = append([]string(nil), extra...)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("PreparePolystrata --engine-only failed: %v", err)
	}
	if engRes["backend"] != "cuda" || engRes["version"] != "0.2.20" || len(pipWheels) != 2 {
		t.Fatalf("unexpected engine-only res=%+v wheels=%+v", engRes, pipWheels)
	}
	// Rollback on bad prebuilt
	badWin := writeTestZip(t, filepath.Join(tmp, "strata-poly-windows-x64.zip"), []testTarItem{
		{name: "strata-poly.exe", body: makeFakePE(0x8664), exec: true},
	})
	_, err = PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: outDir, DataDir: dataDir, Source: srcTar, EngineOnly: true, Resume: true,
		PrebuiltSource: badWin, Backend: "cuda", PlatformInfo: &lin, GPUProbe: linGPU, DiskFreeFn: diskOK,
		VenvCreatorFn:  func(o string) (string, error) { return makeFakePolystrataVenv(t, o, "Linux"), nil },
		PipInstallerFn: func(string, string, []string) error { return nil },
	})
	requirePrepReason(t, err, "polystrata_runtime_invalid")
	if !psIsRegularFilePath(filepath.Join(outDir, "terminal", "engine-poly", "strata-poly")) {
		t.Fatal("existing prebuilt binary should remain intact after rollback")
	}

	// Preserve user installation fields + user config keys during AcquirePolystrataModel
	instFile := engRes["installation_path"].(string)
	instDoc := readJSONFileMap(t, instFile)
	instDoc["environment"] = map[string]any{"CUDA_VISIBLE_DEVICES": "0"}
	instDoc["version"] = "v0.2.20-poly.9"
	rawInst, _ := json.MarshalIndent(instDoc, "", "  ")
	_ = os.WriteFile(instFile, rawInst, 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "strata-q2_0.json"),
		[]byte(`{"exe":"`+filepath.Join(outDir, "terminal", "engine-poly", "strata-poly")+`","cwd":"`+outDir+`","args":[],"sampling":{"temperature":0.6},"env":{"USER_OPT":"1"}}`), 0o644)

	ctxSz := 32768
	var acqEvents []TransferProgress
	acqEm := NewProgressEmitter(nil, func(ev TransferProgress) { acqEvents = append(acqEvents, ev) })
	acqEm.SetMinInterval(0)
	acqRes, err := AcquirePolystrataModel(context.Background(), PolystrataModelAcquireOptions{
		InstallationPath: instFile, Family: "qwen", ModelSize: "Q2_0", ContextSize: &ctxSz,
		Backend: "cuda", ModelSource: "modelscope", ProxyOrigin: "http://127.0.0.1:7890",
		PlatformInfo: &lin, DiskFreeFn: diskOK, Emitter: acqEm,
	})
	if err != nil {
		t.Fatalf("AcquirePolystrataModel failed: %v", err)
	}
	wantCfg, _ := filepath.EvalSymlinks(filepath.Join(dataDir, "strata-q2_0.json"))
	if acqRes["model_config_path"] != wantCfg || psExistsLstat(filepath.Join(outDir, "terminal", "strata-q2_0.json")) {
		t.Fatalf("config not canonicalized: res=%+v", acqRes)
	}
	mergedCfg := readJSONFileMap(t, wantCfg)
	if samp, _ := mergedCfg["sampling"].(map[string]any); samp["temperature"] != 0.6 {
		t.Fatalf("user sampling not preserved: %+v", mergedCfg)
	}
	refreshed := readJSONFileMap(t, instFile)
	if refreshed["version"] != "v0.2.20-poly.9" {
		t.Fatalf("user version not preserved in installation.json: %+v", refreshed)
	}
	foundDL := false
	for _, ev := range acqEvents {
		if ev.Stage == "downloading_model" && ev.DownloadedBytes == 512 {
			foundDL = true
		}
	}
	if !foundDL {
		t.Fatalf("expected downloading_model progress event, got %+v", acqEvents)
	}
}

func TestPolystrataFullPrepareTextModeEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake venv wrapper")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for fake setup.py")
	}
	tmp := t.TempDir()
	diskOK := func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }
	mac := [2]string{"Darwin", "arm64"}
	mac15 := "15.4"
	fakeSetup := `import json, os, sys
from pathlib import Path
args = sys.argv[1:]
assert "--yes" in args and "--no-start" in args and "--data-dir" in args, args
assert os.environ.get("XDG_CONFIG_HOME", "").endswith(".inferyard-config")
data_dir = Path(args[args.index("--data-dir") + 1])
root = Path(__file__).resolve().parent.parent
print("=== Step 3: Build engine ===", flush=True)
print("[ 50%] Building CXX object", flush=True)
print("=== Step 5: Download model ===", flush=True)
print("weights.gguf: 1.0 / 2.0 GiB (50.0%)", flush=True)
print("secret Bearer topsecret12345", flush=True)
eng = root / "engine" / "build-metal"
eng.mkdir(parents=True, exist_ok=True)
exe = eng / "strata"
exe.write_text("#!/bin/sh\nexit 0\n")
exe.chmod(0o755)
pack = data_dir / "packs" / "q4"
pack.mkdir(parents=True, exist_ok=True)
(data_dir / "strata-q4.json").write_text(json.dumps({"exe": str(exe), "cwd": str(root / "engine"), "args": ["--pack", str(pack)], "model_name": "qwen-q4"}))
`
	srcTar := makePolystrataSourceTar(t, filepath.Join(tmp, "ps-src.tar.gz"), fakeSetup)
	outDir := filepath.Join(tmp, "iso", "ps-mac")
	dataDir := filepath.Join(tmp, "iso", "data")
	var events []TransferProgress
	em := NewProgressEmitter(nil, func(ev TransferProgress) { events = append(events, ev) })
	em.SetMinInterval(0)
	res, err := PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: outDir, DataDir: dataDir, Source: srcTar, ModelSource: "modelscope",
		PlatformInfo: &mac, MacOSVersion: &mac15, XcodeCLTCheck: func() bool { return true },
		DiskFreeFn:    diskOK,
		VenvCreatorFn: func(o string) (string, error) { return makeFakePolystrataVenv(t, o, "Darwin"), nil },
		Emitter:       em,
	})
	if err != nil {
		t.Fatalf("PreparePolystrata full failed: %v", err)
	}
	inst, _ := res["installation"].(map[string]any)
	if res["ready_to_run"] != true || inst["family"] != "polystrata" {
		t.Fatalf("unexpected full prepare result: %+v", res)
	}
	logRaw, err := os.ReadFile(res["log_path"].(string))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if strings.Contains(string(logRaw), "topsecret12345") {
		t.Fatalf("setup log leaked secret: %s", string(logRaw))
	}
	if len(events) < 4 {
		t.Fatalf("expected multiple progress events, got %d", len(events))
	}
}

func TestPolystrataEngineOnlySkipsBrokenUVShimOnPythonFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake uv/python wrapper")
	}
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uvLog := filepath.Join(tmp, "uv-calls.log")
	pipLog := filepath.Join(tmp, "pip-calls.log")

	brokenUV := filepath.Join(binDir, "uv")
	uvScript := "#!/bin/sh\necho \"$*\" >> \"" + uvLog + "\"\nexit 1\n"
	if err := os.WriteFile(brokenUV, []byte(uvScript), 0o755); err != nil {
		t.Fatal(err)
	}

	fakePy := filepath.Join(binDir, "python3.12")
	pyScript := `#!/bin/sh
case "$1:$2:$3" in
  -c:*sys.version_info*)
    printf '3.12\n%s\n' "$0"
    exit 0
    ;;
  -c:*import\ venv*)
    exit 0
    ;;
  -m:venv:--help)
    exit 0
    ;;
  -m:venv:*)
    vdir="$3"
    /bin/mkdir -p "$vdir/bin"
    /bin/cat > "$vdir/bin/python" <<'EOF'
#!/bin/sh
if [ "$1" = "-m" ] && [ "$2" = "pip" ]; then
  echo "$*" >> "` + pipLog + `"
  exit 0
fi
exit 0
EOF
    /bin/chmod +x "$vdir/bin/python"
    /bin/cp "$vdir/bin/python" "$vdir/bin/python3"
    exit 0
    ;;
esac
exit 1
`
	if err := os.WriteFile(fakePy, []byte(pyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	srcTar := makePolystrataSourceTar(t, filepath.Join(tmp, "src.tar.gz"), "")
	prebuiltZip := writeTestZip(t, filepath.Join(tmp, "strata-poly-darwin-arm64-metal.zip"), []testTarItem{
		{name: "pkg/strata-poly", body: makeFakeMachO(0x0100000C), exec: true},
		{name: "pkg/BUILD.json", body: []byte(`{"version":"0.2.20"}`)},
	})
	mac := [2]string{"Darwin", "arm64"}
	mac15 := "15.4"
	outDir := filepath.Join(tmp, "engines", "ps-mac")
	dataDir := filepath.Join(tmp, "data")
	if err := os.MkdirAll(filepath.Dir(outDir), 0o755); err != nil {
		t.Fatal(err)
	}
	diskOK := func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }

	_, err := PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: outDir, DataDir: dataDir, Source: srcTar, EngineOnly: true,
		PrebuiltSource: prebuiltZip, Backend: "metal", PlatformInfo: &mac,
		MacOSVersion: &mac15, DiskFreeFn: diskOK,
		Env: map[string]string{"PATH": binDir},
	})
	if err != nil {
		t.Fatalf("PreparePolystrata failed with broken uv shim + working python3.12: %v", err)
	}
	uvRaw, _ := os.ReadFile(uvLog)
	if strings.Contains(string(uvRaw), "pip") {
		t.Fatalf("broken uv shim must not be invoked for pip install after Python fallback; calls:\n%s", string(uvRaw))
	}
	pipRaw, err := os.ReadFile(pipLog)
	if err != nil || !strings.Contains(string(pipRaw), "pip install") {
		t.Fatalf("expected venv python pip install to run, got err=%v log=%q", err, string(pipRaw))
	}
}
