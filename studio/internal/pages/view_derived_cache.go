package pages

import (
	"cmp"
	"hash/fnv"
	"strings"
	"unsafe"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

type sweepCacheFingerprint struct {
	dataPtr       *core.SweepRecord
	len           int
	sweepsPartial bool
	hasError      bool
	version       uint64
}

type sweepLookupCache struct {
	valid  bool
	fp     sweepCacheFingerprint
	byNode map[string]sweepRunLookup
}

func (s *viewState) markSweepsChanged() {
	s.sweepsVersion++
}

func (s *viewState) currentSweepFingerprint() sweepCacheFingerprint {
	return sweepCacheFingerprint{
		dataPtr:       unsafe.SliceData(s.sweeps),
		len:           len(s.sweeps),
		sweepsPartial: s.sweepsPartial,
		hasError:      s.sweepsError != nil,
		version:       s.sweepsVersion,
	}
}

type reportSweepMapCache struct {
	valid      bool
	reportsPtr *core.UnifiedReportSummary
	reportsLen int
	sweepFP    sweepCacheFingerprint
	sweepByRef map[string]string
	hasSweeps  bool
}

type historyRunsCache struct {
	valid         bool
	batchesPtr    *core.BatchSummary
	batchesLen    int
	standalonePtr *core.RunSummary
	standaloneLen int
	scannedAt     string
	runs          []core.RunSummary
}

func (s *viewState) cachedHistoryRuns() []core.RunSummary {
	batchesPtr := unsafe.SliceData(s.history.Batches)
	standalonePtr := unsafe.SliceData(s.history.StandaloneRuns)
	c := &s.historyRunsCache
	if c.valid &&
		c.batchesPtr == batchesPtr && c.batchesLen == len(s.history.Batches) &&
		c.standalonePtr == standalonePtr && c.standaloneLen == len(s.history.StandaloneRuns) &&
		c.scannedAt == s.history.ScannedAt {
		return c.runs
	}
	capHint := len(s.history.StandaloneRuns) + len(s.history.Batches)*2
	runs, seen := make([]core.RunSummary, 0, capHint), make(map[string]bool, capHint)
	add := func(r core.RunSummary) {
		if !seen[r.Path] {
			seen[r.Path] = true
			runs = append(runs, r)
		}
	}
	for _, b := range s.history.Batches {
		for _, r := range b.Runs {
			add(r)
		}
	}
	for _, r := range s.history.StandaloneRuns {
		add(r)
	}
	*c = historyRunsCache{
		valid: true, batchesPtr: batchesPtr, batchesLen: len(s.history.Batches),
		standalonePtr: standalonePtr, standaloneLen: len(s.history.StandaloneRuns),
		scannedAt: s.history.ScannedAt, runs: runs,
	}
	return runs
}

type sweepStaleCacheKey struct {
	updatedAt        string
	hwCapturedAt     string
	nodeID           string
	deviceCapturedAt string
	engineVerHash    uint64
}

type sweepStaleCacheEntry struct {
	key   sweepStaleCacheKey
	stale bool
}

func hashEngineVersions(engines []core.EngineAsset) uint64 {
	h := fnv.New64a()
	for _, e := range engines {
		_, _ = h.Write([]byte(e.Name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(e.Version))
		_, _ = h.Write([]byte{1})
	}
	return h.Sum64()
}

func (s *viewState) cachedSweepHardwareStale(r *sweepResultState, rec core.SweepRecord) bool {
	if s.service == nil || rec.State == core.SweepStateRunning {
		return false
	}
	nodeID := cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID)
	var devCapturedAt string
	var engHash uint64
	if nodeID == core.LocalNodeID {
		devCapturedAt = emptyText(s.device.CapturedAt)
		engHash = hashEngineVersions(s.registry.Engines)
	} else if node, ok := s.findNode(nodeID); ok {
		devCapturedAt = emptyText(node.DeviceSnapshot.CapturedAt)
		engHash = hashEngineVersions(core.ProjectNodeRegistry(node).Engines)
	}
	key := sweepStaleCacheKey{
		updatedAt:        rec.UpdatedAt,
		hwCapturedAt:     rec.Hardware.CapturedAt,
		nodeID:           nodeID,
		deviceCapturedAt: devCapturedAt,
		engineVerHash:    engHash,
	}
	if entry, ok := r.staleCache[rec.ID]; ok && entry.key == key {
		return entry.stale
	}
	stale := s.service.SweepHardwareStale(rec)
	setMap(&r.staleCache, rec.ID, sweepStaleCacheEntry{key: key, stale: stale})
	return stale
}

type reportViewDerivedCache struct {
	facetsValid      bool
	facetsIndex      *core.ReportIndex
	facetsRunCount   int
	facets           reportBatchFacets
	orderedValid     bool
	orderedIndex     *core.ReportIndex
	orderedRunCount  int
	orderedSort      int
	orderedAllDecode bool
	orderedRuns      []int
	reqValid         bool
	reqIndex         *core.ReportIndex
	reqRun           int
	reqCount         int
	reqQuery         string
	reqFilter        string
	reqLang          string
	filteredReqs     []indexedReportRequest
	flagsValid       bool
	flagsIndex       *core.ReportIndex
	flagsRun         int
	flagsReqCount    int
	hasScored        bool
	hasUnscorable    bool
}

func (r *reportViewState) batchFacets() reportBatchFacets {
	if r == nil || r.index == nil || len(r.index.Runs) <= 1 {
		return reportBatchFacets{}
	}
	d := &r.derived
	if d.facetsValid && d.facetsIndex == r.index && d.facetsRunCount == len(r.index.Runs) {
		return d.facets
	}
	d.facets = analyzeReportBatch(r.index.Runs)
	d.facetsIndex, d.facetsRunCount, d.facetsValid = r.index, len(r.index.Runs), true
	return d.facets
}

func (r *reportViewState) orderedRunIndices(facets reportBatchFacets) []int {
	if r == nil || r.index == nil {
		return nil
	}
	d := &r.derived
	if d.orderedValid &&
		d.orderedIndex == r.index && d.orderedRunCount == len(r.index.Runs) &&
		d.orderedSort == r.overviewSort && d.orderedAllDecode == facets.allDecodeSpeed {
		return d.orderedRuns
	}
	d.orderedRuns = orderedBatchRunIndices(r.index.Runs, r.overviewSort, facets.allDecodeSpeed)
	d.orderedIndex, d.orderedRunCount, d.orderedSort, d.orderedAllDecode, d.orderedValid =
		r.index, len(r.index.Runs), r.overviewSort, facets.allDecodeSpeed, true
	return d.orderedRuns
}

func (r *reportViewState) filteredRequests(c *ui.Context, requests []core.ReportRequest) []indexedReportRequest {
	lang := uiLang(c)
	d := &r.derived
	if d.reqValid &&
		d.reqIndex == r.index && d.reqRun == r.run && d.reqCount == len(requests) &&
		d.reqQuery == r.requestsQuery && d.reqFilter == r.requestsFilter && d.reqLang == lang {
		return d.filteredReqs
	}
	d.filteredReqs = filterReportRequests(c, requests, r.requestsQuery, r.requestsFilter)
	d.reqIndex, d.reqRun, d.reqCount, d.reqQuery, d.reqFilter, d.reqLang, d.reqValid =
		r.index, r.run, len(requests), r.requestsQuery, r.requestsFilter, lang, true
	return d.filteredReqs
}

func (r *reportViewState) requestQualityFlags(requests []core.ReportRequest) (hasScored, hasUnscorable bool) {
	d := &r.derived
	if d.flagsValid && d.flagsIndex == r.index && d.flagsRun == r.run && d.flagsReqCount == len(requests) {
		return d.hasScored, d.hasUnscorable
	}
	d.hasScored, d.hasUnscorable = reportRequestQualityFlags(requests)
	d.flagsIndex, d.flagsRun, d.flagsReqCount, d.flagsValid = r.index, r.run, len(requests), true
	return d.hasScored, d.hasUnscorable
}
