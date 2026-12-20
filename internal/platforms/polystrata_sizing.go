package platforms

import (
	"sync"

	"inferyard/internal/catalog"
)

const (
	DefaultRuntimeDiskBytes  int64 = 2 * GIB
	ResumeRuntimeDiskBytes   int64 = 256 * MIB
	GGUFWorkDiskBytes        int64 = 512 * MIB
	StrataMTPDiskBytes       int64 = 8_000_000_000
	MacPackHeadroomBytes     int64 = 6 * GIB
	GGUFHeadroomBytes        int64 = 2 * GIB
	fallbackEmptyCatalogSize int64 = 24 * GIB
)

type starterCatalog struct {
	models     *catalog.RawCatalog
	evidence   map[string][]catalog.RawEvidence
	polyModels []map[string]any
}

var (
	starterCatMu    sync.Mutex
	starterCatFP    string
	starterCatValue *starterCatalog
)

func strataPackBytes(entry map[string]any, system string, avx512 *bool) int64 {
	var size int64
	if system == "Darwin" {
		size = asInt64Default(entry["mac_pack_bytes"], 0)
	} else {
		size = asInt64Default(entry["arena_bytes"], 0)
	}
	if system != "Darwin" && avx512 != nil && *avx512 {
		if conv := asInt64Default(entry["avx512_conversion_bytes"], 0); conv > size {
			size = conv
		}
	}
	return size
}

// PolystrataModelDiskBytes matches polystrata_sizing.py:polystrata_model_disk_bytes.
func PolystrataModelDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool) int64 {
	isPack := asString(entry["model_format"]) == "strata_pack"
	if hasGGUFPath {
		if isPack {
			return max(GGUFWorkDiskBytes, strataPackBytes(entry, system, avx512)+GGUFHeadroomBytes)
		}
		return GGUFWorkDiskBytes
	}
	if rawMin, exists := entry["min_disk_bytes"]; exists && rawMin != nil {
		return asInt64Default(rawMin, 0)
	}
	download := asInt64Default(entry["download_bytes"], 0)
	if isPack {
		headroom := StrataMTPDiskBytes
		if system == "Darwin" {
			headroom = MacPackHeadroomBytes
		}
		return download + strataPackBytes(entry, system, avx512) + headroom
	}
	draft := asInt64Default(asMap(entry["gguf_sources"])["draft_bytes"], 0)
	return download + draft + GGUFHeadroomBytes
}

// PolystrataTotalDiskBytes matches polystrata_sizing.py:polystrata_total_disk_bytes.
func PolystrataTotalDiskBytes(entry map[string]any, system string, hasGGUFPath bool, avx512 *bool, runtimeBytes int64) int64 {
	return PolystrataModelDiskBytes(entry, system, hasGGUFPath, avx512) + runtimeBytes
}

func starterBenchmark(v catalog.RecommendedVariant) map[string]any {
	ev := v.Evidence
	suite := ev.Suite
	if suite == "" {
		suite = "zh-core"
	}
	var passed, total, passRate, speedTPS, speedMetric, peakMem any
	if ev.Passed != nil {
		passed = int64(*ev.Passed)
	}
	if ev.Total != nil {
		total = int64(*ev.Total)
	}
	if ev.PassRate != nil {
		passRate = *ev.PassRate
	}
	if ev.SpeedTPS != nil {
		speedTPS = *ev.SpeedTPS
	}
	if ev.SpeedMetric != nil {
		speedMetric = *ev.SpeedMetric
	}
	if ev.PeakMemBytes != nil {
		peakMem = *ev.PeakMemBytes
	}
	return map[string]any{
		"suite":          suite,
		"reasoning_mode": ev.ReasoningMode,
		"bundle_version": ev.BundleVersion,
		"scorer_version": ev.ScorerVersion,
		"passed":         passed,
		"total":          total,
		"pass_rate":      passRate,
		"speed_tps":      speedTPS,
		"speed_metric":   speedMetric,
		"reference_only": v.ReferenceOnly,
		"peak_mem_bytes": peakMem,
		"hardware_label": ev.HardwareLabel,
	}
}

