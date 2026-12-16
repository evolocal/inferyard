package pages

import (
	"bytes"
	"hash"
	"hash/fnv"
	"net/url"
	"path"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const suggestedModelDirsTTL = 2 * time.Second

type remoteRegistryCache struct {
	valid          bool
	nodeID         string
	platform       string
	parsedPtr      *inferyard.AssetScan
	rawSnapCopy    []byte
	cachedSnapCopy []byte
	modelsRoot     string
	extraHash      uint64
	hasErr         bool
	reg            core.Registry
}

type catalogModelLookupIndex struct {
	gen    uint64
	locale string
	byKey  map[string]core.CatalogEntry
	anyFmt map[string]core.CatalogEntry
}

type modelRootsDerivedCache struct {
	valid       bool
	primaryRoot string
	rootsKey    string
	extraRoots  []string
	hasSuggest  bool
	suggestAt   time.Time
	suggested   []core.SuggestedModelDir
}

type localCUDACache struct {
	valid   bool
	rawCopy []byte
	prefers bool
}

type devSnapHashCache struct {
	valid   bool
	rawCopy []byte
	hash    uint64
}

type modelsViewDerivedCache struct {
	catalogVersion uint64
	remoteReg      remoteRegistryCache
	catalogLookup  catalogModelLookupIndex
	roots          modelRootsDerivedCache
	localCUDA      localCUDACache
	engineInv      engineInventoryCache
	spotlight      catalogSpotlightCache
	filtered       catalogFilteredCache
	launches       catalogLaunchMapCache
	snapFast       map[string]catalogSnapFastCache
	devHash        devSnapHashCache
}

func (s *viewState) bumpCatalogSnapshotVersion() {
	s.modelsCache.catalogVersion++
	clear(s.modelsCache.snapFast)
	s.modelsCache.spotlight.valid = false
	s.modelsCache.filtered.valid = false
	if s.modelsCache.launches.entries != nil {
		clear(s.modelsCache.launches.entries)
	}
}

func fnvStr(h hash.Hash64, s string) {
	_, _ = h.Write([]byte(s))
	_, _ = h.Write([]byte{0})
}

func fnvU64(h hash.Hash64, v uint64) {
	var b [8]byte
	for i := range 8 {
		b[i] = byte(v >> (i * 8))
	}
	_, _ = h.Write(b[:])
}

func fnvBool(h hash.Hash64, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
	} else {
		_, _ = h.Write([]byte{0})
	}
}

func (s *viewState) cachedRemoteRegistry(node core.NodeSnapshot) core.Registry {
	eh := fnv.New64a()
	for _, r := range node.Record.ExtraModelsRoots {
		fnvStr(eh, r)
	}
	extraHash := eh.Sum64()
	hasErr := node.AssetsSnapshot.AssetsError != nil
	c := &s.modelsCache.remoteReg
	if c.valid &&
		c.nodeID == node.Record.NodeID &&
		c.platform == node.Record.Platform &&
		c.parsedPtr == node.AssetsSnapshot.Parsed &&
		bytes.Equal(c.rawSnapCopy, node.AssetsSnapshot.Snapshot) &&
		bytes.Equal(c.cachedSnapCopy, node.Record.CachedAssetsSnapshot) &&
		c.modelsRoot == node.Record.ModelsRoot &&
		c.extraHash == extraHash &&
		c.hasErr == hasErr {
		reg := c.reg
		reg.Refreshing = node.AssetsSnapshot.AssetsRefreshing || node.Refreshing
		reg.ModelError = node.AssetsSnapshot.AssetsError
		return reg
	}
	reg := core.ProjectNodeRegistry(node)
	*c = remoteRegistryCache{
		valid:          true,
		nodeID:         node.Record.NodeID,
		platform:       node.Record.Platform,
		parsedPtr:      node.AssetsSnapshot.Parsed,
		rawSnapCopy:    append(c.rawSnapCopy[:0], node.AssetsSnapshot.Snapshot...),
		cachedSnapCopy: append(c.cachedSnapCopy[:0], node.Record.CachedAssetsSnapshot...),
		modelsRoot:     node.Record.ModelsRoot,
		extraHash:      extraHash,
		hasErr:         hasErr,
		reg:            reg,
	}
	return reg
}

func normalizeModelCatalogLookupKey(v string) string {
	for _, key := range []string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"} {
		v = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(v, l10n.TR(key)), l10n.T(l10n.LanguageZhHans, key)), l10n.T(l10n.LanguageEn, key))
	}
	v = strings.ToLower(strings.TrimSpace(v))
	for _, suf := range []string{".gguf", ".ninfer", " (directory model)", " (ninfer container)"} {
		v = strings.TrimSuffix(v, suf)
	}
	return strings.TrimSpace(v)
}

