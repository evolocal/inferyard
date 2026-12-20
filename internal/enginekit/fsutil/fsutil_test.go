package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFSUtilHelpers(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("ok"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(file, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if !ExistsLstat(file) || !IsRegularFile(file) || !IsRegularNonSymlink(file) {
		t.Fatalf("expected regular non-symlink file checks to pass")
	}
	if !IsDir(dir) || IsDir(file) {
		t.Fatalf("unexpected IsDir result")
	}
	if !IsLinkedPath(link) || IsRegularNonSymlink(link) {
		t.Fatalf("expected symlink checks to identify symlink")
	}
	if !IsWithinRoot(file, dir) || IsWithinRoot(filepath.Dir(dir), dir) {
		t.Fatalf("unexpected IsWithinRoot result")
	}
	if got := DefaultSubdir("  ", "/fallback"); got != "/fallback" {
		t.Fatalf("DefaultSubdir fallback mismatch: %q", got)
	}
	if got := DefaultSubdir(" /custom ", "/fallback"); got != "/custom" {
		t.Fatalf("DefaultSubdir explicit mismatch: %q", got)
	}
}
