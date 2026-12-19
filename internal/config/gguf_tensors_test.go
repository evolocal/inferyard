package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type syntheticTensorInfo struct {
	name   string
	dims   []uint64
	typ    uint32
	offset uint64
}

func buildSyntheticGGUFWithTensors(t *testing.T, version uint32, kvs []ggufKV, tensors []syntheticTensorInfo) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.Write(buildSyntheticGGUF(t, version, uint64(len(tensors)), kvs))
	for _, ti := range tensors {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(ti.name)))
		buf.WriteString(ti.name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(ti.dims)))
		for _, d := range ti.dims {
			_ = binary.Write(&buf, binary.LittleEndian, d)
		}
		_ = binary.Write(&buf, binary.LittleEndian, ti.typ)
		_ = binary.Write(&buf, binary.LittleEndian, ti.offset)
	}
	return buf.Bytes()
}

func TestGGUFHasTensorFoundAndMissing(t *testing.T) {
	tmp := t.TempDir()
	tensors := []syntheticTensorInfo{
		{name: "token_embd.weight", dims: []uint64{4096, 151936}, typ: 1, offset: 0},
		{name: "blk.0.attn_q.weight", dims: []uint64{4096, 4096, 2}, typ: 12, offset: 1024},
		{name: "per_layer_token_embd.weight", dims: []uint64{256, 40, 151936}, typ: 8, offset: 4096},
		{name: "output_norm.weight", dims: []uint64{4096}, typ: 0, offset: 8192},
	}
	kvs := []ggufKV{
		{key: "general.name", kind: 8, val: "Qwen4-35B-A3B"},
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
		{key: "qwen4exp.block_count", kind: 4, val: uint32(41)},
		{key: "tokenizer.ggml.tokens", kind: 9, val: []string{"<bos>", "hello", "world"}},
	}

	for _, ver := range []uint32{2, 3} {
		p := filepath.Join(tmp, "model.gguf")
		if err := os.WriteFile(p, buildSyntheticGGUFWithTensors(t, ver, kvs, tensors), 0o644); err != nil {
			t.Fatal(err)
		}

		for _, want := range []string{"token_embd.weight", "per_layer_token_embd.weight", "output_norm.weight"} {
			found, err := GGUFHasTensor(context.Background(), p, want)
			if err != nil || !found {
				t.Fatalf("v%d GGUFHasTensor(%q) = (%v, %v), want (true, nil)", ver, want, found, err)
			}
		}

		found, err := GGUFHasTensor(context.Background(), p, "nonexistent.weight")
		if err != nil || found {
			t.Fatalf("v%d GGUFHasTensor(missing) = (%v, %v), want (false, nil)", ver, found, err)
		}
	}
}

func TestGGUFHasTensorInvalidAndCanceled(t *testing.T) {
	tmp := t.TempDir()

	// Missing file.
	if found, err := GGUFHasTensor(context.Background(), filepath.Join(tmp, "missing.gguf"), "a"); err == nil || found {
		t.Fatalf("missing file = (%v, %v), want error", found, err)
	}

	// Invalid magic.
	badMagic := filepath.Join(tmp, "bad-magic.gguf")
	if err := os.WriteFile(badMagic, []byte("NOPE12345678901234567890"), 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := GGUFHasTensor(context.Background(), badMagic, "a"); err == nil || err.Error() != "unsupported_gguf_header" || found {
		t.Fatalf("bad magic = (%v, %v), want unsupported_gguf_header", found, err)
	}

	// Unsupported GGUF version.
	badVer := filepath.Join(tmp, "bad-ver.gguf")
	if err := os.WriteFile(badVer, buildSyntheticGGUF(t, 1, 1, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := GGUFHasTensor(context.Background(), badVer, "a"); err == nil || err.Error() != "unsupported_gguf_header" || found {
		t.Fatalf("bad version = (%v, %v), want unsupported_gguf_header", found, err)
	}

	// Truncated tensor table.
	trunc := filepath.Join(tmp, "truncated.gguf")
	full := buildSyntheticGGUFWithTensors(t, 3, []ggufKV{
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
	}, []syntheticTensorInfo{
		{name: "blk.0.attn_q.weight", dims: []uint64{4096, 4096}, typ: 12, offset: 0},
	})
	if err := os.WriteFile(trunc, full[:len(full)-10], 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := GGUFHasTensor(context.Background(), trunc, "other"); err == nil || found {
		t.Fatalf("truncated tensor table = (%v, %v), want error", found, err)
	}

	// Invalid 0-tensor standalone GGUF vs valid metadata-only primary split GGUF.
	zeroBad := filepath.Join(tmp, "zero-bad.gguf")
	if err := os.WriteFile(zeroBad, buildSyntheticGGUF(t, 3, 0, []ggufKV{
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := GGUFHasTensor(context.Background(), zeroBad, "a"); err == nil || err.Error() != "invalid_gguf_header" || found {
		t.Fatalf("invalid 0-tensor file = (%v, %v), want invalid_gguf_header", found, err)
	}

	metaSplit := filepath.Join(tmp, "meta-split.gguf")
	if err := os.WriteFile(metaSplit, buildSyntheticGGUF(t, 3, 0, []ggufKV{
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
		{key: "split.no", kind: 2, val: uint16(0)},
		{key: "split.count", kind: 2, val: uint16(2)},
		{key: "split.tensors.count", kind: 5, val: int32(911)},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	if found, err := GGUFHasTensor(context.Background(), metaSplit, "per_layer_token_embd.weight"); err != nil || found {
		t.Fatalf("metadata-only split = (%v, %v), want (false, nil)", found, err)
	}

	// Context cancellation.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if found, err := GGUFHasTensor(ctx, metaSplit, "a"); !errors.Is(err, context.Canceled) || found {
		t.Fatalf("canceled ctx = (%v, %v), want context.Canceled", found, err)
	}
}
