package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadGGUFMetadataVersionsExtraKeysAndArrays(t *testing.T) {
	tmp := t.TempDir()
	for _, ver := range []uint32{2, 3} {
		p := filepath.Join(tmp, fmt.Sprintf("v%d.gguf", ver))
		_ = os.WriteFile(p, buildSyntheticGGUF(t, ver, 12, []ggufKV{
			{"general.name", 8, "Qwen4-35B-A3B"}, {"general.architecture", 8, "qwen4exp"}, {"general.file_type", 4, uint32(141)},
			{"tokenizer.ggml.pre", 8, "inkling2"},
			{"qwen4exp.context_length", 4, uint32(131072)}, {"qwen4exp.block_count", 4, uint32(40)},
			{"qwen4exp.embedding_length", 4, uint32(5120)}, {"qwen4exp.attention.head_count", 4, uint32(40)},
			{"qwen4exp.attention.head_count_kv", 9, []uint32{0, 0, 0, 8}},
			{"tokenizer.ggml.tokens", 9, []string{"<bos>", "hello"}}, {"ignored.custom", 5, int32(-42)},
			{"qwen4exp.strata_experts", 8, "Qwen4-35B-A3B-Balanced.strata"}, {"qwen4exp.strata_tier", 8, "balanced"},
		}), 0o644)
		md, err := ReadGGUFMetadata(p, "qwen4exp.strata_experts", "qwen4exp.strata_tier")
		if err != nil {
			t.Fatalf("v%d ReadGGUFMetadata: %v", ver, err)
		}
		if md["general.architecture"] != "qwen4exp" || md["tokenizer.ggml.pre"] != "inkling2" || md["qwen4exp.context_length"] != int64(131072) ||
			md["qwen4exp.embedding_length"] != int64(5120) || md["qwen4exp.strata_tier"] != "balanced" ||
			!reflect.DeepEqual(md["qwen4exp.attention.head_count_kv"], []any{int64(0), int64(0), int64(0), int64(8)}) {
			t.Fatalf("v%d unexpected metadata: %+v", ver, md)
		}
		if _, leaked := md["ignored.custom"]; leaked || !IsPrismGGUFFileType(md["general.file_type"]) {
			t.Fatalf("v%d filter/prism check failed", ver)
		}
		if _, err := ReadGGUFMetadata(p, "qwen4exp.attention.head_count_kv"); err == nil || err.Error() != "unsupported_gguf_metadata_array" {
			t.Fatalf("extra array key err = %v", err)
		}
		tc, ok := ReadGGUFTensorCount(p)
		fullTC := int64(100)
		if !ok || tc != 12 || !IsAuxiliaryGGUF(p, md, &tc) || IsAuxiliaryGGUF(p, md, &fullTC) {
			t.Fatalf("tensor count / auxiliary check failed: tc=%d ok=%v", tc, ok)
		}
	}
	huge := make([]uint32, int(ggufMaxKeptScalarArrayItems)+5)
	hugePath := filepath.Join(tmp, "huge.gguf")
	_ = os.WriteFile(hugePath, buildSyntheticGGUF(t, 3, 12, []ggufKV{
		{"general.architecture", 8, "llama"}, {"llama.attention.head_count_kv", 9, huge}, {"llama.block_count", 4, uint32(32)},
	}), 0o644)
	if md, err := ReadGGUFMetadata(hugePath); err != nil || md["llama.block_count"] != int64(32) || md["llama.attention.head_count_kv"] != nil {
		t.Fatalf("oversized scalar array failed: md=%+v err=%v", md, err)
	}
}

