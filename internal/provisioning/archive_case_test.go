package provisioning

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPathCollisionSetCaseSensitiveMode(t *testing.T) {
	// Case-sensitive mode allows terminfo-style case-distinct entries while still rejecting
	// exact duplicates and file/dir collisions.
	cs := pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}, caseSensitive: true}
	for _, p := range []string{"python/share/terminfo/a/ansi", "python/share/terminfo/A/ANSI", "python/share/terminfo/2/2621a", "python/share/terminfo/2/2621A"} {
		if err := cs.record(p, false); err != nil {
			t.Fatalf("expected case-sensitive record(%q) to succeed, got %v", p, err)
		}
	}
	if err := cs.record("python/share/terminfo/a/ansi", false); err == nil {
		t.Fatal("expected exact duplicate file to fail in case-sensitive mode")
	}
	if err := cs.record("python/share/terminfo/a", false); err == nil {
		t.Fatal("expected dir/file collision to fail in case-sensitive mode")
	}

	// Default (case-folded) mode still rejects case-distinct collisions on every OS.
	ci := pathCollisionSet{dirs: map[string]string{}, files: map[string]string{}}
	if err := ci.record("python/share/terminfo/2/2621a", false); err != nil {
		t.Fatalf("record first entry: %v", err)
	}
	if err := ci.record("python/share/terminfo/2/2621A", false); err == nil {
		t.Fatal("expected default case-folded mode to reject 2621a vs 2621A")
	}
}

func TestExtractTarAllowCaseSensitiveRespectsHostFilesystem(t *testing.T) {
	dir := t.TempDir()
	ap := writeTestTarGz(t, filepath.Join(dir, "terminfo.tar.gz"), []tarSpec{
		{name: "pkg/python/share/terminfo/2/2621a", body: "lower"},
		{name: "pkg/python/share/terminfo/2/2621A", body: "upper"},
	})
	out := filepath.Join(dir, "out")
	err := extractArchive(context.Background(), ap, out, "tar_gz", archiveExtractOpts{
		stripRoot:          func(n []string) string { return stripSingleRootDir(n) },
		allowCaseSensitive: true,
	})
	if runtime.GOOS == "linux" && !isCaseInsensitiveDir(dir) {
		if err != nil {
			t.Fatalf("expected case-sensitive Linux extraction to pass, got %v", err)
		}
		lo, e1 := os.ReadFile(filepath.Join(out, "python/share/terminfo/2/2621a"))
		hi, e2 := os.ReadFile(filepath.Join(out, "python/share/terminfo/2/2621A"))
		if e1 != nil || e2 != nil || string(lo) != "lower" || string(hi) != "upper" {
			t.Fatalf("unexpected terminfo contents: lo=%q(%v) hi=%q(%v)", lo, e1, hi, e2)
		}
	} else {
		requirePrepReason(t, err, "unsafe_archive_entry")
	}
}
