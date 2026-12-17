package provisioning

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestPolystrataSetupAndAcquirePropagateMirrorEnvToSubprocess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake venv wrapper")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required for fake setup.py")
	}
	t.Setenv("HF_ENDPOINT", "https://inherited-parent.example")
	t.Setenv("HF_HUB_DISABLE_XET", "")

	tmp := t.TempDir()
	diskOK := func(string) (int64, error) { return 500 * 1024 * 1024 * 1024, nil }
	linGPU := func(context.Context, string) map[string]any {
		return map[string]any{"devices": []map[string]any{{"vendor": "nvidia", "driver_version": "580.65"}}}
	}
	lin := [2]string{"Linux", "x64"}
	envLog := filepath.Join(tmp, "child-env.jsonl")
	fakeSetup := `import json, os, sys
from pathlib import Path
args = sys.argv[1:]
with open(` + fmt.Sprintf("%q", envLog) + `, "a", encoding="utf-8") as f:
    f.write(json.dumps({
        "hf_endpoint": os.environ.get("HF_ENDPOINT", ""),
        "disable_xet": os.environ.get("HF_HUB_DISABLE_XET", ""),
        "strata_source": os.environ.get("STRATA_SOURCE", ""),
        "http_proxy": os.environ.get("HTTP_PROXY", ""),
        "https_proxy": os.environ.get("HTTPS_PROXY", ""),
        "no_proxy": os.environ.get("NO_PROXY", ""),
    }) + "\n")
data_dir = Path(args[args.index("--data-dir") + 1])
root = Path(__file__).resolve().parent.parent
eng = root / "engine" / "build-metal"
eng.mkdir(parents=True, exist_ok=True)
exe = eng / "strata"
exe.write_text("#!/bin/sh\nexit 0\n")
exe.chmod(0o755)
pack = data_dir / "packs" / "q2_0"
pack.mkdir(parents=True, exist_ok=True)
cfg = root / "terminal" / "strata-q2_0.json"
cfg.write_text(json.dumps({"exe": str(exe), "cwd": str(root / "engine"), "args": ["--pack", str(pack), "--max-context", "8192"], "model_name": "qwen-q2_0"}))
if "--output" in args:
    print(json.dumps({"schema_version": 1, "event": "done", "run_config": str(cfg)}), flush=True)
`
	srcTar := makePolystrataSourceTar(t, filepath.Join(tmp, "src.tar.gz"), fakeSetup)
	outDir := filepath.Join(tmp, "engines", "ps-mirror")
	_ = os.MkdirAll(filepath.Dir(outDir), 0o755)
	dataDir := filepath.Join(tmp, "data")
	callerEnv := psEnvMap(nil)
	delete(callerEnv, "STRATA_SOURCE")
	callerEnv["HF_ENDPOINT"] = "https://hf-mirror.com"
	callerEnv["HF_HUB_DISABLE_XET"] = "1"

	prepRes, err := PreparePolystrata(context.Background(), PolystrataPrepareOptions{
		OutDir: outDir, DataDir: dataDir, Source: srcTar,
		Family: "qwen", ModelSize: "Q2_0", Backend: "cuda", ModelSource: "huggingface",
		ProxyOrigin:  "http://127.0.0.1:7890",
		PlatformInfo: &lin, GPUProbe: linGPU, DiskFreeFn: diskOK, Env: callerEnv,
		VenvCreatorFn: func(o string) (string, error) { return makeFakePolystrataVenv(t, o, "Linux"), nil },
	})
	if err != nil {
		t.Fatalf("PreparePolystrata failed: %v", err)
	}
	if val, mutated := callerEnv["STRATA_SOURCE"]; mutated {
		t.Fatalf("PreparePolystrata mutated caller Env map: unexpected STRATA_SOURCE=%q", val)
	}

	instFile := prepRes["installation_path"].(string)
	_, err = AcquirePolystrataModel(context.Background(), PolystrataModelAcquireOptions{
		InstallationPath: instFile, Family: "qwen", ModelSize: "Q2_0",
		Backend: "cuda", ModelSource: "huggingface",
		ProxyOrigin:  "http://127.0.0.1:7890",
		PlatformInfo: &lin, DiskFreeFn: diskOK, Env: callerEnv,
	})
	if err != nil {
		t.Fatalf("AcquirePolystrataModel failed: %v", err)
	}
	if val, mutated := callerEnv["STRATA_SOURCE"]; mutated {
		t.Fatalf("AcquirePolystrataModel mutated caller Env map: unexpected STRATA_SOURCE=%q", val)
	}

	// Also verify inherited STRATA_SOURCE=modelscope / ms keeps ProxyOrigin even when HF_ENDPOINT is set.
	msEnv := psEnvMap(nil)
	delete(msEnv, "NO_PROXY")
	delete(msEnv, "no_proxy")
	msEnv["HF_ENDPOINT"] = "https://hf-mirror.com"
	msEnv["STRATA_SOURCE"] = "modelscope"
	_, err = AcquirePolystrataModel(context.Background(), PolystrataModelAcquireOptions{
		InstallationPath: instFile, Family: "qwen", ModelSize: "Q2_0",
		Backend: "cuda", ModelSource: "",
		ProxyOrigin:  "http://127.0.0.1:7890",
		PlatformInfo: &lin, DiskFreeFn: diskOK, Env: msEnv,
	})
	if err != nil {
		t.Fatalf("AcquirePolystrataModel(inherited modelscope) failed: %v", err)
	}
	msAliasEnv := psEnvMap(nil)
	delete(msAliasEnv, "NO_PROXY")
	delete(msAliasEnv, "no_proxy")
	msAliasEnv["HF_ENDPOINT"] = "https://hf-mirror.com"
	msAliasEnv["STRATA_SOURCE"] = "ms"
	_, err = AcquirePolystrataModel(context.Background(), PolystrataModelAcquireOptions{
		InstallationPath: instFile, Family: "qwen", ModelSize: "Q2_0",
		Backend: "cuda", ModelSource: "",
		ProxyOrigin:  "http://127.0.0.1:7890",
		PlatformInfo: &lin, DiskFreeFn: diskOK, Env: msAliasEnv,
	})
	if err != nil {
		t.Fatalf("AcquirePolystrataModel(inherited ms alias) failed: %v", err)
	}

	raw, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("read child env log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 child setup.py runs (prepare + hf acquire + 2 inherited modelscope), got %d: %s", len(lines), string(raw))
	}
	for i, line := range lines {
		var got map[string]string
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d invalid json %q: %v", i, line, err)
		}
		switch i {
		case 0:
			if got["hf_endpoint"] != "https://hf-mirror.com" || got["disable_xet"] != "1" || got["strata_source"] != "huggingface" {
				t.Fatalf("prepare run received unexpected env: %+v", got)
			}
			if got["https_proxy"] != "http://127.0.0.1:7890" || !strings.Contains(got["no_proxy"], "hf-mirror.com") || !strings.Contains(got["no_proxy"], "hf.co") || !strings.Contains(got["no_proxy"], "huggingface.co") {
				t.Fatalf("prepare run expected proxy preserved with hf-mirror/hf.co/huggingface.co in NO_PROXY, got %+v", got)
			}
		case 1:
			if got["hf_endpoint"] != "https://hf-mirror.com" || got["disable_xet"] != "1" || got["strata_source"] != "huggingface" {
				t.Fatalf("acquire run received unexpected env: %+v", got)
			}
			if got["http_proxy"] != "" || got["https_proxy"] != "" || got["no_proxy"] != "*" {
				t.Fatalf("acquire run with HF mirror expected direct proxy bypass (NO_PROXY=*), got %+v", got)
			}
		case 2, 3:
			if got["https_proxy"] != "http://127.0.0.1:7890" || got["no_proxy"] != "" {
				t.Fatalf("inherited modelscope run %d must preserve baseline proxy without adding NO_PROXY, got %+v", i, got)
			}
		}
	}
}

