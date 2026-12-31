package catalog

import (
	"cmp"
	"slices"
	"strings"

	"inferyard/internal/engine"
)

func (ev *RawEvidence) context() int64 {
	if ev == nil || ev.ContextSize == nil {
		return 0
	}
	return *ev.ContextSize
}

func (ev *RawEvidence) speed(metric string) float64 {
	switch {
	case ev == nil:
	case metric == "decode_tps" && positive(ev.DecodeTPS):
		return *ev.DecodeTPS
	case metric == "output_tps" && positive(ev.OutputTPS):
		return *ev.OutputTPS
	case ev.SpeedMetric != nil && *ev.SpeedMetric == metric && positive(ev.SpeedTPS):
		return *ev.SpeedTPS
	}
	return 0
}

func (ev *RawEvidence) comparable(other *RawEvidence) bool {
	return ev != nil && other != nil &&
		ev.Suite == other.Suite && ev.BundleVersion == other.BundleVersion &&
		ev.ScorerVersion == other.ScorerVersion && ev.ReasoningMode == other.ReasoningMode &&
		ev.HardwareLabel == other.HardwareLabel && ev.context() == other.context() &&
		slices.Equal(ev.Backends, other.Backends)
}

func BuildRecommendationSnapshot(modelsDir string, hardwareJSON []byte, opts RecommendOptions) (RecommendationSnapshot, error) {
	return BuildRecommendationSnapshotFromProfile(modelsDir, ExtractHardwareProfile(hardwareJSON), opts)
}

func BuildRecommendationSnapshotFromProfile(modelsDir string, hw HardwareProfile, opts RecommendOptions) (RecommendationSnapshot, error) {
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		return RecommendationSnapshot{}, err
	}
	return RecommendCatalog(cat, evMap, hw, opts), nil
}

func RecommendCatalog(cat *RawCatalog, evidence map[string][]RawEvidence, hw HardwareProfile, opts RecommendOptions) RecommendationSnapshot {
	opts.Intent, opts.Curation, opts.Engine = cmp.Or(opts.Intent, "all"), cmp.Or(opts.Curation, "all"), cmp.Or(opts.Engine, "all")
	if opts.SourceKind == "" && cat != nil {
		opts.SourceKind = cat.SourceKind
	}
	opts.SourceKind = cmp.Or(opts.SourceKind, "bundled")
	snap := RecommendationSnapshot{
		SchemaVersion: 1, Definition: RecommendationDefinition, SourceKind: opts.SourceKind, Hardware: hw,
		Spotlight: Spotlight{SidePicks: []SpotlightPick{}}, Families: []RecommendedModel{}, PendingForHardware: []PendingItem{},
	}
	if cat == nil {
		return snap
	}
	allIDs, baseLookup := buildRawBaseModelLookup(cat.Models)
	for _, fam := range cat.Models {
		if fam.Status != "" && fam.Status != "active" {
			continue
		}
		snap.Stats.ArtifactCount += len(fam.Artifacts)
		variants := evaluateFamilyVariants(fam, evidence, hw, opts)
		if len(variants) == 0 {
			continue
		}
		for _, v := range variants {
			if v.CurationTier == "pending" && v.Fit.Level != FitIncompatible {
				snap.PendingForHardware = append(snap.PendingForHardware, PendingItem{
					FamilyID: fam.ID, FamilyTitle: fam.Title, ArtifactID: v.ID,
					Quantization: v.Quantization, Engine: v.Engine, DownloadBytes: v.DownloadBytes, Fit: v.Fit,
				})
			}
		}
		snap.Families = append(snap.Families, RecommendedModel{
			baseGroup: resolveBaseModelGroup(fam.ID, fam.BaseModel, allIDs, baseLookup),
			ID:        fam.ID, Title: fam.Title, Publisher: fam.Publisher, BaseModel: fam.BaseModel, Architecture: fam.Architecture,
			Params: fam.Params, License: fam.License, MaxContext: fam.MaxContext,
			Intents: copyStringsOrEmpty(fam.Intents), Capabilities: copyStringsOrEmpty(fam.Capabilities),
			FeaturedRank: fam.FeaturedRank, Summary: fam.Summary, Variants: variants,
		})
	}
	snap.Families = RankModels(snap.Families, opts.Intent)
	for _, f := range snap.Families {
		if f.CurationTier == "verified" {
			snap.Stats.VerifiedCount++
		} else {
			snap.Stats.PendingCount++
		}
		if f.BestVariant.Fit.Level != FitIncompatible {
			snap.Stats.CompatibleCount++
		}
	}
	snap.Stats.FamilyCount, snap.Spotlight = len(snap.Families), BuildSpotlight(snap.Families)
	return snap
}

func (v RecommendedVariant) MatchesFilters(intents []string, maxContext int64, intent, curation string) bool {
	if curation != "" && curation != "all" && v.CurationTier != curation {
		return false
	}
	switch intent {
	case "", "all", "quality", "fast":
		return true
	case "coding":
		return v.Evidence.hasCodingScore() || v.qualityPrior.hasCodingScore() || slices.Contains(intents, "coding")
	case "long_context":
		if maxContext > 0 {
			return maxContext >= LongContext
		}
	}
	return slices.Contains(intents, intent)
}

