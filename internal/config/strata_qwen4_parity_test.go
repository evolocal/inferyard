package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func buildQwen4MinimalPack(t *testing.T, root string) (ggufPath, densePath, packDir, plePath string) {
	t.Helper()
	packDir = filepath.Join(root, "pack")
	if err := os.MkdirAll(packDir, 0o755); err != nil {
		t.Fatal(err)
	}
	densePath = filepath.Join(root, "dense.gguf")
	plePath = filepath.Join(root, "ple.gguf")
	for _, p := range []string{densePath, plePath} {
		if err := os.WriteFile(p, []byte("weights"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ggufPath = filepath.Join(root, "trunk40.gguf")
	raw := buildSyntheticGGUF(t, 3, 8, []ggufKV{
		{key: "general.name", kind: 8, val: "Qwen4-35B-A3B"},
		{key: "general.architecture", kind: 8, val: "qwen4exp"},
	})
	if err := os.WriteFile(ggufPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return ggufPath, densePath, packDir, plePath
}

func TestOrderedBasesResolvesRelativeCwd(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "strata-work")
	termDir := filepath.Join(workDir, "terminal")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantTerm, _ := safeResolveStrict(termDir)
	got := OrderedBases(map[string]any{"cwd": "terminal"}, []string{workDir}, false)
	if len(got) == 0 {
		t.Fatal("OrderedBases returned empty slice")
	}
	resolvedFirst, _ := safeResolveStrict(got[0])
	if resolvedFirst != wantTerm && !slices.ContainsFunc(got, func(b string) bool {
		r, _ := safeResolveStrict(b)
		return r == wantTerm
	}) {
		t.Fatalf("OrderedBases failed to resolve relative cwd against bases: got=%v want=%s", got, wantTerm)
	}
}

func TestValidateQwen4AssetsParityForRelativeCwdAndOptionalFields(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "strata-root")
	termDir := filepath.Join(workDir, "terminal")
	modelDir := filepath.Join(termDir, "models", "qwen4")
	ggufPath, densePath, packDir, plePath := buildQwen4MinimalPack(t, modelDir)

	relPayload := map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"cwd":        "terminal",
		"args": []any{
			"--native", filepath.Join("models", "qwen4", "trunk40.gguf"),
			"--native-dense-gguf", filepath.Join("models", "qwen4", "dense.gguf"),
			"--pack", filepath.Join("models", "qwen4", "pack"),
			"--ple-gguf", filepath.Join("models", "qwen4", "ple.gguf"),
			"--max-context", "8192",
		},
	}
	asset, _, _, _, err := InspectStrataPayload(relPayload, []string{workDir}, true)
	if err != nil || asset == "" {
		t.Fatalf("InspectStrataPayload with relative cwd failed: asset=%q err=%v", asset, err)
	}

	basePayload := func(extra map[string]any) map[string]any {
		p := map[string]any{
			"arch":       "qwen4exp_q4_lite",
			"model_name": "qwen4-35b-a3b-balanced",
			"cwd":        workDir,
			"args": []any{
				"--native", ggufPath,
				"--native-dense-gguf", densePath,
				"--pack", packDir,
				"--ple-gguf", plePath,
				"--max-context", "8192",
			},
		}
		for k, v := range extra {
			p[k] = v
		}
		return p
	}

	for name, extra := range map[string]map[string]any{
		"empty_mtp_and_loop":    {"qwen4_mtp": "", "qwen4_loop": ""},
		"disabled_mtp_and_loop": {"qwen4_mtp": false, "qwen4_loop": false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateQwen4Assets(basePayload(extra), ggufPath, []string{workDir}); err != nil {
				t.Fatalf("ValidateQwen4Assets(%s) unexpectedly failed: %v", name, err)
			}
		})
	}

	mtpDenseDir := filepath.Join(tmp, "mtp-dense-dir")
	if err := os.MkdirAll(mtpDenseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mtpDenseDir, "dense.bin"), []byte("mtp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateQwen4Assets(basePayload(map[string]any{"qwen4_mtp": mtpDenseDir}), ggufPath, []string{workDir}); err != nil {
		t.Fatalf("ValidateQwen4Assets(mtp dir with dense.bin) failed: %v", err)
	}

	mtpSiblingParent := filepath.Join(tmp, "mtp-sibling")
	mtpSiblingRT := filepath.Join(mtpSiblingParent, "rt")
	if err := os.MkdirAll(mtpSiblingRT, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mtpSiblingParent, "mtp-q4_0.gguf"), []byte("mtp-q4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateQwen4Assets(basePayload(map[string]any{"qwen4_mtp": mtpSiblingRT}), ggufPath, []string{workDir}); err != nil {
		t.Fatalf("ValidateQwen4Assets(mtp dir with sibling mtp-q4_0.gguf) failed: %v", err)
	}

	if err := ValidateQwen4Assets(basePayload(map[string]any{"qwen4_mtp": filepath.Join(tmp, "nonexistent.gguf")}), ggufPath, []string{workDir}); err == nil {
		t.Fatal("ValidateQwen4Assets must still reject non-empty missing qwen4_mtp path")
	}
}
