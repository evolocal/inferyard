package platforms

import "inferyard/internal/catalog"

const (
	polyDiskComfortHeadroom int64 = 10 * GIB
	pcRAMComfortHeadroom    int64 = 2 * GIB
	pcVRAMComfortHeadroom   int64 = 1 * GIB
)

// PolystrataFitLevel returns "tight" near hardware headroom limits, else "fits".
func PolystrataFitLevel(
	backend string,
	engineCore string,
	ramTotal int64,
	ramAvailable *int64,
	estRAM int64,
	diskFree int64,
	needDisk int64,
	metalBudget *int64,
	vram *int64,
	minVRAM int64,
	besideGiB float64,
	polyRAMNeedGB *float64,
) string {
	if diskFree-needDisk < polyDiskComfortHeadroom ||
		(ramAvailable != nil && *ramAvailable < int64(float64(estRAM)*0.6)) {
		return "tight"
	}
	if backend == "metal" {
		if metalBudget != nil && estRAM > int64(float64(*metalBudget)*0.85) {
			return "tight"
		}
		return "fits"
	}
	if vram != nil && *vram < minVRAM+pcVRAMComfortHeadroom {
		return "tight"
	}
	if engineCore == "strata-poly" {
		tight := (vram != nil && float64(*vram)/float64(GIB) < besideGiB+3.0) ||
			(polyRAMNeedGB != nil && float64(ramTotal)/float64(GIB) < *polyRAMNeedGB+2.0)
		if tight {
			return "tight"
		}
		return "fits"
	}
	if ramTotal < estRAM+pcRAMComfortHeadroom {
		return "tight"
	}
	return "fits"
}

// Startup also requires a supported runtime and enough installation space.
// Apply those checks before choosing a variant for each family.
func starterCards(hardware map[string]any, snap catalog.RecommendationSnapshot, polyFits []map[string]any) (map[string]map[string]any, catalog.Spotlight, bool) {
	packs := map[string]map[string]any{}
	for _, item := range polyFits {
		packs[asString(item["model_id"])] = item
	}
	gpu := starterGPU(hardware, snap.Hardware)
	ninfer := ninferGPU(hardware)
	osVersion := parseVersion(hardware["os_version"], 3)
	metalReady := gpu != nil && osVersion != nil && compareVersionTuple(osVersion, MinMacOSMetal) >= 0
	cards := map[string]map[string]any{}
	var families []catalog.RecommendedModel
	lowDisk := false
	for _, fam := range snap.Families {
		var selected []catalog.RecommendedVariant
		for _, v := range fam.Variants {
			if v.Fit.Level == catalog.FitIncompatible {
				lowDisk = lowDisk || v.Fit.ReasonCode == "insufficient_disk"
				continue
			}
			item := starterCard(v, packs, gpu, ninfer, metalReady)
			if item == nil {
				continue
			}
			item["estimated_ram_bytes"] = v.Fit.MemUsedBytes
			item["recommended_context"] = v.RecommendedContext
			if v.Evidence != nil {
				item["benchmark"] = starterBenchmark(v)
			}
			if len(v.RecommendedArgs) > 0 {
				item["recommended_args"] = v.RecommendedArgs
			}
			cards[v.ID] = item
			selected = append(selected, v)
		}
		if len(selected) > 0 {
			fam.Variants = selected
			families = append(families, fam)
		}
	}
	return cards, catalog.BuildSpotlight(catalog.RankModels(families, "all")), lowDisk
}

func starterCard(v catalog.RecommendedVariant, packs map[string]map[string]any, gpu, ninfer map[string]any, metalReady bool) map[string]any {
	device := gpu
	if v.Fit.Backend == "cpu" {
		device = nil
	}
	var item map[string]any
	switch v.Engine {
	case "strata", "strata-poly":
		item = packs[v.ID]
		if item == nil || asString(item["backend"]) != v.Fit.Backend {
			return nil
		}
	case "mlx-lm", "omlx", "vllm":
		if v.Fit.Backend == "metal" && !metalReady {
			return nil
		}
	case "ninfer":
		if ninfer == nil {
			return nil
		}
		device = ninfer
	}
	if item == nil {
		item = map[string]any{
			"model_id": v.ID, "model_title": v.Title.En, "engine": v.Engine, "backend": v.Fit.Backend,
			"family": v.Engine, "size": nil, "engine_core": nil, "model_format": v.Format,
			"fit_level": string(v.Fit.Level), "estimated_download_bytes": v.DownloadBytes, "_gpu": device,
		}
	}
	return item
}

func starterGPU(hardware map[string]any, hw catalog.HardwareProfile) map[string]any {
	switch hw.Backend {
	case "metal":
		return AppleMetalGPUSummary(hardware)
	case "cuda", "hip":
		for _, d := range asMapSlice(asMap(hardware["gpu"])["devices"]) {
			if asInt64Default(d["memory_total_bytes"], 0) != hw.VRAMBytes {
				continue
			}
			if hw.Backend == "cuda" {
				return NVIDIAGPUSummary(d, &hw.VRAMBytes)
			}
			return map[string]any{"vendor": "amd", "name": d["name"], "vram_bytes": hw.VRAMBytes}
		}
	}
	return nil
}
