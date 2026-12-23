package preparation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/provisioning"
)

func verifyServePlanSchema(t *testing.T, label string, opts ServePrepareOptions, wantFamily string, expectDerived bool) ServePlan {
	t.Helper()
	plan, err := PrepareServePlanTyped(context.Background(), opts)
	if err != nil {
		t.Fatalf("%s: PrepareServePlanTyped: %v", label, err)
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("%s: ServePlan.Validate: %v", label, err)
	}
	sch, err := schemas.Compile("serve_plan")
	if err != nil {
		t.Fatalf("%s: compile serve_plan.schema.json: %v", label, err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("%s: marshal ServePlan: %v", label, err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("%s: unmarshal ServePlan: %v", label, err)
	}
	if err := sch.Validate(generic); err != nil {
		t.Fatalf("%s: serve_plan.schema.json validation failed: %v", label, err)
	}
	if plan.Family != wantFamily || len(plan.Argv) == 0 {
		t.Fatalf("%s: family=%q argv=%v", label, plan.Family, plan.Argv)
	}
	if opts.Port != nil && !strings.HasSuffix(plan.Endpoint, ":"+strconv.Itoa(*opts.Port)) {
		t.Fatalf("%s: endpoint=%q want port %d", label, plan.Endpoint, *opts.Port)
	}
	if plan.PlanPath != "" {
		if diskRaw, err := os.ReadFile(plan.PlanPath); err != nil {
			t.Fatalf("%s: read plan_path: %v", label, err)
		} else if _, err := canonicaljson.ParseStrict(diskRaw); err != nil {
			t.Fatalf("%s: parse plan_path JSON: %v", label, err)
		}
	}
	if expectDerived {
		found := false
		for _, e := range readDirEntries(opts.OutDir) {
			if strings.HasPrefix(e.Name(), "strata-serve-") && strings.HasSuffix(e.Name(), ".json") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: missing strata-serve-*.json in %s", label, opts.OutDir)
		}
	}
	return plan
}

func TestServePlanAllFamiliesSchemaAndInMemory(t *testing.T) {
	tmp := t.TempDir()
	emptyHome := filepath.Join(tmp, "empty-home")
	_ = os.MkdirAll(emptyHome, 0o755)
	t.Setenv("HOME", emptyHome)
	t.Setenv("HF_HUB_CACHE", "")
	t.Setenv("HF_HOME", "")

	gguf := writeTestGGUF(t, filepath.Join(tmp, "models", "qwen3.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Parity"}, ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)}, ggufKV{"qwen3.block_count", uint32(8)},
	)
	gemmaGGUF := writeTestGGUF(t, filepath.Join(tmp, "models", "gemma4.gguf"), 12,
		ggufKV{"general.name", "Gemma4-Parity"}, ggufKV{"general.architecture", "gemma4"},
		ggufKV{"gemma4.context_length", uint32(16384)}, ggufKV{"gemma4.block_count", uint32(8)},
	)
	nfMTP := writeTestNinfer(t, filepath.Join(tmp, "models", "qwen.ninfer"), "Qwen-Ninfer", 16384, true)
	mlxDir := writeTestDirModel(t, filepath.Join(tmp, "models", "mlx-4bit"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768, "quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	hfDir := writeTestDirModel(t, filepath.Join(tmp, "models", "hf-bf16"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
	}, nil)

	llamaDir := filepath.Join(tmp, "engines", "llama-bin")
	llamaExe := candTestLlamaBin(t, llamaDir)
	ninferExe := writeBytes(t, filepath.Join(tmp, "engines", "ninfer", "ninfer-serve"), []byte("bin"), 0o755)
	recPath := makeTestRuntimeReceipt(t, filepath.Join(tmp, "engines", "win-receipt"), "prism-b10743-adfffbe-win-cpu-x64")

	// Community GGUF, NInfer, Windows receipt
	commPlan := verifyServePlanSchema(t, "community-gguf", ServePrepareOptions{
		ModelPath: gguf, EnginePath: llamaExe, ContextSize: 4096, Port: IntPtr(48901), OutDir: filepath.Join(tmp, "out-comm-gguf"),
	}, "llama-cpp", false)
	cloned := commPlan.Clone()
	cloned.Argv[0] = "mutated"
	if commPlan.Argv[0] == "mutated" {
		t.Fatal("ServePlan.Clone did not deep-copy Argv")
	}
	verifyServePlanSchema(t, "community-ninfer", ServePrepareOptions{
		ModelPath: nfMTP, EnginePath: ninferExe, ContextSize: 4096, Port: IntPtr(48902), OutDir: filepath.Join(tmp, "out-comm-ninfer"),
	}, "ninfer", false)
	recPlan := verifyServePlanSchema(t, "community-receipt", ServePrepareOptions{
		ModelPath: gguf, RuntimeReceiptPath: recPath, ContextSize: 4096, Port: IntPtr(48903), OutDir: filepath.Join(tmp, "out-comm-receipt"),
	}, "llama-cpp", false)
	if idx := slices.Index(recPlan.Argv, "-ngl"); idx < 0 || recPlan.Argv[idx+1] != "0" {
		t.Fatalf("expected -ngl 0 for CPU receipt, got %v", recPlan.Argv)
	}

	// All 7 local families: llama-cpp, ninfer, mlx-lm, omlx, vllm, polystrata, strata
	llamaInst := writeTestInstallation(t, filepath.Join(llamaDir, "installation.json"), "llama-cpp", llamaExe, llamaDir, []string{llamaDir}, "", nil)
	verifyServePlanSchema(t, "local-llama-cpp", ServePrepareOptions{ModelPath: gguf, InstallationPath: llamaInst, ContextSize: 4096, Port: IntPtr(48904), OutDir: filepath.Join(tmp, "out-local-llama")}, "llama-cpp", false)

	ninferDir := filepath.Dir(ninferExe)
	ninferInst := writeTestInstallation(t, filepath.Join(ninferDir, "installation.json"), "ninfer", ninferExe, ninferDir, []string{ninferDir}, "", nil)
	verifyServePlanSchema(t, "local-ninfer", ServePrepareOptions{ModelPath: nfMTP, InstallationPath: ninferInst, ContextSize: 4096, Port: IntPtr(48905), OutDir: filepath.Join(tmp, "out-local-ninfer")}, "ninfer", false)

	mlxVenv := filepath.Join(tmp, "engines", "mlx-venv")
	mlxPy := writeBytes(t, filepath.Join(mlxVenv, "bin", "python3"), []byte("py"), 0o755)
	mlxInst := writeTestInstallation(t, filepath.Join(mlxVenv, "installation.json"), "mlx-lm", mlxPy, mlxVenv, []string{mlxVenv}, "", nil)
	verifyServePlanSchema(t, "local-mlx-lm", ServePrepareOptions{ModelPath: mlxDir, InstallationPath: mlxInst, ContextSize: 4096, Port: IntPtr(48906), OutDir: filepath.Join(tmp, "out-local-mlx")}, "mlx-lm", false)

	omlxDir := filepath.Join(tmp, "engines", "omlx-bin")
	omlxExe := writeBytes(t, filepath.Join(omlxDir, "omlx"), []byte("bin"), 0o755)
	omlxInst := writeTestInstallation(t, filepath.Join(omlxDir, "installation.json"), "omlx", omlxExe, omlxDir, []string{omlxDir}, "", nil)
	verifyServePlanSchema(t, "local-omlx", ServePrepareOptions{ModelPath: mlxDir, InstallationPath: omlxInst, ContextSize: 4096, Port: IntPtr(48907), OutDir: filepath.Join(tmp, "out-local-omlx")}, "omlx", false)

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
	verifyServePlanSchema(t, "local-vllm", ServePrepareOptions{ModelPath: vllmModel, InstallationPath: vllmInst, ContextSize: 4096, Port: IntPtr(48908), OutDir: filepath.Join(tmp, "out-local-vllm")}, "vllm", false)

	polyRoot := filepath.Join(tmp, "engines", "polystrata-main")
	polyPy, _, _ := makePolystrataLayout(t, polyRoot, hostTestSystem(), true)
	polyRootReal, _ := evidence.ResolvePathStrict(polyRoot)
	polyInst := writeTestInstallation(t, filepath.Join(polyRoot, "installation.json"), "polystrata", polyPy, polyRootReal,
		[]string{filepath.Join(polyRootReal, "terminal", "engine-poly"), filepath.Join(polyRootReal, "terminal", "serve")}, "", nil)
	verifyServePlanSchema(t, "local-polystrata", ServePrepareOptions{ModelPath: gemmaGGUF, InstallationPath: polyInst, ContextSize: 4096, Port: IntPtr(48909), OutDir: filepath.Join(tmp, "out-local-poly")}, "polystrata", true)

	strataRoot := filepath.Join(tmp, "engines", "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, hostTestSystem())
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")}, "", nil)
	packDir := filepath.Join(tmp, "models", "strata-pack")
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	strataCfg := writeJSONFixture(t, filepath.Join(packDir, "strata-pack.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Parity", "args": []string{"--pack", packDir, "--max-context", "8192"},
	})
	verifyServePlanSchema(t, "local-strata", ServePrepareOptions{ModelPath: strataCfg, InstallationPath: strataInst, ContextSize: 4096, Port: IntPtr(48910), OutDir: filepath.Join(tmp, "out-local-strata")}, "strata", true)

	// In-memory modes (OutDir=="" and SkipWritePlan=true) skip disk writes; ServePlan.Validate rejects bad fields.
	memPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: gguf, EnginePath: llamaExe, ContextSize: 4096, Port: IntPtr(48911), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
	if err != nil || memPlan["plan_path"] != nil {
		t.Fatalf("in-memory plan unexpected: %v err=%v", memPlan, err)
	}
	skipDir := filepath.Join(tmp, "skip-dir")
	if skipPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: gguf, EnginePath: llamaExe, ContextSize: 4096, Port: IntPtr(48911), OutDir: skipDir, SkipWritePlan: true, System: "Darwin", DarwinNoMetal: BoolPtr(false),
	}); err != nil || skipPlan["plan_path"] != nil || fileio.ExistsLstat(filepath.Join(skipDir, "serve-plan.json")) {
		t.Fatalf("SkipWritePlan wrote disk file or failed: %v err=%v", skipPlan, err)
	}
	badPlan := commPlan.Clone()
	badPlan.Endpoint = "http://0.0.0.0:8080"
	if badPlan.Validate() == nil {
		t.Fatal("expected ServePlan.Validate to reject non-loopback endpoint")
	}
}

