package catalog

import "slices"

// BuildRecommendationSnapshot loads modelsDir and evaluates all curated models for hardwareJSON.
func BuildRecommendationSnapshot(modelsDir string, hardwareJSON []byte, opts RecommendOptions) (RecommendationSnapshot, error) {
	return BuildRecommendationSnapshotFromProfile(modelsDir, ExtractHardwareProfile(hardwareJSON), opts)
}

// BuildRecommendationSnapshotFromProfile loads modelsDir and evaluates for a pre-extracted profile.
func BuildRecommendationSnapshotFromProfile(modelsDir string, hw HardwareProfile, opts RecommendOptions) (RecommendationSnapshot, error) {
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		return RecommendationSnapshot{}, err
	}
	return RecommendCatalog(cat, evMap, hw, opts), nil
}

// RecommendCatalog evaluates all active catalog models for hw using the same policy as Studio.
func RecommendCatalog(cat *RawCatalog, evidence map[string][]RawEvidence, hw HardwareProfile, opts RecommendOptions) RecommendationSnapshot {
	opts = normalizeOptions(opts, cat)
	snap := RecommendationSnapshot{
		SchemaVersion:      1,
		Definition:         RecommendationDefinition,
		SourceKind:         opts.SourceKind,
		Hardware:           hw,
		Spotlight:          Spotlight{SidePicks: []SpotlightPick{}},
		Families:           []RecommendedModel{},
		PendingForHardware: []PendingItem{},
	}
	if cat == nil {
		return snap
	}
	for _, fam := range cat.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		snap.Stats.ArtifactCount += len(fam.Artifacts)
		variants := evaluateFamilyVariants(fam, evidence, hw, opts)
		if len(variants) == 0 {
			continue
		}
		snap.PendingForHardware = append(snap.PendingForHardware, collectPendingVariants(fam, variants)...)
		snap.Families = append(snap.Families, buildFamilyEntry(fam, variants))
	}
	snap.Families = RankModels(snap.Families, opts.Intent)
	for _, f := range snap.Families {
		updateCatalogCounts(&snap.Stats, f.CurationTier, f.BestVariant.Fit.Level)
	}
	snap.Stats.FamilyCount = len(snap.Families)
	snap.Spotlight = BuildSpotlight(snap.Families)
	return snap
}

// Quality and speed are ranking goals. An editorial tag must not hide an
// otherwise eligible measurement. A known context limit overrides any tag.
func (v RecommendedVariant) MatchesFilters(intents []string, maxContext int64, intent, curation string) bool {
	if curation != "" && curation != "all" && v.CurationTier != curation {
		return false
	}
	switch intent {
	case "", "all", "quality", "fast":
		return true
	case "coding":
		return v.Evidence.hasCodingScore() || slices.Contains(intents, "coding")
	case "long_context":
		if maxContext > 0 {
			return maxContext >= LongContext
		}
	}
	return slices.Contains(intents, intent)
}

func evaluateFamilyVariants(fam RawModel, evidence map[string][]RawEvidence, hw HardwareProfile, opts RecommendOptions) []RecommendedVariant {
	var variants []RecommendedVariant
	for _, art := range fam.Artifacts {
		profiles := art.Profiles
		if len(profiles) == 0 {
			profiles = []RawProfile{{Engine: "llama-cpp"}}
		}
		for _, profile := range profiles {
			v := evaluateVariant(art, profile, evidence[art.ID], hw, opts.Intent)
			v, ok := v.forEngine(opts.Engine, hw)
			if !ok || !v.MatchesFilters(fam.Intents, fam.MaxContext, opts.Intent, opts.Curation) || opts.OnlyCompatible && v.Fit.Level == FitIncompatible {
				continue
			}
			variants = append(variants, v)
		}
	}
	return variants
}

func normalizeOptions(opts RecommendOptions, cat *RawCatalog) RecommendOptions {
	if opts.Intent == "" {
		opts.Intent = "all"
	}
	if opts.Curation == "" {
		opts.Curation = "all"
	}
	if opts.Engine == "" {
		opts.Engine = "all"
	}
	if opts.SourceKind == "" {
		if cat != nil && cat.SourceKind != "" {
			opts.SourceKind = cat.SourceKind
		} else {
			opts.SourceKind = "bundled"
		}
	}
	return opts
}

func curationTierFromVerified(verified bool) string {
	if verified {
		return "verified"
	}
	return "pending"
}

