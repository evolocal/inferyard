package pages

import (
	"hash/fnv"
	"unsafe"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func hashCatalogFilterArgs(st *modelCatalogUIState, query, locale string) uint64 {
	h := fnv.New64a()
	if st != nil {
		fnvStr(h, st.engineFilter)
		fnvStr(h, st.engineName)
		fnvStr(h, st.intentFilter)
		fnvStr(h, st.curationFilter)
	}
	fnvStr(h, query)
	fnvStr(h, locale)
	return h.Sum64()
}

// Project every variant before ranking. Only the returned slices belong to the
// current view. A service starting or stopping must not change the cached data.
func (s *viewState) filterCatalogFamilies(families []inferyard.ModelCatalogFamily, st *modelCatalogUIState, query, locale string) (compatible, excluded []inferyard.ModelCatalogFamily) {
	projHash := s.hashCatalogProjectionState()
	return s.filterCatalogFamiliesWithProj(families, st, query, locale, projHash)
}

func (s *viewState) filterCatalogFamiliesWithProj(families []inferyard.ModelCatalogFamily, st *modelCatalogUIState, query, locale string, projHash uint64) (compatible, excluded []inferyard.ModelCatalogFamily) {
	famPtr := unsafe.SliceData(families)
	filterHash := hashCatalogFilterArgs(st, query, locale)
	fc := &s.modelsCache.filtered
	if fc.valid && fc.projHash == projHash && fc.famPtr == famPtr && fc.famLen == len(families) && fc.filterHash == filterHash {
		return fc.compatible, fc.excluded
	}
	engines := s.catalogFilterEngines(st)
	targetDarwin := s.activeTargetIsDarwin()
	var candidates []inferyard.ModelCatalogFamily
	for _, fam := range families {
		projected, ok := catalogFamilyForEngineOnPlatform(fam, st.engineFilter, engines, targetDarwin)
		if !ok {
			continue
		}
		projected.Variants = s.liveCatalogVariantsWithProj(projected, st, projHash)
		if len(projected.Variants) == 0 {
			continue
		}
		projected.BestVariant = projected.Variants[0]
		if query != "" && !familyMatchesQuery(projected, query, locale) {
			continue
		}
		candidates = append(candidates, projected)
	}
	for _, fam := range catalog.RankModels(candidates, st.intentFilter) {
		if fam.BestVariant.Fit.Level == catalog.FitIncompatible {
			excluded = append(excluded, fam)
		} else {
			compatible = append(compatible, fam)
		}
	}
	*fc = catalogFilteredCache{
		valid: true, projHash: projHash, famPtr: famPtr, famLen: len(families),
		filterHash: filterHash, compatible: compatible, excluded: excluded,
	}
	return compatible, excluded
}

func (s *viewState) liveCatalogVariantsWithProj(fam inferyard.ModelCatalogFamily, st *modelCatalogUIState, projHash uint64) []inferyard.ModelCatalogVariant {
	variants := fam.Variants
	if len(variants) == 0 && fam.BestVariant.ID != "" {
		variants = []inferyard.ModelCatalogVariant{fam.BestVariant}
	}
	fam.Variants = make([]inferyard.ModelCatalogVariant, 0, len(variants))
	for _, v := range variants {
		if st.intentFilter == "long_context" {
			v = v.ForRun(v.Engine, v.Fit.Backend, catalog.LongContext)
		}
		plan := s.catalogLaunchForWithProj(fam, v, projHash)
		if plan.missingSource {
			continue
		}
		if st.intentFilter == "long_context" && plan.opt.RecommendedContext < catalog.LongContext {
			continue
		}
		v = plan.variant
		v.Fit, v.Ready = plan.fit, plan.canLaunch()
		if !v.MatchesFilters(fam.Intents, fam.MaxContext, st.intentFilter, st.curationFilter) {
			continue
		}
		fam.Variants = append(fam.Variants, v)
	}
	return fam.Variants
}

func (s *viewState) filteredRecommendation(families []inferyard.ModelCatalogFamily, st *modelCatalogUIState) int {
	for i, fam := range families {
		if st.engineName == "" {
			return i
		}
		plan := s.catalogLaunchFor(fam, fam.BestVariant)
		if plan.ready || plan.checking {
			return i
		}
	}
	return -1
}

func defaultCatalogFilter() *modelCatalogUIState {
	return &modelCatalogUIState{engineFilter: "all", intentFilter: "all", curationFilter: "all"}
}

func (s *viewState) launchableSpotlight(snap inferyard.ModelCatalogSnapshot) inferyard.ModelCatalogSnapshot {
	projHash := s.hashCatalogProjectionState()
	snapPtr := unsafe.SliceData(snap.Families)
	sc := &s.modelsCache.spotlight
	if sc.valid && sc.projHash == projHash && sc.snapPtr == snapPtr && sc.snapLen == len(snap.Families) {
		return sc.snap
	}
	out := snap
	out.Families, _ = s.filterCatalogFamiliesWithProj(snap.Families, defaultCatalogFilter(), "", "", projHash)
	out.Spotlight = catalog.BuildSpotlight(out.Families)
	*sc = catalogSpotlightCache{
		valid: true, projHash: projHash, snapPtr: snapPtr, snapLen: len(snap.Families), snap: out,
	}
	return out
}

type catalogDisplayOrderState struct {
	scopeKey string
	order    []string
}

func recordCatalogFamilyOrder(families []inferyard.ModelCatalogFamily) []string {
	order := make([]string, len(families))
	for i, fam := range families {
		order[i] = fam.ID
	}
	return order
}

// stabilizeCatalogFamilyOrder preserves the visual grid order of already-shown
// model families while browsing the same filter scope so background memory ticks
// or async local evidence arrivals update card badges in place without shuffling
// cards beneath the user's cursor.
func stabilizeCatalogFamilyOrder(st *catalogDisplayOrderState, scopeKey string, families []inferyard.ModelCatalogFamily) []inferyard.ModelCatalogFamily {
	if st == nil || len(families) <= 1 {
		return families
	}
	if st.scopeKey != scopeKey || len(st.order) == 0 {
		st.scopeKey = scopeKey
		st.order = recordCatalogFamilyOrder(families)
		return families
	}
	byID := make(map[string]inferyard.ModelCatalogFamily, len(families))
	for _, fam := range families {
		byID[fam.ID] = fam
	}
	out := make([]inferyard.ModelCatalogFamily, 0, len(families))
	seen := make(map[string]bool, len(families))
	appendUnique := func(fam inferyard.ModelCatalogFamily) {
		if !seen[fam.ID] {
			out = append(out, fam)
			seen[fam.ID] = true
		}
	}
	for _, id := range st.order {
		if fam, ok := byID[id]; ok {
			appendUnique(fam)
		}
	}
	for _, fam := range families {
		appendUnique(fam)
	}
	st.order = recordCatalogFamilyOrder(out)
	return out
}

// Resolve badges once for the entire engine list, including the alternatives.
func (s *viewState) recommendedEngineFamilies() map[string]bool {
	ids := map[string]bool{}
	raw := s.activeDevice().Snapshot
	snap := s.modelCatalogSnapshotFor(s.activeNodeID(), raw)
	if snap.Hardware.RAMTotalBytes == 0 && snap.Hardware.VRAMBytes == 0 {
		if rec, ok := core.ParseStarterRecommendation(raw); ok {
			for _, opt := range starterOptions(rec) {
				ids[opt.Engine] = true
			}
		}
		return ids
	}
	live := s.launchableSpotlight(snap)
	add := func(p inferyard.ModelCatalogSpotlightPick) {
		if fam, ok := findCatalogFamily(live.Families, p.FamilyID); ok {
			ids[core.CatalogVariantEngineFamily(fam.BestVariant)] = true
		}
	}
	if p := live.Spotlight.Primary; p != nil {
		add(*p)
	}
	for _, p := range live.Spotlight.SidePicks {
		add(p)
	}
	return ids
}