func projectPolystrataModel(art catalog.RawArtifact, prof catalog.RawProfile) map[string]any {
	engine := prof.Engine
	modelFormat := art.Format
	if modelFormat == "" {
		modelFormat = "gguf"
	}
	entry := map[string]any{
		"id":             art.ID,
		"title":          art.Title.En,
		"model_format":   modelFormat,
		"download_bytes": art.DownloadBytes,
		"quality_rank":   int64(prof.QualityRank),
	}

	ps := art.Sources.Polystrata
	family, size, core := "", art.Quantization, engine
	if ps != nil {
		family = ps.Family
		if ps.Size != "" {
			size = ps.Size
		}
		if ps.EngineCore != "" {
			core = ps.EngineCore
		}
	}
	entry["family"] = family
	entry["size"] = size
	entry["engine_core"] = core
	if prof.Platforms != nil {
		entry["platforms"] = cloneAny(prof.Platforms)
	}
	if prof.MinVRAMBytes != nil {
		entry["min_vram_bytes"] = *prof.MinVRAMBytes
	}
	addPackSizing(entry, prof)
	if ps != nil && ps.GGUFSources != nil {
		gs := map[string]any{
			"huggingface_repo": ps.GGUFSources.HuggingFaceRepo,
			"filename":         ps.GGUFSources.Filename,
		}
		if ps.GGUFSources.DraftBytes != nil {
			gs["draft_bytes"] = *ps.GGUFSources.DraftBytes
		}
		entry["gguf_sources"] = gs
	}
	return entry
}

func addPackSizing(entry map[string]any, prof catalog.RawProfile) {
	if prof.PolystrataSizing != nil {
		sz := prof.PolystrataSizing
		if sz.ArenaBytes > 0 {
			entry["arena_bytes"] = sz.ArenaBytes
		}
		if sz.RAMNeededBytes > 0 {
			entry["ram_needed_bytes"] = sz.RAMNeededBytes
		}
		if sz.MacResidentBytes > 0 {
			entry["mac_resident_bytes"] = sz.MacResidentBytes
		}
		if sz.MacPackBytes > 0 {
			entry["mac_pack_bytes"] = sz.MacPackBytes
		}
		if sz.AVX512ConversionBytes > 0 {
			entry["avx512_conversion_bytes"] = sz.AVX512ConversionBytes
		}
		if sz.VRAMBesideGiB != nil {
			entry["vram_beside_gib"] = *sz.VRAMBesideGiB
		}
	}
}

// LoadStarterCatalog supplies pack sizing to the provisioning preflight.
func LoadStarterCatalog() (map[string]any, error) {
	cat, err := loadStarterCatalog()
	if err != nil {
		return nil, err
	}
	return map[string]any{"polystrata_models": cat.polyModels}, nil
}

func loadStarterCatalog() (*starterCatalog, error) {
	fp := catalog.CachedBundleFingerprint()
	starterCatMu.Lock()
	defer starterCatMu.Unlock()
	if starterCatValue != nil && starterCatFP == fp {
		return starterCatValue, nil
	}
	raw, ev, _, err := catalog.LoadBestCatalog()
	if err != nil {
		return nil, err
	}
	cat := &starterCatalog{models: raw, evidence: ev}
	for _, fam := range raw.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		for _, art := range fam.Artifacts {
			for _, prof := range art.Profiles {
				if art.Sources.Polystrata != nil && (prof.Engine == "strata" || prof.Engine == "strata-poly") {
					cat.polyModels = append(cat.polyModels, projectPolystrataModel(art, prof))
				}
			}
		}
	}
	starterCatFP, starterCatValue = fp, cat
	return cat, nil
}
