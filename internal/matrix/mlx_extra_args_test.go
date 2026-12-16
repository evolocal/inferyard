package matrix

import (
	"context"
	"os"
	"path/filepath"
	"testing"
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

	omlxRejected := map[string]any{
		"engine_family": "omlx",
		"extra_args":    []string{"--hot-cache-max-size", "8GB"},
	}
	if reason := UnsupportedTrialReason(omlxRejected); reason != "omlx_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(omlx) = %q, want omlx_extra_args_unsupported", reason)
	}
}

func TestResolveInstallationReusesParentInstallationForVenvPython(t *testing.T) {
	root := t.TempDir()
	engDir := filepath.Join(root, "mlx-lm-0.32.2")
	venvDir := filepath.Join(engDir, "venv")
	binDir := filepath.Join(venvDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644); err != nil {
		t.Fatalf("write pyvenv.cfg: %v", err)
	}
	basePy := filepath.Join(root, "base-python3")
	if err := os.WriteFile(basePy, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write base python: %v", err)
	}
	venvPy := filepath.Join(binDir, "python3")
	if err := os.Symlink(basePy, venvPy); err != nil {
		t.Fatalf("symlink python3: %v", err)
	}
	parentInst := filepath.Join(engDir, "installation.json")
	if err := os.WriteFile(parentInst, []byte(`{"family":"mlx-lm"}`), 0o644); err != nil {
		t.Fatalf("write installation.json: %v", err)
	}

	got, err := resolveInstallationForCandidate(context.Background(), map[string]any{
		"engine_path":   venvPy,
		"engine_family": "mlx-lm",
	}, filepath.Join(root, "ops"))
	if err != nil {
		t.Fatalf("resolveInstallationForCandidate err = %v", err)
	}
	if got != parentInst {
		t.Fatalf("resolveInstallationForCandidate = %q, want %q", got, parentInst)
	}
}
