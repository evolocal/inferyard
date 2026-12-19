package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/supervisor"
	"math"
	"strings"
	"time"
)

const (
	defaultRuntimeMemSampleInterval = 4 * time.Second
	localServiceMemPublishDeltaMB   = 16.0
	localServiceMemPublishDeltaGB   = localServiceMemPublishDeltaMB / 1024.0
)

var (
	sampleProcessTreeRSSFunc           = defaultSampleProcessTreeRSSGB
	sampleHostAvailableMemoryBytesFunc = platforms.HostAvailableMemoryBytes
	hostMemorySamplerStubbed           bool
)

func SetTestHostAvailableMemoryBytes(fn func() (int64, bool)) func() {
	prev := sampleHostAvailableMemoryBytesFunc
	prevStubbed := hostMemorySamplerStubbed
	if fn == nil {
		sampleHostAvailableMemoryBytesFunc = platforms.HostAvailableMemoryBytes
		hostMemorySamplerStubbed = false
	} else {
		sampleHostAvailableMemoryBytesFunc = fn
		hostMemorySamplerStubbed = true
	}
	return func() {
		sampleHostAvailableMemoryBytesFunc = prev
		hostMemorySamplerStubbed = prevStubbed
	}
}

func snapshotTotalMemoryBytes(hw map[string]any) (int64, bool) {
	switch v := hw["memory_total_bytes"].(type) {
	case float64:
		if v > 0 {
			return int64(v), true
		}
	case int64:
		if v > 0 {
			return v, true
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func patchSnapshotAvailableMemory(raw json.RawMessage, avail int64) (json.RawMessage, bool) {
	if len(raw) == 0 || avail < 0 {
		return nil, false
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil || doc == nil {
		return nil, false
	}
	target := doc
	if hw, ok := doc["hardware"].(map[string]any); ok && hw != nil {
		target = hw
	}
	if total, ok := snapshotTotalMemoryBytes(target); ok && avail > total {
		return nil, false
	}
	target["memory_available_bytes"] = avail
	patched, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return json.RawMessage(patched), true
}

// RefreshHostMemorySnapshot updates the cached device snapshot's live available
// host memory in place without running a full device check.
func (s *Service) RefreshHostMemorySnapshot() bool {
	if s == nil || (!hostMemorySamplerStubbed && inspectDeviceStubbed) {
		return false
	}
	avail, ok := sampleHostAvailableMemoryBytesFunc()
	if !ok || avail < 0 {
		return false
	}
	s.mu.Lock()
	if len(s.device.Snapshot) == 0 {
		s.mu.Unlock()
		_ = s.RefreshDevice()
		return false
	}
	patched, patchedOK := patchSnapshotAvailableMemory(s.device.Snapshot, avail)
	if !patchedOK {
		s.mu.Unlock()
		return false
	}
	hostCapturedAt := ptr(now())
	s.device.Snapshot = patched
	s.device.HostMemoryCapturedAt = hostCapturedAt
	snapCopy := append(json.RawMessage(nil), patched...)
	s.mu.Unlock()
	if s.Bus != nil {
		s.Bus.Publish("device.memory", map[string]any{"snapshot": snapCopy, "host_memory_captured_at": hostCapturedAt})
	}
	return true
}

func devicePoolCapturedAt(dev DeviceResponse, hw hardwareMemoryInfo) *string {
	if hw.UsingHostPool && dev.HostMemoryCapturedAt != nil {
		return dev.HostMemoryCapturedAt
	}
	return dev.CapturedAt
}

type ServiceMemoryBudget struct {
	TotalGB     float64 `json:"total_gb"`
	AvailableGB float64 `json:"available_gb"`
	UsedGB      float64 `json:"used_gb"`
	EstimatedGB float64 `json:"estimated_gb"`
	RemainingGB float64 `json:"remaining_gb"`
	Enough      bool    `json:"enough"`
	Known       bool    `json:"known"`
}

type hardwareMemoryInfo = catalog.MemoryPool

func roundMemoryGB(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*100) / 100
}

func isCPUOnlyGPULayers(gpuLayers *int) bool { return gpuLayers != nil && *gpuLayers == 0 }

func serviceUsesMemoryPool(hw hardwareMemoryInfo, svcGPULayers *int) bool {
	return hw.Unified || isCPUOnlyGPULayers(svcGPULayers) == hw.UsingHostPool
}

func parseMemoryTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	if ts, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
		return ts, true
	}
	ts, err := time.Parse(time.RFC3339, trimmed)
	return ts, err == nil
}

func serviceReflectedInSnapshot(startedAt string, capturedAt *string) bool {
	if capturedAt == nil {
		return false
	}
	capTime, okCap := parseMemoryTimestamp(*capturedAt)
	startTime, okStart := parseMemoryTimestamp(startedAt)
	return okCap && okStart && !startTime.After(capTime)
}

func parseHardwareMemoryBudget(snapshot json.RawMessage, forceHostMemory bool) hardwareMemoryInfo {
	host, primary := catalog.LaunchMemoryPools(snapshot)
	if forceHostMemory {
		return host
	}
	return primary
}

func EstimateModelWeightsAndKVGB(sizeBytes, contextSize int64, kvFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	return catalog.EstimateModelWeightsAndKVGB(sizeBytes, contextSize, kvFactor)
}

func EstimateModelWeightsAndKVGBWithArch(sizeBytes, contextSize int64, kvFactor float64, arch catalog.ModelKVArch) (weightsGB, kvGB, totalGB float64, ok bool) {
	return catalog.EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, arch)
}

