package config

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var (
	benchGGUFSinkMeta map[string]any
	benchGGUFSinkTC   int64
)

func appendBenchGGUFString(buf *bytes.Buffer, s string) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
	buf.Write(lenBuf[:])
	buf.WriteString(s)
}

func appendBenchGGUFStringBytes(buf *bytes.Buffer, b []byte) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(b)))
	buf.Write(lenBuf[:])
	buf.Write(b)
}

func writeBenchLargeVocabGGUF(tb testing.TB, path string, vocabCount, mergeCount int) (string, int64) {
	tb.Helper()
	const (
		wantTensors  int64 = 420
		wantTemplate       = "{% for m in messages %}<|im_start|>{{ m.role }}\n{{ m.content }}<|im_end|>\n{% endfor %}"
	)
	var buf bytes.Buffer
	buf.Grow((vocabCount+mergeCount)*24 + 4096)
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(wantTensors))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(12))

	writeKVStr := func(k, v string) {
		appendBenchGGUFString(&buf, k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		appendBenchGGUFString(&buf, v)
	}
	writeKVU32 := func(k string, v uint32) {
		appendBenchGGUFString(&buf, k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}

	writeKVStr("general.name", "Qwen3-Bench-32B")
	writeKVStr("general.architecture", "qwen3")
	writeKVU32("general.file_type", 15)
	writeKVU32("qwen3.block_count", 64)
	writeKVU32("qwen3.embedding_length", 5120)
	writeKVU32("qwen3.attention.head_count", 40)
	writeKVU32("qwen3.attention.head_count_kv", 8)
	writeKVStr("tokenizer.ggml.pre", "qwen2")

	var scratch [32]byte
	appendBenchGGUFString(&buf, "tokenizer.ggml.tokens")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(vocabCount))
	for i := range vocabCount {
		b := append(scratch[:0], "tok_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		appendBenchGGUFStringBytes(&buf, b)
	}

	appendBenchGGUFString(&buf, "tokenizer.ggml.merges")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(mergeCount))
	for i := range mergeCount {
		b := append(scratch[:0], "a_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		b = append(b, " b_"...)
		b = strconv.AppendInt(b, int64(i), 10)
		appendBenchGGUFStringBytes(&buf, b)
	}

	writeKVU32("qwen3.context_length", 131072)
	writeKVStr("tokenizer.chat_template", wantTemplate)

	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		tb.Fatalf("write bench gguf: %v", err)
	}
	return wantTemplate, wantTensors
}

func BenchmarkReadGGUFMetadataLargeVocab(b *testing.B) {
	p := filepath.Join(b.TempDir(), "large-vocab.gguf")
	wantTpl, wantTC := writeBenchLargeVocabGGUF(b, p, 120_000, 120_000)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		md, tc, hasTC, err := ReadGGUFMetadataWithTensorCount(ctx, p)
		if err != nil {
			b.Fatalf("ReadGGUFMetadataWithTensorCount: %v", err)
		}
		if !hasTC || tc != wantTC {
			b.Fatalf("tensor count = (%d, %v), want (%d, true)", tc, hasTC, wantTC)
		}
		if md["general.architecture"] != "qwen3" ||
			md["general.name"] != "Qwen3-Bench-32B" ||
			md["qwen3.context_length"] != int64(131072) ||
			md["tokenizer.chat_template"] != wantTpl {
			b.Fatalf("unexpected metadata: %+v", md)
		}
		benchGGUFSinkMeta = md
		benchGGUFSinkTC = tc
	}
}

