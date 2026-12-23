package preparation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/tuning"
)

func TestCandidateCreateLocalBatchFamiliesAndGuards(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Batch", 16384)
	llamaDir := filepath.Join(tmp, "bin")
	llamaExe := candTestLlamaBin(t, llamaDir)
	instFile := writeTestInstallation(t, filepath.Join(llamaDir, "installation.json"), "llama-cpp", llamaExe, llamaDir, []string{llamaDir}, "", nil)
	results := filepath.Join(tmp, "results")

	// Prompt-cache guard on community route + automatic local routing.
	_, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: gguf, Engine: llamaExe,
		Bundle: "zh-context-speed", Results: results, Out: filepath.Join(tmp, "cand-pc-err"), PromptCache: "disabled",
	})
	assertPrepReason(t, err, "local_engine_installation_required")
	routeRes, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Model: gguf, Engine: llamaExe, Bundle: "zh-smoke", Results: results,
		Out: filepath.Join(tmp, "cand-local-route"), PromptCache: "disabled", EnvSnapshot: candStubEnv,
	})
	if err != nil || routeRes["family"] != "llama-cpp" {
		t.Fatalf("local route failed: %v err=%v", routeRes, err)
	}

	// Batch 2 bundles (zh-smoke + zh-svg-pelican) -> context raised to model cap 16384; SVG timeout 1200 vs smoke 600.
	out1, out2 := filepath.Join(tmp, "cand-1"), filepath.Join(tmp, "cand-2")
	res, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundles: []string{"zh-smoke", "zh-svg-pelican"}, Outs: []string{out1, out2}, EnvSnapshot: candStubEnv,
	})
	if err != nil || len(res["candidates"].([]any)) != 2 {
		t.Fatalf("batch create failed: %v err=%v", res, err)
	}
	cfg1, _ := config.LoadConfig(filepath.Join(out1, "candidate.toml"))
	cfg2, _ := config.LoadConfig(filepath.Join(out2, "candidate.toml"))
	if cfg1["conditions"].(map[string]any)["context_size"] != int64(16384) ||
		cfg1["execution"].(map[string]any)["timeout_seconds"] != int64(600) ||
		cfg2["execution"].(map[string]any)["timeout_seconds"] != int64(1200) ||
		cfg1["generation"].(map[string]any)["max_tokens"] != int64(4096) ||
		cfg2["generation"].(map[string]any)["max_tokens"] != int64(16384-256) {
		t.Fatalf("unexpected batch budgets: cfg1=%+v cfg2=%+v", cfg1["generation"], cfg2["generation"])
	}

	// Guards: duplicate bundle, duplicate out, existing out, unsupported platform.
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundles: []string{"zh-smoke", "zh-smoke"}, Outs: []string{filepath.Join(tmp, "d1"), filepath.Join(tmp, "d2")},
	})
	assertPrepReason(t, err, "invalid_input")
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundles: []string{"zh-smoke", "zh-core"}, Outs: []string{filepath.Join(tmp, "dup"), filepath.Join(tmp, "dup")},
	})
	assertPrepReason(t, err, "output_exists")
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundle: "zh-smoke", Out: out1,
	})
	assertPrepReason(t, err, "output_exists")
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundle: "zh-smoke", Out: filepath.Join(tmp, "bad-arch"), System: "Linux", Arch: "arm64",
	})
	assertPrepReason(t, err, "unsupported_platform")

	// NInfer model kind & config build.
	nfPath := writeBytes(t, filepath.Join(tmp, "m.ninfer"), []byte("nf"), 0o644)
	if k, err := candModelKind(nfPath); err != nil || k != "ninfer" {
		t.Fatalf("candModelKind(ninfer) = %q, %v", k, err)
	}
	nfInst := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": "ninfer",
		"executable": filepath.Join(tmp, "ninfer-serve"), "working_directory": tmp, "runtime_roots": []any{tmp}, "environment": map[string]any{},
	}
	nfCfg, _, _, err := candBuildLocalConfig(
		&candBatchContext{family: "ninfer", system: "Linux", results: results, port: 8080, environment: map[string]any{}, installation: nfInst, runtime: map[string]any{"installation": nfInst}},
		candBundleTarget{resolvedPath: filepath.Join(tmp, "b.json"), bundle: map[string]any{"version": "1"}, out: filepath.Join(tmp, "nf-out")},
		candPreparedLaunch{model: nfPath, args: []string{nfPath, "--max-context", "4096", "--model-id", "nf", "--host", "127.0.0.1", "--port", "8080"}, cwd: tmp, context: 4096, served: "nf", backend: "cuda"},
		"NInfer", evidence.SHA256Bytes([]byte("tpl")),
	)
	if err != nil || nfCfg["model"].(map[string]any)["kind"] != "ninfer" {
		t.Fatalf("candBuildLocalConfig ninfer failed: %v", err)
	}

	// vLLM Linux CUDA/CPU, Darwin Metal, platform guards.
	if _, _, err := config.CheckFamilyPlatform("vllm"); err == nil {
		vllmDir := filepath.Join(tmp, "vllm-venv")
		vllmPy := writeBytes(t, filepath.Join(vllmDir, "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
		vllmInst := writeTestInstallation(t, filepath.Join(vllmDir, "installation.json"), "vllm", vllmPy, vllmDir, []string{vllmDir}, "", nil)
		dirModel := writeTestDirModel(t, filepath.Join(tmp, "dir-model"), map[string]any{"max_position_embeddings": 32768}, nil)
		outCUDA := filepath.Join(tmp, "vllm-cuda")
		if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: vllmInst, Model: dirModel, Results: results, Bundle: "zh-smoke", Out: outCUDA,
			System: "Linux", Arch: "x64", EnvSnapshot: candStubEnv,
			NVIDIAProbe: func(context.Context) map[string]any { return map[string]any{"status": "observed"} },
		}); err != nil {
			t.Fatalf("vllm Linux CUDA: %v", err)
		}
		cfgCUDA, _ := config.LoadConfig(filepath.Join(outCUDA, "candidate.toml"))
		argsCUDA, _ := stringSliceFromAny(cfgCUDA["engine"].(map[string]any)["startup_args"])
		if cfgCUDA["engine"].(map[string]any)["backend"] != "cuda" || slices.Contains(argsCUDA, "--enforce-eager") {
			t.Fatalf("unexpected vllm CUDA engine: %+v", cfgCUDA["engine"])
		}
		_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: vllmInst, Model: dirModel, Results: results, Bundle: "zh-smoke", Out: filepath.Join(tmp, "vllm-win"),
			System: "Windows", Arch: "x64", EnvSnapshot: candStubEnv,
		})
		assertPrepReason(t, err, "unsupported_platform")
	}

	// Darwin arm64: MLX formal script materialization + oMLX omlx-base creation.
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		stateDir := filepath.Join(tmp, "mlx-state")
		mlxModel := writeTestDirModel(t, filepath.Join(tmp, "mlx-4bit"), map[string]any{"max_position_embeddings": 32768}, nil)
		mlxVenv := filepath.Join(tmp, "mlx-venv")
		mlxPy := writeBytes(t, filepath.Join(mlxVenv, "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
		mlxInst := writeTestInstallation(t, filepath.Join(mlxVenv, "installation.json"), "mlx-lm", mlxPy, mlxVenv, []string{mlxVenv}, "", nil)
		mlxOut := filepath.Join(tmp, "cand-mlx")
		if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: mlxInst, Model: mlxModel, Results: results, Bundle: "zh-smoke", Out: mlxOut, MLXStateDir: stateDir, EnvSnapshot: candStubEnv,
		}); err != nil {
			t.Fatalf("mlx-lm candidate: %v", err)
		}
		cfgM, _ := config.LoadConfig(filepath.Join(mlxOut, "candidate.toml"))
		argsM, _ := stringSliceFromAny(cfgM["engine"].(map[string]any)["startup_args"])
		mat, _ := MaterializeFormalMLXScript(stateDir)
		if len(argsM) == 0 || argsM[0] != mat.FormalPath {
			t.Fatalf("expected %q in startup_args[0], got %v", mat.FormalPath, argsM)
		}
		omlxDir := filepath.Join(tmp, "omlx-bin")
		omlxExe := writeBytes(t, filepath.Join(omlxDir, "omlx"), []byte("#!/bin/sh\n"), 0o755)
		omlxInst := writeTestInstallation(t, filepath.Join(omlxDir, "installation.json"), "omlx", omlxExe, omlxDir, []string{omlxDir}, "", nil)
		omlxOut := filepath.Join(tmp, "cand-omlx")
		if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: omlxInst, Model: mlxModel, Results: results, Bundle: "zh-smoke", Out: omlxOut, EnvSnapshot: candStubEnv,
		}); err != nil {
			t.Fatalf("omlx candidate: %v", err)
		}
		if st, err := os.Stat(filepath.Join(omlxOut, "omlx-base")); err != nil || !st.IsDir() {
			t.Fatalf("missing omlx-base dir: %v", err)
		}
	}
}

