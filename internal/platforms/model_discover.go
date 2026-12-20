package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/store"
)

const (
	ggufMetaCacheLimit          = 512
	ggufMetaCacheVersion        = 4
	maxNinferDirectoryBytes     = uint64(16 * 1024 * 1024)
	ninferMagicPrefix           = "NINFER\x00"
	maxCustomTokenizerFileBytes = 2 << 20
	maxCustomTokenizerModules   = 16
)

// GGUFMetaStore aliases *store.WorkspaceDB.
type GGUFMetaStore = *store.WorkspaceDB
type ggufMetaStoreCtxKey struct{}

// WithGGUFMetaStore attaches a persistent WorkspaceDB metadata cache to ctx.
func WithGGUFMetaStore(ctx context.Context, s GGUFMetaStore) context.Context {
	if s == nil {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ggufMetaStoreCtxKey{}, s)
}

type (
	ggufMetaCacheKey struct {
		version       int
		path          string
		size, modTime int64
	}
	ggufMetaCacheValue struct {
		meta        map[string]any
		tensorCount int64
		hasTensor   bool
		err         error
	}
	ggufMetaInflight struct {
		done chan struct{}
		val  ggufMetaCacheValue
	}
	ggufFileSize struct {
		path string
		size int64
	}
	ggufKVArch      struct{ blockCount, headCountKV, headDim, kvElementsPerToken int64 }
	ggufFileInspect struct {
		info                     map[string]any
		splitCount               int64
		hasSplitCount, secondary bool
	}
	ggufInspectedEntry struct {
		info  map[string]any
		files []ggufFileSize
	}
)

var (
	ggufMetaCacheMu       sync.Mutex
	ggufMetaCacheByKey    = map[ggufMetaCacheKey]ggufMetaCacheValue{}
	ggufMetaCacheInflight = map[ggufMetaCacheKey]*ggufMetaInflight{}
	ggufShardRE           = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
	ggufStringKeys        = []string{"general.name", "general.architecture", "tokenizer.chat_template", "tokenizer.chat_template.default"}
	hfQuantMethods        = stringSet("awq", "awq_marlin", "bitsandbytes", "compressed-tensors", "eetq", "exl2", "fbgemm_fp8", "fp8", "gptq", "gptq_marlin", "hqq", "marlin", "modelopt", "quark", "smoothquant")
	pyIdentRE             = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	applyChatTplDefRE     = regexp.MustCompile(`(?m)^\s*def\s+apply_chat_template\s*\(`)
	relFromModuleRE       = regexp.MustCompile(`(?m)^\s*from\s+\.([A-Za-z_][A-Za-z0-9_]*)\s+import\b`)
	relFromDotImportRE    = regexp.MustCompile(`(?m)^\s*from\s+\.\s+import\s+([A-Za-z0-9_,\s]+)`)
	nonKVLayerTokens      = []string{"linear", "mamba", "deltanet", "delta_net", "ssm", "conv", "rwkv", "recurrent"}
)

func ClearGGUFMemoryCache() {
	ggufMetaCacheMu.Lock()
	clear(ggufMetaCacheByKey)
	ggufMetaCacheMu.Unlock()
}

func verifyReadableFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

func readCachedGGUFMetadataCtx(ctx context.Context, path, resolved string, info os.FileInfo) (map[string]any, int64, bool, error) {
	key := ggufMetaCacheKey{ggufMetaCacheVersion, firstNonBlankText(resolved, path), info.Size(), info.ModTime().UnixNano()}
	ggufMetaCacheMu.Lock()
	if cached, ok := ggufMetaCacheByKey[key]; ok {
		ggufMetaCacheMu.Unlock()
		if err := verifyReadableFile(path); err != nil {
			return nil, 0, false, err
		}
		return cloneMap(cached.meta), cached.tensorCount, cached.hasTensor, nil
	}
	if flight, ok := ggufMetaCacheInflight[key]; ok {
		ggufMetaCacheMu.Unlock()
		<-flight.done
		return cloneMap(flight.val.meta), flight.val.tensorCount, flight.val.hasTensor, flight.val.err
	}
	flight := &ggufMetaInflight{done: make(chan struct{})}
	ggufMetaCacheInflight[key] = flight
	ggufMetaCacheMu.Unlock()

	var meta map[string]any
	var tc int64
	var hasTC, dbHit bool
	var err error
	var metaStore GGUFMetaStore
	if ctx != nil {
		metaStore, _ = ctx.Value(ggufMetaStoreCtxKey{}).(GGUFMetaStore)
	}
	if metaStore != nil {
		if row, ok, dbErr := metaStore.GetModelMeta(ctx, key.path, key.size, key.modTime, key.version); dbErr == nil && ok {
			if parsed, decErr := canonicaljson.ParseStrict([]byte(row.MetadataJSON)); decErr == nil {
				if m, ok := parsed.(map[string]any); ok {
					dbHit = true
					if err = verifyReadableFile(path); err == nil {
						meta, tc, hasTC = m, row.TensorCount, row.HasTensorCount
					}
				}
			}
		}
	}
	if !dbHit {
		readCtx := ctx
		if readCtx == nil {
			readCtx = context.Background()
		}
		meta, tc, hasTC, err = config.ReadGGUFMetadataWithTensorCount(readCtx, path)
		if err == nil && metaStore != nil {
			if raw, mErr := json.Marshal(meta); mErr == nil {
				arch, ctxLenAny, ftAny, _ := parseGGUFMetadataFields(meta)
				_ = metaStore.UpsertModelMeta(readCtx, store.ModelMetaRow{
					ModelPath: key.path, SizeBytes: key.size, MTimeNS: key.modTime, CacheVersion: key.version,
					Format: "gguf", DisplayName: asString(meta["general.name"]), Architecture: asString(arch),
					TensorCount: tc, HasTensorCount: hasTC, MetadataJSON: string(raw),
					ContextLength: optPosInt64Ptr(ctxLenAny), FileType: optInt64Ptr(ftAny),
				})
			}
		}
	}
	val := ggufMetaCacheValue{cloneMap(meta), tc, hasTC, err}
	flight.val = val
	ggufMetaCacheMu.Lock()
	delete(ggufMetaCacheInflight, key)
	if err == nil {
		if len(ggufMetaCacheByKey) >= ggufMetaCacheLimit {
			clear(ggufMetaCacheByKey)
		}
		ggufMetaCacheByKey[key] = val
	}
	ggufMetaCacheMu.Unlock()
	close(flight.done)
	return meta, tc, hasTC, err
}