func TestSkipStringArrayBoundariesAndErrors(t *testing.T) {
	tmp := t.TempDir()

	buildWithTokens := func(tokens []string, trailingKV bool) []byte {
		var buf bytes.Buffer
		kvCount := uint64(2)
		if trailingKV {
			kvCount = 4
		}
		buf.WriteString("GGUF")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(16))
		_ = binary.Write(&buf, binary.LittleEndian, kvCount)

		appendBenchGGUFString(&buf, "general.architecture")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		appendBenchGGUFString(&buf, "qwen3")

		appendBenchGGUFString(&buf, "tokenizer.ggml.tokens")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tokens)))
		for _, tok := range tokens {
			appendBenchGGUFString(&buf, tok)
		}
		if trailingKV {
			appendBenchGGUFString(&buf, "qwen3.context_length")
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(65536))

			appendBenchGGUFString(&buf, "tokenizer.chat_template")
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			appendBenchGGUFString(&buf, "{{ messages }}")
		}
		return buf.Bytes()
	}

	for pad := range 16 {
		tokens := make([]string, 0, 8000)
		tokens = append(tokens, strings.Repeat("p", pad), "")
		for i := range 7500 {
			if i == 3500 {
				tokens = append(tokens, strings.Repeat("L", ggufReadBufferSize+4096))
				continue
			}
			if i%97 == 0 {
				tokens = append(tokens, "")
				continue
			}
			tokens = append(tokens, "tok_"+strconv.Itoa(i)+strings.Repeat("x", i%13))
		}
		p := filepath.Join(tmp, "boundary-"+strconv.Itoa(pad)+".gguf")
		if err := os.WriteFile(p, buildWithTokens(tokens, true), 0o644); err != nil {
			t.Fatal(err)
		}
		md, tc, ok, err := ReadGGUFMetadataWithTensorCount(context.Background(), p)
		if err != nil || !ok || tc != 16 || md["qwen3.context_length"] != int64(65536) || md["tokenizer.chat_template"] != "{{ messages }}" {
			t.Fatalf("pad=%d failed: md=%+v tc=%d ok=%v err=%v", pad, md, tc, ok, err)
		}
	}

	emptyPath := filepath.Join(tmp, "empty-arr.gguf")
	if err := os.WriteFile(emptyPath, buildWithTokens(nil, true), 0o644); err != nil {
		t.Fatal(err)
	}
	if md, err := ReadGGUFMetadata(emptyPath); err != nil || md["qwen3.context_length"] != int64(65536) {
		t.Fatalf("empty string array failed: md=%+v err=%v", md, err)
	}

	var oversized bytes.Buffer
	oversized.WriteString("GGUF")
	_ = binary.Write(&oversized, binary.LittleEndian, uint32(3))
	_ = binary.Write(&oversized, binary.LittleEndian, uint64(4))
	_ = binary.Write(&oversized, binary.LittleEndian, uint64(1))
	appendBenchGGUFString(&oversized, "tokenizer.ggml.tokens")
	_ = binary.Write(&oversized, binary.LittleEndian, uint32(9))
	_ = binary.Write(&oversized, binary.LittleEndian, uint32(8))
	_ = binary.Write(&oversized, binary.LittleEndian, uint64(300))
	for i := range 299 {
		appendBenchGGUFString(&oversized, "t"+strconv.Itoa(i))
	}
	_ = binary.Write(&oversized, binary.LittleEndian, ggufMaxStringBytes+1)
	overPath := filepath.Join(tmp, "mid-oversized.gguf")
	if err := os.WriteFile(overPath, oversized.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGGUFMetadata(overPath); err == nil || err.Error() != "gguf_string_too_large" {
		t.Fatalf("mid-array oversized string err = %v, want gguf_string_too_large", err)
	}

	rawValid := buildWithTokens([]string{"alpha", "beta", "gamma", strings.Repeat("z", 128)}, false)
	truncPayload := filepath.Join(tmp, "trunc-payload.gguf")
	if err := os.WriteFile(truncPayload, rawValid[:len(rawValid)-10], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGGUFMetadata(truncPayload); err == nil || err.Error() != "gguf_metadata_bounds" {
		t.Fatalf("trunc payload err = %v, want gguf_metadata_bounds", err)
	}

	var truncLen bytes.Buffer
	truncLen.WriteString("GGUF")
	_ = binary.Write(&truncLen, binary.LittleEndian, uint32(3))
	_ = binary.Write(&truncLen, binary.LittleEndian, uint64(4))
	_ = binary.Write(&truncLen, binary.LittleEndian, uint64(1))
	appendBenchGGUFString(&truncLen, "tokenizer.ggml.tokens")
	_ = binary.Write(&truncLen, binary.LittleEndian, uint32(9))
	_ = binary.Write(&truncLen, binary.LittleEndian, uint32(8))
	_ = binary.Write(&truncLen, binary.LittleEndian, uint64(3))
	appendBenchGGUFString(&truncLen, "first")
	truncLen.Write([]byte{1, 2, 3})
	truncLenPath := filepath.Join(tmp, "trunc-len.gguf")
	if err := os.WriteFile(truncLenPath, truncLen.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGGUFMetadata(truncLenPath); err == nil || err.Error() != "gguf_metadata_bounds" {
		t.Fatalf("trunc length err = %v, want gguf_metadata_bounds", err)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadGGUFMetadataContext(cancelCtx, emptyPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
}
