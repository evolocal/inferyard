package platforms

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAssetScanHFHubSnapshotsAndReverseSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires Unix")
	}
	tmp := t.TempDir()
	hfRepo := filepath.Join(tmp, "hf_models", "models--org--demo")
	blob := filepath.Join(hfRepo, "blobs", "deadbeef01")
	writeTestGGUF(t, blob, map[string]any{"general.architecture": "qwen4exp", "qwen4exp.context_length": uint32(32768), "tokenizer.chat_template": "{{ messages }}"}, 16)
	snapDir := filepath.Join(hfRepo, "snapshots", "rev1")
	_ = os.MkdirAll(snapDir, 0o755)
	_ = os.Symlink(blob, filepath.Join(snapDir, "mtp-Qwen4-draft.gguf"))

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{filepath.Join(hfRepo, "snapshots")}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: %+v err=%v", res, err)
	}
	models := asMapSlice(res.Details["models"])
	if len(models) != 1 || models[0]["available"] != false || models[0]["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("expected HF snapshot symlink auxiliary detection, got %+v", models)
	}

	// Reverse symlink (draft.gguf -> download/mtp-helper.gguf) also flags auxiliary.
	revRoot := filepath.Join(tmp, "rev_models")
	revTarget := filepath.Join(revRoot, "download", "mtp-helper.gguf")
	writeTestGGUF(t, revTarget, map[string]any{"general.architecture": "qwen4exp", "qwen4exp.context_length": uint32(32768), "tokenizer.chat_template": "{{ messages }}"}, 16)
	_ = os.Symlink(revTarget, filepath.Join(revRoot, "draft.gguf"))
	revRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{revRoot}})
	if err != nil || revRes.ExitCode != 0 {
		t.Fatalf("reverse symlink scan failed: %+v err=%v", revRes, err)
	}
	revModels := asMapSlice(revRes.Details["models"])
	if len(revModels) != 1 || revModels[0]["available"] != false || revModels[0]["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("expected reverse symlink auxiliary detection, got %+v", revModels)
	}
}

func TestAssetScanOverlappingRootsUsage(t *testing.T) {
	tmp := t.TempDir()
	parent := filepath.Join(tmp, "models")
	child := filepath.Join(parent, "sub")
	m1 := filepath.Join(parent, "a.gguf")
	m2 := filepath.Join(child, "b.gguf")
	writeTestGGUF(t, m1, map[string]any{"general.architecture": "llama", "tokenizer.chat_template": "ok"}, 8)
	writeTestGGUF(t, m2, map[string]any{"general.architecture": "llama", "tokenizer.chat_template": "ok"}, 8)

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{parent, child}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("overlapping root scan failed: %+v err=%v", res, err)
	}
	models := asMapSlice(res.Details["models"])
	if len(models) != 2 {
		t.Fatalf("expected 2 deduplicated models, got %d", len(models))
	}
	roots := asMapSlice(res.Details["roots"])
	if len(roots) != 2 {
		t.Fatalf("expected 2 root entries, got %d", len(roots))
	}
	s1, s2 := mustStat(t, m1).Size(), mustStat(t, m2).Size()
	if asInt64Default(roots[0]["disk_usage_bytes"], -1) != s1+s2 {
		t.Fatalf("parent root usage=%v want %d", roots[0]["disk_usage_bytes"], s1+s2)
	}
	if asInt64Default(roots[1]["disk_usage_bytes"], -1) != s2 {
		t.Fatalf("child root usage=%v want %d", roots[1]["disk_usage_bytes"], s2)
	}
}

