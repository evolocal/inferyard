package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeTestJSON(t *testing.T, path string, payload any) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestExec(t *testing.T, path string, body []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if len(body) == 0 {
		body = []byte("#!/bin/sh\nexit 0\n")
	}
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestNinferV2(t *testing.T, path string, hasMTP, withChat bool) string {
	t.Helper()
	objects := []map[string]any{{"name": "blk.0.weight", "kind": "tensor", "bytes": 4096}}
	if hasMTP {
		objects = append(objects, map[string]any{"name": "mtp.0.weight", "kind": "tensor", "bytes": 1024})
	}
	if withChat {
		objects = append(objects, map[string]any{"name": "chat_template.jinja", "kind": "resource", "bytes": 128})
	}
	rawDir, err := json.Marshal(map[string]any{
		"identity": map[string]any{"model_id": "qwen3.5-4b", "architecture": "qwen3_5"},
		"objects":  objects,
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00")
	buf.WriteByte(2)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(rawDir)))
	buf.Write(rawDir)
	buf.Write(make([]byte, 512))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestNinferV3(t *testing.T, path string) string {
	t.Helper()
	rawDir, err := json.Marshal(map[string]any{
		"components": map[string]any{
			"text": map[string]any{"config": map[string]any{"model_type": "bonsai", "max_position_embeddings": 32768}},
			"mtp":  map[string]any{"layers": 1},
		},
		"objects": []map[string]any{{"id": "tokenizer_config.json", "kind": "resource", "bytes": 256}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	buf.WriteString("NINFER\x00")
	buf.WriteByte(3)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(rawDir)))
	buf.Write(bytes.Repeat([]byte{0x11}, 16))
	buf.Write(rawDir)
	buf.Write(make([]byte, 256))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeTestDistMetadata(t *testing.T, venvDir, distName, pkgName, version, pyVer, distVer string) {
	t.Helper()
	if distVer == "" {
		distVer = version
	}
	if distVer == "" {
		distVer = "0.0.0"
	}
	dist := filepath.Join(venvDir, "lib", pyVer, "site-packages", distName+"-"+distVer+".dist-info")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := "Metadata-Version: 2.1\nName: " + pkgName + "\n"
	if version != "" {
		lines += "Version: " + version + "\n"
	}
	if err := os.WriteFile(filepath.Join(dist, "METADATA"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestNinferInspectionV2V3AndCorrupt(t *testing.T) {
	tmp := t.TempDir()
	v2 := InspectNinferFile(writeTestNinferV2(t, filepath.Join(tmp, "qwen3_5_4b.ninfer"), true, true), "")
	if v2["status"] != "available" || v2["version"] != 2 || v2["name"] != "qwen3.5-4b" ||
		v2["architecture"] != "qwen3_5" || v2["has_mtp"] != true || v2["chat_template_available"] != true {
		t.Fatalf("unexpected v2 ninfer info: %+v", v2)
	}
	v3 := InspectNinferFile(writeTestNinferV3(t, filepath.Join(tmp, "Ternary-Bonsai.ninfer")), "Ternary-Bonsai")
	if v3["status"] != "available" || v3["version"] != 3 || v3["architecture"] != "bonsai" ||
		v3["context_length"] != int64(32768) || v3["has_mtp"] != true || v3["chat_template_available"] != true {
		t.Fatalf("unexpected v3 ninfer info: %+v", v3)
	}
	badMagic := filepath.Join(tmp, "bad.ninfer")
	_ = os.WriteFile(badMagic, []byte("NOT_NINFER_HEADER"), 0o600)
	if info := InspectNinferFile(badMagic, ""); info["status"] != "unavailable" || info["reason"] != "invalid_or_unreadable_ninfer" {
		t.Fatalf("expected invalid_or_unreadable_ninfer, got %+v", info)
	}
	truncV3 := filepath.Join(tmp, "trunc.ninfer")
	_ = os.WriteFile(truncV3, append([]byte("NINFER\x00\x03"), make([]byte, 12)...), 0o600)
	if info := InspectNinferFile(truncV3, ""); info["status"] != "unavailable" {
		t.Fatalf("expected truncated v3 unavailable, got %+v", info)
	}
	badUTF8 := filepath.Join(tmp, "badutf8.ninfer")
	var ub bytes.Buffer
	ub.WriteString("NINFER\x00\x02")
	_ = binary.Write(&ub, binary.LittleEndian, uint64(4))
	ub.Write([]byte{0xff, 0xfe, 0xfd, 0xfc})
	_ = os.WriteFile(badUTF8, ub.Bytes(), 0o600)
	if info := InspectNinferFile(badUTF8, ""); info["status"] != "unavailable" {
		t.Fatalf("expected invalid UTF-8 unavailable, got %+v", info)
	}
}

func TestAssetScanModelsFormatsShardsAuxAndSymlinks(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")

	prismPath := filepath.Join(modelsRoot, "bonsai", "prism.gguf")
	writeTestGGUF(t, prismPath, map[string]any{
		"general.name": "Bonsai", "general.architecture": "qwen35",
		"general.file_type": uint32(141), "qwen35.context_length": uint32(32768),
		"tokenizer.chat_template": "{{ messages }}",
	}, 16)
	s1 := filepath.Join(modelsRoot, "split", "Qwen4-00001-of-00002.gguf")
	s2 := filepath.Join(modelsRoot, "split", "Qwen4-00002-of-00002.gguf")
	writeTestGGUF(t, s1, map[string]any{"general.name": "Qwen4-Split", "general.architecture": "llama", "split.count": uint32(2), "tokenizer.chat_template": "ok"}, 8)
	writeTestGGUF(t, s2, map[string]any{"split.count": uint32(2)}, 8)
	inc := filepath.Join(modelsRoot, "split", "Partial-00001-of-00003.gguf")
	writeTestGGUF(t, inc, map[string]any{"general.architecture": "llama"}, 8)
	auxPath := filepath.Join(modelsRoot, "polystrata-data", "mtp", "mtp-helper.gguf")
	writeTestGGUF(t, auxPath, map[string]any{"general.architecture": "llama"}, 4)
	auxInfo := mustStat(t, auxPath)
	nf2 := writeTestNinferV2(t, filepath.Join(modelsRoot, "ninfer", "qwen.ninfer"), true, true)
	nf3 := writeTestNinferV3(t, filepath.Join(modelsRoot, "ninfer", "bonsai.ninfer"))

	mlxDir := filepath.Join(modelsRoot, "dir-mlx")
	writeTestJSON(t, filepath.Join(mlxDir, "config.json"), map[string]any{"model_type": "qwen3_5", "text_config": map[string]any{"max_position_embeddings": 262144}, "quantization": map[string]any{"bits": 4, "group_size": 64}})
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
	if err != nil || execRes.ExitCode != 0 || execRes.Status != "scanned" || execRes.Completeness != "complete" {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", execRes, err)
	}
	if execRes.Details["definition"] != AssetScanDefinition || execRes.Details["model_requests_sent"] != 0 {
		t.Fatalf("unexpected details header: %+v", execRes.Details)
	}
	byPath := map[string]map[string]any{}
	for _, m := range asMapSlice(execRes.Details["models"]) {
		byPath[asString(m["path"])] = m
	}
	if _, leaked := byPath[safeResolveText(auxPath)]; leaked {
		t.Fatalf("PolyStrata auxiliary GGUF must be excluded from models[]")
	}
	if byPath[safeResolveText(prismPath)]["file_type"] != int64(141) {
		t.Fatalf("expected prism file_type 141: %+v", byPath[safeResolveText(prismPath)])
	}
	if byPath[safeResolveText(s1)]["size_bytes"] != mustStat(t, s1).Size()+mustStat(t, s2).Size() {
		t.Fatalf("split shard size mismatch: %+v", byPath[safeResolveText(s1)])
	}
	if byPath[safeResolveText(inc)]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("expected split_gguf_incomplete: %+v", byPath[safeResolveText(inc)])
	}
	if byPath[safeResolveText(nf2)]["format"] != "ninfer" || byPath[safeResolveText(nf3)]["context_length"] != int64(32768) {
		t.Fatalf("unexpected ninfer entries: %+v %+v", byPath[safeResolveText(nf2)], byPath[safeResolveText(nf3)])
	}
	if byPath[safeResolveText(mlxDir)]["quant_format"] != "mlx" || byPath[safeResolveText(mlxDir)]["available"] != true {
		t.Fatalf("unexpected mlx dir: %+v", byPath[safeResolveText(mlxDir)])
	}
	if byPath[safeResolveText(awqDir)]["quant_format"] != "hf_quant" || byPath[safeResolveText(awqDir)]["architecture"] != "Qwen3ForCausalLM" {
		t.Fatalf("unexpected awq dir: %+v", byPath[safeResolveText(awqDir)])
	}
	if byPath[safeResolveText(ptDir)]["quant_format"] != "pytorch_bin" || byPath[safeResolveText(ptDir)]["reason"] != "chat_template_unavailable" {
		t.Fatalf("unexpected pt dir: %+v", byPath[safeResolveText(ptDir)])
	}
	if byPath[safeResolveText(escDir)]["available"] != false || byPath[safeResolveText(escDir)]["reason"] != "chat_template_unavailable" {
		t.Fatalf("escaped jinja symlink must not be trusted: %+v", byPath[safeResolveText(escDir)])
	}
	roots := asMapSlice(execRes.Details["roots"])
	if len(roots) != 1 {
		t.Fatalf("expected 1 deduped root, got %d", len(roots))
	}
	totalModels := asInt64Default(execRes.Details["total_model_bytes"], 0)
	if got := asInt64Default(roots[0]["disk_usage_bytes"], 0); got != totalModels+auxInfo.Size() {
		t.Fatalf("root disk_usage_bytes=%d, want %d", got, totalModels+auxInfo.Size())
	}
}

func TestAssetScanMissingRootNonDirRootAndCancel(t *testing.T) {
	tmp := t.TempDir()
	missing := filepath.Join(tmp, "does-not-exist")
	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{missing}, EngineRoots: []string{missing}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("missing root should succeed: res=%+v err=%v", res, err)
	}
	roots := asMapSlice(res.Details["roots"])
	if len(roots) != 2 || roots[0]["disk_usage_bytes"] != int64(0) || roots[0]["disk_free_bytes"] != nil {
		t.Fatalf("unexpected missing root entries: %+v", roots)
	}
	fileRoot := filepath.Join(tmp, "not-a-dir.txt")
	_ = os.WriteFile(fileRoot, []byte("hello"), 0o600)
	ioRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{fileRoot}})
	if err != nil || ioRes == nil || ioRes.ExitCode != 4 || ioRes.Status != "error" || ioRes.ErrReason != "io_error" || !stringSliceContains(ioRes.Limitations, "io_error") {
		t.Fatalf("expected exit 4 io_error for non-dir root, got res=%+v err=%v", ioRes, err)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadable := filepath.Join(tmp, "no-read")
		_ = os.Mkdir(unreadable, 0o000)
		defer func() { _ = os.Chmod(unreadable, 0o755) }()
		permRes, permErr := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{unreadable}})
		if permErr != nil || permRes == nil || permRes.ExitCode != 4 || permRes.ErrReason != "io_error" {
			t.Fatalf("expected exit 4 io_error for unreadable depth-0 root, got res=%+v err=%v", permRes, permErr)
		}
	}
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ScanAssets(cCtx, ScanAssetsOptions{ModelsRoots: []string{tmp}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	dCtx, dCancel := context.WithDeadline(context.Background(), mustPastTime())
	defer dCancel()
	if _, err := ScanAssets(dCtx, ScanAssetsOptions{ModelsRoots: []string{tmp}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestAssetScanSharedSplitShardSymlinkAndSecondaryMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks not used on Windows test fixture")
	}
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")

	iq3Dir := filepath.Join(modelsRoot, "model-qwen4-35b-a3b-gsq-rco-iq3s")
	q2Dir := filepath.Join(modelsRoot, "model-qwen4-35b-a3b-gsq-rco-q2kxl")
	orphanDir := filepath.Join(modelsRoot, "orphan-shards")

	sharedNgram := filepath.Join(iq3Dir, "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	iq3S1 := filepath.Join(iq3Dir, "Qwen4-35B-A3B-IQ3_S-00001-of-00002.gguf")
	iq3S2 := filepath.Join(iq3Dir, "Qwen4-35B-A3B-IQ3_S-00002-of-00002.gguf")
	q2S1 := filepath.Join(q2Dir, "Qwen4-35B-A3B-Q2_K_XL-00001-of-00002.gguf")
	q2S2 := filepath.Join(q2Dir, "Qwen4-35B-A3B-Q2_K_XL-00002-of-00002.gguf")
	orphanSecondary := filepath.Join(orphanDir, "unlinked-ngram-Q8_0.gguf")

	writeTestGGUF(t, sharedNgram, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 8)
	writeTestGGUF(t, iq3S1, map[string]any{
		"general.name": "Qwen4-IQ3_S", "general.architecture": "qwen4exp",
		"split.no": uint32(0), "split.count": uint32(2), "tokenizer.chat_template": "ok",
	}, 16)
	writeTestGGUF(t, q2S1, map[string]any{
		"general.name": "Qwen4-Q2_K_XL", "general.architecture": "qwen4exp",
		"split.no": uint32(0), "split.count": uint32(2), "tokenizer.chat_template": "ok",
	}, 16)
	writeTestGGUF(t, orphanSecondary, map[string]any{"split.no": uint32(1), "split.count": uint32(2)}, 8)
	if err := os.Symlink(filepath.Base(sharedNgram), iq3S2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", filepath.Base(iq3Dir), filepath.Base(sharedNgram)), q2S2); err != nil {
		t.Fatal(err)
	}

	// Direct InspectGGUFEntries skips standalone candidates whose resolved path is already a shard target,
	// even if the shared shard lacks split.no metadata.
	plainTarget := filepath.Join(tmp, "plain", "shared-target.gguf")
	plainS1 := filepath.Join(tmp, "plain", "Demo-00001-of-00002.gguf")
	plainS2 := filepath.Join(tmp, "plain", "Demo-00002-of-00002.gguf")
	writeTestGGUF(t, plainTarget, map[string]any{"general.architecture": "llama"}, 8)
	writeTestGGUF(t, plainS1, map[string]any{"general.name": "Demo", "general.architecture": "llama", "tokenizer.chat_template": "ok"}, 8)
	if err := os.Symlink(filepath.Base(plainTarget), plainS2); err != nil {
		t.Fatal(err)
	}
	if direct := InspectGGUFEntries([]string{plainS1, plainS2, plainTarget}); len(direct) != 1 || asString(direct[0]["name"]) != "Demo" {
		t.Fatalf("expected symlink shard target to be deduped in InspectGGUFEntries, got %+v", direct)
	}

	// ScanAssets must exclude sharedNgram and orphanSecondary, report logical shard sums per model,
	// and deduplicate sharedNgram in both root disk_usage_bytes and total_model_bytes.
	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
	}
	scanned := asMapSlice(res.Details["models"])
	if len(scanned) != 2 {
		t.Fatalf("expected exactly 2 split models (no leaked secondary shards), got %d: %+v", len(scanned), scanned)
	}
	byPath := map[string]map[string]any{}
	for _, m := range scanned {
		byPath[asString(m["path"])] = m
	}
	szIQ3, szQ2, szNgram := mustStat(t, iq3S1).Size(), mustStat(t, q2S1).Size(), mustStat(t, sharedNgram).Size()
	if byPath[safeResolveText(iq3S1)]["size_bytes"] != szIQ3+szNgram || byPath[safeResolveText(iq3S1)]["available"] != true {
		t.Fatalf("unexpected iq3s entry: %+v", byPath[safeResolveText(iq3S1)])
	}
	if byPath[safeResolveText(q2S1)]["size_bytes"] != szQ2+szNgram || byPath[safeResolveText(q2S1)]["available"] != true {
		t.Fatalf("unexpected q2kxl entry: %+v", byPath[safeResolveText(q2S1)])
	}
	wantDeduped := szIQ3 + szQ2 + szNgram
	if got := asInt64Default(res.Details["total_model_bytes"], 0); got != wantDeduped {
		t.Fatalf("total_model_bytes = %d, want deduped %d", got, wantDeduped)
	}
	roots := asMapSlice(res.Details["roots"])
	if got := asInt64Default(roots[0]["disk_usage_bytes"], 0); got != wantDeduped {
		t.Fatalf("root disk_usage_bytes = %d, want deduped %d", got, wantDeduped)
	}

	// Root DiscoverModels skips both secondary shards; explicit --model reports split_gguf_incomplete.
	discovered, err := DiscoverModels(context.Background(), []string{modelsRoot}, "")
	if err != nil || len(discovered) != 2 {
		t.Fatalf("DiscoverModels root scan = %d (%+v), err=%v; want 2", len(discovered), discovered, err)
	}
	explicit, err := DiscoverModels(context.Background(), nil, orphanSecondary)
	if err != nil || len(explicit) != 1 || explicit[0]["status"] != "unavailable" || explicit[0]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("explicit DiscoverModels on secondary shard = %+v err=%v", explicit, err)
	}
}

func TestIsPolystrataAuxiliaryGGUFStrataDataMTPDirs(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/models/Strata-data/models/qwen4-35b-a3b/mtp-bf16/mtp-q8_0.gguf", true},
		{"/models/Strata-data/models/qwen4-35b-a3b/mtp-bf16/draft.gguf", true},
		{"/models/polystrata-data/mtp/mtp-helper.gguf", true},
		{"/models/Strata-data/packs/q4/weights.gguf", true},
		{"/models/mtp/mtp-draft.gguf", true},
		{"/models/mtp-q8/mtp-Qwen.gguf", false},
		{"/models/qwen4-35b-a3b-mtp-q8/mtp-Qwen4-35B-A3B-Q8_0.gguf", false},
		{"/models/Strata-data/models/qwen4-35b-a3b/Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf", false},
		{"/models/mtp-sidecar.gguf", false},
	}
	for _, tc := range cases {
		if got := IsPolystrataAuxiliaryGGUF(tc.path); got != tc.want {
			t.Errorf("IsPolystrataAuxiliaryGGUF(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}

	modelsRoot := filepath.Join(t.TempDir(), "models")
	strataAux := filepath.Join(modelsRoot, "Strata-data", "models", "qwen4-35b-a3b", "mtp-bf16", "mtp-q8_0.gguf")
	standaloneMTP := filepath.Join(modelsRoot, "qwen4-35b-a3b-mtp-q8", "mtp-Qwen4-35B-A3B-Q8_0.gguf")
	outsideMTPPrefix := filepath.Join(modelsRoot, "mtp-q8", "mtp-Qwen.gguf")
	writeTestGGUF(t, strataAux, map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, standaloneMTP, map[string]any{"general.architecture": "llama"}, 4)
	writeTestGGUF(t, outsideMTPPrefix, map[string]any{"general.architecture": "llama"}, 4)

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
	}
	scanned := asMapSlice(res.Details["models"])
	byPath := map[string]map[string]any{}
	for _, m := range scanned {
		byPath[asString(m["path"])] = m
	}
	if len(scanned) != 2 ||
		byPath[safeResolveText(standaloneMTP)]["reason"] != "auxiliary_gguf_not_standalone" ||
		byPath[safeResolveText(outsideMTPPrefix)]["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("expected standalone MTP and outside mtp-q8 visible while Strata-data mtp-bf16 hidden, got %+v", scanned)
	}
}
