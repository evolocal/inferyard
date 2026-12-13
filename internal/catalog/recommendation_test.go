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
	hw.RAMAvailableBytes = ptrInt64(8 * GiB)
	cat.Models[1].Artifacts[0].DownloadBytes = 12 * GiB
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
	hw.RAMAvailableBytes = ptrInt64(6 * GiB)
	if snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context", OnlyCompatible: true}); len(snap.Families) != 0 {
		t.Fatal("64K must account for the larger cache")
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
