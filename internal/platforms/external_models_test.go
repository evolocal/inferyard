package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestGGUFBytes(arch string, ctxLen uint32, chatTpl string) []byte {
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	kvs := 1
	if ctxLen > 0 {
		kvs++
	}
	if chatTpl != "" {
		kvs++
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(kvs))

	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr(arch)

	if ctxLen > 0 {
		writeStr(arch + ".context_length")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, ctxLen)
	}
	if chatTpl != "" {
		writeStr("tokenizer.chat_template")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		writeStr(chatTpl)
	}
	return buf.Bytes()
}

func TestScanAssetsOllamaManifestAndGGUFBlob(t *testing.T) {
	root := t.TempDir()
	blobsDir := filepath.Join(root, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	digestA := strings.Repeat("a", 64)
	digestProj := strings.Repeat("b", 64)
	digestBad := strings.Repeat("c", 64)

	blobA := filepath.Join(blobsDir, "sha256-"+digestA)
	ggufBytes := buildTestGGUFBytes("qwen3", 32768, "{{ prompt }}")
	if err := os.WriteFile(blobA, ggufBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	blobProj := filepath.Join(blobsDir, "sha256-"+digestProj)
	projBytes := []byte("projector-payload-bytes")
	if err := os.WriteFile(blobProj, projBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	blobBad := filepath.Join(blobsDir, "sha256-"+digestBad)
	if err := os.WriteFile(blobBad, []byte("not-a-gguf-blob"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeManifest := func(rel string, layers []map[string]any) {
		p := filepath.Join(root, "manifests", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]any{"schemaVersion": 2, "layers": layers})
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Two tags sharing the same blob: specific tag qwen3:8b must win over qwen3:latest, and size counted once.
	modelLayers := []map[string]any{
		{"mediaType": ollamaModelMediaType, "digest": "sha256:" + digestA, "size": len(ggufBytes)},
		{"mediaType": ollamaProjMediaType, "digest": "sha256:" + digestProj, "size": len(projBytes)},
	}
	writeManifest("registry.ollama.ai/library/qwen3/latest", modelLayers)
	writeManifest("registry.ollama.ai/library/qwen3/8b", modelLayers)
	// Non-GGUF blob manifest must be ignored.
	writeManifest("registry.ollama.ai/library/badmodel/latest", []map[string]any{
		{"mediaType": ollamaModelMediaType, "digest": "sha256:" + digestBad, "size": 15},
	})

	execRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{root}})
	if err != nil || execRes == nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: exec=%+v err=%v", execRes, err)
	}
	scan, err := execRes.TypedResult()
	if err != nil {
		t.Fatalf("TypedResult: %v", err)
	}
	if len(scan.Models) != 1 {
		t.Fatalf("expected 1 deduplicated Ollama model, got %d: %+v", len(scan.Models), scan.Models)
	}
	m := scan.Models[0]
	if m.Name != "qwen3:8b" {
		t.Fatalf("expected readable name qwen3:8b, got %q", m.Name)
	}
	if m.Format != "gguf" || !m.Available {
		t.Fatalf("expected available gguf model, got format=%q available=%v reason=%v", m.Format, m.Available, m.Reason)
	}
	if m.Architecture == nil || *m.Architecture != "qwen3" {
		t.Fatalf("expected architecture qwen3, got %v", m.Architecture)
	}
	if m.ContextLength == nil || *m.ContextLength != 32768 {
		t.Fatalf("expected context_length 32768, got %v", m.ContextLength)
	}
	wantBytes := int64(len(ggufBytes) + len(projBytes))
	if m.SizeBytes == nil || *m.SizeBytes != wantBytes {
		t.Fatalf("expected size_bytes=%d, got %v", wantBytes, m.SizeBytes)
	}
	if scan.TotalModelBytes == nil || *scan.TotalModelBytes != wantBytes {
		t.Fatalf("expected deduplicated total_model_bytes=%d, got %v", wantBytes, scan.TotalModelBytes)
	}

	if got := CountModelsInDir(context.Background(), root); got != 1 {
		t.Fatalf("expected CountModelsInDir=1, got %d", got)
	}
}

func TestScanAssetsHFSnapshotReadableName(t *testing.T) {
	hub := t.TempDir()
	rev1 := "9e6855bc0123456789abcdef0123456789abcdef"
	snap1 := filepath.Join(hub, "models--Qwen--Qwen3-8B", "snapshots", rev1)
	if err := os.MkdirAll(snap1, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"config.json":           `{"model_type":"qwen3","max_position_embeddings":32768}`,
		"tokenizer_config.json": `{"chat_template":"{{ prompt }}"}`,
		"model.safetensors":     "weights",
	} {
		if err := os.WriteFile(filepath.Join(snap1, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	execRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{hub}})
	if err != nil || execRes == nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: %+v err=%v", execRes, err)
	}
	scan, err := execRes.TypedResult()
	if err != nil {
		t.Fatalf("TypedResult: %v", err)
	}
	if len(scan.Models) != 1 || scan.Models[0].Name != "Qwen/Qwen3-8B" {
		t.Fatalf("expected HF snapshot name Qwen/Qwen3-8B, got %+v", scan.Models)
	}

	// Add a second snapshot under the same repo -> short revision disambiguator should appear.
	rev2 := "11223344aabbccdd0123456789abcdef01234567"
	snap2 := filepath.Join(hub, "models--Qwen--Qwen3-8B", "snapshots", rev2)
	if err := os.MkdirAll(snap2, 0o755); err != nil {
		t.Fatal(err)
	}
	if name, ok := HFSnapshotDisplayName(snap1); !ok || name != "Qwen/Qwen3-8B (9e6855bc)" {
		t.Fatalf("expected disambiguated HF name, got %q (ok=%v)", name, ok)
	}
}
