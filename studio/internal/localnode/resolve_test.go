package localnode

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDaemonBinaryPrecedenceAndLayouts(t *testing.T) {
	noPath := func(_ string) (string, error) { return "", errors.New("not found") }

	if got := resolveDaemonBinaryWith("/custom/inferyardd", "/env/inferyardd", "", "linux", noPath); got != filepath.Clean("/custom/inferyardd") {
		t.Fatalf("explicit precedence failed: got %q", got)
	}
	if got := resolveDaemonBinaryWith("", "/env/inferyardd", "", "linux", noPath); got != filepath.Clean("/env/inferyardd") {
		t.Fatalf("env precedence failed: got %q", got)
	}

	macDir := filepath.Join(t.TempDir(), "InferYard Studio.app", "Contents", "MacOS")
	if err := os.MkdirAll(macDir, 0o755); err != nil {
		t.Fatal(err)
	}
	macStudio := filepath.Join(macDir, "inferyard-studio")
	macDaemon := filepath.Join(macDir, "inferyardd")
	if err := os.WriteFile(macStudio, []byte("studio"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(macDaemon, []byte("daemon"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDaemonBinaryWith("", "", macStudio, "darwin", noPath); got != "" {
		t.Fatalf("non-executable sibling should be ignored on darwin, got %q", got)
	}
	if err := os.Chmod(macDaemon, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveDaemonBinaryWith("", "", macStudio, "darwin", noPath); got != canonicalBinaryPath(macDaemon) {
		t.Fatalf("macOS sibling resolution failed: got %q want %q", got, canonicalBinaryPath(macDaemon))
	}
	if got := resolveDaemonBinaryWith("", "", macDaemon, "darwin", noPath); got != "" {
		t.Fatalf("self-exec candidate should be rejected, got %q", got)
	}

	winDir := t.TempDir()
	winStudio := filepath.Join(winDir, "inferyard-studio.exe")
	winSibling := filepath.Join(winDir, "inferyardd.exe")
	winBinDaemon := filepath.Join(winDir, "bin", "inferyardd.exe")
	if err := os.MkdirAll(filepath.Dir(winBinDaemon), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(winStudio, []byte("studio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(winSibling, []byte("sibling"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDaemonBinaryWith("", "", winStudio, "windows", noPath); got != canonicalBinaryPath(winSibling) {
		t.Fatalf("windows sibling fallback failed: got %q want %q", got, canonicalBinaryPath(winSibling))
	}
	if err := os.WriteFile(winBinDaemon, []byte("bin-daemon"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := resolveDaemonBinaryWith("", "", winStudio, "windows", noPath); got != canonicalBinaryPath(winBinDaemon) {
		t.Fatalf("windows bin\\inferyardd.exe should take precedence over sibling: got %q want %q", got, canonicalBinaryPath(winBinDaemon))
	}

	pathDir := t.TempDir()
	pathDaemon := filepath.Join(pathDir, "inferyardd")
	if err := os.WriteFile(pathDaemon, []byte("path-daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := resolveDaemonBinaryWith("", "", filepath.Join(t.TempDir(), "inferyard-studio"), "linux", func(name string) (string, error) {
		if name != "inferyardd" {
			t.Fatalf("unexpected LookPath arg %q", name)
		}
		return pathDaemon, nil
	})
	if got != canonicalBinaryPath(pathDaemon) {
		t.Fatalf("PATH fallback failed: got %q want %q", got, canonicalBinaryPath(pathDaemon))
	}
}