func TestServePlanEdgeCasesSplitPLEAndDirectoryCompat(t *testing.T) {
	tmp := t.TempDir()
	model := writeTestGGUF(t, filepath.Join(tmp, "qwen.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Test"}, ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(8192)}, ggufKV{"qwen3.block_count", uint32(8)},
	)
	exe := candTestLlamaBin(t, filepath.Join(tmp, "bin"))

	// Atomic repeat write, [CPU] glob metacharacter dir, cancel ctx, context cap details.
	out1 := filepath.Join(tmp, "nested", "out1")
	if _, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 4096, OutDir: out1, System: "Darwin", DarwinNoMetal: BoolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	if up, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: out1, System: "Darwin", DarwinNoMetal: BoolPtr(false)}); err != nil || up["context_size"] != 2048 {
		t.Fatalf("repeat prepare failed: %v err=%v", up, err)
	}
	cpuExe := writeBytes(t, filepath.Join(tmp, "llama [CPU]", "llama-server"), []byte("bin"), 0o755)
	writeBytes(t, filepath.Join(tmp, "llama [CPU]", "libggml-base.dylib"), []byte("d"), 0o644)
	if cpuPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: cpuExe, ContextSize: 4096, OutDir: filepath.Join(tmp, "out-cpu"), System: "Darwin", DarwinNoMetal: BoolPtr(false)}); err != nil {
		t.Fatal(err)
	} else if argv := cpuPlan["argv"].([]string); slices.Index(argv, "-ngl") < 0 || argv[slices.Index(argv, "-ngl")+1] != "0" {
		t.Fatalf("expected -ngl 0 for [CPU] dir, got %v", argv)
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PrepareServePlan(cctx, ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 4096, OutDir: filepath.Join(tmp, "out-c"), System: "Darwin"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	_, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 16384, OutDir: filepath.Join(tmp, "out-ctx"), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) || pe.Reason != "model_context_unsupported" || pe.Details["max_context_size"] != 8192 {
		t.Fatalf("expected context cap details, got %#v", err)
	}

	// Spaces, symlink/.., auxiliary GGUF symlink, symlink OutDir.
	if runtime.GOOS != "windows" {
		sp, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: filepath.Join(tmp, " out space "), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
		if err != nil || !strings.Contains(strVal(sp["plan_path"]), " out space ") {
			t.Fatalf("space path not preserved: %v err=%v", sp, err)
		}
		mtpLink := filepath.Join(tmp, "mtp-draft.gguf")
		_ = os.Symlink(model, mtpLink)
		_, err = PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: mtpLink, EnginePath: exe, ContextSize: 2048, OutDir: filepath.Join(tmp, "out-mtp"), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
		assertPrepReason(t, err, "auxiliary_gguf_not_standalone")

		realTarget := filepath.Join(tmp, "real-out")
		_ = os.MkdirAll(realTarget, 0o755)
		linkOut := filepath.Join(tmp, "link-out")
		_ = os.Symlink(realTarget, linkOut)
		_, err = PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: linkOut, System: "Darwin", DarwinNoMetal: BoolPtr(false)})
		assertPrepReason(t, err, "invalid_input")

		targetSub := filepath.Join(tmp, "target-parent", "child")
		_ = os.MkdirAll(targetSub, 0o755)
		pLink := filepath.Join(tmp, "other-parent", "via-link")
		_ = os.MkdirAll(filepath.Dir(pLink), 0o755)
		_ = os.Symlink(targetSub, pLink)
		symPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: model, EnginePath: exe, ContextSize: 2048, OutDir: pLink + "/../resolved-out", System: "Darwin", DarwinNoMetal: BoolPtr(false)})
		if err != nil || !strings.Contains(strVal(symPlan["plan_path"]), filepath.Join("target-parent", "resolved-out")) {
			t.Fatalf("symlink/.. failed: %v err=%v", symPlan, err)
		}
	}

	// Metadata-only primary split GGUF (complete vs incomplete vs count mismatch).
	splitDir := filepath.Join(tmp, "split")
	shard1 := writeTestGGUF(t, filepath.Join(splitDir, "DS-00001-of-00002.gguf"), 0,
		ggufKV{"general.name", "DS"}, ggufKV{"general.architecture", "deepseek2"},
		ggufKV{"deepseek2.context_length", uint32(163840)}, ggufKV{"split.no", uint16(0)}, ggufKV{"split.count", uint16(2)}, ggufKV{"split.tensors.count", uint32(260)},
		ggufKV{"tokenizer.chat_template", "{{ messages }}"},
	)
	writeTestGGUF(t, filepath.Join(splitDir, "DS-00002-of-00002.gguf"), 260, ggufKV{"split.no", uint16(1)}, ggufKV{"split.count", uint16(2)})
	if _, err := PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: shard1, EnginePath: exe, ContextSize: 8192, OutDir: filepath.Join(tmp, "out-split"), System: "Darwin", DarwinNoMetal: BoolPtr(false)}); err != nil {
		t.Fatalf("complete split gguf failed: %v", err)
	}
	onlyPrimary := writeTestGGUF(t, filepath.Join(tmp, "partial", "DS-00001-of-00005.gguf"), 0,
		ggufKV{"general.architecture", "deepseek2"}, ggufKV{"deepseek2.context_length", uint32(163840)}, ggufKV{"split.no", uint16(0)}, ggufKV{"split.count", uint16(5)}, ggufKV{"split.tensors.count", uint32(260)})
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{ModelPath: onlyPrimary, EnginePath: exe, ContextSize: 8192, OutDir: filepath.Join(tmp, "out-part"), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
	assertPrepReason(t, err, "split_gguf_incomplete")

	// PLE companion injection, override dedup, and missing PLE rejection.
	pleDir := filepath.Join(tmp, "fable")
	mainGGUF := writeTestGGUF(t, filepath.Join(pleDir, "Fable.gguf"), 911,
		ggufKV{"general.name", "Fable"}, ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)}, ggufKV{"qwen4exp.context_length", uint32(131072)},
	)
	pleGGUF := writeTestGGUF(t, filepath.Join(pleDir, "PLE.gguf"), 1, ggufKV{"general.architecture", "qwen4exp"})
	writeJSONFixture(t, filepath.Join(pleDir, "source.json"), map[string]any{
		"definition": "remote_model_source.v3", "path": "Fable.gguf", "companions": []map[string]any{{"role": "ple", "path": "PLE.gguf"}},
	})
	resolvedPLE, _ := evidence.ResolvePathStrict(pleGGUF)
	plePlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: mainGGUF, EnginePath: exe, ContextSize: 32768, OutDir: filepath.Join(tmp, "out-ple"), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
	if err != nil {
		t.Fatalf("PLE serve plan: %v", err)
	}
	if idx := slices.Index(plePlan.Argv, "--ple"); idx < 0 || plePlan.Argv[idx+1] != resolvedPLE {
		t.Fatalf("missing --ple %q in %v", resolvedPLE, plePlan.Argv)
	}
	mergedPLE := MergeExtraServiceFlags("llama-cpp", plePlan.Argv[1:], []string{"--ple", "/override/ple.gguf"})
	if slices.Index(mergedPLE, "--ple") < 0 || mergedPLE[slices.Index(mergedPLE, "--ple")+1] != "/override/ple.gguf" {
		t.Fatalf("PLE override failed: %v", mergedPLE)
	}
	_ = os.Remove(pleGGUF)
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: mainGGUF, EnginePath: exe, ContextSize: 32768, OutDir: filepath.Join(tmp, "out-ple-miss"), System: "Darwin", DarwinNoMetal: BoolPtr(false)})
	assertPrepReason(t, err, "ple_companion_missing")

	// Directory quantization compatibility & directoryContextLimit.
	mlxDir := writeTestDirModel(t, filepath.Join(tmp, "d-mlx"), map[string]any{"model_type": "qwen3", "text_config": map[string]any{"model_max_length": 1048576}, "quantization": map[string]any{"bits": 4, "group_size": 64}}, nil)
	awqDir := writeTestDirModel(t, filepath.Join(tmp, "d-awq"), map[string]any{"model_type": "qwen3", "quantization_config": map[string]any{"quant_method": "awq"}}, nil)
	binDir := writeTestDirModel(t, filepath.Join(tmp, "d-bin"), map[string]any{"model_type": "qwen3"}, map[string][]byte{"pytorch_model-00001.bin": []byte("b")})
	if err := CheckDirectoryEngineCompat("mlx-lm", mlxDir, "Darwin", false); err != nil {
		t.Fatal(err)
	}
	assertPrepReason(t, CheckDirectoryEngineCompat("mlx-lm", awqDir, "Darwin", false), "directory_quant_incompatible")
	assertPrepReason(t, CheckDirectoryEngineCompat("omlx", binDir, "Darwin", false), "directory_quant_incompatible")
	if err := CheckDirectoryEngineCompat("vllm", mlxDir, "Darwin", true); err != nil {
		t.Fatal(err)
	}
	assertPrepReason(t, CheckDirectoryEngineCompat("vllm", mlxDir, "Linux", true), "directory_quant_incompatible")
	if lim := directoryContextLimit(mlxDir); lim == nil || *lim != 1048576 {
		t.Fatalf("directoryContextLimit = %v, want 1048576", lim)
	}
}

