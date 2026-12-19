package platforms

import (
	"sort"

	"inferyard/internal/catalog"
)

var recommendationLimitations = []string{
	"memory_estimates_require_live_preflight",
	"runtime_backend_and_model_compatibility_require_verification",
	"accelerator_execution_requires_verified_backend_and_service_binding",
}

type recommendHardwareState struct {
	availPtr *int64
	metal    map[string]any
	gpus     []map[string]any
	threads  int64
}

func detectRecommendHardwareState(hardware map[string]any) recommendHardwareState {
	var st recommendHardwareState
	if a, ok := validBytes(hardware["memory_available_bytes"]); ok {
		st.availPtr = &a
	}
	devices := asMapSlice(asMap(hardware["gpu"])["devices"])
	if asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true {
		for _, d := range devices {
			if d["metal_supported"] == true {
				st.metal = d
				break
			}
		}
	}
	st.gpus = filterRecommendGPUs(devices)
	logicalCPUs := asInt64Default(hardware["logical_cpus"], 0)
	if logicalCPUs <= 0 {
		logicalCPUs = 2
	}
	st.threads = min(int64(8), max(int64(1), logicalCPUs/2))
	return st
}

func filterRecommendGPUs(devices []map[string]any) []map[string]any {
	gpus := []map[string]any{}
	for _, g := range devices {
		v := g["vendor"]
		if v != nil && asString(v) != "nvidia" {
			continue
		}
		if _, ok := strictInt(g["memory_free_bytes"]); !ok {
			continue
		}
		if _, ok := strictInt(g["memory_total_bytes"]); !ok {
			continue
		}
		if _, hasIdx := g["index"]; !hasIdx {
			continue
		}
		gpus = append(gpus, g)
	}
	sort.SliceStable(gpus, func(i, j int) bool {
		return asInt64Default(gpus[i]["memory_free_bytes"], 0) > asInt64Default(gpus[j]["memory_free_bytes"], 0)
	})
	return gpus
}

func selectRecommendGPU(gpus []map[string]any, gpuEstimate int64, modelLoaded bool) map[string]any {
	freeNeed := gpuEstimate
	if modelLoaded {
		freeNeed = GIB / 2
	}
	for _, g := range gpus {
		if asInt64Default(g["memory_total_bytes"], 0) >= gpuEstimate &&
			asInt64Default(g["memory_free_bytes"], 0) >= freeNeed {
			return g
		}
	}
	return nil
}

func recommendCandidateMode(hw recommendHardwareState, gpu map[string]any, hostFits bool) (string, string) {
	mode := "blocked"
	switch {
	case hw.metal != nil && hostFits:
		mode = "metal"
	case gpu != nil && hostFits:
		mode = "cuda"
	case hostFits:
		mode = "cpu"
	}
	switch mode {
	case "metal":
		return mode, "unified_memory_fit_estimate"
	case "cuda":
		return mode, "gpu_and_memory_fit_estimate"
	case "cpu":
		return mode, "host_memory_fit_estimate"
	default:
		if hw.availPtr == nil {
			return mode, "host_memory_unavailable"
		}
		return mode, "insufficient_host_memory"
	}
}

func estimateRecommendStartupBytes(model map[string]any, size, ctxSize int64) int64 {
	arch := catalog.ModelKVArch{
		BlockCount:         asInt64Default(model["block_count"], 0),
		KVHeadCount:        asInt64Default(model["head_count_kv"], 0),
		HeadDim:            asInt64Default(model["head_dim"], 0),
		KVElementsPerToken: asInt64Default(model["kv_elements_per_token"], 0),
	}
	if _, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(size, ctxSize, 1.0, arch); ok {
		return max(size, int64(totalGB*float64(GIB)))
	}
	return max(size, 256*MIB)
}

