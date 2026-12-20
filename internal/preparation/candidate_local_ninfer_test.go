package preparation

import (
	"path/filepath"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func TestCandidateModelKindAndConfigNinfer(t *testing.T) {
	tmp := t.TempDir()
	nfLower := writeBytes(t, filepath.Join(tmp, "model.ninfer"), []byte("nf"), 0o644)
	nfUpper := writeBytes(t, filepath.Join(tmp, "model.NINFER"), []byte("nf"), 0o644)
	nfDir := filepath.Join(tmp, "dir.ninfer")
	writeBytes(t, filepath.Join(nfDir, "config.json"), []byte("{}"), 0o644)
	unknown := writeBytes(t, filepath.Join(tmp, "model.bin"), []byte("x"), 0o644)

	for _, p := range []string{nfLower, nfUpper} {
		kind, err := candModelKind(p)
		if err != nil || kind != "ninfer" {
			t.Fatalf("candModelKind(%q) = (%q, %v), want (\"ninfer\", nil)", p, kind, err)
		}
	}
	if kind, err := candModelKind(nfDir); err != nil || kind != "directory" {
		t.Fatalf("candModelKind(dir) = (%q, %v), want (\"directory\", nil)", kind, err)
	}
	if _, err := candModelKind(unknown); err == nil {
		t.Fatal("expected candModelKind to reject unknown suffix")
	}

	outDir := filepath.Join(tmp, "cand-out")
	instMap := map[string]any{
		"schema_version":    int64(SchemaVersion),
		"definition":        "local-engine-installation.v1",
		"family":            "ninfer",
		"executable":        filepath.Join(tmp, "ninfer-serve"),
		"working_directory": tmp,
		"runtime_roots":     []any{tmp},
		"environment":       map[string]any{},
	}
	bctx := &candBatchContext{
		family:       "ninfer",
		system:       "Linux",
		results:      filepath.Join(tmp, "results"),
		port:         8080,
		environment:  map[string]any{},
		installation: instMap,
		runtime: map[string]any{
			"installation": instMap,
		},
	}
	target := candBundleTarget{
		resolvedPath: filepath.Join(tmp, "bundle.json"),
		bundle:       map[string]any{"version": "1"},
		out:          outDir,
	}
	for _, backend := range []string{"cuda", "metal", "cpu"} {
		spec := candPreparedLaunch{
			model:   nfLower,
			args:    []string{nfLower, "--max-context", "4096", "--model-id", "nf", "--host", "127.0.0.1", "--port", "8080"},
			cwd:     tmp,
			context: 4096,
			served:  "nf",
			backend: backend,
		}
		cfg, _, _, err := candBuildLocalConfig(bctx, target, spec, "NInfer Test", evidence.SHA256Bytes([]byte("tmpl")))
		if err != nil {
			t.Fatalf("candBuildLocalConfig(backend=%s) failed: %v", backend, err)
		}
		model := cfg["model"].(map[string]any)
		if model["kind"] != "ninfer" || model["packing"] != "NInfer" {
			t.Fatalf("unexpected model section: kind=%v packing=%v", model["kind"], model["packing"])
		}
		if err := config.ValidateRuntimeConfig(cfg); err != nil {
			t.Fatalf("ValidateRuntimeConfig(backend=%s) failed: %v", backend, err)
		}
	}
}