func TestServePlanMLXFormalVLMAndTiktoken(t *testing.T) {
	tmp := t.TempDir()
	sys := hostTestSystem()
	t.Setenv("APC_ENABLED", "")
	t.Setenv("APC_DISK_ENABLED", "")
	stateDir := filepath.Join(tmp, "state")
	qwen3Dir := writeTestDirModel(t, filepath.Join(tmp, "qwen3"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 131072, "quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	qwen4Dir := writeTestDirModel(t, filepath.Join(tmp, "qwen4"), map[string]any{
		"model_type": "qwen4_moe", "text_config": map[string]any{"model_type": "qwen4_moe", "max_position_embeddings": 65536},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)

	// Formal vs standalone MLX isolation, --max-tokens strip, cap > 32768, illegal whitelist combos.
	plainDir := filepath.Join(tmp, "inst-plain")
	plainPy := makeTestMLXVenv(t, filepath.Join(plainDir, "venv"), sys, "")
	plainInst := writeTestInstallation(t, filepath.Join(plainDir, "installation.json"), "mlx-lm", plainPy, plainDir, []string{plainDir}, "", nil)
	outDir := filepath.Join(tmp, "mlx-out")

	stdPlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 8192, Port: IntPtr(48910), OutDir: outDir, System: sys, StateDir: stateDir})
	if err != nil || !slices.Contains(stdPlan.Argv, "mlx_lm.server") || IsFormalMLXArgv(stdPlan.Argv) {
		t.Fatalf("standalone MLX unexpected: %+v err=%v", stdPlan, err)
	}
	formalPlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 16384, Port: IntPtr(48910), OutDir: outDir, System: sys, StateDir: stateDir,
		Formal: true, ExtraArgs: []string{"--max-tokens", "4096", "--kv-bits", "8", "--kv-group-size", "64", "--quantized-kv-start", "0", "--prefill-step-size", "1024"},
	})
	if err != nil || !IsFormalMLXArgv(formalPlan.Argv) || slices.Contains(formalPlan.Argv, "--max-tokens") || filepath.Base(formalPlan.PlanPath) != "serve-plan-formal.json" {
		t.Fatalf("formal MLX unexpected: %+v err=%v", formalPlan, err)
	}
	if !fileio.IsRegularFile(filepath.Join(outDir, "serve-plan.json")) || !fileio.IsRegularFile(filepath.Join(outDir, "serve-plan-formal.json")) {
		t.Fatal("expected standalone and formal plan files to coexist")
	}
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 65536, Port: IntPtr(48910), OutDir: outDir, System: sys, StateDir: stateDir, Formal: true})
	assertPrepReason(t, err, "model_context_unsupported")
	for _, bad := range [][]string{{"--kv-group-size", "64"}, {"--kv-bits", "8", "--max-kv-size", "4096"}, {"--unknown-flag", "1"}} {
		_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen3Dir, InstallationPath: plainInst, ContextSize: 8192, Port: IntPtr(48910), OutDir: outDir, System: sys, StateDir: stateDir, Formal: true, ExtraArgs: bad})
		assertPrepReason(t, err, "mlx_lm_extra_args_unsupported")
	}

	// FormalMLXScriptPath edge cases.
	for _, tc := range []struct {
		argv     []string
		wantPath string
		wantOK   bool
	}{
		{[]string{"/venv/bin/python", "-u", "/state/mlx_server.py", "--model", "/m"}, "/state/mlx_server.py", true},
		{[]string{"python.exe", `C:\state\mlx_server.py`}, `C:\state\mlx_server.py`, true},
		{[]string{"python3", "-m", "mlx_server.py"}, "", false},
		{[]string{"python3", "/state/other_server.py"}, "", false},
	} {
		if p, ok := FormalMLXScriptPath(tc.argv); p != tc.wantPath || ok != tc.wantOK || IsFormalMLXStartupArgs(tc.argv[1:]) != tc.wantOK {
			t.Fatalf("FormalMLXScriptPath(%v) = (%q,%v), want (%q,%v)", tc.argv, p, ok, tc.wantPath, tc.wantOK)
		}
	}

	// mlx-vlm routing & version check + tiktoken guard.
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen4Dir, InstallationPath: plainInst, ContextSize: 4096, Port: IntPtr(48911), OutDir: filepath.Join(tmp, "vlm-miss"), System: sys})
	assertPrepReason(t, err, "mlx_vlm_required")
	oldDir := filepath.Join(tmp, "inst-old")
	oldPy := makeTestMLXVenv(t, filepath.Join(oldDir, "venv"), sys, "0.3.0")
	oldInst := writeTestInstallation(t, filepath.Join(oldDir, "installation.json"), "mlx-lm", oldPy, oldDir, []string{oldDir}, "", nil)
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen4Dir, InstallationPath: oldInst, ContextSize: 4096, Port: IntPtr(48911), OutDir: filepath.Join(tmp, "vlm-old"), System: sys})
	var oldPE *provisioning.PreparationError
	if !errors.As(err, &oldPE) || oldPE.Reason != "mlx_vlm_required" || oldPE.Details["installed_version"] != "0.3.0" || oldPE.Details["min_version"] != engines.MinMLXVLMVersion {
		t.Fatalf("unexpected outdated mlx-vlm error: %#v", err)
	}
	vlmDir := filepath.Join(tmp, "inst-vlm")
	vlmVenv := filepath.Join(vlmDir, "venv")
	vlmPy := makeTestMLXVenv(t, vlmVenv, sys, "0.8.4")
	vlmInst := writeTestInstallation(t, filepath.Join(vlmDir, "installation.json"), "mlx-lm", vlmPy, vlmDir, []string{vlmDir}, "", nil)
	vlmPlan := verifyServePlanSchema(t, "mlx_vlm_qwen4", ServePrepareOptions{ModelPath: qwen4Dir, InstallationPath: vlmInst, ContextSize: 4096, Port: IntPtr(48912), OutDir: filepath.Join(tmp, "vlm-ok"), System: sys}, "mlx-lm", false)
	if !slices.Contains(vlmPlan.Argv, "mlx_vlm.server") {
		t.Fatalf("expected mlx_vlm.server, got %v", vlmPlan.Argv)
	}
	if vlmPlan.Environment["APC_ENABLED"] != "1" || vlmPlan.Environment["APC_DISK_ENABLED"] != "0" {
		t.Fatalf("expected standalone mlx_vlm.server default memory APC env, got %v", vlmPlan.Environment)
	}
	writeBytes(t, filepath.Join(qwen4Dir, "tokenization_qwen4.py"), []byte("import tiktoken\n"), 0o644)
	_, err = PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen4Dir, InstallationPath: vlmInst, ContextSize: 4096, Port: IntPtr(48913), OutDir: filepath.Join(tmp, "tik-miss"), System: sys})
	assertPrepReason(t, err, "tiktoken_required")
	writeBytes(t, filepath.Join(vlmVenv, "lib", "python3.12", "site-packages", "tiktoken-0.9.0.dist-info", "METADATA"), []byte("Metadata-Version: 2.1\nName: tiktoken\nVersion: 0.9.0\n"), 0o644)
	if _, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{ModelPath: qwen4Dir, InstallationPath: vlmInst, ContextSize: 4096, Port: IntPtr(48913), OutDir: filepath.Join(tmp, "tik-ok"), System: sys}); err != nil {
		t.Fatalf("expected tiktoken installed to succeed: %v", err)
	}
}

