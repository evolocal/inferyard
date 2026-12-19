package pages

import (
	"bytes"
	"hash/fnv"
	"math"
	"sort"
	"unsafe"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type engineInventoryCache struct {
	valid     bool
	keyHash   uint64
	inventory modelEngineInventory
}

type catalogSpotlightCache struct {
	valid    bool
	projHash uint64
	snapPtr  *inferyard.ModelCatalogFamily
	snapLen  int
	snap     inferyard.ModelCatalogSnapshot
}

type catalogFilteredCache struct {
	valid      bool
	projHash   uint64
	famPtr     *inferyard.ModelCatalogFamily
	famLen     int
	filterHash uint64
	compatible []inferyard.ModelCatalogFamily
	excluded   []inferyard.ModelCatalogFamily
}

type catalogLaunchCacheKey struct {
	famID   string
	varID   string
	engine  string
	backend string
	ctx     int64
}

type catalogLaunchMapCache struct {
	projHash uint64
	entries  map[catalogLaunchCacheKey]catalogLaunch
}

type catalogSnapFastCache struct {
	nodeKey string
	cacheFP string
	rawCopy []byte
	snap    inferyard.ModelCatalogSnapshot
	valid   bool
}

func (s *viewState) hashCatalogProjectionState() uint64 {
	h := fnv.New64a()
	fnvU64(h, s.modelsCache.catalogVersion)
	remote := s.remoteView()
	fnvBool(h, remote)
	fnvBool(h, s.activeTargetIsDarwin())
	fnvStr(h, s.activeNodeID())
	fnvStr(h, s.nodes.remoteModelSource)
	fnvBool(h, s.catalogEngineFilterActive())
	if s.catalogEngineFilterActive() {
		fnvStr(h, s.modelCatalog.engineFilter)
		fnvStr(h, s.modelCatalog.engineName)
	}

	reg := s.activeRegistry()
	fnvU64(h, uint64(len(reg.Models)))
	for _, m := range reg.Models {
		fnvStr(h, m.Name)
		fnvStr(h, m.Path)
		fnvStr(h, m.Format)
		fnvStr(h, m.SourceURL)
		fnvBool(h, m.Available)
		if m.SizeBytes != nil {
			fnvU64(h, uint64(*m.SizeBytes))
		}
		if m.ResidentBytes != nil {
			fnvU64(h, uint64(*m.ResidentBytes))
		}
		if m.ContextLength != nil {
			fnvU64(h, uint64(*m.ContextLength))
		}
	}
	fnvU64(h, uint64(len(reg.Engines)))
	for _, e := range reg.Engines {
		fnvStr(h, e.Name)
		fnvStr(h, e.Family)
		fnvStr(h, e.Version)
		fnvStr(h, e.Backend)
		fnvStr(h, e.Distribution)
		fnvStr(h, e.Path)
		fnvBool(h, e.IsDefault)
	}

	fnvBool(h, s.engineVerifyPending)
	fnvU64(h, uint64(len(s.checks.Engines)))
	if len(s.checks.Engines) > 0 {
		keys := make([]string, 0, len(s.checks.Engines))
		for k := range s.checks.Engines {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			chk := s.checks.Engines[k]
			fnvStr(h, k)
			fnvStr(h, chk.State)
			fnvStr(h, chk.Version)
		}
	}

	dev := s.activeDevice()
	fnvStr(h, emptyText(dev.CapturedAt))
	fnvStr(h, emptyText(dev.HostMemoryCapturedAt))
	fnvU64(h, uint64(len(dev.Snapshot)))
	if len(dev.Snapshot) > 0 {
		fnvU64(h, s.cachedDeviceSnapshotHash(dev.Snapshot))
	}

	svcs := s.activeManagedServices()
	fnvU64(h, uint64(len(svcs)))
	for _, st := range svcs {
		fnvStr(h, st.ServiceID)
		fnvStr(h, st.State)
		fnvStr(h, st.Model)
		fnvStr(h, st.ModelName)
		fnvStr(h, st.StartedAt)
		fnvU64(h, uint64(st.ContextSize))
		fnvU64(h, math.Float64bits(st.EstimatedMemoryGB))
		if st.RuntimeMemoryGB != nil {
			fnvU64(h, math.Float64bits(*st.RuntimeMemoryGB))
		}
		if st.GPULayers != nil {
			fnvU64(h, uint64(*st.GPULayers)+1)
		}
	}

	fnvU64(h, uint64(len(s.modelEvidence)))
	if len(s.modelEvidence) > 0 {
		keys := make([]string, 0, len(s.modelEvidence))
		for k := range s.modelEvidence {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ev := s.modelEvidence[k]
			fnvStr(h, k)
			fnvU64(h, ev.RecommendationFingerprint())
		}
	}

	fnvU64(h, uint64(len(s.modelLibrary.enginePicks)))
	if len(s.modelLibrary.enginePicks) > 0 {
		keys := make([]modelEngineKey, 0, len(s.modelLibrary.enginePicks))
		for k := range s.modelLibrary.enginePicks {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].node != keys[j].node {
				return keys[i].node < keys[j].node
			}
			if keys[i].path != keys[j].path {
				return keys[i].path < keys[j].path
			}
			return keys[i].name < keys[j].name
		})
		for _, k := range keys {
			fnvStr(h, k.node)
			fnvStr(h, k.path)
			fnvStr(h, k.name)
			fnvStr(h, s.modelLibrary.enginePicks[k])
		}
	}
	return h.Sum64()
}

