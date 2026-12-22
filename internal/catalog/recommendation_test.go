package catalog

import (
	"slices"
	"testing"
)

func rankedArtifact(id, engine string, rank int) RawArtifact {
	return RawArtifact{ID: id, Platform: "any", DownloadBytes: 4 * GiB, Profiles: []RawProfile{{
		Engine: engine, QualityRank: rank, EstimatedMemBytes: 6 * GiB,
	}}}
}

func rankedMeasurement(engine string, passed int, speed float64) RawEvidence {
	metric := "decode_tps"
	return RawEvidence{
		Engine: engine, Backends: []string{"metal"}, Suite: "zh-core", ReasoningMode: "on",
		Passed: ptrInt(passed), Total: ptrInt(120), PassRate: ptrFloat64(float64(passed) / 120),
		SpeedMetric: &metric, SpeedTPS: ptrFloat64(speed), HardwareLabel: "Test Mac",
	}
}

func rankedFixture() (*RawCatalog, map[string][]RawEvidence, HardwareProfile) {
	var families []RawModel
	evidence := map[string][]RawEvidence{}
	for i, spec := range []struct {
		id     string
		passed int
		speed  float64
	}{
		{"slow", 120, 9}, {"fast", 100, 95}, {"tiny", 15, 200},
		{"best", 117, 36}, {"near", 115, 55}, {"outside", 113, 86},
	} {
		families = append(families, RawModel{
			ID: spec.id, FeaturedRank: 100 - i, Intents: []string{"balanced", "quality", "coding", "fast", "long_context"},
			MaxContext: 131072, Artifacts: []RawArtifact{rankedArtifact(spec.id, "llama-cpp", 100-i)},
		})
		evidence[spec.id] = []RawEvidence{rankedMeasurement("llama-cpp", spec.passed, spec.speed)}
	}
	return &RawCatalog{Models: families}, evidence, HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}
}

func TestRecommendationIntentAndTieWindow(t *testing.T) {
	cat, ev, hw := rankedFixture()
	for _, intent := range []struct{ mode, want string }{
		{"all", "near"}, {"balanced", "near"}, {"fast", "fast"}, {"quality", "slow"},
	} {
		t.Run(intent.mode, func(t *testing.T) {
			for i := 0; i < 2; i++ {
				snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: intent.mode})
				if p := snap.Spotlight.Primary; p == nil || p.ArtifactID != intent.want || snap.Families[0].BestVariant.ID != intent.want {
					t.Fatalf("first=%s, primary=%+v, want %s", snap.Families[0].ID, p, intent.want)
				}
				slices.Reverse(cat.Models)
			}
		})
	}
}

func TestRecommendationVariantCompetesBeforeFamilySelection(t *testing.T) {
	cat, ev, hw := rankedFixture()
	mlx := rankedArtifact("mlx", "mlx-lm", 100)
	gguf := rankedArtifact("gguf", "llama-cpp", 10)
	ev["mlx"] = []RawEvidence{rankedMeasurement("mlx-lm", 105, 70)}
	ev["gguf"] = []RawEvidence{rankedMeasurement("llama-cpp", 119, 40)}
	cat.Models = []RawModel{{ID: "one", Artifacts: []RawArtifact{mlx, gguf}}}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Families[0].BestVariant.ID != "gguf" || snap.Spotlight.Primary.ArtifactID != "gguf" {
		t.Fatalf("Apple preference hid a more accurate variant: %+v", snap.Spotlight.Primary)
	}
}

func TestRecommendationEvidenceMatchesActualPair(t *testing.T) {
	cat, ev, hw := rankedFixture()
	f := &cat.Models[0]
	cat.Models = cat.Models[:1]
	f.Artifacts = append(f.Artifacts, rankedArtifact("sibling", "mlx-lm", 100))
	wrongBackend := rankedMeasurement("mlx-lm", 119, 55)
	wrongBackend.Backends = []string{"cuda"}
	ev["sibling"] = []RawEvidence{rankedMeasurement("omlx", 120, 65), wrongBackend}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Engine: "mlx-lm"})
	got := snap.Families[0]
	if got.CurationTier != "pending" || got.BestVariant.CurationTier != "pending" || got.BestVariant.Evidence != nil || len(snap.PendingForHardware) != 1 {
		t.Fatalf("unmeasured variant borrowed evidence: %s %s %+v", got.CurationTier, got.BestVariant.ID, got.BestVariant.Evidence)
	}
	right := rankedMeasurement("mlx-lm", 81, 30)
	smoke := rankedMeasurement("mlx-lm", 120, 100)
	smoke.Suite = "zh-smoke"
	ev["sibling"] = append(ev["sibling"], smoke, right)
	snap = RecommendCatalog(cat, ev, hw, RecommendOptions{Engine: "mlx-lm"})
	if got := snap.Families[0].BestVariant.Evidence; got == nil || *got.Passed != 81 {
		t.Fatalf("wrong measurement for selected pair: %+v", got)
	}
}

