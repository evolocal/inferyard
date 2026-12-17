package config

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type ggufRawKV struct {
	key      string
	kind     uint32
	itemKind uint32
	val      any
}

func buildRawTestGGUF(t *testing.T, kvs []ggufRawKV) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		writeStr(kv.key)
		_ = binary.Write(&buf, binary.LittleEndian, kv.kind)
		switch kv.kind {
		case 4:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint32))
		case 8:
			writeStr(kv.val.(string))
		case 9:
			_ = binary.Write(&buf, binary.LittleEndian, kv.itemKind)
			switch arr := kv.val.(type) {
			case []uint32:
				_ = binary.Write(&buf, binary.LittleEndian, uint64(len(arr)))
				for _, x := range arr {
					_ = binary.Write(&buf, binary.LittleEndian, x)
				}
			default:
				t.Fatalf("unsupported test array %T", kv.val)
			}
		default:
			t.Fatalf("unsupported test kind %d", kv.kind)
		}
	}
	return buf.Bytes()
}

func TestReadGGUFMetadataKeepsAttentionAndEmbeddingKeys(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "gqa.gguf")
	raw := buildRawTestGGUF(t, []ggufRawKV{
		{key: "general.architecture", kind: 8, val: "qwen3"},
		{key: "qwen3.block_count", kind: 4, val: uint32(64)},
		{key: "qwen3.embedding_length", kind: 4, val: uint32(5120)},
		{key: "qwen3.attention.head_count", kind: 4, val: uint32(40)},
		{key: "qwen3.attention.head_count_kv", kind: 4, val: uint32(8)},
		{key: "qwen3.attention.key_length", kind: 4, val: uint32(128)},
		{key: "qwen3.attention.value_length", kind: 4, val: uint32(128)},
		{key: "qwen3.unkept_field", kind: 4, val: uint32(999)},
	})
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	md, err := ReadGGUFMetadata(p)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata: %v", err)
	}
	want := map[string]int64{
		"qwen3.block_count":             64,
		"qwen3.embedding_length":        5120,
		"qwen3.attention.head_count":    40,
		"qwen3.attention.head_count_kv": 8,
		"qwen3.attention.key_length":    128,
		"qwen3.attention.value_length":  128,
	}
	for k, w := range want {
		if md[k] != w {
			t.Fatalf("md[%q] = %#v, want %d", k, md[k], w)
		}
	}
	if _, leaked := md["qwen3.unkept_field"]; leaked {
		t.Fatalf("unexpected unkept key present: %+v", md)
	}
}

func TestReadGGUFMetadataKeepsScalarArrayAndGuardsLimits(t *testing.T) {
	tmp := t.TempDir()

	// Heterogeneous per-layer head_count_kv array must be preserved as []any of int64.
	hybridPath := filepath.Join(tmp, "hybrid.gguf")
	raw := buildRawTestGGUF(t, []ggufRawKV{
		{key: "general.architecture", kind: 8, val: "qwen35"},
		{key: "qwen35.block_count", kind: 4, val: uint32(4)},
		{key: "qwen35.attention.head_count_kv", kind: 9, itemKind: 4, val: []uint32{0, 0, 0, 8}},
		{key: "qwen35.attention.key_length", kind: 9, itemKind: 4, val: []uint32{0, 0, 0, 128}},
	})
	if err := os.WriteFile(hybridPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	md, err := ReadGGUFMetadata(hybridPath)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata hybrid: %v", err)
	}
	wantKV := []any{int64(0), int64(0), int64(0), int64(8)}
	if !reflect.DeepEqual(md["qwen35.attention.head_count_kv"], wantKV) {
		t.Fatalf("head_count_kv = %#v, want %#v", md["qwen35.attention.head_count_kv"], wantKV)
	}
	wantKL := []any{int64(0), int64(0), int64(0), int64(128)}
	if !reflect.DeepEqual(md["qwen35.attention.key_length"], wantKL) {
		t.Fatalf("key_length = %#v, want %#v", md["qwen35.attention.key_length"], wantKL)
	}

	// Extra keys explicitly requesting an array key must still reject with unsupported_gguf_metadata_array.
	if _, err := ReadGGUFMetadata(hybridPath, "qwen35.attention.head_count_kv"); err == nil || err.Error() != "unsupported_gguf_metadata_array" {
		t.Fatalf("extra array key err = %v, want unsupported_gguf_metadata_array", err)
	}

	// Oversized kept scalar array (> ggufMaxKeptScalarArrayItems) must skip safely without error.
	huge := make([]uint32, int(ggufMaxKeptScalarArrayItems)+5)
	for i := range huge {
		huge[i] = 8
	}
	hugePath := filepath.Join(tmp, "huge-array.gguf")
	hugeRaw := buildRawTestGGUF(t, []ggufRawKV{
		{key: "general.architecture", kind: 8, val: "llama"},
		{key: "llama.attention.head_count_kv", kind: 9, itemKind: 4, val: huge},
		{key: "llama.block_count", kind: 4, val: uint32(32)},
	})
	if err := os.WriteFile(hugePath, hugeRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	mdHuge, err := ReadGGUFMetadata(hugePath)
	if err != nil {
		t.Fatalf("ReadGGUFMetadata oversized array: %v", err)
	}
	if _, exists := mdHuge["llama.attention.head_count_kv"]; exists {
		t.Fatalf("oversized scalar array should be skipped, not stored")
	}
	if mdHuge["llama.block_count"] != int64(32) {
		t.Fatalf("block_count after skipped array = %#v, want 32", mdHuge["llama.block_count"])
	}
}