func evaluateFamilyVariants(fam RawModel, evidence map[string][]RawEvidence, hw HardwareProfile, opts RecommendOptions) []RecommendedVariant {
	var variants []RecommendedVariant
	cov := computeFamilyEvidenceCoverage(fam, evidence)
	for _, art := range fam.Artifacts {
		profiles := art.Profiles
		if len(profiles) == 0 {
			if strings.EqualFold(strings.TrimSpace(art.Format), "gguf") {
				profiles = []RawProfile{{Engine: "llama-cpp"}}
			} else {
				continue
			}
		}
		traits := ExtractModelTraits(fam, art)
		for _, profile := range profiles {
			v := evaluateVariant(art, profile, evidence[art.ID], hw, opts.Intent)
			v.traits, v.evidenceCov = traits, cov
			v, ok := v.forEngine(opts.Engine, hw)
			if ok && v.MatchesFilters(fam.Intents, fam.MaxContext, opts.Intent, opts.Curation) && (!opts.OnlyCompatible || v.Fit.Level != FitIncompatible) {
				variants = append(variants, v)
			}
		}
	}
	return variants
}

func evaluateVariant(art RawArtifact, profile RawProfile, evEntries []RawEvidence, hw HardwareProfile, intent string) RecommendedVariant {
	fit := EvaluateArtifactFit(art, profile, hw)
	var installedFit *FitResult
	if fit.ReasonCode == "insufficient_disk" {
		hwNoDisk := hw
		hwNoDisk.DiskFreeBytes = nil
		f := EvaluateArtifactFit(art, profile, hwNoDisk)
		installedFit = &f
	}
	fitBackend, engName, ctx := cmp.Or(fit.Backend, "cpu"), cmp.Or(profile.Engine, "llama-cpp"), profile.EffectiveRecommendedContext()
	urlStr, mirrorLabel, mirrorURL, homepage := ArtifactURLs(art)
	psFam, psModel, device := "", "", hw.GPULabel
	if art.Sources.Polystrata != nil {
		psFam, psModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
	}
	if fitBackend == "cpu" {
		device = cmp.Or(hw.CPUModel, hw.cpuLabel)
	}
	v := RecommendedVariant{
		installedProfileFit: installedFit, profileContext: ctx, profileEstimatedMem: profile.EstimatedMemBytes,
		measurements: evEntries, device: device, hw: hw,
		ID: art.ID, Title: art.Title, Summary: art.Summary, Note: art.Note, Format: art.Format,
		Quantization: art.Quantization, Publisher: art.Publisher, Platform: art.Platform,
		DownloadBytes: art.DownloadBytes, SHA256: art.SHA256, Engine: engName, RecommendedContext: ctx,
		RecommendedArgs: profileArgsForBackend(profile, fitBackend), QualityRank: profile.QualityRank,
		URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL, HomepageURL: homepage,
		PolystrataFamily: psFam, PolystrataModel: psModel, Fit: fit,
	}
	if intent == "long_context" {
		ctx = LongContext
	}
	return v.ForRun(engName, fitBackend, ctx).WithHardwareBudget(hw)
}

func spotlightBaseGroup(fam RecommendedModel, knownIDs map[string]bool, baseLookup map[string]string) string {
	if fam.baseGroup != "" {
		return fam.baseGroup
	}
	return resolveBaseModelGroup(fam.ID, fam.BaseModel, knownIDs, baseLookup)
}

func (ev *RawEvidence) UsableForRecommendation() bool {
	return ev != nil && (ev.ReasoningMode == RecommendationReasoningMode || ev.ReasoningMode == "off") && IsValidEvidenceEntry(*ev)
}

func (ev *RawEvidence) hasCodingScore() bool {
	return ev != nil && ev.CodingPassed != nil && ev.CodingTotal != nil && *ev.CodingTotal > 0 && *ev.CodingPassed >= 0 && *ev.CodingPassed <= *ev.CodingTotal
}

func (ev *RawEvidence) matchesEngine(engineName string) bool {
	return ev != nil && cmp.Or(normalizeEvidenceEngine(engineName), engineName) == cmp.Or(normalizeEvidenceEngine(ev.Engine), ev.Engine)
}

func (ev *RawEvidence) matches(engineName, backend string) bool {
	if backend == "rocm" {
		backend = "hip"
	}
	return ev.matchesEngine(engineName) && slices.Contains(ev.Backends, backend)
}

func (ev *RawEvidence) matchesDevice(device string) bool {
	return ev != nil && deviceMatchesLabel(device, ev.HardwareLabel)
}

func (ev *RawEvidence) contextMismatch(context int64) bool {
	if ev == nil || context <= 0 {
		return false
	}
	if context >= LongContext {
		return ev.context() < LongContext
	}
	return ev.context() >= LongContext
}

func (ev *RawEvidence) referenceOnly(device string, context int64) bool {
	if ev == nil {
		return false
	}
	return (device != "" && ev.HardwareLabel != "" && !ev.matchesDevice(device)) || ev.contextMismatch(context)
}

