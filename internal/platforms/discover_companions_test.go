package platforms

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestScanAssetsAndDiscoverModelsWithPLECompanion(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")
	modelDir := filepath.Join(modelsRoot, "model-fable5")
	mainPath := filepath.Join(modelDir, "Fable-Q4_K_M.gguf")
	plePath := filepath.Join(modelDir, "Qwen4-PLE-Q8_0.gguf")

	writeTestGGUF(t, mainPath, map[string]any{
		"general.name":            "Fable-5-Coding",
		"general.architecture":    "qwen4exp",
		"qwen4exp.block_count":    uint32(41),
		"qwen4exp.context_length": uint32(1048576),
		"tokenizer.chat_template": "{{ messages }}",
	}, 911)
	// PLE file has 1 tensor (< block_count 41), so IsAuxiliaryGGUF classifies it as auxiliary.
	writeTestGGUF(t, plePath, map[string]any{
		"general.architecture": "qwen4exp",
		"qwen4exp.block_count": uint32(41),
	}, 1)

	srcRaw, _ := json.Marshal(map[string]any{
		"definition": "remote_model_source.v3",
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{
			{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"},
		},
	})
	if err := os.WriteFile(filepath.Join(modelDir, "source.json"), srcRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
	}
	scanned := asMapSlice(res.Details["models"])
	if len(scanned) != 1 {
		t.Fatalf("expected 1 bundled model (PLE companion excluded from standalone list), got %d: %+v", len(scanned), scanned)
	}
	wantSize := mustStat(t, mainPath).Size() + mustStat(t, plePath).Size()
	if scanned[0]["available"] != true || scanned[0]["size_bytes"] != wantSize {
		t.Fatalf("unexpected bundled model asset: %+v (want available=true size=%d)", scanned[0], wantSize)
	}
	if got := asInt64Default(res.Details["total_model_bytes"], 0); got != wantSize {
		t.Fatalf("total_model_bytes = %d, want %d", got, wantSize)
	}

	// Deleting the declared PLE companion marks the primary model unavailable with ple_companion_missing.
	if err := os.Remove(plePath); err != nil {
		t.Fatal(err)
	}
	resMissing, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || resMissing.ExitCode != 0 {
		t.Fatalf("ScanAssets missing PLE failed: res=%+v err=%v", resMissing, err)
	}
	scannedMissing := asMapSlice(resMissing.Details["models"])
	if len(scannedMissing) != 1 || scannedMissing[0]["available"] != false || scannedMissing[0]["reason"] != "ple_companion_missing" {
		t.Fatalf("expected unavailable ple_companion_missing, got %+v", scannedMissing)
	}
}