func TestCandidateCreateLocalAdoptionAndStrataQwen4Effort(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "model.gguf"), "Qwen3-Adopt", 32768)
	ggufReal, _ := evidence.ResolvePathStrict(gguf)
	llamaDir := filepath.Join(tmp, "llama-bin")
	llamaExe := candTestLlamaBin(t, llamaDir)
	llamaReal, _ := evidence.ResolvePathStrict(llamaExe)
	instFile := writeTestInstallation(t, filepath.Join(llamaDir, "installation.json"), "llama-cpp", llamaExe, llamaDir, []string{llamaDir}, "", nil)
	altCWD := filepath.Join(tmp, "alt-cwd")
	_ = os.MkdirAll(altCWD, 0o755)
	altCWDReal, _ := evidence.ResolvePathStrict(altCWD)
	results := filepath.Join(tmp, "results")

	// llama-cpp live PID adoption + bad SameUser rejection + symlink/.. preservation.
	adoptOut := filepath.Join(tmp, "cand-adopt")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundle: "zh-smoke", Out: adoptOut, ServicePID: IntPtr(4242), EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, StartTicks: 100, Executable: llamaReal, CWD: altCWDReal, SameUser: true,
				Argv: []string{llamaReal, "-m", ggufReal, "-ngl", "0", "-c", "4096", "--alias", "live-model", "--host", "127.0.0.1", "--port", "48857"},
			}, nil
		},
	}); err != nil {
		t.Fatalf("llama live adoption: %v", err)
	}
	cfg, _ := config.LoadConfig(filepath.Join(adoptOut, "candidate.toml"))
	if eng := cfg["engine"].(map[string]any); eng["backend"] != "cpu" || eng["served_model"] != "live-model" || eng["working_directory"] != altCWDReal {
		t.Fatalf("unexpected adopted engine: %+v", eng)
	}
	_, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results, Bundle: "zh-smoke", Out: filepath.Join(tmp, "cand-bad-user"), ServicePID: IntPtr(4243),
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{PID: pid, Executable: llamaReal, CWD: altCWDReal, SameUser: false, Argv: []string{llamaReal}}, nil
		},
	})
	assertPrepReason(t, err, "local_engine_service_unavailable")

	// Strata live adoption + mismatched model asset + Qwen4 prepared reasoning_effort preserved.
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, hostTestSystem())
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataPyReal, _ := evidence.ResolvePathStrict(strataPy)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")}, "", nil)
	packDir := filepath.Join(tmp, "pack")
	packDirReal, _ := evidence.ResolvePath(packDir)
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	liveCfg := writeJSONFixture(t, filepath.Join(packDir, "strata-live.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Live",
		"args": []string{"--pack", packDirReal, "--max-context", "12288"},
	})
	liveCfgReal, _ := evidence.ResolvePathStrict(liveCfg)
	serverPy := filepath.Join(termDirReal, "serve", "server.py")
	strataOut := filepath.Join(tmp, "cand-strata-adopt")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: strataInst, Model: liveCfgReal, Results: results, Bundle: "zh-smoke", Out: strataOut, ServicePID: IntPtr(5151), EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, Executable: strataPyReal, CWD: strataRootReal, SameUser: true,
				Argv: []string{strataPyReal, serverPy, "--engine", "strata", "--config", liveCfgReal, "--host", "127.0.0.1", "--port", "48857"},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Strata live adoption: %v", err)
	}
	sCfg, _ := config.LoadConfig(filepath.Join(strataOut, "candidate.toml"))
	if sCfg["conditions"].(map[string]any)["context_size"] != int64(12288) || sCfg["engine"].(map[string]any)["served_model"] != "Strata-Live" {
		t.Fatalf("unexpected strata adopted config: %+v", sCfg)
	}

	q4Dir := filepath.Join(tmp, "qwen4-compact")
	experts := writeBytes(t, filepath.Join(q4Dir, "Qwen4-35B-A3B-Compact.strata"), []byte("experts"), 0o644)
	ple := writeBytes(t, filepath.Join(q4Dir, "ple.gguf"), []byte("ple"), 0o644)
	writeJSONFixture(t, filepath.Join(q4Dir, "tokenizer_config.json"), map[string]any{"chat_template": "tpl"})
	q4Cfg := writeJSONFixture(t, filepath.Join(q4Dir, "strata-qwen4.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "arch": "qwen4exp_q4_lite", "model_name": "qwen4-35b-a3b-compact",
		"tokenizer": q4Dir, "reasoning_effort": "off", "args": []string{"--model", experts, "--ple-gguf", ple, "--max-context", "8192"},
	})
	q4Out := filepath.Join(tmp, "cand-q4")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: strataInst, Model: q4Cfg, Results: results, Bundle: "zh-smoke", Out: q4Out, EnvSnapshot: candStubEnv,
	}); err != nil {
		t.Fatalf("Qwen4 local candidate: %v", err)
	}
	qCfg, _ := config.LoadConfig(filepath.Join(q4Out, "candidate.toml"))
	if gen := qCfg["generation"].(map[string]any); gen["reasoning_mode"] != nil || gen["max_tokens"] != int64(512) {
		t.Fatalf("expected Qwen4 reasoning_effort preserved and budget_mode=off, got %+v", gen)
	}
}

