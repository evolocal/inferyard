package catalog

import (
	"slices"
	"testing"
)

func TestRecommendationLongContextEnforcesQualityFloorAndAccuracyWindow(t *testing.T) {
	accurateEv := rankedMeasurement("llama-cpp", 118, 35)
	accurateEv.ContextSize = ptrInt64(LongContext)
	brokenFastEv := rankedMeasurement("llama-cpp", 10, 160)
	brokenFastEv.ContextSize = ptrInt64(LongContext)

	cat := &RawCatalog{
		Models: []RawModel{
			{
				ID: "accurate-64k", FeaturedRank: 90, Intents: []string{"long_context"},
				MaxContext: 131072, Artifacts: []RawArtifact{rankedArtifact("accurate-64k", "llama-cpp", 90)},
			},
			{
				ID: "broken-fast-64k", FeaturedRank: 80, Intents: []string{"long_context"},
				MaxContext: 131072, Artifacts: []RawArtifact{rankedArtifact("broken-fast-64k", "llama-cpp", 80)},
			},
		},
	}
	ev := map[string][]RawEvidence{
		"accurate-64k":    {accurateEv},
		"broken-fast-64k": {brokenFastEv},
	}
	hw := HardwareProfile{
		Platform:      "Darwin",
		Backend:       "metal",
		RAMTotalBytes: 64 * GiB,
		VRAMBytes:     48 * GiB,
	}

	for pass := 0; pass < 2; pass++ {
		snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
		primary := snap.Spotlight.Primary
		if primary == nil || primary.ArtifactID != "accurate-64k" {
			t.Fatalf(
				"pass=%d: long_context crowned low-accuracy fast model as primary: got %+v, want accurate-64k (118/120 @ 35 tok/s over 10/120 @ 160 tok/s)",
				pass, primary,
			)
		}
		if snap.Families[0].BestVariant.ID != "accurate-64k" {
			t.Fatalf(
				"pass=%d: long_context ranked %s first, want accurate-64k",
				pass, snap.Families[0].BestVariant.ID,
			)
		}
		slices.Reverse(cat.Models)
	}
}

func TestRecommendationLongContextWindowBoundariesAndOffContextIsolation(t *testing.T) {
	hw := HardwareProfile{
		Platform:      "Darwin",
		Backend:       "metal",
		RAMTotalBytes: 64 * GiB,
		VRAMBytes:     48 * GiB,
	}

	mk64K := func(passed int, speed float64) RawEvidence {
		ev := rankedMeasurement("llama-cpp", passed, speed)
		ev.ContextSize = ptrInt64(LongContext)
		return ev
	}
	mkCat := func(specs []struct {
		id     string
		passed int
		speed  float64
		ctx    int64
	}) (*RawCatalog, map[string][]RawEvidence) {
		var models []RawModel
		ev := map[string][]RawEvidence{}
		for i, s := range specs {
			models = append(models, RawModel{
				ID: s.id, FeaturedRank: 100 - i, Intents: []string{"long_context"},
				MaxContext: 131072, Artifacts: []RawArtifact{rankedArtifact(s.id, "llama-cpp", 100-i)},
			})
			m := rankedMeasurement("llama-cpp", s.passed, s.speed)
			if s.ctx > 0 {
				m.ContextSize = ptrInt64(s.ctx)
			}
			ev[s.id] = []RawEvidence{m}
		}
		return &RawCatalog{Models: models}, ev
	}

	t.Run("outside_tie_window_does_not_beat_more_accurate_64k_model", func(t *testing.T) {
		cat, ev := mkCat([]struct {
			id     string
			passed int
			speed  float64
			ctx    int64
		}{
			{"accurate-64k", 118, 35, LongContext},
			{"qualified-mid-fast-64k", 90, 160, LongContext},
		})
		for pass := 0; pass < 2; pass++ {
			snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
			if snap.Spotlight.Primary == nil || snap.Spotlight.Primary.ArtifactID != "accurate-64k" {
				t.Fatalf("pass=%d: got %+v, want accurate-64k", pass, snap.Spotlight.Primary)
			}
			slices.Reverse(cat.Models)
		}
	})

	t.Run("within_tie_window_prefers_faster_64k_model", func(t *testing.T) {
		cat, ev := mkCat([]struct {
			id     string
			passed int
			speed  float64
			ctx    int64
		}{
			{"accurate-64k", 118, 35, LongContext},
			{"tied-faster-64k", 116, 70, LongContext},
		})
		for pass := 0; pass < 2; pass++ {
			snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
			if snap.Spotlight.Primary == nil || snap.Spotlight.Primary.ArtifactID != "tied-faster-64k" {
				t.Fatalf("pass=%d: got %+v, want tied-faster-64k", pass, snap.Spotlight.Primary)
			}
			slices.Reverse(cat.Models)
		}
	})

	t.Run("accurate_slow_64k_beats_weaker_faster_64k", func(t *testing.T) {
		cat, ev := mkCat([]struct {
			id     string
			passed int
			speed  float64
			ctx    int64
		}{
			{"accurate-slow-64k", 118, 12, LongContext},
			{"weaker-faster-64k", 70, 30, LongContext},
		})
		snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
		if snap.Spotlight.Primary == nil || snap.Spotlight.Primary.ArtifactID != "accurate-slow-64k" {
			t.Fatalf("got %+v, want accurate-slow-64k", snap.Spotlight.Primary)
		}
	})

	t.Run("off_context_candidates_do_not_enter_long_context_window", func(t *testing.T) {
		ev64 := mk64K(118, 35)
		ev8A := rankedMeasurement("llama-cpp", 118, 35)
		ev8A.ContextSize = ptrInt64(8192)
		ev8B := rankedMeasurement("llama-cpp", 117, 150)
		ev8B.ContextSize = ptrInt64(8192)

		r64 := rankCandidate(0, Candidate{Evidence: &ev64}, "long_context")
		r8A := rankCandidate(1, Candidate{Evidence: &ev8A}, "long_context")
		r8B := rankCandidate(2, Candidate{Evidence: &ev8B}, "long_context")
		if r8A.inWindow(r64, "long_context") {
			t.Fatal("off-context candidate must not enter 64k candidate tie window")
		}
		if r8B.inWindow(r8A, "long_context") {
			t.Fatal("off-context pair must not enter long_context tie window")
		}
		order := RankCandidates([]Candidate{{Evidence: &ev8A}, {Evidence: &ev8B}}, "long_context")
		if order[0] != 0 {
			t.Fatalf("off-context long_context order = %v, want index 0 (higher accuracy) first", order)
		}
	})
}