func TestRecommendationComparabilityAndBudget(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[3:5]
	output := "output_tps"
	ev["near"][0].SpeedMetric = &output
	check := func(want string) {
		t.Helper()
		snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
		if p := snap.Spotlight.Primary; p == nil || p.ArtifactID != want {
			t.Fatalf("primary=%+v want %s", p, want)
		}
	}
	check("best")
	ev["near"][0].SpeedMetric = ev["best"][0].SpeedMetric
	ev["near"][0].ReasoningMode = "off"
	check("best")
	ev["near"][0].ReasoningMode = "on"
	ev["near"][0].HardwareLabel = "Another Mac"
	check("best")
	ev["near"][0].HardwareLabel = "Test Mac"
	check("near")
	// Transient available RAM dip on a 64 GiB machine must not drift the recommendation.
	hw.RAMAvailableBytes = ptrInt64(8 * GiB)
	cat.Models[1].Artifacts[0].DownloadBytes = 12 * GiB
	check("near")
	// Steady-state total RAM cap (12 GiB -> 9 GiB cap) eliminates the 12 GiB artifact.
	hw.RAMTotalBytes, hw.VRAMBytes = 12*GiB, 9*GiB
	check("best")
}

func TestRecommendationTargetContextAndCoding(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:2]
	atTarget := rankedMeasurement("llama-cpp", 100, 28)
	atTarget.ContextSize = ptrInt64(LongContext)
	ev["fast"] = append(ev["fast"], atTarget)
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
	v := snap.Families[0].BestVariant
	if v.ID != "fast" || v.RecommendedContext != LongContext || v.Evidence.context() != LongContext {
		t.Fatalf("long context did not use the measured preset: %+v", v)
	}
	hwLow := hw
	hwLow.RAMTotalBytes, hwLow.VRAMBytes = 8*GiB, 6*GiB
	if snap := RecommendCatalog(cat, ev, hwLow, RecommendOptions{Intent: "long_context", OnlyCompatible: true}); len(snap.Families) != 0 {
		t.Fatal("64K must account for the larger cache against steady-state cap")
	}
	snap = RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "coding"})
	if snap.Families[0].ID != "slow" {
		t.Fatal("missing coding scores should fall back to overall quality")
	}
	ev["slow"][0].CodingPassed, ev["slow"][0].CodingTotal = ptrInt(2), ptrInt(10)
	ev["fast"][0].CodingPassed, ev["fast"][0].CodingTotal = ptrInt(9), ptrInt(10)
	cat.Models[1].Intents = nil // A measured coding section is stronger than a missing tag.
	snap = RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "coding"})
	if snap.Families[0].ID != "fast" {
		t.Fatal("when available prefer the coding section")
	}
}

func TestRecommendationHybridNeedsFreeVRAMAndHostMemory(t *testing.T) {
	art := rankedArtifact("pack", "strata", 80)
	art.Profiles[0].MinVRAMBytes = ptrInt64(12 * GiB)
	art.Profiles[0].EstimatedMemBytes = 32 * GiB
	cat := &RawCatalog{Models: []RawModel{{ID: "hybrid", Artifacts: []RawArtifact{art}}}}
	hw := HardwareProfile{Platform: "Windows", RAMTotalBytes: 64 * GiB, VRAMBytes: 24 * GiB}
	for _, backend := range []string{"cuda", "hip"} {
		hw.Backend = backend
		for name, tc := range map[string]struct {
			free *int64
			want bool
		}{
			"full": {ptrInt64(0), false}, "low": {ptrInt64(6 * GiB), false},
			"enough": {ptrInt64(12 * GiB), true}, "unknown": {nil, true},
		} {
			hw.VRAMAvailableBytes = tc.free
			got := RecommendCatalog(cat, nil, hw, RecommendOptions{OnlyCompatible: true})
			if (got.Spotlight.Primary != nil) != tc.want || (len(got.Families) > 0) != tc.want {
				t.Errorf("%s VRAM %s: expected compatible=%t, got %+v", backend, name, tc.want, got.Spotlight.Primary)
			}
		}
	}
}

