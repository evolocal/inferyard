package core

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"inferyard/studio/internal/l10n"
)

type catalogTitleKey struct {
	kind  CatalogKind
	title string
}

type catalogSnapshot struct {
	engines     []CatalogEntry
	entries     []CatalogEntry
	byID        map[string]CatalogEntry
	byURL       map[string]CatalogEntry
	titleCounts map[catalogTitleKey]int
}

var (
	liveCatalogGen atomic.Uint64

	catalogCacheMu       sync.RWMutex
	catalogCacheGen      uint64
	catalogCacheByLocale = map[string]*catalogSnapshot{}

	engineCatalogCacheMu sync.RWMutex
	engineCatalogCache   = map[string]*EngineCatalogRegistry{}
)

func bumpLiveCatalogGen() {
	liveCatalogGen.Add(1)
}

func CatalogGeneration() uint64 {
	return liveCatalogGen.Load()
}

func buildCatalogSnapshot() *catalogSnapshot {
	engines := catalogEngineEntries()
	models := catalogModelEntries()
	entries := make([]CatalogEntry, 0, len(engines)+len(models))
	entries = append(entries, engines...)
	entries = append(entries, models...)
	snap := &catalogSnapshot{
		engines:     engines,
		entries:     entries,
		byID:        make(map[string]CatalogEntry, len(entries)),
		byURL:       make(map[string]CatalogEntry, len(entries)*2),
		titleCounts: make(map[catalogTitleKey]int, len(entries)),
	}
	for _, entry := range entries {
		if _, exists := snap.byID[entry.ID]; !exists {
			snap.byID[entry.ID] = entry
		}
		if entry.URL != "" {
			if _, exists := snap.byURL[entry.URL]; !exists {
				snap.byURL[entry.URL] = entry
			}
		}
		if entry.MirrorURL != "" {
			if _, exists := snap.byURL[entry.MirrorURL]; !exists {
				snap.byURL[entry.MirrorURL] = entry
			}
		}
		snap.titleCounts[catalogTitleKey{kind: entry.Kind, title: entry.Title}]++
	}
	return snap
}

func cachedCatalogSnapshot() *catalogSnapshot {
	locale := l10n.CurrentLocale()
	gen := liveCatalogGen.Load()
	catalogCacheMu.RLock()
	if catalogCacheGen == gen {
		if snap, ok := catalogCacheByLocale[locale]; ok {
			catalogCacheMu.RUnlock()
			return snap
		}
	}
	catalogCacheMu.RUnlock()

	snap := buildCatalogSnapshot()
	catalogCacheMu.Lock()
	if l10n.CurrentLocale() == locale && liveCatalogGen.Load() == gen {
		if catalogCacheGen != gen {
			catalogCacheByLocale = map[string]*catalogSnapshot{}
			catalogCacheGen = gen
		}
		catalogCacheByLocale[locale] = snap
	}
	catalogCacheMu.Unlock()
	return snap
}

func cloneCatalogEntry(entry CatalogEntry) CatalogEntry {
	if len(entry.RuntimeArchives) > 0 {
		entry.RuntimeArchives = slices.Clone(entry.RuntimeArchives)
	}
	return entry
}

func cachedCatalogEntriesClone() []CatalogEntry {
	out := slices.Clone(cachedCatalogSnapshot().entries)
	for i := range out {
		if len(out[i].RuntimeArchives) > 0 {
			out[i].RuntimeArchives = slices.Clone(out[i].RuntimeArchives)
		}
	}
	return out
}

func cloneEngineRegistryShell(reg *EngineCatalogRegistry) *EngineCatalogRegistry {
	return &EngineCatalogRegistry{
		order:    slices.Clone(reg.order),
		families: maps.Clone(reg.families),
	}
}

func cachedDefaultEngineCatalog() *EngineCatalogRegistry {
	locale := l10n.CurrentLocale()
	engineCatalogCacheMu.RLock()
	if reg, ok := engineCatalogCache[locale]; ok {
		engineCatalogCacheMu.RUnlock()
		return cloneEngineRegistryShell(reg)
	}
	engineCatalogCacheMu.RUnlock()

	reg := NewEngineCatalogRegistry(
		polystrataProvider(), strataProvider(), upstreamLlamaCppProvider(), prismLlamaCppProvider(),
		mlxLMProvider(), omlxProvider(), vllmProvider(), ninferProvider(),
	)
	engineCatalogCacheMu.Lock()
	if l10n.CurrentLocale() == locale {
		engineCatalogCache[locale] = reg
	}
	engineCatalogCacheMu.Unlock()
	return cloneEngineRegistryShell(reg)
}