func TestServeParamsAndLaunchEnv(t *testing.T) {
	tmp := t.TempDir()
	// SanitizeExtraArgs / DisplayCommand
	if got, err := SanitizeExtraArgs([]string{" --flash-attn ", "-b", "512"}); err != nil || !slices.Equal(got, []string{"--flash-attn", "-b", "512"}) {
		t.Fatalf("SanitizeExtraArgs valid = %v, %v", got, err)
	}
	for _, bad := range [][]string{{"--host", "0.0.0.0"}, {"-H=0.0.0.0"}, {"--host"}} {
		if _, err := SanitizeExtraArgs(bad); err == nil || err.Error() != "engine_host_not_loopback" {
			t.Fatalf("expected engine_host_not_loopback for %v, got %v", bad, err)
		}
	}
	if _, err := SanitizeExtraArgsWithLAN([]string{"--host", "0.0.0.0"}, true); err != nil {
		t.Fatalf("SanitizeExtraArgsWithLAN(true): %v", err)
	}
	for _, cred := range [][]string{{"--api-key=secret"}, {"--hf-token", "hf_1"}, {"--proxy=http://u:p@h:8080"}, {"sk-live-1"}} {
		if _, err := SanitizeExtraArgs(cred); err == nil || err.Error() != "engine_credentials_forbidden" {
			t.Fatalf("expected engine_credentials_forbidden for %v, got %v", cred, err)
		}
	}
	for _, inv := range [][]string{{"--port", "9999"}, {"-c", "4096"}, {""}, {"foo\nbar"}, make([]string, 33)} {
		if _, err := SanitizeExtraArgs(inv); err == nil || err.Error() != "invalid_extra_args" {
			t.Fatalf("expected invalid_extra_args for %v, got %v", inv, err)
		}
	}
	if DisplayCommand([]string{"llama-server", "--api-key=secret"}) != nil || DisplayCommand([]string{"llama-server", "--metrics"}) == nil {
		t.Fatal("DisplayCommand credential check failed")
	}

	// ApplyServiceParams: llama-cpp LAN + strata LAN rewrite + MergeExtraServiceFlags + PrepareServicePlan.
	applied, err := ApplyServiceParams(map[string]any{
		"family": "llama-cpp", "endpoint": "http://127.0.0.1:48857",
		"argv": []any{"llama-server", "--host", "127.0.0.1", "-ngl", "0", "-t", "4"},
	}, tmp, ServiceApplyParams{LANAccess: true, GPULayers: IntPtr(-1), Threads: IntPtr(8), ExtraArgs: []string{"--flash-attn"}})
	if err != nil || applied["endpoint"] != "http://0.0.0.0:48857" {
		t.Fatalf("ApplyServiceParams llama-cpp: %v err=%v", applied, err)
	}
	for _, fam := range []string{"polystrata", "strata"} {
		famDir := filepath.Join(tmp, "lan-"+fam)
		_ = os.MkdirAll(famDir, 0o755)
		psCfg := writeJSONFixture(t, filepath.Join(famDir, "strata-serve.json"), map[string]any{"exe": "/bin/strata-poly", "host": "127.0.0.1"})
		psApp, err := ApplyServiceParams(map[string]any{
			"family": fam, "endpoint": "http://127.0.0.1:48858",
			"argv": []string{"/venv/bin/python", "/poly/serve/server.py", "--config", psCfg, "--host", "127.0.0.1"},
		}, famDir, ServiceApplyParams{LANAccess: true})
		if err != nil || psApp["endpoint"] != "http://0.0.0.0:48858" {
			t.Fatalf("ApplyServiceParams %s: %v err=%v", fam, psApp, err)
		}
		var lanDoc map[string]any
		rawLAN, err := os.ReadFile(filepath.Join(famDir, "polystrata-lan-config.json"))
		if err != nil || json.Unmarshal(rawLAN, &lanDoc) != nil || lanDoc["host"] != "0.0.0.0" {
			t.Fatalf("%s invalid polystrata-lan-config.json: %s err=%v", fam, string(rawLAN), err)
		}
	}
	if merged := MergeExtraServiceFlags("omlx", []string{"omlx", "serve", "--model-dir", "/m"}, []string{"--no-cache", "--memory-guard-gb", "32", "--hot-cache-max-size=16GB"}); !slices.Equal(merged, []string{"omlx", "serve", "--model-dir", "/m", "--memory-guard-gb", "32", "--hot-cache-max-size", "16GB", "--no-cache"}) {
		t.Fatalf("MergeExtraServiceFlags omlx = %v", merged)
	}
	engDir := filepath.Join(tmp, "prep-eng")
	writeBytes(t, filepath.Join(engDir, "engine", "llama-server"), []byte("bin"), 0o755)
	model := writeTestGGUF(t, filepath.Join(tmp, "m.gguf"), 12, ggufKV{"general.name", "M"}, ggufKV{"general.architecture", "qwen3"}, ggufKV{"qwen3.context_length", uint32(16384)})
	svcDir := filepath.Join(tmp, "svc")
	_ = os.MkdirAll(svcDir, 0o755)
	if sp, err := PrepareServicePlan(context.Background(), map[string]any{"model_path": model, "engine_path": engDir, "context_size": 4096}, svcDir, 49001); err != nil || sp["endpoint"] != "http://127.0.0.1:49001" {
		t.Fatalf("PrepareServicePlan: %v err=%v", sp, err)
	}

	// FastStartEnvDefaults, ApplyFastStartEnv* (incl. Windows case-insensitivity), BuildLocalLaunchSpec flags.
	if FastStartEnvDefaults("llama-cpp")["LLAMA_ARG_FIT"] != "off" || FastStartEnvDefaults("vllm")["VLLM_NO_USAGE_STATS"] != "1" || FastStartEnvDefaults("ninfer") != nil {
		t.Fatal("FastStartEnvDefaults mismatch")
	}
	winMap := applyFastStartEnvDefaultsMode("vllm", map[string]string{"hf_hub_offline": "0", "transformers_offline": "  "}, true)
	if winMap["hf_hub_offline"] != "0" || winMap["transformers_offline"] != "1" || winMap["HF_HUB_DISABLE_TELEMETRY"] != "1" {
		t.Fatalf("windows CI env map: %#v", winMap)
	}
	if s, ch := applyFastStartEnvSliceMode("llama-cpp", []string{"PATH=/bin", "llama_arg_fit=on"}, true); ch || len(s) != 2 {
		t.Fatalf("windows CI env slice should stay unchanged: changed=%v s=%v", ch, s)
	}
	if s, ch := applyFastStartEnvSliceMode("llama-cpp", []string{"PATH=/bin", "llama_arg_fit=  "}, true); !ch || s[1] != "llama_arg_fit=off" {
		t.Fatalf("windows CI blank slice failed: changed=%v s=%v", ch, s)
	}
	vllmSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "vllm", "executable": "/venv/bin/python3", "working_directory": "/venv"},
		ModelPath:    "/m", ServedModel: "q", ContextSize: 4096, Port: 48857, System: "Linux", Backend: "cuda",
	})
	if err != nil || slices.Contains(vllmSpec.StartupArgs, "--enforce-eager") {
		t.Fatalf("vllm Linux cuda unexpected: %v err=%v", vllmSpec.StartupArgs, err)
	}
	omlxSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "omlx", "executable": "/opt/omlx/bin/omlx", "working_directory": "/opt/omlx"},
		ModelPath:    "/m", ServedModel: "q", ContextSize: 4096, Port: 48857, System: "Darwin", Standalone: true,
	})
	if err != nil || !slices.Contains(omlxSpec.StartupArgs, "--no-hf-cache") {
		t.Fatalf("omlx spec unexpected: %v err=%v", omlxSpec.StartupArgs, err)
	}
}

