package preparation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/embedded"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
)

func assertPrepReason(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected PreparationError(%q), got nil", want)
	}
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *provisioning.PreparationError(%q), got %T: %v", want, err, err)
	}
	if pe.Reason != want {
		t.Fatalf("PreparationError.Reason = %q, want %q", pe.Reason, want)
	}
}

func TestResolveAndMaterializeMLXScript(t *testing.T) {
	customDir := filepath.Join(t.TempDir(), "custom-node-state")
	t.Setenv(stateDirEnvVar, customDir)
	if got := ResolveMLXStateDir(); got != customDir {
		t.Fatalf("ResolveMLXStateDir = %q, want %q", got, customDir)
	}

	mat, err := MaterializeFormalMLXScript("")
	if err != nil {
		t.Fatalf("MaterializeFormalMLXScript: %v", err)
	}
	if !strings.HasPrefix(mat.FormalPath, customDir) || !isRegularFile(mat.FormalPath) || !isRegularFile(mat.DiagnosticPath) {
		t.Fatalf("unexpected materialized paths: %+v", mat)
	}
	_, formalWant, err := embedded.MLXScriptBytes()
	if err != nil {
		t.Fatalf("MLXScriptBytes: %v", err)
	}
	gotBytes, err := os.ReadFile(mat.FormalPath)
	if err != nil || string(gotBytes) != string(formalWant) {
		t.Fatalf("formal script bytes mismatch")
	}

	// Non-standalone mlx-lm launch MUST materialize and place FormalPath in StartupArgs[0].
	spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "mlx-lm", "executable": "/venv/bin/python", "working_directory": "/venv"},
		ModelPath:    "/models/qwen",
		ServedModel:  "inferyard-local-model",
		ContextSize:  4096,
		Port:         48857,
		Standalone:   false,
		StateDir:     customDir,
	})
	if err != nil {
		t.Fatalf("BuildLocalLaunchSpec(mlx-lm non-standalone): %v", err)
	}
	if len(spec.StartupArgs) == 0 || spec.StartupArgs[0] != mat.FormalPath {
		t.Fatalf("StartupArgs[0] = %v, want %s", spec.StartupArgs, mat.FormalPath)
	}
	if !slices.Contains(spec.StartupArgs, "--max-model-len") || !slices.Contains(spec.StartupArgs, "--served-model-name") {
		t.Fatalf("missing formal args in %v", spec.StartupArgs)
	}

	// Standalone mlx-lm uses -m mlx_lm.server without --served-model-name.
	standaloneSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "mlx-lm", "executable": "/venv/bin/python", "working_directory": "/venv"},
		ModelPath:    "/models/qwen",
		ServedModel:  "qwen",
		ContextSize:  4096,
		Port:         48857,
		Standalone:   true,
	})
	if err != nil {
		t.Fatalf("BuildLocalLaunchSpec(mlx-lm standalone): %v", err)
	}
	wantStandalone := []string{"-m", "mlx_lm.server", "--model", "/models/qwen", "--host", "127.0.0.1", "--port", "48857"}
	if !slices.Equal(standaloneSpec.StartupArgs, wantStandalone) {
		t.Fatalf("standalone mlx-lm args = %v, want %v", standaloneSpec.StartupArgs, wantStandalone)
	}
}

