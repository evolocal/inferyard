package catalog

import (
	"testing"
)

func TestMatchesDeviceTokenBoundaryAware(t *testing.T) {
	cases := []struct {
		name   string
		device string
		label  string
		want   bool
	}{
		{"m5_must_not_match_m5_pro", "Apple M5", "Apple M5 Pro 64GB", false},
		{"m5_matches_m5_24gb", "Apple M5", "Apple M5 24GB", true},
		{"m5_pro_matches_m5_pro_64gb", "Apple M5 Pro", "Apple M5 Pro 64GB", true},
		{"m5_must_not_match_m5_max", "Apple M5", "Apple M5 Max 128GB", false},
		{"desktop_4060_must_not_match_laptop", "RTX 4060", "RTX 4060 Laptop 8GB + 16GB RAM", false},
		{"nvidia_desktop_4060_must_not_match_laptop", "NVIDIA GeForce RTX 4060", "RTX 4060 Laptop 8GB + 16GB RAM", false},
		{"nvidia_laptop_4060_matches_laptop", "NVIDIA GeForce RTX 4060 Laptop GPU", "RTX 4060 Laptop 8GB + 16GB RAM", true},
		{"desktop_4060_must_not_match_ti", "NVIDIA GeForce RTX 4060", "RTX 4060 Ti 16GB", false},
		{"desktop_4060_matches_desktop", "NVIDIA GeForce RTX 4060 GPU", "RTX 4060 8GB + 32GB RAM", true},
		{"rtx_5090_matches_win_rtx_5090", "NVIDIA GeForce RTX 5090", "Win RTX 5090", true},
		{"rx_7900_xt_must_not_match_xtx", "AMD Radeon RX 7900 XT", "RX 7900 XTX 24GB", false},
		{"rx_7900_xt_matches_rx_7900_xt", "AMD Radeon RX 7900 XT", "RX 7900 XT 20GB", true},
		{"intel_cpu_with_trademarks_and_freq", "Intel(R) Core(TM) i7-1255U CPU @ 1.70GHz", "Intel Core i7-1255U + 38.8 GiB RAM", true},
		{"m1_must_not_match_m10", "Apple M1", "Apple M10 32GB", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := &RawEvidence{HardwareLabel: tc.label}
			if got := ev.matchesDevice(tc.device); got != tc.want {
				t.Fatalf("matchesDevice(%q vs %q) = %v, want %v", tc.device, tc.label, got, tc.want)
			}
		})
	}
}

func TestBaseModelGroupDeduplicatesNamedFamiliesInSpotlight(t *testing.T) {
	_, _, hw := rankedFixture()
	ev := map[string][]RawEvidence{}
	mkFam := func(id, title, baseModel string, passed int, speed float64, intents []string) RawModel {
		ev[id] = []RawEvidence{rankedMeasurement("llama-cpp", passed, speed)}
		return RawModel{
			ID: id, Title: title, BaseModel: baseModel, Intents: intents,
			Artifacts: []RawArtifact{rankedArtifact(id, "llama-cpp", 90)},
		}
	}
	cat := &RawCatalog{Models: []RawModel{
		mkFam("qwen4-35b-a3b", "Qwen4-35B-A3B", "", 119, 60, []string{"balanced", "coding", "quality"}),
		mkFam("qwen4-27b-a3b-heretic-reap", "Qwen4-27B-A3B-Heretic-REAP", "Qwen4-35B-A3B", 118, 65, []string{"coding", "fast"}),
		mkFam("qwen3.8-27b", "Qwen3.8-27B", "", 116, 48, []string{"balanced", "quality"}),
		mkFam("bonsai-2.5-27b", "Ternary-Bonsai-2.5-27B", "Qwen3.8-27B", 115, 70, []string{"fast", "coding"}),
		mkFam("inkling-2-mini", "Inkling-2-Mini", "", 112, 55, []string{"balanced", "quality"}),
		mkFam("neutrino-2", "Neutrino-2", "Inkling-2-Mini", 111, 80, []string{"fast"}),
		mkFam("ornith-1.5-35b-a3b", "Ornith-1.5-35B-A3B", "Qwen3.5-35B-A3B", 110, 50, []string{"balanced"}),
		mkFam("ornith-alt", "Ornith-Alt", "Qwen3.5-35B-A3B", 109, 52, []string{"fast"}),
		mkFam("glm-5.3-flash-152e", "GLM-5.3-Flash-Coder-152E", "GLM-5.3-Flash", 108, 45, []string{"coding"}),
		mkFam("flint-poly", "Flint (PolyStrata)", "Flint", 105, 40, []string{"quality"}),
	}}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Spotlight.Primary == nil {
		t.Fatal("expected primary spotlight pick")
	}
	allIDs, baseLookup := buildRawBaseModelLookup(cat.Models)
	if g1, g2 := resolveBaseModelGroup("qwen4-35b-a3b", "", allIDs, baseLookup), resolveBaseModelGroup("qwen4-27b-a3b-heretic-reap", "Qwen4-35B-A3B", allIDs, baseLookup); g1 != g2 {
		t.Fatalf("qwen4-27b-a3b-heretic-reap group %q != qwen4-35b-a3b group %q", g2, g1)
	}
	if g1, g2 := resolveBaseModelGroup("qwen3.8-27b", "", allIDs, baseLookup), resolveBaseModelGroup("bonsai-2.5-27b", "Qwen3.8-27B", allIDs, baseLookup); g1 != g2 {
		t.Fatalf("bonsai-2.5-27b group %q != qwen3.8-27b group %q", g2, g1)
	}
	if g1, g2 := resolveBaseModelGroup("inkling-2-mini", "", allIDs, baseLookup), resolveBaseModelGroup("neutrino-2", "Inkling-2-Mini", allIDs, baseLookup); g1 != g2 {
		t.Fatalf("neutrino-2 group %q != inkling-2-mini group %q", g2, g1)
	}
	if g1, g2 := resolveBaseModelGroup("ornith-1.5-35b-a3b", "Qwen3.5-35B-A3B", allIDs, baseLookup), resolveBaseModelGroup("ornith-alt", "Qwen3.5-35B-A3B", allIDs, baseLookup); g1 != g2 || g1 != "qwen3.5-35b-a3b" {
		t.Fatalf("ornith variants must share normalized base group qwen3.5-35b-a3b, got %q and %q", g1, g2)
	}
	if g := resolveBaseModelGroup("glm-5.3-flash-152e", "GLM-5.3-Flash", allIDs, baseLookup); g != "glm-5.3-flash" {
		t.Fatalf("glm-5.3-flash-152e group = %q, want glm-5.3-flash", g)
	}
	if g := resolveBaseModelGroup("flint-poly", "Flint", allIDs, baseLookup); g != "flint" {
		t.Fatalf("flint-poly group = %q, want flint", g)
	}

	seenGroups := map[string]string{}
	picks := append([]SpotlightPick{*snap.Spotlight.Primary}, snap.Spotlight.SidePicks...)
	for _, p := range picks {
		var fam RecommendedModel
		for _, f := range snap.Families {
			if f.ID == p.FamilyID {
				fam = f
				break
			}
		}
		g := fam.baseGroup
		if prev, dup := seenGroups[g]; dup {
			t.Fatalf("spotlight picked duplicate base group %q: %s and %s", g, prev, p.FamilyID)
		}
		seenGroups[g] = p.FamilyID
	}
}