func (s *viewState) ensureCatalogModelLookupIndex() *catalogModelLookupIndex {
	gen := core.CatalogGeneration()
	locale := l10n.CurrentLocale()
	idx := &s.modelsCache.catalogLookup
	if idx.byKey != nil && idx.gen == gen && idx.locale == locale {
		return idx
	}
	entries := core.Catalog()
	byKey := make(map[string]core.CatalogEntry, len(entries)*2)
	anyFmt := make(map[string]core.CatalogEntry, len(entries)*2)
	register := func(fmtKey, k string, entry core.CatalogEntry) {
		if k == "" {
			return
		}
		fk := fmtKey + "\x00" + k
		if _, exists := byKey[fk]; !exists {
			byKey[fk] = entry
		}
		if _, exists := anyFmt[k]; !exists {
			anyFmt[k] = entry
		}
	}
	for _, entry := range entries {
		if entry.Kind != core.CatalogModel {
			continue
		}
		fmtKey := modelCatalogFormat(entry)
		register(fmtKey, normalizeModelCatalogLookupKey(modelCatalogTitle(entry)), entry)
		if u, err := url.Parse(entry.URL); err == nil && u.Path != "" {
			register(fmtKey, normalizeModelCatalogLookupKey(path.Base(u.Path)), entry)
		}
	}
	*idx = catalogModelLookupIndex{gen: gen, locale: locale, byKey: byKey, anyFmt: anyFmt}
	return idx
}

func (s *viewState) cachedMatchCatalogEntryForModel(m core.ModelAsset) (core.CatalogEntry, bool) {
	idx := s.ensureCatalogModelLookupIndex()
	cands := [2]string{normalizeModelCatalogLookupKey(m.Name), normalizeModelCatalogLookupKey(remotePathBase(m.Path))}
	for _, cand := range cands {
		if cand == "" {
			continue
		}
		if m.Format != "" {
			if entry, ok := idx.byKey[m.Format+"\x00"+cand]; ok {
				return entry, true
			}
		} else {
			if entry, ok := idx.anyFmt[cand]; ok {
				return entry, true
			}
		}
	}
	return core.CatalogEntry{}, false
}

func (s *viewState) invalidateModelRootsCache() {
	s.modelsCache.roots = modelRootsDerivedCache{}
}

func (s *viewState) cachedExtraModelRoots(primaryRoot string) []string {
	rootsKey := strings.Join(s.registry.ModelRoots, "\x00")
	c := &s.modelsCache.roots
	if c.valid && c.primaryRoot == primaryRoot && c.rootsKey == rootsKey {
		return c.extraRoots
	}
	var extra []string
	for _, rawDir := range s.registry.ModelRoots {
		if s.isExtraModelRootDir(rawDir, primaryRoot) {
			extra = append(extra, rawDir)
		}
	}
	c.valid = true
	c.primaryRoot = primaryRoot
	c.rootsKey = rootsKey
	c.extraRoots = extra
	c.hasSuggest = false
	return extra
}

func (s *viewState) cachedSuggestedModelDirs() []core.SuggestedModelDir {
	if s.service == nil {
		return nil
	}
	rootsKey := strings.Join(s.registry.ModelRoots, "\x00")
	c := &s.modelsCache.roots
	if c.valid && c.rootsKey == rootsKey && c.hasSuggest && time.Since(c.suggestAt) < suggestedModelDirsTTL {
		return c.suggested
	}
	suggested := core.SuggestLocalModelDirs(s.registry.ModelRoots)
	c.rootsKey = rootsKey
	c.suggested = suggested
	c.suggestAt = time.Now()
	c.hasSuggest = true
	return suggested
}

func (s *viewState) cachedLocalPrefersCUDA() bool {
	snap := s.device.Snapshot
	c := &s.modelsCache.localCUDA
	if c.valid && bytes.Equal(c.rawCopy, snap) {
		return c.prefers
	}
	prefers := false
	if rec, ok := core.ParseStarterRecommendation(snap); ok && rec.Backend == "cuda" {
		prefers = true
	} else if parsed, err := parseDeviceSnapshot(snap); err == nil && parsed != nil && hardwareHasNVIDIAGPU(nodeHardware(parsed)) {
		prefers = true
	}
	c.valid = true
	c.rawCopy = append(c.rawCopy[:0], snap...)
	c.prefers = prefers
	return prefers
}

func (s *viewState) cachedDeviceSnapshotHash(snap []byte) uint64 {
	if len(snap) == 0 {
		return 0
	}
	c := &s.modelsCache.devHash
	if c.valid && bytes.Equal(c.rawCopy, snap) {
		return c.hash
	}
	h := fnv.New64a()
	_, _ = h.Write(snap)
	sum := h.Sum64()
	c.valid = true
	c.rawCopy = append(c.rawCopy[:0], snap...)
	c.hash = sum
	return sum
}