// ParseGGUFShardFilename parses *-NNNNN-of-MMMMM.gguf filenames (1-based index, total >= 2).
func ParseGGUFShardFilename(name string) (string, int, int, bool) {
	if m := ggufShardRE.FindStringSubmatch(name); len(m) == 4 {
		idx, e1 := strconv.Atoi(m[2])
		tot, e2 := strconv.Atoi(m[3])
		if e1 == nil && e2 == nil && tot >= 2 && idx >= 1 && idx <= tot {
			return m[1], idx, tot, true
		}
	}
	return "", 0, 0, false
}

func collectGGUFShardFiles(total int, shards map[int]string) ([]ggufFileSize, int64, bool) {
	var totalSize int64
	var files []ggufFileSize
	allOK := true
	for idx := 1; idx <= total; idx++ {
		if sp, exists := shards[idx]; !exists {
			allOK = false
		} else if st, err := os.Stat(sp); err != nil || !st.Mode().IsRegular() {
			allOK = false
		} else {
			totalSize, files = totalSize+st.Size(), append(files, ggufFileSize{safeResolveText(sp), st.Size()})
		}
	}
	return files, totalSize, allOK
}

func matchingGGUFShardSiblings(parent, prefix string, total int) []string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	suffix, matched := fmt.Sprintf("-of-%05d.gguf", total), []string(nil)
	for _, ent := range entries {
		if p, _, t, ok := ParseGGUFShardFilename(ent.Name()); ok && p == prefix && t == total && strings.HasSuffix(strings.ToLower(ent.Name()), suffix) {
			matched = append(matched, evidence.JoinRaw(parent, ent.Name()))
		}
	}
	sort.Strings(matched)
	return matched
}

// HasCompleteGGUFShards reports whether modelPath satisfies split GGUF completeness.
func HasCompleteGGUFShards(modelPath string, meta map[string]any) bool {
	if config.IsSecondarySplitGGUFMetadata(meta) {
		return false
	}
	splitCount, hasSplit := strictInt(meta["split.count"])
	prefix, idx, total, isShard := ParseGGUFShardFilename(filepath.Base(modelPath))
	if !isShard {
		return !hasSplit || splitCount <= 1
	}
	if idx != 1 || (hasSplit && splitCount != int64(total)) {
		return false
	}
	shards := map[int]string{}
	for _, cand := range matchingGGUFShardSiblings(filepath.Dir(modelPath), prefix, total) {
		if p, i, t, ok := ParseGGUFShardFilename(filepath.Base(cand)); ok && p == prefix && t == total {
			shards[i] = cand
		}
	}
	if shards[1] == "" || len(shards) != total {
		return false
	}
	_, _, ok := collectGGUFShardFiles(total, shards)
	return ok
}

// IsPolystrataAuxiliaryGGUF reports whether path is a PolyStrata/Strata MTP draft or pack GGUF.
func IsPolystrataAuxiliaryGGUF(path string) bool {
	if strings.ToLower(filepath.Base(filepath.Dir(path))) == "mtp" && strings.HasPrefix(strings.ToLower(filepath.Base(path)), "mtp-") {
		return true
	}
	parts := strings.FieldsFunc(strings.ToLower(filepath.ToSlash(path)), func(r rune) bool { return r == '/' })
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == "packs" && i+1 < len(parts)-1 && parts[i+1] == "inferyard-gguf" {
			return true
		}
		if parts[i] != "polystrata-data" && parts[i] != "strata-data" {
			continue
		}
		if (i+1 < len(parts)-1 && parts[i+1] == "packs") || slices.ContainsFunc(parts[i+1:len(parts)-1], func(p string) bool { return p == "mtp" || strings.HasPrefix(p, "mtp-") }) {
			return true
		}
	}
	return false
}

func safeResolveText(path string) string {
	if r, err := evidence.ResolvePath(path); err == nil && r != "" {
		return r
	}
	if a, err := evidence.AbsolutePreserveLinks(path); err == nil && a != "" {
		return a
	}
	return path
}