func TestOllamaGGUFBlobServePlanAndCandidateTemplate(t *testing.T) {
	tmp := t.TempDir()
	engDir := filepath.Join(tmp, "prep-eng")
	writeBytes(t, filepath.Join(engDir, "engine", "llama-server"), []byte("bin"), 0o755)
	blob := writeTestGGUF(t, filepath.Join(tmp, "blobs", "sha256-"+strings.Repeat("a", 64)), 12,
		ggufKV{"general.name", "Qwen3-8B"},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)},
		ggufKV{"tokenizer.chat_template", "{{ prompt }}"},
	)
	svcDir := filepath.Join(tmp, "svc")
	_ = os.MkdirAll(svcDir, 0o755)
	if sp, err := PrepareServicePlan(context.Background(), map[string]any{"model_path": blob, "engine_path": engDir, "context_size": 4096}, svcDir, 49002); err != nil || sp["endpoint"] != "http://127.0.0.1:49002" {
		t.Fatalf("PrepareServicePlan rejected valid Ollama GGUF blob: %v err=%v", sp, err)
	}
	if kind, err := candModelKind(blob); err != nil || kind != "gguf" {
		t.Fatalf("candModelKind(ollama blob) = (%q, %v), want (gguf, nil)", kind, err)
	}
	if name, tpl, err := candReadModelTemplate(blob, ""); err != nil || name != "Qwen3-8B" || string(tpl) != "{{ prompt }}" {
		t.Fatalf("candReadModelTemplate(ollama blob) = (%q, %q, %v)", name, string(tpl), err)
	}
}

