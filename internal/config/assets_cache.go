package config

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const localAssetCacheLimit = 8

type localAssetFileStamp struct {
	path    string
	device  uint64
	inode   uint64
	size    int64
	mtimeNS int64
}

type cachedLocalAssets struct {
	runtime      map[string]any
	runtimeFiles []FileIdentity
	assetFiles   []FileIdentity
	fileStamps   []localAssetFileStamp
	parentStamps []localAssetFileStamp
}

var (
	localAssetCacheMu    sync.Mutex
	localAssetCacheOrder []string
	localAssetCache      = map[string]cachedLocalAssets{}
)

func localAssetCacheKey(cfg map[string]any) (string, bool) {
	eng, _ := asMap(cfg["engine"])
	// Strata/PolyStrata packs reference indirect external assets (--ple-gguf,
	// --native-dense-gguf, --pack) validated inside verifyPolystrataConfig;
	// bypass the whole-result cache so moving any indirect dependency is always caught.
	if isStrataFamily(stringVal(eng["family"])) {
		return "", false
	}
	model, _ := asMap(cfg["model"])
	cond, _ := asMap(cfg["conditions"])
	hasCtx := false
	ctxVal := ""
	if cond != nil {
		if rawCtx, exists := cond["context_size"]; exists {
			if !isStrictInt(rawCtx) {
				return "", false
			}
			n, ok := asInt64(rawCtx)
			if !ok {
				return "", false
			}
			hasCtx = true
			ctxVal = strconv.FormatInt(n, 10)
		}
	}
	hasEnv := false
	var envKeys []string
	var envMap map[string]any
	if eng != nil {
		if rawEnv, exists := eng["environment"]; exists {
			m, ok := asMap(rawEnv)
			if !ok {
				return "", false
			}
			hasEnv = true
			envMap = m
			envKeys = make([]string, 0, len(m))
			for k, v := range m {
				if _, isStr := v.(string); !isStr {
					return "", false
				}
				envKeys = append(envKeys, k)
			}
			sort.Strings(envKeys)
		}
	}
	var b strings.Builder
	for _, part := range []string{
		stringVal(eng["family"]),
		stringVal(eng["installation_path"]),
		stringVal(eng["installation_sha256"]),
		stringVal(eng["polystrata_config_path"]),
		stringVal(eng["polystrata_config_sha256"]),
		stringVal(model["local_path"]),
		stringVal(model["kind"]),
		stringVal(model["template_path"]),
		stringVal(model["template_sha256"]),
		strconv.FormatBool(hasCtx),
		ctxVal,
		strconv.FormatBool(hasEnv),
	} {
		b.WriteString(part)
		b.WriteByte('\x00')
	}
	for _, k := range envKeys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(stringVal(envMap[k]))
		b.WriteByte('\x00')
	}
	return b.String(), true
}

func statLocalAssetStamp(p string) (localAssetFileStamp, bool) {
	info, err := os.Stat(p)
	if err != nil {
		return localAssetFileStamp{}, false
	}
	dev, ino, ok := pathDevIno(p, info)
	if !ok || ino == 0 {
		return localAssetFileStamp{}, false
	}
	return localAssetFileStamp{
		path:    p,
		device:  dev,
		inode:   ino,
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
	}, true
}

func buildLocalAssetStampGroups(identities []FileIdentity) ([]localAssetFileStamp, []localAssetFileStamp, bool) {
	files := make([]localAssetFileStamp, 0, len(identities))
	parentSet := map[string]struct{}{}
	for _, item := range identities {
		st, ok := statLocalAssetStamp(item.Path)
		if !ok {
			return nil, nil, false
		}
		files = append(files, st)
		parentSet[filepath.Dir(item.Path)] = struct{}{}
	}
	parentPaths := make([]string, 0, len(parentSet))
	for p := range parentSet {
		parentPaths = append(parentPaths, p)
	}
	sort.Strings(parentPaths)
	parents := make([]localAssetFileStamp, 0, len(parentPaths))
	for _, p := range parentPaths {
		st, ok := statLocalAssetStamp(p)
		if !ok {
			return nil, nil, false
		}
		parents = append(parents, st)
	}
	return files, parents, true
}

func localAssetStampsUnchanged(files, parents []localAssetFileStamp) bool {
	if len(files) == 0 && len(parents) == 0 {
		return false
	}
	for _, st := range files {
		cur, ok := statLocalAssetStamp(st.path)
		if !ok || cur != st {
			return false
		}
	}
	for _, st := range parents {
		cur, ok := statLocalAssetStamp(st.path)
		if !ok || cur != st {
			return false
		}
	}
	return true
}

// InspectLocalAssetsCached returns InspectLocalAssets results backed by a bounded,
// stat-validated cache keyed by asset paths, hashes, environment, and file/parent
// (dev, ino, size, mtimeNS) stamps. Any tamper or metadata drift misses and re-runs
// full InspectLocalAssets verification.
func InspectLocalAssetsCached(ctx context.Context, cfg map[string]any) (map[string]any, []FileIdentity, []FileIdentity, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
	}
	eng, _ := asMap(cfg["engine"])
	model, _ := asMap(cfg["model"])
	key, cacheable := localAssetCacheKey(cfg)
	if cacheable {
		localAssetCacheMu.Lock()
		cached, ok := localAssetCache[key]
		localAssetCacheMu.Unlock()
		if ok && localAssetStampsUnchanged(cached.fileStamps, cached.parentStamps) {
			if _, _, pErr := CheckFamilyPlatform(stringVal(eng["family"])); pErr == nil && verifyModelPath(model) == nil {
				return deepCopyMap(cached.runtime),
					append([]FileIdentity(nil), cached.runtimeFiles...),
					append([]FileIdentity(nil), cached.assetFiles...),
					nil
			}
		}
	}
	runtimeDoc, runtimeFiles, assetFiles, err := InspectLocalAssets(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	if cacheable {
		allIDs := append(append([]FileIdentity(nil), runtimeFiles...), assetFiles...)
		unchanged := true
		for _, id := range allIDs {
			if !id.Unchanged() {
				unchanged = false
				break
			}
		}
		if unchanged {
			if fs, ps, stOK := buildLocalAssetStampGroups(allIDs); stOK {
				localAssetCacheMu.Lock()
				if _, exists := localAssetCache[key]; !exists {
					localAssetCacheOrder = append(localAssetCacheOrder, key)
				}
				localAssetCache[key] = cachedLocalAssets{
					runtime:      deepCopyMap(runtimeDoc),
					runtimeFiles: append([]FileIdentity(nil), runtimeFiles...),
					assetFiles:   append([]FileIdentity(nil), assetFiles...),
					fileStamps:   fs,
					parentStamps: ps,
				}
				for len(localAssetCacheOrder) > localAssetCacheLimit {
					evict := localAssetCacheOrder[0]
					localAssetCacheOrder = localAssetCacheOrder[1:]
					delete(localAssetCache, evict)
				}
				localAssetCacheMu.Unlock()
			}
		}
	}
	return runtimeDoc, runtimeFiles, assetFiles, nil
}
