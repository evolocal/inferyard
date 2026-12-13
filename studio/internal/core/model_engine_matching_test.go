package core

import (
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"testing"
)

func TestStrataAndPolystrataCompatibilityIsolation(t *testing.T) {
	strataEng := EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Kind: "local_installation"}
	polyEng := EngineAsset{Name: "PolyStrata · v0.2.20-poly.9", Family: inferyard.PolystrataFamily, Kind: "local_installation"}
	llamaNew := EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Version: "b12977", Distribution: "ggml-org"}

	qwen4GGUF := ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Available: true}
	gemmaGGUF := ModelAsset{Name: "Gemma-4-26B.gguf", Format: "gguf", Architecture: "gemma4", Available: true}
	unknownArchGGUF := ModelAsset{Name: "Unknown.gguf", Format: "gguf", Architecture: "", Available: true}
	polyPack := ModelAsset{Name: "qwen3.8-flash-next-q2_0", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Available: true}
	strataPack := ModelAsset{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Available: true}

	if CompatibleStandaloneEngine(qwen4GGUF, strataEng) {
		t.Fatal("Strata must reject raw Qwen4 GGUF")
	}
	if !CompatibleStandaloneEngine(qwen4GGUF, llamaNew) {
		t.Fatal("llama.cpp b12977 must accept Qwen4 GGUF")
	}
	if CompatibleStandaloneEngine(gemmaGGUF, strataEng) {
		t.Fatal("Strata must reject raw non-Qwen4 GGUF")
	}
	if !CompatibleStandaloneEngine(gemmaGGUF, polyEng) {
		t.Fatal("PolyStrata should accept supported gemma4 GGUF")
	}
	if CompatibleStandaloneEngine(unknownArchGGUF, polyEng) || CompatibleStandaloneEngine(unknownArchGGUF, strataEng) {
		t.Fatal("unknown-architecture GGUF must not match PolyStrata or Strata")
	}
	if CompatibleStandaloneEngine(polyPack, strataEng) {
		t.Fatal("Strata must reject PolyStrata pack")
	}
	if !CompatibleStandaloneEngine(polyPack, polyEng) {
		t.Fatal("PolyStrata must accept PolyStrata pack")
	}
	if CompatibleStandaloneEngine(strataPack, polyEng) {
		t.Fatal("PolyStrata must reject Strata pack")
	}
	if !CompatibleStandaloneEngine(strataPack, strataEng) {
		t.Fatal("Strata must accept Strata pack")
	}
}

func TestPrismFileTypeAndDirectoryQuantCompatibility(t *testing.T) {
	renamedPrism := ModelAsset{Name: "custom.gguf", Path: "/models/custom.gguf", Format: "gguf", FileType: ptr(int64(141)), Available: true}
	upstream := EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Version: "b12977", Distribution: "ggml-org"}
	prism := EngineAsset{Name: "llama.cpp · PrismML · b12232", Family: "llama-cpp", Version: "prism-b12232-f702476", Distribution: "PrismML"}
	if !IsPrismOnlyGGUF(renamedPrism) || CompatibleStandaloneEngine(renamedPrism, upstream) || !CompatibleStandaloneEngine(renamedPrism, prism) {
		t.Fatal("file_type=141 GGUF must require PrismML even when renamed")
	}
	standardInPrismDir := ModelAsset{Name: "model.gguf", Path: "/models/pq2_0-compare/model.gguf", Format: "gguf", FileType: ptr(int64(15)), Available: true}
	unknownHighType := ModelAsset{Name: "model.gguf", Path: "/models/model.gguf", Format: "gguf", FileType: ptr(int64(140)), Available: true}
	if IsPrismOnlyGGUF(standardInPrismDir) || IsPrismOnlyGGUF(unknownHighType) {
		t.Fatal("known non-Prism file_type must not fall back to filename or broad >=140 range")
	}

	mlxDir := ModelAsset{Name: "qwen-4bit", Format: "directory", QuantFormat: "mlx", Available: true}
	awqDir := ModelAsset{Name: "qwen-awq", Format: "directory", QuantFormat: "hf_quant", Available: true}
	binDir := ModelAsset{Name: "qwen-pt", Format: "directory", QuantFormat: "pytorch_bin", Available: true}
	mlxEng := EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal"}
	vllmMetal := EngineAsset{Name: "vLLM · 0.31.0", Family: "vllm", Backend: "metal"}
	vllmCUDA := EngineAsset{Name: "vLLM · 0.8.0", Family: "vllm", Backend: "cuda"}

	if !CompatibleStandaloneEngine(mlxDir, mlxEng) || !CompatibleStandaloneEngine(mlxDir, vllmMetal) || CompatibleStandaloneEngine(mlxDir, vllmCUDA) {
		t.Fatal("MLX directory compatibility mismatch across mlx-lm, vllm-metal, and vllm-cuda")
	}
	if CompatibleStandaloneEngine(awqDir, mlxEng) || CompatibleStandaloneEngine(binDir, mlxEng) {
		t.Fatal("mlx-lm must reject hf_quant and pytorch_bin directories")
	}
	if !CompatibleStandaloneEngine(awqDir, vllmCUDA) || !CompatibleStandaloneEngine(binDir, vllmCUDA) {
		t.Fatal("vLLM CUDA must accept hf_quant and pytorch_bin directories")
	}
}

func TestPythonVenvDedupePreservesDistinctVenvsSharingBasePython(t *testing.T) {
	baseRoot := t.TempDir()
	basePython := filepath.Join(baseRoot, "python3.12")
	mustWriteFile(t, basePython, []byte("#!/bin/sh\n"), 0o700)
	wsEngines := filepath.Join(baseRoot, "engines")

	mkVenv := func(name string) string {
		dir := filepath.Join(wsEngines, name)
		binDir := filepath.Join(dir, "venv", "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		pyLink := filepath.Join(binDir, "python3")
		if err := os.Symlink(basePython, pyLink); err != nil {
			t.Fatal(err)
		}
		return writeTestInstallation(t, dir, "mlx-lm", map[string]any{
			"executable": pyLink, "runtime_roots": []string{filepath.Join(dir, "venv")}, "environment": map[string]string{},
		})
	}
	venvA := mkVenv("mlx-lm-0.31.0")
	venvB := mkVenv("mlx-lm-0.32.2")

	// Auto-discovered duplicate of venvA (via explicit registration pointing at same venv/bin/python3) must dedupe,
	// while distinct venvB sharing the same basePython symlink target must be kept.
	dupOfA := filepath.Join(baseRoot, "explicit-mlx-a.json")
	mustWriteJSON(t, dupOfA, map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm",
		"executable": filepath.Join(filepath.Dir(venvA), "venv", "bin", "python3"),
		"working_directory": filepath.Dir(venvA), "runtime_roots": []string{filepath.Join(filepath.Dir(venvA), "venv")}, "environment": map[string]string{},
	}, 0o600)

	all := allKnownEngineInstallations(UserSettings{EngineInstallations: []string{dupOfA}}, wsEngines)
	if len(all) != 2 {
		t.Fatalf("expected explicit venvA (deduping auto-discovered venvA) + distinct venvB, got %d: %+v", len(all), all)
	}
	if !sameFileOrPath(all[0], dupOfA) || !sameFileOrPath(all[1], venvB) {
		t.Fatalf("unexpected installation list: %+v", all)
	}
}
