package platforms

import (
	"context"
	"errors"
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

const ModelScanDepth = 4

var (
	// SkipDirectories matches asset_scan.py:SKIP_DIRECTORIES.
	SkipDirectories = map[string]bool{
		"venv":          true,
		"env":           true,
		"node_modules":  true,
		"site-packages": true,
		"__pycache__":   true,
	}

	ggufShardRE = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)

	ggufStringKeys = []string{
		"general.name",
		"general.architecture",
		"tokenizer.chat_template",
		"tokenizer.chat_template.default",
	}
)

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

func isPolystrataMTPDirName(name string) bool {
	return name == "mtp" || strings.HasPrefix(name, "mtp-")
}

func hasStrataDataAuxiliarySegment(parts []string) bool {
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] != "polystrata-data" && parts[i] != "strata-data" {
			continue
		}
		if i+1 < len(parts)-1 && parts[i+1] == "packs" {
			return true
		}
		for j := i + 1; j < len(parts)-1; j++ {
			if isPolystrataMTPDirName(parts[j]) {
				return true
			}
		}
	}
	return false
}

// IsPolystrataAuxiliaryGGUF reports whether path is a PolyStrata/Strata MTP draft or pack GGUF.
func IsPolystrataAuxiliaryGGUF(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	parentBase := strings.ToLower(filepath.Base(filepath.Dir(path)))
	if parentBase == "mtp" && strings.HasPrefix(base, "mtp-") {
		return true
	}
	rawParts := strings.Split(filepath.ToSlash(path), "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p != "" {
			parts = append(parts, strings.ToLower(p))
		}
	}
	return len(parts) >= 3 && hasStrataDataAuxiliarySegment(parts)
}

func safeResolveText(path string) string {
	if resolved, err := evidence.ResolvePath(path); err == nil && resolved != "" {
		return resolved
	}
	if abs, err := evidence.AbsolutePreserveLinks(path); err == nil && abs != "" {
		return abs
	}
	return path
}

func pathStem(p string) string {
	base := filepath.Base(p)
	ext := filepath.Ext(base)
	if ext != "" && len(ext) < len(base) {
		return base[:len(base)-len(ext)]
	}
	return base
}

func parseGGUFMetadataFields(meta map[string]any) (arch any, ctxLen any, fileType any, err error) {
	for _, k := range ggufStringKeys {
		if v, exists := meta[k]; exists && v != nil {
			if _, ok := v.(string); !ok {
				return nil, nil, nil, errors.New("invalid_gguf_metadata_type")
			}
		}
	}
	var archStr string
	if rawArch, ok := meta["general.architecture"].(string); ok {
		archStr = rawArch
		arch = rawArch
	}
	if archStr != "" {
		if rawCtx, exists := meta[archStr+".context_length"]; exists && rawCtx != nil {
			n, ok := strictInt(rawCtx)
			if !ok || n < 1 {
				return nil, nil, nil, errors.New("invalid_gguf_context_length")
			}
			ctxLen = n
		}
	}
	if rawFT, exists := meta["general.file_type"]; exists && rawFT != nil {
		n, ok := strictInt(rawFT)
		if !ok || n < 0 {
			return nil, nil, nil, errors.New("invalid_gguf_file_type")
		}
		fileType = n
	}
	return arch, ctxLen, fileType, nil
}

type ggufFileInspect struct {
	info          map[string]any
	splitCount    int64
	hasSplitCount bool
	secondary     bool
}

func markSplitGGUFIncomplete(info map[string]any) {
	info["status"] = "unavailable"
	info["reason"] = "split_gguf_incomplete"
	delete(info, "chat_template_available")
}

// InspectGGUFFile inspects one GGUF file without loading tensors, matching asset_scan.py:inspect_gguf_file.
func InspectGGUFFile(path string, fallbackName string) map[string]any {
	return inspectGGUFFile(path, fallbackName).info
}

func resolveGGUFDisplayName(meta map[string]any, fallbackName, path string) string {
	if name := asString(meta["general.name"]); name != "" {
		return name
	}
	if fallbackName != "" {
		return fallbackName
	}
	return pathStem(path)
}

func isAuxiliaryGGUFPath(path, resolved string, meta map[string]any, tensorPtr *int64) bool {
	return config.IsAuxiliaryGGUF(path, meta, tensorPtr) ||
		(resolved != path && config.IsAuxiliaryGGUF(resolved, meta, tensorPtr))
}

