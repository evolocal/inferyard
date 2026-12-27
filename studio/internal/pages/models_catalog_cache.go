package pages

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
)

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

type catalogLaunchCacheKey struct {
	famID, varID, varEngine, varBackend, varURL, varFitReason string
	varCtx, varBytes, varFitUsed, varFitCap                   int64
	varFitLevel                                               catalog.FitTier
}

type catalogSupportedCountKey struct {
	nodeKey, familyID, engName string
	snapSig                    uint64
}

type catalogEngineFilterKey struct {
	nodeKey, active string
	snapSig         uint64
}

type catalogFilteredKey struct {
	nodeKey, engineFilter, engineName, intentFilter, curationFilter, query, locale string
	snapSig                                                                        uint64
}

type catalogFilteredResult struct {
	compatible, excluded []mdlCatFam
}

type catalogRenderCache struct {
	mu                               sync.Mutex
	hwRaw, darwinRaw                 []byte
	hwKey, darwinPlatform            string
	rev                              uint64
	launchPlans                      map[catalogLaunchCacheKey]catalogLaunch
	familyInstalled                  map[string]catalogFamilyInstalledState
	supportedCounts                  map[catalogSupportedCountKey]int
	engineFilterFamilies             map[catalogEngineFilterKey][]string
	filteredCatalog                  map[catalogFilteredKey]catalogFilteredResult
	installedBaselines               map[uint64][]catalogInstalledVariant
	launchableSpotlights             map[uint64]mdlCatSnap
	launchHits, launchMisses         atomic.Int64
	hwHashHits, hwHashMisses         atomic.Int64
	filterHits, filterMisses         atomic.Int64
}

func fnvMixByte(h uint64, b byte) uint64 { return (h ^ uint64(b)) * fnvPrime64 }

func fnvMixUint64(h, v uint64) uint64 {
	for range 8 {
		h = fnvMixByte(h, byte(v))
		v >>= 8
	}
	return h
}

func fnvMixInt64(h uint64, v int64) uint64     { return fnvMixUint64(h, uint64(v)) }
func fnvMixFloat64(h uint64, v float64) uint64 { return fnvMixUint64(h, math.Float64bits(v)) }
func fnvMixBool(h uint64, v bool) uint64       { return fnvMixByte(h, pick(v, byte(1), byte(0))) }

func fnvMixStr(h uint64, s string) uint64 {
	h = fnvMixInt64(h, int64(len(s)))
	for i := range len(s) {
		h = fnvMixByte(h, s[i])
	}
	return h
}

func fnvMixBytes(h uint64, b []byte) uint64 {
	h = fnvMixInt64(h, int64(len(b)))
	for _, x := range b {
		h = fnvMixByte(h, x)
	}
	return h
}

func fnvMixOptInt(h uint64, p *int) uint64 {
	if p == nil {
		return fnvMixByte(h, 0)
	}
	return fnvMixInt64(fnvMixByte(h, 1), int64(*p))
}

func fnvMixOptInt64(h uint64, p *int64) uint64 {
	if p == nil {
		return fnvMixByte(h, 0)
	}
	return fnvMixInt64(fnvMixByte(h, 1), *p)
}

func fnvMixOptFloat64(h uint64, p *float64) uint64 {
	if p == nil {
		return fnvMixByte(h, 0)
	}
	return fnvMixFloat64(fnvMixByte(h, 1), *p)
}

func (s *viewState) ensureCatalogRenderCache() *catalogRenderCache {
	st := s.ensureModelCatalogUI()
	if st.renderCache == nil {
		st.renderCache = &catalogRenderCache{
			launchPlans:          map[catalogLaunchCacheKey]catalogLaunch{},
			familyInstalled:      map[string]catalogFamilyInstalledState{},
			supportedCounts:      map[catalogSupportedCountKey]int{},
			engineFilterFamilies: map[catalogEngineFilterKey][]string{},
			filteredCatalog:      map[catalogFilteredKey]catalogFilteredResult{},
			installedBaselines:   map[uint64][]catalogInstalledVariant{},
			launchableSpotlights: map[uint64]mdlCatSnap{},
		}
	}
	return st.renderCache
}