func TestMLXVLMStandaloneAPCEnvDefaults(t *testing.T) {
	tmp, sys := t.TempDir(), "Darwin"
	t.Setenv("APC_ENABLED", "")
	t.Setenv("APC_DISK_ENABLED", "")

	qwen3Dir := writeTestDirModel(t, filepath.Join(tmp, "qwen3"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 16384, "quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	qwen4Dir := writeTestDirModel(t, filepath.Join(tmp, "qwen4"), map[string]any{
		"model_type": "qwen4_moe", "text_config": map[string]any{"model_type": "qwen4_moe", "max_position_embeddings": 16384},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	instDir := filepath.Join(tmp, "inst-vlm")
	py := makeTestMLXVenv(t, filepath.Join(instDir, "venv"), sys, "0.8.4")
	inst := writeTestInstallation(t, filepath.Join(instDir, "installation.json"), "mlx-lm", py, instDir, []string{instDir}, "", nil)

	// 1. Standalone mlx_lm.server (text model) must not receive APC defaults.
	lmPlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: qwen3Dir, InstallationPath: inst, ContextSize: 4096, Port: IntPtr(48920), OutDir: filepath.Join(tmp, "lm"), System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped(mlx_lm): %v", err)
	}
	if _, has := lmPlan.Environment["APC_ENABLED"]; has {
		t.Fatalf("mlx_lm.server should not set APC_ENABLED, got %v", lmPlan.Environment)
	}

	// 2. Formal mode must stay cold-cache even for qwen4_moe.
	formalPlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: inst, ContextSize: 4096, Port: IntPtr(48921), OutDir: filepath.Join(tmp, "formal"), System: sys, StateDir: filepath.Join(tmp, "state"), Formal: true,
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped(formal): %v", err)
	}
	if _, has := formalPlan.Environment["APC_ENABLED"]; has {
		t.Fatalf("formal mlx mode should not set APC_ENABLED, got %v", formalPlan.Environment)
	}

	// 3. Explicit installation.json environment overrides must win.
	overrideDir := filepath.Join(tmp, "inst-override")
	overridePy := makeTestMLXVenv(t, filepath.Join(overrideDir, "venv"), sys, "0.8.4")
	overrideInst := writeTestInstallation(t, filepath.Join(overrideDir, "installation.json"), "mlx-lm", overridePy, overrideDir, []string{overrideDir}, "", map[string]string{"APC_ENABLED": "0", "APC_DISK_ENABLED": "1"})
	overridePlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: overrideInst, ContextSize: 4096, Port: IntPtr(48922), OutDir: filepath.Join(tmp, "vlm-inst-override"), System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped(inst override): %v", err)
	}
	if overridePlan.Environment["APC_ENABLED"] != "0" || overridePlan.Environment["APC_DISK_ENABLED"] != "1" {
		t.Fatalf("installation environment overrides were clobbered: %v", overridePlan.Environment)
	}

	// 4. Explicit host process env vars must not be overwritten by ServePlan defaults.
	t.Setenv("APC_ENABLED", "0")
	t.Setenv("APC_DISK_ENABLED", "1")
	hostEnvPlan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: inst, ContextSize: 4096, Port: IntPtr(48923), OutDir: filepath.Join(tmp, "vlm-host-override"), System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped(host env override): %v", err)
	}
	if _, has := hostEnvPlan.Environment["APC_ENABLED"]; has {
		t.Fatalf("host APC_ENABLED=0 should not be overwritten in plan env: %v", hostEnvPlan.Environment)
	}
	if _, has := hostEnvPlan.Environment["APC_DISK_ENABLED"]; has {
		t.Fatalf("host APC_DISK_ENABLED=1 should not be overwritten in plan env: %v", hostEnvPlan.Environment)
	}
}

