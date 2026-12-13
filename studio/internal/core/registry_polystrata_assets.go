package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const polystrataBenchSampleMaxBytes = 64 << 10

var polystrataBenchSamplePrefixes = []string{"docs/bench-results/", "bench/results/", "terminal/bench/results/"}

func expandPolystrataAssetDir(canonDir string) string {
	if !strings.EqualFold(filepath.Base(canonDir), "rt") {
		return canonDir
	}
	parent := filepath.Dir(canonDir)
	if strings.EqualFold(filepath.Base(parent), "mtp") && !isSymlinkPath(parent) &&
		(isRegularNonSymlink(filepath.Join(parent, "mtp-manifest.json")) || isNonSymlinkDir(filepath.Join(parent, "tensors"))) {
		return parent
	}
	return canonDir
}

func validatePolystrataAssets(refs []string, cfgDir string, bases []string) ([]assetFileSize, []string, bool) {
	fileSizes, dirSeen, resolvedDirs := map[string]int64{}, map[string]bool{}, []string{}
	if len(refs) == 0 {
		if !hasPackFallbackMarker(cfgDir) {
			return nil, nil, false
		}
		canonDir, err := canonical(cfgDir)
		if err != nil {
			return nil, nil, false
		}
		resolvedDirs = append(resolvedDirs, canonDir)
		for _, f := range collectNonSymlinkDirFiles(canonDir, 6) {
			fileSizes[f.path] = f.size
		}
	} else {
		for _, ref := range refs {
			canonPath, isDir, ok := resolvePolystrataAssetRef(ref, bases)
			if !ok {
				return nil, nil, false
			}
			if isDir {
				if canonPath = expandPolystrataAssetDir(canonPath); !dirSeen[canonPath] {
					dirSeen[canonPath] = true
					resolvedDirs = append(resolvedDirs, canonPath)
					for _, f := range collectNonSymlinkDirFiles(canonPath, 6) {
						fileSizes[f.path] = f.size
					}
				}
				continue
			}
			shards, ok := expandSplitGGUFShards(canonPath)
			if !ok {
				return nil, nil, false
			}
			for _, sh := range shards {
				fileSizes[sh.path] = sh.size
			}
		}
	}
	if len(fileSizes) == 0 && len(resolvedDirs) == 0 {
		return nil, nil, false
	}
	paths := make([]string, 0, len(fileSizes))
	for p := range fileSizes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	assetFiles := make([]assetFileSize, 0, len(paths))
	for _, p := range paths {
		assetFiles = append(assetFiles, assetFileSize{path: p, size: fileSizes[p]})
	}
	return assetFiles, resolvedDirs, true
}

func estimatePolystrataResidentBytes(args, bases []string, assetFiles []assetFileSize, totalSize int64) int64 {
	if len(assetFiles) == 0 || totalSize <= 0 {
		return 0
	}
	pleFiles := map[string]bool{}
	for _, rawRef := range extractAllStrataArgValues(args, "--ple-gguf") {
		if canonPath, isDir, ok := resolvePolystrataAssetRef(rawRef, bases); ok && !isDir {
			pleFiles[canonPath] = true
		}
	}
	var packDirs, mtpDirs []string
	for _, rawRef := range extractAllStrataArgValues(args, "--pack") {
		if canonPath, isDir, ok := resolvePolystrataAssetRef(rawRef, bases); ok && isDir {
			packDirs = append(packDirs, canonPath)
		}
	}
	for _, rawRef := range extractAllStrataArgValues(args, "--mtp") {
		if _, err := strconv.Atoi(rawRef); err == nil {
			continue
		}
		if canonPath, isDir, ok := resolvePolystrataAssetRef(rawRef, bases); ok && isDir {
			mtpDirs = append(mtpDirs, expandPolystrataAssetDir(canonPath))
		}
	}
	mmapExperts := slices.Contains(args, "--mmap-experts")
	var resident int64
	for _, f := range assetFiles {
		if f.size <= 0 || pleFiles[f.path] {
			continue
		}
		lowerName := strings.ToLower(filepath.Base(f.path))
		if slices.ContainsFunc(mtpDirs, func(d string) bool { return pathWithinDirSameFS(d, f.path) }) {
			if strings.HasSuffix(lowerName, ".gguf") {
				continue
			}
			if mmapExperts && strings.Contains(lowerName, ".experts.") {
				resident += (f.size + 4) / 5
			} else {
				resident += f.size
			}
		} else if slices.ContainsFunc(packDirs, func(d string) bool { return pathWithinDirSameFS(d, f.path) }) {
			resident += f.size
		} else if mmapExperts && strings.HasSuffix(lowerName, ".gguf") {
			resident += (f.size + 4) / 5
		} else {
			resident += f.size
		}
	}
	return resident
}