func TestReadGGUFMetadataSplitsAndZeroTensorValidation(t *testing.T) {
	tmp := t.TempDir()
	p1, p2 := filepath.Join(tmp, "p1.gguf"), filepath.Join(tmp, "p2.gguf")
	_ = os.WriteFile(p1, buildSyntheticGGUF(t, 3, 8, []ggufKV{{"split.no", 4, uint32(0)}, {"split.count", 4, uint32(2)}}), 0o644)
	_ = os.WriteFile(p2, buildSyntheticGGUF(t, 3, 8, []ggufKV{{"split.no", 4, uint32(1)}, {"split.count", 4, uint32(2)}}), 0o644)
	md1, err1 := ReadGGUFMetadata(p1)
	md2, err2 := ReadGGUFMetadata(p2)
	if err1 != nil || err2 != nil || IsSecondarySplitGGUFMetadata(md1) || !IsSecondarySplitGGUFMetadata(md2) || IsSecondarySplitGGUFMetadata(nil) {
		t.Fatalf("split detection failed: md1=%+v md2=%+v err=%v/%v", md1, md2, err1, err2)
	}
	validZero := filepath.Join(tmp, "zero-ok.gguf")
	_ = os.WriteFile(validZero, buildSyntheticGGUF(t, 3, 0, []ggufKV{
		{"general.architecture", 8, "deepseek2"}, {"split.no", 2, uint16(0)}, {"split.count", 2, uint16(5)}, {"split.tensors.count", 5, int32(1043)},
	}), 0o644)
	if md, err := ReadGGUFMetadata(validZero); err != nil || md["split.tensors.count"] != int64(1043) || IsSecondarySplitGGUFMetadata(md) || IsAuxiliaryGGUF(validZero, md, nil) {
		t.Fatalf("valid zero-tensor primary split failed: md=%+v err=%v", md, err)
	}
	omittedNo := filepath.Join(tmp, "zero-omit.gguf")
	_ = os.WriteFile(omittedNo, buildSyntheticGGUF(t, 3, 0, []ggufKV{{"split.count", 2, uint16(5)}, {"split.tensors.count", 5, int32(10)}}), 0o644)
	if _, err := ReadGGUFMetadata(omittedNo); err != nil {
		t.Fatalf("omitted split.no failed: %v", err)
	}
	invalid := [][]ggufKV{
		nil,
		{{"general.architecture", 8, "llama"}},
		{{"split.no", 2, uint16(0)}, {"split.count", 2, uint16(1)}, {"split.tensors.count", 5, int32(100)}},
		{{"split.no", 2, uint16(1)}, {"split.count", 2, uint16(5)}, {"split.tensors.count", 5, int32(100)}},
		{{"split.no", 2, uint16(0)}, {"split.count", 2, uint16(5)}},
		{{"split.no", 2, uint16(0)}, {"split.count", 2, uint16(5)}, {"split.tensors.count", 5, int32(0)}},
		{{"split.no", 2, uint16(0)}, {"split.count", 2, uint16(5)}, {"split.tensors.count", 5, int32(-1)}},
		{{"split.no", 2, uint16(0)}, {"split.count", 8, "5"}, {"split.tensors.count", 5, int32(10)}},
		{{"split.no", 6, float32(0)}, {"split.count", 4, uint32(2)}, {"split.tensors.count", 4, uint32(10)}},
	}
	for i, kvs := range invalid {
		p := filepath.Join(tmp, fmt.Sprintf("bad-%d.gguf", i))
		_ = os.WriteFile(p, buildSyntheticGGUF(t, 3, 0, kvs), 0o644)
		if _, err := ReadGGUFMetadata(p); err == nil || err.Error() != "invalid_gguf_header" {
			t.Fatalf("invalid[%d] err = %v, want invalid_gguf_header", i, err)
		}
	}
}

func writeSyntheticLargeGGUF(path string, numTokens, scalarArrayLen, mediumSkipLen int) error {
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(7))
	writeStr := func(s string) { _ = binary.Write(&buf, binary.LittleEndian, uint64(len(s))); buf.WriteString(s) }
	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("qwen3")
	writeStr("tokenizer.ggml.tokens")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(numTokens))
	for i := range numTokens {
		writeStr(fmt.Sprintf("tok_%06d", i))
	}
	writeStr("tokenizer.ggml.scores")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(6))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(scalarArrayLen))
	buf.Write(make([]byte, scalarArrayLen*4))
	writeStr("ignored.medium")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(strings.Repeat("x", mediumSkipLen))
	writeStr("ignored.large")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(strings.Repeat("y", ggufReadBufferSize+12345))
	writeStr("qwen3.context_length")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(131072))
	writeStr("tokenizer.chat_template")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("{{ messages }}")
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func TestReadGGUFMetadataLargeSkipsBoundsAndErrors(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "large.gguf")
	if err := writeSyntheticLargeGGUF(p, 20_000, 20_000, 48*1024); err != nil {
		t.Fatal(err)
	}
	md, tc, ok, err := ReadGGUFMetadataWithTensorCount(context.Background(), p)
	if err != nil || !ok || tc != 32 || md["qwen3.context_length"] != int64(131072) || md["tokenizer.chat_template"] != "{{ messages }}" {
		t.Fatalf("large gguf failed: md=%+v tc=%d ok=%v err=%v", md, tc, ok, err)
	}
	raw, _ := os.ReadFile(p)
	trunc := filepath.Join(tmp, "trunc.gguf")
	_ = os.WriteFile(trunc, raw[:len(raw)-20], 0o644)
	if _, err := ReadGGUFMetadata(trunc); err == nil || err.Error() != "gguf_metadata_bounds" {
		t.Fatalf("truncated err = %v", err)
	}
	var bad bytes.Buffer
	bad.WriteString("GGUF")
	_ = binary.Write(&bad, binary.LittleEndian, uint32(3))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(4))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(1))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(len("tokenizer.ggml.tokens")))
	bad.WriteString("tokenizer.ggml.tokens")
	_ = binary.Write(&bad, binary.LittleEndian, uint32(9))
	_ = binary.Write(&bad, binary.LittleEndian, uint32(8))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(1))
	_ = binary.Write(&bad, binary.LittleEndian, ggufMaxStringBytes+1)
	badPath := filepath.Join(tmp, "bad-str.gguf")
	_ = os.WriteFile(badPath, bad.Bytes(), 0o644)
	if _, _, _, err := ReadGGUFMetadataWithTensorCount(context.Background(), badPath); err == nil || err.Error() != "gguf_string_too_large" {
		t.Fatalf("oversized string err = %v", err)
	}
}