func inspectGGUFFile(path string, fallbackName string) ggufFileInspect {
	resolved := safeResolveText(path)
	fail := func() ggufFileInspect {
		return ggufFileInspect{
			info: map[string]any{
				"path":   resolved,
				"status": "unavailable",
				"reason": "invalid_or_unreadable_gguf",
			},
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fail()
	}
	meta, err := config.ReadGGUFMetadata(path)
	if err != nil {
		return fail()
	}
	arch, ctxLen, fileType, err := parseGGUFMetadataFields(meta)
	if err != nil {
		return fail()
	}
	splitCount, hasSplitCount := strictInt(meta["split.count"])
	var tensorPtr *int64
	if tc, ok := config.ReadGGUFTensorCount(path); ok {
		tensorPtr = &tc
	}
	base := map[string]any{
		"path":           resolved,
		"name":           resolveGGUFDisplayName(meta, fallbackName, path),
		"size_bytes":     info.Size(),
		"architecture":   arch,
		"context_length": ctxLen,
		"file_type":      fileType,
	}
	if isAuxiliaryGGUFPath(path, resolved, meta, tensorPtr) {
		base["status"] = "unavailable"
		base["reason"] = "auxiliary_gguf_not_standalone"
		return ggufFileInspect{info: base, splitCount: splitCount, hasSplitCount: hasSplitCount}
	}
	if config.IsSecondarySplitGGUFMetadata(meta) {
		markSplitGGUFIncomplete(base)
		return ggufFileInspect{info: base, splitCount: splitCount, hasSplitCount: hasSplitCount, secondary: true}
	}
	chatOK := asString(meta["tokenizer.chat_template"]) != "" || asString(meta["tokenizer.chat_template.default"]) != ""
	base["status"] = "available"
	base["chat_template_available"] = chatOK
	return ggufFileInspect{info: base, splitCount: splitCount, hasSplitCount: hasSplitCount}
}

type ggufShardGroupKey struct {
	dirKey string
	prefix string
	total  int
}

type ggufFileSize struct {
	path string
	size int64
}

type ggufInspectedEntry struct {
	info  map[string]any
	files []ggufFileSize
}

// InspectGGUFEntries inspects GGUF files, collapsing multi-shard sets per directory.
func InspectGGUFEntries(paths []string) []map[string]any {
	return ggufEntryInfos(inspectGGUFEntriesDetailed(paths, false))
}

func ggufEntryInfos(entries []ggufInspectedEntry) []map[string]any {
	results := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		results = append(results, entry.info)
	}
	return results
}

func partitionGGUFEntries(paths []string) ([]string, map[ggufShardGroupKey]map[int]string, map[string]bool) {
	standalone := []string{}
	groups := map[ggufShardGroupKey]map[int]string{}
	shardTargets := map[string]bool{}
	for _, cand := range paths {
		prefix, idx, total, ok := ParseGGUFShardFilename(filepath.Base(cand))
		if !ok {
			standalone = append(standalone, cand)
			continue
		}
		key := ggufShardGroupKey{dirKey: safeResolveText(filepath.Dir(cand)), prefix: prefix, total: total}
		if groups[key] == nil {
			groups[key] = map[int]string{}
		}
		groups[key][idx] = cand
		shardTargets[safeResolveText(cand)] = true
	}
	return standalone, groups, shardTargets
}

func sortedGGUFShardGroupKeys(groups map[ggufShardGroupKey]map[int]string) []ggufShardGroupKey {
	keys := make([]ggufShardGroupKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dirKey != keys[j].dirKey {
			return keys[i].dirKey < keys[j].dirKey
		}
		if keys[i].prefix != keys[j].prefix {
			return keys[i].prefix < keys[j].prefix
		}
		return keys[i].total < keys[j].total
	})
	return keys
}