func (s *viewState) cachedCatalogSnapshotLookup(nodeKey string, trimmed []byte, cacheFP string) (inferyard.ModelCatalogSnapshot, bool) {
	if s.modelsCache.snapFast == nil {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	entry, ok := s.modelsCache.snapFast[nodeKey]
	if !ok || !entry.valid || entry.cacheFP != cacheFP || !bytes.Equal(entry.rawCopy, trimmed) {
		return inferyard.ModelCatalogSnapshot{}, false
	}
	return entry.snap, true
}

func (s *viewState) storeCatalogSnapshotFast(nodeKey string, trimmed []byte, cacheFP string, snap inferyard.ModelCatalogSnapshot) {
	if len(snap.Families) == 0 {
		return
	}
	if s.modelsCache.snapFast == nil {
		s.modelsCache.snapFast = make(map[string]catalogSnapFastCache, 4)
	}
	s.modelsCache.snapFast[nodeKey] = catalogSnapFastCache{
		nodeKey: nodeKey,
		cacheFP: cacheFP,
		rawCopy: append([]byte(nil), trimmed...),
		snap:    snap,
		valid:   true,
	}
}

func (s *viewState) clearCatalogSnapshotFast() {
	clear(s.modelsCache.snapFast)
}

func (s *viewState) hashEngineInventoryKey(engines []core.EngineAsset) uint64 {
	h := fnv.New64a()
	remote := s.remoteView()
	fnvBool(h, remote)
	var platform string
	if remote {
		node := s.activeNode()
		platform = nodeTargetPlatform(node)
		fnvStr(h, node.Record.NodeID)
		fnvStr(h, platform)
		fnvBool(h, nodePrefersCUDA(node))
		fnvU64(h, uint64(len(s.nodes.catalog)))
		fnvStr(h, s.nodes.catalogNodeID)
	} else {
		platform = s.downloadsHostPlatform()
		fnvStr(h, platform)
		fnvBool(h, s.cachedLocalPrefersCUDA())
		fnvU64(h, uint64(uintptr(unsafe.Pointer(s.engineCatalog))))
		if len(s.device.Snapshot) > 0 {
			fnvU64(h, uint64(len(s.device.Snapshot)))
		}
	}
	if platform == "windows/amd64" {
		fnvStr(h, s.modelNinferBuildID())
	}
	fnvU64(h, uint64(len(engines)))
	for _, e := range engines {
		fnvStr(h, e.Name)
		fnvStr(h, e.Family)
		fnvStr(h, e.Version)
		fnvStr(h, e.Backend)
		fnvStr(h, e.Distribution)
		fnvBool(h, e.IsDefault)
	}
	fnvBool(h, s.engineVerifyPending)
	fnvU64(h, uint64(len(s.checks.Engines)))
	if len(s.checks.Engines) > 0 {
		keys := make([]string, 0, len(s.checks.Engines))
		for k := range s.checks.Engines {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			chk := s.checks.Engines[k]
			fnvStr(h, k)
			fnvStr(h, chk.State)
		}
	}
	return h.Sum64()
}