func TestCandidateCreateLocalSplashStage2AdoptionAndTamperGuards(t *testing.T) {
	if _, _, err := config.CheckFamilyPlatform("splash"); err != nil {
		t.Skipf("splash host platform guard: %v", err)
	}
	tmp := t.TempDir()
	root := filepath.Join(tmp, "splash-runtime")
	mkBin := func(rel string) string { return writeBytes(t, filepath.Join(root, rel), []byte("#!/bin/sh\n"), 0o755) }
	wrapper := mkBin("splash")
	py := mkBin(filepath.Join("python", "bin", "python3"))
	core := mkBin(filepath.Join("engine", "splash"))
	writeBytes(t, filepath.Join(root, "install", "launcher.py"), []byte("# launcher\n"), 0o644)
	outsideBin := writeBytes(t, filepath.Join(tmp, "evil", "splash"), []byte("#!/bin/sh\n"), 0o755)

	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Splash", 32768)
	ggufReal, err := evidence.ResolvePathStrict(gguf)
	if err != nil {
		t.Fatal(err)
	}
	otherGGUF := candTestGGUFWithTemplate(t, filepath.Join(tmp, "other.gguf"), "Qwen3-Other", 32768)
	otherGGUFReal, err := evidence.ResolvePathStrict(otherGGUF)
	if err != nil {
		t.Fatal(err)
	}
	preparedDir := filepath.Join(tmp, "prepared")
	if err := os.MkdirAll(filepath.Join(preparedDir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ggufReal, filepath.Join(preparedDir, "target", filepath.Base(ggufReal))); err != nil {
		t.Fatal(err)
	}
	otherPreparedDir := filepath.Join(tmp, "prepared-other")
	if err := os.MkdirAll(filepath.Join(otherPreparedDir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(otherGGUFReal, filepath.Join(otherPreparedDir, "target", filepath.Base(otherGGUFReal))); err != nil {
		t.Fatal(err)
	}
	results := filepath.Join(tmp, "results")

	// 1. Valid stage-2 adoption with alias, --max-context, and tuning flags.
	liveArgv := []string{
		py, "-B", "-s", "-P", "-m", "server.server", preparedDir,
		"--model", "local/qwen", "--served-model-name", "qwen-alias", "--announce-served-name",
		"--binary", core, "--host", "127.0.0.1", "--port", "48857", "--max-context", "16384",
		"--no-webui", "--kv-format", "int8", "--weights", "original", "--max-concurrent-requests", "2",
	}
	outDir := filepath.Join(tmp, "cand-splash-adopt")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Engine: wrapper, Model: gguf, Results: results, Bundle: "zh-smoke", Out: outDir,
		Port: IntPtr(48857), ContextSize: IntPtr(8192), ServicePID: IntPtr(4242),
		System: "Darwin", Arch: "arm64", EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, StartTicks: 100, Executable: py, CWD: root, SameUser: true, Argv: liveArgv,
			}, nil
		},
	}); err != nil {
		t.Fatalf("valid splash stage-2 adoption failed: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(outDir, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	eng := cfg["engine"].(map[string]any)
	cond := cfg["conditions"].(map[string]any)
	gotArgs, ok := stringSliceFromAny(eng["startup_args"])
	if !ok || len(gotArgs) == 0 || gotArgs[0] != "serve" {
		t.Fatalf("expected stage-1 serve startup_args, got %v", eng["startup_args"])
	}
	if cond["context_size"] != int64(16384) || eng["served_model"] != "qwen-alias" {
		t.Fatalf("unexpected adopted context/served: ctx=%v served=%v", cond["context_size"], eng["served_model"])
	}
	for _, want := range []string{"--model", "local/qwen", "--model-dir", ggufReal, "--served-model-name", "qwen-alias", "--announce-served-name", "--max-context", "16384", "--kv-format", "int8", "--weights", "original", "--max-concurrent-requests", "2"} {
		if !slices.Contains(gotArgs, want) {
			t.Fatalf("adopted startup_args %v missing %q", gotArgs, want)
		}
	}
	for _, forbid := range []string{"-m", "server.server", "--binary", "--no-webui"} {
		if slices.Contains(gotArgs, forbid) {
			t.Fatalf("adopted startup_args %v must not contain %q", gotArgs, forbid)
		}
	}
	// Downstream ValidateLocalStartup must accept the adopted config against live stage-2 process.
	if err := engines.ValidateLocalStartup(engines.StartupValidationInput{
		Family: "splash", ExpectedExecutable: wrapper, ExpectedCWD: strVal(eng["working_directory"]),
		DeclarationCWD: strVal(eng["working_directory"]), StartupArgs: gotArgs,
		ModelPath: ggufReal, ContextSize: 16384, Executable: py, Argv: liveArgv, CWD: root, PlatformSystem: "Darwin",
	}); err != nil {
		t.Fatalf("downstream ValidateLocalStartup failed: %v", err)
	}

	// 2. Valid stage-2 adoption where --served-model-name is a valid owner/repo alias distinct from --model.
	aliasArgv := []string{
		py, "-B", "-s", "-P", "-m", "server.server", preparedDir,
		"--model", "local/qwen", "--served-model-name", "org/custom-qwen", "--binary", core, "--port", "48857",
	}
	aliasOut := filepath.Join(tmp, "cand-splash-repo-alias")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Engine: wrapper, Model: gguf, Results: results, Bundle: "zh-smoke", Out: aliasOut,
		Port: IntPtr(48857), ContextSize: IntPtr(8192), ServicePID: IntPtr(4243),
		System: "Darwin", Arch: "arm64", EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, StartTicks: 100, Executable: py, CWD: root, SameUser: true, Argv: aliasArgv,
			}, nil
		},
	}); err != nil {
		t.Fatalf("valid splash repo alias adoption failed: %v", err)
	}
	aliasCfg, _ := config.LoadConfig(filepath.Join(aliasOut, "candidate.toml"))
	aliasEng := aliasCfg["engine"].(map[string]any)
	aliasArgs, _ := stringSliceFromAny(aliasEng["startup_args"])
	if aliasEng["served_model"] != "org/custom-qwen" || !slices.Contains(aliasArgs, "--served-model-name") || !slices.Contains(aliasArgs, "--announce-served-name") {
		t.Fatalf("expected repo alias flags preserved, got eng=%+v", aliasEng)
	}

	// 3. Tamper guards: outside-root --binary, mismatched --port, embedded --api-key,
	// invalid --max-context, missing prepared dir, and prepared dir pointing to another GGUF.
	for _, tc := range []struct {
		name   string
		argv   []string
		reason string
	}{
		{
			name:   "outside_root_binary",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", preparedDir, "--model", "local/qwen", "--binary", outsideBin, "--port", "48857"},
			reason: "local_engine_startup_mismatch",
		},
		{
			name:   "mismatched_port",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", preparedDir, "--model", "local/qwen", "--binary", core, "--port", "49999"},
			reason: "local_engine_startup_mismatch",
		},
		{
			name:   "embedded_api_key",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", preparedDir, "--model", "local/qwen", "--binary", core, "--port", "48857", "--api-key", "secret"},
			reason: "engine_credentials_forbidden",
		},
		{
			name:   "invalid_max_context",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", preparedDir, "--model", "local/qwen", "--binary", core, "--port", "48857", "--max-context", "0"},
			reason: "invalid_input",
		},
		{
			name:   "missing_prepared_dir",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", filepath.Join(tmp, "missing-prepared"), "--model", "local/qwen", "--binary", core, "--port", "48857"},
			reason: "local_engine_model_argument_mismatch",
		},
		{
			name:   "different_gguf_prepared_dir",
			argv:   []string{py, "-B", "-s", "-P", "-m", "server.server", otherPreparedDir, "--model", "local/qwen", "--binary", core, "--port", "48857"},
			reason: "local_engine_model_argument_mismatch",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
				Engine: wrapper, Model: gguf, Results: results, Bundle: "zh-smoke", Out: filepath.Join(tmp, "cand-tamper-"+tc.name),
				Port: IntPtr(48857), ContextSize: IntPtr(8192), ServicePID: IntPtr(4250),
				System: "Darwin", Arch: "arm64", EnvSnapshot: candStubEnv,
				ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
					return platforms.LiveProcessSnapshot{
						PID: pid, StartTicks: 100, Executable: py, CWD: root, SameUser: true, Argv: tc.argv,
					}, nil
				},
			})
			assertPrepReason(t, err, tc.reason)
		})
	}
}

