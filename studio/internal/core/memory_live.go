package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/catalog"
)

const cachedMemoryPoolSlotCount = 8

type cachedMemoryPoolEntry struct {
	raw     []byte
	host    catalog.MemoryPool
	primary catalog.MemoryPool
}

var (
	memoryPoolCacheMu    sync.RWMutex
	memoryPoolCacheSlots [cachedMemoryPoolSlotCount]cachedMemoryPoolEntry
	memoryPoolCacheNext  int
	memoryPoolParseCount atomic.Int64
)

func MemoryPoolParseCount() int64 {
	return memoryPoolParseCount.Load()
}

func cachedLaunchMemoryPools(snapshot json.RawMessage) (host, primary catalog.MemoryPool) {
	if len(snapshot) == 0 {
		return catalog.MemoryPool{}, catalog.MemoryPool{}
	}
	memoryPoolCacheMu.RLock()
	for i := range memoryPoolCacheSlots {
		e := &memoryPoolCacheSlots[i]
		if len(e.raw) == len(snapshot) && bytes.Equal(e.raw, snapshot) {
			h, p := e.host, e.primary
			memoryPoolCacheMu.RUnlock()
			return h, p
		}
	}
	memoryPoolCacheMu.RUnlock()

	memoryPoolParseCount.Add(1)
	host, primary = catalog.LaunchMemoryPools(snapshot)
	memoryPoolCacheMu.Lock()
	for i := range memoryPoolCacheSlots {
		e := &memoryPoolCacheSlots[i]
		if len(e.raw) == len(snapshot) && bytes.Equal(e.raw, snapshot) {
			h, p := e.host, e.primary
			memoryPoolCacheMu.Unlock()
			return h, p
		}
	}
	slot := &memoryPoolCacheSlots[memoryPoolCacheNext]
	slot.raw = append(slot.raw[:0], snapshot...)
	slot.host, slot.primary = host, primary
	memoryPoolCacheNext = (memoryPoolCacheNext + 1) % cachedMemoryPoolSlotCount
	memoryPoolCacheMu.Unlock()
	return host, primary
}

func cachedHardwareMemoryBudget(snapshot json.RawMessage, forceHost bool) catalog.MemoryPool {
	h, p := cachedLaunchMemoryPools(snapshot)
	return pick(forceHost, h, p)
}

type HardwareFitStatus string

const (
	HardwareFitUnknown HardwareFitStatus = "unknown"
	HardwareFitOptimal HardwareFitStatus = "optimal"
	HardwareFitFits    HardwareFitStatus = "fits"
	HardwareFitTight   HardwareFitStatus = "tight"
	HardwareFitExceeds HardwareFitStatus = "exceeds_hardware_budget"
)

type HardwareFit struct {
	Status      HardwareFitStatus `json:"status"`
	Known       bool              `json:"known"`
	Fits        bool              `json:"fits"`
	Pool        string            `json:"pool,omitempty"`
	TotalGB     float64           `json:"total_gb"`
	CapGB       float64           `json:"cap_gb"`
	EstimatedGB float64           `json:"estimated_gb"`
	WeightsGB   float64           `json:"weights_gb"`
	KVGB        float64           `json:"kv_gb"`
	HeadroomGB  float64           `json:"headroom_gb"`
	UsageRatio  float64           `json:"usage_ratio"`
}

type LiveLaunchabilityStatus string

const (
	LiveLaunchUnknown               LiveLaunchabilityStatus = "unknown"
	LiveLaunchRunnableNow           LiveLaunchabilityStatus = "runnable_now"
	LiveLaunchRunnableAfterStop     LiveLaunchabilityStatus = "runnable_after_stop"
	LiveLaunchExceedsLiveFree       LiveLaunchabilityStatus = "exceeds_live_free"
	LiveLaunchExceedsHardwareBudget LiveLaunchabilityStatus = "exceeds_hardware_budget"
)

