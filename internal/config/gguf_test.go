package config

import (
	"os"
	"path/filepath"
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
