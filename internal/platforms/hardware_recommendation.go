package platforms

import (
	"inferyard/internal/catalog"
	"strings"
)

var blockedNullFields = []string{
	"engine", "backend", "model_id", "model_title", "family", "size", "engine_core", "model_format",
	"fit_level", "recommended_context", "estimated_download_bytes", "estimated_ram_bytes", "gpu",
}

// Pack installation has additional device, conversion and scratch-space
// requirements. Check the same accelerator selected for catalog evaluation.
func evaluatePolystrata(hardware map[string]any, models []map[string]any, accelerators []AcceleratorCandidate, hw catalog.HardwareProfile) ([]map[string]any, []string) {
	if _, hasModelsDisk := hardware["models_disk_free_bytes"]; hasModelsDisk {
		if free, ok := validBytes(hardware["disk_free_bytes"]); ok && free < DefaultRuntimeDiskBytes {
			return nil, []string{"insufficient_disk"}
		}
	}
	avx512 := asBoolPtr(asMap(hardware["cpu_features"])["avx512"])
	var fitting []map[string]any
	var rejects []string
	for _, acc := range accelerators {
		if acc.Backend != hw.Backend {
			continue
		}
		if acc.Backend != "metal" && asInt64Default(acc.GPU["vram_bytes"], 0) != hw.VRAMBytes {
			continue
		}
		for _, model := range models {
			if has, ok := platformSupportsBackend(model["platforms"], hw.Platform, acc.Backend); !has || !ok {
				continue
			}
			item, reason := polystrataStarterItem(model, hw, acc, avx512)
			if reason != "" {
				rejects = append(rejects, reason)
				continue
			}
			fitting = append(fitting, item)
		}
		break
	}
	return fitting, dedupeStrings(rejects)
}

func polystrataStarterItem(model map[string]any, hw catalog.HardwareProfile, acc AcceleratorCandidate, avx512 *bool) (map[string]any, string) {
	minVRAM := asInt64Default(model["min_vram_bytes"], 0)
	besideGiB := asFloat64Default(model["vram_beside_gib"], 12)
	core := asString(model["engine_core"])
	vram := hw.VRAMBytes
	if acc.Backend != "metal" && (vram+vramTierTolerance < minVRAM || core == "strata-poly" && float64(vram)/float64(GIB) < besideGiB+2) {
		return nil, "insufficient_vram"
	}
	estRAM := estimatedRAMBytes(model, acc.Backend, &vram)
	metalBudget := macMetalBudgetBytes(hw.RAMTotalBytes)
	needGB := polyRAMNeedGB(model, &vram)
	ramOK := hw.RAMTotalBytes+pcRAMTolerance >= estRAM
	if acc.Backend == "metal" {
		ramOK = estRAM <= metalBudget
	} else if core == "strata-poly" {
		ramOK = float64(hw.RAMTotalBytes)/float64(GIB) >= needGB-polyRAMToleranceGB
	}
	if !ramOK {
		return nil, "insufficient_ram"
	}
	needDisk := PolystrataTotalDiskBytes(model, hw.Platform, false, avx512, DefaultRuntimeDiskBytes)
	if *hw.DiskFreeBytes < needDisk {
		return nil, "insufficient_disk"
	}
	level := PolystrataFitLevel(acc.Backend, core, hw.RAMTotalBytes, hw.RAMAvailableBytes, estRAM, *hw.DiskFreeBytes, needDisk, &metalBudget, &vram, minVRAM, besideGiB, &needGB)
	return map[string]any{
		"engine": "polystrata", "backend": acc.Backend, "model_id": model["id"], "model_title": model["title"],
		"family": model["family"], "size": model["size"], "engine_core": model["engine_core"], "model_format": model["model_format"],
		"fit_level": level, "estimated_download_bytes": model["download_bytes"], "_gpu": acc.GPU,
	}, ""
}

func publicStarterItem(item map[string]any, tier string) map[string]any {
	out := make(map[string]any, len(item))
	for k, v := range item {
		if k == "quality_rank" || strings.HasPrefix(k, "_") {
			continue
		}
		out[k] = cloneAny(v)
	}
	if tier != "" {
		out["tier"] = tier
	}
	return out
}

func blockedStarterResult(reason string, diskFree *int64, notes []string) map[string]any {
	out := map[string]any{
		"definition":      StarterDefinition,
		"status":          "blocked",
		"reason":          reason,
		"notes":           dedupeStrings(notes),
		"alternatives":    []map[string]any{},
		"disk_free_bytes": nil,
	}
	if diskFree != nil {
		out["disk_free_bytes"] = *diskFree
	}
	for _, field := range blockedNullFields {
		out[field] = nil
	}
	return out
}

func starterRecommendationReason(chosen map[string]any, polyRejects []string) string {
	if asString(chosen["engine"]) == "polystrata" {
		return "polystrata_hardware_fit"
	}
	if asMap(chosen["benchmark"]) != nil {
		return "benchmark_hardware_fit"
	}
	for _, pair := range []struct{ reject, code string }{
		{"insufficient_disk", "fallback_llama_cpp_insufficient_disk_for_polystrata"},
		{"insufficient_ram", "fallback_llama_cpp_insufficient_ram_for_polystrata"},
		{"insufficient_vram", "fallback_llama_cpp_insufficient_vram_for_polystrata"},
	} {
		if stringSliceContains(polyRejects, pair.reject) {
			return pair.code
		}
	}
	return "fallback_llama_cpp_no_compatible_polystrata_gpu"
}

