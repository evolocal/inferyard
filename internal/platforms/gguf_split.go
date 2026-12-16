package platforms

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

var ggufShardRE = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)

type ggufFileSize struct {
	path string
	size int64
}

// ParseGGUFShardFilename parses *-NNNNN-of-MMMMM.gguf filenames (1-based index, total >= 2).
func ParseGGUFShardFilename(name string) (prefix string, index int, total int, ok bool) {
	m := ggufShardRE.FindStringSubmatch(name)
	if len(m) != 4 {
		return "", 0, 0, false
	}
	idx, err1 := strconv.Atoi(m[2])
	tot, err2 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || tot < 2 || idx < 1 || idx > tot {
		return "", 0, 0, false
	}
	return m[1], idx, tot, true
}

func collectGGUFShardFiles(total int, shards map[int]string) ([]ggufFileSize, int64, bool) {
	var totalSize int64
	var files []ggufFileSize
	allReadable := true
	for idx := 1; idx <= total; idx++ {
		sp, exists := shards[idx]
		if !exists {
			allReadable = false
			continue
		}
		st, err := os.Stat(sp)
		if err != nil || !st.Mode().IsRegular() {
			allReadable = false
			continue
		}
		totalSize += st.Size()
		files = append(files, ggufFileSize{path: safeResolveText(sp), size: st.Size()})
	}
	return files, totalSize, allReadable
}

func matchingGGUFShardSiblings(parent, prefix string, total int) []string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	suffix := fmt.Sprintf("-of-%05d.gguf", total)
	var matched []string
	for _, ent := range entries {
		name := ent.Name()
		p, _, t, pok := ParseGGUFShardFilename(name)
		if pok && p == prefix && t == total && strings.HasSuffix(strings.ToLower(name), suffix) {
			matched = append(matched, evidence.JoinRaw(parent, name))
		}
	}
	sort.Strings(matched)
	return matched
}

// HasCompleteGGUFShards reports whether modelPath satisfies split GGUF completeness for its
// filename and primary metadata. Standalone non-split GGUF files return true.
func HasCompleteGGUFShards(modelPath string, meta map[string]any) bool {
	if config.IsSecondarySplitGGUFMetadata(meta) {
		return false
	}
	splitCount, hasSplitCount := strictInt(meta["split.count"])
	prefix, idx, total, isShard := ParseGGUFShardFilename(filepath.Base(modelPath))
	if !isShard {
		return !hasSplitCount || splitCount <= 1
	}
	if idx != 1 || (hasSplitCount && splitCount != int64(total)) {
		return false
	}
	matched := matchingGGUFShardSiblings(filepath.Dir(modelPath), prefix, total)
	shards := make(map[int]string, len(matched))
	for _, cand := range matched {
		if p, i, t, ok := ParseGGUFShardFilename(filepath.Base(cand)); ok && p == prefix && t == total {
			shards[i] = cand
		}
	}
	if shards[1] == "" || len(shards) != total {
		return false
	}
	_, _, allReadable := collectGGUFShardFiles(total, shards)
	return allReadable
}
