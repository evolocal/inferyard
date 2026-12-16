package matrix

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/evidence"
)

func TestUnsupportedTrialReasonFormalMLXExtraArgs(t *testing.T) {
	allowed := map[string]any{
		"engine_family": "mlx-lm",
		"extra_args":    []string{"--kv-bits", "4", "--prefill-step-size", "2048"},
	}
	if reason := UnsupportedTrialReason(allowed); reason != "" {
		t.Fatalf("UnsupportedTrialReason(valid mlx-lm) = %q, want empty", reason)
	}

	rejected := map[string]any{
		"engine_family": "mlx-lm",
		"extra_args":    []string{"--draft-model", "/tmp/draft"},
	}
	if reason := UnsupportedTrialReason(rejected); reason != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(invalid mlx-lm) = %q, want mlx_lm_extra_args_unsupported", reason)
	}

	conflict := map[string]any{
		"engine_family": "mlx-lm",
		"extra_args":    []string{"--kv-bits", "4", "--max-kv-size", "4096"},
	}
	if reason := UnsupportedTrialReason(conflict); reason != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(conflicting mlx-lm) = %q, want mlx_lm_extra_args_unsupported", reason)
	}

	omlxRejected := map[string]any{
		"engine_family": "omlx",
		"extra_args":    []string{"--hot-cache-max-size", "8GB"},
	}
	if reason := UnsupportedTrialReason(omlxRejected); reason != "omlx_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(omlx) = %q, want omlx_extra_args_unsupported", reason)
	}
}

func makeTestVenv(t *testing.T, venvDir, basePy string) string {
	t.Helper()
	binDir := filepath.Join(venvDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644); err != nil {
		t.Fatalf("write pyvenv.cfg: %v", err)
	}
	venvPy := filepath.Join(binDir, "python3")
	if err := os.Symlink(basePy, venvPy); err != nil {
		t.Fatalf("symlink python3: %v", err)
	}
	return venvPy
}

func TestResolveInstallationReusesParentInstallationOnlyWhenMatchingVenv(t *testing.T) {
	root := t.TempDir()
	engDir := filepath.Join(root, "mlx-lm")
	basePy := filepath.Join(root, "base-python3")
	if err := os.WriteFile(basePy, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write base python: %v", err)
	}
	venvPy := makeTestVenv(t, filepath.Join(engDir, "venv"), basePy)
	venvNextPy := makeTestVenv(t, filepath.Join(engDir, "venv-next"), basePy)

	parentInst := filepath.Join(engDir, "installation.json")
	rawInst, err := json.Marshal(map[string]any{
		"family":     "mlx-lm",
		"executable": venvPy,
	})
	if err != nil {
		t.Fatalf("marshal parent installation: %v", err)
	}
	if err := os.WriteFile(parentInst, rawInst, 0o644); err != nil {
		t.Fatalf("write installation.json: %v", err)
	}

	// Matching family and venv executable reuses parent installation.json.
	got, err := resolveInstallationForCandidate(context.Background(), map[string]any{
		"engine_path":   venvPy,
		"engine_family": "mlx-lm",
	}, filepath.Join(root, "ops-match"))
	if err != nil {
		t.Fatalf("resolveInstallationForCandidate(matching) err = %v", err)
	}
	if got != parentInst {
		t.Fatalf("resolveInstallationForCandidate(matching) = %q, want %q", got, parentInst)
	}

	// Explicit sibling venv (venv-next) must NOT reuse parent installation pointing to venv.
	gotNext, err := resolveInstallationForCandidate(context.Background(), map[string]any{
		"engine_path":   venvNextPy,
		"engine_family": "mlx-lm",
	}, filepath.Join(root, "ops-next"))
	if err != nil {
		t.Fatalf("resolveInstallationForCandidate(venv-next) err = %v", err)
	}
	if gotNext == parentInst {
		t.Fatalf("resolveInstallationForCandidate(venv-next) wrongly reused parent %q", parentInst)
	}
	doc, err := evidence.ReadJSONObject(gotNext)
	if err != nil {
		t.Fatalf("read generated installation: %v", err)
	}
	if canonicalPreserveLeaf(asString(doc["executable"])) != canonicalPreserveLeaf(venvNextPy) {
		t.Fatalf("generated installation executable = %q, want %q", doc["executable"], venvNextPy)
	}

	// Mismatched family must NOT reuse parent installation either.
	if parentInstallationMatchesVenv(parentInst, "vllm", venvPy) {
		t.Fatalf("parentInstallationMatchesVenv accepted mismatched family")
	}
}