func (c *catalogRenderCache) resetForRevLocked(rev uint64) {
	if c.rev == rev {
		return
	}
	c.rev = rev
	clear(c.launchPlans)
	clear(c.familyInstalled)
	clear(c.supportedCounts)
	clear(c.engineFilterFamilies)
	clear(c.filteredCatalog)
	clear(c.installedBaselines)
	clear(c.launchableSpotlights)
}

func catalogCacheLookup[K comparable, V any](c *catalogRenderCache, rev uint64, m map[K]V, key K, hits, misses *atomic.Int64, compute func() V) V {
	c.mu.Lock()
	c.resetForRevLocked(rev)
	if v, ok := m[key]; ok {
		c.mu.Unlock()
		if hits != nil {
			hits.Add(1)
		}
		return v
	}
	c.mu.Unlock()
	if misses != nil {
		misses.Add(1)
	}
	v := compute()
	c.mu.Lock()
	c.resetForRevLocked(rev)
	m[key] = v
	c.mu.Unlock()
	return v
}

func (s *viewState) cachedHardwareSnapshotKey(trimmed []byte) string {
	if len(trimmed) == 0 {
		return "empty"
	}
	c := s.ensureCatalogRenderCache()
	c.mu.Lock()
	if len(c.hwRaw) == len(trimmed) && bytes.Equal(c.hwRaw, trimmed) && c.hwKey != "" {
		k := c.hwKey
		c.mu.Unlock()
		c.hwHashHits.Add(1)
		return k
	}
	c.mu.Unlock()
	c.hwHashMisses.Add(1)

	norm := trimmed
	var doc map[string]any
	if json.Unmarshal(trimmed, &doc) == nil && doc != nil {
		hw, _ := doc["hardware"].(map[string]any)
		delete(doc, "memory_available_bytes")
		delete(doc, "host_memory_captured_at")
		delete(hw, "memory_available_bytes")
		delete(hw, "host_memory_captured_at")
		if b, err := json.Marshal(doc); err == nil {
			norm = b
		}
	}
	sum := sha256.Sum256(norm)
	hwKey := hex.EncodeToString(sum[:8])

	c.mu.Lock()
	c.hwRaw = append(c.hwRaw[:0], trimmed...)
	c.hwKey = hwKey
	c.mu.Unlock()
	return hwKey
}

func (s *viewState) cachedSnapshotPlatform(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	c := s.ensureCatalogRenderCache()
	c.mu.Lock()
	if len(c.darwinRaw) == len(raw) && bytes.Equal(c.darwinRaw, raw) {
		p := c.darwinPlatform
		c.mu.Unlock()
		return p
	}
	c.mu.Unlock()

	var d struct{ Hardware struct{ Platform string } }
	plat := ""
	if json.Unmarshal(raw, &d) == nil {
		plat = mdlTrim(d.Hardware.Platform)
	}
	c.mu.Lock()
	c.darwinRaw = append(c.darwinRaw[:0], raw...)
	c.darwinPlatform = plat
	c.mu.Unlock()
	return plat
}