func TestBuildLocalLaunchSpecAllFamilies(t *testing.T) {
	tmp := t.TempDir()
	nfMTP := writeTestNinfer(t, filepath.Join(tmp, "m.ninfer"), "M", 8192, true)
	nfNoMTP := writeTestNinfer(t, filepath.Join(tmp, "plain.ninfer"), "Plain", 8192, false)

	// llama-cpp standalone vs non-standalone across OS/backend
	for _, tc := range []struct {
		sys, backend string
		standalone   bool
		wantNGL      string
	}{
		{"Linux", "cuda", true, "auto"},
		{"Windows", "cuda", true, "auto"},
		{"Linux", "cpu", true, "0"},
		{"Darwin", "metal", true, "99"},
		{"Linux", "cuda", false, "99"},
	} {
		spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
			Installation: map[string]any{"family": "llama-cpp", "executable": "/bin/llama-server", "working_directory": "/bin"},
			ModelPath:    "/tmp/m.gguf", ServedModel: "m", ContextSize: 2048, Port: 48857,
			Standalone: tc.standalone, Backend: tc.backend, System: tc.sys,
		})
		if err != nil {
			t.Fatalf("llama-cpp %+v: %v", tc, err)
		}
		nglIdx := slices.Index(spec.StartupArgs, "-ngl")
		if nglIdx < 0 || spec.StartupArgs[nglIdx+1] != tc.wantNGL {
			t.Fatalf("llama-cpp %+v ngl = %v, want %s", tc, spec.StartupArgs, tc.wantNGL)
		}
		if tc.standalone == slices.Contains(spec.StartupArgs, "-np") {
			t.Fatalf("llama-cpp %+v unexpected -np presence: %v", tc, spec.StartupArgs)
		}
	}

	// vllm eager on cpu or DarwinNoMetal
	vllmSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "vllm", "executable": "/venv/bin/python", "working_directory": "/venv"},
		ModelPath:    "/m", ServedModel: "m", ContextSize: 4096, Port: 48857,
		Standalone: true, System: "Darwin", DarwinNoMetal: BoolPtr(true),
	})
	if err != nil || !slices.Contains(vllmSpec.StartupArgs, "--enforce-eager") {
		t.Fatalf("vllm DarwinNoMetal spec = %v, err = %v", vllmSpec.StartupArgs, err)
	}

	// omlx python vs standalone binary
	omlxPy, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "omlx", "executable": "/venv/bin/python3", "working_directory": "/venv"},
		ModelPath:    "/m", ServedModel: "m", ContextSize: 4096, Port: 48857, OMLXBasePath: "/tmp/base", Standalone: false,
	})
	if err != nil || omlxPy.StartupArgs[0] != "-m" || !slices.Contains(omlxPy.StartupArgs, "--headless") || !slices.Contains(omlxPy.StartupArgs, "--base-path") {
		t.Fatalf("omlx python spec = %v, err = %v", omlxPy.StartupArgs, err)
	}

	// ninfer MTP vs non-MTP and non-standalone rejection
	nfSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "ninfer", "executable": "/bin/ninfer-serve", "working_directory": "/bin"},
		ModelPath:    nfMTP, ServedModel: "M", ContextSize: 4096, Port: 48857, Standalone: true,
	})
	if err != nil || !slices.Contains(nfSpec.StartupArgs, "--adaptive-mtp") {
		t.Fatalf("ninfer MTP spec = %v, err = %v", nfSpec.StartupArgs, err)
	}
	nfPlain, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "ninfer", "executable": "/bin/ninfer-serve", "working_directory": "/bin"},
		ModelPath:    nfNoMTP, ServedModel: "Plain", ContextSize: 4096, Port: 48857, Standalone: true,
	})
	if err != nil || slices.Contains(nfPlain.StartupArgs, "--adaptive-mtp") {
		t.Fatalf("ninfer non-MTP spec = %v, err = %v", nfPlain.StartupArgs, err)
	}
	_, err = BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "ninfer", "executable": "/bin/ninfer-serve", "working_directory": "/bin"},
		ModelPath:    nfNoMTP, ServedModel: "Plain", ContextSize: 4096, Port: 48857, Standalone: false,
	})
	assertPrepReason(t, err, "local_engine_family_unsupported")
}