func ExtraArgsKVFactor(family string, extraArgs []string) float64 {
	return catalog.ExtraArgsKVFactor(family, extraArgs)
}

func (m ModelAsset) EffectiveMemoryBytes() *int64 {
	if m.ResidentBytes != nil && *m.ResidentBytes > 0 {
		return m.ResidentBytes
	}
	return m.SizeBytes
}

func (m ModelAsset) KVArch() catalog.ModelKVArch {
	var arch catalog.ModelKVArch
	if m.BlockCount != nil && *m.BlockCount > 0 {
		arch.BlockCount = *m.BlockCount
	}
	if m.HeadCountKV != nil && *m.HeadCountKV > 0 {
		arch.KVHeadCount = *m.HeadCountKV
	}
	if m.HeadDim != nil && *m.HeadDim > 0 {
		arch.HeadDim = *m.HeadDim
	}
	if m.KVElementsPerToken != nil && *m.KVElementsPerToken > 0 {
		arch.KVElementsPerToken = *m.KVElementsPerToken
	}
	return arch
}

func modelMemInfoFromRegistry(reg registryData, model string) (int64, catalog.ModelKVArch, bool) {
	target := strings.TrimSpace(model)
	if target == "" {
		return 0, catalog.ModelKVArch{}, false
	}
	normTarget := normalizedPath(target)
	for _, entry := range reg.models {
		if entry.model.Name == target || entry.path == target || (normTarget != "" && normalizedPath(entry.path) == normTarget) {
			if memBytes := entry.model.EffectiveMemoryBytes(); memBytes != nil && *memBytes > 0 {
				return *memBytes, entry.model.KVArch(), true
			}
			return 0, catalog.ModelKVArch{}, false
		}
	}
	return 0, catalog.ModelKVArch{}, false
}

func effectiveAvailableMemoryGB(hw hardwareMemoryInfo, reflectedUsedGB, excludedReflectedGB float64) float64 {
	if !hw.Known {
		return 0
	}
	avail := hw.CapGB
	if hw.HasSnapshotFree {
		avail = min(avail, hw.SnapshotFreeGB+reflectedUsedGB+excludedReflectedGB)
	}
	return roundMemoryGB(avail)
}

