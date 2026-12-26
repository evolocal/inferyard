package provisioning

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFinalizeNInferBundlePropagatesWriteFileError(t *testing.T) {
	setupStaged := func(t *testing.T) (string, string) {
		t.Helper()
		stagedOut := filepath.Join(t.TempDir(), "staged")
		cudaDir := filepath.Join(stagedOut, "runtime", "cuda")
		if err := os.MkdirAll(cudaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cudaDir, "libcudart.so.12"), []byte("ELF-FAKE-CUDA-LIB"), 0o644); err != nil {
			t.Fatal(err)
		}
		return stagedOut, filepath.Join(filepath.Dir(stagedOut), "final")
	}

	t.Run("missing_engine_dir", func(t *testing.T) {
		stagedOut, finalOut := setupStaged(t)
		stagedEngine := filepath.Join(stagedOut, "missing-bin", "ninfer-server")
		root, err := os.OpenRoot(stagedOut)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		err = finalizeNInferBundle(root, stagedOut, stagedEngine, finalOut)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected ENOENT from os.WriteFile, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(stagedOut, "installation.json")); !os.IsNotExist(statErr) {
			t.Fatalf("installation.json should not be written after copy error (statErr=%v)", statErr)
		}
	})

	t.Run("readonly_engine_dir", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0555 write-denial requires non-root unix")
		}
		stagedOut, finalOut := setupStaged(t)
		binDir := filepath.Join(stagedOut, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stagedEngine := filepath.Join(binDir, "ninfer-server")
		if err := os.WriteFile(stagedEngine, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(binDir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(binDir, 0o755)

		root, err := os.OpenRoot(stagedOut)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		if err := finalizeNInferBundle(root, stagedOut, stagedEngine, finalOut); err == nil {
			t.Fatal("expected permission error from os.WriteFile on read-only binDir, got nil")
		}
		if _, statErr := os.Stat(filepath.Join(binDir, "libcudart.so.12")); !os.IsNotExist(statErr) {
			t.Fatalf("expected dst library not copied on error, statErr=%v", statErr)
		}
	})

	t.Run("copies_cuda_lib_and_writes_installation", func(t *testing.T) {
		stagedOut, finalOut := setupStaged(t)
		binDir := filepath.Join(stagedOut, "bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stagedEngine := filepath.Join(binDir, "ninfer-server")
		if err := os.WriteFile(stagedEngine, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(stagedOut)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()

		if err := finalizeNInferBundle(root, stagedOut, stagedEngine, finalOut); err != nil {
			t.Fatalf("finalizeNInferBundle: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(binDir, "libcudart.so.12"))
		if err != nil || string(got) != "ELF-FAKE-CUDA-LIB" {
			t.Fatalf("copied lib=%q err=%v", string(got), err)
		}
		instRaw, err := os.ReadFile(filepath.Join(stagedOut, "installation.json"))
		if err != nil || !strings.Contains(string(instRaw), filepath.Base(finalOut)) {
			t.Fatalf("unexpected installation.json: raw=%q err=%v", string(instRaw), err)
		}
	})
}