func TestGGUFHasTensor(t *testing.T) {
	tmp := t.TempDir()
	build := func(ver uint32, kvs []ggufKV, names ...string) []byte {
		var buf bytes.Buffer
		buf.Write(buildSyntheticGGUF(t, ver, uint64(len(names)), kvs))
		for _, name := range names {
			_ = binary.Write(&buf, binary.LittleEndian, uint64(len(name)))
			buf.WriteString(name)
			_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
			_ = binary.Write(&buf, binary.LittleEndian, uint64(16))
			_ = binary.Write(&buf, binary.LittleEndian, uint64(16))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
			_ = binary.Write(&buf, binary.LittleEndian, uint64(0))
		}
		return buf.Bytes()
	}
	kvs := []ggufKV{{"general.architecture", 8, "qwen4exp"}, {"tokenizer.ggml.tokens", 9, []string{"<bos>", "hi"}}}
	for _, ver := range []uint32{2, 3} {
		p := filepath.Join(tmp, fmt.Sprintf("t%d.gguf", ver))
		_ = os.WriteFile(p, build(ver, kvs, "token_embd.weight", "per_layer_token_embd.weight"), 0o644)
		if found, err := GGUFHasTensor(context.Background(), p, "per_layer_token_embd.weight"); err != nil || !found {
			t.Fatalf("v%d found=(%v,%v)", ver, found, err)
		}
		if found, err := GGUFHasTensor(context.Background(), p, "missing"); err != nil || found {
			t.Fatalf("v%d missing=(%v,%v)", ver, found, err)
		}
	}
	badMagic := filepath.Join(tmp, "bad.gguf")
	_ = os.WriteFile(badMagic, []byte("NOPE12345678901234567890"), 0o644)
	if _, err := GGUFHasTensor(context.Background(), badMagic, "a"); err == nil || err.Error() != "unsupported_gguf_header" {
		t.Fatalf("bad magic err = %v", err)
	}
	zeroBad := filepath.Join(tmp, "zbad.gguf")
	_ = os.WriteFile(zeroBad, buildSyntheticGGUF(t, 3, 0, []ggufKV{{"general.architecture", 8, "qwen4exp"}}), 0o644)
	if _, err := GGUFHasTensor(context.Background(), zeroBad, "a"); err == nil || err.Error() != "invalid_gguf_header" {
		t.Fatalf("zero bad err = %v", err)
	}
	metaSplit := filepath.Join(tmp, "msplit.gguf")
	_ = os.WriteFile(metaSplit, buildSyntheticGGUF(t, 3, 0, []ggufKV{{"split.no", 2, uint16(0)}, {"split.count", 2, uint16(2)}, {"split.tensors.count", 5, int32(911)}}), 0o644)
	if found, err := GGUFHasTensor(context.Background(), metaSplit, "a"); err != nil || found {
		t.Fatalf("meta split = (%v,%v)", found, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GGUFHasTensor(ctx, metaSplit, "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
}

func TestHasGGUFMagicAndIsGGUFPath(t *testing.T) {
	tmp := t.TempDir()
	blob := filepath.Join(tmp, "sha256-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err := os.WriteFile(blob, buildSyntheticGGUF(t, 3, 12, []ggufKV{
		{"general.architecture", 8, "qwen3"},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasGGUFMagic(blob) || !IsGGUFPath(blob) {
		t.Fatalf("expected Ollama GGUF blob without .gguf suffix to pass HasGGUFMagic and IsGGUFPath")
	}

	plain := filepath.Join(tmp, "sha256-not-gguf")
	if err := os.WriteFile(plain, []byte("plain text not gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if HasGGUFMagic(plain) || IsGGUFPath(plain) {
		t.Fatalf("expected non-GGUF extensionless file to fail GGUF check")
	}
	if !IsGGUFPath(filepath.Join(tmp, "future.gguf")) {
		t.Fatalf("expected .gguf suffix to pass IsGGUFPath even before file creation")
	}

	cfg := map[string]any{
		"definition": LocalConfigDefinition,
		"model": map[string]any{
			"kind":       "gguf",
			"local_path": blob,
		},
		"engine": map[string]any{
			"adapter":     LocalAdapter,
			"family":      "llama-cpp",
			"backend":     "metal",
			"environment": map[string]any{},
		},
		"endpoint": map[string]any{},
		"conditions": map[string]any{
			"model_loaded": true,
			"context_size": int64(4096),
		},
		"generation": map[string]any{
			"max_tokens": int64(256),
		},
	}
	if err := validateLocalConfig(cfg); err != nil {
		t.Fatalf("validateLocalConfig rejected valid Ollama GGUF blob: %v", err)
	}
	cfg["model"].(map[string]any)["local_path"] = plain
	if err := validateLocalConfig(cfg); err == nil {
		t.Fatalf("validateLocalConfig should reject non-GGUF extensionless file")
	}
}

func TestIsAuxiliaryGGUFRealWorldPatterns(t *testing.T) {
	auxPaths := []string{
		"mtp-qwen4-35b-a3b-Q8_0.gguf",
		"MTP/qwen4-helper.gguf",
		"mmproj-F16.gguf",
		"mmproj-Hy4.1-flash-Q8_0.gguf",
		"Qwen3-VL-8B-mmproj-BF16.gguf",
		"Agent-Venus-35BA3B-imatrix.gguf",
		"imatrix.gguf",
		"imatrix-qwen4.gguf",
		"eagle3-gpt-oss-120b-Q8_0.gguf",
		"llama-3-eagle3-Q8_0.gguf",
		"dspark-DeepSeek-V4.1-Flash-1214-Q8_0.gguf",
		"dflash-nvidia-nemotron-3.5-nvfp4.gguf",
		"neutrino-2-draft.gguf",
		"draft-model-Q8_0.gguf",
		"SelfForge-35B-Gen8.1-F16-LoRA.gguf",
		"lora-adapter-f16.gguf",
	}
	for _, p := range auxPaths {
		if !IsAuxiliaryGGUF(p, nil, nil) {
			t.Errorf("IsAuxiliaryGGUF(%q) = false, want true", p)
		}
	}
	for _, metaType := range []string{"projector", "adapter", "imatrix"} {
		if !IsAuxiliaryGGUF("opaque-file.gguf", map[string]any{"general.type": metaType}, nil) {
			t.Errorf("IsAuxiliaryGGUF with general.type=%q = false, want true", metaType)
		}
	}
	if !IsAuxiliaryGGUF("opaque-clip.gguf", map[string]any{"general.architecture": "clip"}, nil) {
		t.Errorf("IsAuxiliaryGGUF with general.architecture=clip = false, want true")
	}

	standalonePaths := []string{
		"Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf",
		"NemoChonk-Nano-95B-A7B-Preview-UD-IQ3_XXS.gguf",
		"Agent-Venus-35BA3B-IQ4_XS.gguf",
		"gpt-oss-120b-MXFP4-00001-of-00002.gguf",
		"MiniCPM5-2B-DSpark-Q4_K_M.gguf",
		"LFM3-1.7B-DFlash2-Q4_K_M.gguf",
		"gemma-4-31B-it-Q4_K_M.gguf",
		"Eagle-7B-Q4_K_M.gguf",
		"Lora-Assistant-8B-Q4_K_M.gguf",
		"llm-jp-4.2-8b-thinking-imatrix-Q4_K_M.gguf",
		"llm-jp-4.2-8b-thinking-imatrix-IQ2_S.gguf",
		"Model-Q4_K_M-imatrix.gguf",
		"imatrix-Model-Q5_K_M.gguf",
	}
	for _, p := range standalonePaths {
		if IsAuxiliaryGGUF(p, nil, nil) {
			t.Errorf("IsAuxiliaryGGUF(%q) = true, want false", p)
		}
	}

	adapterPath := filepath.Join(t.TempDir(), "custom.gguf")
	if err := os.WriteFile(adapterPath, buildSyntheticGGUF(t, 3, 128, []ggufKV{
		{"general.architecture", 8, "llama"},
		{"general.type", 8, "adapter"},
		{"llama.block_count", 4, uint32(32)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	md, tc, ok, err := ReadGGUFMetadataWithTensorCount(context.Background(), adapterPath)
	if err != nil || !ok {
		t.Fatalf("ReadGGUFMetadataWithTensorCount: ok=%v err=%v", ok, err)
	}
	if md["general.type"] != "adapter" {
		t.Fatalf("general.type = %v, want adapter", md["general.type"])
	}
	if !IsAuxiliaryGGUF(adapterPath, md, &tc) {
		t.Fatalf("IsAuxiliaryGGUF(adapterPath) = false, want true")
	}
}