func (s *Service) activeServicesMemoryForPoolLocked(reg registryData, hw hardwareMemoryInfo, excludeServiceID string, capturedAt *string) (usedGB, reflectedUsedGB, excludedReflectedGB float64) {
	seen := map[*engineEntry]bool{}
	entryUsage := func(e *engineEntry) float64 {
		if e.state.EstimatedMemoryGB > 0 {
			return e.state.EstimatedMemoryGB
		}
		if sizeBytes, arch, ok := modelMemInfoFromRegistry(reg, cmp.Or(e.state.ModelName, e.state.Model)); ok {
			if _, _, est, ok := EstimateModelWeightsAndKVGBWithArch(sizeBytes, e.state.ContextSize, 1.0, arch); ok {
				return est
			}
		}
		return 0
	}
	accumulate := func(e *engineEntry) {
		if e == nil || seen[e] {
			return
		}
		seen[e] = true
		if (e.state.State != "starting" && e.state.State != "running") || (hw.Known && !serviceUsesMemoryPool(hw, e.state.GPULayers)) {
			return
		}
		usage := entryUsage(e)
		if usage <= 0 {
			return
		}
		reflected := e.state.State == "running" && serviceReflectedInSnapshot(e.state.StartedAt, capturedAt)
		if excludeServiceID != "" && e.state.ServiceID == excludeServiceID {
			if reflected {
				excludedReflectedGB += usage
			}
			return
		}
		usedGB += usage
		if reflected {
			reflectedUsedGB += usage
		}
	}
	for _, e := range s.services {
		accumulate(e)
	}
	for id, prep := range s.preparingServices {
		if (excludeServiceID != "" && id == excludeServiceID) || (hw.Known && !serviceUsesMemoryPool(hw, prep.gpuLayers)) {
			continue
		}
		if e := s.services[id]; e != nil && (e.state.State == "starting" || e.state.State == "running") {
			continue
		}
		if prep.estimatedMemoryGB > 0 {
			usedGB += prep.estimatedMemoryGB
		}
	}
	return roundMemoryGB(usedGB), roundMemoryGB(reflectedUsedGB), roundMemoryGB(excludedReflectedGB)
}

func (s *Service) CheckServiceMemoryBudget(model, engine string, contextSize int64) ServiceMemoryBudget {
	reg := s.registry()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkServiceMemoryBudgetWithArgsLocked(model, engine, contextSize, nil, nil, reg)
}

func (s *Service) CheckServiceMemoryBudgetForRequest(req StandaloneStartRequest) ServiceMemoryBudget {
	reg := s.registry()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkServiceMemoryBudgetWithArgsLocked(req.Model, req.Engine, req.ContextSize, req.GPULayers, req.ExtraArgs, reg)
}

func engineFamilyFromRegistry(reg registryData, engine string) string {
	target := strings.TrimSpace(engine)
	for _, e := range reg.engines {
		if e.engine.Name == target || e.path == target {
			return e.family
		}
	}
	return "llama-cpp"
}

func (s *Service) checkServiceMemoryBudgetWithArgsLocked(model, engine string, contextSize int64, gpuLayers *int, extraArgs []string, reg registryData) ServiceMemoryBudget {
	model, engine = strings.TrimSpace(model), strings.TrimSpace(engine)
	excludeID := ""
	if model != "" && engine != "" {
		excludeID = ServiceIDFor(model, engine)
	}
	hw := parseHardwareMemoryBudget(s.device.Snapshot, isCPUOnlyGPULayers(gpuLayers))
	used, reflectedUsed, excludedReflected := s.activeServicesMemoryForPoolLocked(reg, hw, excludeID, devicePoolCapturedAt(s.device, hw))
	availGB := effectiveAvailableMemoryGB(hw, reflectedUsed, excludedReflected)
	var est float64
	var estKnown bool
	if sizeBytes, arch, ok := modelMemInfoFromRegistry(reg, model); ok {
		_, _, est, estKnown = EstimateModelWeightsAndKVGBWithArch(sizeBytes, contextSize, ExtraArgsKVFactor(engineFamilyFromRegistry(reg, engine), extraArgs), arch)
	}
	remaining := roundMemoryGB(max(0, availGB-used))
	known := hw.Known && estKnown
	return ServiceMemoryBudget{
		TotalGB: hw.TotalGB, AvailableGB: availGB, UsedGB: used, EstimatedGB: est,
		RemainingGB: remaining, Enough: !known || est <= remaining+1e-6, Known: known,
	}
}

