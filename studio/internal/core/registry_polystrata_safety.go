package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const polystrataBenchSampleMaxBytes = 64 << 10

var polystrataBenchSamplePrefixes = []string{"docs/bench-results/", "bench/results/", "terminal/bench/results/"}

func isPolystrataBenchManifestSample(raw []byte) bool {
	var parsed any
	if len(raw) == 0 || len(raw) > polystrataBenchSampleMaxBytes || json.Unmarshal(raw, &parsed) != nil {
		return false
	}
	if _, ok := parsed.([]any); ok {
		return true
	}
	obj, ok := parsed.(map[string]any)
	return ok && len(obj) > 0 && !slices.ContainsFunc([]string{"schema_version", "run_id", "benchmark_id", "bundle_id", "evidence_layout_version", "sealed"}, func(k string) bool { _, has := obj[k]; return has })
}

func isPolystrataBenchEventsSample(raw []byte, truncated bool) bool {
	if truncated {
		idx := bytes.LastIndexByte(raw, '\n')
		if idx < 0 {
			return false
		}
		raw = raw[:idx]
	}
	seen := 0
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(line, &obj) != nil || obj == nil || slices.ContainsFunc([]string{"event_type", "schema_version", "run_id"}, func(k string) bool { _, has := obj[k]; return has }) {
			return false
		}
		seen++
	}
	return seen > 0
}

func isPolystrataBundledBenchSample(archiveSHA, canonRoot, fullPath string, d fs.DirEntry) bool {
	name := d.Name()
	if archiveSHA == "" || !d.Type().IsRegular() || (name != "events.jsonl" && name != "manifest.json") {
		return false
	}
	if rel, err := filepath.Rel(canonRoot, fullPath); err != nil || !slices.ContainsFunc(polystrataBenchSamplePrefixes, func(p string) bool { return strings.HasPrefix(filepath.ToSlash(rel), p) }) {
		return false
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, polystrataBenchSampleMaxBytes+1))
	if err != nil {
		return false
	}
	if name == "manifest.json" {
		return isPolystrataBenchManifestSample(raw)
	}
	return isPolystrataBenchEventsSample(raw, len(raw) > polystrataBenchSampleMaxBytes)
}

func isPolystrataVenvBinLink(canonInstallDir, linkPath string) bool {
	parent := filepath.Dir(linkPath)
	for _, venvDir := range []string{filepath.Join(canonInstallDir, ".venv"), filepath.Join(canonInstallDir, "terminal", ".venv")} {
		if outer := filepath.Dir(venvDir); outer != canonInstallDir && !isNonSymlinkDir(outer) {
			continue
		}
		if !isNonSymlinkDir(venvDir) || !isRegularNonSymlink(filepath.Join(venvDir, "pyvenv.cfg")) {
			continue
		}
		if (parent == filepath.Join(venvDir, "bin") || parent == filepath.Join(venvDir, "Scripts")) && isNonSymlinkDir(parent) {
			return true
		}
	}
	return false
}

func isAllowedDanglingPythonLink(linkPath string) bool {
	rawTarget, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	targetBase := filepath.Base(rawTarget)
	return polystrataPythonTargetName.MatchString(targetBase) && !isSealedEvidenceMarker(targetBase)
}

func isAllowedPolystrataVenvSymlink(canonInstallDir, linkPath string, resultsRoot *string) bool {
	if !isPolystrataVenvBinLink(canonInstallDir, linkPath) || !polystrataVenvPythonName.MatchString(filepath.Base(linkPath)) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) && isAllowedDanglingPythonLink(linkPath)
	}
	if isSealedEvidenceMarker(filepath.Base(resolved)) || overlapsResultsRoot(resolved, resultsRoot) {
		return false
	}
	info, statErr := os.Stat(resolved)
	return statErr == nil && info.Mode().IsRegular() && polystrataPythonTargetName.MatchString(filepath.Base(resolved))
}

func appendUniqueAssetFiles(dst *[]assetFileSize, items []assetFileSize) {
	for _, f := range items {
		appendUniqueAssetFile(dst, f)
	}
}

func polystrataRefsTraverseInstall(cwd, declWorkDir, cfgDir, installDir string, refs []polystrataAssetRef, origBases []string) bool {
	if rawPathTraversesDir(cwd, []string{cmp.Or(strings.TrimSpace(declWorkDir), cfgDir)}, installDir) {
		return true
	}
	for _, ref := range refs {
		if rawPathTraversesDir(ref.raw, winningRefBase(ref, origBases), installDir) {
			return true
		}
	}
	return false
}

func polystrataAssetsTouchInstallDir(files []assetFileSize, dirs []string, installDir string) bool {
	return slices.ContainsFunc(files, func(f assetFileSize) bool { return pathWithinDirSameFS(installDir, f.path) }) ||
		slices.ContainsFunc(dirs, func(d string) bool { return touchesSameOrWithin(installDir, d) })
}

func polystrataPostInstallBases(cwd, declWorkDir, cfgDir, declDataDir, installDir string) []string {
	pointsInsideInstall := func(rawDir string) bool {
		trimmed := strings.TrimSpace(rawDir)
		return trimmed != "" && (touchesSameOrWithin(installDir, trimmed) || touchesSameOrWithin(installDir, cleanOrCanonical(trimmed)))
	}
	postWorkDir, postDataDir := declWorkDir, declDataDir
	if pointsInsideInstall(postWorkDir) {
		postWorkDir = ""
	}
	if pointsInsideInstall(postDataDir) {
		postDataDir = ""
	}
	var postBases []string
	for _, b := range polystrataConfigBases(cwd, postWorkDir, cfgDir, postDataDir) {
		if !pointsInsideInstall(b) {
			postBases = append(postBases, b)
		}
	}
	return postBases
}

func verifyPolystrataRuntimeTreeSafe(canonInstallDir string, resultsRoot *string) error {
	canonRoot, err := canonical(canonInstallDir)
	if err != nil {
		return errUnsafeAssetTree
	}
	archiveSHA, _ := readPolystrataRuntimeReceiptSHA256(canonRoot)
	return filepath.WalkDir(canonRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && isSealedEvidenceMarker(d.Name()) {
			if d.Type()&os.ModeSymlink == 0 && isPolystrataBundledBenchSample(archiveSHA, canonRoot, path, d) {
				return nil
			}
			return errUnsafeAssetTree
		}
		if d.Type()&os.ModeSymlink != 0 && !isAllowedPolystrataVenvSymlink(canonRoot, path, resultsRoot) {
			resolved, linkErr := filepath.EvalSymlinks(path)
			if linkErr != nil || !withinCanonicalDir(canonRoot, resolved) || isSealedEvidenceMarker(filepath.Base(resolved)) || overlapsResultsRoot(resolved, resultsRoot) {
				return errUnsafeAssetTree
			}
		}
		return nil
	})
}

func checkDirTreeWritable(root string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			info, statErr := os.Lstat(path)
			if statErr != nil {
				return statErr
			}
			if info.Mode().Perm()&0o300 != 0o300 {
				return errUnsafeAssetTree
			}
		}
		return nil
	})
}
