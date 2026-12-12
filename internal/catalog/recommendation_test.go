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

func TestRecommendationBudgetTracksSelectedGPU(t *testing.T) {
	cat, _, _ := rankedFixture()
	hw := ExtractHardwareProfile([]byte(`{"platform":"Linux","memory_total_bytes":34359738368,"gpu":{"devices":[{"vendor":"NVIDIA","memory_total_bytes":12884901888,"memory_free_bytes":0}]}}`))
	if got := RecommendCatalog(cat, nil, hw, RecommendOptions{OnlyCompatible: true}); len(got.Families) > 0 {
		t.Fatal("a GPU with no free memory must not receive a recommendation")
	}
}

func TestRecommendationQualityFallbackAndMemoryTie(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:3]
	ev["fast"][0].SpeedTPS = ptrFloat64(10)
	if snap := RecommendCatalog(cat, ev, hw, RecommendOptions{}); snap.Families[0].ID != "slow" {
		t.Fatal("when only a low-scoring model clears the speed floor, use the most accurate")
	}
	ev["slow"] = []RawEvidence{rankedMeasurement("llama-cpp", 110, 35)}
	ev["fast"] = []RawEvidence{rankedMeasurement("llama-cpp", 109, 35)}
	cat.Models[1].Artifacts[0].DownloadBytes = 3 * GiB
	if snap := RecommendCatalog(cat, ev, hw, RecommendOptions{}); snap.Families[0].ID != "fast" {
		t.Fatal("equal speeds within the two-question window should prefer lower memory")
	}
}

func TestRecommendationOtherMetricsDoNotHideComparablePair(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[3:]
	ev["outside"][0] = rankedMeasurement("llama-cpp", 116, 95)
	output := "output_tps"
	ev["outside"][0].SpeedMetric = &output
	got := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if got.Families[0].ID != "near" {
		t.Fatalf("third candidate broke the decode comparison: %s", got.Families[0].ID)
	}
}

func TestRecommendationReferenceSpeedIsNotALocalFloor(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:2]
	hw.GPULabel = "Other accelerator"
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Families[0].ID != "slow" {
		t.Fatal("a reference device speed rejected the best model")
	}
	hw.GPULabel = "Test Mac"
	if got := RecommendCatalog(cat, ev, hw, RecommendOptions{}); got.Families[0].ID != "fast" {
		t.Fatal("same accelerator should use the measured speed")
	}
}

func TestRecommendationAlternativeEngineHasItsOwnEvidence(t *testing.T) {
	cat, ev, hw := rankedFixture()
	art := rankedArtifact("mlx", "mlx-lm", 50)
	art.Format = "directory"
	art.Profiles[0].RecommendedArgs = []string{"--mlx-only"}
	cat.Models = []RawModel{{ID: "one", Artifacts: []RawArtifact{art}}}
	ev[art.ID] = []RawEvidence{rankedMeasurement("mlx-lm", 120, 60), rankedMeasurement("omlx", 99, 30)}
	got := RecommendCatalog(cat, ev, hw, RecommendOptions{Engine: "omlx"})
	if len(got.Families) != 1 {
		t.Fatal("compatible directory omitted for oMLX")
	}
	v := got.Families[0].BestVariant
	if v.Engine != "omlx" || v.Evidence == nil || *v.Evidence.Passed != 99 || len(v.RecommendedArgs) != 0 {
		t.Fatalf("wrong projected engine/score/arguments: %+v", v)
	}
	ev[art.ID] = ev[art.ID][:1]
	got = RecommendCatalog(cat, ev, hw, RecommendOptions{Engine: "omlx", Curation: "verified"})
	if len(got.Families) != 0 {
		t.Fatal("filter retained an unmatched score")
	}
}