func TestCandidateCreateCommunityReceiptBundleAndTightMemory(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3-64k.gguf"), "Qwen3-64K", 131072)
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "llama"))
	results := filepath.Join(tmp, "results")
	hw32 := mockDarwinHW(32 << 30)

	// 1. Darwin context-speed + Windows x64 receipt community candidate.
	csOut := filepath.Join(tmp, "cand-cs")
	csRes, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: gguf, Engine: llamaExe,
		Bundle: "zh-context-speed", Results: results, Out: csOut, System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hw32, VersionProbe: mockLlamaVer,
	})
	if err != nil || csRes["description"].(map[string]any)["definition"] != "engine-description.v1" {
		t.Fatalf("Darwin community context-speed failed: %v err=%v", csRes, err)
	}
	recPath := makeTestRuntimeReceipt(t, filepath.Join(tmp, "win-rt"), "prism-b10743-adfffbe-win-cpu-x64")
	winOut := filepath.Join(tmp, "cand-win")
	winRes, err := CreateCommunityCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: gguf, RuntimeReceipt: recPath,
		Bundle: "zh-context-speed", Results: results, Out: winOut, System: "Windows", Arch: "x64", VersionProbe: mockLlamaVer,
		HardwareProbe: func(_ context.Context, diskPath string) (map[string]any, error) {
			return map[string]any{"platform": "Windows", "logical_cpus": int64(8), "memory_available_bytes": int64(32) << 30, "disk_free_bytes": int64(100) << 30, "disk_path": diskPath, "gpu": map[string]any{"devices": []any{}}}, nil
		},
	})
	if err != nil || winRes["mode"] != "cpu" {
		t.Fatalf("Windows community receipt failed: %v err=%v", winRes, err)
	}
	rawPrep, _ := os.ReadFile(filepath.Join(winOut, "preparation.json"))
	if p, err := canonicaljson.ParseStrict(rawPrep); err != nil || p.(map[string]any)["kind"] != "config_candidate.v1" {
		t.Fatalf("invalid win preparation.json: %v", err)
	}

	// 2. Acquired v3 gguf_bundle with PLE companion + context-speed --ple verification + tamper rejection.
	stageDir := filepath.Join(tmp, "stage")
	mainBytes, _ := os.ReadFile(writeTestGGUF(t, filepath.Join(stageDir, "Fable.gguf"), 911,
		ggufKV{"general.name", "Fable"}, ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)}, ggufKV{"qwen4exp.context_length", uint32(131072)}, ggufKV{"tokenizer.chat_template", "{{ messages }}"},
	))
	pleBytes, _ := os.ReadFile(writeTestGGUF(t, filepath.Join(stageDir, "PLE.gguf"), 1, ggufKV{"general.architecture", "qwen4exp"}))
	shaHex := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	revMain, revPLE, pleSize := strings.Repeat("a", 40), strings.Repeat("b", 40), int64(len(pleBytes))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/fable/resolve/" + revMain + "/Fable.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(mainBytes)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(mainBytes)
			}
		case "/org/ple/resolve/" + revPLE + "/PLE.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pleBytes)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(pleBytes)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	client, _ := provisioning.NewHTTPClientWithTransport("", 10*time.Second, srv.Client().Transport)
	acq, err := provisioning.AcquireModel(context.Background(), provisioning.ModelAcquireOptions{
		Source: fmt.Sprintf("https://huggingface.co/org/fable/blob/%s/Fable.gguf", revMain), OutDir: filepath.Join(tmp, "acq-fable"),
		RequirePinned: true, ExpectedSHA256: shaHex(mainBytes), HFEndpoint: srv.URL, Client: client,
		Companions: []provisioning.ModelCompanionSpec{{
			Role: "ple", Filename: "PLE.gguf", SourceURL: fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/PLE.gguf", revPLE),
			ExpectedSize: &pleSize, ExpectedSHA256: shaHex(pleBytes),
		}},
	})
	if err != nil {
		t.Fatalf("AcquireModel gguf_bundle: %v", err)
	}
	pleCSOut := filepath.Join(tmp, "cand-ple-cs")
	if _, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: strVal(acq["model"]), ModelSourceRecord: strVal(acq["source_record"]),
		Engine: llamaExe, Bundle: "zh-context-speed", Results: results, Out: pleCSOut, System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hw32, VersionProbe: mockLlamaVer,
	}); err != nil {
		t.Fatalf("context-speed with gguf_bundle + PLE: %v", err)
	}
	pleCfg, _ := config.LoadConfig(filepath.Join(pleCSOut, "candidate.toml"))
	bundleDoc, _ := candLoadLocalBundle(filepath.Join(pleCSOut, "zh-context-speed.json"))
	if err := candVerifyContextSpeedExperiment(pleCfg, bundleDoc); err != nil {
		t.Fatalf("candVerifyContextSpeedExperiment valid PLE: %v", err)
	}
	rawArgs := pleCfg["engine"].(map[string]any)["startup_args"].([]any)
	for i, a := range rawArgs {
		if a == "--ple" && i+1 < len(rawArgs) {
			rawArgs[i+1] = writeBytes(t, filepath.Join(tmp, "bogus.gguf"), pleBytes, 0o644)
		}
	}
	var ce *evidence.ContractError
	if err := candVerifyContextSpeedExperiment(pleCfg, bundleDoc); !errors.As(err, &ce) || ce.Reason != "startup_recipe_mismatch" {
		t.Fatalf("expected startup_recipe_mismatch for tampered --ple, got %v", err)
	}

	// 3. Tight 2.50 GiB memory blocks 64K context-speed with insufficient_host_memory; 8K-max model hits model_context_unsupported first.
	sparseGGUF := writeTestGGUF(t, filepath.Join(tmp, "llama-1b.gguf"), 64,
		ggufKV{"general.name", "Llama-1B"}, ggufKV{"general.architecture", "llama"}, ggufKV{"general.file_type", uint32(15)},
		ggufKV{"llama.context_length", uint32(131072)}, ggufKV{"llama.block_count", uint32(16)},
		ggufKV{"llama.attention.head_count", uint32(32)}, ggufKV{"llama.attention.head_count_kv", uint32(8)},
		ggufKV{"llama.attention.key_length", uint32(64)}, ggufKV{"tokenizer.chat_template", "{{ messages }}"},
	)
	_ = os.Truncate(sparseGGUF, 807_694_464)
	tightHW := mockDarwinHW(25 * platforms.GIB / 10)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: sparseGGUF, Engine: llamaExe,
		Bundle: "zh-context-speed", Results: results, Out: filepath.Join(tmp, "cand-tight"), System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: tightHW, VersionProbe: mockLlamaVer,
	})
	assertPrepReason(t, err, "insufficient_host_memory")
	smallGGUF := candTestGGUFWithTemplate(t, filepath.Join(tmp, "small.gguf"), "Small", 8192)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), Model: smallGGUF, Engine: llamaExe,
		Bundle: "zh-context-speed", Results: results, Out: filepath.Join(tmp, "cand-small"), System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: tightHW, VersionProbe: mockLlamaVer,
	})
	assertPrepReason(t, err, "model_context_unsupported")
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(12345), Model: sparseGGUF, Engine: llamaExe,
		Bundle: "zh-context-speed", Results: results, Out: filepath.Join(tmp, "cand-bad-tier"), System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: tightHW, VersionProbe: mockLlamaVer,
	})
	assertPrepReason(t, err, "context_unsupported")
}