func pathStem(p string) string {
	base := filepath.Base(p)
	if ext := filepath.Ext(base); ext != "" && len(ext) < len(base) {
		return base[:len(base)-len(ext)]
	}
	return base
}

func parseGGUFMetadataFields(meta map[string]any) (arch, ctxLen, fileType any, err error) {
	for _, k := range ggufStringKeys {
		if v := meta[k]; v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, nil, nil, errors.New("invalid_gguf_metadata_type")
			}
		}
	}
	if raw, ok := meta["general.architecture"].(string); ok {
		arch = raw
		if rawCtx := meta[raw+".context_length"]; rawCtx != nil {
			if n, okI := strictInt(rawCtx); !okI || n < 1 {
				return nil, nil, nil, errors.New("invalid_gguf_context_length")
			} else {
				ctxLen = n
			}
		}
	}
	if raw := meta["general.file_type"]; raw != nil {
		if n, okI := strictInt(raw); !okI || n < 0 {
			return nil, nil, nil, errors.New("invalid_gguf_file_type")
		} else {
			fileType = n
		}
	}
	return
}

func markSplitGGUFIncomplete(info map[string]any) {
	info["status"], info["reason"] = "unavailable", "split_gguf_incomplete"
	delete(info, "chat_template_available")
}

func inspectGGUFFileCtx(ctx context.Context, path, fallbackName string) ggufFileInspect {
	resolved := safeResolveText(path)
	fail := func() ggufFileInspect {
		return ggufFileInspect{info: map[string]any{"path": resolved, "status": "unavailable", "reason": "invalid_or_unreadable_gguf"}}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fail()
	}
	meta, tc, hasTC, err := readCachedGGUFMetadataCtx(ctx, path, resolved, info)
	if err != nil {
		return fail()
	}
	arch, ctxLen, fileType, err := parseGGUFMetadataFields(meta)
	if err != nil {
		return fail()
	}
	splitCount, hasSplitCount := strictInt(meta["split.count"])
	var tensorPtr *int64
	if hasTC {
		tensorPtr = &tc
	}
	base := map[string]any{
		"path": resolved, "name": firstNonBlankText(meta["general.name"], fallbackName, pathStem(path)),
		"size_bytes": info.Size(), "architecture": arch, "context_length": ctxLen, "file_type": fileType,
	}
	applyKVArchFields(base, parseGGUFKVArch(meta, asString(arch)))
	if config.IsAuxiliaryGGUF(path, meta, tensorPtr) || (resolved != path && config.IsAuxiliaryGGUF(resolved, meta, tensorPtr)) {
		base["status"], base["reason"] = "unavailable", "auxiliary_gguf_not_standalone"
		return ggufFileInspect{base, splitCount, hasSplitCount, false}
	}
	if config.IsSecondarySplitGGUFMetadata(meta) {
		markSplitGGUFIncomplete(base)
		return ggufFileInspect{base, splitCount, hasSplitCount, true}
	}
	base["status"], base["chat_template_available"] = "available", asString(meta["tokenizer.chat_template"]) != "" || asString(meta["tokenizer.chat_template.default"]) != ""
	return ggufFileInspect{base, splitCount, hasSplitCount, false}
}