func TestCheckDirectoryEngineCompat(t *testing.T) {
	tmp := t.TempDir()
	mlxDir := writeTestDirModel(t, filepath.Join(tmp, "mlx-4bit"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	awqDir := writeTestDirModel(t, filepath.Join(tmp, "awq-4bit"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
		"quantization_config": map[string]any{"quant_method": "awq"},
	}, nil)
	binDir := writeTestDirModel(t, filepath.Join(tmp, "pt-bin"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
	}, map[string][]byte{"pytorch_model-00001.bin": []byte("bin")})

	if err := CheckDirectoryEngineCompat("mlx-lm", mlxDir, "Darwin", false); err != nil {
		t.Fatalf("mlx-lm + mlx dir should succeed: %v", err)
	}
	assertPrepReason(t, CheckDirectoryEngineCompat("mlx-lm", awqDir, "Darwin", false), "directory_quant_incompatible")
	assertPrepReason(t, CheckDirectoryEngineCompat("omlx", binDir, "Darwin", false), "directory_quant_incompatible")
	if err := CheckDirectoryEngineCompat("vllm", mlxDir, "Darwin", true); err != nil {
		t.Fatalf("vllm + mlx dir + Darwin metal should succeed: %v", err)
	}
	assertPrepReason(t, CheckDirectoryEngineCompat("vllm", mlxDir, "Darwin", false), "directory_quant_incompatible")
	assertPrepReason(t, CheckDirectoryEngineCompat("vllm", mlxDir, "Linux", true), "directory_quant_incompatible")
}

func TestPrepareServePlanCommunityReceiptAndEdgeCases(t *testing.T) {
	tmp := t.TempDir()
	model := writeTestGGUF(t, filepath.Join(tmp, "qwen.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Test"},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(8192)},
		ggufKV{"qwen3.block_count", uint32(8)},
	)
	exe := writeBytes(t, filepath.Join(tmp, "bin", "llama-server"), []byte("bin"), 0o755)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-base.dylib"), []byte("d"), 0o644)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-metal.dylib"), []byte("d"), 0o644)

	// Community GGUF succeeds and writes serve-plan.json.
	out1 := filepath.Join(tmp, "nested", "out1")
	plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 4096, OutDir: out1,
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan community: %v", err)
	}
	if plan["adapter"] != PrismLlamaServerAdapter || plan["local"] != false || !isRegularFile(strVal(plan["plan_path"])) {
		t.Fatalf("unexpected community plan: %+v", plan)
	}

	// Repeat prepare into the same out dir atomically replaces serve-plan.json (matching serve_plan.py).
	updatedPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: out1,
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("repeat PrepareServePlan failed: %v", err)
	}
	if updatedPlan["context_size"] != 2048 {
		t.Fatalf("expected updated context_size=2048, got %+v", updatedPlan["context_size"])
	}
	diskRaw, rErr := readStrictJSON(filepath.Join(out1, "serve-plan.json"), "invalid_input")
	if rErr != nil {
		t.Fatalf("read disk serve-plan.json: %v", rErr)
	}
	diskPlan, _ := diskRaw.(map[string]any)
	if ctxVal, ok := strictInt(diskPlan["context_size"]); !ok || ctxVal != 2048 {
		t.Fatalf("expected disk serve-plan.json context_size=2048, got %+v", diskPlan["context_size"])
	}

	// CPU-only engine inside a directory with glob metacharacters ("[CPU]") must still pick -ngl 0.
	cpuDir := filepath.Join(tmp, "llama [CPU]")
	cpuExe := writeBytes(t, filepath.Join(cpuDir, "llama-server"), []byte("bin"), 0o755)
	writeBytes(t, filepath.Join(cpuDir, "libggml-base.dylib"), []byte("d"), 0o644)
	cpuPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, EnginePath: cpuExe, ContextSize: 4096, OutDir: filepath.Join(tmp, "out-cpu-brackets"),
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan CPU-only [CPU] dir failed: %v", err)
	}
	cpuArgv := cpuPlan["argv"].([]string)
	if idx := slices.Index(cpuArgv, "-ngl"); idx < 0 || cpuArgv[idx+1] != "0" {
		t.Fatalf("expected -ngl 0 for CPU-only [CPU] dir, got %v", cpuArgv)
	}

	// Cancelled context returns context.Canceled and must not write serve-plan.json.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelOut := filepath.Join(tmp, "out-cancelled")
	if _, err := PrepareServePlan(cancelCtx, ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 4096, OutDir: cancelOut,
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cancelOut, "serve-plan.json")); !os.IsNotExist(statErr) {
		t.Fatalf("expected no serve-plan.json on cancelled prepare, stat err=%v", statErr)
	}

	// Pre-created empty dir succeeds (used by remotenode ServiceSupervisor).
	emptyOut := filepath.Join(tmp, "precreated-empty")
	if err := os.MkdirAll(emptyOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 4096, OutDir: emptyOut,
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	}); err != nil {
		t.Fatalf("precreated empty dir failed: %v", err)
	}

	// Context exceeded returns details with requested_context_size and max_context_size.
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, EnginePath: exe, ContextSize: 16384, OutDir: filepath.Join(tmp, "out-ctx"),
		System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) || pe.Reason != "model_context_unsupported" || pe.Details["max_context_size"] != 8192 {
		t.Fatalf("expected context details, got %#v", err)
	}

	// Community runtime receipt (Windows CPU profile) -> -ngl 0.
	receiptDir := filepath.Join(tmp, "win-runtime-cpu")
	receiptPath := makeTestRuntimeReceipt(t, receiptDir, "prism-b10743-adfffbe-win-cpu-x64")
	recPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: model, RuntimeReceiptPath: receiptPath, ContextSize: 2048,
		OutDir: filepath.Join(tmp, "out-receipt"),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan runtime receipt: %v", err)
	}
	argv := recPlan["argv"].([]string)
	if idx := slices.Index(argv, "-ngl"); idx < 0 || argv[idx+1] != "0" {
		t.Fatalf("expected -ngl 0 for CPU receipt, got %v", argv)
	}

	// Path with leading/trailing spaces preserved verbatim (no TrimSpace) and symlink/.. preserved.
	if runtime.GOOS != "windows" {
		spaceOut := filepath.Join(tmp, " out space ")
		spacePlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
			ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: spaceOut,
			System: "Darwin", DarwinNoMetal: BoolPtr(false),
		})
		if err != nil || !strings.Contains(strVal(spacePlan["plan_path"]), " out space ") {
			t.Fatalf("space path not preserved: plan=%v err=%v", spacePlan, err)
		}

		// Logical auxiliary GGUF symlink rejected even though target is normal GGUF.
		mtpLink := filepath.Join(tmp, "mtp-draft.gguf")
		if err := os.Symlink(model, mtpLink); err != nil {
			t.Fatal(err)
		}
		_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
			ModelPath: mtpLink, EnginePath: exe, ContextSize: 2048, OutDir: filepath.Join(tmp, "out-mtp"),
			System: "Darwin", DarwinNoMetal: BoolPtr(false),
		})
		assertPrepReason(t, err, "auxiliary_gguf_not_standalone")

		// OutDir symlink rejected as invalid_input.
		realTarget := filepath.Join(tmp, "real-out")
		_ = os.MkdirAll(realTarget, 0o755)
		linkOut := filepath.Join(tmp, "link-out")
		if err := os.Symlink(realTarget, linkOut); err != nil {
			t.Fatal(err)
		}
		_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
			ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: linkOut,
			System: "Darwin", DarwinNoMetal: BoolPtr(false),
		})
		assertPrepReason(t, err, "invalid_input")

		// OutDir containing symlink/.. resolves through symlink before applying "..".
		targetSub := filepath.Join(tmp, "target-parent", "child")
		_ = os.MkdirAll(targetSub, 0o755)
		parentLink := filepath.Join(tmp, "other-parent", "via-link")
		_ = os.MkdirAll(filepath.Dir(parentLink), 0o755)
		if err := os.Symlink(targetSub, parentLink); err != nil {
			t.Fatal(err)
		}
		symOut := parentLink + "/../resolved-out"
		symPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
			ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: symOut,
			System: "Darwin", DarwinNoMetal: BoolPtr(false),
		})
		if err != nil {
			t.Fatalf("symlink/.. out failed: %v", err)
		}
		if !strings.Contains(strVal(symPlan["plan_path"]), filepath.Join("target-parent", "resolved-out")) {
			t.Fatalf("symlink/.. collapsed lexically instead of OS order: %v", symPlan["plan_path"])
		}
	}
}