func TestAssetScanEnginesMetaInstallationsAndDarwinVLLM(t *testing.T) {
	tmp := t.TempDir()
	enginesRoot := filepath.Join(tmp, "engines")
	prismBin := writeTestExec(t, filepath.Join(enginesRoot, "llama-cpp-prism", "llama-server"), nil)
	writeTestJSON(t, filepath.Join(enginesRoot, "llama-cpp-prism", "engine-prepare.json"), map[string]any{
		"kind":       "engine_prepare.v1",
		"source_url": "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/llama-b12232-bin-macos-arm64.tar.gz",
	})
	nonExec := filepath.Join(enginesRoot, "non-exec", "llama-server")
	_ = os.MkdirAll(filepath.Dir(nonExec), 0o755)
	_ = os.WriteFile(nonExec, []byte("plain"), 0o644)

	mlxDir := filepath.Join(enginesRoot, "mlx-lm-latest")
	mlxPy := writeTestExec(t, filepath.Join(mlxDir, "venv", "bin", "python3"), nil)
	writeTestDistMetadata(t, filepath.Join(mlxDir, "venv"), "mlx_lm", "mlx-lm", "", "python3.15", "0.24.1")
	mlxInst := writeTestJSON(t, filepath.Join(mlxDir, "installation.json"), map[string]any{"family": "mlx-lm", "version": "0.24.0", "executable": mlxPy})

	coDir := filepath.Join(enginesRoot, "llama-b8508-cuda")
	coBin := writeTestExec(t, filepath.Join(coDir, "llama-server"), nil)
	writeTestJSON(t, filepath.Join(coDir, "installation.json"), map[string]any{"family": "llama-cpp", "version": "b9001", "executable": coBin})

	// Empty venv dir must NOT override engine-prepare receipt version.
	prepInstDir := filepath.Join(enginesRoot, "llama-b8508")
	prepBin := writeTestExec(t, filepath.Join(prepInstDir, "llama-server"), nil)
	writeTestJSON(t, filepath.Join(prepInstDir, "engine-prepare.json"), map[string]any{"family": "llama-cpp", "engine_release": "b9001"})
	_ = os.MkdirAll(filepath.Join(prepInstDir, "venv"), 0o755)
	writeTestJSON(t, filepath.Join(prepInstDir, "installation.json"), map[string]any{"family": "llama-cpp", "executable": prepBin})

	extBin := writeTestExec(t, filepath.Join(tmp, "external", "llama-server"), nil)
	extInst := writeTestJSON(t, filepath.Join(enginesRoot, "ext-wrap", "installation.json"), map[string]any{"family": "llama-cpp", "executable": extBin})

	vllmMetalDir := filepath.Join(enginesRoot, "vllm-metal")
	vllmMetalPy := writeTestExec(t, filepath.Join(vllmMetalDir, "venv", "bin", "python3"), nil)
	metalSite := filepath.Join(vllmMetalDir, "venv", "lib", "python3.12", "site-packages")
	_ = os.MkdirAll(filepath.Join(metalSite, "vllm"), 0o755)
	_ = os.WriteFile(filepath.Join(metalSite, "vllm", "__init__.py"), []byte(""), 0o600)
	_ = os.MkdirAll(filepath.Join(metalSite, "vllm_metal-0.31.0.dist-info"), 0o755)
	writeTestDistMetadata(t, filepath.Join(vllmMetalDir, "venv"), "vllm", "vllm", "0.31.0", "python3.12", "0.31.0")
	vllmMetalInst := writeTestJSON(t, filepath.Join(vllmMetalDir, "installation.json"), map[string]any{"family": "vllm", "executable": vllmMetalPy})

	basic, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}})
	if err != nil || basic.ExitCode != 0 {
		t.Fatalf("basic ScanAssets failed: %+v err=%v", basic, err)
	}
	for _, e := range asMapSlice(basic.Details["engines"]) {
		if len(e) != 3 {
			t.Fatalf("basic scan must only include path/receipt/modified_ns, got %+v", e)
		}
	}

	full, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}, IncludeEngineMeta: true})
	if err != nil || full.ExitCode != 0 {
		t.Fatalf("meta ScanAssets failed: %+v err=%v", full, err)
	}
	byPath := map[string]map[string]any{}
	for _, e := range asMapSlice(full.Details["engines"]) {
		byPath[asString(e["path"])] = e
	}
	if _, ok := byPath[safeResolveText(extInst)]; ok {
		t.Fatalf("external executable installation.json must be excluded")
	}
	if runtime.GOOS != "windows" {
		if _, ok := byPath[safeResolveText(nonExec)]; ok {
			t.Fatalf("non-executable binary must be excluded on Unix")
		}
	}
	pm := byPath[safeResolveText(prismBin)]
	if pm["version"] != "prism-b12232-f702476" || pm["distribution"] != "prism-b12232-f702476-metal" || pm["managed"] != true || pm["deletable"] != true {
		t.Fatalf("unexpected prism meta: %+v", pm)
	}
	mm := byPath[safeResolveText(mlxInst)]
	if mm["version"] != "0.24.0" || mm["python"] != "3.15" || mm["install_mode"] != "managed_venv" {
		t.Fatalf("unexpected mlx meta: %+v", mm)
	}
	if _, hasPkgs := mm["packages"]; hasPkgs {
		t.Fatalf("mlx-lm without mlx-vlm must omit packages field, got %+v", mm)
	}
	cm := byPath[safeResolveText(coBin)]
	if cm["version"] != "b9001" || cm["distribution"] != "b9001-cuda" || cm["managed"] != true {
		t.Fatalf("unexpected coexisting binary meta: %+v", cm)
	}
	if byPath[safeResolveText(prepBin)]["version"] != "b9001" {
		t.Fatalf("empty venv dir must not override receipt version: %+v", byPath[safeResolveText(prepBin)])
	}
	vm := byPath[safeResolveText(vllmMetalInst)]
	if vm["version"] != "0.31.0" || vm["python"] != "3.12" {
		t.Fatalf("unexpected vllm meta: %+v", vm)
	}
	if PlatformName() == "Darwin" && vm["backend"] != "metal" {
		t.Fatalf("expected Darwin vllm backend=metal, got %+v", vm)
	}
	roots := asMapSlice(full.Details["roots"])
	wantUsage := mustStat(t, prismBin).Size() + mustStat(t, coBin).Size() + mustStat(t, prepBin).Size()
	if runtime.GOOS == "windows" {
		wantUsage += mustStat(t, nonExec).Size()
	}
	if asInt64Default(roots[0]["disk_usage_bytes"], -1) != wantUsage {
		t.Fatalf("engine root disk_usage_bytes=%v, want %d", roots[0]["disk_usage_bytes"], wantUsage)
	}
}