func envListLookup(env []string, key string) (string, bool, int) {
	count := 0
	var last string
	var found bool
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(k, key) {
			count++
			last = v
			found = true
		}
	}
	return last, found, count
}

func TestPolystrataPrepareSetupEnvDisableXetForHFMirror(t *testing.T) {
	root := t.TempDir()

	// 1. Both jsonl and text modes inject HF_HUB_DISABLE_XET=1 when HF mirror is active and unset/blank.
	for _, mode := range []string{"jsonl", "text"} {
		for _, tc := range []struct {
			name string
			env  map[string]string
		}{
			{
				name: "unset",
				env:  map[string]string{"HF_ENDPOINT": "https://hf-mirror.com"},
			},
			{
				name: "whitespace",
				env:  map[string]string{"HF_ENDPOINT": "https://hf-mirror.com", "HF_HUB_DISABLE_XET": "   "},
			},
			{
				name: "lowercase_empty",
				env:  map[string]string{"HF_ENDPOINT": "https://mirror.corp.example/hf", "hf_hub_disable_xet": ""},
			},
		} {
			t.Run(mode+"_"+tc.name, func(t *testing.T) {
				got, err := psPrepareSetupEnv(root, "huggingface", "http://127.0.0.1:7890", mode, tc.env)
				if err != nil {
					t.Fatalf("psPrepareSetupEnv: %v", err)
				}
				val, ok, count := envListLookup(got, "HF_HUB_DISABLE_XET")
				if !ok || val != "1" || count != 1 {
					t.Fatalf("expected single HF_HUB_DISABLE_XET=1, got val=%q ok=%v count=%d env=%v", val, ok, count, got)
				}
				if _, mutated := tc.env["HF_HUB_DISABLE_XET"]; tc.name == "unset" && mutated {
					t.Fatal("psPrepareSetupEnv must not mutate caller env map")
				}
			})
		}
	}

	// 2. Explicit caller value (including case-insensitive key) is preserved.
	for _, mode := range []string{"jsonl", "text"} {
		for _, key := range []string{"HF_HUB_DISABLE_XET", "hf_hub_disable_xet"} {
			got, err := psPrepareSetupEnv(root, "huggingface", "", mode, map[string]string{
				"HF_ENDPOINT": "https://hf-mirror.com",
				key:           "0",
			})
			if err != nil {
				t.Fatalf("psPrepareSetupEnv(%s, %s=0): %v", mode, key, err)
			}
			val, ok, count := envListLookup(got, "HF_HUB_DISABLE_XET")
			if !ok || val != "0" || count != 1 {
				t.Fatalf("expected explicit %s=0 preserved in %s mode, got val=%q ok=%v count=%d", key, mode, val, ok, count)
			}
		}
	}

	// 3. Non-mirror HF and ModelScope sources must not inject HF_HUB_DISABLE_XET.
	noInjectCases := []struct {
		name        string
		modelSource string
		mode        string
		env         map[string]string
	}{
		{
			name:        "modelscope_arg",
			modelSource: "modelscope",
			mode:        "jsonl",
			env:         map[string]string{"HF_ENDPOINT": "https://hf-mirror.com"},
		},
		{
			name:        "modelscope_inherited",
			modelSource: "",
			mode:        "text",
			env:         map[string]string{"HF_ENDPOINT": "https://hf-mirror.com", "STRATA_SOURCE": "modelscope"},
		},
		{
			name:        "ms_alias_inherited",
			modelSource: "",
			mode:        "jsonl",
			env:         map[string]string{"HF_ENDPOINT": "https://hf-mirror.com", "STRATA_SOURCE": "ms"},
		},
		{
			name:        "canonical_hf_unset",
			modelSource: "huggingface",
			mode:        "jsonl",
			env:         map[string]string{},
		},
		{
			name:        "canonical_hf_origin",
			modelSource: "huggingface",
			mode:        "text",
			env:         map[string]string{"HF_ENDPOINT": "https://huggingface.co"},
		},
		{
			name:        "canonical_hf_co",
			modelSource: "huggingface",
			mode:        "jsonl",
			env:         map[string]string{"HF_ENDPOINT": "https://hf.co"},
		},
	}
	for _, tc := range noInjectCases {
		t.Run("no_inject_"+tc.name, func(t *testing.T) {
			got, err := psPrepareSetupEnv(root, tc.modelSource, "", tc.mode, tc.env)
			if err != nil {
				t.Fatalf("psPrepareSetupEnv(%s): %v", tc.name, err)
			}
			if val, ok, _ := envListLookup(got, "HF_HUB_DISABLE_XET"); ok {
				t.Fatalf("expected HF_HUB_DISABLE_XET not injected for %s, got %q", tc.name, val)
			}
		})
	}
}