func inspectGGUFEntriesDetailedCtx(ctx context.Context, paths []string, skipSecondarySplit bool) []ggufInspectedEntry {
	type shardKey struct {
		dir, prefix string
		total       int
	}
	var standalone []string
	groups, shardTargets := map[shardKey]map[int]string{}, map[string]bool{}
	for _, cand := range paths {
		if prefix, idx, total, ok := ParseGGUFShardFilename(filepath.Base(cand)); ok {
			k := shardKey{safeResolveText(filepath.Dir(cand)), prefix, total}
			if groups[k] == nil {
				groups[k] = map[int]string{}
			}
			groups[k][idx], shardTargets[safeResolveText(cand)] = cand, true
		} else {
			standalone = append(standalone, cand)
		}
	}
	compTargets, compByPath := map[string]bool{}, make(map[string]config.ResolvedModelCompanions, len(standalone))
	for _, p := range standalone {
		comp := config.ResolveModelCompanions(p)
		compByPath[p] = comp
		for _, cp := range append(append([]string(nil), comp.PresentPaths...), comp.RawPaths...) {
			compTargets[safeResolveText(cp)] = true
		}
	}
	type sItem struct {
		path, resolved string
		comp           config.ResolvedModelCompanions
	}
	var filtered []sItem
	for _, p := range standalone {
		if r := safeResolveText(p); !shardTargets[r] && !compTargets[r] {
			filtered = append(filtered, sItem{p, r, compByPath[p]})
		}
	}
	gKeys := make([]shardKey, 0, len(groups))
	for k := range groups {
		gKeys = append(gKeys, k)
	}
	sort.Slice(gKeys, func(i, j int) bool {
		if gKeys[i].dir != gKeys[j].dir {
			return gKeys[i].dir < gKeys[j].dir
		}
		return gKeys[i].prefix < gKeys[j].prefix || (gKeys[i].prefix == gKeys[j].prefix && gKeys[i].total < gKeys[j].total)
	})
	totalWork := len(filtered) + len(gKeys)
	if totalWork == 0 {
		return []ggufInspectedEntry{}
	}
	slots, keep := make([]ggufInspectedEntry, totalWork), make([]bool, totalWork)
	work := func(idx int) {
		if idx < len(filtered) {
			it := filtered[idx]
			res := inspectGGUFFileCtx(ctx, it.path, "")
			if skipSecondarySplit && res.secondary {
				return
			}
			info := res.info
			if asString(info["status"]) == "available" && res.hasSplitCount && res.splitCount > 1 {
				markSplitGGUFIncomplete(info)
			}
			var files []ggufFileSize
			if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
				files = []ggufFileSize{{it.resolved, sz}}
			}
			if len(it.comp.Declared) > 0 {
				if it.comp.HasMissingPLE() {
					info["status"], info["reason"] = "unavailable", "ple_companion_missing"
					delete(info, "chat_template_available")
				} else if asString(info["status"]) == "available" && len(it.comp.PresentPaths) > 0 {
					seen, total := map[string]bool{it.resolved: true}, asInt64Default(info["size_bytes"], 0)
					for _, cp := range it.comp.PresentPaths {
						if k := safeResolveText(cp); !seen[k] {
							seen[k] = true
							if st, err := os.Stat(cp); err == nil && st.Mode().IsRegular() {
								total, files = total+st.Size(), append(files, ggufFileSize{k, st.Size()})
							}
						}
					}
					info["size_bytes"] = total
				}
			}
			slots[idx], keep[idx] = ggufInspectedEntry{info, files}, true
			return
		}
		k := gKeys[idx-len(filtered)]
		shards, primary := groups[k], groups[k][1]
		for i := 2; primary == "" && i <= k.total; i++ {
			primary = shards[i]
		}
		sFiles, totSz, allOK := collectGGUFShardFiles(k.total, shards)
		if !allOK || shards[1] == "" || len(shards) != k.total {
			var szAny any
			if totSz > 0 {
				szAny = totSz
			}
			slots[idx], keep[idx] = ggufInspectedEntry{map[string]any{"path": safeResolveText(primary), "name": k.prefix, "size_bytes": szAny, "status": "unavailable", "reason": "split_gguf_incomplete"}, sFiles}, true
			return
		}
		res := inspectGGUFFileCtx(ctx, primary, k.prefix)
		info := res.info
		if asString(info["status"]) == "available" {
			info["size_bytes"] = totSz
			if res.hasSplitCount && res.splitCount != int64(k.total) {
				markSplitGGUFIncomplete(info)
			}
			slots[idx], keep[idx] = ggufInspectedEntry{info, sFiles}, true
			return
		}
		info["name"] = k.prefix
		var files []ggufFileSize
		if sz, ok := strictInt(info["size_bytes"]); ok && sz > 0 {
			files = []ggufFileSize{{safeResolveText(primary), sz}}
		}
		slots[idx], keep[idx] = ggufInspectedEntry{info, files}, true
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(totalWork, min(max(runtime.GOMAXPROCS(0), 1), 8)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := int(next.Add(1) - 1); i < totalWork; i = int(next.Add(1) - 1) {
				work(i)
			}
		}()
	}
	wg.Wait()
	results := make([]ggufInspectedEntry, 0, totalWork)
	for i := range totalWork {
		if keep[i] {
			results = append(results, slots[i])
		}
	}
	return results
}

// DiscoverModels discovers GGUF models from roots (bounded BFS depth 4) or a single modelPath.
func DiscoverModels(ctx context.Context, roots []string, modelPath string) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var paths []string
	skipSecondary := false
	if modelPath != "" {
		paths = []string{modelPath}
		if prefix, _, total, ok := ParseGGUFShardFilename(filepath.Base(modelPath)); ok {
			if sibs := matchingGGUFShardSiblings(filepath.Dir(modelPath), prefix, total); len(sibs) > 0 {
				paths = sibs
			}
		}
	} else {
		skipSecondary = true
		found := map[string]bool{}
		for _, root := range roots {
			_ = walkBounded(ctx, root, ModelScanDepth, func(w walkedDir) error {
				for _, ent := range w.files {
					if strings.HasSuffix(strings.ToLower(ent.Name()), ".gguf") {
						if cand := evidence.JoinRaw(w.currentDir, ent.Name()); !IsPolystrataAuxiliaryGGUF(cand) {
							found[cand] = true
						}
					}
				}
				return nil
			})
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		for p := range found {
			paths = append(paths, p)
		}
		sort.Strings(paths)
	}
	entries := inspectGGUFEntriesDetailedCtx(ctx, paths, skipSecondary)
	out := make([]map[string]any, len(entries))
	for i, e := range entries {
		out[i] = e.info
	}
	return out, nil
}

// --- KV-cache architecture parsing (GGUF & HuggingFace config.json) ---

type kvIntField struct {
	scalar            int64
	isScalar, isSlice bool
	slice             []int64
}

func positiveStrictInt(v any) (int64, bool) { n, ok := strictInt(v); return n, ok && n > 0 }

