package platforms

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	ggufMetaCacheLimit, ggufMetaCacheVersion                      = 512, 4
	maxNinferDirectoryBytes                                uint64 = 16 * 1024 * 1024
	ninferMagicPrefix                                             = "NINFER\x00"
	maxCustomTokenizerFileBytes, maxCustomTokenizerModules        = 2 << 20, 16
)

type (
	GGUFMetaStore       = *store.WorkspaceDB
	ggufMetaStoreCtxKey struct{}
	ggufMetaCacheKey    struct {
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
	kvIntField struct {
		scalar            int64
		isScalar, isSlice bool
		slice             []int64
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

func WithGGUFMetaStore(ctx context.Context, s GGUFMetaStore) context.Context {
	return pick(s == nil, ctx, context.WithValue(ctxOrBg(ctx), ggufMetaStoreCtxKey{}, s))
}
func ClearGGUFMemoryCache() {
	withMu(&ggufMetaCacheMu, func() bool { clear(ggufMetaCacheByKey); return true })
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
	var (
		meta         map[string]any
		tc           int64
		hasTC, dbHit bool
		err          error
		metaStore    GGUFMetaStore
	)
	if ctx != nil {
		metaStore, _ = ctx.Value(ggufMetaStoreCtxKey{}).(GGUFMetaStore)
	}
	if metaStore != nil {
		if row, ok, dbErr := metaStore.GetModelMeta(ctx, key.path, key.size, key.modTime, key.version); dbErr == nil && ok {
			if parsed, decErr := canonicaljson.ParseStrict([]byte(row.MetadataJSON)); decErr == nil && asMap(parsed) != nil {
				dbHit = true
				if err = verifyReadableFile(path); err == nil {
					meta, tc, hasTC = asMap(parsed), row.TensorCount, row.HasTensorCount
				}
			}
		}
	}
	if !dbHit {
		readCtx := ctxOrBg(ctx)
		if meta, tc, hasTC, err = config.ReadGGUFMetadataWithTensorCount(readCtx, path); err == nil && metaStore != nil {
			if raw, mErr := json.Marshal(meta); mErr == nil {
				arch, ctxLenAny, ftAny, _ := parseGGUFMetadataFields(meta)
				_ = metaStore.UpsertModelMeta(readCtx, store.ModelMetaRow{ModelPath: key.path, SizeBytes: key.size, MTimeNS: key.modTime, CacheVersion: key.version, Format: "gguf", DisplayName: asString(meta["general.name"]), Architecture: asString(arch), TensorCount: tc, HasTensorCount: hasTC, MetadataJSON: string(raw), ContextLength: optPosInt64Ptr(ctxLenAny), FileType: optInt64Ptr(ftAny)})
			}
		}
	}
	val := ggufMetaCacheValue{cloneMap(meta), tc, hasTC, err}
	flight.val = val
	withMu(&ggufMetaCacheMu, func() bool {
		delete(ggufMetaCacheInflight, key)
		if err == nil {
			if len(ggufMetaCacheByKey) >= ggufMetaCacheLimit {
				clear(ggufMetaCacheByKey)
			}
			ggufMetaCacheByKey[key] = val
		}
		return true
	})
	close(flight.done)
	return meta, tc, hasTC, err
}
func ParseGGUFShardFilename(name string) (string, int, int, bool) {
	if m := ggufShardRE.FindStringSubmatch(name); len(m) == 4 {
		idx, e1 := strconv.Atoi(m[2])
		tot, e2 := strconv.Atoi(m[3])
		if cmp.Or(e1, e2) == nil && tot >= 2 && idx >= 1 && idx <= tot {
			return m[1], idx, tot, true
		}
	}
	return "", 0, 0, false
}
func collectGGUFShardFiles(total int, shards map[int]string) (files []ggufFileSize, totalSize int64, allOK bool) {
	allOK = true
	for idx := 1; idx <= total; idx++ {
		if sp, exists := shards[idx]; !exists {
			allOK = false
		} else if st, ok := isRegFile(sp); !ok {
			allOK = false
		} else {
			totalSize, files = totalSize+st.Size(), append(files, ggufFileSize{safeResolveText(sp), st.Size()})
		}
	}
	return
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
	slices.Sort(matched)
	return matched
}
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
	_, _, ok := collectGGUFShardFiles(total, shards)
	return shards[1] != "" && len(shards) == total && ok
}
func IsPolystrataAuxiliaryGGUF(path string) bool {
	if strings.ToLower(filepath.Base(filepath.Dir(path))) == "mtp" && strings.HasPrefix(strings.ToLower(filepath.Base(path)), "mtp-") {
		return true
	}
	parts := strings.FieldsFunc(strings.ToLower(filepath.ToSlash(path)), func(r rune) bool { return r == '/' })
	for i := 0; i < len(parts)-1; i++ {
		if (parts[i] == "packs" && i+1 < len(parts)-1 && parts[i+1] == "inferyard-gguf") ||
			((parts[i] == "polystrata-data" || parts[i] == "strata-data") && ((i+1 < len(parts)-1 && parts[i+1] == "packs") || slices.ContainsFunc(parts[i+1:len(parts)-1], func(p string) bool { return p == "mtp" || strings.HasPrefix(p, "mtp-") }))) {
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
	ext := filepath.Ext(base)
	return pick(ext != "" && len(ext) < len(base), base[:len(base)-len(ext)], base)
}
func parseGGUFMetadataFields(meta map[string]any) (arch, ctxLen, fileType any, err error) {
	for _, k := range ggufStringKeys {
		if v := meta[k]; v != nil {
			if _, ok := v.(string); !ok {
				return nil, nil, nil, errors.New("invalid_gguf_metadata_type")
			}
		}
	}
	if raw, ok := meta["general.architecture"].(string); ok {
		arch = raw
		if rawCtx := meta[raw+".context_length"]; rawCtx != nil {
			if n, ok := strictInt(rawCtx); !ok || n < 1 {
				return nil, nil, nil, errors.New("invalid_gguf_context_length")
			} else {
				ctxLen = n
			}
		}
	}
	if raw := meta["general.file_type"]; raw != nil {
		if n, ok := strictInt(raw); !ok || n < 0 {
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
	info, ok := isRegFile(path)
	if !ok {
		return fail()
	}
	meta, tc, hasTC, e1 := readCachedGGUFMetadataCtx(ctx, path, resolved, info)
	arch, ctxLen, fileType, e2 := parseGGUFMetadataFields(meta)
	if cmp.Or(e1, e2) != nil {
		return fail()
	}
	splitCount, hasSplitCount := strictInt(meta["split.count"])
	tensorPtr := pick(hasTC, &tc, nil)
	base := map[string]any{"path": resolved, "name": firstNonBlankText(meta["general.name"], fallbackName, pathStem(path)), "size_bytes": info.Size(), "architecture": arch, "context_length": ctxLen, "file_type": fileType}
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
	type sItem struct {
		path, resolved string
		comp           config.ResolvedModelCompanions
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
		for _, cp := range append(slices.Clone(comp.PresentPaths), comp.RawPaths...) {
			compTargets[safeResolveText(cp)] = true
		}
	}
	var filtered []sItem
	for _, p := range standalone {
		r := safeResolveText(p)
		filtered = appendIf(filtered, !shardTargets[r] && !compTargets[r], sItem{p, r, compByPath[p]})
	}
	gKeys := slices.SortedFunc(maps.Keys(groups), func(a, b shardKey) int {
		return cmp.Or(cmp.Compare(a.dir, b.dir), cmp.Compare(a.prefix, b.prefix), cmp.Compare(a.total, b.total))
	})
	totalWork := len(filtered) + len(gKeys)
	if totalWork == 0 {
		return []ggufInspectedEntry{}
	}
	slots, keep := make([]ggufInspectedEntry, totalWork), make([]bool, totalWork)
	singleFile := func(info map[string]any, p string) []ggufFileSize {
		sz, ok := strictInt(info["size_bytes"])
		return pick(ok && sz > 0, []ggufFileSize{{p, sz}}, nil)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(totalWork, min(max(runtime.GOMAXPROCS(0), 1), 8)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := int(next.Add(1) - 1); idx < totalWork; idx = int(next.Add(1) - 1) {
				if idx < len(filtered) {
					it := filtered[idx]
					res := inspectGGUFFileCtx(ctx, it.path, "")
					if skipSecondarySplit && res.secondary {
						continue
					}
					info := res.info
					if asString(info["status"]) == "available" && res.hasSplitCount && res.splitCount > 1 {
						markSplitGGUFIncomplete(info)
					}
					files := singleFile(info, it.resolved)
					if len(it.comp.Declared) > 0 {
						if it.comp.HasMissingPLE() {
							info["status"], info["reason"] = "unavailable", "ple_companion_missing"
							delete(info, "chat_template_available")
						} else if asString(info["status"]) == "available" && len(it.comp.PresentPaths) > 0 {
							seen, total := map[string]bool{it.resolved: true}, asInt64Default(info["size_bytes"], 0)
							for _, cp := range it.comp.PresentPaths {
								if k := safeResolveText(cp); !seen[k] {
									seen[k] = true
									if st, ok := isRegFile(cp); ok {
										total, files = total+st.Size(), append(files, ggufFileSize{k, st.Size()})
									}
								}
							}
							info["size_bytes"] = total
						}
					}
					slots[idx], keep[idx] = ggufInspectedEntry{info, files}, true
					continue
				}
				k := gKeys[idx-len(filtered)]
				shards, primary := groups[k], groups[k][1]
				for i := 2; primary == "" && i <= k.total; i++ {
					primary = shards[i]
				}
				sFiles, totSz, allOK := collectGGUFShardFiles(k.total, shards)
				if !allOK || shards[1] == "" || len(shards) != k.total {
					slots[idx], keep[idx] = ggufInspectedEntry{map[string]any{"path": safeResolveText(primary), "name": k.prefix, "size_bytes": posAny(totSz), "status": "unavailable", "reason": "split_gguf_incomplete"}, sFiles}, true
					continue
				}
				res := inspectGGUFFileCtx(ctx, primary, k.prefix)
				info := res.info
				if asString(info["status"]) == "available" {
					info["size_bytes"] = totSz
					if res.hasSplitCount && res.splitCount != int64(k.total) {
						markSplitGGUFIncomplete(info)
					}
					slots[idx], keep[idx] = ggufInspectedEntry{info, sFiles}, true
				} else {
					info["name"] = k.prefix
					slots[idx], keep[idx] = ggufInspectedEntry{info, singleFile(info, safeResolveText(primary))}, true
				}
			}
		}()
	}
	wg.Wait()
	results := make([]ggufInspectedEntry, 0, totalWork)
	for i := range totalWork {
		results = appendIf(results, keep[i], slots[i])
	}
	return results
}
func DiscoverModels(ctx context.Context, roots []string, modelPath string) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var paths []string
	if modelPath != "" {
		paths = []string{modelPath}
		if prefix, _, total, ok := ParseGGUFShardFilename(filepath.Base(modelPath)); ok {
			if sibs := matchingGGUFShardSiblings(filepath.Dir(modelPath), prefix, total); len(sibs) > 0 {
				paths = sibs
			}
		}
	} else {
		found := map[string]bool{}
		ollamaNames := map[string]string{}
		for _, root := range roots {
			isOllama := IsOllamaModelsDir(root)
			if isOllama {
				for _, cand := range DiscoverOllamaModels(ctx, root) {
					found[cand.BlobPath] = true
					ollamaNames[safeResolveText(cand.BlobPath)] = cand.DisplayName
				}
			}
			_ = walkBounded(ctx, root, ModelScanDepth, func(w walkedDir) error {
				if isOllama {
					base := pathBaseName(w.currentDir)
					if base == "manifests" || base == "blobs" {
						return nil
					}
				}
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
		paths = slices.Sorted(maps.Keys(found))
		out := mapSlice(inspectGGUFEntriesDetailedCtx(ctx, paths, true), func(e ggufInspectedEntry) map[string]any {
			if dn, ok := ollamaNames[safeResolveText(asString(e.info["path"]))]; ok && dn != "" {
				e.info["name"] = dn
			}
			return e.info
		})
		return out, nil
	}
	return mapSlice(inspectGGUFEntriesDetailedCtx(ctx, paths, modelPath == ""), func(e ggufInspectedEntry) map[string]any { return e.info }), nil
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
		vals = mapSlice(xs, func(n int) int64 { return int64(n) })
	case []uint32:
		vals = mapSlice(xs, func(n uint32) int64 { return int64(n) })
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
	if slices.ContainsFunc(vals, func(n int64) bool { return n < 0 }) || !slices.ContainsFunc(vals, func(n int64) bool { return n > 0 }) {
		return kvIntField{}
	}
	return kvIntField{slice: vals, isSlice: true}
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
	return pick(sum > 0, max(int64(1), int64(math.Round(float64(sum)/float64(max(denom, 1))))), int64(0)), sum > 0
}
func computeKVArch(bc int64, hasBC bool, kvF, attnF, keyF, valF kvIntField, embLen int64, hasEmb bool, interval int64, layerTypes []string, fromConfig bool) ggufKVArch {
	if !kvF.present() {
		kvF = attnF
	}
	kvM, hasKV := kvF.positiveMean()
	keyM, hasK := keyF.positiveMean()
	valM, hasV := valF.positiveMean()
	out := ggufKVArch{blockCount: pick(hasBC, bc, int64(0)), headCountKV: kvM}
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
	if fromConfig {
		if !hasKV || out.headDim == 0 || (len(layerTypes) == 0 && !kvF.isSlice && !hasBC) {
			return out
		}
	} else if !kvF.present() || (!kvF.isSlice && !keyF.isSlice && !valF.isSlice && (keyF.present() || valF.present() || !attnF.isSlice) && !hasBC) {
		return out
	}
	numLayers := pick(kvF.isSlice, len(kvF.slice), int(bc))
	if !fromConfig {
		numLayers = int(bc)
		for _, sl := range [][]int64{kvF.slice, keyF.slice, valF.slice, attnF.slice} {
			if len(sl) > 0 {
				numLayers = len(sl)
				break
			}
		}
	}
	dimSum := func(i int) int64 {
		switch {
		case keyF.present() && valF.present():
			k, okK := keyF.at(i)
			v, okV := valF.at(i)
			return pick(okK && okV && (k > 0 || v > 0), k+v, int64(0))
		case keyF.present():
			k, ok := keyF.at(i)
			return pick(ok && k > 0, 2*k, int64(0))
		case valF.present():
			v, ok := valF.at(i)
			return pick(ok && v > 0, 2*v, int64(0))
		default:
			if !fromConfig {
				if h, ok := attnF.at(i); hasEmb && ok && h > 0 && embLen/h > 0 {
					return 2 * (embLen / h)
				}
			}
			return 2 * fallback
		}
	}
	var total int64
	hasZero, hasDim := kvF.hasZero() || keyF.hasZero() || valF.hasZero(), fromConfig || keyF.present() || valF.present() || fallback > 0
	if len(layerTypes) > 0 {
		for i, rawLT := range layerTypes {
			if lt := strings.ToLower(strings.TrimSpace(rawLT)); strings.Contains(lt, "attention") && !slices.ContainsFunc(nonKVLayerTokens, func(b string) bool { return strings.Contains(lt, b) }) {
				if h, ok := kvF.at(i); ok && h > 0 {
					total += h * dimSum(i)
				}
			}
		}
		if total <= 0 {
			return ggufKVArch{}
		}
	} else {
		applyInt := interval > 1 && !hasZero
		for i := range numLayers {
			if !applyInt || (int64(i)+1)%interval == 0 {
				if h, ok := kvF.at(i); ok && h > 0 {
					total += h * dimSum(i)
				}
			}
		}
		if total <= 0 && (applyInt || hasZero) && hasDim {
			return ggufKVArch{}
		}
	}
	out.kvElementsPerToken = total
	return out
}
func parseGGUFKVArch(meta map[string]any, arch string) ggufKVArch {
	if arch == "" || meta == nil {
		return ggufKVArch{}
	}
	bc, hasBC := positiveStrictInt(meta[arch+".block_count"])
	embLen, hasEmb := positiveStrictInt(meta[arch+".embedding_length"])
	interval, _ := positiveStrictInt(meta[arch+".full_attention_interval"])
	return computeKVArch(bc, hasBC, parseKVIntField(meta[arch+".attention.head_count_kv"]), parseKVIntField(meta[arch+".attention.head_count"]), parseKVIntField(meta[arch+".attention.key_length"]), parseKVIntField(meta[arch+".attention.value_length"]), embLen, hasEmb, interval, nil, false)
}
func extractConfigKVArch(data any) ggufKVArch {
	m := asMap(data)
	if m == nil {
		return ggufKVArch{}
	}
	textCfg := asMap(m["text_config"])
	first := func(k string) any { return pick(m[k] != nil, m[k], textCfg[k]) }
	bc, hasBC := positiveStrictInt(first("num_hidden_layers"))
	hs, hasHS := positiveStrictInt(first("hidden_size"))
	interval, _ := positiveStrictInt(first("full_attention_interval"))
	var layerTypes []string
	if raw := asStringSlice(first("layer_types")); len(raw) > 0 && (!hasBC || int64(len(raw)) == bc) && !slices.ContainsFunc(raw, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		layerTypes = raw
	}
	return computeKVArch(bc, hasBC, parseKVIntField(first("num_key_value_heads")), parseKVIntField(first("num_attention_heads")), parseKVIntField(first("head_dim")), kvIntField{}, hs, hasHS, interval, layerTypes, true)
}
func applyKVArchFields(dst map[string]any, kv ggufKVArch) {
	if dst != nil {
		for k, v := range map[string]int64{"block_count": kv.blockCount, "head_count_kv": kv.headCountKV, "head_dim": kv.headDim, "kv_elements_per_token": kv.kvElementsPerToken} {
			setIf(dst, v > 0, k, v)
		}
	}
}
func applyKVArchToModel(m *ScannedModel, kv ggufKVArch) {
	m.BlockCount, m.HeadCountKV = pick(kv.blockCount > 0, ptrOf(kv.blockCount), m.BlockCount), pick(kv.headCountKV > 0, ptrOf(kv.headCountKV), m.HeadCountKV)
	m.HeadDim, m.KVElementsPerToken = pick(kv.headDim > 0, ptrOf(kv.headDim), m.HeadDim), pick(kv.kvElementsPerToken > 0, ptrOf(kv.kvElementsPerToken), m.KVElementsPerToken)
}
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
	if s, ok := v.(string); ok {
		return s
	}
	if n, ok := v.(json.Number); ok && string(n) != "" && string(n) != "0" {
		return string(n)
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
	return val, dec.Decode(&val) == nil && dec.Decode(&trailing) == io.EOF
}
func decodeJSONObjectBytes(raw []byte) (map[string]any, bool) {
	val, ok := decodeJSONValueBytes(raw)
	m := asMap(val)
	return m, ok && m != nil
}
func decodeJSONValueFile(path string) (any, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return decodeJSONValueBytes(raw)
}
func optStrPtr(v any) *string     { s, ok := v.(string); return pick(ok, &s, nil) }
func optInt64Ptr(v any) *int64    { n, ok := strictInt(v); return pick(ok && n >= 0, &n, nil) }
func optPosInt64Ptr(v any) *int64 { n, ok := strictInt(v); return pick(ok && n > 0, &n, nil) }
func extractConfigSummary(data any) (any, any) {
	m := asMap(data)
	if m == nil {
		return nil, nil
	}
	var arch any
	if mt := strings.TrimSpace(asString(m["model_type"])); mt != "" {
		arch = mt
	} else if arches, ok := m["architectures"].([]any); ok && len(arches) > 0 {
		arch = nonEmptyAny(strings.TrimSpace(asString(arches[0])))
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
	quant, m := "", asMap(data)
	switch {
	case hasQuantizeConfig || (m != nil && (hfQuantMethods[qm(m["quantization_config"])] || hfQuantMethods[qm(m["quantization"])])):
		quant = "hf_quant"
	case m != nil && hasSafetensors && (isMLX(m["quantization"]) || isMLX(m["quantization_config"])):
		quant = "mlx"
	case hasPytorchBin && !hasSafetensors:
		quant = "pytorch_bin"
	}
	return arch, ctxLen, extractConfigKVArch(data), quant
}
func hasDirectoryChatTemplate(dir, tokenizerConfigPath, chatTemplatePath string) bool {
	var tokObj map[string]any
	if tokenizerConfigPath != "" {
		if dec, ok := decodeJSONValueFile(tokenizerConfigPath); ok {
			if tokObj = asMap(dec); tokObj != nil && strings.TrimSpace(asString(tokObj["chat_template"])) != "" {
				return true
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
	out := ScannedModel{Path: asString(info["path"]), Name: asString(info["name"]), Format: fmtName, SizeBytes: optInt64Ptr(info["size_bytes"]), Architecture: optStrPtr(info["architecture"]), ContextLength: optPosInt64Ptr(info["context_length"]), FileType: optInt64Ptr(info["file_type"]), BlockCount: optPosInt64Ptr(info["block_count"]), HeadCountKV: optPosInt64Ptr(info["head_count_kv"]), HeadDim: optPosInt64Ptr(info["head_dim"]), KVElementsPerToken: optPosInt64Ptr(info["kv_elements_per_token"])}
	if asString(info["status"]) == "available" {
		if out.Available, _ = info["chat_template_available"].(bool); !out.Available {
			out.Reason = strPtr("chat_template_unavailable")
		}
	} else {
		out.Name, out.Reason = firstNonBlankText(out.Name, stem), strPtr(firstNonBlankText(info["reason"], "invalid_or_unreadable_"+fmtName))
	}
	return out
}
func InspectNinferFile(path, fallbackName string) map[string]any {
	resolved := safeResolveText(path)
	fail := func() map[string]any {
		return map[string]any{"path": resolved, "status": "unavailable", "reason": "invalid_or_unreadable_ninfer"}
	}
	st, ok := isRegFile(path)
	f, err := os.Open(path)
	if !ok || err != nil {
		if f != nil {
			_ = f.Close()
		}
		return fail()
	}
	defer f.Close()
	var hdrBuf [32]byte
	n, err := io.ReadFull(f, hdrBuf[:])
	hdr := hdrBuf[:n]
	if (err != nil && err != io.EOF && err != io.ErrUnexpectedEOF) || len(hdr) < 16 || string(hdr[:7]) != ninferMagicPrefix || (hdr[7] != 2 && hdr[7] != 3) {
		return fail()
	}
	ver, hdrSize, length := hdr[7], pick(hdr[7] == 3, int64(32), int64(16)), binary.LittleEndian.Uint64(hdr[8:16])
	if int64(len(hdr)) < hdrSize || length == 0 || length > maxNinferDirectoryBytes || st.Size() < hdrSize || uint64(st.Size()-hdrSize) < length {
		return fail()
	}
	rawDir := make([]byte, length)
	_, e1 := f.Seek(hdrSize, io.SeekStart)
	if _, e2 := io.ReadFull(f, rawDir); cmp.Or(e1, e2) != nil {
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
		arch = nonEmptyAny(firstNonBlankText(identity["architecture"], identity["model_type"], meta["architecture"]))
	}
	chatOK := strings.TrimSpace(asString(dir["chat_template"])) != ""
	for _, rawObj := range asMapSlice(dir["objects"]) {
		low := strings.ToLower(firstNonBlankText(truthyStringField(rawObj["name"]), truthyStringField(rawObj["id"])))
		hasMTP = hasMTP || strings.HasPrefix(low, "mtp.") || strings.HasPrefix(low, "mtp/") || strings.HasPrefix(low, "component/mtp")
		b, okB := strictInt(rawObj["bytes"])
		chatOK = chatOK || (rawObj["kind"] == "resource" && okB && b > 0 && (strings.HasSuffix(low, "chat_template.jinja") || strings.HasSuffix(low, "tokenizer_config.json")))
	}
	out := map[string]any{"path": resolved, "name": nonEmptyAny(firstNonBlankText(meta["name"], meta["model_id"], identity["model_id"], fallbackName, pathStem(path))), "version": int(ver), "size_bytes": st.Size(), "architecture": arch, "context_length": ctxLen, "has_mtp": hasMTP, "status": "available", "chat_template_available": chatOK}
	applyKVArchFields(out, extractConfigKVArch(textCfg))
	return out
}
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
		if st, okSt := isRegFile(resolved); !ok || !okSt || st.Size() <= 0 || st.Size() > maxCustomTokenizerFileBytes {
			return nil, false
		}
		raw, err := os.ReadFile(resolved)
		return raw, err == nil && utf8.Valid(raw)
	}
	relImports := func(src []byte) []string {
		seen, out := map[string]bool{}, []string{}
		add := func(n string) {
			out, seen[n] = appendIf(out, pyIdentRE.MatchString(n) && !seen[n], n), seen[n] || pyIdentRE.MatchString(n)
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
		if src, ok := readFile(rel); len(files) >= maxCustomTokenizerModules || !ok {
			return nil, false
		} else {
			files[rel], q = src, append(q, relImports(src)...)
		}
	}
	var buf bytes.Buffer
	buf.WriteString("# inferyard:custom-tokenizer-chat-template\n# auto_map.AutoTokenizer: " + modName + "." + className + "\n")
	for _, name := range slices.Sorted(maps.Keys(files)) {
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
	if am := asMap(raw); am != nil {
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
			if _, _, okSpec := parseLocalAutoMapSpec(strings.TrimSpace(s)); !ok || !okSpec {
				return nil
			}
			parsed = append(parsed, strings.TrimSpace(s))
		}
		if len(v) == 2 && len(parsed) == 2 {
			parsed[0], parsed[1] = parsed[1], parsed[0]
		}
		return parsed
	}
	return nil
}