func TestOnlyThinkingScoresAreRecommended(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:3]
	on := rankedMeasurement("llama-cpp", 85, 27)
	on.MeasuredAt = "2026-10-01"
	off := rankedMeasurement("llama-cpp", 120, 200)
	off.ReasoningMode, off.MeasuredAt = "off", "2026-12-01"
	off.CodingPassed, off.CodingTotal = ptrInt(10), ptrInt(10)
	unknown := off
	unknown.ReasoningMode = ""
	ev["slow"] = []RawEvidence{off}
	ev["tiny"] = []RawEvidence{unknown}
	ev["fast"] = []RawEvidence{off, on, unknown}
	for _, intent := range []string{"all", "balanced", "quality", "fast", "coding", "long_context"} {
		t.Run(intent, func(t *testing.T) {
			got := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: intent})
			if got.Spotlight.Primary == nil || got.Spotlight.Primary.ArtifactID != "fast" || got.Stats.VerifiedCount != 1 || len(got.PendingForHardware) != 2 {
				t.Fatalf("primary=%+v verified=%d pending=%d", got.Spotlight.Primary, got.Stats.VerifiedCount, len(got.PendingForHardware))
			}
			m := got.Families[0].BestVariant.Evidence
			if m == nil || m.ReasoningMode != "on" || *m.Passed != 85 || *m.SpeedTPS != 27 {
				t.Fatalf("used wrong mode: %+v", m)
			}
			for _, f := range got.Families[1:] {
				if f.CurationTier != "pending" || f.BestVariant.Evidence != nil || f.BestVariant.ReferenceOnly {
					t.Errorf("showed non-thinking metrics for %s", f.ID)
				}
			}
		})
	}
	if r := ListPendingFromCatalog(cat, ev, "", "zh-core"); r.Count != 2 {
		t.Errorf("expected off and unknown in pending, got %+v", r)
	}
	if order := RankCandidates([]Candidate{{Evidence: &off}, {Evidence: &unknown}, {Evidence: &on}}, "fast"); order[0] != 2 {
		t.Errorf("engine comparison used disabled scores: %v", order)
	}
}

func TestRecommendationSteadyStateCalibratedMemoryAndDiskExempt(t *testing.T) {
	gib := func(v float64) int64 { return int64(v * float64(GiB)) }
	// AD-6bit calibrated estimated_mem_bytes=46 GiB (download=43.52 GiB) fits 64 GiB steady-state cap (48 GiB),
	// whereas RSS-underestimated AD-4bit (estimated_mem_bytes=16.22 GiB < download=33.13 GiB) falls back safely.
	ad6 := RawArtifact{
		ID: "ad-6bit", Platform: "darwin", Format: "directory", Quantization: "AD-6bit",
		DownloadBytes: gib(43.52),
		Profiles: []RawProfile{{
			Engine: "mlx-lm", EstimatedMemBytes: 46 * GiB, MinDiskBytes: 48 * GiB, QualityRank: 95,
		}},
	}
	ad4 := RawArtifact{
		ID: "ad-4bit", Platform: "darwin", Format: "directory", Quantization: "AD-4bit",
		DownloadBytes: gib(33.13),
		Profiles: []RawProfile{{
			Engine: "mlx-lm", EstimatedMemBytes: gib(16.22), MinDiskBytes: 38 * GiB, QualityRank: 90,
		}},
	}
	ad3 := RawArtifact{
		ID: "ad-3bit", Platform: "darwin", Format: "directory", Quantization: "AD-3bit",
		DownloadBytes: gib(25.12),
		Profiles: []RawProfile{{
			Engine: "mlx-lm", EstimatedMemBytes: gib(19.59), MinDiskBytes: 30 * GiB, QualityRank: 85,
		}},
	}
	cat := &RawCatalog{Models: []RawModel{{
		ID: "qwen4-35b-a3b-uncensored", Intents: []string{"balanced", "coding", "quality"},
		Artifacts: []RawArtifact{ad6, ad4, ad3},
	}}}
	ev := map[string][]RawEvidence{
		"ad-6bit": {rankedMeasurement("mlx-lm", 120, 47.0)},
		"ad-4bit": {rankedMeasurement("mlx-lm", 119, 51.1)},
		"ad-3bit": {rankedMeasurement("mlx-lm", 115, 53.0)},
	}
	hw := HardwareProfile{
		Platform: "Darwin", Backend: "metal", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB,
		RAMAvailableBytes: ptrInt64(31 * GiB), DiskFreeBytes: ptrInt64(60 * GiB),
	}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if got := snap.Families[0].BestVariant; got.ID != "ad-4bit" && got.ID != "ad-6bit" {
		t.Fatalf("expected steady-state 4bit/6bit choice, got %+v", got)
	}
	var got6, got4 RecommendedVariant
	for _, v := range snap.Families[0].Variants {
		if v.ID == "ad-6bit" {
			got6 = v
		}
		if v.ID == "ad-4bit" {
			got4 = v
		}
	}
	if got6.Fit.Level == FitIncompatible || got6.EstimatedLaunchGB() != 46.0 {
		t.Fatalf("calibrated AD-6bit should fit at 46.0 GiB, got level=%s reason=%s est=%.2f", got6.Fit.Level, got6.Fit.ReasonCode, got6.EstimatedLaunchGB())
	}
	if got4.EstimatedLaunchGB() < 33.13 {
		t.Fatalf("underestimated RSS for AD-4bit must fall back >= download size, got %.2f", got4.EstimatedLaunchGB())
	}

	// Low disk (25 GiB < 30 GiB min_disk) marks uninstalled AD-3bit insufficient_disk,
	// while HardwareFitForInstalled(true) recovers the runtime hardware fit.
	hwLowDisk := hw
	hwLowDisk.DiskFreeBytes = ptrInt64(25 * GiB)
	snapLow := RecommendCatalog(cat, ev, hwLowDisk, RecommendOptions{})
	var low3 RecommendedVariant
	for _, v := range snapLow.Families[0].Variants {
		if v.ID == "ad-3bit" {
			low3 = v
		}
	}
	if low3.Fit.Level != FitIncompatible || low3.Fit.ReasonCode != "insufficient_disk" {
		t.Fatalf("uninstalled AD-3bit on 25 GiB disk = %+v, want insufficient_disk", low3.Fit)
	}
	if instFit := low3.HardwareFitForInstalled(true); instFit.Level == FitIncompatible {
		t.Fatalf("installed AD-3bit must exempt disk gate, got %+v", instFit)
	}
}