func parseKVIntField(v any) kvIntField {
	if n, ok := positiveStrictInt(v); ok {
		return kvIntField{scalar: n, isScalar: true}
	}
	var vals []int64
	switch xs := v.(type) {
	case []any:
		for _, item := range xs {
			if n, ok := strictInt(item); !ok || n < 0 {
				return kvIntField{}
			} else {
				vals = append(vals, n)
			}
		}
	case []int64:
		vals = xs
	case []int:
		for _, n := range xs {
			vals = append(vals, int64(n))
		}
	case []uint32:
		for _, n := range xs {
			vals = append(vals, int64(n))
		}
	case []uint64:
		for _, n := range xs {
			if n > math.MaxInt64 {
				return kvIntField{}
			}
			vals = append(vals, int64(n))
		}
	default:
		return kvIntField{}
	}
	hasPos := false
	for _, n := range vals {
		if n < 0 {
			return kvIntField{}
		}
		hasPos = hasPos || n > 0
	}
	if hasPos {
		return kvIntField{slice: vals, isSlice: true}
	}
	return kvIntField{}
}

func (f kvIntField) present() bool { return f.isScalar || f.isSlice }
func (f kvIntField) hasZero() bool { return f.isSlice && slices.Contains(f.slice, 0) }
func (f kvIntField) at(i int) (int64, bool) {
	if f.isScalar {
		return f.scalar, true
	}
	if f.isSlice && i >= 0 && i < len(f.slice) {
		return f.slice[i], true
	}
	return 0, false
}
func (f kvIntField) positiveMean() (int64, bool) {
	if f.isScalar {
		return f.scalar, true
	}
	var sum, denom int64
	for _, n := range f.slice {
		if n > 0 {
			sum, denom = sum+n, denom+1
		}
	}
	if sum <= 0 {
		return 0, false
	}
	return max(int64(1), int64(math.Round(float64(sum)/float64(denom)))), true
}

func sumKVLayerElements(numLayers int, interval int64, kvF kvIntField, layerTypes []string, hasZero, hasDim bool, dimSum func(int) int64) (int64, bool) {
	var total int64
	if len(layerTypes) > 0 {
		for i, rawLT := range layerTypes {
			lt := strings.ToLower(strings.TrimSpace(rawLT))
			if strings.Contains(lt, "attention") && !slices.ContainsFunc(nonKVLayerTokens, func(b string) bool { return strings.Contains(lt, b) }) {
				if h, ok := kvF.at(i); ok && h > 0 {
					total += h * dimSum(i)
				}
			}
		}
		return total, total > 0
	}
	applyInt := interval > 1 && !hasZero
	for i := range numLayers {
		if !applyInt || (int64(i)+1)%interval == 0 {
			if h, ok := kvF.at(i); ok && h > 0 {
				total += h * dimSum(i)
			}
		}
	}
	if total > 0 {
		return total, true
	}
	return 0, !((applyInt || hasZero) && hasDim)
}

func parseGGUFKVArch(meta map[string]any, arch string) ggufKVArch {
	if arch == "" || meta == nil {
		return ggufKVArch{}
	}
	var out ggufKVArch
	bc, hasBC := positiveStrictInt(meta[arch+".block_count"])
	if hasBC {
		out.blockCount = bc
	}
	kvF, attnF := parseKVIntField(meta[arch+".attention.head_count_kv"]), parseKVIntField(meta[arch+".attention.head_count"])
	if !kvF.present() {
		kvF = attnF
	}
	out.headCountKV, _ = kvF.positiveMean()
	keyF, valF := parseKVIntField(meta[arch+".attention.key_length"]), parseKVIntField(meta[arch+".attention.value_length"])
	embLen, hasEmb := positiveStrictInt(meta[arch+".embedding_length"])
	keyM, hasK := keyF.positiveMean()
	valM, hasV := valF.positiveMean()
	var fallback int64
	switch {
	case hasK && hasV:
		out.headDim = (keyM + valM) / 2
	case hasK:
		out.headDim = keyM
	case hasV:
		out.headDim = valM
	default:
		if am, ok := attnF.positiveMean(); hasEmb && ok && embLen/am > 0 {
			fallback, out.headDim = embLen/am, embLen/am
		}
	}
	if !kvF.present() {
		return out
	}
	dimSum := func(i int) int64 {
		switch {
		case keyF.present() && valF.present():
			if k, okK := keyF.at(i); okK {
				if v, okV := valF.at(i); okV && (k > 0 || v > 0) {
					return k + v
				}
			}
		case keyF.present():
			if k, ok := keyF.at(i); ok && k > 0 {
				return 2 * k
			}
		case valF.present():
			if v, ok := valF.at(i); ok && v > 0 {
				return 2 * v
			}
		default:
			if hasEmb {
				if h, ok := attnF.at(i); ok && h > 0 && embLen/h > 0 {
					return 2 * (embLen / h)
				}
			}
			if fallback > 0 {
				return 2 * fallback
			}
		}
		return 0
	}
	interval, _ := positiveStrictInt(meta[arch+".full_attention_interval"])
	numLayers := int(bc)
	for _, sl := range [][]int64{kvF.slice, keyF.slice, valF.slice, attnF.slice} {
		if len(sl) > 0 {
			numLayers = len(sl)
			break
		}
	}
	if !kvF.isSlice && !keyF.isSlice && !valF.isSlice && (keyF.present() || valF.present() || !attnF.isSlice) && !hasBC {
		return out
	}
	total, valid := sumKVLayerElements(numLayers, interval, kvF, nil, kvF.hasZero() || keyF.hasZero() || valF.hasZero(), keyF.present() || valF.present() || fallback > 0, dimSum)
	if !valid {
		return ggufKVArch{}
	}
	out.kvElementsPerToken = total
	return out
}

