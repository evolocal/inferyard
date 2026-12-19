package core

import (
	"cmp"
	"slices"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
)

// RankedModelEngines chooses the pinned or preferred build within each
// compatible family, then compares those builds for the selected model.
func RankedModelEngines(model ModelAsset, engines []EngineAsset, evidence ModelEvidenceSummary) []EngineAsset {
	if !model.Available {
		return nil
	}
	groups := map[string][]EngineAsset{}
	var families []string
	for _, eng := range engines {
		if !CompatibleStandaloneEngine(model, eng) {
			continue
		}
		eng.Family = cmp.Or(eng.Family, "llama-cpp")
		if len(groups[eng.Family]) == 0 {
			families = append(families, eng.Family)
		}
		groups[eng.Family] = append(groups[eng.Family], eng)
	}
	for _, group := range groups {
		slices.SortStableFunc(group, compareModelEngineVersions)
	}
	if len(families) == 0 {
		return nil
	}
	if len(families) == 1 {
		return groups[families[0]]
	}
	preferred := preferredModelEngine(model)
	candidates := make([]catalog.Candidate, 0, len(families))
	for _, family := range families {
		priority := -modelEnginePriority(model, family)
		if family == preferred {
			priority = 1
		}
		rec := evidence.RecommendationRecord(groups[family][0])
		candidates = append(candidates, catalog.Candidate{QualityRank: priority, Evidence: rec.Measurement})
	}
	var matches []EngineAsset
	for _, i := range catalog.RankCandidates(candidates, "all") {
		matches = append(matches, groups[families[i]]...)
	}
	return matches
}

func preferredModelEngine(model ModelAsset) string {
	if model.SourceURL == "" {
		return ""
	}
	if entry, ok := CatalogEntryByURL(model.SourceURL); ok && entry.Kind == CatalogModel && entry.Format == model.Format {
		return entry.Family
	}
	// A directory's source receipt stores its repository URL without /tree/<revision>.
	if model.Format == "directory" {
		repo, _, _ := strings.Cut(strings.TrimRight(model.SourceURL, "/"), "/tree/")
		for _, entry := range cachedCatalogSnapshot().entries {
			if entry.Kind == CatalogModel && entry.Format == "directory" &&
				(strings.HasPrefix(entry.URL, repo+"/tree/") || strings.HasPrefix(entry.MirrorURL, repo+"/tree/")) {
				return entry.Family
			}
		}
	}
	return ""
}

func compareModelEngineVersions(a, b EngineAsset) int {
	if a.Family == "llama-cpp" {
		prismA, prismB := EngineVariantLabel(a) != "", EngineVariantLabel(b) != ""
		if prismA != prismB {
			if prismA {
				return 1
			}
			return -1
		}
	}
	return CompareEnginePreference(a, b, "", "")
}

func modelEnginePriority(model ModelAsset, family string) int {
	switch model.Format {
	case "gguf":
		if family == "llama-cpp" {
			return 0
		}
	case "directory":
		if family == "vllm" {
			return 2
		}
		if (model.QuantFormat == "mlx" && family == "mlx-lm") || (model.QuantFormat != "mlx" && family == "omlx") {
			return 0
		}
	case "strata_pack":
		if family == inferyard.PolystrataFamily {
			return 0
		}
	}
	return 1
}

// CatalogVariantEngineFamily names the engine that loads the acquired asset.
// Older catalog profiles also use "strata" for managed PolyStrata packs.
func CatalogVariantEngineFamily(v inferyard.ModelCatalogVariant) string {
	if v.PolystrataFamily != "" || v.Engine == "strata-poly" {
		return inferyard.PolystrataFamily
	}
	return v.Engine
}

// CatalogVariantModel translates catalog metadata to the input used by the
// launch compatibility checks. Managed PolyStrata downloads produce a pack
// even when the upstream weights are GGUF.
func CatalogVariantModel(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) ModelAsset {
	model := ModelAsset{
		Name:   strings.Join([]string{v.ID, v.Title.En, v.Quantization}, " "),
		Format: v.Format, Architecture: strings.ToLower(fam.Architecture), Available: true,
	}
	switch {
	case v.Format == "strata_pack" || v.PolystrataFamily != "" || v.Engine == "strata-poly":
		model.Format, model.PackFamily = "strata_pack", CatalogVariantEngineFamily(v)
	case v.Format == "directory":
		model.QuantFormat = v.DirectoryQuant()
	case v.Format == "gguf":
		model.Architecture = catalogGGUFArchitecture(model.Architecture)
	}
	return model
}

// Family names in the curated catalog use display spelling. Scanned GGUFs
// identify their architecture with general.architecture instead.
func catalogGGUFArchitecture(arch string) string {
	switch arch {
	case "gemma4-moe":
		return "gemma4"
	case "qwen3.5-moe", "qwen3.6-moe":
		return "qwen35moe"
	case "qwen4-moe":
		return "qwen4exp"
	case "lfm2-moe", "lfm2.5-moe":
		return "lfm2moe"
	case "flint-moe":
		return "flint"
	}
	return arch
}