func polystrataConfigBases(cwd, workDir, cfgDir, dataDir string) []string {
	var candidates []string
	if trimmedCwd := strings.TrimSpace(cwd); trimmedCwd != "" {
		if !filepath.IsAbs(trimmedCwd) {
			trimmedCwd = filepath.Join(cmp.Or(strings.TrimSpace(workDir), cfgDir), trimmedCwd)
		}
		if info, err := os.Stat(trimmedCwd); err == nil && info.IsDir() {
			candidates = append(candidates, trimmedCwd)
		}
	}
	for _, dir := range []string{workDir, cfgDir, dataDir} {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			if info, err := os.Stat(trimmed); err == nil && info.IsDir() {
				candidates = append(candidates, trimmed)
			}
		}
	}
	return uniqueCleanPaths(candidates)
}

func extractPolystrataAssetRefs(args []string, rawMap map[string]any) []string {
	var refs []string
	for _, flag := range []string{"--model", "--native", "--pack", "--ple-gguf", "--embd-gguf", "--draft-model", "--mmproj"} {
		refs = append(refs, extractAllStrataArgValues(args, flag)...)
	}
	for _, mtpVal := range extractAllStrataArgValues(args, "--mtp") {
		if _, err := strconv.Atoi(mtpVal); err != nil {
			refs = append(refs, mtpVal)
		}
	}
	for _, key := range append(slices.Clone(polystrataLegacyModelKeys), "tokenizer", "tokenizer_path", "tokenizer_dir") {
		if val, ok := rawMap[key].(string); ok && strings.TrimSpace(val) != "" {
			refs = append(refs, strings.TrimSpace(val))
		}
	}
	if vision, ok := rawMap["vision"].(map[string]any); ok {
		if mmproj, ok := vision["mmproj"].(string); ok && strings.TrimSpace(mmproj) != "" {
			refs = append(refs, strings.TrimSpace(mmproj))
		}
	}
	return refs
}

func extractAllStrataArgValues(args []string, flag string) []string {
	prefix := flag + "="
	var out []string
	for i, item := range args {
		if item == flag && i+1 < len(args) {
			if val := strings.TrimSpace(args[i+1]); val != "" {
				out = append(out, val)
			}
		} else if after, ok := strings.CutPrefix(item, prefix); ok {
			if val := strings.TrimSpace(after); val != "" {
				out = append(out, val)
			}
		}
	}
	return out
}

func extractStrataArgValue(args []string, flag string) (string, bool) {
	if vals := extractAllStrataArgValues(args, flag); len(vals) > 0 {
		return vals[0], true
	}
	return "", false
}

func hasPackFallbackMarker(dir string) bool {
	return isRegularNonSymlink(filepath.Join(dir, "tokenizer_config.json")) || isRegularNonSymlink(filepath.Join(dir, "chat_template.jinja"))
}

func resolvePolystrataAssetRef(raw string, bases []string) (string, bool, bool) {
	ref := strings.TrimSpace(raw)
	if ref == "" || strings.ContainsRune(ref, 0) {
		return "", false, false
	}
	check := func(candidate string) (string, bool, bool) {
		info, err := os.Lstat(candidate)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return "", false, false
		}
		canon, err := canonical(candidate)
		return canon, info.IsDir(), err == nil
	}
	if filepath.IsAbs(ref) {
		return check(ref)
	}
	for _, base := range bases {
		if canon, isDir, ok := check(filepath.Join(base, ref)); ok {
			return canon, isDir, true
		}
	}
	return "", false, false
}

func expandSplitGGUFShards(canonPath string) ([]assetFileSize, bool) {
	return expandSplitGGUFShardsMode(canonPath, true)
}

func expandSplitGGUFShardsLenient(canonPath string) []assetFileSize {
	shards, _ := expandSplitGGUFShardsMode(canonPath, false)
	return shards
}

