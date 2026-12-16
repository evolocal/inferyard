package pages

import (
	"cmp"
	"encoding/binary"
	"hash/fnv"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type remoteEngineUpdatesCacheKey struct {
	nodeID          string
	platform        string
	assetsSnapLen   int
	assetsSnapHash  uint64
	assetsCaptureAt string
	updateState     string
	updateCheckedAt string
	updateErrCode   string
	updaterVer      uint64
}

type recommendedEnginesCacheKey struct {
	nodeID              string
	rawDeviceLen        int
	rawDeviceHash       uint64
	catalogSnapFamilies int
	catalogSnapFirstID  string
	catalogHWTotalRAM   int64
	catalogHWVRAM       int64
	registryEnginesSig  uint64
	registryModelsSig   uint64
	checksSig           uint64
}

type supportedModelsBaseKey struct {
	nodeKey             string
	catalogSnapFamilies int
	catalogSnapFirstID  string
	catalogSnapFirstVer int
	registryEnginesSig  uint64
	checksSig           uint64
}

type supportedModelsEntryKey struct {
	familyID   string
	engineName string
}

type enginesDerivedCache struct {
	remoteUpdValid bool
	remoteUpdKey   remoteEngineUpdatesCacheKey
	remoteUpd      core.EngineUpdatesStatus

	recValid bool
	recKey   recommendedEnginesCacheKey
	rec      map[string]bool

	supportedBaseValid bool
	supportedBaseKey   supportedModelsBaseKey
	supportedCounts    map[supportedModelsEntryKey]int
}

func hashSliceBytesFNV(b []byte) uint64 {
	if len(b) == 0 {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write(b)
	return h.Sum64()
}

func hashWriteString(h interface{ Write([]byte) (int, error) }, s string) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write([]byte(s))
}

func hashRegistryEngines(engines []core.EngineAsset) uint64 {
	h := fnv.New64a()
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(engines)))
	_, _ = h.Write(lenBuf[:])
	for _, e := range engines {
		hashWriteString(h, e.Name)
		hashWriteString(h, e.Family)
		hashWriteString(h, e.Backend)
		hashWriteString(h, e.Version)
		hashWriteString(h, e.MLXVLMVersion)
		hashWriteString(h, e.Path)
		hashWriteString(h, e.Distribution)
		if e.IsDefault {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return h.Sum64()
}

func hashRegistryModels(models []core.ModelAsset) uint64 {
	h := fnv.New64a()
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(models)))
	_, _ = h.Write(lenBuf[:])
	for _, m := range models {
		hashWriteString(h, m.Name)
		hashWriteString(h, m.Path)
		hashWriteString(h, m.SourceURL)
		if m.Available {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return h.Sum64()
}

func hashEngineChecks(checks core.EngineCheckOverview, engines []core.EngineAsset) uint64 {
	h := fnv.New64a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(len(checks.Engines)))
	_, _ = h.Write(buf[:])
	for _, e := range engines {
		if el, ok := checks.Engines[e.Name]; ok {
			hashWriteString(h, e.Name)
			hashWriteString(h, el.State)
			hashWriteString(h, el.Version)
			hashWriteString(h, el.Mode)
		}
	}
	return h.Sum64()
}

func (s *viewState) cachedRemoteEngineUpdates(node core.NodeSnapshot) core.EngineUpdatesStatus {
	nodeID := node.Record.NodeID
	if s.service == nil {
		if st, ok := s.nodes.engineUpdates[nodeID]; ok {
			return st
		}
		return core.EngineUpdatesStatus{State: core.EngineUpdateCheckIdle, Updates: map[string]core.EngineUpdateInfo{}}
	}
	errCode := ""
	if node.EngineUpdateErr != nil {
		errCode = node.EngineUpdateErr.Code
	}
	key := remoteEngineUpdatesCacheKey{
		nodeID:          nodeID,
		platform:        strings.TrimSpace(node.Record.Platform),
		assetsSnapLen:   len(node.AssetsSnapshot.Snapshot),
		assetsSnapHash:  hashSliceBytesFNV(node.AssetsSnapshot.Snapshot),
		assetsCaptureAt: emptyText(node.AssetsSnapshot.CapturedAt),
		updateState:     node.EngineUpdateState,
		updateCheckedAt: emptyText(node.EngineUpdateCheckedAt),
		updateErrCode:   errCode,
		updaterVer:      s.service.EngineUpdatesCacheVersion(),
	}
	d := &s.enginesDerived
	if d.remoteUpdValid && d.remoteUpdKey == key {
		return d.remoteUpd
	}
	st := s.service.NodeEngineUpdates(nodeID)
	d.remoteUpd, d.remoteUpdKey, d.remoteUpdValid = st, key, true
	return st
}

func (s *viewState) cachedRecommendedEngineFamilies() map[string]bool {
	raw := s.activeDevice().Snapshot
	nodeID := s.activeNodeID()
	snap := s.modelCatalogSnapshotFor(nodeID, raw)
	reg := s.activeRegistry()
	firstID := ""
	if len(snap.Families) > 0 {
		firstID = snap.Families[0].ID
	}
	key := recommendedEnginesCacheKey{
		nodeID:              nodeID,
		rawDeviceLen:        len(raw),
		rawDeviceHash:       hashSliceBytesFNV(raw),
		catalogSnapFamilies: len(snap.Families),
		catalogSnapFirstID:  firstID,
		catalogHWTotalRAM:   snap.Hardware.RAMTotalBytes,
		catalogHWVRAM:       snap.Hardware.VRAMBytes,
		registryEnginesSig:  hashRegistryEngines(reg.Engines),
		registryModelsSig:   hashRegistryModels(reg.Models),
		checksSig:           hashEngineChecks(s.checks, reg.Engines),
	}
	d := &s.enginesDerived
	if d.recValid && d.recKey == key {
		return d.rec
	}
	ids := s.computeRecommendedEngineFamilies(raw, snap)
	d.rec, d.recKey, d.recValid = ids, key, true
	return ids
}

func (s *viewState) cachedSupportedModelsCount(nodeKey string, snap inferyard.ModelCatalogSnapshot, familyID, engineName string) int {
	reg := s.activeRegistry()
	firstID, firstVariants := "", 0
	if len(snap.Families) > 0 {
		firstID = snap.Families[0].ID
		firstVariants = len(snap.Families[0].Variants)
	}
	baseKey := supportedModelsBaseKey{
		nodeKey:             cmp.Or(nodeKey, "local"),
		catalogSnapFamilies: len(snap.Families),
		catalogSnapFirstID:  firstID,
		catalogSnapFirstVer: firstVariants,
		registryEnginesSig:  hashRegistryEngines(reg.Engines),
		checksSig:           hashEngineChecks(s.checks, reg.Engines),
	}
	d := &s.enginesDerived
	if !d.supportedBaseValid || d.supportedBaseKey != baseKey {
		d.supportedBaseKey = baseKey
		d.supportedBaseValid = true
		d.supportedCounts = map[supportedModelsEntryKey]int{}
	}
	ek := supportedModelsEntryKey{familyID: familyID, engineName: engineName}
	if count, ok := d.supportedCounts[ek]; ok {
		return count
	}
	filter := modelCatalogUIState{engineFilter: familyID, engineName: engineName}
	engines := s.catalogFilterEngines(&filter)
	count := 0
	for _, fam := range snap.Families {
		if _, ok := catalogFamilyForEngine(fam, familyID, engines); ok {
			count++
		}
	}
	d.supportedCounts[ek] = count
	return count
}
