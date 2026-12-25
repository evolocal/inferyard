package clientconnect

import (
	"os"
	"os/exec"
	"path/filepath"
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