func TestContextSpeedCandidateAndVariantArgs(t *testing.T) {
	// MergeContextSpeedStartupArgs & ValidateContextSpeedVariantArgs.
	baseArgs := []string{"-m", "/m.gguf", "-ngl", "99", "-t", "6", "-tb", "6", "-c", "65536", "-np", "1", "--host", "127.0.0.1", "--port", "48857", "--reasoning", "off", "--jinja", "--chat-template-kwargs", `{"enable_thinking":false}`, "--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0", "--slots"}
	merged, err := MergeContextSpeedStartupArgs(baseArgs, IntPtr(-1), []string{"-fa", "on", "--cache-type-k=q8_0", "-ctv", "q8_0", "--batch-size=1024", "--threads", "8", "--no-mmap", "--jinja"})
	if err != nil {
		t.Fatalf("MergeContextSpeedStartupArgs: %v", err)
	}
	if got, _ := startupOptionValue(merged, []string{"-ngl"}); got != "999" {
		t.Fatalf("expected -ngl 999, got %q", got)
	}
	if err := ValidateContextSpeedStartupArgs(merged, 65536, "metal"); err != nil {
		t.Fatalf("ValidateContextSpeedStartupArgs: %v", err)
	}
	for _, okArgs := range [][]string{{}, {"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024"}, {"--device", "CUDA0", "--log-verbosity", "4"}, {"-ngl", "0", "-t", "4", "-tb", "8"}} {
		if err := ValidateContextSpeedVariantArgs(okArgs); err != nil {
			t.Fatalf("expected valid variant %v, got %v", okArgs, err)
		}
	}
	for _, badArgs := range [][]string{
		{"--alias", "foo"}, {"--reasoning", "on"}, {"-np", "2"}, {"-c", "65536"}, {"--spec-type", "draft-mtp"},
		{"--log-verbosity", "3"}, {"-b", "512", "--batch-size", "1024"}, {"--no-mmap", "--no-mmap"}, {"-b"}, {"-ngl", "0", "--device", "CUDA0"}, {"-t", "0"},
	} {
		if err := ValidateContextSpeedVariantArgs(badArgs); err == nil {
			t.Fatalf("expected error for invalid variant %v", badArgs)
		}
	}

	// CreateContextSpeedCandidate across Darwin (metal & no-metal), Linux (gpu_layers=0 -> cpu), Windows (capacity check).
	tmp := t.TempDir()
	model262 := candTestGGUFWithTemplate(t, filepath.Join(tmp, "m262.gguf"), "Speed-262K", 262144)
	model32 := candTestGGUFWithTemplate(t, filepath.Join(tmp, "m32.gguf"), "Speed-32K", 32768)
	macBin := candTestLlamaBin(t, filepath.Join(tmp, "eng-mac"))
	fakeVer := func(context.Context, string, time.Duration) (string, string, error) {
		return "version: 13171 (abcdef1)", "", nil
	}
	fakeEnv := func(context.Context) (map[string]any, error) {
		return map[string]any{"profile": "balanced", "ac_online": true, "governor": "powersave"}, nil
	}

	resMac, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
		EnginePath: macBin, ModelPath: model262, ContextSize: 65536, Port: 48860, OutDir: filepath.Join(tmp, "out-mac"), ResultsDir: filepath.Join(tmp, "res-mac"),
		ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-t", "8"}, System: "Darwin", Arch: "arm64", DarwinNoMetal: BoolPtr(false),
		EnvSnapshot: fakeEnv, HardwareProbe: mockDarwinHW(48 << 30), VersionProbe: fakeVer,
	})
	if err != nil || resMac.Backend != "metal" {
		t.Fatalf("Darwin context-speed failed: %+v err=%v", resMac, err)
	}
	resNoMetal, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
		EnginePath: macBin, ModelPath: model262, ContextSize: 65536, Port: 48860, OutDir: filepath.Join(tmp, "out-mac-cpu"), ResultsDir: filepath.Join(tmp, "res-mac-cpu"),
		System: "Darwin", Arch: "arm64", DarwinNoMetal: BoolPtr(true), EnvSnapshot: fakeEnv, HardwareProbe: mockDarwinHW(48 << 30), VersionProbe: fakeVer,
	})
	if err != nil || resNoMetal.Backend != "cpu" {
		t.Fatalf("Darwin NoMetal context-speed failed: %+v err=%v", resNoMetal, err)
	}

	linBin := writeBytes(t, filepath.Join(tmp, "eng-lin", "llama-server"), []byte("lin"), 0o755)
	linInst := writeJSONFixture(t, filepath.Join(tmp, "eng-lin", "installation.json"), map[string]any{"family": "llama-cpp", "executable": linBin})
	resLin, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
		EnginePath: linInst, ModelPath: model262, ContextSize: 131072, Port: 48861, OutDir: filepath.Join(tmp, "out-lin"), ResultsDir: filepath.Join(tmp, "res-lin"),
		GPULayers: IntPtr(0), ExtraArgs: []string{"--no-mmap"}, System: "Linux", Arch: "x64", EnvSnapshot: fakeEnv,
		NVIDIAProbe: func(context.Context) map[string]any { return map[string]any{"status": "observed"} }, VersionProbe: fakeVer,
	})
	if err != nil || resLin.Backend != "cpu" || slices.Contains(resLin.StartupArgs, "--device") {
		t.Fatalf("Linux gpu_layers=0 context-speed failed: %+v err=%v", resLin, err)
	}
	winBin := writeBytes(t, filepath.Join(tmp, "eng-win", "llama-server.exe"), []byte("win"), 0o755)
	if _, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
		EnginePath: winBin, ModelPath: model32, ContextSize: 65536, Port: 48862, OutDir: filepath.Join(tmp, "out-win-err"), ResultsDir: filepath.Join(tmp, "res-win"),
		System: "Windows", Arch: "x64", EnvSnapshot: fakeEnv, VersionProbe: fakeVer,
	}); err == nil {
		t.Fatal("expected model_context_unsupported for 32K model at 64K")
	}
}

