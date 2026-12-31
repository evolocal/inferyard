//go:build darwin || linux

package localnode

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnixSocketDirRejectsGroupWorldWritableAndSymlink(t *testing.T) {
	stateDir := testStateDir(t)

	openDir := filepath.Join(testStateDir(t), "public-sock-dir")
	if err := os.MkdirAll(openDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(openDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if d, err := Start(Config{StateDir: stateDir, SocketPath: filepath.Join(openDir, "node.sock")}); !errors.Is(err, ErrUnsafeSocketDir) {
		if d != nil {
			_ = d.Close()
		}
		t.Fatalf("expected ErrUnsafeSocketDir for 0755 socket dir, got %v", err)
	}

	realDir := filepath.Join(testStateDir(t), "real-dir")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(testStateDir(t), "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if d, err := Start(Config{StateDir: stateDir, SocketPath: filepath.Join(linkDir, "node.sock")}); !errors.Is(err, ErrUnsafeSocketDir) {
		if d != nil {
			_ = d.Close()
		}
		t.Fatalf("expected ErrUnsafeSocketDir for symlinked socket dir, got %v", err)
	}

	d, err := Start(Config{StateDir: stateDir, Version: "1.0.0"})
	if err != nil {
		t.Fatalf("Start in private dir failed: %v", err)
	}
	defer func() { _ = d.Close() }()

	for _, check := range []struct {
		path string
		want os.FileMode
	}{
		{stateDir, 0o700},
		{filepath.Join(stateDir, DefaultLockName), 0o600},
		{filepath.Join(stateDir, DefaultDBName), 0o600},
		{d.SocketPath(), 0o600},
	} {
		info, sErr := os.Lstat(check.path)
		if sErr != nil {
			t.Fatalf("Lstat(%s): %v", check.path, sErr)
		}
		if got := info.Mode().Perm(); got != check.want {
			t.Fatalf("%s mode = %04o, want %04o", check.path, got, check.want)
		}
	}
}
