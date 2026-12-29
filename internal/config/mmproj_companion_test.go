package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveModelCompanionsMMProj(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "Qwen3-VL-8B-Q4_K_M.gguf")
	mmprojPath := filepath.Join(dir, "mmproj-Qwen3-VL-8B-F16.gguf")
	if err := os.WriteFile(mainPath, []byte("main"), 0o644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	if err := os.WriteFile(mmprojPath, []byte("mmproj"), 0o644); err != nil {
		t.Fatalf("write mmproj: %v", err)
	}
	srcDoc := map[string]any{
		"definition": "remote_model_source.v3",
		"path":       "Qwen3-VL-8B-Q4_K_M.gguf",
		"companions": []map[string]any{
			{"role": "mmproj", "path": "mmproj-Qwen3-VL-8B-F16.gguf"},
		},
	}
	raw, _ := json.Marshal(srcDoc)
	if err := os.WriteFile(filepath.Join(dir, "source.json"), raw, 0o644); err != nil {
		t.Fatalf("write source.json: %v", err)
	}

	got := ResolveModelCompanions(mainPath)
	if len(got.MMProjPaths) != 1 || got.HasMissingMMProj() || len(got.PLEPaths) != 0 {
		t.Fatalf("ResolveModelCompanions(mmproj present) = %+v", got)
	}

	if err := os.Remove(mmprojPath); err != nil {
		t.Fatalf("remove mmproj: %v", err)
	}
	missing := ResolveModelCompanions(mainPath)
	if !missing.HasMissingMMProj() || len(missing.MMProjPaths) != 0 {
		t.Fatalf("ResolveModelCompanions(mmproj missing) = %+v", missing)
	}
}
