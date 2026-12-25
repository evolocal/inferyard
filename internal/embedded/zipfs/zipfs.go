package zipfs

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// ArchiveSpec describes one domain-scoped embedded ZIP archive.
type ArchiveSpec struct {
	Name       string
	RootSubdir string
	OutputRel  string
	Patterns   []string
}

// DefaultArchives returns the canonical specifications for all 4 embedded asset archives.
func DefaultArchives() []ArchiveSpec {
	return []ArchiveSpec{
		{
			Name:      "benchmarks",
			OutputRel: "internal/embedded/benchmarks/assets.zip",
			Patterns: []string{
				"benchmarks/catalog.json",
				"benchmarks/bundles/*.json",
				"benchmarks/agent-scenarios/*.json",
			},
		},
		{
			Name:      "models",
			OutputRel: "internal/embedded/models/assets.zip",
			Patterns: []string{
				"models/catalog.json",
				"models/evidence/*.json",
			},
		},
		{
			Name:      "schemas",
			OutputRel: "internal/embedded/schemas/assets.zip",
			Patterns: []string{
				"schemas/*.schema.json",
			},
		},
		{
			Name:       "data",
			RootSubdir: "internal/embedded/data",
			OutputRel:  "internal/embedded/data/assets.zip",
			Patterns: []string{
				"engine_fit/mlx_backend.py",
				"engine_fit/mlx_server.py",
				"local_engine/mlx_server.py",
				"methods.json",
				"metrics.json",
				"community/README.md",
				"community/configs/*.example.toml",
				"community/profile/*.json",
			},
		},
	}
}

// RootDir returns the source root directory for spec inside repoRoot.
func (s ArchiveSpec) RootDir(repoRoot string) string {
	if s.RootSubdir == "" {
		return repoRoot
	}
	return filepath.Join(repoRoot, filepath.FromSlash(s.RootSubdir))
}

// MustOpen opens raw as a read-only ZIP-backed fs.FS directly over the static
// byte slice without decompressing archive entries into memory.
func MustOpen(raw []byte) fs.FS {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		panic(fmt.Sprintf("zipfs: open embedded archive: %v", err))
	}
	return zr
}

// ResolvePatterns expands slash-separated glob patterns relative to rootDir
// into a sorted, deduplicated slice of slash-separated relative file paths.
func ResolvePatterns(rootDir string, patterns []string) ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	for _, pat := range patterns {
		matches, err := filepath.Glob(filepath.Join(rootDir, filepath.FromSlash(pat)))
		if err != nil {
			return nil, fmt.Errorf("zipfs: glob %q: %w", pat, err)
		}
		sort.Strings(matches)
		matchedFiles := 0
		for _, match := range matches {
			info, statErr := os.Stat(match)
			if statErr != nil {
				return nil, fmt.Errorf("zipfs: stat %s: %w", match, statErr)
			}
			if info.IsDir() {
				continue
			}
			rel, relErr := filepath.Rel(rootDir, match)
			if relErr != nil {
				return nil, fmt.Errorf("zipfs: rel %s: %w", match, relErr)
			}
			slashRel := filepath.ToSlash(rel)
			if !fs.ValidPath(slashRel) || slashRel == "." {
				return nil, fmt.Errorf("zipfs: invalid relative path %q", slashRel)
			}
			matchedFiles++
			if _, ok := seen[slashRel]; ok {
				continue
			}
			seen[slashRel] = struct{}{}
			out = append(out, slashRel)
		}
		if matchedFiles == 0 {
			return nil, fmt.Errorf("zipfs: pattern %q matched no files under %s", pat, rootDir)
		}
	}
	slices.Sort(out)
	return out, nil
}

func normalizeRelPaths(relPaths []string) ([]string, error) {
	sorted := make([]string, 0, len(relPaths))
	for _, p := range relPaths {
		slash := filepath.ToSlash(strings.TrimSpace(p))
		if slash == "" || slash == "." || !fs.ValidPath(slash) {
			return nil, fmt.Errorf("zipfs: invalid archive path %q", p)
		}
		sorted = append(sorted, slash)
	}
	slices.Sort(sorted)
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return nil, fmt.Errorf("zipfs: duplicate archive path %q", sorted[i])
		}
	}
	return sorted, nil
}

// PackFiles builds a deterministic Deflate-9 ZIP archive containing relPaths
// read from rootDir. Entries are sorted by slash path with zero Modified time,
// zero extra fields, and fixed 0644 mode so repeated runs are byte-identical.
func PackFiles(rootDir string, relPaths []string) ([]byte, error) {
	sorted, err := normalizeRelPaths(relPaths)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestCompression)
	})

	for _, rel := range sorted {
		srcPath := filepath.Join(rootDir, filepath.FromSlash(rel))
		data, readErr := os.ReadFile(srcPath)
		if readErr != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("zipfs: read %s: %w", srcPath, readErr)
		}
		hdr := &zip.FileHeader{
			Name:   rel,
			Method: zip.Deflate,
		}
		hdr.SetMode(0o644)
		w, createErr := zw.CreateHeader(hdr)
		if createErr != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("zipfs: create entry %s: %w", rel, createErr)
		}
		if _, writeErr := w.Write(data); writeErr != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("zipfs: write entry %s: %w", rel, writeErr)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("zipfs: close archive: %w", err)
	}
	return buf.Bytes(), nil
}

// VerifyZipMatchesDisk verifies that raw is a valid ZIP archive whose exact
// file set and uncompressed contents match relPaths on disk under rootDir.
func VerifyZipMatchesDisk(raw []byte, rootDir string, relPaths []string) error {
	expected, err := normalizeRelPaths(relPaths)
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return fmt.Errorf("zipfs: open archive: %w", err)
	}

	entries := make(map[string]*zip.File, len(zr.File))
	actual := make([]string, 0, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			return fmt.Errorf("zipfs: unexpected directory entry %q", f.Name)
		}
		if _, dup := entries[f.Name]; dup {
			return fmt.Errorf("zipfs: duplicate entry %q in archive", f.Name)
		}
		entries[f.Name] = f
		actual = append(actual, f.Name)
	}
	slices.Sort(actual)
	if !slices.Equal(actual, expected) {
		return fmt.Errorf("zipfs: file set mismatch: archive has %d entries %v, disk expects %d entries %v", len(actual), actual, len(expected), expected)
	}

	for _, rel := range expected {
		rc, openErr := entries[rel].Open()
		if openErr != nil {
			return fmt.Errorf("zipfs: open entry %s: %w", rel, openErr)
		}
		got, readErr := io.ReadAll(rc)
		closeErr := rc.Close()
		if readErr != nil {
			return fmt.Errorf("zipfs: read entry %s: %w", rel, readErr)
		}
		if closeErr != nil {
			return fmt.Errorf("zipfs: close entry %s: %w", rel, closeErr)
		}
		diskPath := filepath.Join(rootDir, filepath.FromSlash(rel))
		want, diskErr := os.ReadFile(diskPath)
		if diskErr != nil {
			return fmt.Errorf("zipfs: read disk %s: %w", diskPath, diskErr)
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("zipfs: content mismatch for %s (archive %d bytes != disk %d bytes)", rel, len(got), len(want))
		}
	}
	return nil
}
