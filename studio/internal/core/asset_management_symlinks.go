package core

import (
	"fmt"
	"inferyard/internal/platforms"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type modelSymlinkRef struct {
	linkPath   string
	targetPath string
}

// expandSplitGGUFShardsFollowSymlinks expands a split GGUF primary/secondary
// shard path into all existing shard files in the same directory, resolving
// symlinks to their canonical target paths so storage accounting deduplicates
// symlink-shared shards across models.
func expandSplitGGUFShardsFollowSymlinks(modelPath string) []assetFileSize {
	m := splitGGUFPattern.FindStringSubmatch(filepath.Base(modelPath))
	if m == nil {
		return nil
	}
	index, err1 := strconv.Atoi(m[2])
	total, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || total < 2 || total > 256 || index < 1 || index > total {
		return nil
	}
	dir := filepath.Dir(modelPath)
	shards := make([]assetFileSize, 0, total)
	for i := 1; i <= total; i++ {
		shardPath := filepath.Join(dir, fmt.Sprintf("%s-%05d-of-%05d%s", m[1], i, total, m[4]))
		info, err := os.Stat(shardPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		shards = append(shards, assetFileSize{path: cleanOrCanonical(shardPath), size: info.Size()})
	}
	return shards
}

func resolveCanonicalModelRoot(rawRoot string, seenRoots map[string]bool) (string, bool) {
	trimmed := strings.TrimSpace(rawRoot)
	if trimmed == "" {
		return "", false
	}
	canonRoot, err := canonical(trimmed)
	if err != nil || seenRoots[canonRoot] {
		return "", false
	}
	info, err := os.Stat(canonRoot)
	if err != nil || !info.IsDir() {
		return "", false
	}
	seenRoots[canonRoot] = true
	return canonRoot, true
}

func collectRootSymlinkRefs(canonRoot string) []modelSymlinkRef {
	type queueItem struct {
		dir   string
		depth int
	}
	var refs []modelSymlinkRef
	pending := []queueItem{{dir: canonRoot, depth: 0}}
	for len(pending) > 0 {
		cur := pending[0]
		pending = pending[1:]
		entries, err := os.ReadDir(cur.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			entryPath := filepath.Join(cur.dir, name)
			if ent.Type()&os.ModeSymlink != 0 {
				if resolved, err := filepath.EvalSymlinks(entryPath); err == nil {
					refs = append(refs, modelSymlinkRef{linkPath: entryPath, targetPath: filepath.Clean(resolved)})
				}
				continue
			}
			if ent.IsDir() && cur.depth < platforms.ModelScanDepth && !strings.HasPrefix(name, ".") && !platforms.SkipDirectories[name] {
				pending = append(pending, queueItem{dir: entryPath, depth: cur.depth + 1})
			}
		}
	}
	return refs
}

// collectModelSymlinkRefs scans modelRoots up to platforms.ModelScanDepth and
// records every symlink alongside its canonical resolved target path.
func collectModelSymlinkRefs(modelRoots []string) []modelSymlinkRef {
	var refs []modelSymlinkRef
	seenRoots := map[string]bool{}
	for _, rawRoot := range modelRoots {
		if canonRoot, ok := resolveCanonicalModelRoot(rawRoot, seenRoots); ok {
			refs = append(refs, collectRootSymlinkRefs(canonRoot)...)
		}
	}
	return refs
}

// isTargetReferencedByOtherModelSymlink reports whether deleting canonTarget
// (representing canonAsset) would remove a file or directory referenced by a
// symlink outside canonTarget. Deleting a symlink itself (or a directory
// containing only an outbound/internal symlink) does not delete its external
// target and therefore is not blocked here.
func isTargetReferencedByOtherModelSymlink(canonAsset, canonTarget string, targetIsDir bool, refs []modelSymlinkRef) bool {
	for _, ref := range refs {
		if sameFileOrPath(ref.linkPath, canonTarget) || (targetIsDir && pathWithinDirSameFS(canonTarget, ref.linkPath)) {
			continue
		}
		if sameFileOrPath(ref.targetPath, canonAsset) ||
			sameFileOrPath(ref.targetPath, canonTarget) ||
			(targetIsDir && pathWithinDirSameFS(canonTarget, ref.targetPath)) {
			return true
		}
	}
	return false
}