func TestAssetScanMLXPackagesMetadata(t *testing.T) {
	tmp := t.TempDir()
	enginesRoot := filepath.Join(tmp, "engines")

	mlxWithVLM := filepath.Join(enginesRoot, "mlx-lm-vlm")
	pyWithVLM := writeTestExec(t, filepath.Join(mlxWithVLM, "venv", "bin", "python3"), nil)
	writeTestDistMetadata(t, filepath.Join(mlxWithVLM, "venv"), "mlx_lm", "mlx-lm", "0.32.2", "python3.12", "0.32.2")
	writeTestDistMetadata(t, filepath.Join(mlxWithVLM, "venv"), "mlx_vlm", "mlx-vlm", "0.8.4", "python3.12", "0.8.4")
	instWithVLM := writeTestJSON(t, filepath.Join(mlxWithVLM, "installation.json"), map[string]any{
		"family": "mlx-lm", "version": "0.32.2", "executable": pyWithVLM,
	})

	mlxPlain := filepath.Join(enginesRoot, "mlx-lm-plain")
	pyPlain := writeTestExec(t, filepath.Join(mlxPlain, "venv", "bin", "python3"), nil)
	writeTestDistMetadata(t, filepath.Join(mlxPlain, "venv"), "mlx_lm", "mlx-lm", "0.32.2", "python3.12", "0.32.2")
	instPlain := writeTestJSON(t, filepath.Join(mlxPlain, "installation.json"), map[string]any{
		"family": "mlx-lm", "version": "0.32.2", "executable": pyPlain,
	})

	basic, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}})
	if err != nil || basic.ExitCode != 0 {
		t.Fatalf("basic ScanAssets failed: %+v err=%v", basic, err)
	}
	for _, e := range asMapSlice(basic.Details["engines"]) {
		if _, hasPkgs := e["packages"]; hasPkgs {
			t.Fatalf("basic scan must not include packages field, got %+v", e)
		}
	}

	full, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}, IncludeEngineMeta: true})
	if err != nil || full.ExitCode != 0 {
		t.Fatalf("meta ScanAssets failed: %+v err=%v", full, err)
	}
	byPath := map[string]map[string]any{}
	for _, e := range asMapSlice(full.Details["engines"]) {
		byPath[asString(e["path"])] = e
	}
	withRec := byPath[safeResolveText(instWithVLM)]
	pkgs, ok := withRec["packages"].(map[string]string)
	if !ok || pkgs["mlx-vlm"] != "0.8.4" || len(pkgs) != 1 {
		t.Fatalf("expected packages={mlx-vlm:0.8.4}, got %#v", withRec["packages"])
	}
	plainRec := byPath[safeResolveText(instPlain)]
	if _, hasPkgs := plainRec["packages"]; hasPkgs {
		t.Fatalf("plain mlx-lm must not include packages field, got %+v", plainRec)
	}

	// When tiktoken is also installed, annotateScannedEnginePackages reports both mlx-vlm and tiktoken.
	writeTestDistMetadata(t, filepath.Join(mlxWithVLM, "venv"), "tiktoken", "tiktoken", "0.9.0", "python3.12", "0.9.0")
	full2, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}, IncludeEngineMeta: true})
	if err != nil || full2.ExitCode != 0 {
		t.Fatalf("meta ScanAssets with tiktoken failed: %+v err=%v", full2, err)
	}
	for _, e := range asMapSlice(full2.Details["engines"]) {
		if asString(e["path"]) == safeResolveText(instWithVLM) {
			pkgs2, ok := e["packages"].(map[string]string)
			if !ok || pkgs2["mlx-vlm"] != "0.8.4" || pkgs2["tiktoken"] != "0.9.0" {
				t.Fatalf("expected packages={mlx-vlm:0.8.4, tiktoken:0.9.0}, got %#v", e["packages"])
			}
		}
	}
}