func TestBuildSpotlightDeduplicatesBaseModelGroup(t *testing.T) {
	cat, ev, hw := rankedFixture()
	mkFam := func(id string, passed int, speed float64, intents []string) RawModel {
		ev[id] = []RawEvidence{rankedMeasurement("llama-cpp", passed, speed)}
		return RawModel{ID: id, Intents: intents, Artifacts: []RawArtifact{rankedArtifact(id, "llama-cpp", 90)}}
	}
	cat.Models = []RawModel{
		mkFam("qwen4-35b-a3b", 119, 60, []string{"balanced", "coding", "quality"}),
		mkFam("qwen4-35b-a3b-uncensored", 119, 58, []string{"balanced", "coding", "quality"}),
		mkFam("qwen4-35b-a3b-fable-5-coding", 118, 65, []string{"coding"}),
		mkFam("gemma-4-31b", 114, 42, []string{"balanced", "coding", "quality"}),
		mkFam("qwen3.5-9b", 104, 95, []string{"fast"}),
		mkFam("bonsai-2.5-27b", 106, 55, []string{"balanced", "quality"}),
	}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Spotlight.Primary == nil {
		t.Fatal("expected non-nil primary")
	}
	qwen4Count := 0
	allPicks := append([]SpotlightPick{*snap.Spotlight.Primary}, snap.Spotlight.SidePicks...)
	for _, sp := range allPicks {
		if sp.FamilyID == "qwen4-35b-a3b" || sp.FamilyID == "qwen4-35b-a3b-uncensored" || sp.FamilyID == "qwen4-35b-a3b-fable-5-coding" {
			qwen4Count++
		}
	}
	if qwen4Count != 1 {
		t.Fatalf("expected exactly 1 qwen4-35b-a3b base-group pick in spotlight, got %d: %+v", qwen4Count, snap.Spotlight)
	}
	if len(snap.Spotlight.SidePicks) != 3 {
		t.Fatalf("expected 3 distinct side picks, got %+v", snap.Spotlight.SidePicks)
	}

	// Narrow filter containing only same-base derived families must NOT backfill duplicate base groups.
	narrowCat := &RawCatalog{Models: []RawModel{
		mkFam("qwen4-35b-a3b", 119, 60, []string{"coding"}),
		mkFam("qwen4-35b-a3b-uncensored", 119, 58, []string{"coding"}),
	}}
	narrowSnap := RecommendCatalog(narrowCat, ev, hw, RecommendOptions{Intent: "coding"})
	if narrowSnap.Spotlight.Primary == nil || len(narrowSnap.Spotlight.SidePicks) != 0 {
		t.Fatalf("expected no same-base backfill in narrow spotlight, got %+v", narrowSnap.Spotlight)
	}
}
