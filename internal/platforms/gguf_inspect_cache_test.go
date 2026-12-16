package platforms

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeSimpleTestGGUF(t *testing.T, path, name, arch string, tensors uint64) {
	t.Helper()
	var b bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&b, binary.LittleEndian, uint64(len(s)))
		b.WriteString(s)
	}
	b.WriteString("GGUF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(3))
	_ = binary.Write(&b, binary.LittleEndian, tensors)
	_ = binary.Write(&b, binary.LittleEndian, uint64(3))
	writeStr("general.name")
	_ = binary.Write(&b, binary.LittleEndian, uint32(8))
	writeStr(name)
	writeStr("general.architecture")
	_ = binary.Write(&b, binary.LittleEndian, uint32(8))
	writeStr(arch)
	writeStr("tokenizer.chat_template")
	_ = binary.Write(&b, binary.LittleEndian, uint32(8))
	writeStr("{{ prompt }}")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatalf("write GGUF %s: %v", path, err)
	}
}

func TestGGUFInspectCacheInvalidatesOnChangeAndSourceJSON(t *testing.T) {
	dir := t.TempDir()
	modelPath := filepath.Join(dir, "sample.gguf")
	writeSimpleTestGGUF(t, modelPath, "Model-V1", "llama", 24)

	res1 := InspectGGUFFile(modelPath, "")
	if res1["status"] != "available" || res1["name"] != "Model-V1" {
		t.Fatalf("initial inspect = %+v", res1)
	}

	// Concurrent reads must share metadata without races or corruption.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := InspectGGUFFile(modelPath, "")
			if got["name"] != "Model-V1" {
				t.Errorf("concurrent inspect name = %v, want Model-V1", got["name"])
			}
		}()
	}
	wg.Wait()

	// Overwrite with different content + bumped mtime -> cache must invalidate.
	writeSimpleTestGGUF(t, modelPath, "Model-V2-Updated", "qwen3", 24)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(modelPath, future, future); err != nil {
		t.Fatal(err)
	}
	res2 := InspectGGUFFile(modelPath, "")
	if res2["name"] != "Model-V2-Updated" || res2["architecture"] != "qwen3" {
		t.Fatalf("updated inspect = %+v, want Model-V2-Updated/qwen3", res2)
	}

	// Adding sibling source.json pointing to MTP must mark file auxiliary immediately even if GGUF file stat is unchanged.
	sourceJSON := `{"path":"mtp/mtp-draft.gguf"}`
	if err := os.WriteFile(filepath.Join(dir, "source.json"), []byte(sourceJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	res3 := InspectGGUFFile(modelPath, "")
	if res3["status"] != "unavailable" || res3["reason"] != "auxiliary_gguf_not_standalone" {
		t.Fatalf("auxiliary inspect = %+v, want unavailable/auxiliary_gguf_not_standalone", res3)
	}
}
