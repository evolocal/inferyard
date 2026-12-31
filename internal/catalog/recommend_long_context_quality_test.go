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
		if got := frontierArtifactIDs(snap); !slices.Equal(got, []string{"accurate-64k"}) {
			t.Fatalf("pass=%d: long_context frontier=%v, want [accurate-64k]", pass, got)
		}
		if snap.Frontier.BelowFloorCount != 1 {
			t.Fatalf("pass=%d: below_floor_count=%d, want 1", pass, snap.Frontier.BelowFloorCount)
		}
		if snap.Families[0].BestVariant.ID != "accurate-64k" {
			t.Fatalf("pass=%d: long_context ranked %s first, want accurate-64k", pass, snap.Families[0].BestVariant.ID)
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

	t.Run("non_dominated_64k_tradeoffs_both_appear_on_frontier", func(t *testing.T) {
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
			if got := frontierArtifactIDs(snap); !slices.Equal(got, []string{"accurate-64k", "qualified-mid-fast-64k"}) {
				t.Fatalf("pass=%d: got %v, want [accurate-64k qualified-mid-fast-64k]", pass, got)
			}
			slices.Reverse(cat.Models)
		}
	})

	t.Run("below_floor_fast_64k_excluded_even_when_faster", func(t *testing.T) {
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
		if got := frontierArtifactIDs(snap); !slices.Equal(got, []string{"accurate-slow-64k"}) {
			t.Fatalf("got %v, want [accurate-slow-64k]", got)
		}
		if snap.Frontier.BelowFloorCount != 1 {
			t.Fatalf("below_floor_count=%d, want 1", snap.Frontier.BelowFloorCount)
		}
	})

	t.Run("off_context_candidates_do_not_enter_64k_frontier", func(t *testing.T) {
		cat, ev := mkCat([]struct {
			id     string
			passed int
			speed  float64
			ctx    int64
		}{
			{"accurate-64k", 118, 35, LongContext},
			{"faster-8k", 120, 200, 8192},
		})
		snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Intent: "long_context"})
		if got := frontierArtifactIDs(snap); !slices.Equal(got, []string{"accurate-64k"}) {
			t.Fatalf("off-context 8k leaked into 64k frontier: got %v", got)
		}
		if snap.Frontier.BelowFloorCount != 0 {
			t.Fatalf("expected 0 below_floor_count in 64k cohort, got %d", snap.Frontier.BelowFloorCount)
		}
		if snap.Families[0].BestVariant.ID != "accurate-64k" {
			t.Fatalf("expected 64k model ranked first, got %s", snap.Families[0].BestVariant.ID)
		}
	})
}