func evaluateVariant(art RawArtifact, profile RawProfile, evEntries []RawEvidence, hw HardwareProfile, intent string) RecommendedVariant {
	fit := EvaluateArtifactFit(art, profile, hw)
	fitBackend := fit.Backend
	if fitBackend == "" {
		fitBackend = "cpu"
	}
	engine := profile.Engine
	if engine == "" {
		engine = "llama-cpp"
	}
	urlStr, mirrorLabel, mirrorURL, homepage := ArtifactURLs(art)
	psFam, psModel := "", ""
	if art.Sources.Polystrata != nil {
		psFam, psModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
	}
	v := RecommendedVariant{
		profileContext: profile.EffectiveRecommendedContext(),
		measurements:   evEntries, device: hw.GPULabel,
		ID:                 art.ID,
		Title:              art.Title,
		Summary:            art.Summary,
		Note:               art.Note,
		Format:             art.Format,
		Quantization:       art.Quantization,
		Publisher:          art.Publisher,
		Platform:           art.Platform,
		DownloadBytes:      art.DownloadBytes,
		SHA256:             art.SHA256,
		Engine:             engine,
		RecommendedContext: profile.EffectiveRecommendedContext(),
		RecommendedArgs:    profileArgsForBackend(profile, fitBackend),
		QualityRank:        profile.QualityRank,
		URL:                urlStr,
		MirrorLabel:        mirrorLabel,
		MirrorURL:          mirrorURL,
		HomepageURL:        homepage,
		PolystrataFamily:   psFam,
		PolystrataModel:    psModel,
		Fit:                fit,
	}
	if fitBackend == "cpu" {
		v.device = hw.cpuLabel
	}
	ctx := profile.EffectiveRecommendedContext()
	if intent == "long_context" {
		ctx = LongContext
	}
	return v.ForRun(engine, fitBackend, ctx).WithHardwareBudget(hw)
}

func collectPendingVariants(fam RawModel, variants []RecommendedVariant) []PendingItem {
	var out []PendingItem
	for _, v := range variants {
		if v.CurationTier == "pending" && v.Fit.Level != FitIncompatible {
			out = append(out, PendingItem{
				FamilyID:      fam.ID,
				FamilyTitle:   fam.Title,
				ArtifactID:    v.ID,
				Quantization:  v.Quantization,
				Engine:        v.Engine,
				DownloadBytes: v.DownloadBytes,
				Fit:           v.Fit,
			})
		}
	}
	return out
}

func updateCatalogCounts(stats *CatalogStats, famTier string, bestLevel FitTier) {
	if famTier == "verified" {
		stats.VerifiedCount++
	} else {
		stats.PendingCount++
	}
	if bestLevel != FitIncompatible {
		stats.CompatibleCount++
	}
}

func buildFamilyEntry(fam RawModel, variants []RecommendedVariant) RecommendedModel {
	return RecommendedModel{
		ID:           fam.ID,
		Title:        fam.Title,
		Publisher:    fam.Publisher,
		Architecture: fam.Architecture,
		Params:       fam.Params,
		License:      fam.License,
		MaxContext:   fam.MaxContext,
		Intents:      copyStringsOrEmpty(fam.Intents),
		Capabilities: copyStringsOrEmpty(fam.Capabilities),
		FeaturedRank: fam.FeaturedRank,
		Summary:      fam.Summary,
		Variants:     variants,
	}
}

// BuildSpotlight picks a primary and diverse alternatives from the ranked list.
func BuildSpotlight(families []RecommendedModel) Spotlight {
	eligible := make([]RecommendedModel, 0, len(families))
	for _, fam := range families {
		if fam.BestVariant.Fit.Level != FitIncompatible {
			eligible = append(eligible, fam)
		}
	}
	if len(eligible) == 0 {
		return Spotlight{SidePicks: []SpotlightPick{}}
	}
	used := map[string]bool{eligible[0].ID: true}
	primary := SpotlightPick{Role: "primary", FamilyID: eligible[0].ID, ArtifactID: eligible[0].BestVariant.ID}
	sidePicks := make([]SpotlightPick, 0, 3)
	pickRole := func(role string, pred func(RecommendedModel) bool) {
		for _, fam := range eligible {
			if !used[fam.ID] && pred(fam) {
				used[fam.ID] = true
				sidePicks = append(sidePicks, SpotlightPick{Role: role, FamilyID: fam.ID, ArtifactID: fam.BestVariant.ID})
				return
			}
		}
	}
	pickRole("coding", func(f RecommendedModel) bool { return slices.Contains(f.Intents, "coding") })
	pickRole("fast", func(f RecommendedModel) bool { return slices.Contains(f.Intents, "fast") })
	pickRole("stretch", func(f RecommendedModel) bool {
		return f.BestVariant.Fit.Level == FitHybrid || slices.Contains(f.Intents, "quality")
	})
	for _, fam := range eligible {
		if len(sidePicks) >= 3 {
			break
		}
		if !used[fam.ID] {
			used[fam.ID] = true
			sidePicks = append(sidePicks, SpotlightPick{Role: "balanced", FamilyID: fam.ID, ArtifactID: fam.BestVariant.ID})
		}
	}
	return Spotlight{Primary: &primary, SidePicks: sidePicks}
}