func collectPolystrataNotes(hardware map[string]any, notes *[]string) {
	if asString(hardware["platform"]) == "Darwin" && hardware["apple_silicon"] == true {
		clt := asBoolPtr(hardware["xcode_clt_installed"])
		if clt != nil && !*clt {
			*notes = append(*notes, "xcode_clt_missing")
		}
	}
	if avx2 := asBoolPtr(asMap(hardware["cpu_features"])["avx2"]); avx2 != nil && !*avx2 {
		*notes = append(*notes, "cpu_missing_avx2_experimental_build")
	}
	if asString(hardware["platform"]) == "Windows" {
		if pf, ok := validBytes(hardware["page_file_total_bytes"]); ok && pf < 16*GIB {
			*notes = append(*notes, "windows_page_file_low")
		}
	}
}

// RecommendStarter recommends a starter engine and model from observed hardware.
func RecommendStarter(hardware map[string]any, _ []map[string]any) map[string]any {
	cat, err := loadStarterCatalog()
	if err != nil {
		return blockedStarterResult("catalog_unavailable", nil, nil)
	}
	diskFree, notes := effectiveDisk(hardware)
	hw := catalog.ExtractHardwareProfileFromMap(hardware)
	hw.DiskFreeBytes = diskFree
	if diskFree == nil {
		return blockedStarterResult("disk_space_unavailable", nil, notes)
	}
	if hw.RAMTotalBytes <= 0 && hw.RAMAvailableBytes == nil {
		return blockedStarterResult("host_memory_unavailable", diskFree, notes)
	}

	accs, poolNotes := CollectPolystrataAccelerators(hardware)
	notes = append(notes, poolNotes...)
	var polyFits []map[string]any
	var polyRejects []string
	if len(accs) > 0 && hw.RAMTotalBytes > 0 {
		polyFits, polyRejects = evaluatePolystrata(hardware, cat.polyModels, accs, hw)
	} else if len(accs) > 0 {
		notes = append(notes, "total_memory_unverified")
	}

	if hw.RAMTotalBytes <= 0 {
		hw.RAMTotalBytes = *hw.RAMAvailableBytes
	}
	snap := catalog.RecommendCatalog(cat.models, cat.evidence, hw, catalog.RecommendOptions{})
	cards, spot := starterCards(hardware, snap, polyFits)
	if spot.Primary == nil {
		return blockedStarterResult(starterBlockedReason(snap, polyRejects), diskFree, notes)
	}
	notes = starterNotes(hardware, cards[spot.Primary.ArtifactID], hw, notes)
	return starterResult(spot, cards, polyFits, polyRejects, notes, *diskFree)
}

func starterBlockedReason(snap catalog.RecommendationSnapshot, polyRejects []string) string {
	lowDisk := false
	for _, fam := range snap.Families {
		for _, v := range fam.Variants {
			switch v.Fit.ReasonCode {
			case "launch_memory":
				// This candidate already passed the disk check. Larger packs
				// may need more disk space, but freeing it won't help this one.
				if v.HardwareFit().UsesVRAMBudget() {
					return "insufficient_vram"
				}
				return "insufficient_host_memory"
			case "insufficient_disk":
				lowDisk = true
			}
		}
	}
	if lowDisk || stringSliceContains(polyRejects, "insufficient_disk") {
		return "insufficient_disk_space"
	}
	return "insufficient_host_memory"
}

func starterNotes(hardware, chosen map[string]any, hw catalog.HardwareProfile, notes []string) []string {
	if asString(chosen["engine"]) == "polystrata" {
		collectPolystrataNotes(hardware, &notes)
	}
	estRAM := asInt64Default(chosen["estimated_ram_bytes"], 0)
	if hw.RAMAvailableBytes != nil && *hw.RAMAvailableBytes < int64(float64(estRAM)*0.6) {
		notes = append(notes, "host_available_memory_tight")
	}

	return notes
}

func starterResult(spot catalog.Spotlight, cards map[string]map[string]any, polyFits []map[string]any, polyRejects, notes []string, diskFree int64) map[string]any {
	chosen := cards[spot.Primary.ArtifactID]
	estRAM := asInt64Default(chosen["estimated_ram_bytes"], 0)
	alts := make([]map[string]any, 0, len(spot.SidePicks))
	tiers := map[string]string{spot.Primary.ArtifactID: "best"}
	for _, pick := range spot.SidePicks {
		item := cards[pick.ArtifactID]
		tier := "balanced"
		if asInt64Default(item["estimated_ram_bytes"], 0) < estRAM*2/3 {
			tier = "lightweight"
		}
		alts = append(alts, publicStarterItem(item, tier))
		tiers[pick.ArtifactID] = tier
	}
	result := publicStarterItem(chosen, "best")
	result["definition"] = StarterDefinition
	result["status"] = "recommended"
	result["disk_free_bytes"] = diskFree
	result["reason"] = starterRecommendationReason(chosen, polyRejects)
	result["gpu"] = cloneAny(chosen["_gpu"])
	result["notes"] = dedupeStrings(notes)
	result["alternatives"] = alts
	var polyList []map[string]any
	for _, item := range polyFits {
		id := asString(item["model_id"])
		if card := cards[id]; card != nil {
			polyList = append(polyList, publicStarterItem(card, tiers[id]))
		}
	}
	if len(polyList) > 0 {
		result["polystrata_models"] = polyList
	}
	return result
}
