package platforms

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

func TestMetadataOnlyPrimarySplitGGUFDiscoveryAndManifest(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")
	dsDir := filepath.Join(modelsRoot, "deepseek-v4.1-flash")

	var wantSize int64
	shard1 := filepath.Join(dsDir, "DeepSeek-V4.1-Flash-1214-UD-IQ1_M-00001-of-00005.gguf")
	writeTestGGUF(t, shard1, map[string]any{
		"general.name":             "DeepSeek-V4.1-Flash-1214",
		"general.architecture":     "deepseek2",
		"general.file_type":        uint32(31),
		"deepseek2.context_length": uint32(163840),
		"deepseek2.block_count":    uint32(60),
		"split.no":                 uint16(0),
		"split.count":              uint16(5),
		"split.tensors.count":      int32(1043),
		"tokenizer.chat_template":  "{{ messages }}",
	}, 0)
	wantSize += mustStat(t, shard1).Size()
	for idx := 2; idx <= 5; idx++ {
		tensors := uint64(260)
		if idx == 5 {
			tensors = 263
		}
		sp := filepath.Join(dsDir, fmt.Sprintf("DeepSeek-V4.1-Flash-1214-UD-IQ1_M-%05d-of-00005.gguf", idx))
		writeTestGGUF(t, sp, map[string]any{
			"split.no":            uint16(idx - 1),
			"split.count":         uint16(5),
			"split.tensors.count": int32(1043),
		}, tensors)
		wantSize += mustStat(t, sp).Size()
	}

	// Root scan & explicit --model shard1 both discover the complete 5-shard model.
	discovered, err := DiscoverModels(context.Background(), []string{modelsRoot}, "")
	if err != nil || len(discovered) != 1 {
		t.Fatalf("DiscoverModels root = (%+v, %v), want 1 model", discovered, err)
	}
	if discovered[0]["status"] != "available" ||
		discovered[0]["size_bytes"] != wantSize ||
		discovered[0]["architecture"] != "deepseek2" ||
		discovered[0]["context_length"] != int64(163840) ||
		discovered[0]["chat_template_available"] != true {
		t.Fatalf("unexpected metadata-only primary split entry: %+v", discovered[0])
	}
	explicit, err := DiscoverModels(context.Background(), nil, shard1)
	if err != nil || len(explicit) != 1 || explicit[0]["status"] != "available" || explicit[0]["size_bytes"] != wantSize {
		t.Fatalf("DiscoverModels explicit shard1 = (%+v, %v), want available size=%d", explicit, err, wantSize)
	}

	// ScanAssets reports the complete sharded model with summed size.
	scanRes, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || scanRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", scanRes, err)
	}
	scanned := asMapSlice(scanRes.Details["models"])
	if len(scanned) != 1 || scanned[0]["available"] != true || scanned[0]["size_bytes"] != wantSize {
		t.Fatalf("ScanAssets models = %+v, want 1 available model size=%d", scanned, wantSize)
	}

	// Renamed standalone copy of a metadata-only primary shard (missing shard suffix) must be split_gguf_incomplete.
	orphanPrimary := filepath.Join(tmp, "orphan", "renamed-header-only.gguf")
	writeTestGGUF(t, orphanPrimary, map[string]any{
		"general.name":             "DeepSeek-Orphan",
		"general.architecture":     "deepseek2",
		"deepseek2.context_length": uint32(163840),
		"split.no":                 uint16(0),
		"split.count":              uint16(5),
		"split.tensors.count":      int32(1043),
		"tokenizer.chat_template":  "{{ messages }}",
	}, 0)
	orphanDiscovered, err := DiscoverModels(context.Background(), nil, orphanPrimary)
	if err != nil || len(orphanDiscovered) != 1 ||
		orphanDiscovered[0]["status"] != "unavailable" ||
		orphanDiscovered[0]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("standalone renamed primary shard = (%+v, %v), want split_gguf_incomplete", orphanDiscovered, err)
	}

	// Shard group whose filename total (2) conflicts with metadata split.count (5) must be split_gguf_incomplete.
	mismatchDir := filepath.Join(tmp, "mismatch")
	m1 := filepath.Join(mismatchDir, "Bad-00001-of-00002.gguf")
	m2 := filepath.Join(mismatchDir, "Bad-00002-of-00002.gguf")
	writeTestGGUF(t, m1, map[string]any{
		"general.architecture":     "deepseek2",
		"deepseek2.context_length": uint32(163840),
		"split.no":                 uint16(0),
		"split.count":              uint16(5),
		"split.tensors.count":      int32(1043),
		"tokenizer.chat_template":  "{{ messages }}",
	}, 0)
	writeTestGGUF(t, m2, map[string]any{"split.no": uint16(1), "split.count": uint16(5)}, 260)
	mismatchDiscovered, err := DiscoverModels(context.Background(), []string{mismatchDir}, "")
	if err != nil || len(mismatchDiscovered) != 1 ||
		mismatchDiscovered[0]["status"] != "unavailable" ||
		mismatchDiscovered[0]["reason"] != "split_gguf_incomplete" {
		t.Fatalf("mismatched split.count group = (%+v, %v), want split_gguf_incomplete", mismatchDiscovered, err)
	}
}

func TestIsPolystrataAuxiliaryGGUFSkipsStrataQwen4PrepPacks(t *testing.T) {
	auxCases := []string{
		"/models/Strata-data/packs/inferyard-gguf/qwen4-abc123456789/trunk40.gguf",
		"/models/custom-data/packs/inferyard-gguf/qwen4-abc123456789/trunk40.gguf",
	}
	for _, p := range auxCases {
		if !IsPolystrataAuxiliaryGGUF(p) {
			t.Fatalf("expected %q to be treated as auxiliary GGUF", p)
		}
	}
	if IsPolystrataAuxiliaryGGUF("/models/qwen4/Qwen4-35B-A3B.gguf") {
		t.Fatal("standalone GGUF must not be treated as auxiliary")
	}
}