type LiveLaunchability struct {
	Status                LiveLaunchabilityStatus `json:"status"`
	Known                 bool                    `json:"known"`
	RunnableNow           bool                    `json:"runnable_now"`
	RunnableAfterStop     bool                    `json:"runnable_after_stop"`
	EstimatedGB           float64                 `json:"estimated_gb"`
	LiveFreeGB            float64                 `json:"live_free_gb"`
	AvailableAfterStopGB  float64                 `json:"available_after_stop_gb"`
	ManagedUsedGB         float64                 `json:"managed_used_gb"`
	ReclaimableGB         float64                 `json:"reclaimable_gb"`
	ReclaimableBytes      int64                   `json:"reclaimable_bytes"`
	ShortfallNowGB        float64                 `json:"shortfall_now_gb"`
	ShortfallAfterStopGB  float64                 `json:"shortfall_after_stop_gb"`
	ReclaimableServiceIDs []string                `json:"reclaimable_service_ids,omitempty"`
}

type DualLayerMemoryAssessment struct {
	Hardware HardwareFit         `json:"hardware"`
	Live     LiveLaunchability   `json:"live"`
	Budget   ServiceMemoryBudget `json:"budget"`
}

func hardwarePoolName(hw catalog.MemoryPool) string {
	switch {
	case !hw.Known:
		return ""
	case hw.Unified:
		return "unified"
	case hw.UsingHostPool:
		return "host_ram"
	default:
		return "vram"
	}
}

func classifyHardwareFit(hw catalog.MemoryPool, weightsGB, kvGB, estGB float64, estOK bool) HardwareFit {
	fit := HardwareFit{
		Status:      HardwareFitUnknown,
		Pool:        hardwarePoolName(hw),
		TotalGB:     hw.TotalGB,
		CapGB:       hw.CapGB,
		EstimatedGB: estGB,
		WeightsGB:   weightsGB,
		KVGB:        kvGB,
	}
	if !hw.Known || !estOK || hw.CapGB <= 0 {
		return fit
	}
	fit.Known = true
	fit.HeadroomGB = roundMemoryGB(max(0, hw.CapGB-estGB))
	fit.UsageRatio = math.Round((estGB/hw.CapGB)*1000) / 1000
	switch {
	case estGB > hw.CapGB+1e-6:
		fit.Status, fit.Fits = HardwareFitExceeds, false
	case fit.UsageRatio >= 0.85:
		fit.Status, fit.Fits = HardwareFitTight, true
	case hw.CapGB >= estGB*1.35:
		fit.Status, fit.Fits = HardwareFitOptimal, true
	default:
		fit.Status, fit.Fits = HardwareFitFits, true
	}
	return fit
}

func buildDualLayerAssessment(
	hw catalog.MemoryPool,
	weightsGB, kvGB, estGB float64,
	estOK bool,
	usedGB, reflectedGB, exclReflectedGB float64,
	reclaimableIDs []string,
) DualLayerMemoryAssessment {
	availAfterStop := effectiveAvailableMemoryGB(hw, reflectedGB, exclReflectedGB)
	remNow := roundMemoryGB(max(0, availAfterStop-usedGB))
	ids := slices.Clone(reclaimableIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	reclaimableGB := roundMemoryGB(max(0, availAfterStop-remNow))
	if len(ids) == 0 {
		reclaimableGB = 0
	}
	reclaimableBytes := int64(math.Round(reclaimableGB * float64(catalog.GiB)))

	hwFit := classifyHardwareFit(hw, weightsGB, kvGB, estGB, estOK)
	known := hw.Known && estOK
	live := LiveLaunchability{
		Status:                LiveLaunchUnknown,
		Known:                 known,
		EstimatedGB:           estGB,
		LiveFreeGB:            remNow,
		AvailableAfterStopGB:  availAfterStop,
		ManagedUsedGB:         usedGB,
		ReclaimableGB:         reclaimableGB,
		ReclaimableBytes:      reclaimableBytes,
		ReclaimableServiceIDs: ids,
	}
	if known {
		live.ShortfallNowGB = roundMemoryGB(max(0, estGB-remNow))
		live.ShortfallAfterStopGB = roundMemoryGB(max(0, estGB-availAfterStop))
		switch {
		case !hwFit.Fits:
			live.Status = LiveLaunchExceedsHardwareBudget
		case estGB <= remNow+1e-6:
			live.Status, live.RunnableNow, live.RunnableAfterStop = LiveLaunchRunnableNow, true, true
		case estGB <= availAfterStop+1e-6 && len(ids) > 0 && reclaimableGB > 0:
			live.Status, live.RunnableAfterStop = LiveLaunchRunnableAfterStop, true
		default:
			live.Status = LiveLaunchExceedsLiveFree
		}
	}
	budget := ServiceMemoryBudget{
		TotalGB:     hw.TotalGB,
		AvailableGB: availAfterStop,
		UsedGB:      usedGB,
		EstimatedGB: estGB,
		RemainingGB: remNow,
		Enough:      !known || estGB <= remNow+1e-6,
		Known:       known,
	}
	return DualLayerMemoryAssessment{Hardware: hwFit, Live: live, Budget: budget}
}

func activeServicesSliceMemoryForPool(
	services []EngineState,
	hw catalog.MemoryPool,
	excludeID string,
	capturedAt *string,
) (used, reflected, exclReflected float64, reclaimableIDs []string) {
	capTime, capErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(str(capturedAt)))
	seen := map[string]bool{}
	for _, st := range services {
		if (st.State != "starting" && st.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, st.GPULayers)) {
			continue
		}
		id := serviceLabel(st)
		if id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		usage, _, _ := ServiceMemoryUsage(st)
		if usage <= 0 {
			continue
		}
		startTime, startErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(st.StartedAt))
		ref := st.State == "running" && capErr == nil && startErr == nil && !startTime.After(capTime)
		if excludeID != "" && (st.ServiceID == excludeID || id == excludeID) {
			if ref {
				exclReflected += usage
			}
			continue
		}
		used += usage
		if ref {
			reflected += usage
		}
		if id != "" && !st.LeaseProtected {
			reclaimableIDs = append(reclaimableIDs, id)
		}
	}
	return roundMemoryGB(used), roundMemoryGB(reflected), roundMemoryGB(exclReflected), reclaimableIDs
}

