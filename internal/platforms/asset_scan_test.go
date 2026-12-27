package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeTestJSON(t *testing.T, path string, payload any) string {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestExec(t *testing.T, path string) string {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestNinfer(t *testing.T, path string, ver byte, dir map[string]any) string {
	t.Helper()
	rawDir, _ := json.Marshal(dir)
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00")
	buf.WriteByte(ver)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(rawDir)))
	if ver == 3 {
		buf.Write(bytes.Repeat([]byte{0x11}, 16))
	}
	buf.Write(rawDir)
	buf.Write(make([]byte, 256))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestDistMetadata(t *testing.T, venvDir, distName, pkgName, version, pyVer, distVer string) {
	t.Helper()
	dist := filepath.Join(venvDir, "lib", pyVer, "site-packages", distName+"-"+distVer+".dist-info")
	_ = os.MkdirAll(dist, 0o755)
	lines := "Metadata-Version: 2.1\nName: " + pkgName + "\n"
	if version != "" {
		lines += "Version: " + version + "\n"
	}
	if err := os.WriteFile(filepath.Join(dist, "METADATA"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustStatSize(t *testing.T, p string) int64 {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}

func TestAssetScanModelsFormatsShardsAuxAndSymlinks(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")

	prismPath := filepath.Join(modelsRoot, "bonsai", "prism.gguf")
	writeTestGGUF(t, prismPath, map[string]any{"general.name": "Bonsai", "general.architecture": "qwen35", "general.file_type": uint32(141), "qwen35.context_length": uint32(32768), "tokenizer.chat_template": "{{ messages }}"}, 16)
	s1, s2 := filepath.Join(modelsRoot, "split", "Qwen4-00001-of-00002.gguf"), filepath.Join(modelsRoot, "split", "Qwen4-00002-of-00002.gguf")
	writeTestGGUF(t, s1, map[string]any{"general.name": "Qwen4-Split", "general.architecture": "llama", "split.count": uint32(2), "tokenizer.chat_template": "ok"}, 8)
	writeTestGGUF(t, s2, map[string]any{"split.count": uint32(2)}, 8)
	inc := filepath.Join(modelsRoot, "split", "Partial-00001-of-00003.gguf")
	writeTestGGUF(t, inc, map[string]any{"general.architecture": "llama"}, 8)
	auxPath := filepath.Join(modelsRoot, "polystrata-data", "mtp", "mtp-helper.gguf")
	writeTestGGUF(t, auxPath, map[string]any{"general.architecture": "llama"}, 4)
	nf2 := writeTestNinfer(t, filepath.Join(modelsRoot, "ninfer", "qwen.ninfer"), 2, map[string]any{
		"identity": map[string]any{"model_id": "qwen3.5-4b", "architecture": "qwen3_5"},
		"objects":  []map[string]any{{"name": "mtp.0.weight", "kind": "tensor", "bytes": 1024}, {"name": "chat_template.jinja", "kind": "resource", "bytes": 128}},
	})
	nf3 := writeTestNinfer(t, filepath.Join(modelsRoot, "ninfer", "bonsai.ninfer"), 3, map[string]any{
		"components": map[string]any{"text": map[string]any{"config": map[string]any{"model_type": "bonsai", "max_position_embeddings": 32768}}, "mtp": map[string]any{"layers": 1}},
		"objects":    []map[string]any{{"id": "tokenizer_config.json", "kind": "resource", "bytes": 256}},
	})
	mlxDir := filepath.Join(modelsRoot, "dir-mlx")
	writeTestJSON(t, filepath.Join(mlxDir, "config.json"), map[string]any{"model_type": "qwen3_5", "text_config": map[string]any{"model_max_length": 262144}, "quantization": map[string]any{"bits": 4, "group_size": 64}})
	writeTestJSON(t, filepath.Join(mlxDir, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(mlxDir, "chat_template.jinja"), []byte("{{ messages }}"), 0o600)
	_ = os.WriteFile(filepath.Join(mlxDir, "model.safetensors"), []byte("WEIGHTS"), 0o600)

	awqDir := filepath.Join(modelsRoot, "dir-awq")
	writeTestJSON(t, filepath.Join(awqDir, "config.json"), map[string]any{"architectures": []string{"Qwen3ForCausalLM"}, "max_position_embeddings": 32768, "quantization_config": map[string]any{"quant_method": "awq"}})
	writeTestJSON(t, filepath.Join(awqDir, "tokenizer_config.json"), map[string]any{"chat_template": "{{ messages }}"})
	_ = os.WriteFile(filepath.Join(awqDir, "model.safetensors"), []byte("AWQ"), 0o600)

	ptDir := filepath.Join(modelsRoot, "dir-pt")
	writeTestJSON(t, filepath.Join(ptDir, "config.json"), map[string]any{"model_type": "qwen3"})
	writeTestJSON(t, filepath.Join(ptDir, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(ptDir, "pytorch_model.bin"), []byte("PTBIN"), 0o600)

	outsideJinja := filepath.Join(tmp, "outside.jinja")
	_ = os.WriteFile(outsideJinja, []byte("{{ messages }}"), 0o600)
	escDir := filepath.Join(modelsRoot, "dir-escaped")
	writeTestJSON(t, filepath.Join(escDir, "config.json"), map[string]any{"model_type": "qwen3"})
	writeTestJSON(t, filepath.Join(escDir, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(escDir, "model.safetensors"), []byte("ESC"), 0o600)
	if runtime.GOOS != "windows" {
		_ = os.Symlink(outsideJinja, filepath.Join(escDir, "chat_template.jinja"))
	}
	writeTestGGUF(t, filepath.Join(modelsRoot, "a", "b", "c", "d", "e", "too-deep.gguf"), map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, filepath.Join(modelsRoot, "node_modules", "ignored.gguf"), map[string]any{"general.architecture": "llama"}, 4)

	execRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot, modelsRoot, "   "}})
	if err != nil || execRes.ExitCode != 0 || execRes.Details["definition"] != AssetScanDefinition || execRes.Details["model_requests_sent"] != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", execRes, err)
	}
	byPath := map[string]map[string]any{}
	for _, m := range asMapSlice(execRes.Details["models"]) {
		byPath[asString(m["path"])] = m
	}
	if _, leaked := byPath[safeResolveText(auxPath)]; leaked {
		t.Fatal("PolyStrata auxiliary GGUF leaked")
	}
	if byPath[safeResolveText(prismPath)]["file_type"] != int64(141) ||
		byPath[safeResolveText(s1)]["size_bytes"] != mustStatSize(t, s1)+mustStatSize(t, s2) ||
		byPath[safeResolveText(inc)]["reason"] != "split_gguf_incomplete" ||
		byPath[safeResolveText(nf2)]["format"] != "ninfer" || byPath[safeResolveText(nf3)]["context_length"] != int64(32768) ||
		byPath[safeResolveText(mlxDir)]["quant_format"] != "mlx" || byPath[safeResolveText(mlxDir)]["context_length"] != int64(262144) ||
		byPath[safeResolveText(awqDir)]["quant_format"] != "hf_quant" || byPath[safeResolveText(ptDir)]["quant_format"] != "pytorch_bin" ||
		byPath[safeResolveText(escDir)]["reason"] != "chat_template_unavailable" {
		t.Fatalf("unexpected scanned models: %+v", byPath)
	}
	roots := asMapSlice(execRes.Details["roots"])
	if len(roots) != 1 || asInt64Default(roots[0]["disk_usage_bytes"], 0) != asInt64Default(execRes.Details["total_model_bytes"], 0)+mustStatSize(t, auxPath) {
		t.Fatalf("unexpected roots: %+v", roots)
	}
	if typed, err := execRes.TypedResult(); err != nil || len(typed.Models) != len(byPath) {
		t.Fatalf("TypedResult failed: err=%v len=%d", err, len(typed.Models))
	}
}

func TestAssetScanSharedSymlinkShardsAndHFHubAux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink test requires Unix")
	}
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")
	iq3Dir, q2Dir := filepath.Join(modelsRoot, "iq3s"), filepath.Join(modelsRoot, "q2kxl")
	sharedNgram := filepath.Join(iq3Dir, "shared-ngram.gguf")
	iq3S1, iq3S2 := filepath.Join(iq3Dir, "M-IQ3-00001-of-00002.gguf"), filepath.Join(iq3Dir, "M-IQ3-00002-of-00002.gguf")
	q2S1, q2S2 := filepath.Join(q2Dir, "M-Q2-00001-of-00002.gguf"), filepath.Join(q2Dir, "M-Q2-00002-of-00002.gguf")
	orphanSec := filepath.Join(modelsRoot, "orphan", "sec.gguf")
	writeTestGGUF(t, sharedNgram, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 8)
	writeTestGGUF(t, iq3S1, map[string]any{"general.name": "IQ3", "general.architecture": "qwen4exp", "split.no": uint32(0), "split.count": uint32(2), "tokenizer.chat_template": "ok"}, 16)
	writeTestGGUF(t, q2S1, map[string]any{"general.name": "Q2", "general.architecture": "qwen4exp", "split.no": uint32(0), "split.count": uint32(2), "tokenizer.chat_template": "ok"}, 16)
	writeTestGGUF(t, orphanSec, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 8)
	_ = os.Symlink(filepath.Base(sharedNgram), iq3S2)
	_ = os.Symlink(filepath.Join("..", "iq3s", filepath.Base(sharedNgram)), q2S2)

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	wantDeduped := mustStatSize(t, iq3S1) + mustStatSize(t, q2S1) + mustStatSize(t, sharedNgram)
	if err != nil || len(asMapSlice(res.Details["models"])) != 2 || asInt64Default(res.Details["total_model_bytes"], 0) != wantDeduped {
		t.Fatalf("unexpected shared shard scan: res=%+v err=%v want=%d", res, err, wantDeduped)
	}
	if explicit, err := DiscoverModels(context.Background(), nil, orphanSec); err != nil || len(explicit) != 1 || explicit[0]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("unexpected explicit secondary shard: %+v err=%v", explicit, err)
	}
	hfRepo := filepath.Join(tmp, "hf", "models--org--demo")
	blob := filepath.Join(hfRepo, "blobs", "deadbeef01")
	writeTestGGUF(t, blob, map[string]any{"general.architecture": "qwen4exp", "qwen4exp.context_length": uint32(32768), "tokenizer.chat_template": "{{ messages }}"}, 16)
	snapDir := filepath.Join(hfRepo, "snapshots", "rev1")
	_ = os.MkdirAll(snapDir, 0o755)
	_ = os.Symlink(blob, filepath.Join(snapDir, "mtp-Qwen4-draft.gguf"))
	if hfRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{filepath.Join(hfRepo, "snapshots")}}); err != nil ||
		len(asMapSlice(hfRes.Details["models"])) != 1 || asMapSlice(hfRes.Details["models"])[0]["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("expected HF snapshot auxiliary detection: %+v err=%v", hfRes, err)
	}
}

