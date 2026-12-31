package localnode

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveDaemonBinaryPrecedenceAndLayouts(t *testing.T) {
	noPath := func(_ string) (string, error) { return "", errors.New("not found") }

	overrideDir := t.TempDir()
	explicitBin := filepath.Join(overrideDir, "custom-inferyardd")
	envBin := filepath.Join(overrideDir, "env-inferyardd")
	if err := os.WriteFile(explicitBin, []byte("explicit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envBin, []byte("env"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveDaemonBinaryWith(explicitBin, envBin, "", runtime.GOOS, noPath); got != canonicalBinaryPath(explicitBin) {
		t.Fatalf("explicit precedence failed: got %q want %q", got, canonicalBinaryPath(explicitBin))
	}
	if got := resolveDaemonBinaryWith("", envBin, "", runtime.GOOS, noPath); got != canonicalBinaryPath(envBin) {
		t.Fatalf("env precedence failed: got %q want %q", got, canonicalBinaryPath(envBin))
	}
	if got := resolveDaemonBinaryWith(filepath.Join(overrideDir, "missing"), envBin, "", runtime.GOOS, noPath); got != "" {
		t.Fatalf("invalid explicit override must fail closed without falling back to env, got %q", got)
	}
	if got := resolveDaemonBinaryWith("", filepath.Join(overrideDir, "missing"), "", runtime.GOOS, func(_ string) (string, error) {
		return envBin, nil
	}); got != "" {
		t.Fatalf("invalid env override must fail closed without falling back to PATH, got %q", got)
	}

	relDir := t.TempDir()
	relBin := filepath.Join(relDir, "inferyardd")
	if err := os.WriteFile(relBin, []byte("rel"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(relDir)
	for _, tc := range []struct {
		name     string
		explicit string
		env      string
	}{
		{"explicit_dot_slash", "./inferyardd", ""},
		{"env_dot_slash", "", "./inferyardd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveDaemonBinaryWith(tc.explicit, tc.env, "", runtime.GOOS, func(_ string) (string, error) {
				t.Fatalf("relative path override must not invoke LookPath")
				return "", nil
			})
			if got != canonicalBinaryPath(relBin) {
				t.Fatalf("relative override = %q, want %q", got, canonicalBinaryPath(relBin))
			}
		})
	}

	if runtime.GOOS != "windows" {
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
		if got := resolveDaemonBinaryWith(macDaemon, "", macStudio, "darwin", noPath); got != "" {
			t.Fatalf("non-executable explicit override should be rejected, got %q", got)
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
		selfLink := filepath.Join(t.TempDir(), "inferyardd-self-link")
		if err := os.Symlink(macStudio, selfLink); err != nil {
			t.Fatal(err)
		}
		if got := resolveDaemonBinaryWith("", selfLink, macStudio, "darwin", noPath); got != "" {
			t.Fatalf("self symlink env override should be rejected, got %q", got)
		}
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
	pathDaemon := filepath.Join(pathDir, daemonBinaryName(runtime.GOOS))
	if err := os.WriteFile(pathDaemon, []byte("path-daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := resolveDaemonBinaryWith("", "", filepath.Join(t.TempDir(), "inferyard-studio"), runtime.GOOS, func(name string) (string, error) {
		if name != daemonBinaryName(runtime.GOOS) {
			t.Fatalf("unexpected LookPath arg %q", name)
		}
		return pathDaemon, nil
	})
	if got != canonicalBinaryPath(pathDaemon) {
		t.Fatalf("PATH fallback failed: got %q want %q", got, canonicalBinaryPath(pathDaemon))
	}
}