func extractConfigKVArch(data any) ggufKVArch {
	m := asMap(data)
	if m == nil {
		return ggufKVArch{}
	}
	textCfg := asMap(m["text_config"])
	first := func(k string) any {
		if v := m[k]; v != nil {
			return v
		}
		return textCfg[k]
	}
	var out ggufKVArch
	bc, hasBC := positiveStrictInt(first("num_hidden_layers"))
	if hasBC {
		out.blockCount = bc
	}
	kvF, attnF := parseKVIntField(first("num_key_value_heads")), parseKVIntField(first("num_attention_heads"))
	if !kvF.present() {
		kvF = attnF
	}
	kvM, hasKV := kvF.positiveMean()
	out.headCountKV = kvM
	hdF := parseKVIntField(first("head_dim"))
	hd, hasHD := hdF.positiveMean()
	if !hasHD {
		if hs, okHS := positiveStrictInt(first("hidden_size")); okHS {
			if am, okA := attnF.positiveMean(); okA && hs/am > 0 {
				hd, hasHD = hs/am, true
			}
		}
	}
	out.headDim = hd
	if !hasKV || !hasHD {
		return out
	}
	var layerTypes []string
	if raw := asStringSlice(first("layer_types")); len(raw) > 0 && (!hasBC || int64(len(raw)) == bc) &&
		!slices.ContainsFunc(raw, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		layerTypes = raw
	}
	if len(layerTypes) == 0 && !kvF.isSlice && !hasBC {
		return out
	}
	numLayers := int(bc)
	if kvF.isSlice {
		numLayers = len(kvF.slice)
	}
	interval, _ := positiveStrictInt(first("full_attention_interval"))
	dimSum := func(i int) int64 {
		if hdF.isSlice {
			if d, ok := hdF.at(i); ok && d > 0 {
				return 2 * d
			}
			return 0
		}
		return 2 * hd
	}
	total, valid := sumKVLayerElements(numLayers, interval, kvF, layerTypes, kvF.hasZero() || hdF.hasZero(), true, dimSum)
	if !valid {
		return ggufKVArch{}
	}
	out.kvElementsPerToken = total
	return out
}

func applyKVArchFields(dst map[string]any, kv ggufKVArch) {
	if dst == nil {
		return
	}
	for k, v := range map[string]int64{"block_count": kv.blockCount, "head_count_kv": kv.headCountKV, "head_dim": kv.headDim, "kv_elements_per_token": kv.kvElementsPerToken} {
		if v > 0 {
			dst[k] = v
		}
	}
}

func applyKVArchToModel(m *ScannedModel, kv ggufKVArch) {
	if kv.blockCount > 0 {
		m.BlockCount = ptrOf(kv.blockCount)
	}
	if kv.headCountKV > 0 {
		m.HeadCountKV = ptrOf(kv.headCountKV)
	}
	if kv.headDim > 0 {
		m.HeadDim = ptrOf(kv.headDim)
	}
	if kv.kvElementsPerToken > 0 {
		m.KVElementsPerToken = ptrOf(kv.kvElementsPerToken)
	}
}

// --- Non-GGUF formats (.ninfer, HuggingFace/MLX directory models, custom tokenizers) ---

func firstNonBlankText(values ...any) string {
	for _, raw := range values {
		if s, ok := raw.(string); ok {
			if t := strings.TrimSpace(s); t != "" {
				return t
			}
		}
	}
	return ""
}

func truthyStringField(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		if s := string(x); s != "" && s != "0" {
			return s
		}
	}
	return ""
}

func decodeJSONValueBytes(raw []byte) (any, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val, trailing any
	if dec.Decode(&val) != nil || dec.Decode(&trailing) != io.EOF {
		return nil, false
	}
	return val, true
}

func decodeJSONObjectBytes(raw []byte) (map[string]any, bool) {
	val, ok := decodeJSONValueBytes(raw)
	m, okM := val.(map[string]any)
	return m, ok && okM && m != nil
}

func decodeJSONValueFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return decodeJSONValueBytes(raw)
}

func optStrPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}
func optInt64Ptr(v any) *int64 {
	if n, ok := strictInt(v); ok && n >= 0 {
		return &n
	}
	return nil
}
func optPosInt64Ptr(v any) *int64 {
	if n, ok := strictInt(v); ok && n > 0 {
		return &n
	}
	return nil
}

func extractConfigSummary(data any) (any, any) {
	m := asMap(data)
	if m == nil {
		return nil, nil
	}
	var arch any
	if mt := strings.TrimSpace(asString(m["model_type"])); mt != "" {
		arch = mt
	} else if arches, ok := m["architectures"].([]any); ok && len(arches) > 0 {
		if a0 := strings.TrimSpace(asString(arches[0])); a0 != "" {
			arch = a0
		}
	}
	tc := asMap(m["text_config"])
	for _, c := range []any{m["max_position_embeddings"], tc["max_position_embeddings"], tc["model_max_length"], m["model_max_length"]} {
		if n, ok := strictInt(c); ok && n > 0 {
			return arch, n
		}
	}
	return arch, nil
}