func TestAssetScanEnginesMetaAndInstallations(t *testing.T) {
	tmp := t.TempDir()
	enginesRoot := filepath.Join(tmp, "engines")
	prismBin := writeTestExec(t, filepath.Join(enginesRoot, "llama-cpp-prism", "llama-server"))
	writeTestJSON(t, filepath.Join(enginesRoot, "llama-cpp-prism", "engine-prepare.json"), map[string]any{
		"kind": "engine_prepare.v1", "source_url": "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/llama-b12232-bin-macos-arm64.tar.gz",
	})
	nonExec := filepath.Join(enginesRoot, "non-exec", "llama-server")
	_ = os.MkdirAll(filepath.Dir(nonExec), 0o755)
	_ = os.WriteFile(nonExec, []byte("plain"), 0o644)

	mlxDir := filepath.Join(enginesRoot, "mlx-lm-latest")
	mlxPy := writeTestExec(t, filepath.Join(mlxDir, "venv", "bin", "python3"))
	writeTestDistMetadata(t, filepath.Join(mlxDir, "venv"), "mlx_lm", "mlx-lm", "", "python3.15", "0.24.1")
	mlxInst := writeTestJSON(t, filepath.Join(mlxDir, "installation.json"), map[string]any{"family": "mlx-lm", "version": "0.24.0", "executable": mlxPy})

	coDir := filepath.Join(enginesRoot, "llama-b8508-cuda")
	coBin := writeTestExec(t, filepath.Join(coDir, "llama-server"))
	writeTestJSON(t, filepath.Join(coDir, "installation.json"), map[string]any{"family": "llama-cpp", "version": "b9001", "executable": coBin})

	extBin := writeTestExec(t, filepath.Join(tmp, "external", "llama-server"))
	extInst := writeTestJSON(t, filepath.Join(enginesRoot, "ext-wrap", "installation.json"), map[string]any{"family": "llama-cpp", "executable": extBin})

	vllmDir := filepath.Join(enginesRoot, "vllm-metal")
	vllmPy := writeTestExec(t, filepath.Join(vllmDir, "venv", "bin", "python3"))
	metalSite := filepath.Join(vllmDir, "venv", "lib", "python3.12", "site-packages")
	_ = os.MkdirAll(filepath.Join(metalSite, "vllm_metal-0.31.0.dist-info"), 0o755)
	writeTestDistMetadata(t, filepath.Join(vllmDir, "venv"), "vllm", "vllm", "0.31.0", "python3.12", "0.31.0")
	vllmInst := writeTestJSON(t, filepath.Join(vllmDir, "installation.json"), map[string]any{"family": "vllm", "executable": vllmPy})

	basic, err := ScanAssets(context.Background(), ScanAssetsOptions{EngineRoots: []string{enginesRoot}})
	if err != nil || basic.ExitCode != 0 {
		t.Fatalf("basic ScanAssets failed: %+v err=%v", basic, err)
	}
	for _, e := range asMapSlice(basic.Details["engines"]) {
		if len(e) != 3 {
			t.Fatalf("basic scan must only include 3 fields, got %+v", e)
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
		t.Fatal("external executable installation.json must be excluded")
	}
	if runtime.GOOS != "windows" {
		if _, ok := byPath[safeResolveText(nonExec)]; ok {
			t.Fatal("non-executable binary must be excluded on Unix")
		}
	}
	pm, mm, cm, vm := byPath[safeResolveText(prismBin)], byPath[safeResolveText(mlxInst)], byPath[safeResolveText(coBin)], byPath[safeResolveText(vllmInst)]
	if pm["version"] != "prism-b12232-f702476" || pm["distribution"] != "prism-b12232-f702476-metal" || pm["deletable"] != true {
		t.Fatalf("unexpected prism meta: %+v", pm)
	}
	if mm["version"] != "0.24.0" || mm["python"] != "3.15" || mm["install_mode"] != "managed_venv" {
		t.Fatalf("unexpected mlx meta: %+v", mm)
	}
	if cm["version"] != "b9001" || cm["distribution"] != "b9001-cuda" || vm["version"] != "0.31.0" || (PlatformName() == "Darwin" && vm["backend"] != "metal") {
		t.Fatalf("unexpected co/vllm meta: %+v / %+v", cm, vm)
	}
}

func TestAssetScanExtractsGGUFTokPre(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")
	musePath := filepath.Join(modelsRoot, "muse", "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf")
	writeTestGGUF(t, musePath, map[string]any{
		"general.name":             "Muse-Glimmer-1.5-30B",
		"general.architecture":     "muse-glimmer",
		"tokenizer.ggml.pre":       "inkling2",
		"tokenizer.chat_template":  "{{ messages }}",
		"muse-glimmer.block_count": uint32(52),
	}, 16)
	exec, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || exec.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: %+v err=%v", exec, err)
	}
	res, err := exec.TypedResult()
	if err != nil || len(res.Models) != 1 {
		t.Fatalf("TypedResult failed: %+v err=%v", res, err)
	}
	if res.Models[0].Architecture == nil || *res.Models[0].Architecture != "muse-glimmer" || res.Models[0].TokenizerPre != "inkling2" {
		t.Fatalf("unexpected scanned model metadata: %+v", res.Models[0])
	}
}
