package tuning

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type splashShardCandidate struct {
	path    string
	shardNo int
	hasNo   bool
}

func splashGGUFPLEShardCandidates(modelPath string) []string {
	m := reGGUFSplitPart.FindStringSubmatch(filepath.Base(modelPath))
	if len(m) != 4 {
		return []string{modelPath}
	}
	dir, prefix, total := filepath.Dir(modelPath), strings.ToLower(m[1]), m[3]
	cleanModel := filepath.Clean(modelPath)
	seen := map[string]struct{}{cleanModel: {}}
	modelNo, modelErr := strconv.Atoi(m[2])
	items := []splashShardCandidate{{path: modelPath, shardNo: modelNo, hasNo: modelErr == nil}}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, ent := range entries {
			sm := reGGUFSplitPart.FindStringSubmatch(ent.Name())
			if len(sm) != 4 || strings.ToLower(sm[1]) != prefix || sm[3] != total {
				continue
			}
			p := filepath.Join(dir, ent.Name())
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			n, parseErr := strconv.Atoi(sm[2])
			items = append(items, splashShardCandidate{path: p, shardNo: n, hasNo: parseErr == nil})
		}
	}
	slices.SortFunc(items, func(a, b splashShardCandidate) int {
		if a.hasNo != b.hasNo {
			if a.hasNo {
				return -1
			}
			return 1
		}
		if a.shardNo != b.shardNo {
			return cmp.Compare(b.shardNo, a.shardNo)
		}
		return cmp.Compare(a.path, b.path)
	})
	cands := make([]string, len(items))
	for i, item := range items {
		cands[i] = item.path
	}
	return cands
}