func makeTestMLXVenv(t *testing.T, venvDir, system, mlxVLMVer string) string {
	t.Helper()
	pyExe := writeBytes(t, testVenvPython(system, venvDir), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	site := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	if system == "Windows" {
		site = filepath.Join(venvDir, "Lib", "site-packages")
	}
	writeBytes(t, filepath.Join(site, "mlx_lm", "__init__.py"), []byte(""), 0o644)
	writeBytes(t, filepath.Join(site, "mlx_lm", "models", "qwen3.py"), []byte(""), 0o644)
	if mlxVLMVer != "" {
		writeBytes(t, filepath.Join(site, "mlx_vlm", "__init__.py"), []byte(""), 0o644)
		writeBytes(t, filepath.Join(site, "mlx_vlm-"+mlxVLMVer+".dist-info", "METADATA"),
			[]byte("Metadata-Version: 2.1\nName: mlx-vlm\nVersion: "+mlxVLMVer+"\n"), 0o644)
	}
	return pyExe
}

func TestPrepareServePlanMLXVLMServerRoutingAndRequiredError(t *testing.T) {
	tmp := t.TempDir()
	sys := hostTestSystem()

	qwen3Dir := writeTestDirModel(t, filepath.Join(tmp, "Qwen3-4B-MLX"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	qwen4Dir := writeTestDirModel(t, filepath.Join(tmp, "Qwen4-27B-MLX"), map[string]any{
		"model_type": "qwen4_moe",
		"text_config": map[string]any{
			"model_type":              "qwen4_moe",
			"max_position_embeddings": 65536,
		},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)

	// 1. Venv without mlx-vlm: qwen3 routes to mlx_lm.server; qwen4_moe returns mlx_vlm_required.
	plainInstDir := filepath.Join(tmp, "inst-plain")
	plainPy := makeTestMLXVenv(t, filepath.Join(plainInstDir, "venv"), sys, "")
	plainInst := writeTestInstallation(t, filepath.Join(plainInstDir, "installation.json"), "mlx-lm", plainPy, plainInstDir, []string{plainInstDir}, "", nil)

	port1 := 48861
	outPlainQwen3 := filepath.Join(tmp, "out-plain-qwen3")
	verifyServePrepareContract(t, "mlx_plain_qwen3", ServePrepareOptions{
		ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 4096, Port: &port1, OutDir: outPlainQwen3, System: sys,
	}, "mlx-lm", false)
	q3Plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 4096, Port: &port1, OutDir: outPlainQwen3, System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlan qwen3: %v", err)
	}
	if argv := q3Plan["argv"].([]string); !slices.Contains(argv, "mlx_lm.server") || slices.Contains(argv, "mlx_vlm.server") {
		t.Fatalf("expected mlx_lm.server for qwen3, got %v", argv)
	}

	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: plainInst, ContextSize: 4096, Port: &port1, OutDir: filepath.Join(tmp, "out-plain-qwen4"), System: sys,
	})
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) || pe.Reason != "mlx_vlm_required" || pe.Code != 2 {
		t.Fatalf("expected PreparationError(mlx_vlm_required, code=2), got %#v", err)
	}
	if pe.Details["model_type"] != "qwen4_moe" || pe.Details["required_package"] != "mlx-vlm" ||
		pe.Details["min_version"] != engines.MinMLXVLMVersion || pe.Details["installed_version"] != "" {
		t.Fatalf("unexpected mlx_vlm_required details: %+v", pe.Details)
	}
	if msg, _ := pe.Details["message"].(string); !strings.Contains(msg, "mlx-vlm>="+engines.MinMLXVLMVersion) || !strings.Contains(msg, "mlx-lm") {
		t.Fatalf("expected clear mlx-vlm message, got %q", msg)
	}

	// 2. Venv with outdated mlx-vlm (0.3.0 < 0.8.4) also returns mlx_vlm_required with installed_version="0.3.0".
	oldInstDir := filepath.Join(tmp, "inst-old-vlm")
	oldPy := makeTestMLXVenv(t, filepath.Join(oldInstDir, "venv"), sys, "0.3.0")
	oldInst := writeTestInstallation(t, filepath.Join(oldInstDir, "installation.json"), "mlx-lm", oldPy, oldInstDir, []string{oldInstDir}, "", nil)
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: oldInst, ContextSize: 4096, Port: &port1, OutDir: filepath.Join(tmp, "out-old-qwen4"), System: sys,
	})
	var oldPE *provisioning.PreparationError
	if !errors.As(err, &oldPE) || oldPE.Reason != "mlx_vlm_required" || oldPE.Details["installed_version"] != "0.3.0" {
		t.Fatalf("expected outdated mlx-vlm error with installed_version=0.3.0, got %#v", err)
	}

	// 3. Venv with mlx-vlm 0.8.4: qwen4_moe routes to -m mlx_vlm.server and passes serve_plan.schema.json.
	vlmInstDir := filepath.Join(tmp, "inst-vlm")
	vlmPy := makeTestMLXVenv(t, filepath.Join(vlmInstDir, "venv"), sys, "0.8.4")
	vlmInst := writeTestInstallation(t, filepath.Join(vlmInstDir, "installation.json"), "mlx-lm", vlmPy, vlmInstDir, []string{vlmInstDir}, "", nil)
	port2 := 48862
	outVLM := filepath.Join(tmp, "out-vlm-qwen4")
	verifyServePrepareContract(t, "mlx_vlm_qwen4", ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: vlmInst, ContextSize: 4096, Port: &port2, OutDir: outVLM, System: sys,
	}, "mlx-lm", false)
	vlmPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: vlmInst, ContextSize: 4096, Port: &port2, OutDir: outVLM, System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlan qwen4 with mlx-vlm: %v", err)
	}
	if vlmPlan["family"] != "mlx-lm" || vlmPlan["model_kind"] != "directory" {
		t.Fatalf("unexpected family/model_kind: %+v", vlmPlan)
	}
	vlmArgv := vlmPlan["argv"].([]string)
	if len(vlmArgv) < 5 || vlmArgv[1] != "-m" || vlmArgv[2] != "mlx_vlm.server" || vlmArgv[3] != "--model" {
		t.Fatalf("expected -m mlx_vlm.server --model ..., got %v", vlmArgv)
	}
}
