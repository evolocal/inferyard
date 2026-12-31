package platforms

import (
	"slices"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
)

func publicStarterItem(item map[string]any, roles []string) map[string]any {
	out := make(map[string]any, len(item))
	for k, v := range item {
		if k != "quality_rank" && !strings.HasPrefix(k, "_") {
			out[k] = cloneAny(v)
		}
	}
	setIf(out, len(roles) > 0, "roles", slices.Clone(roles))
	return out
}

func blockedStarterResult(reason string, diskFree *int64, notes []string) map[string]any {
	return map[string]any{
		"definition":        StarterDefinition,
		"status":            "blocked",
		"reason":            reason,
		"quality_floor":     catalog.DefaultQualityFloor,
		"below_floor_count": 0,
		"frontier":          []map[string]any{},
		"notes":             dedupeStrings(notes),
		"disk_free_bytes":   ptrVal(diskFree),
		"gpu":               nil,
	}
}

func buildStarterFrontierResponse(
	hardware map[string]any,
	hw catalog.HardwareProfile,
	snap catalog.RecommendationSnapshot,
	families []catalog.RecommendedModel,
	cards map[string]map[string]any,
	polyFits []map[string]any,
	polyRejects []string,
	gpu map[string]any,
	diskFree *int64,
	notes []string,
) map[string]any {
	ranked := catalog.RankModels(families, "all")
	frontier := catalog.BuildFrontier(ranked, "all", catalog.DefaultQualityFloor)
	if len(frontier.Points) == 0 {
		if len(families) == 0 {
			lowDisk, lowVRAM := false, false
			for _, fam := range snap.Families {
				for _, v := range fam.Variants {
					if v.Fit.ReasonCode == "launch_memory" {
						return blockedStarterResult(pick(v.HardwareFit().UsesVRAMBudget(), "insufficient_vram", "insufficient_host_memory"), diskFree, notes)
					}
					lowVRAM = lowVRAM || v.Fit.ReasonCode == "insufficient_vram"
					lowDisk = lowDisk || v.Fit.ReasonCode == "insufficient_disk"
				}
			}
			if lowDisk || slices.Contains(polyRejects, "insufficient_disk") {
				return blockedStarterResult("insufficient_disk_space", diskFree, notes)
			}
			return blockedStarterResult(pick(lowVRAM, "insufficient_vram", "insufficient_host_memory"), diskFree, notes)
		}
		out := blockedStarterResult("no_qualified_frontier", diskFree, notes)
		out["quality_floor"], out["below_floor_count"] = frontier.QualityFloor, frontier.BelowFloorCount
		return out
	}
	frontierItems, hasPoly, hasTightMem := make([]map[string]any, 0, len(frontier.Points)), false, false
	var chosenGPU any
	for _, pt := range frontier.Points {
		item := cards[pt.ArtifactID+"|"+pt.Engine]
		if item == nil {
			continue
		}
		if chosenGPU == nil && item["_gpu"] != nil {
			chosenGPU = item["_gpu"]
		}
		if caps, ok := engine.CapabilitiesOf(asString(item["engine"])); ok && caps.SupportsCustomSizing {
			hasPoly = true
		}
		estRAM := asInt64Default(item["estimated_ram_bytes"], 0)
		if hw.RAMAvailableBytes != nil && *hw.RAMAvailableBytes < int64(float64(estRAM)*0.6) {
			hasTightMem = true
		}
		entry := publicStarterItem(item, pt.Roles)
		if pt.Total > 0 {
			bench := map[string]any{}
			if prev, ok := entry["benchmark"].(map[string]any); ok {
				for k, v := range prev {
					bench[k] = v
				}
			}
			bench["suite"] = firstNonBlankText(asString(bench["suite"]), "zh-core")
			if mode := firstNonBlankText(pt.ReasoningMode, asString(bench["reasoning_mode"])); mode != "" {
				bench["reasoning_mode"] = mode
			}
			bench["passed"] = int64(pt.Passed)
			bench["total"] = int64(pt.Total)
			bench["pass_rate"] = pt.PassRate
			bench["speed_tps"] = pt.SpeedTPS
			bench["speed_metric"] = pt.SpeedMetric
			bench["reference_only"] = pt.ReferenceOnly
			entry["benchmark"] = bench
		}
		frontierItems = append(frontierItems, entry)
	}
	if chosenGPU == nil {
		chosenGPU = gpu
	}
	if hasPoly {
		clt, avx2 := asBoolPtr(hardware["xcode_clt_installed"]), asBoolPtr(asMap(hardware["cpu_features"])["avx2"])
		pf, okPF := validBytes(hardware["page_file_total_bytes"])
		notes = appendIf(notes, asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true && clt != nil && !*clt, "xcode_clt_missing")
		notes = appendIf(notes, avx2 != nil && !*avx2, "cpu_missing_avx2_experimental_build")
		notes = appendIf(notes, asString(hardware["platform"]) == "Windows" && okPF && pf < 16*GIB, "windows_page_file_low")
	}
	notes = appendIf(notes, hasTightMem, "host_available_memory_tight")
	reason := "pareto_frontier_hardware_fit"
	if hasPoly {
		reason = "polystrata_hardware_fit"
	}
	result := map[string]any{
		"definition":        StarterDefinition,
		"status":            "recommended",
		"quality_floor":     frontier.QualityFloor,
		"below_floor_count": frontier.BelowFloorCount,
		"frontier":          frontierItems,
		"disk_free_bytes":   *diskFree,
		"reason":            reason,
		"gpu":               cloneAny(chosenGPU),
		"notes":             dedupeStrings(notes),
	}
	var polyList []map[string]any
	for _, item := range polyFits {
		if id := asString(item["model_id"]); cards[id+"|polystrata"] != nil {
			polyList = append(polyList, publicStarterItem(cards[id+"|polystrata"], nil))
		}
	}
	setIf(result, len(polyList) > 0, "polystrata_models", polyList)
	return result
}