func (s *Service) reclaimableServiceIDsForPoolLocked(hw catalog.MemoryPool, excludeID string) []string {
	var ids []string
	seen := map[*engineEntry]bool{}
	seenIDs := map[string]bool{}
	for k, e := range s.services {
		if e == nil || seen[e] || (e.state.State != "starting" && e.state.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, e.state.GPULayers)) {
			continue
		}
		seen[e] = true
		id := pickStr(k == primaryEngineServiceKey, serviceLabel(e.state), cmp.Or(e.state.ServiceID, k))
		if excludeID != "" && (e.state.ServiceID == excludeID || id == excludeID) {
			continue
		}
		if id != "" && !seenIDs[id] {
			seenIDs[id] = true
			ids = append(ids, id)
		}
	}
	for id, prep := range s.preparingServices {
		if (excludeID != "" && id == excludeID) || (hw.Known && !serviceUsesMemoryPool(hw, prep.gpuLayers)) {
			continue
		}
		if e := s.services[id]; e != nil && (e.state.State == "starting" || e.state.State == "running") {
			continue
		}
		if prep.estimatedMemoryGB > 0 && id != "" && !seenIDs[id] {
			seenIDs[id] = true
			ids = append(ids, id)
		}
	}
	for _, id := range s.localOwnerReclaimableIDsLocked(hw, excludeID) {
		if id != "" && !seenIDs[id] {
			seenIDs[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func AssessDualLayerMemory(
	snapshot json.RawMessage,
	capturedAt *string,
	activeServices []EngineState,
	m ModelAsset,
	engineFamily string,
	contextSize int64,
	gpuLayers *int,
	extraArgs []string,
	excludeServiceID string,
) DualLayerMemoryAssessment {
	hw := cachedHardwareMemoryBudget(snapshot, isCPUOnlyGPULayers(gpuLayers))
	used, ref, excl, ids := activeServicesSliceMemoryForPool(activeServices, hw, strings.TrimSpace(excludeServiceID), capturedAt)
	fam := cmp.Or(strings.TrimSpace(engineFamily), "llama-cpp")
	w, kv, est, estOK := EstimateModelAssetMemory(m, fam, contextSize, ExtraArgsKVFactor(fam, extraArgs))
	return buildDualLayerAssessment(hw, w, kv, est, estOK, used, ref, excl, ids)
}

func (s *Service) assessModelAssetLocked(
	m ModelAsset,
	hasModel bool,
	modelName, engineName string,
	contextSize int64,
	gpuLayers *int,
	extraArgs []string,
	reg registryData,
) DualLayerMemoryAssessment {
	modelName, engineName = strings.TrimSpace(modelName), strings.TrimSpace(engineName)
	hw := cachedHardwareMemoryBudget(s.device.Snapshot, isCPUOnlyGPULayers(gpuLayers))
	excludeID := pickStr(modelName != "" && engineName != "", ServiceIDFor(modelName, engineName), "")
	used, ref, excl := s.activeServicesMemoryForPoolLocked(reg, hw, excludeID, devicePoolCapturedAt(s.device, hw))
	ids := s.reclaimableServiceIDsForPoolLocked(hw, excludeID)
	var w, kv, est float64
	var estOK bool
	if hasModel {
		fam := "llama-cpp"
		if i := slices.IndexFunc(reg.engines, func(e registryEntry) bool { return e.engine.Name == engineName || e.path == engineName }); i >= 0 {
			fam = cmp.Or(reg.engines[i].family, reg.engines[i].engine.Family, "llama-cpp")
		}
		w, kv, est, estOK = EstimateModelAssetMemory(m, fam, contextSize, ExtraArgsKVFactor(fam, extraArgs))
	}
	return buildDualLayerAssessment(hw, w, kv, est, estOK, used, ref, excl, ids)
}

func (s *Service) AssessServiceMemory(req StandaloneStartRequest) DualLayerMemoryAssessment {
	reg := s.registry()
	m, ok := modelAssetFromRegistry(reg, req.Model)
	s.refreshLocalOwner(nil)
	return withMu(&s.mu, func() DualLayerMemoryAssessment {
		return s.assessModelAssetLocked(m, ok, req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
	})
}

func (s *Service) AssessModelAssetMemory(m ModelAsset, engineName string, contextSize int64, gpuLayers *int, extraArgs []string) DualLayerMemoryAssessment {
	reg := s.registry()
	s.refreshLocalOwner(nil)
	return withMu(&s.mu, func() DualLayerMemoryAssessment {
		return s.assessModelAssetLocked(m, true, m.Name, engineName, contextSize, gpuLayers, extraArgs, reg)
	})
}

func (s *Service) AssessNodeServiceMemory(nodeID string, req StandaloneStartRequest) (DualLayerMemoryAssessment, *ApiError) {
	if isLocalNode(nodeID) {
		return s.AssessServiceMemory(req), nil
	}
	nd, err := s.sweepNodeData(nodeID, false)
	if err != nil {
		return DualLayerMemoryAssessment{}, err
	}
	mIdx := slices.IndexFunc(nd.models, func(m ModelAsset) bool { return m.Name == strings.TrimSpace(req.Model) })
	var m ModelAsset
	if mIdx >= 0 {
		m = nd.models[mIdx]
	}
	fam := "llama-cpp"
	if eIdx := slices.IndexFunc(nd.engines, func(e EngineAsset) bool { return e.Name == strings.TrimSpace(req.Engine) }); eIdx >= 0 {
		fam = cmp.Or(nd.engines[eIdx].Family, "llama-cpp")
	}
	excludeID := pickStr(strings.TrimSpace(req.Model) != "" && strings.TrimSpace(req.Engine) != "", ServiceIDFor(req.Model, req.Engine), "")
	hw := cachedHardwareMemoryBudget(nd.dev.Snapshot, isCPUOnlyGPULayers(req.GPULayers))
	return AssessDualLayerMemory(nd.dev.Snapshot, devicePoolCapturedAt(nd.dev, hw), nd.services, m, fam, req.ContextSize, req.GPULayers, req.ExtraArgs, excludeID), nil
}

func patchSnapshotHostAvailableMemory(raw json.RawMessage, avail int64) (json.RawMessage, bool) {
	doc, ok := unjson[map[string]any](raw)
	if !ok || doc == nil {
		return nil, false
	}
	target := pick(obj(doc["hardware"]) != nil, obj(doc["hardware"]), doc)
	if total := integer(target["memory_total_bytes"]); total != nil && *total > 0 && avail > *total {
		return nil, false
	}
	target["memory_available_bytes"] = avail
	patched, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(patched), true
}

func mergeDeviceRefreshSnapshot(devSnap json.RawMessage, preserveHostMem bool, hostMemBytes int64, hostCapturedAt *string) (json.RawMessage, *string) {
	if preserveHostMem {
		if patched, ok := patchSnapshotHostAvailableMemory(devSnap, hostMemBytes); ok {
			return patched, hostCapturedAt
		}
	}
	return devSnap, nil
}