func TestForEngineAllowsRuntimeConfigWithEvidenceAndSkipsUnmeasuredGGUF(t *testing.T) {
	hw := HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro"}
	withStrata := RawArtifact{
		ID: "qwen4-gguf", Format: "gguf", Platform: "any", DownloadBytes: 20 * GiB,
		Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 24 * GiB, QualityRank: 90}},
	}
	withoutStrata := RawArtifact{
		ID: "plain-gguf", Format: "gguf", Platform: "any", DownloadBytes: 4 * GiB,
		Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 6 * GiB, QualityRank: 80}},
	}
	ev := map[string][]RawEvidence{
		"qwen4-gguf": {
			rankedMeasurement("llama-cpp", 116, 48),
			rankedMeasurement("strata", 118, 62),
		},
		"plain-gguf": {rankedMeasurement("llama-cpp", 100, 80)},
	}
	cat := &RawCatalog{Models: []RawModel{
		{ID: "qwen4", Intents: []string{"balanced"}, Artifacts: []RawArtifact{withStrata}},
		{ID: "plain", Intents: []string{"balanced"}, Artifacts: []RawArtifact{withoutStrata}},
	}}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{Engine: "strata"})
	if len(snap.Families) != 1 || snap.Families[0].ID != "qwen4" {
		t.Fatalf("expected only qwen4 with strata evidence, got %+v", snap.Families)
	}
	bv := snap.Families[0].BestVariant
	if bv.Engine != "strata" || bv.CurationTier != "verified" || bv.Evidence == nil || bv.Evidence.Engine != "strata" {
		t.Fatalf("expected verified strata variant, got %+v", bv)
	}
}

func TestEmptyProfilesOnlySynthesizeDefaultForGGUF(t *testing.T) {
	hw := HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}
	cat := &RawCatalog{Models: []RawModel{{
		ID: "mixed",
		Artifacts: []RawArtifact{
			{ID: "bare-gguf", Format: "gguf", Platform: "any", DownloadBytes: 4 * GiB},
			{ID: "bare-dir", Format: "directory", Platform: "darwin/arm64", DownloadBytes: 4 * GiB},
			{ID: "bare-ninfer", Format: "ninfer", Platform: "windows/amd64", DownloadBytes: 4 * GiB},
			{ID: "bare-pack", Format: "strata_pack", Platform: "any", DownloadBytes: 4 * GiB},
		},
	}}}
	snap := RecommendCatalog(cat, nil, hw, RecommendOptions{})
	if len(snap.Families) != 1 || len(snap.Families[0].Variants) != 1 {
		t.Fatalf("expected only 1 synthesized variant (gguf), got %+v", snap.Families)
	}
	if v := snap.Families[0].Variants[0]; v.ID != "bare-gguf" || v.Engine != "llama-cpp" {
		t.Fatalf("unexpected synthesized variant: %+v", v)
	}
}

func TestLiveOffOnlyEvidenceNotDroppedToPending(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	macHW := HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "26.4", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB, GPULabel: "Apple M5 Pro"}
	snap := RecommendCatalog(cat, evMap, macHW, RecommendOptions{})
	found := map[string]RecommendedVariant{}
	for _, fam := range snap.Families {
		for _, v := range fam.Variants {
			found[v.ID] = v
		}
	}
	for _, id := range []string{"model-qwen3-0.6b-mlx", "model-qwen3-14b-mlx-4bit", "model-qwen3.5-9b-mlx-4bit"} {
		v, ok := found[id]
		if !ok {
			t.Fatalf("missing expected artifact %s in live recommendation snapshot", id)
		}
		if v.CurationTier != "verified" || v.Evidence == nil || v.Evidence.ReasoningMode != "off" {
			t.Fatalf("off-only live artifact %s must be verified (not pending): tier=%q ev=%+v", id, v.CurationTier, v.Evidence)
		}
	}
}
