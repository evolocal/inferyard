package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadGGUFMetadataV2AndV3AndExtraKeys(t *testing.T) {
	tmp := t.TempDir()
	for _, ver := range []uint32{2, 3} {
		data := buildSyntheticGGUF(t, ver, 12, []ggufKV{
			{key: "general.name", kind: 8, val: "Qwen4-35B-A3B"},
			{key: "general.architecture", kind: 8, val: "qwen4exp"},
			{key: "general.file_type", kind: 4, val: uint32(141)},
			{key: "qwen4exp.context_length", kind: 4, val: uint32(131072)},
			{key: "qwen4exp.block_count", kind: 4, val: uint32(40)},
			{key: "tokenizer.ggml.tokens", kind: 9, val: []string{"<bos>", "hello", "world"}},
			{key: "ignored.custom_scalar", kind: 5, val: int32(-42)},
			{key: "qwen4exp.strata_experts", kind: 8, val: "Qwen4-35B-A3B-Balanced.strata"},
			{key: "qwen4exp.strata_tier", kind: 8, val: "balanced"},
		})
		p := filepath.Join(tmp, "model.gguf")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		md, err := ReadGGUFMetadata(p, "qwen4exp.strata_experts", "qwen4exp.strata_tier")
		if err != nil {
			t.Fatalf("v%d ReadGGUFMetadata: %v", ver, err)
		}
		if md["general.architecture"] != "qwen4exp" {
			t.Fatalf("arch = %v, want qwen4exp", md["general.architecture"])
		}
		if md["qwen4exp.context_length"] != int64(131072) {
			t.Fatalf("context_length = %#v, want 131072", md["qwen4exp.context_length"])
		}
		if md["qwen4exp.block_count"] != int64(40) {
			t.Fatalf("block_count = %#v, want 40", md["qwen4exp.block_count"])
		}
		if md["qwen4exp.strata_experts"] != "Qwen4-35B-A3B-Balanced.strata" {
			t.Fatalf("strata_experts = %v", md["qwen4exp.strata_experts"])
		}
		if md["qwen4exp.strata_tier"] != "balanced" {
			t.Fatalf("strata_tier = %v", md["qwen4exp.strata_tier"])
		}
		if _, exists := md["ignored.custom_scalar"]; exists {
			t.Fatalf("unexpected non-kept key present")
		}
		if !IsPrismGGUFFileType(md["general.file_type"]) {
			t.Fatal("expected file_type 141 to be Prism GGUF file type")
		}
		tc, ok := ReadGGUFTensorCount(p)
		if !ok || tc != 12 {
			t.Fatalf("ReadGGUFTensorCount = (%d, %v), want (12, true)", tc, ok)
		}
		// 12 tensors < 40 blocks -> auxiliary GGUF
		if !IsAuxiliaryGGUF(p, md, &tc) {
			t.Fatal("expected 12 < 40 blocks to be classified as auxiliary GGUF")
		}
		fullTC := int64(100)
		if IsAuxiliaryGGUF(p, md, &fullTC) {
			t.Fatal("expected 100 >= 40 blocks NOT to be auxiliary GGUF")
		}
	}
}

func TestReadGGUFMetadataSplitNoAndSecondaryDetection(t *testing.T) {
	tmp := t.TempDir()
	primaryData := buildSyntheticGGUF(t, 3, 8, []ggufKV{
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
		{key: "split.no", kind: 4, val: uint32(0)},
		{key: "split.count", kind: 4, val: uint32(2)},
	})
	secondaryData := buildSyntheticGGUF(t, 3, 8, []ggufKV{
		{key: "split.no", kind: 4, val: uint32(1)},
		{key: "split.count", kind: 4, val: uint32(2)},
	})
	p1 := filepath.Join(tmp, "primary.gguf")
	p2 := filepath.Join(tmp, "secondary.gguf")
	if err := os.WriteFile(p1, primaryData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, secondaryData, 0o644); err != nil {
		t.Fatal(err)
	}
	md1, err := ReadGGUFMetadata(p1)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata primary: %v", err)
	}
	if md1["split.no"] != int64(0) || md1["split.count"] != int64(2) || IsSecondarySplitGGUFMetadata(md1) {
		t.Fatalf("unexpected primary split metadata: %+v", md1)
	}
	md2, err := ReadGGUFMetadata(p2)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata secondary: %v", err)
	}
	if md2["split.no"] != int64(1) || md2["split.count"] != int64(2) || !IsSecondarySplitGGUFMetadata(md2) {
		t.Fatalf("expected secondary split metadata: %+v", md2)
	}
	if IsSecondarySplitGGUFMetadata(nil) || IsSecondarySplitGGUFMetadata(map[string]any{"split.no": int64(1), "split.count": int64(1)}) {
		t.Fatal("expected false for nil or split.count <= 1")
	}
}