func readDirectoryConfigDetails(configPath string, hasSafetensors, hasPytorchBin, hasQuantizeConfig bool) (any, any, ggufKVArch, string) {
	var data any
	if configPath != "" {
		data, _ = decodeJSONValueFile(configPath)
	}
	arch, ctxLen := extractConfigSummary(data)
	qm := func(sec any) string { return strings.ToLower(strings.TrimSpace(asString(asMap(sec)["quant_method"]))) }
	isMLX := func(sec any) bool {
		m := asMap(sec)
		_, okB := strictInt(m["bits"])
		_, okG := strictInt(m["group_size"])
		return m != nil && qm(m) == "" && okB && okG
	}
	quant := ""
	if m := asMap(data); m != nil && (hfQuantMethods[qm(m["quantization_config"])] || hfQuantMethods[qm(m["quantization"])] || hasQuantizeConfig) {
		quant = "hf_quant"
	} else if m != nil && hasSafetensors && (isMLX(m["quantization"]) || isMLX(m["quantization_config"])) {
		quant = "mlx"
	} else if hasQuantizeConfig {
		quant = "hf_quant"
	} else if hasPytorchBin && !hasSafetensors {
		quant = "pytorch_bin"
	}
	return arch, ctxLen, extractConfigKVArch(data), quant
}

func hasDirectoryChatTemplate(dir, tokenizerConfigPath, chatTemplatePath string) bool {
	var tokObj map[string]any
	if tokenizerConfigPath != "" {
		if dec, ok := decodeJSONValueFile(tokenizerConfigPath); ok {
			if m := asMap(dec); m != nil {
				if strings.TrimSpace(asString(m["chat_template"])) != "" {
					return true
				}
				tokObj = m
			}
		}
	}
	if chatTemplatePath != "" {
		if raw, err := os.ReadFile(chatTemplatePath); err == nil && utf8.Valid(raw) && strings.TrimSpace(string(raw)) != "" {
			return true
		}
	}
	if tokObj != nil {
		_, ok := ReadCustomTokenizerChatTemplate(dir, tokObj)
		return ok
	}
	return false
}

func scannedModelFromInfo(info map[string]any, stem, fmtName string) ScannedModel {
	out := ScannedModel{
		Path: asString(info["path"]), Name: asString(info["name"]), Format: fmtName,
		SizeBytes: optInt64Ptr(info["size_bytes"]), Architecture: optStrPtr(info["architecture"]),
		ContextLength: optPosInt64Ptr(info["context_length"]), FileType: optInt64Ptr(info["file_type"]),
		BlockCount: optPosInt64Ptr(info["block_count"]), HeadCountKV: optPosInt64Ptr(info["head_count_kv"]),
		HeadDim: optPosInt64Ptr(info["head_dim"]), KVElementsPerToken: optPosInt64Ptr(info["kv_elements_per_token"]),
	}
	if asString(info["status"]) == "available" {
		if out.Available, _ = info["chat_template_available"].(bool); !out.Available {
			out.Reason = strPtr("chat_template_unavailable")
		}
	} else {
		out.Name = firstNonBlankText(out.Name, stem)
		out.Reason = strPtr(firstNonBlankText(info["reason"], "invalid_or_unreadable_"+fmtName))
	}
	return out
}