func TestCandBuildLocalConfigAutoTuneProvenance(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Splash", 32768)
	results := filepath.Join(tmp, "results")
	_, bndRaw, bndDoc, err := candResolveRegisteredBundle("zh-smoke")
	if err != nil {
		t.Fatalf("candResolveRegisteredBundle: %v", err)
	}
	bndPath := filepath.Join(tmp, "zh-smoke.json")
	if err := os.WriteFile(bndPath, bndRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	splashInst := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": "splash",
		"executable": filepath.Join(tmp, "splash"), "working_directory": tmp, "runtime_roots": []any{tmp}, "environment": map[string]any{},
	}
	gain := 18.4
	candOut := filepath.Join(tmp, "splash-out")
	if err := os.MkdirAll(candOut, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _, _, err := candBuildLocalConfig(
		&candBatchContext{
			opts: CreateCandidateOptions{
				AutoTune: &tuning.AutoTuneOverlay{
					Source:      " splash_auto ",
					AnswerClass: "PLACEMENT",
					Mode:        "QUICK",
					GainPct:     &gain,
					Args:        map[string]any{"--kv-format": "bf16", "--disable-ane": true},
				},
			},
			family: "splash", system: "Darwin", results: results, port: 48857,
			environment: map[string]any{}, installation: splashInst, runtime: map[string]any{"installation": splashInst},
		},
		candBundleTarget{resolvedPath: bndPath, bundle: bndDoc, out: candOut},
		candPreparedLaunch{
			model: gguf, cwd: tmp, context: 8192, served: "local/qwen3", backend: "metal",
			args: []string{"serve", "--model", "local/qwen3", "--model-dir", gguf, "--max-context", "8192", "--kv-format", "bf16", "--disable-ane", "--host", "127.0.0.1", "--port", "48857"},
		},
		"Qwen3-Splash", evidence.SHA256Bytes([]byte("tpl")),
	)
	if err != nil {
		t.Fatalf("candBuildLocalConfig(splash with AutoTune): %v", err)
	}
	candPath := filepath.Join(candOut, "candidate.toml")
	if err := config.WriteVerifiedTOML(candPath, cfg); err != nil {
		t.Fatalf("WriteVerifiedTOML: %v", err)
	}
	loaded, err := config.LoadConfig(candPath)
	if err != nil {
		t.Fatalf("LoadConfig(candidate.toml): %v", err)
	}
	tuneMap, ok := loaded["engine"].(map[string]any)["tuning"].(map[string]any)
	if !ok {
		t.Fatalf("missing engine.tuning after LoadConfig: %+v", loaded["engine"])
	}
	if tuneMap["source"] != "splash_auto" || tuneMap["answer_class"] != "placement" || tuneMap["mode"] != "quick" || tuneMap["gain_pct"] != 18.4 {
		t.Fatalf("unexpected round-tripped engine.tuning: %+v", tuneMap)
	}

	// Zero gain_pct and invalid/NaN gain_pct sanitization + preserving existing prompt_cache.
	zeroGain := 0.0
	nanGain := math.NaN()
	engSec := map[string]any{"tuning": map[string]any{"prompt_cache": "disabled"}}
	applyAutoTuneProvenance(engSec, &tuning.AutoTuneOverlay{Source: "splash_auto", AnswerClass: "exact", GainPct: &nanGain})
	gotSec := engSec["tuning"].(map[string]any)
	if gotSec["prompt_cache"] != "disabled" || gotSec["source"] != "splash_auto" || gotSec["answer_class"] != "exact" {
		t.Fatalf("applyAutoTuneProvenance did not preserve prompt_cache: %+v", gotSec)
	}
	if _, hasGain := gotSec["gain_pct"]; hasGain {
		t.Fatalf("expected NaN gain_pct to be omitted, got %+v", gotSec)
	}
	engZero := map[string]any{}
	applyAutoTuneProvenance(engZero, &tuning.AutoTuneOverlay{Source: "splash_auto", GainPct: &zeroGain})
	if engZero["tuning"].(map[string]any)["gain_pct"] != 0.0 {
		t.Fatalf("expected 0.0 gain_pct, got %+v", engZero["tuning"])
	}

	// Multi-engine CLI-flag AutoTune provenance persistence + ValidateRuntimeConfig + TOML round-trip
	// for llama-cpp, mlx-lm, and vllm.
	dirModel := writeTestDirModel(t, filepath.Join(tmp, "dir-model"), map[string]any{"max_position_embeddings": 32768}, nil)
	llamaGain, mlxGain, vllmGain := 11.5, 14.2, 22.8
	for _, tc := range []struct {
		name        string
		family      string
		system      string
		backend     string
		executable  string
		modelPath   string
		served      string
		args        []string
		promptCache string
		overlay     *tuning.AutoTuneOverlay
		wantSource  string
		wantClass   string
		wantMode    string
		wantGain    float64
	}{
		{
			name:        "llama-cpp",
			family:      "llama-cpp",
			system:      "Darwin",
			backend:     "metal",
			executable:  filepath.Join(tmp, "llama-server"),
			modelPath:   gguf,
			served:      "inferyard-local-model",
			args:        []string{"-m", gguf, "-c", "8192", "-ngl", "99", "-t", "8", "-fa", "on", "--host", "127.0.0.1", "--port", "48857"},
			promptCache: "disabled",
			overlay: &tuning.AutoTuneOverlay{
				Source:      " llama_cpp_auto ",
				AnswerClass: "EXACT",
				Mode:        "THOROUGH",
				GainPct:     &llamaGain,
				Args:        map[string]any{"-ngl": "99", "-t": "8", "-fa": "on"},
			},
			wantSource: "llama_cpp_auto",
			wantClass:  "exact",
			wantMode:   "thorough",
			wantGain:   11.5,
		},
		{
			name:       "mlx-lm",
			family:     "mlx-lm",
			system:     "Darwin",
			backend:    "metal",
			executable: filepath.Join(tmp, "mlx-python3"),
			modelPath:  dirModel,
			served:     "inferyard-local-model",
			args:       []string{"/tmp/formal_mlx.py", "--model", dirModel, "--max-model-len", "8192", "--prefill-step-size", "1024", "--kv-bits", "8", "--host", "127.0.0.1", "--port", "48857"},
			overlay: &tuning.AutoTuneOverlay{
				Source:      " mlx_lm_auto ",
				AnswerClass: "QUALITY",
				Mode:        "QUICK",
				GainPct:     &mlxGain,
				Args:        map[string]any{"--prefill-step-size": "1024", "--kv-bits": "8"},
			},
			wantSource: "mlx_lm_auto",
			wantClass:  "quality",
			wantMode:   "quick",
			wantGain:   14.2,
		},
		{
			name:       "vllm",
			family:     "vllm",
			system:     "Linux",
			backend:    "cuda",
			executable: filepath.Join(tmp, "vllm-python3"),
			modelPath:  dirModel,
			served:     "inferyard-local-model",
			args:       []string{"-m", "vllm.entrypoints.openai.api_server", "--model", dirModel, "--max-model-len", "8192", "--gpu-memory-utilization", "0.85", "--kv-cache-dtype", "fp8", "--host", "127.0.0.1", "--port", "48857"},
			overlay: &tuning.AutoTuneOverlay{
				Source:      " vllm_auto ",
				AnswerClass: "QUALITY",
				Mode:        "THOROUGH",
				GainPct:     &vllmGain,
				Args:        map[string]any{"--gpu-memory-utilization": "0.85", "--kv-cache-dtype": "fp8"},
			},
			wantSource: "vllm_auto",
			wantClass:  "quality",
			wantMode:   "thorough",
			wantGain:   22.8,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := map[string]any{
				"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": tc.family,
				"executable": tc.executable, "working_directory": tmp, "runtime_roots": []any{tmp}, "environment": map[string]any{},
			}
			outDir := filepath.Join(tmp, tc.name+"-out")
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				t.Fatal(err)
			}
			gotCfg, _, _, err := candBuildLocalConfig(
				&candBatchContext{
					opts:         CreateCandidateOptions{PromptCache: tc.promptCache, AutoTune: tc.overlay},
					family:       tc.family,
					system:       tc.system,
					results:      results,
					port:         48857,
					environment:  map[string]any{},
					installation: inst,
					runtime:      map[string]any{"installation": inst},
				},
				candBundleTarget{resolvedPath: bndPath, bundle: bndDoc, out: outDir},
				candPreparedLaunch{model: tc.modelPath, cwd: tmp, context: 8192, served: tc.served, backend: tc.backend, args: tc.args},
				"Qwen3-"+tc.name, evidence.SHA256Bytes([]byte("tpl")),
			)
			if err != nil {
				t.Fatalf("candBuildLocalConfig(%s): %v", tc.name, err)
			}
			if err := config.ValidateRuntimeConfig(gotCfg); err != nil {
				t.Fatalf("ValidateRuntimeConfig(%s): %v", tc.name, err)
			}
			outToml := filepath.Join(outDir, "candidate.toml")
			if err := config.WriteVerifiedTOML(outToml, gotCfg); err != nil {
				t.Fatalf("WriteVerifiedTOML(%s): %v", tc.name, err)
			}
			reloaded, err := config.LoadConfig(outToml)
			if err != nil {
				t.Fatalf("LoadConfig(%s): %v", tc.name, err)
			}
			if err := config.ValidateRuntimeConfig(reloaded); err != nil {
				t.Fatalf("ValidateRuntimeConfig(reloaded %s): %v", tc.name, err)
			}
			gotTune, ok := reloaded["engine"].(map[string]any)["tuning"].(map[string]any)
			if !ok {
				t.Fatalf("missing engine.tuning after TOML round-trip for %s: %+v", tc.name, reloaded["engine"])
			}
			if gotTune["source"] != tc.wantSource || gotTune["answer_class"] != tc.wantClass || gotTune["mode"] != tc.wantMode || gotTune["gain_pct"] != tc.wantGain {
				t.Fatalf("unexpected %s engine.tuning after round-trip: %+v", tc.name, gotTune)
			}
			if tc.promptCache != "" && gotTune["prompt_cache"] != tc.promptCache {
				t.Fatalf("expected %s prompt_cache=%q preserved alongside provenance, got %+v", tc.name, tc.promptCache, gotTune)
			}
		})
	}

	// Engines that do not support CLI-flag AutoTune (e.g. ninfer) must not get AutoTune provenance injected.
	nfPath := writeBytes(t, filepath.Join(tmp, "m.ninfer"), []byte("nf"), 0o644)
	nfInst := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": "ninfer",
		"executable": filepath.Join(tmp, "ninfer-serve"), "working_directory": tmp, "runtime_roots": []any{tmp}, "environment": map[string]any{},
	}
	nfCfg, _, _, err := candBuildLocalConfig(
		&candBatchContext{
			opts:   CreateCandidateOptions{AutoTune: &tuning.AutoTuneOverlay{Source: "splash_auto", AnswerClass: "exact"}},
			family: "ninfer", system: "Linux", results: results, port: 48857,
			environment: map[string]any{}, installation: nfInst, runtime: map[string]any{"installation": nfInst},
		},
		candBundleTarget{resolvedPath: bndPath, bundle: bndDoc, out: filepath.Join(tmp, "nf-out")},
		candPreparedLaunch{model: nfPath, cwd: tmp, context: 8192, served: "nf", backend: "cuda", args: []string{nfPath, "--max-context", "8192", "--model-id", "nf", "--host", "127.0.0.1", "--port", "48857"}},
		"NInfer", evidence.SHA256Bytes([]byte("tpl")),
	)
	if err != nil {
		t.Fatalf("candBuildLocalConfig(ninfer): %v", err)
	}
	if _, hasTuning := nfCfg["engine"].(map[string]any)["tuning"]; hasTuning {
		t.Fatalf("expected no engine.tuning for ninfer AutoTune, got %+v", nfCfg["engine"])
	}
}