func buildRecommendCandidate(model map[string]any, hw recommendHardwareState, modelLoaded bool, targetContext int64) map[string]any {
	size := asInt64Default(model["size_bytes"], 0)
	ctxSize := targetContext
	if ctxSize <= 0 {
		ctxLen := asInt64Default(model["context_length"], 0)
		if ctxLen <= 0 {
			ctxLen = 4096
		}
		ctxSize = min(int64(8192), ctxLen)
	}
	startup := estimateRecommendStartupBytes(model, size, ctxSize)
	gpuEstimate := int64(float64(size)*1.2) + GPUReserve
	if targetContext > 0 {
		gpuEstimate = max(gpuEstimate, startup)
	}
	var availVal int64
	if hw.availPtr != nil {
		availVal = *hw.availPtr
	}
	reserve := max(MinAvailableMemoryBytes, min(8*GIB, availVal-startup-GIB/2))
	needed := startup + reserve
	if modelLoaded {
		needed = reserve
	}
	hostFits := hw.availPtr != nil && *hw.availPtr >= needed
	gpu := selectRecommendGPU(hw.gpus, gpuEstimate, modelLoaded)
	mode, modeReason := recommendCandidateMode(hw, gpu, hostFits)

	var gpuIdx, gpuName, estGPUMem any
	if mode == "cuda" {
		gpuIdx, gpuName = gpu["index"], gpu["name"]
	} else if mode == "metal" {
		gpuName = hw.metal["name"]
	}
	if mode != "metal" {
		estGPUMem = gpuEstimate
	}
	return map[string]any{
		"model_path":                 model["path"],
		"model_name":                 model["name"],
		"mode":                       mode,
		"gpu_index":                  gpuIdx,
		"gpu_name":                   gpuName,
		"estimated_gpu_memory_bytes": estGPUMem,
		"min_available_memory_bytes": reserve,
		"min_disk_bytes":             5 * GIB,
		"context_size":               ctxSize,
		"threads":                    hw.threads,
		"reason":                     modeReason,
	}
}

func sortRecommendCandidates(candidates []map[string]any) {
	sort.SliceStable(candidates, func(i, j int) bool {
		mi, mj := asString(candidates[i]["mode"]), asString(candidates[j]["mode"])
		accelI := mi != "cuda" && mi != "metal"
		accelJ := mj != "cuda" && mj != "metal"
		if accelI != accelJ {
			return !accelI
		}
		blkI, blkJ := mi == "blocked", mj == "blocked"
		if blkI != blkJ {
			return !blkI
		}
		return asString(candidates[i]["model_path"]) < asString(candidates[j]["model_path"])
	})
}

func unavailableModelsReason(models []map[string]any) string {
	shared := ""
	for _, m := range models {
		r := asString(m["reason"])
		if r == "" {
			return "invalid_or_unreadable_gguf"
		}
		if shared == "" {
			shared = r
		} else if shared != r {
			return "invalid_or_unreadable_gguf"
		}
	}
	if shared == "" {
		return "invalid_or_unreadable_gguf"
	}
	return shared
}

func hasAnyAvailableModel(models []map[string]any) bool {
	for _, m := range models {
		if asString(m["status"]) == "available" {
			return true
		}
	}
	return false
}

func resolveRecommendDecision(
	hardware map[string]any, models, candidates []map[string]any, availPtr *int64, selected map[string]any,
) (map[string]any, any) {
	var reason any
	switch {
	case len(models) == 0:
		reason = "no_local_model"
	case !hasAnyAvailableModel(models):
		reason = unavailableModelsReason(models)
	case len(candidates) == 0:
		reason = "chat_template_unavailable"
	case availPtr == nil:
		reason = "host_memory_unavailable"
	case selected == nil:
		reason = "insufficient_host_memory"
	}
	if len(candidates) > 0 {
		diskFree, hasDisk := validBytes(hardware["disk_free_bytes"])
		if !hasDisk {
			return nil, "output_disk_unavailable"
		}
		if diskFree < 5*GIB {
			return nil, "insufficient_output_disk"
		}
	}
	return selected, reason
}

// Recommend selects an explicit local execution mode for discovered GGUF models, matching device_preflight.py:recommend.
func Recommend(hardware map[string]any, models []map[string]any, modelLoaded bool) map[string]any {
	return RecommendWithContext(hardware, models, modelLoaded, 0)
}

// RecommendWithContext selects a local execution mode using targetContext for
// memory estimation when targetContext > 0, or the default min(8192, model context)
// cap when targetContext <= 0.
func RecommendWithContext(hardware map[string]any, models []map[string]any, modelLoaded bool, targetContext int64) map[string]any {
	hw := detectRecommendHardwareState(hardware)
	candidates := []map[string]any{}
	for _, model := range models {
		if asString(model["status"]) != "available" || model["chat_template_available"] == false {
			continue
		}
		candidates = append(candidates, buildRecommendCandidate(model, hw, modelLoaded, targetContext))
	}
	sortRecommendCandidates(candidates)

	var selected map[string]any
	for _, c := range candidates {
		if asString(c["mode"]) != "blocked" {
			selected = c
			break
		}
	}
	selected, reason := resolveRecommendDecision(hardware, models, candidates, hw.availPtr, selected)

	status := "blocked"
	var selectedAny any
	if selected != nil {
		status = "recommended"
		selectedAny = selected
	}
	return map[string]any{
		"status":      status,
		"selected":    selectedAny,
		"reason":      reason,
		"candidates":  candidates,
		"limitations": append([]string(nil), recommendationLimitations...),
	}
}