func primaryGGUFShardPath(shards map[int]string) string {
	if p, has1 := shards[1]; has1 {
		return p
	}
	primaryIdx := -1
	for idx := range shards {
		if primaryIdx == -1 || idx < primaryIdx {
			primaryIdx = idx
		}
	}
	return shards[primaryIdx]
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

func inspectGGUFShardGroup(key ggufShardGroupKey, shards map[int]string) ggufInspectedEntry {
	primary := primaryGGUFShardPath(shards)
	shardFiles, totalSize, allReadable := collectGGUFShardFiles(key.total, shards)
	if !allReadable || shards[1] == "" || len(shards) != key.total {
		var sizeAny any
		if totalSize > 0 {
			sizeAny = totalSize
		}
		return ggufInspectedEntry{
			info: map[string]any{
				"path":       safeResolveText(primary),
				"name":       key.prefix,
				"size_bytes": sizeAny,
				"status":     "unavailable",
				"reason":     "split_gguf_incomplete",
			},
			files: shardFiles,
		}
	}
	res := inspectGGUFFile(primary, key.prefix)
	info := res.info
	if asString(info["status"]) == "available" {
		info["size_bytes"] = totalSize
		if res.hasSplitCount && res.splitCount != int64(key.total) {
			markSplitGGUFIncomplete(info)
		}
		return ggufInspectedEntry{info: info, files: shardFiles}
	}
	info["name"] = key.prefix
	var files []ggufFileSize
	if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
		files = []ggufFileSize{{path: safeResolveText(primary), size: sz}}
	}
	return ggufInspectedEntry{info: info, files: files}
}

func inspectGGUFEntriesDetailed(paths []string, skipSecondarySplit bool) []ggufInspectedEntry {
	standalone, groups, shardTargets := partitionGGUFEntries(paths)
	results := make([]ggufInspectedEntry, 0, len(standalone)+len(groups))
	for _, p := range standalone {
		resolved := safeResolveText(p)
		if shardTargets[resolved] {
			continue
		}
		res := inspectGGUFFile(p, "")
		if skipSecondarySplit && res.secondary {
			continue
		}
		info := res.info
		if asString(info["status"]) == "available" && res.hasSplitCount && res.splitCount > 1 {
			markSplitGGUFIncomplete(info)
		}
		var files []ggufFileSize
		if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
			files = []ggufFileSize{{path: resolved, size: sz}}
		}
		results = append(results, ggufInspectedEntry{info: info, files: files})
	}
	for _, key := range sortedGGUFShardGroupKeys(groups) {
		results = append(results, inspectGGUFShardGroup(key, groups[key]))
	}
	return results
}

func walkBoundedGGUFs(ctx context.Context, root string, maxDepth int, found map[string]bool) error {
	if _, err := os.Lstat(root); err != nil {
		return nil
	}
	rootReal, err := evidence.ResolvePathStrict(root)
	if err != nil {
		return nil
	}
	info, err := os.Stat(rootReal)
	if err != nil || !info.IsDir() {
		return nil
	}
	type queueItem struct {
		dir   string
		depth int
	}
	pending := []queueItem{{dir: rootReal, depth: 0}}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		cur := pending[0]
		pending = pending[1:]
		entries, err := os.ReadDir(cur.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			isSymlink := ent.Type()&os.ModeSymlink != 0
			isDir := !isSymlink && ent.IsDir()
			if isDir {
				if cur.depth < maxDepth && !strings.HasPrefix(name, ".") && !SkipDirectories[name] {
					pending = append(pending, queueItem{
						dir:   evidence.JoinRaw(cur.dir, name),
						depth: cur.depth + 1,
					})
				}
				continue
			}
			if strings.HasSuffix(strings.ToLower(name), ".gguf") {
				cand := evidence.JoinRaw(cur.dir, name)
				if !IsPolystrataAuxiliaryGGUF(cand) {
					found[cand] = true
				}
			}
		}
	}
	return nil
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

func discoverSingleModelPath(modelPath string) []map[string]any {
	prefix, _, total, ok := ParseGGUFShardFilename(filepath.Base(modelPath))
	if !ok {
		return InspectGGUFEntries([]string{modelPath})
	}
	matched := matchingGGUFShardSiblings(filepath.Dir(modelPath), prefix, total)
	if len(matched) == 0 {
		matched = []string{modelPath}
	}
	return InspectGGUFEntries(matched)
}

// DiscoverModels discovers GGUF models from roots (bounded BFS depth 4) or a single modelPath.
func DiscoverModels(ctx context.Context, roots []string, modelPath string) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if modelPath != "" {
		return discoverSingleModelPath(modelPath), nil
	}

	found := map[string]bool{}
	for _, root := range roots {
		if err := walkBoundedGGUFs(ctx, root, ModelScanDepth, found); err != nil {
			return nil, err
		}
	}
	paths := make([]string, 0, len(found))
	for p := range found {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return ggufEntryInfos(inspectGGUFEntriesDetailed(paths, true)), nil
}