func TestRecommendationGoalsUseMeasuredCandidatesWithoutEditorialTags(t *testing.T) {
	cat, ev, hw := rankedFixture()
	for i := range cat.Models {
		cat.Models[i].Intents = []string{"balanced"}
	}
	for goal, want := range map[string]string{"quality": "slow", "fast": "fast", "long_context": "slow"} {
		got := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: goal, OnlyCompatible: true})
		if p := got.Spotlight.Primary; p == nil || p.ArtifactID != want {
			t.Errorf("%s got %+v, want %s", goal, p, want)
		}
	}
	cat.Models[0].Intents = []string{"long_context"}
	cat.Models[0].MaxContext = 32768
	got := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context", OnlyCompatible: true})
	if p := got.Spotlight.Primary; p == nil || p.ArtifactID == "slow" {
		t.Error("a tag cannot override the 32K model limit")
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

func TestRecommendationHybridBudgetIncludesExtraContext(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:1]
	art := rankedArtifact("pack", "strata", 80)
	art.Profiles[0].RecommendedContext = ptrInt64(8192)
	cat.Models[0].Artifacts = []RawArtifact{art}
	hw.RAMAvailableBytes = ptrInt64(7 * GiB)
	if got := RecommendCatalog(cat, ev, hw, RecommendOptions{}); got.Spotlight.Primary == nil {
		t.Fatal("pack should fit at 8K")
	}
	if got := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"}); got.Spotlight.Primary != nil {
		t.Error("64K must add memory above the resident pack estimate")
	}
}

func TestRecommendationCPUSpeedBelongsToMeasuredCPU(t *testing.T) {
	cat, ev, _ := rankedFixture()
	cat.Models = cat.Models[:2]
	for _, id := range []string{"slow", "fast"} {
		ev[id][0].Backends = []string{"cpu"}
		ev[id][0].HardwareLabel = "Intel Core i7-1255U + 38.8 GiB RAM"
	}
	for cpu, want := range map[string]string{"AMD Ryzen 9 9950X": "slow", "Intel Core i7-1255U": "fast"} {
		hw := ExtractHardwareProfileFromMap(map[string]any{"platform": "Linux", "memory_total_bytes": 32 * GiB, "cpu_model": cpu})
		if got := RecommendCatalog(cat, ev, hw, RecommendOptions{}); got.Families[0].ID != want {
			t.Errorf("%s borrowed speed from a different CPU: got %s, want %s", cpu, got.Families[0].ID, want)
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

func TestOnlyThinkingWithoutEligibleRun(t *testing.T) {
	cat, ev, hw := rankedFixture()
	for _, runs := range ev {
		runs[0].ReasoningMode = "off"
	}
	onlyVerified := RecommendCatalog(cat, ev, hw, RecommendOptions{Curation: "verified"})
	if onlyVerified.Spotlight.Primary != nil || len(onlyVerified.Families) != 0 {
		t.Error("off-only data appeared in verified results")
	}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Spotlight.Primary == nil || snap.Spotlight.Primary.ArtifactID != "slow" || snap.Families[0].BestVariant.Evidence != nil {
		t.Fatal("expected an unscored hardware fallback")
	}
	v := RecommendedVariant{Engine: "llama-cpp", Fit: FitResult{Backend: "metal"}, Evidence: &ev["fast"][0]}
	if live := v.ForRun(v.Engine, "metal", 8192); live.Evidence != nil || live.CurationTier != "pending" {
		t.Error("decoded snapshot reused off score")
	}
}

func TestPendingPlanSeparatesReasoningModes(t *testing.T) {
	cat, ev, hw := rankedFixture()
	cat.Models = cat.Models[:2]
	ev["slow"][0].ReasoningMode = "off"
	for mode, want := range map[string]string{"": "slow", "on": "slow", "off": "fast"} {
		plan := PlanPendingMatrixFromProfile(cat, ev, hw, "node", nil, MatrixPlanOptions{ReasoningMode: mode})
		groups := plan.MatrixPlan.Groups
		if len(groups) != 1 || groups[0].Models[0].Name != want {
			t.Errorf("mode %q got %v want %s", mode, groups, want)
		}
	}
}
