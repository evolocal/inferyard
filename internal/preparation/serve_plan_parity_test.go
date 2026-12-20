package preparation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/evidence"
)

func verifyServePrepareContract(t *testing.T, label string, opts ServePrepareOptions, wantFamily string, expectDerived bool) {
	t.Helper()
	goRes, err := PrepareServePlan(context.Background(), opts)
	if err != nil {
		t.Fatalf("%s: Go PrepareServePlan failed: %v", label, err)
	}
	sch, err := schemas.Compile("serve_plan")
	if err != nil {
		t.Fatalf("%s: compile serve_plan schema: %v", label, err)
	}
	schemaDoc := make(map[string]any, len(goRes))
	for k, v := range goRes {
		if k == "plan_path" {
			continue
		}
		schemaDoc[k] = v
	}
	rawPlan, err := canonicaljson.MarshalCompact(schemaDoc)
	if err != nil {
		t.Fatalf("%s: marshal serve_plan: %v", label, err)
	}
	var generic any
	if err := json.Unmarshal(rawPlan, &generic); err != nil {
		t.Fatalf("%s: unmarshal serve_plan: %v", label, err)
	}
	if err := sch.Validate(generic); err != nil {
		t.Fatalf("%s: serve_plan schema validation failed: %v", label, err)
	}
	if gotFam, _ := goRes["family"].(string); gotFam != wantFamily {
		t.Fatalf("%s: family = %q, want %q", label, gotFam, wantFamily)
	}
	argv, ok := stringSliceFromAny(goRes["argv"])
	if !ok || len(argv) == 0 {
		t.Fatalf("%s: expected non-empty argv, got %#v", label, goRes["argv"])
	}
	if opts.Port != nil {
		wantPort := *opts.Port
		ep, _ := goRes["endpoint"].(string)
		if !strings.HasSuffix(ep, ":"+itoa(wantPort)) {
			t.Fatalf("%s: endpoint = %q, want port %d", label, ep, wantPort)
		}
	}
	if planPath, ok := goRes["plan_path"].(string); ok && planPath != "" {
		raw, err := os.ReadFile(planPath)
		if err != nil {
			t.Fatalf("%s: read plan_path %s: %v", label, planPath, err)
		}
		if _, err := canonicaljson.ParseStrict(raw); err != nil {
			t.Fatalf("%s: parse plan_path JSON: %v", label, err)
		}
	}

	var derivedCount int
	if entries, err := os.ReadDir(opts.OutDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "strata-serve-") && strings.HasSuffix(e.Name(), ".json") {
				derivedCount++
				raw, err := os.ReadFile(filepath.Join(opts.OutDir, e.Name()))
				if err != nil {
					t.Fatalf("%s: read derived %s: %v", label, e.Name(), err)
				}
				parsed, pErr := canonicaljson.ParseStrict(raw)
				if pErr != nil {
					t.Fatalf("%s: parse derived %s: %v", label, e.Name(), pErr)
				}
				doc, _ := parsed.(map[string]any)
				if doc["exe"] == "" {
					t.Fatalf("%s: derived config missing exe: %#v", label, doc)
				}
			}
		}
	}
	if expectDerived && derivedCount == 0 {
		t.Fatalf("%s: expected derived strata-serve-*.json in %s", label, opts.OutDir)
	}
}

func itoa(n int) string {
	return string([]byte{
		byte('0' + (n/10000)%10),
		byte('0' + (n/1000)%10),
		byte('0' + (n/100)%10),
		byte('0' + (n/10)%10),
		byte('0' + n%10),
	})
}

