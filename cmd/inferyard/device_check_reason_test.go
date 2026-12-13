package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/platforms"
)

func writeMinimalSplitGGUF(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(2))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	writeStr("general.architecture")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	writeStr("llama")
	writeStr("split.count")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceCheckSplitGGUFIncompleteReasonLabel(t *testing.T) {
	if got := dcReason("split_gguf_incomplete"); got != "分片 GGUF 文件不完整" {
		t.Fatalf("dcReason(split_gguf_incomplete) = %q, want %q", got, "分片 GGUF 文件不完整")
	}

	modelsDir := t.TempDir()
	writeMinimalSplitGGUF(t, filepath.Join(modelsDir, "partial-00001-of-00002.gguf"))
	execRes, err := platforms.InspectDevice(context.Background(), platforms.InspectDeviceOptions{
		ModelsRoots: []string{modelsDir},
	})
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}
	rec := dcMap(execRes.Details["recommendation"])
	if got := dcS(rec, "reason", ""); got != "split_gguf_incomplete" {
		t.Fatalf("recommendation.reason = %q, want split_gguf_incomplete (details=%+v)", got, execRes.Details)
	}
	human := formatDeviceHuman(commandResult{
		Command:      "device-check",
		Status:       execRes.Status,
		Completeness: execRes.Completeness,
		Limitations:  execRes.Limitations,
		Details:      execRes.Details,
	})
	if !strings.Contains(human, "分片 GGUF 文件不完整") {
		t.Fatalf("expected human output to display 分片 GGUF 文件不完整, got:\n%s", human)
	}
}
