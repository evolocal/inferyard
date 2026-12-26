package clientconnect

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type stubModeFileInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (f stubModeFileInfo) Mode() os.FileMode { return f.mode }

func TestResolveClientBinaryFallbackAndVersionedDirs(t *testing.T) {
	home := t.TempDir()
	node20Bin := filepath.Join(home, ".local", "share", "mise", "installs", "node", "20.1.0", "bin")
	node24Bin := filepath.Join(home, ".local", "share", "mise", "installs", "node", "24.22.1", "bin")
	localBin := filepath.Join(home, ".local", "bin")
	for _, dir := range []string{node20Bin, node24Bin, localBin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	// Non-executable file in ~/.local/bin must be skipped in favor of real executable.
	nonExec := filepath.Join(localBin, "dima")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatalf("write non-exec: %v", err)
	}
	oldBin := filepath.Join(node20Bin, "dima")
	newBin := filepath.Join(node24Bin, "dima")
	for _, p := range []string{oldBin, newBin} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("write exec %s: %v", p, err)
		}
	}

	// Simulate POSIX executable bits explicitly so darwin lookup is tested deterministically on Windows too.
	posixModes := map[string]os.FileMode{
		nonExec: 0o644,
		oldBin:  0o755,
		newBin:  0o755,
	}
	deps := binaryLookupDeps{
		goos:        "darwin",
		lookPath:    func(string) (string, error) { return "", exec.ErrNotFound },
		userHomeDir: func() (string, error) { return home, nil },
		getenv:      func(string) string { return "" },
		stat: func(path string) (os.FileInfo, error) {
			info, err := os.Stat(path)
			if err != nil {
				return nil, err
			}
			if mode, ok := posixModes[path]; ok {
				return stubModeFileInfo{FileInfo: info, mode: mode}, nil
			}
			return info, nil
		},
		readDir: os.ReadDir,
	}

	got, err := resolveClientBinaryWithDeps("dima", deps)
	if err != nil {
		t.Fatalf("resolveClientBinaryWithDeps(dima) failed: %v", err)
	}
	if got != newBin {
		t.Fatalf("got %q, want newest versioned bin %q", got, newBin)
	}

	// Explicit LookPath hit always takes precedence over fallback dirs.
	deps.lookPath = func(string) (string, error) { return "/custom/path/dima", nil }
	got, err = resolveClientBinaryWithDeps("dima", deps)
	if err != nil || got != "/custom/path/dima" {
		t.Fatalf("explicit lookPath precedence failed: got %q err=%v", got, err)
	}
}

func TestPrependDirsToEnvPATH(t *testing.T) {
	base := []string{"HOME=/tmp/h", "PATH=/usr/bin:/bin"}
	got := prependDirsToEnvPATH(base, "darwin", "/opt/node/bin", "/opt/homebrew/bin", "/usr/bin")
	wantPATH := "PATH=/opt/node/bin:/opt/homebrew/bin:/usr/bin:/bin"
	found := ""
	for _, kv := range got {
		if strings.HasPrefix(kv, "PATH=") {
			found = kv
		}
	}
	if found != wantPATH {
		t.Fatalf("PATH = %q, want %q", found, wantPATH)
	}
}

func TestDefaultProbeVersionExitStatusHandling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script probe test")
	}

	writeScript := func(t *testing.T, name, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatalf("write script %s: %v", name, err)
		}
		return p
	}

	t.Run("exit_zero_stdout", func(t *testing.T) {
		bin := writeScript(t, "ok-stdout", "echo 'tool 1.2.3'\nexit 0\n")
		if got := defaultProbeVersion(context.Background(), bin, []string{"--version"}); got != "tool 1.2.3" {
			t.Fatalf("got %q, want %q", got, "tool 1.2.3")
		}
	})

	t.Run("exit_zero_stderr_fallback", func(t *testing.T) {
		bin := writeScript(t, "ok-stderr", "echo 'tool 2.0.0' >&2\nexit 0\n")
		if got := defaultProbeVersion(context.Background(), bin, []string{"--version"}); got != "tool 2.0.0" {
			t.Fatalf("got %q, want %q", got, "tool 2.0.0")
		}
	})

	t.Run("nonzero_exit_stderr_not_reported_as_version", func(t *testing.T) {
		bin := writeScript(t, "fail-stderr", "echo 'Error: unknown option --version' >&2\nexit 2\n")
		if got := defaultProbeVersion(context.Background(), bin, []string{"--version"}); got != "" {
			t.Fatalf("got %q on exit 2, want empty string", got)
		}
	})

	t.Run("nonzero_exit_stdout_not_reported_as_version", func(t *testing.T) {
		bin := writeScript(t, "fail-stdout", "echo 'Usage: broken [options]'\nexit 1\n")
		if got := defaultProbeVersion(context.Background(), bin, []string{"--version"}); got != "" {
			t.Fatalf("got %q on exit 1, want empty string", got)
		}
	})

	t.Run("canceled_context_returns_empty", func(t *testing.T) {
		bin := writeScript(t, "ok-cancel", "echo 'tool 1.2.3'\nexit 0\n")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if got := defaultProbeVersion(ctx, bin, []string{"--version"}); got != "" {
			t.Fatalf("got %q on canceled ctx, want empty string", got)
		}
	})
}
