package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveModelCompanionsPresentMissingAndShardDedupe(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "Fable-Q4_K_M.gguf")
	plePath := filepath.Join(dir, "Qwen4-35B-A3B-PLE-Q8_0.gguf")
	if err := os.WriteFile(mainPath, []byte("main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plePath, []byte("ple"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcDoc := map[string]any{
		"definition": "remote_model_source.v3",
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{
			{"role": "ple", "path": "Qwen4-35B-A3B-PLE-Q8_0.gguf"},
		},
	}
	raw, _ := json.Marshal(srcDoc)
	if err := os.WriteFile(filepath.Join(dir, "source.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	got := ResolveModelCompanions(mainPath)
	if len(got.PLEPaths) != 1 || got.HasMissingPLE() {
		t.Fatalf("expected 1 PLE path, got %+v", got)
	}

	// Unrelated GGUF in same dir must not inherit Fable's companions.
	otherPath := filepath.Join(dir, "Other-Model.gguf")
	if err := os.WriteFile(otherPath, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if other := ResolveModelCompanions(otherPath); len(other.Declared) != 0 || len(other.PLEPaths) != 0 {
		t.Fatalf("unrelated model inherited companions: %+v", other)
	}

	// Removing PLE marks missing.
	if err := os.Remove(plePath); err != nil {
		t.Fatal(err)
	}
	missing := ResolveModelCompanions(mainPath)
	if !missing.HasMissingPLE() || len(missing.PLEPaths) != 0 {
		t.Fatalf("expected missing PLE after deletion, got %+v", missing)
	}

	// Sharded companion (-00002-of-00002.gguf) is tracked in PresentPaths but NOT emitted as --ple.
	shardDir := t.TempDir()
	s1 := filepath.Join(shardDir, "Demo-00001-of-00002.gguf")
	s2 := filepath.Join(shardDir, "Demo-00002-of-00002.gguf")
	_ = os.WriteFile(s1, []byte("s1"), 0o644)
	_ = os.WriteFile(s2, []byte("s2"), 0o644)
	shardSrc, _ := json.Marshal(map[string]any{
		"path":       "Demo-00001-of-00002.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "Demo-00002-of-00002.gguf"}},
	})
	_ = os.WriteFile(filepath.Join(shardDir, "source.json"), shardSrc, 0o644)
	sharded := ResolveModelCompanions(s1)
	if len(sharded.PresentPaths) != 1 || len(sharded.PLEPaths) != 0 || sharded.HasMissingPLE() {
		t.Fatalf("sharded companion should not duplicate --ple: %+v", sharded)
	}

	// Path traversal in source.json must be rejected as missing, never resolved.
	travDir := t.TempDir()
	tm := filepath.Join(travDir, "Model.gguf")
	_ = os.WriteFile(tm, []byte("m"), 0o644)
	travSrc, _ := json.Marshal(map[string]any{
		"path":       "Model.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "../escape.gguf"}},
	})
	_ = os.WriteFile(filepath.Join(travDir, "source.json"), travSrc, 0o644)
	trav := ResolveModelCompanions(tm)
	if !trav.HasMissingPLE() || len(trav.PLEPaths) != 0 || len(trav.PresentPaths) != 0 {
		t.Fatalf("expected path traversal companion rejected, got %+v", trav)
	}

	// Symlinked companion PLE file to an external drive/shared folder must still resolve.
	if runtime.GOOS != "windows" {
		sharedDir := t.TempDir()
		sharedPLE := filepath.Join(sharedDir, "Shared-PLE.gguf")
		_ = os.WriteFile(sharedPLE, []byte("shared-ple"), 0o644)
		if err := os.Symlink(sharedPLE, plePath); err != nil {
			t.Fatal(err)
		}
		symGot := ResolveModelCompanions(mainPath)
		if symGot.HasMissingPLE() || len(symGot.PLEPaths) != 1 {
			t.Fatalf("expected symlinked PLE companion to resolve, got %+v", symGot)
		}
	}
}