func betterEvidence(a, b *RawEvidence, device string, context int64) bool {
	if b == nil {
		return true
	}
	for _, pair := range [][2]bool{
		{a.Suite == "zh-core", b.Suite == "zh-core"},
		{a.ReasoningMode == RecommendationReasoningMode, b.ReasoningMode == RecommendationReasoningMode},
		{a.context() == context, b.context() == context},
		{a.matchesDevice(device), b.matchesDevice(device)},
	} {
		if pair[0] != pair[1] {
			return pair[0]
		}
	}
	return a.MeasuredAt > b.MeasuredAt
}

func (v RecommendedVariant) measurementFor(engineName, backend string, context int64) *RawEvidence {
	if len(v.measurements) == 0 {
		ev := v.Evidence
		if !ev.UsableForRecommendation() {
			return nil
		}
		selected := *ev
		selected.Engine = cmp.Or(selected.Engine, v.Engine)
		if len(selected.Backends) == 0 {
			selected.Backends = []string{v.Fit.Backend}
		}
		if selected.matches(engineName, backend) {
			return ev
		}
		return nil
	}
	var best *RawEvidence
	for i := range v.measurements {
		if ev := &v.measurements[i]; ev.UsableForRecommendation() && ev.matches(engineName, backend) && betterEvidence(ev, best, v.device, context) {
			best = ev
		}
	}
	return best
}

func (v RecommendedVariant) qualityPriorFor(engineName string, context int64) *RawEvidence {
	if len(v.measurements) == 0 || !strings.EqualFold(v.Format, "gguf") {
		return nil
	}
	var best *RawEvidence
	for i := range v.measurements {
		ev := &v.measurements[i]
		if !ev.UsableForRecommendation() || ev.Suite != "zh-core" || !ev.matchesEngine(engineName) {
			continue
		}
		if betterEvidence(ev, best, v.device, context) {
			best = ev
		}
	}
	return best
}

func (v RecommendedVariant) ForRun(engineName, backend string, context int64) RecommendedVariant {
	backend = cmp.Or(backend, v.Fit.Backend)
	if engineName != v.Engine || backend != v.Fit.Backend {
		v.RecommendedArgs = nil
	}
	ev := v.measurementFor(engineName, backend, context)
	v.Engine, v.RecommendedContext, v.Fit.Backend, v.Evidence = engineName, context, backend, ev
	v.ReferenceOnly, v.CurationTier = ev.referenceOnly(v.device, context), "pending"
	v.qualityPrior = nil
	if ev != nil {
		v.CurationTier = "verified"
	} else {
		v.qualityPrior = v.qualityPriorFor(engineName, context)
	}
	return v
}

func (v RecommendedVariant) forEngine(engineName string, hw HardwareProfile) (RecommendedVariant, bool) {
	if engineName == "all" || engineName == v.Engine {
		return v, true
	}
	if engine.CanonicalID(engineName) == engine.CanonicalID(v.Engine) || (engineName == "polystrata" && v.Engine == "strata" && v.PolystrataFamily != "") {
		v.Engine = engineName
		return v, true
	}
	caps, hasCaps := engine.CapabilitiesOf(engineName)
	origCaps, _ := engine.CapabilitiesOf(v.Engine)
	ctx := defaultRecommendedContext
	switch v.Format {
	case "directory":
		if caps.RequiresRuntimeConfig {
			if !hasCaps || !engine.SupportsFormat(engineName, engine.ModelFormatDirectory) || !v.hasEvidenceForEngine(engineName, v.Fit.Backend) {
				return v, false
			}
		} else if !DirectoryEngineCompatible(v.DirectoryQuant(), engineName, v.Fit.Backend == "metal") {
			return v, false
		}
		if v.RecommendedContext >= LongContext {
			ctx = v.RecommendedContext
		}
	case "gguf":
		if !hasCaps || !engine.SupportsFormat(engineName, engine.ModelFormatGGUF) {
			return v, false
		}
		if caps.RequiresRuntimeConfig {
			if !v.hasEvidenceForEngine(engineName, v.Fit.Backend) {
				return v, false
			}
		} else if origCaps.RequiresRuntimeConfig || v.PolystrataFamily != "" {
			return v, false
		}
		ctx = cmp.Or(v.RecommendedContext, defaultRecommendedContext)
	case "strata_pack":
		if !hasCaps || !engine.SupportsFormat(engineName, engine.ModelFormatStrataPack) || !v.hasEvidenceForEngine(engineName, v.Fit.Backend) {
			return v, false
		}
		ctx = cmp.Or(v.RecommendedContext, defaultRecommendedContext)
	default:
		return v, false
	}
	adapted := v.ForRun(engineName, v.Fit.Backend, ctx).WithHardwareBudget(hw)
	if adapted.Fit.Level != FitIncompatible {
		if gated, ok := checkEngineHardwareGate(engineName, hw, adapted.Fit); !ok {
			adapted.Fit = gated
		}
	}
	return adapted, true
}