func (s *viewState) catalogCacheRevision() uint64 {
	isRem := s.remoteView()
	h := fnvMixBool(fnvMixBool(fnvMixStr(fnvOffset64, s.activeNodeID()), isRem), s.activeTargetIsDarwin())
	if isRem {
		h = fnvMixStr(h, s.nodes.remoteModelSource)
	}
	dev := s.activeDevice()
	h = fnvMixStr(fnvMixStr(fnvMixBytes(h, dev.Snapshot), mdlDeref(dev.CapturedAt)), mdlDeref(dev.HostMemoryCapturedAt))
	if !isRem {
		h = fnvMixBool(h, s.memorySummary.Known)
		if s.memorySummary.Known {
			h = fnvMixFloat64(fnvMixFloat64(fnvMixFloat64(fnvMixFloat64(h, s.memorySummary.TotalGB), s.memorySummary.AvailableGB), s.memorySummary.UsedGB), s.memorySummary.RemainingGB)
		}
	}
	svcs := s.activeManagedServices()
	h = fnvMixInt64(h, int64(len(svcs)))
	for _, st := range svcs {
		h = fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(h, st.ServiceID), st.State), st.ModelName), st.Model), st.EngineName), st.Family)
		h = fnvMixStr(fnvMixOptInt(fnvMixOptFloat64(fnvMixFloat64(fnvMixInt64(h, st.ContextSize), st.EstimatedMemoryGB), st.RuntimeMemoryGB), st.GPULayers), st.StartedAt)
	}
	reg := s.activeRegistry()
	h = fnvMixInt64(h, int64(len(reg.Models)))
	for _, m := range reg.Models {
		h = fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(h, m.Name), m.Path), m.Format), m.QuantFormat), m.PackFamily), m.Architecture)
		h = fnvMixOptInt64(fnvMixOptInt64(fnvMixOptInt64(fnvMixOptInt64(fnvMixOptInt64(fnvMixOptInt64(fnvMixOptInt64(fnvMixStr(fnvMixBool(h, m.Available), m.SourceURL), m.SizeBytes), m.ResidentBytes), m.ContextLength), m.BlockCount), m.HeadCountKV), m.HeadDim), m.KVElementsPerToken)
	}
	h = fnvMixInt64(h, int64(len(reg.Engines)))
	for _, e := range reg.Engines {
		h = fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(h, e.Name), e.Family), e.Backend), e.Version), e.Kind), e.Path), e.Distribution)
		h = fnvMixBool(fnvMixBool(fnvMixBool(h, e.IsDefault), s.isStandaloneEngineUsable(e)), !isRem && s.isEngineChecking(e.Name))
	}
	var picksXOR, evXOR uint64
	for k, v := range s.modelLibrary.enginePicks {
		picksXOR ^= fnvMixStr(fnvMixStr(fnvMixStr(fnvMixStr(fnvOffset64, k.node), k.path), k.name), v)
	}
	for k, ev := range s.modelEvidence {
		evXOR ^= fnvMixUint64(fnvMixStr(fnvOffset64, k), ev.RecommendationFingerprint())
	}
	st := s.ensureModelCatalogUI()
	h = fnvMixUint64(fnvMixUint64(h, picksXOR), evXOR)
	return fnvMixStr(fnvMixStr(fnvMixBool(fnvMixUint64(fnvMixStr(h, st.cachedFingerprint), core.CatalogGeneration()), s.catalogEngineFilterActive()), st.engineFilter), st.engineName)
}

func (s *viewState) catalogSnapshotSignature(nk string, snap mdlCatSnap) uint64 {
	h := fnvMixInt64(fnvMixStr(fnvMixStr(fnvOffset64, nk), s.ensureModelCatalogUI().snapshotHashes[nk]), int64(len(snap.Families)))
	for _, f := range snap.Families {
		h = fnvMixStr(fnvMixInt64(fnvMixInt64(fnvMixStr(fnvMixInt64(fnvMixStr(fnvMixInt64(fnvMixStr(h, f.ID), int64(len(f.Variants))), f.BestVariant.ID), f.BestVariant.DownloadBytes), string(f.BestVariant.Fit.Level)), f.BestVariant.Fit.MemUsedBytes), f.BestVariant.Fit.MemCapBytes), f.BestVariant.Fit.ReasonCode)
	}
	return h
}

func catalogLaunchKeyFor(fam mdlCatFam, v mdlCatVar) catalogLaunchCacheKey {
	return catalogLaunchCacheKey{
		famID: fam.ID, varID: v.ID, varEngine: v.Engine, varBackend: v.Fit.Backend, varURL: v.URL,
		varFitReason: v.Fit.ReasonCode, varCtx: v.RecommendedContext, varBytes: v.DownloadBytes,
		varFitUsed: v.Fit.MemUsedBytes, varFitCap: v.Fit.MemCapBytes, varFitLevel: v.Fit.Level,
	}
}