func TestServePlanSplashGGUFAndDirectoryAndFlags(t *testing.T) {
	tmp := t.TempDir()
	gguf := writeTestGGUF(t, filepath.Join(tmp, "models", "qwen3.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Splash"}, ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)}, ggufKV{"qwen3.block_count", uint32(8)},
	)
	mlxDir := writeTestDirModel(t, filepath.Join(tmp, "models", "qwen3-mlx"), map[string]any{
		"model_type": "qwen3", "max_position_embeddings": 32768,
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)

	// Packaged Splash root with root wrapper AND internal engine/splash + install/launcher.py.
	splashDir := filepath.Join(tmp, "engines", "splash-1.9.1")
	splashExe := writeBytes(t, filepath.Join(splashDir, "splash"), []byte("#!/bin/sh\n"), 0o755)
	writeBytes(t, filepath.Join(splashDir, "install", "launcher.py"), []byte("# launcher\n"), 0o644)
	writeBytes(t, filepath.Join(splashDir, "engine", "splash"), []byte("macho"), 0o755)

	// ResolveEngineDirBinary must select root wrapper, NOT engine/splash.
	resolvedExe := ResolveEngineDirBinary(splashDir)
	if resolvedExe == "" {
		t.Fatalf("ResolveEngineDirBinary(splashDir) returned empty")
	}
	wantSplashExe, _ := evidence.ResolvePathStrict(splashExe)
	gotSplashExe, _ := evidence.ResolvePathStrict(resolvedExe)
	if gotSplashExe != wantSplashExe {
		t.Fatalf("ResolveEngineDirBinary(splashDir) = %q (%q), want %q", resolvedExe, gotSplashExe, wantSplashExe)
	}

	// Community EnginePath mode: both GGUF and MLX directory models.
	commGGUF := verifyServePlanSchema(t, "community-splash-gguf", ServePrepareOptions{
		ModelPath: gguf, EnginePath: splashExe, ContextSize: 4096, Port: IntPtr(48930),
		OutDir: filepath.Join(tmp, "out-comm-splash-gguf"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	}, "splash", false)
	if commGGUF.Argv[1] != "serve" || !slices.Contains(commGGUF.Argv, "--model-dir") || !slices.Contains(commGGUF.Argv, "--max-context") {
		t.Fatalf("unexpected community splash GGUF argv: %v", commGGUF.Argv)
	}

	commMLX := verifyServePlanSchema(t, "community-splash-mlx", ServePrepareOptions{
		ModelPath: mlxDir, EnginePath: splashExe, ContextSize: 8192, Port: IntPtr(48931),
		OutDir: filepath.Join(tmp, "out-comm-splash-mlx"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	}, "splash", false)
	if commMLX.Argv[1] != "serve" || !slices.Contains(commMLX.Argv, "--model-dir") || !slices.Contains(commMLX.Argv, "--max-context") {
		t.Fatalf("unexpected community splash MLX argv: %v", commMLX.Argv)
	}

	// Local InstallationPath mode: both GGUF and MLX directory models (only runs platform check cleanly on Darwin M3+ 26.4+).
	if runtime.GOOS == "darwin" {
		splashInst := writeTestInstallation(t, filepath.Join(splashDir, "installation.json"), "splash", splashExe, splashDir, []string{splashDir}, "", nil)
		verifyServePlanSchema(t, "local-splash-gguf", ServePrepareOptions{
			ModelPath: gguf, InstallationPath: splashInst, ContextSize: 4096, Port: IntPtr(48932),
			OutDir: filepath.Join(tmp, "out-local-splash-gguf"),
		}, "splash", false)
		verifyServePlanSchema(t, "local-splash-mlx", ServePrepareOptions{
			ModelPath: mlxDir, InstallationPath: splashInst, ContextSize: 8192, Port: IntPtr(48933),
			OutDir: filepath.Join(tmp, "out-local-splash-mlx"),
		}, "splash", false)
	}

	// MergeExtraServiceFlags must replace Splash replaceable flags cleanly.
	merged := MergeExtraServiceFlags("splash",
		[]string{"serve", "--model", "local/q", "--model-dir", "/m.gguf", "--max-context", "4096", "--kv-format", "bf16"},
		[]string{"--max-context", "16384", "--kv-format", "q8_0", "--weights", "auto"},
	)
	if idx := slices.Index(merged, "--max-context"); idx < 0 || merged[idx+1] != "16384" {
		t.Fatalf("--max-context not replaced: %v", merged)
	}
	if idx := slices.Index(merged, "--kv-format"); idx < 0 || merged[idx+1] != "q8_0" {
		t.Fatalf("--kv-format not replaced: %v", merged)
	}
	if idx := slices.Index(merged, "--weights"); idx < 0 || merged[idx+1] != "auto" {
		t.Fatalf("--weights auto not appended: %v", merged)
	}
}
