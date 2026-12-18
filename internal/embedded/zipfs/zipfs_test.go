package zipfs

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func writeTestTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"a/one.json":       `{"id": 1, "name": "alpha"}` + "\n",
		"a/two.json":       `{"id": 2, "name": "beta"}` + "\n",
		"b/sub/three.toml": "key = \"value\"\n",
		"top.txt":          "hello embedded zipfs\n",
	}
	for rel, body := range files {
		dst := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		if err := os.WriteFile(dst, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}
	return root
}

func TestPackFilesDeterministicAndFSBehavior(t *testing.T) {
	root := writeTestTree(t)
	rels := []string{"top.txt", "b/sub/three.toml", "a/two.json", "a/one.json"}

	raw1, err := PackFiles(root, rels)
	if err != nil {
		t.Fatalf("PackFiles #1: %v", err)
	}
	raw2, err := PackFiles(root, []string{"a/one.json", "a/two.json", "b/sub/three.toml", "top.txt"})
	if err != nil {
		t.Fatalf("PackFiles #2: %v", err)
	}
	if !bytes.Equal(raw1, raw2) {
		t.Fatal("PackFiles output is not deterministic across input orders")
	}

	zr, err := zip.NewReader(bytes.NewReader(raw1), int64(len(raw1)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	for _, f := range zr.File {
		if f.Method != zip.Deflate {
			t.Errorf("%s method = %d, want Deflate (%d)", f.Name, f.Method, zip.Deflate)
		}
		if len(f.Extra) != 0 {
			t.Errorf("%s extra len = %d, want 0", f.Name, len(f.Extra))
		}
		if f.ModifiedDate != 0 || f.ModifiedTime != 0 {
			t.Errorf("%s DOS timestamp = (%d, %d), want (0, 0)", f.Name, f.ModifiedDate, f.ModifiedTime)
		}
	}

	if err := VerifyZipMatchesDisk(raw1, root, rels); err != nil {
		t.Fatalf("VerifyZipMatchesDisk: %v", err)
	}

	fsys := MustOpen(raw1)
	got, err := fs.ReadFile(fsys, "a/one.json")
	if err != nil {
		t.Fatalf("fs.ReadFile: %v", err)
	}
	if string(got) != "{\"id\": 1, \"name\": \"alpha\"}\n" {
		t.Fatalf("fs.ReadFile got %q", got)
	}

	matches, err := fs.Glob(fsys, "a/*.json")
	if err != nil {
		t.Fatalf("fs.Glob: %v", err)
	}
	if !slices.Equal(matches, []string{"a/one.json", "a/two.json"}) {
		t.Fatalf("fs.Glob = %v", matches)
	}

	dirEntries, err := fs.ReadDir(fsys, "a")
	if err != nil {
		t.Fatalf("fs.ReadDir: %v", err)
	}
	if len(dirEntries) != 2 || dirEntries[0].Name() != "one.json" || dirEntries[1].Name() != "two.json" {
		t.Fatalf("fs.ReadDir(a) = %+v", dirEntries)
	}

	sub, err := fs.Sub(fsys, "b/sub")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	subBytes, err := fs.ReadFile(sub, "three.toml")
	if err != nil {
		t.Fatalf("fs.ReadFile(sub): %v", err)
	}
	if string(subBytes) != "key = \"value\"\n" {
		t.Fatalf("sub read got %q", subBytes)
	}

	info, err := fs.Stat(fsys, "b/sub")
	if err != nil || !info.IsDir() {
		t.Fatalf("fs.Stat(b/sub) = (%v, %v), want dir", info, err)
	}

	// Verify concurrent reads are race-free.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, rel := range rels {
				if _, readErr := fs.ReadFile(fsys, rel); readErr != nil {
					t.Errorf("concurrent read %s: %v", rel, readErr)
				}
			}
		}()
	}
	wg.Wait()
}

func TestVerifyZipMatchesDiskDetectsDrift(t *testing.T) {
	root := writeTestTree(t)
	rels := []string{"a/one.json", "top.txt"}
	raw, err := PackFiles(root, rels)
	if err != nil {
		t.Fatalf("PackFiles: %v", err)
	}

	if err := VerifyZipMatchesDisk(raw, root, []string{"a/one.json"}); err == nil {
		t.Fatal("expected error when disk file set is smaller than archive")
	}

	if err := os.WriteFile(filepath.Join(root, "top.txt"), []byte("modified\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyZipMatchesDisk(raw, root, rels); err == nil {
		t.Fatal("expected error when disk content differs from archive")
	}
}

func TestMustOpenPanicsOnInvalidZip(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected MustOpen to panic on invalid ZIP bytes")
		}
	}()
	_ = MustOpen([]byte("not-a-zip"))
}