func TestReadGGUFMetadataZeroTensorPrimarySplitValidation(t *testing.T) {
	tmp := t.TempDir()

	// Valid metadata-only primary shard (llama-gguf-split --no-tensor-first-split).
	validPrimary := buildSyntheticGGUF(t, 3, 0, []ggufKV{
		{key: "general.name", kind: 8, val: "DeepSeek-V4.1-Flash-1214"},
		{key: "general.architecture", kind: 8, val: "deepseek2"},
		{key: "general.file_type", kind: 4, val: uint32(31)},
		{key: "deepseek2.context_length", kind: 4, val: uint32(163840)},
		{key: "deepseek2.block_count", kind: 4, val: uint32(60)},
		{key: "split.no", kind: 2, val: uint16(0)},
		{key: "split.count", kind: 2, val: uint16(5)},
		{key: "split.tensors.count", kind: 5, val: int32(1043)},
		{key: "tokenizer.chat_template", kind: 8, val: "{{ messages }}"},
	})
	validPath := filepath.Join(tmp, "DeepSeek-00001-of-00005.gguf")
	if err := os.WriteFile(validPath, validPrimary, 0o644); err != nil {
		t.Fatal(err)
	}
	md, err := ReadGGUFMetadata(validPath)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata metadata-only primary shard: %v", err)
	}
	if md["general.architecture"] != "deepseek2" ||
		md["deepseek2.context_length"] != int64(163840) ||
		md["split.no"] != int64(0) ||
		md["split.count"] != int64(5) ||
		md["split.tensors.count"] != int64(1043) ||
		md["tokenizer.chat_template"] != "{{ messages }}" {
		t.Fatalf("unexpected metadata for metadata-only primary shard: %+v", md)
	}
	if IsSecondarySplitGGUFMetadata(md) {
		t.Fatalf("metadata-only primary shard must not be secondary: %+v", md)
	}
	if IsAuxiliaryGGUF(validPath, md, nil) {
		t.Fatalf("metadata-only primary shard must not be auxiliary: %+v", md)
	}

	// Omitted split.no defaults to primary shard (0) when split.count > 1 and split.tensors.count > 0.
	omittedNoPath := filepath.Join(tmp, "omitted-no.gguf")
	omittedNo := buildSyntheticGGUF(t, 3, 0, []ggufKV{
		{key: "general.architecture", kind: 8, val: "deepseek2"},
		{key: "split.count", kind: 2, val: uint16(5)},
		{key: "split.tensors.count", kind: 5, val: int32(1043)},
	})
	if err := os.WriteFile(omittedNoPath, omittedNo, 0o644); err != nil {
		t.Fatal(err)
	}
	if mdOmit, err := ReadGGUFMetadata(omittedNoPath); err != nil || mdOmit["split.tensors.count"] != int64(1043) {
		t.Fatalf("omitted split.no metadata-only shard = (%+v, %v), want valid metadata", mdOmit, err)
	}

	invalidCases := []struct {
		name string
		kvs  []ggufKV
	}{
		{
			name: "empty header no kvs",
			kvs:  nil,
		},
		{
			name: "standalone single file without split metadata",
			kvs: []ggufKV{
				{key: "general.architecture", kind: 8, val: "llama"},
			},
		},
		{
			name: "split.count equals 1",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(0)},
				{key: "split.count", kind: 2, val: uint16(1)},
				{key: "split.tensors.count", kind: 5, val: int32(100)},
			},
		},
		{
			name: "secondary shard with zero tensors",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(1)},
				{key: "split.count", kind: 2, val: uint16(5)},
				{key: "split.tensors.count", kind: 5, val: int32(1043)},
			},
		},
		{
			name: "missing split.tensors.count",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(0)},
				{key: "split.count", kind: 2, val: uint16(5)},
			},
		},
		{
			name: "zero split.tensors.count",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(0)},
				{key: "split.count", kind: 2, val: uint16(5)},
				{key: "split.tensors.count", kind: 5, val: int32(0)},
			},
		},
		{
			name: "negative split.tensors.count",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(0)},
				{key: "split.count", kind: 2, val: uint16(5)},
				{key: "split.tensors.count", kind: 5, val: int32(-1)},
			},
		},
		{
			name: "non-int split.count",
			kvs: []ggufKV{
				{key: "split.no", kind: 2, val: uint16(0)},
				{key: "split.count", kind: 8, val: "5"},
				{key: "split.tensors.count", kind: 5, val: int32(1043)},
			},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(tmp, strings.ReplaceAll(tc.name, " ", "_")+".gguf")
			if err := os.WriteFile(p, buildSyntheticGGUF(t, 3, 0, tc.kvs), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadGGUFMetadata(p); err == nil || err.Error() != "invalid_gguf_header" {
				t.Fatalf("ReadGGUFMetadata(%s) err = %v, want invalid_gguf_header", tc.name, err)
			}
		})
	}
}

