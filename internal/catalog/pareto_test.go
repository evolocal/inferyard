package catalog

import (
	"slices"
	"testing"
)

func TestParetoFrontierQualityFloorOverrideAndEmptyWhenAllBelow(t *testing.T) {
	cat, ev, hw := rankedFixture()
	strict := 0.96
	snapStrict := RecommendCatalog(cat, ev, hw, RecommendOptions{QualityFloor: &strict})
	if snapStrict.Frontier.QualityFloor != strict {
		t.Fatalf("quality_floor = %v, want %v", snapStrict.Frontier.QualityFloor, strict)
	}
	if got := frontierArtifactIDs(snapStrict); !slices.Equal(got, []string{"slow", "best"}) {
		t.Fatalf("strict frontier = %v, want [slow best]", got)
	}
	if snapStrict.Frontier.BelowFloorCount != 4 {
		t.Fatalf("strict below_floor_count = %d, want 4", snapStrict.Frontier.BelowFloorCount)
	}

	impossible := 1.0
	ev["slow"][0].Passed = ptrInt(119)
	ev["slow"][0].PassRate = ptrFloat64(119.0 / 120.0)
	snapEmpty := RecommendCatalog(cat, ev, hw, RecommendOptions{QualityFloor: &impossible})
	if len(snapEmpty.Frontier.Points) != 0 || snapEmpty.Frontier.BelowFloorCount != 6 {
		t.Fatalf("expected empty frontier when all below 1.0, got %+v", snapEmpty.Frontier)
	}
}

func TestParetoFrontierLiveCatalogMultipleNonDominatedPoints(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	macHW := HardwareProfile{
		Platform: "Darwin", Backend: "metal", OSVersion: "26.4",
		RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro",
	}
	snap := RecommendCatalog(cat, evMap, macHW, RecommendOptions{})
	if snap.Frontier.QualityFloor != DefaultQualityFloor {
		t.Fatalf("quality_floor = %v, want %v", snap.Frontier.QualityFloor, DefaultQualityFloor)
	}
	if len(snap.Frontier.Points) < 2 {
		t.Fatalf("expected multi-point Pareto frontier on M5 Pro 64GB, got %+v", snap.Frontier.Points)
	}
	for _, pt := range snap.Frontier.Points {
		if pt.PassRate+paretoEpsilon < DefaultQualityFloor {
			t.Fatalf("live frontier point below 70%% floor: %+v", pt)
		}
		if pt.SpeedTPS <= 0 || pt.MemUsedBytes <= 0 {
			t.Fatalf("live frontier point missing positive speed/memory: %+v", pt)
		}
		if _, _, ok := FindVariant(snap.Families, pt.FamilyID, pt.ArtifactID, pt.Engine); !ok {
			t.Fatalf("frontier point not resolvable in snap.Families: %+v", pt)
		}
	}
}
