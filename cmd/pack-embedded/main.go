package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"inferyard/internal/embedded/zipfs"
)

func main() {
	checkOnly := flag.Bool("check", false, "verify all embedded assets.zip archives match source files on disk without modifying files")
	repoRootFlag := flag.String("root", "", "repository root directory (defaults to walking up from working directory for go.mod)")
	flag.Parse()

	root, err := resolveRepoRoot(*repoRootFlag)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "pack-embedded error: %v\n", err)
		os.Exit(1)
	}

	if err := run(root, *checkOnly); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "pack-embedded error: %v\n", err)
		os.Exit(1)
	}
}

func resolveRepoRoot(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			if _, embedErr := os.Stat(filepath.Join(dir, "assets_embed.go")); embedErr == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("could not locate repository root containing go.mod and assets_embed.go")
		}
		dir = parent
	}
}

func run(repoRoot string, checkOnly bool) error {
	for _, spec := range zipfs.DefaultArchives() {
		srcRoot := spec.RootDir(repoRoot)
		relPaths, err := zipfs.ResolvePatterns(srcRoot, spec.Patterns)
		if err != nil {
			return fmt.Errorf("%s: %w", spec.Name, err)
		}
		packed, err := zipfs.PackFiles(srcRoot, relPaths)
		if err != nil {
			return fmt.Errorf("%s: %w", spec.Name, err)
		}
		outPath := filepath.Join(repoRoot, filepath.FromSlash(spec.OutputRel))

		if checkOnly {
			existing, readErr := os.ReadFile(outPath)
			if readErr != nil {
				return fmt.Errorf("%s: read %s: %w (run `go generate ./internal/embedded`)", spec.Name, spec.OutputRel, readErr)
			}
			if err := zipfs.VerifyZipMatchesDisk(existing, srcRoot, relPaths); err != nil {
				return fmt.Errorf("%s: %w (run `go generate ./internal/embedded`)", spec.Name, err)
			}
			if !bytes.Equal(existing, packed) {
				return fmt.Errorf("%s: %s differs from deterministic pack output (run `go generate ./internal/embedded`)", spec.Name, spec.OutputRel)
			}
			continue
		}

		if existing, readErr := os.ReadFile(outPath); readErr == nil && bytes.Equal(existing, packed) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return fmt.Errorf("%s: mkdir: %w", spec.Name, err)
		}
		if err := writeAtomic(outPath, packed); err != nil {
			return fmt.Errorf("%s: write %s: %w", spec.Name, spec.OutputRel, err)
		}
	}
	return nil
}

func writeAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".assets-*.zip.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