func writeSyntheticLargeGGUF(path string, numTokens int, scalarArrayLen int, mediumSkipLen int) error {
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(7))

	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}

	// 1. general.architecture (kept)
	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("qwen3")

	// 2. tokenizer.ggml.tokens (large string array spanning many 64 KiB buffers)
	writeStr("tokenizer.ggml.tokens")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(numTokens))
	for i := 0; i < numTokens; i++ {
		tok := fmt.Sprintf("tok_%06d", i)
		writeStr(tok)
	}

	// 3. tokenizer.ggml.scores (large float32 scalar array > 64 KiB -> SeekStart + Reset path)
	writeStr("tokenizer.ggml.scores")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(6))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(scalarArrayLen))
	buf.Write(make([]byte, scalarArrayLen*4))

	// 4. ignored.medium_blob (skipped string <= 64 KiB crossing buffer refill boundary)
	writeStr("ignored.medium_blob")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(strings.Repeat("x", mediumSkipLen))

	// 5. ignored.large_blob (skipped string > 64 KiB -> SeekStart + Reset path)
	writeStr("ignored.large_blob")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(strings.Repeat("y", ggufReadBufferSize+12345))

	// 6. qwen3.context_length (kept after all skips)
	writeStr("qwen3.context_length")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(131072))

	// 7. tokenizer.chat_template (kept string after all skips)
	writeStr("tokenizer.chat_template")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("{% for m in messages %}{{ m.content }}{% endfor %}")

	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func TestReadGGUFMetadataBufferedLargeSkipsAndBounds(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "large-vocab.gguf")
	if err := writeSyntheticLargeGGUF(p, 50_000, 40_000, 48*1024); err != nil {
		t.Fatalf("writeSyntheticLargeGGUF: %v", err)
	}
	md, err := ReadGGUFMetadata(p)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata large: %v", err)
	}
	if md["general.architecture"] != "qwen3" {
		t.Fatalf("architecture = %v, want qwen3", md["general.architecture"])
	}
	if md["qwen3.context_length"] != int64(131072) {
		t.Fatalf("context_length = %#v, want 131072", md["qwen3.context_length"])
	}
	if md["tokenizer.chat_template"] != "{% for m in messages %}{{ m.content }}{% endfor %}" {
		t.Fatalf("chat_template mismatch: %q", md["tokenizer.chat_template"])
	}
	for _, skipped := range []string{"tokenizer.ggml.tokens", "tokenizer.ggml.scores", "ignored.medium_blob", "ignored.large_blob"} {
		if _, exists := md[skipped]; exists {
			t.Fatalf("skipped key %q unexpectedly present", skipped)
		}
	}

	// Truncated file triggers gguf_metadata_bounds.
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	truncPath := filepath.Join(tmp, "truncated.gguf")
	if err := os.WriteFile(truncPath, raw[:len(raw)-20], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGGUFMetadata(truncPath); err == nil || err.Error() != "gguf_metadata_bounds" {
		t.Fatalf("truncated ReadGGUFMetadata err = %v, want gguf_metadata_bounds", err)
	}
}

func TestReadGGUFMetadataWithTensorCountAndFastSkipErrors(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "large-with-tensors.gguf")
	if err := writeSyntheticLargeGGUF(p, 20_000, 10_000, 8*1024); err != nil {
		t.Fatalf("writeSyntheticLargeGGUF: %v", err)
	}
	md, tc, ok, err := ReadGGUFMetadataWithTensorCount(context.Background(), p)
	if err != nil {
		t.Fatalf("ReadGGUFMetadataWithTensorCount failed: %v", err)
	}
	if !ok || tc != 32 {
		t.Fatalf("tensor count = (%d, %v), want (32, true)", tc, ok)
	}
	if md["general.architecture"] != "qwen3" || md["qwen3.context_length"] != int64(131072) {
		t.Fatalf("unexpected metadata: %+v", md)
	}

	// Oversized string length inside string array must return gguf_string_too_large.
	var bad bytes.Buffer
	bad.WriteString("GGUF")
	_ = binary.Write(&bad, binary.LittleEndian, uint32(3))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(4))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(1))
	k := "tokenizer.ggml.tokens"
	_ = binary.Write(&bad, binary.LittleEndian, uint64(len(k)))
	bad.WriteString(k)
	_ = binary.Write(&bad, binary.LittleEndian, uint32(9))
	_ = binary.Write(&bad, binary.LittleEndian, uint32(8))
	_ = binary.Write(&bad, binary.LittleEndian, uint64(1))
	_ = binary.Write(&bad, binary.LittleEndian, ggufMaxStringBytes+1)
	badPath := filepath.Join(tmp, "bad-str-len.gguf")
	if err := os.WriteFile(badPath, bad.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ReadGGUFMetadataWithTensorCount(context.Background(), badPath); err == nil || err.Error() != "gguf_string_too_large" {
		t.Fatalf("oversized string array err = %v, want gguf_string_too_large", err)
	}
}

func BenchmarkReadGGUFMetadataLargeVocab(b *testing.B) {
	p := filepath.Join(b.TempDir(), "bench-150k.gguf")
	if err := writeSyntheticLargeGGUF(p, 150_000, 150_000, 32*1024); err != nil {
		b.Fatalf("writeSyntheticLargeGGUF: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		md, err := ReadGGUFMetadata(p)
		if err != nil || md["qwen3.context_length"] != int64(131072) {
			b.Fatalf("ReadGGUFMetadata failed: md=%v err=%v", md, err)
		}
	}
}
