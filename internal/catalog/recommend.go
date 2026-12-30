package catalog

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"inferyard/internal/engine"
)

const (
	RecommendationReasoningMode = "on"
	DefaultSpeedFloorTPS        = 20
	TieQuestions                = 2
	LongContext                 = 65536
)

type Candidate struct {
	Fit                       FitResult
	Evidence                  *RawEvidence
	Ready, ReferenceOnly      bool
	QualityRank, FeaturedRank int
}
type candidateRank struct {
	index                                        int
	candidate                                    Candidate
	measured, qualified, atContext, coding, core bool
	passed, total                                int
	rate                                         float64
}

func positive(v *float64) bool         { return v != nil && *v > 0 && !math.IsInf(*v, 0) }
func (r candidateRank) eligible() bool { return r.candidate.Fit.Level != FitIncompatible }
func prefer(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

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

func rankCandidate(i int, c Candidate, intent string) candidateRank {
	r, ev := candidateRank{index: i, candidate: c}, c.Evidence
	if !ev.UsableForRecommendation() {
		r.candidate.Evidence = nil
		return r
	}
	r.measured, r.passed, r.total, r.core = true, *ev.Passed, *ev.Total, ev.Suite == "zh-core"
	r.atContext = intent == "long_context" && ev.context() == LongContext && !c.ReferenceOnly
	if intent == "coding" && ev.hasCodingScore() {
		r.coding, r.passed, r.total = true, *ev.CodingPassed, *ev.CodingTotal
	}
	r.rate = float64(r.passed) / float64(r.total)
	switch intent {
	case "quality", "coding":
		r.qualified = true
	case "fast", "long_context":
		r.qualified = r.rate >= .5
	default:
		r.qualified = r.rate >= .5 && !c.ReferenceOnly && *ev.SpeedTPS >= DefaultSpeedFloorTPS
	}
	return r
}

func (r candidateRank) betterBase(other candidateRank) int {
	a, b := r.candidate, other.candidate
	if d := cmp.Or(
		prefer(r.eligible(), other.eligible()), prefer(r.atContext, other.atContext),
		prefer(r.coding, other.coding), prefer(r.core, other.core),
		prefer(r.qualified, other.qualified), prefer(r.measured, other.measured),
		cmp.Compare(other.rate, r.rate),
	); d != 0 {
		return d
	}
	quality, fit, ready, featured := cmp.Compare(b.QualityRank, a.QualityRank), cmp.Compare(fitRank(b.Fit.Level), fitRank(a.Fit.Level)), prefer(a.Ready, b.Ready), cmp.Compare(b.FeaturedRank, a.FeaturedRank)
	if !r.measured {
		return cmp.Or(quality, fit, ready, featured)
	}
	return cmp.Or(fit, ready, cmp.Compare(r.memory(), other.memory()), quality, featured)
}

func (r candidateRank) memory() int64 {
	if n := r.candidate.Fit.MemUsedBytes; n > 0 {
		return n
	}
	if ev := r.candidate.Evidence; ev != nil && ev.PeakMemBytes != nil && *ev.PeakMemBytes > 0 {
		return *ev.PeakMemBytes
	}
	return math.MaxInt64
}

func (r candidateRank) inWindow(best candidateRank, intent string) bool {
	if r.candidate.ReferenceOnly || best.candidate.ReferenceOnly ||
		r.eligible() != best.eligible() || r.qualified != best.qualified ||
		r.atContext != best.atContext || r.coding != best.coding || r.total != best.total ||
		!r.candidate.Evidence.comparable(best.candidate.Evidence) {
		return false
	}
	switch {
	case intent == "long_context" && !best.atContext:
		return false
	case intent == "fast" && best.qualified:
		return true
	case intent == "quality" || intent == "coding" || !best.qualified:
		return r.passed == best.passed
	}
	return r.passed >= best.passed-TieQuestions
}

func windowMetric(pool []candidateRank, intent string) string {
	top, ev := pool[0], pool[0].candidate.Evidence
	if ev.speed("decode_tps") == 0 {
		return "output_tps"
	}
	if ev.speed("output_tps") > 0 && slices.ContainsFunc(pool[1:], func(r candidateRank) bool {
		return r.inWindow(top, intent) && r.candidate.Evidence.speed("decode_tps") == 0 && r.candidate.Evidence.speed("output_tps") > 0
	}) {
		return "output_tps"
	}
	return "decode_tps"
}

func windowWinner(pool []candidateRank, intent string) int {
	top := pool[0]
	if !top.measured || top.candidate.ReferenceOnly || (intent == "long_context" && !top.atContext) {
		return 0
	}
	metric := windowMetric(pool, intent)
	speed := top.candidate.Evidence.speed(metric)
	if speed <= 0 {
		return 0
	}
	winner := 0
	for i, r := range pool[1:] {
		if r.inWindow(top, intent) {
			if n := r.candidate.Evidence.speed(metric); n > speed || n == speed && r.memory() < pool[winner].memory() {
				winner, speed = i+1, n
			}
		}
	}
	return winner
}

func RankCandidates(candidates []Candidate, intent string) []int {
	pool := make([]candidateRank, len(candidates))
	for i, c := range candidates {
		pool[i] = rankCandidate(i, c, intent)
	}
	slices.SortStableFunc(pool, candidateRank.betterBase)
	order := make([]int, 0, len(pool))
	for len(pool) > 0 {
		winner := windowWinner(pool, intent)
		order = append(order, pool[winner].index)
		pool = slices.Delete(pool, winner, winner+1)
	}
	return order
}

func RankModels(families []RecommendedModel, intent string) []RecommendedModel {
	type pos struct{ family, variant int }
	var positions []pos
	var candidates []Candidate
	for i, fam := range families {
		for j, v := range fam.Variants {
			positions = append(positions, pos{i, j})
			candidates = append(candidates, Candidate{Fit: v.Fit, Evidence: v.Evidence, Ready: v.Ready, ReferenceOnly: v.ReferenceOnly, QualityRank: v.QualityRank, FeaturedRank: fam.FeaturedRank})
		}
	}
	result, groups := make([]RecommendedModel, 0, len(families)), make([]int, len(families))
	for _, index := range RankCandidates(candidates, intent) {
		p := positions[index]
		fam, v := families[p.family], families[p.family].Variants[p.variant]
		if groups[p.family] == 0 {
			fam.BestVariant, fam.CurationTier, fam.Variants = v, v.CurationTier, make([]RecommendedVariant, 0, len(fam.Variants))
			result = append(result, fam)
			groups[p.family] = len(result)
		}
		result[groups[p.family]-1].Variants = append(result[groups[p.family]-1].Variants, v)
	}
	return result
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
	allIDs := make(map[string]bool, len(cat.Models))
	for _, fam := range cat.Models {
		if fam.Status == "" || fam.Status == "active" {
			allIDs[fam.ID] = true
		}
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
		for _, v := range variants {
			if v.CurationTier == "pending" && v.Fit.Level != FitIncompatible {
				snap.PendingForHardware = append(snap.PendingForHardware, PendingItem{
					FamilyID: fam.ID, FamilyTitle: fam.Title, ArtifactID: v.ID,
					Quantization: v.Quantization, Engine: v.Engine, DownloadBytes: v.DownloadBytes, Fit: v.Fit,
				})
			}
		}
		snap.Families = append(snap.Families, RecommendedModel{
			baseGroup: resolveBaseModelGroup(fam.ID, allIDs),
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
			v, ok := evaluateVariant(art, profile, evidence[art.ID], hw, opts.Intent).forEngine(opts.Engine, hw)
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
	fitBackend, engine, ctx := cmp.Or(fit.Backend, "cpu"), cmp.Or(profile.Engine, "llama-cpp"), profile.EffectiveRecommendedContext()
	urlStr, mirrorLabel, mirrorURL, homepage := ArtifactURLs(art)
	psFam, psModel, device := "", "", hw.GPULabel
	if art.Sources.Polystrata != nil {
		psFam, psModel = art.Sources.Polystrata.Family, art.Sources.Polystrata.Size
	}
	if fitBackend == "cpu" {
		device = hw.cpuLabel
	}
	v := RecommendedVariant{
		installedProfileFit: installedFit, profileContext: ctx, profileEstimatedMem: profile.EstimatedMemBytes,
		measurements: evEntries, device: device,
		ID: art.ID, Title: art.Title, Summary: art.Summary, Note: art.Note, Format: art.Format,
		Quantization: art.Quantization, Publisher: art.Publisher, Platform: art.Platform,
		DownloadBytes: art.DownloadBytes, SHA256: art.SHA256, Engine: engine, RecommendedContext: ctx,
		RecommendedArgs: profileArgsForBackend(profile, fitBackend), QualityRank: profile.QualityRank,
		URL: urlStr, MirrorLabel: mirrorLabel, MirrorURL: mirrorURL, HomepageURL: homepage,
		PolystrataFamily: psFam, PolystrataModel: psModel, Fit: fit,
	}
	if intent == "long_context" {
		ctx = LongContext
	}
	return v.ForRun(engine, fitBackend, ctx).WithHardwareBudget(hw)
}

func resolveBaseModelGroup(id string, knownIDs map[string]bool) string {
	best := id
	for other := range knownIDs {
		if len(other) < len(best) && strings.HasPrefix(id, other+"-") {
			best = other
		}
	}
	return best
}

func spotlightBaseGroup(fam RecommendedModel, knownIDs map[string]bool) string {
	if fam.baseGroup != "" {
		return fam.baseGroup
	}
	return resolveBaseModelGroup(fam.ID, knownIDs)
}

func BuildSpotlight(families []RecommendedModel) Spotlight {
	eligible := make([]RecommendedModel, 0, len(families))
	knownIDs := make(map[string]bool, len(families))
	for _, fam := range families {
		knownIDs[fam.ID] = true
		if fam.BestVariant.Fit.Level != FitIncompatible {
			eligible = append(eligible, fam)
		}
	}
	if len(eligible) == 0 {
		return Spotlight{SidePicks: []SpotlightPick{}}
	}
	used := map[string]bool{eligible[0].ID: true}
	usedGroups := map[string]bool{spotlightBaseGroup(eligible[0], knownIDs): true}
	primary := SpotlightPick{Role: "primary", FamilyID: eligible[0].ID, ArtifactID: eligible[0].BestVariant.ID}
	sidePicks := make([]SpotlightPick, 0, 3)
	addPick := func(role string, fam RecommendedModel) {
		used[fam.ID] = true
		usedGroups[spotlightBaseGroup(fam, knownIDs)] = true
		sidePicks = append(sidePicks, SpotlightPick{Role: role, FamilyID: fam.ID, ArtifactID: fam.BestVariant.ID})
	}
	pickRole := func(role string, pred func(RecommendedModel) bool) {
		for _, fam := range eligible {
			if !used[fam.ID] && !usedGroups[spotlightBaseGroup(fam, knownIDs)] && pred(fam) {
				addPick(role, fam)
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
		if !used[fam.ID] && !usedGroups[spotlightBaseGroup(fam, knownIDs)] {
			addPick("balanced", fam)
		}
	}
	return Spotlight{Primary: &primary, SidePicks: sidePicks}
}

func (ev *RawEvidence) UsableForRecommendation() bool {
	return ev != nil && ev.ReasoningMode == RecommendationReasoningMode && IsValidEvidenceEntry(*ev)
}
func (ev *RawEvidence) hasCodingScore() bool {
	return ev != nil && ev.CodingPassed != nil && ev.CodingTotal != nil && *ev.CodingTotal > 0 && *ev.CodingPassed >= 0 && *ev.CodingPassed <= *ev.CodingTotal
}
func (ev *RawEvidence) matches(engine, backend string) bool {
	return ev != nil && cmp.Or(normalizeEvidenceEngine(engine), engine) == cmp.Or(normalizeEvidenceEngine(ev.Engine), ev.Engine) && slices.Contains(ev.Backends, backend)
}
func (ev *RawEvidence) matchesDevice(device string) bool {
	device = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(device)), "nvidia geforce ")
	return device != "" && strings.Contains(strings.ToLower(ev.HardwareLabel), device)
}
func (ev *RawEvidence) referenceOnly(device string, context int64) bool {
	if ev == nil {
		return false
	}
	return (device != "" && ev.HardwareLabel != "" && !ev.matchesDevice(device)) ||
		(context > 0 && ev.context() != context && (ev.context() > 0 || context >= LongContext))
}

func betterEvidence(a, b *RawEvidence, device string, context int64) bool {
	if b == nil {
		return true
	}
	for _, pair := range [][2]bool{
		{a.Suite == "zh-core", b.Suite == "zh-core"},
		{a.context() == context, b.context() == context},
		{a.matchesDevice(device), b.matchesDevice(device)},
	} {
		if pair[0] != pair[1] {
			return pair[0]
		}
	}
	return a.MeasuredAt > b.MeasuredAt
}

func (v RecommendedVariant) measurementFor(engine, backend string, context int64) *RawEvidence {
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
		if selected.matches(engine, backend) {
			return ev
		}
		return nil
	}
	var best *RawEvidence
	for i := range v.measurements {
		if ev := &v.measurements[i]; ev.UsableForRecommendation() && ev.matches(engine, backend) && betterEvidence(ev, best, v.device, context) {
			best = ev
		}
	}
	return best
}

func (v RecommendedVariant) ForRun(engine, backend string, context int64) RecommendedVariant {
	backend = cmp.Or(backend, v.Fit.Backend)
	if engine != v.Engine || backend != v.Fit.Backend {
		v.RecommendedArgs = nil
	}
	ev := v.measurementFor(engine, backend, context)
	v.Engine, v.RecommendedContext, v.Fit.Backend, v.Evidence = engine, context, backend, ev
	v.ReferenceOnly, v.CurationTier = ev.referenceOnly(v.device, context), "pending"
	if ev != nil {
		v.CurationTier = "verified"
	}
	return v
}

func (v RecommendedVariant) DirectoryQuant() string {
	hw, hasHW := engine.HardwareOf(v.Engine)
	switch quant := strings.ToLower(v.Quantization); {
	case quant == "pytorch_bin":
		return "pytorch_bin"
	case quant == "hf_quant", strings.Contains(quant, "awq"), strings.Contains(quant, "gptq"):
		return "hf_quant"
	case (hasHW && hw.AppleSiliconOnly), v.Publisher == "mlx-community", quant == "mlx":
		return "mlx"
	}
	return ""
}
func DirectoryEngineCompatible(quant, engineName string, metal bool) bool {
	caps, ok := engine.CapabilitiesOf(engineName)
	if !ok || caps.RequiresRuntimeConfig || !engine.SupportsFormat(engineName, engine.ModelFormatDirectory) {
		return false
	}
	hw, _ := engine.HardwareOf(engineName)
	if hw.AppleSiliconOnly {
		return quant != "hf_quant" && quant != "pytorch_bin"
	}
	return quant != "mlx" || (metal && hw.SupportsAppleMetalVenv)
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
		if !DirectoryEngineCompatible(v.DirectoryQuant(), engineName, v.Fit.Backend == "metal") {
			return v, false
		}
		if v.RecommendedContext >= LongContext {
			ctx = v.RecommendedContext
		}
	case "gguf":
		if !hasCaps || caps.RequiresRuntimeConfig || origCaps.RequiresRuntimeConfig || v.PolystrataFamily != "" ||
			!engine.SupportsFormat(engineName, engine.ModelFormatGGUF) {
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