func TestCreateLocalCandidatesSplashAutoTuneProvenance(t *testing.T) {
	if _, _, err := config.CheckFamilyPlatform("splash"); err != nil {
		t.Skipf("splash host platform guard: %v", err)
	}
	tmp := t.TempDir()
	splashDir := filepath.Join(tmp, "splash-bin")
	splashExe := writeBytes(t, filepath.Join(splashDir, "splash"), []byte("#!/bin/sh\n"), 0o755)
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Splash-Auto", 32768)
	results := filepath.Join(tmp, "results")
	outDir := filepath.Join(tmp, "cand-splash-autotune")
	gain := 18.4

	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Engine: splashExe, Model: gguf, Results: results, Bundle: "zh-smoke", Out: outDir,
		ContextSize: IntPtr(8192), ExtraArgs: []string{"--kv-format", "bf16", "--disable-ane"},
		AutoTune: &tuning.AutoTuneOverlay{
			Source: "splash_auto", AnswerClass: "placement", Mode: "quick", GainPct: &gain,
			Args: map[string]any{"--kv-format": "bf16", "--disable-ane": true},
		},
		System: "Darwin", Arch: "arm64", EnvSnapshot: candStubEnv,
	}); err != nil {
		t.Fatalf("CreateLocalCandidates(splash autotune): %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(outDir, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	eng := cfg["engine"].(map[string]any)
	args, _ := stringSliceFromAny(eng["startup_args"])
	for _, want := range []string{"--kv-format", "bf16", "--disable-ane"} {
		if !slices.Contains(args, want) {
			t.Fatalf("startup_args %v missing %q", args, want)
		}
	}
	tuneMap, ok := eng["tuning"].(map[string]any)
	if !ok || tuneMap["source"] != "splash_auto" || tuneMap["answer_class"] != "placement" || tuneMap["mode"] != "quick" || tuneMap["gain_pct"] != 18.4 {
		t.Fatalf("unexpected persisted splash engine.tuning: %+v", eng["tuning"])
	}
}
