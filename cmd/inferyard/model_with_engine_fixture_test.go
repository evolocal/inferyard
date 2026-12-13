package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func makeFakeManagedMLXVenv(t *testing.T, dir string, withVLM bool) {
	t.Helper()
	// Mirror the host venv layout that provisioning.ValidateManagedVenvTarget checks.
	pyPath := filepath.Join(dir, "venv", "bin", "python3")
	if runtime.GOOS == "windows" {
		pyPath = filepath.Join(dir, "venv", "Scripts", "python.exe")
	}
	if err := os.MkdirAll(filepath.Dir(pyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pyPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "venv", "pyvenv.cfg"), []byte("version = 3.12.7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	siteDir := filepath.Join(dir, "venv", "lib", "python3.12", "site-packages")
	lmMeta := filepath.Join(siteDir, "mlx_lm-0.32.2.dist-info", "METADATA")
	if err := os.MkdirAll(filepath.Dir(lmMeta), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lmMeta, []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if withVLM {
		vlmMeta := filepath.Join(siteDir, "mlx_vlm-0.8.4.dist-info", "METADATA")
		if err := os.MkdirAll(filepath.Dir(vlmMeta), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vlmMeta, []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inst := map[string]any{
		"family": "mlx-lm", "executable": pyPath, "working_directory": dir,
		"runtime_roots": []string{filepath.Join(dir, "venv")},
	}
	raw, _ := json.Marshal(inst)
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}