func expandSplitGGUFShardsMode(canonPath string, strict bool) ([]assetFileSize, bool) {
	if m := splitGGUFPattern.FindStringSubmatch(filepath.Base(canonPath)); m != nil {
		index, err1 := strconv.Atoi(m[2])
		total, err2 := strconv.Atoi(m[3])
		if err1 == nil && err2 == nil && total >= 2 && index >= 1 && index <= total {
			if total > 256 {
				if strict {
					return nil, false
				}
			} else {
				dir, shards := filepath.Dir(canonPath), make([]assetFileSize, 0, total)
				for i := 1; i <= total; i++ {
					shardPath := filepath.Join(dir, fmt.Sprintf("%s-%05d-of-%05d%s", m[1], i, total, m[4]))
					info, err := os.Lstat(shardPath)
					if err != nil || !info.Mode().IsRegular() {
						if strict {
							return nil, false
						}
						continue
					}
					item := assetFileSize{path: cleanOrCanonical(shardPath), size: info.Size()}
					if strict {
						shards = append(shards, item)
					} else {
						appendUniqueAssetFile(&shards, item)
					}
				}
				return shards, true
			}
		}
	}
	if strict {
		fi, err := os.Stat(canonPath)
		if err != nil {
			return nil, false
		}
		return []assetFileSize{{path: canonPath, size: fi.Size()}}, true
	}
	info, err := os.Lstat(canonPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return []assetFileSize{{path: canonPath, size: info.Size()}}, true
}

func collectBrokenSplitGGUFShards(ref string, bases []string) []assetFileSize {
	baseName := filepath.Base(ref)
	if !splitGGUFPattern.MatchString(baseName) {
		return nil
	}
	var candidateDirs []string
	if filepath.IsAbs(ref) {
		candidateDirs = []string{filepath.Dir(ref)}
	} else {
		relDir := filepath.Dir(ref)
		for _, b := range bases {
			candidateDirs = append(candidateDirs, filepath.Join(b, relDir))
		}
	}
	var shards []assetFileSize
	for _, dir := range candidateDirs {
		if canonDir, ok := canonicalNonSymlinkDir(dir); ok {
			for _, sh := range expandSplitGGUFShardsLenient(filepath.Join(canonDir, baseName)) {
				appendUniqueAssetFile(&shards, sh)
			}
		}
	}
	return shards
}

func collectNonSymlinkDirFiles(root string, maxDepth int) []assetFileSize {
	files := []assetFileSize{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, string(filepath.Separator)) + 1
		}
		if d.IsDir() {
			if depth > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				files = append(files, assetFileSize{path: cleanOrCanonical(path), size: info.Size()})
			}
		}
		return nil
	})
	return files
}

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

func isAllowedPolystrataVenvSymlink(canonInstallDir, linkPath string, resultsRoot *string) bool {
	matchedVenv := false
	for _, venvDir := range []string{filepath.Join(canonInstallDir, ".venv"), filepath.Join(canonInstallDir, "terminal", ".venv")} {
		if outer := filepath.Dir(venvDir); outer != canonInstallDir && !isNonSymlinkDir(outer) {
			continue
		}
		if !isNonSymlinkDir(venvDir) || !isRegularNonSymlink(filepath.Join(venvDir, "pyvenv.cfg")) {
			continue
		}
		parent := filepath.Dir(linkPath)
		if (parent == filepath.Join(venvDir, "bin") || parent == filepath.Join(venvDir, "Scripts")) && isNonSymlinkDir(parent) {
			matchedVenv = true
			break
		}
	}
	if !matchedVenv || !polystrataVenvPythonName.MatchString(filepath.Base(linkPath)) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		rawTarget, rerr := os.Readlink(linkPath)
		if rerr != nil {
			return false
		}
		targetBase := filepath.Base(rawTarget)
		return polystrataPythonTargetName.MatchString(targetBase) && !isSealedEvidenceMarker(targetBase)
	}
	if isSealedEvidenceMarker(filepath.Base(resolved)) || overlapsResultsRoot(resolved, resultsRoot) {
		return false
	}
	info, statErr := os.Stat(resolved)
	return statErr == nil && info.Mode().IsRegular() && polystrataPythonTargetName.MatchString(filepath.Base(resolved))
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