func ServiceMemoryUsage(state EngineState) (gb float64, measured bool, known bool) {
	if state.RuntimeMemoryGB != nil && *state.RuntimeMemoryGB > 0 {
		return roundMemoryGB(*state.RuntimeMemoryGB), true, true
	}
	if state.EstimatedMemoryGB > 0 {
		return roundMemoryGB(state.EstimatedMemoryGB), false, true
	}
	return 0, false, false
}

func (s *Service) hasActiveOrPreparingServicesLocked() bool {
	for _, e := range s.services {
		if e != nil && (e.state.State == "starting" || e.state.State == "running") {
			return true
		}
	}
	return len(s.preparingServices) > 0
}

func (s *Service) CurrentServiceMemorySummary() ServiceMemoryBudget {
	s.mu.Lock()
	if !s.hasActiveOrPreparingServicesLocked() {
		hw := parseHardwareMemoryBudget(s.device.Snapshot, false)
		s.mu.Unlock()
		if !hw.Known {
			return ServiceMemoryBudget{Enough: true}
		}
		availGB := effectiveAvailableMemoryGB(hw, 0, 0)
		remaining := roundMemoryGB(max(0, availGB))
		return ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: availGB, RemainingGB: remaining, Enough: remaining > 0, Known: true}
	}
	s.mu.Unlock()

	reg := s.registry()
	s.mu.Lock()
	hw := parseHardwareMemoryBudget(s.device.Snapshot, false)
	used, reflectedUsed, _ := s.activeServicesMemoryForPoolLocked(reg, hw, "", devicePoolCapturedAt(s.device, hw))
	s.mu.Unlock()
	if !hw.Known {
		return ServiceMemoryBudget{UsedGB: used, Enough: true}
	}
	availGB := effectiveAvailableMemoryGB(hw, reflectedUsed, 0)
	remaining := roundMemoryGB(max(0, availGB-used))
	return ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: availGB, UsedGB: used, RemainingGB: remaining, Enough: remaining > 0, Known: true}
}

func sampleProcessTreeRSSGB(pids []int) *float64 { return sampleProcessTreeRSSFunc(pids) }

func defaultSampleProcessTreeRSSGB(pids []int) *float64 {
	return supervisor.SampleProcessTreeMemoryGB(context.Background(), pids, true)
}

func entryProcessPIDsLocked(e *engineEntry) []int {
	if e == nil {
		return nil
	}
	if len(e.pidSnapshot) > 0 {
		return e.pidSnapshot
	}
	if e.state.Pid > 0 {
		return []int{int(e.state.Pid)}
	}
	return nil
}

func (s *Service) maybeSampleRuntimeMemory(e *engineEntry, lastSample *time.Time, force bool) {
	if e == nil || (!force && lastSample != nil && !lastSample.IsZero() && time.Since(*lastSample) < cmp.Or(s.runtimeMemInterval, defaultRuntimeMemSampleInterval)) {
		return
	}
	s.mu.Lock()
	running, pids := e.state.State == "running", entryProcessPIDsLocked(e)
	s.mu.Unlock()
	if !running || len(pids) == 0 {
		return
	}
	sampled := sampleProcessTreeRSSGB(pids)
	if lastSample != nil {
		*lastSample = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.state.State != "running" || !serviceRuntimeMemoryChanged(e.state.RuntimeMemoryGB, sampled) {
		return
	}
	e.state.RuntimeMemoryGB = sampled
	s.Bus.Publish("services.memory", map[string]any{"services": s.managedServicesLocked(), "engine": clone(e.state)})
}

func serviceRuntimeMemoryChanged(prev, cur *float64) bool {
	if (prev == nil) != (cur == nil) {
		return true
	}
	if prev == nil {
		return false
	}
	return math.Abs(*cur-*prev) >= localServiceMemPublishDeltaGB
}