// InspectNinferFile inspects one .ninfer v2/v3 container header without loading weight payloads.
func InspectNinferFile(path, fallbackName string) map[string]any {
	resolved := safeResolveText(path)
	fail := func() map[string]any {
		return map[string]any{"path": resolved, "status": "unavailable", "reason": "invalid_or_unreadable_ninfer"}
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return fail()
	}
	f, err := os.Open(path)
	if err != nil {
		return fail()
	}
	defer f.Close()
	var hdrBuf [32]byte
	n, err := io.ReadFull(f, hdrBuf[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return fail()
	}
	hdr := hdrBuf[:n]
	if len(hdr) < 16 || string(hdr[:7]) != ninferMagicPrefix || (hdr[7] != 2 && hdr[7] != 3) {
		return fail()
	}
	ver, hdrSize, length := hdr[7], int64(16), binary.LittleEndian.Uint64(hdr[8:16])
	if ver == 3 {
		hdrSize = 32
	}
	if int64(len(hdr)) < hdrSize || length == 0 || length > maxNinferDirectoryBytes || st.Size() < hdrSize || uint64(st.Size()-hdrSize) < length {
		return fail()
	}
	rawDir := make([]byte, length)
	if _, err := f.Seek(hdrSize, io.SeekStart); err != nil {
		return fail()
	}
	if _, err := io.ReadFull(f, rawDir); err != nil {
		return fail()
	}
	dir, ok := decodeJSONObjectBytes(rawDir)
	if !ok {
		return fail()
	}
	comps, identity, meta := asMap(dir["components"]), asMap(dir["identity"]), asMap(dir["metadata"])
	_, hasMTP := comps["mtp"]
	textCfg := asMap(comps["text"])["config"]
	arch, ctxLen := extractConfigSummary(textCfg)
	if arch == nil {
		if a := firstNonBlankText(identity["architecture"], identity["model_type"], meta["architecture"]); a != "" {
			arch = a
		}
	}
	var name any
	if nm := firstNonBlankText(meta["name"], meta["model_id"], identity["model_id"], fallbackName, pathStem(path)); nm != "" {
		name = nm
	}
	chatOK := strings.TrimSpace(asString(dir["chat_template"])) != ""
	for _, rawObj := range asMapSlice(dir["objects"]) {
		low := strings.ToLower(firstNonBlankText(truthyStringField(rawObj["name"]), truthyStringField(rawObj["id"])))
		if strings.HasPrefix(low, "mtp.") || strings.HasPrefix(low, "mtp/") || strings.HasPrefix(low, "component/mtp") {
			hasMTP = true
		}
		if rawObj["kind"] == "resource" {
			if b, okB := strictInt(rawObj["bytes"]); okB && b > 0 && (strings.HasSuffix(low, "chat_template.jinja") || strings.HasSuffix(low, "tokenizer_config.json")) {
				chatOK = true
			}
		}
	}
	out := map[string]any{
		"path": resolved, "name": name, "version": int(ver), "size_bytes": st.Size(),
		"architecture": arch, "context_length": ctxLen, "has_mtp": hasMTP, "status": "available", "chat_template_available": chatOK,
	}
	applyKVArchFields(out, extractConfigKVArch(textCfg))
	return out
}

// ReadCustomTokenizerChatTemplate freezes local custom Python tokenizer code implementing apply_chat_template.
func ReadCustomTokenizerChatTemplate(dir string, tokenizerCfg map[string]any) ([]byte, bool) {
	specs := autoTokenizerSpecs(tokenizerCfg)
	dirReal, err := evidence.ResolvePathStrict(dir)
	if len(specs) == 0 || err != nil {
		return nil, false
	}
	roots := []string{dirReal}
	if tokPath := evidence.JoinRaw(dir, "tokenizer_config.json"); fileio.ExistsLstat(tokPath) {
		if _, ok := resolveControlledFile(tokPath, roots); !ok {
			return nil, false
		}
	}
	modName, className, _ := parseLocalAutoMapSpec(specs[0])
	readFile := func(rel string) ([]byte, bool) {
		resolved, ok := resolveControlledFile(evidence.JoinRaw(dir, rel), roots)
		if !ok {
			return nil, false
		}
		if st, err := os.Stat(resolved); err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxCustomTokenizerFileBytes {
			return nil, false
		}
		raw, err := os.ReadFile(resolved)
		return raw, err == nil && utf8.Valid(raw)
	}
	relImports := func(src []byte) []string {
		seen, out := map[string]bool{}, []string{}
		add := func(n string) {
			if pyIdentRE.MatchString(n) && !seen[n] {
				seen[n], out = true, append(out, n)
			}
		}
		for _, m := range relFromModuleRE.FindAllSubmatch(src, -1) {
			add(string(m[1]))
		}
		for _, m := range relFromDotImportRE.FindAllSubmatch(src, -1) {
			for _, part := range strings.Split(string(m[1]), ",") {
				if f := strings.Fields(part); len(f) > 0 {
					add(f[0])
				}
			}
		}
		return out
	}
	entrySrc, ok := readFile(modName + ".py")
	if !ok || !applyChatTplDefRE.Match(entrySrc) {
		return nil, false
	}
	files := map[string][]byte{modName + ".py": entrySrc}
	for q := relImports(entrySrc); len(q) > 0; q = q[1:] {
		rel := q[0] + ".py"
		if _, seen := files[rel]; seen {
			continue
		}
		if len(files) >= maxCustomTokenizerModules {
			return nil, false
		}
		src, ok := readFile(rel)
		if !ok {
			return nil, false
		}
		files[rel], q = src, append(q, relImports(src)...)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	buf.WriteString("# inferyard:custom-tokenizer-chat-template\n# auto_map.AutoTokenizer: " + modName + "." + className + "\n")
	for _, name := range names {
		buf.WriteString("# file: " + name + "\n")
		buf.Write(files[name])
		if !bytes.HasSuffix(files[name], []byte("\n")) {
			buf.WriteByte('\n')
		}
	}
	return buf.Bytes(), true
}

func parseLocalAutoMapSpec(spec string) (string, string, bool) {
	mod, cls, ok := strings.Cut(spec, ".")
	if !ok || strings.Contains(spec, "--") || strings.Contains(cls, ".") || !pyIdentRE.MatchString(mod) || !pyIdentRE.MatchString(cls) {
		return "", "", false
	}
	return mod, cls, true
}

func autoTokenizerSpecs(tokenizerCfg map[string]any) []string {
	raw := tokenizerCfg["auto_map"]
	if am, ok := raw.(map[string]any); ok {
		raw = am["AutoTokenizer"]
	}
	switch v := raw.(type) {
	case string:
		if s := strings.TrimSpace(v); s != "" {
			if _, _, ok := parseLocalAutoMapSpec(s); ok {
				return []string{s}
			}
		}
	case []any:
		var parsed []string
		for _, item := range v {
			if item == nil {
				continue
			}
			s, ok := item.(string)
			if s = strings.TrimSpace(s); !ok || s == "" {
				return nil
			}
			if _, _, ok := parseLocalAutoMapSpec(s); !ok {
				return nil
			}
			parsed = append(parsed, s)
		}
		if len(v) == 2 && len(parsed) == 2 {
			parsed[0], parsed[1] = parsed[1], parsed[0]
		}
		return parsed
	}
	return nil
}
