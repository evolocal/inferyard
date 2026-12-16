package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
)

func TestBuildLlamaPreviewTokensIncludesPLECompanion(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "Fable-Q4_K_M.gguf")
	plePath := filepath.Join(dir, "Qwen4-PLE-Q8_0.gguf")
	if err := os.WriteFile(mainPath, []byte("main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plePath, []byte("ple"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcRaw, _ := json.Marshal(map[string]any{
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"}},
	})
	if err := os.WriteFile(filepath.Join(dir, "source.json"), srcRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	resolvedPLE, _ := filepath.EvalSymlinks(plePath)
	tokens := buildLlamaPreviewTokens(previewTokenArgs{
		modelArg:   mainPath,
		servedName: "fable5",
		ctxVal:     "32768",
		host:       "127.0.0.1",
		portStr:    "48857",
		modelAsset: core.ModelAsset{Name: "Fable-Q4_K_M.gguf", Path: mainPath, Format: "gguf"},
		hasModel:   true,
	})
	joined := strings.Join(tokens, " ")
	if !strings.Contains(joined, "--ple "+resolvedPLE) {
		t.Fatalf("expected preview tokens to contain --ple %q, got %v", resolvedPLE, tokens)
	}
}
