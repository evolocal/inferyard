package engines

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, p string, content []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, content, mode); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func testVenvPython(system, venvDir string) string {
	if system == "Windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python")
}

func makeTestVenv(t *testing.T, venvDir string, family string) string {
	t.Helper()
	writeTestFile(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\nversion = 3.12.0\n"), 0o644)
	py := writeTestFile(t, filepath.Join(venvDir, "bin", "python"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	site := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	switch family {
	case "mlx-lm":
		writeTestFile(t, filepath.Join(site, "mlx_lm", "__init__.py"), []byte(""), 0o644)
	case "vllm":
		writeTestFile(t, filepath.Join(site, "vllm", "entrypoints", "openai", "api_server.py"), []byte(""), 0o644)
	case "omlx":
		writeTestFile(t, filepath.Join(site, "omlx", "cli.py"), []byte(""), 0o644)
	}
	return py
}

func makeTestStrataLayout(t *testing.T, root string) (string, string) {
	t.Helper()
	term := filepath.Join(root, "terminal", "0.1.74")
	writeTestFile(t, filepath.Join(term, "serve", "server.py"), []byte("# server\n"), 0o644)
	writeTestFile(t, filepath.Join(term, "setup.py"), []byte("# setup\n"), 0o644)
	sys, _ := currentPlatform()
	py := writeTestFile(t, testVenvPython(sys, filepath.Join(root, ".venv")), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeTestFile(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	marker := "0.1.74-macos-arm64-metal"
	binName := "strata"
	if sys == "Linux" {
		marker = "0.1.74-linux-x86_64-cuda"
	} else if sys == "Windows" {
		marker = "0.1.74-windows-x86_64-cuda"
		binName = "strata.exe"
	}
	eng := writeTestFile(
		t,
		filepath.Join(root, "components", "shapes", "q4_lite", "engine", marker, binName),
		[]byte("#!/bin/sh\n"),
		0o755,
	)
	if err := os.MkdirAll(filepath.Join(root, "Strata-data"), 0o755); err != nil {
		t.Fatalf("mkdir Strata-data: %v", err)
	}
	return py, eng
}

func makeTestPolystrataLayout(t *testing.T, root string) string {
	t.Helper()
	writeTestFile(t, filepath.Join(root, "serve", "server.py"), []byte("# server\n"), 0o644)
	writeTestFile(t, filepath.Join(root, "setup.py"), []byte("# setup\n"), 0o644)
	sys, _ := currentPlatform()
	py := writeTestFile(t, testVenvPython(sys, filepath.Join(root, ".venv")), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeTestFile(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	binName := "strata-poly"
	if sys == "Windows" {
		binName = "strata-poly.exe"
	}
	writeTestFile(t, filepath.Join(root, "engine-poly", binName), []byte("#!/bin/sh\n"), 0o755)
	writeTestFile(t, filepath.Join(root, "engine-poly", "BUILD.json"), []byte(`{"version":"v0.9.1","backend":"metal"}`), 0o644)
	writeTestFile(t, filepath.Join(root, "data", "strata-qwen.json"), []byte(`{}`), 0o644)
	return py
}

func makeTestWindowsRuntimeReceipt(t *testing.T, rtRoot string, env legacyEnv) (*validatedProfile, string, string, string, func() map[string]any) {
	t.Helper()
	cpuProf, cpuDigest, err := loadProfile(Release+"-win-cpu-x64", env)
	if err != nil {
		t.Fatalf("loadProfile CPU failed: %v", err)
	}
	_, manifestRel, _, expectedFiles, err := outputFiles(cpuProf.members)
	if err != nil {
		t.Fatalf("outputFiles: %v", err)
	}
	for rel, member := range expectedFiles {
		dst := filepath.Join(rtRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		f, err := os.Create(dst)
		if err != nil {
			t.Fatalf("create %s: %v", dst, err)
		}
		if err := f.Truncate(member.bytes); err != nil {
			_ = f.Close()
			t.Fatalf("truncate %s: %v", dst, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close %s: %v", dst, err)
		}
	}
	manifestPath := filepath.Join(rtRoot, filepath.FromSlash(manifestRel))
	writeTestFile(t, manifestPath, mustMarshal(t, cpuProf.libraries), 0o644)

	validReceiptDoc := func() map[string]any {
		doc := map[string]any{
			"kind": "community_runtime_receipt.v1", "schema_version": 3,
			"profile_sha256": cpuDigest, "model_requests_sent": 0, "ready_to_run": false,
			"engine_sha256": cpuProf.libraries["llama-server.exe"],
			"version":       map[string]any{"argv": []string{"--version"}, "returncode": 0, "stdout": "version: 10743 (adfffbe41)\n", "stderr": ""},
		}
		for _, k := range profileCopyKeys {
			doc[k] = cpuProf.raw[k]
		}
		return doc
	}
	receiptPath := writeTestFile(t, filepath.Join(rtRoot, "runtime-receipt.json"), mustMarshal(t, validReceiptDoc()), 0o644)
	return cpuProf, cpuDigest, manifestPath, receiptPath, validReceiptDoc
}