func TestServePlanAllFamilies(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()
	emptyHome := filepath.Join(tmp, "empty-home")
	_ = os.MkdirAll(emptyHome, 0o755)
	t.Setenv("HOME", emptyHome)
	t.Setenv("HF_HUB_CACHE", "")
	t.Setenv("HF_HOME", "")

	gguf := writeTestGGUF(t, filepath.Join(tmp, "models", "qwen3.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Parity"},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)},
		ggufKV{"qwen3.block_count", uint32(8)},
	)
	gemmaGGUF := writeTestGGUF(t, filepath.Join(tmp, "models", "gemma4.gguf"), 12,
		ggufKV{"general.name", "Gemma4-Parity"},
		ggufKV{"general.architecture", "gemma4"},
		ggufKV{"gemma4.context_length", uint32(16384)},
		ggufKV{"gemma4.block_count", uint32(8)},
	)
	nfMTP := writeTestNinfer(t, filepath.Join(tmp, "models", "qwen.ninfer"), "Qwen-Ninfer", 16384, true)
	mlxDir := writeTestDirModel(t, filepath.Join(tmp, "models", "mlx-4bit"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	hfDir := writeTestDirModel(t, filepath.Join(tmp, "models", "hf-bf16"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
	}, nil)

	// Community GGUF, NInfer, and Windows Runtime Receipt
	llamaDir := filepath.Join(tmp, "engines", "llama-bin")
	llamaExe := writeBytes(t, filepath.Join(llamaDir, "llama-server"), []byte("bin"), 0o755)
	if runtime.GOOS == "darwin" {
		writeBytes(t, filepath.Join(llamaDir, "libggml-base.dylib"), []byte("d"), 0o644)
		writeBytes(t, filepath.Join(llamaDir, "libggml-metal.dylib"), []byte("d"), 0o644)
	}
	verifyServePrepareContract(t, "community-gguf", ServePrepareOptions{
		ModelPath: gguf, EnginePath: llamaExe, ContextSize: 4096, Port: IntPtr(48901),
		OutDir: filepath.Join(tmp, "out-comm-gguf"),
	}, "llama-cpp", false)

	ninferExe := writeBytes(t, filepath.Join(tmp, "engines", "ninfer", "ninfer-serve"), []byte("bin"), 0o755)
	verifyServePrepareContract(t, "community-ninfer", ServePrepareOptions{
		ModelPath: nfMTP, EnginePath: ninferExe, ContextSize: 4096, Port: IntPtr(48902),
		OutDir: filepath.Join(tmp, "out-comm-ninfer"),
	}, "ninfer", false)

	recPath := makeTestRuntimeReceipt(t, filepath.Join(tmp, "engines", "win-receipt"), "prism-b10743-adfffbe-win-cpu-x64")
	verifyServePrepareContract(t, "community-receipt", ServePrepareOptions{
		ModelPath: gguf, RuntimeReceiptPath: recPath, ContextSize: 4096, Port: IntPtr(48903),
		OutDir: filepath.Join(tmp, "out-comm-receipt"),
	}, "llama-cpp", false)

	// Local llama-cpp, ninfer, mlx-lm, omlx, vllm
	llamaInst := writeTestInstallation(t, filepath.Join(llamaDir, "installation.json"), "llama-cpp", llamaExe, llamaDir, []string{llamaDir}, "", nil)
	verifyServePrepareContract(t, "local-llama-cpp", ServePrepareOptions{
		ModelPath: gguf, InstallationPath: llamaInst, ContextSize: 4096, Port: IntPtr(48904),
		OutDir: filepath.Join(tmp, "out-local-llama"),
	}, "llama-cpp", false)

	ninferDir := filepath.Dir(ninferExe)
	ninferInst := writeTestInstallation(t, filepath.Join(ninferDir, "installation.json"), "ninfer", ninferExe, ninferDir, []string{ninferDir}, "", nil)
	verifyServePrepareContract(t, "local-ninfer", ServePrepareOptions{
		ModelPath: nfMTP, InstallationPath: ninferInst, ContextSize: 4096, Port: IntPtr(48905),
		OutDir: filepath.Join(tmp, "out-local-ninfer"),
	}, "ninfer", false)

	mlxVenv := filepath.Join(tmp, "engines", "mlx-venv")
	mlxPy := writeBytes(t, filepath.Join(mlxVenv, "bin", "python3"), []byte("py"), 0o755)
	mlxInst := writeTestInstallation(t, filepath.Join(mlxVenv, "installation.json"), "mlx-lm", mlxPy, mlxVenv, []string{mlxVenv}, "", nil)
	verifyServePrepareContract(t, "local-mlx-lm", ServePrepareOptions{
		ModelPath: mlxDir, InstallationPath: mlxInst, ContextSize: 4096, Port: IntPtr(48906),
		OutDir: filepath.Join(tmp, "out-local-mlx"),
	}, "mlx-lm", false)

	omlxDir := filepath.Join(tmp, "engines", "omlx-bin")
	omlxExe := writeBytes(t, filepath.Join(omlxDir, "omlx"), []byte("bin"), 0o755)
	omlxInst := writeTestInstallation(t, filepath.Join(omlxDir, "installation.json"), "omlx", omlxExe, omlxDir, []string{omlxDir}, "", nil)
	verifyServePrepareContract(t, "local-omlx", ServePrepareOptions{
		ModelPath: mlxDir, InstallationPath: omlxInst, ContextSize: 4096, Port: IntPtr(48907),
		OutDir: filepath.Join(tmp, "out-local-omlx"),
	}, "omlx", false)

	vllmVenv := filepath.Join(tmp, "engines", "vllm-venv")
	vllmPy := writeBytes(t, filepath.Join(vllmVenv, "bin", "python3"), []byte("py"), 0o755)
	vllmSite := filepath.Join(vllmVenv, "lib", "python3.12", "site-packages")
	writeBytes(t, filepath.Join(vllmSite, "vllm", "__init__.py"), []byte(""), 0o644)
	_ = os.MkdirAll(filepath.Join(vllmSite, "vllm_metal-0.31.0.dist-info"), 0o755)
	vllmInst := writeTestInstallation(t, filepath.Join(vllmVenv, "installation.json"), "vllm", vllmPy, vllmVenv, []string{vllmVenv}, "", nil)
	vllmModel := hfDir
	if runtime.GOOS == "darwin" {
		vllmModel = mlxDir
	}
	verifyServePrepareContract(t, "local-vllm", ServePrepareOptions{
		ModelPath: vllmModel, InstallationPath: vllmInst, ContextSize: 4096, Port: IntPtr(48908),
		OutDir: filepath.Join(tmp, "out-local-vllm"),
	}, "vllm", false)

	// Local polystrata (direct GGUF) and strata (versioned terminal + pack)
	polyRoot := filepath.Join(tmp, "engines", "polystrata-main")
	polyPy, _, _ := makePolystrataLayout(t, polyRoot, hostTestSystem(), true)
	polyRootReal, _ := evidence.ResolvePathStrict(polyRoot)
	polyInst := writeTestInstallation(
		t, filepath.Join(polyRoot, "installation.json"), "polystrata", polyPy, polyRootReal,
		[]string{filepath.Join(polyRootReal, "terminal", "engine-poly"), filepath.Join(polyRootReal, "terminal", "serve")},
		"", nil,
	)
	verifyServePrepareContract(t, "local-polystrata", ServePrepareOptions{
		ModelPath: gemmaGGUF, InstallationPath: polyInst, ContextSize: 4096, Port: IntPtr(48909),
		OutDir: filepath.Join(tmp, "out-local-poly"),
	}, "polystrata", true)

	strataRoot := filepath.Join(tmp, "engines", "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, hostTestSystem())
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(
		t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")},
		"", nil,
	)
	packDir := filepath.Join(tmp, "models", "strata-pack")
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	strataCfg := writeJSONFixture(t, filepath.Join(packDir, "strata-pack.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Parity",
		"args": []string{"--pack", packDir, "--max-context", "8192"},
	})
	verifyServePrepareContract(t, "local-strata", ServePrepareOptions{
		ModelPath: strataCfg, InstallationPath: strataInst, ContextSize: 4096, Port: IntPtr(48910),
		OutDir: filepath.Join(tmp, "out-local-strata"),
	}, "strata", true)
}
