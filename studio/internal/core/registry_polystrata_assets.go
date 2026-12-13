package core

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type polystrataAssetRef struct {
	raw          string
	expandShards bool
	allowDir     bool
}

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

func validateFallbackPolystrataDir(cfgDir string) ([]assetFileSize, []string, bool) {
	if !hasPackFallbackMarker(cfgDir) {
		return nil, nil, false
	}
	canonDir, err := canonical(cfgDir)
	if err != nil {
		return nil, nil, false
	}
	fileSizes := map[string]int64{}
	for _, f := range collectNonSymlinkDirFiles(canonDir, 6) {
		fileSizes[f.path] = f.size
	}
	return sortedAssetFileSizes(fileSizes), []string{canonDir}, true
}

func sortedAssetFileSizes(fileSizes map[string]int64) []assetFileSize {
	paths := make([]string, 0, len(fileSizes))
	for p := range fileSizes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	assetFiles := make([]assetFileSize, 0, len(paths))
	for _, p := range paths {
		assetFiles = append(assetFiles, assetFileSize{path: p, size: fileSizes[p]})
	}
	return assetFiles
}

func collectValidatedPolystrataRef(ref polystrataAssetRef, bases []string, fileSizes map[string]int64, dirSeen map[string]bool, resolvedDirs *[]string) bool {
	canonPath, isDir, ok := resolvePolystrataAssetRef(ref.raw, bases)
	if !ok {
		return false
	}
	if isDir {
		if !ref.allowDir {
			return false
		}
		if canonPath = expandPolystrataAssetDir(canonPath); !dirSeen[canonPath] {
			dirSeen[canonPath] = true
			*resolvedDirs = append(*resolvedDirs, canonPath)
			for _, f := range collectNonSymlinkDirFiles(canonPath, 6) {
				fileSizes[f.path] = f.size
			}
		}
		return true
	}
	files, ok := expandPolystrataRefFiles(ref, canonPath, true)
	if !ok {
		return false
	}
	for _, f := range files {
		fileSizes[f.path] = f.size
	}
	return true
}

func validatePolystrataAssets(refs []polystrataAssetRef, cfgDir string, bases []string) ([]assetFileSize, []string, bool) {
	if len(refs) == 0 {
		return validateFallbackPolystrataDir(cfgDir)
	}
	fileSizes, dirSeen, resolvedDirs := map[string]int64{}, map[string]bool{}, []string{}
	for _, ref := range refs {
		if !collectValidatedPolystrataRef(ref, bases, fileSizes, dirSeen, &resolvedDirs) {
			return nil, nil, false
		}
	}
	if len(fileSizes) == 0 && len(resolvedDirs) == 0 {
		return nil, nil, false
	}
	return sortedAssetFileSizes(fileSizes), resolvedDirs, true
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

func appendStrataFlagRefs(refs *[]polystrataAssetRef, args, flags []string, expandShards, allowDir bool) {
	for _, flag := range flags {
		for _, val := range extractAllStrataArgValues(args, flag) {
			*refs = append(*refs, polystrataAssetRef{raw: val, expandShards: expandShards, allowDir: allowDir})
		}
	}
}

func appendStrataMapKeyRefs(refs *[]polystrataAssetRef, rawMap map[string]any, keys []string, expandShards, allowDir bool) {
	for _, key := range keys {
		if val, ok := rawMap[key].(string); ok && strings.TrimSpace(val) != "" {
			*refs = append(*refs, polystrataAssetRef{raw: strings.TrimSpace(val), expandShards: expandShards, allowDir: allowDir})
		}
	}
}

func extractPolystrataAssetRefs(args []string, rawMap map[string]any) []polystrataAssetRef {
	var refs []polystrataAssetRef
	appendStrataFlagRefs(&refs, args, []string{"--model", "--native", "--draft-model"}, true, false)
	appendStrataFlagRefs(&refs, args, []string{"--ple-gguf", "--embd-gguf", "--mmproj"}, false, false)
	appendStrataFlagRefs(&refs, args, []string{"--pack"}, false, true)
	for _, mtpVal := range extractAllStrataArgValues(args, "--mtp") {
		if _, err := strconv.Atoi(mtpVal); err != nil {
			refs = append(refs, polystrataAssetRef{raw: mtpVal, allowDir: true})
		}
	}
	appendStrataMapKeyRefs(&refs, rawMap, polystrataLegacyModelFileKeys, true, false)
	appendStrataMapKeyRefs(&refs, rawMap, polystrataLegacyModelDirKeys, true, true)
	appendStrataMapKeyRefs(&refs, rawMap, []string{"tokenizer", "tokenizer_path", "tokenizer_dir"}, false, true)
	if vision, ok := rawMap["vision"].(map[string]any); ok {
		appendStrataMapKeyRefs(&refs, vision, []string{"mmproj"}, false, false)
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

func expandPolystrataRefFiles(ref polystrataAssetRef, canonPath string, strict bool) ([]assetFileSize, bool) {
	if ref.expandShards {
		if strict {
			return expandSplitGGUFShards(canonPath)
		}
		return expandSplitGGUFShardsLenient(canonPath), true
	}
	if strict {
		fi, err := os.Stat(canonPath)
		if err != nil || !fi.Mode().IsRegular() {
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
