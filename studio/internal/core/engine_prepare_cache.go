package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type enginePrepareMeta struct {
	sourceURL  string
	out        string
	hasPrismML bool
}

type cachedEnginePrepareMeta struct {
	size  int64
	modNS int64
	meta  enginePrepareMeta
}

const maxEnginePrepareMetaCacheEntries = 256

var (
	enginePrepareMetaCacheMu sync.RWMutex
	enginePrepareMetaCache   = map[string]cachedEnginePrepareMeta{}
	enginePrepareReadFile    = os.ReadFile
)

// readEnginePrepareMetaCached reads and caches engine-prepare.json metadata by
// (clean path, file size, mtime) so engineReadableName, readLlamaPrepareSourceVersion,
// and detectLlamaDistribution share a single disk read per engine directory.
func readEnginePrepareMetaCached(preparePath string) (enginePrepareMeta, bool) {
	clean := filepath.Clean(preparePath)
	st, err := os.Stat(clean)
	if err != nil || !st.Mode().IsRegular() {
		return enginePrepareMeta{}, false
	}
	size, modNS := st.Size(), st.ModTime().UnixNano()
	enginePrepareMetaCacheMu.RLock()
	cached, ok := enginePrepareMetaCache[clean]
	enginePrepareMetaCacheMu.RUnlock()
	if ok && cached.size == size && cached.modNS == modNS {
		return cached.meta, true
	}
	raw, err := enginePrepareReadFile(clean)
	if err != nil {
		return enginePrepareMeta{}, false
	}
	var doc struct {
		SourceURL string `json:"source_url"`
		Out       string `json:"out"`
	}
	_ = json.Unmarshal(raw, &doc)
	meta := enginePrepareMeta{
		sourceURL:  doc.SourceURL,
		out:        doc.Out,
		hasPrismML: strings.Contains(strings.ToLower(string(raw)), "prismml"),
	}
	enginePrepareMetaCacheMu.Lock()
	if len(enginePrepareMetaCache) >= maxEnginePrepareMetaCacheEntries {
		clear(enginePrepareMetaCache)
	}
	enginePrepareMetaCache[clean] = cachedEnginePrepareMeta{size: size, modNS: modNS, meta: meta}
	enginePrepareMetaCacheMu.Unlock()
	return meta, true
}