func (s *viewState) cachedCatalogLaunchFor(fam mdlCatFam, v mdlCatVar, compute func() catalogLaunch) catalogLaunch {
	c, rev, key := s.ensureCatalogRenderCache(), s.catalogCacheRevision(), catalogLaunchKeyFor(fam, v)
	c.mu.Lock()
	c.resetForRevLocked(rev)
	if plan, ok := c.launchPlans[key]; ok {
		c.mu.Unlock()
		c.launchHits.Add(1)
		return plan
	}
	c.mu.Unlock()
	c.launchMisses.Add(1)

	plan := compute()
	outVar := plan.variant
	outVar.Fit = plan.fit
	outKey := catalogLaunchKeyFor(fam, outVar)

	c.mu.Lock()
	c.resetForRevLocked(rev)
	c.launchPlans[key] = plan
	c.launchPlans[outKey] = plan
	c.mu.Unlock()
	return plan
}

func (s *viewState) cachedCatalogFamilyInstalled(nk string, fam mdlCatFam, compute func() catalogFamilyInstalledState) catalogFamilyInstalledState {
	c := s.ensureCatalogRenderCache()
	return catalogCacheLookup(c, s.catalogCacheRevision(), c.familyInstalled, nk+"|"+fam.ID, nil, nil, compute)
}

func (s *viewState) cachedSupportedModelsCount(nk string, snap mdlCatSnap, famID, engName string, compute func() int) int {
	c := s.ensureCatalogRenderCache()
	key := catalogSupportedCountKey{nodeKey: nk, snapSig: s.catalogSnapshotSignature(nk, snap), familyID: famID, engName: engName}
	return catalogCacheLookup(c, s.catalogCacheRevision(), c.supportedCounts, key, nil, nil, compute)
}

func (s *viewState) cachedCatalogEngineFilterFamilies(nk string, snap mdlCatSnap, active string, compute func() []string) []string {
	c := s.ensureCatalogRenderCache()
	key := catalogEngineFilterKey{nodeKey: nk, snapSig: s.catalogSnapshotSignature(nk, snap), active: active}
	return slices.Clone(catalogCacheLookup(c, s.catalogCacheRevision(), c.engineFilterFamilies, key, nil, nil, func() []string {
		return slices.Clone(compute())
	}))
}

func (s *viewState) cachedFilterCatalogFamilies(nk string, families []mdlCatFam, st *modelCatalogUIState, query, locale string, compute func() ([]mdlCatFam, []mdlCatFam)) ([]mdlCatFam, []mdlCatFam) {
	c := s.ensureCatalogRenderCache()
	key := catalogFilteredKey{
		nodeKey: nk, snapSig: s.catalogSnapshotSignature(nk, mdlCatSnap{Families: families}),
		engineFilter: st.engineFilter, engineName: st.engineName, intentFilter: st.intentFilter,
		curationFilter: st.curationFilter, query: query, locale: locale,
	}
	res := catalogCacheLookup(c, s.catalogCacheRevision(), c.filteredCatalog, key, &c.filterHits, &c.filterMisses, func() catalogFilteredResult {
		compat, excl := compute()
		return catalogFilteredResult{compatible: slices.Clone(compat), excluded: slices.Clone(excl)}
	})
	return slices.Clone(res.compatible), slices.Clone(res.excluded)
}

func (s *viewState) cachedInstalledBaselineCandidates(nk string, snap mdlCatSnap, compute func() []catalogInstalledVariant) []catalogInstalledVariant {
	c := s.ensureCatalogRenderCache()
	return slices.Clone(catalogCacheLookup(c, s.catalogCacheRevision(), c.installedBaselines, s.catalogSnapshotSignature(nk, snap), nil, nil, func() []catalogInstalledVariant {
		return slices.Clone(compute())
	}))
}

func (s *viewState) cachedLaunchableSpotlight(nk string, snap mdlCatSnap, compute func() mdlCatSnap) mdlCatSnap {
	c := s.ensureCatalogRenderCache()
	return catalogCacheLookup(c, s.catalogCacheRevision(), c.launchableSpotlights, s.catalogSnapshotSignature(nk, snap), nil, nil, compute)
}
