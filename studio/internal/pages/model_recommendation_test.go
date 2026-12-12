package pages

import (
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func scoredVariant(id string, gib int64, score int) inferyard.ModelCatalogVariant {
	v := engineTestCatalog().Families[0].Variants[1]
	v.ID = id
	v.DownloadBytes = gib << 30
	v.CurationTier = "verified"
	v.Evidence.Passed = ptr(score)
	v.Evidence.Total = ptr(120)
	v.Evidence.SpeedTPS = ptr(35.0)
	return v
}

func TestRecommendationReconsidersEveryVariantAfterBudget(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":34359738368,"memory_available_bytes":17179869184}}`)
	large := scoredVariant("too-big", 23, 120)
	small := scoredVariant("small", 10, 113)
	fast := scoredVariant("first-side", 6, 87)
	other := scoredVariant("not-in-sides", 11, 105)
	snap := inferyard.ModelCatalogSnapshot{
		Families:  []inferyard.ModelCatalogFamily{engineTestFamily("large", "Qwen", large, small), engineTestFamily("fast", "Qwen", fast), engineTestFamily("other", "Qwen", other)},
		Spotlight: inferyard.ModelCatalogSpotlight{Primary: &inferyard.ModelCatalogSpotlightPick{FamilyID: "large", ArtifactID: large.ID}, SidePicks: []inferyard.ModelCatalogSpotlightPick{{FamilyID: "fast", ArtifactID: fast.ID, Role: "fast"}}},
	}
	got := s.launchableSpotlight(snap)
	if p := got.Spotlight.Primary; p == nil || p.ArtifactID != small.ID || got.Families[0].BestVariant.ID != small.ID {
		t.Fatalf("missed smaller variant after budget check: %+v", p)
	}
	if snap.Families[0].BestVariant.ID != large.ID || snap.Families[0].Variants[0].Fit.Level != "optimal" {
		t.Fatal("changed cached catalog")
	}
	snap.Families[0].Variants = snap.Families[0].Variants[:1]
	if p := s.launchableSpotlight(snap).Spotlight.Primary; p == nil || p.ArtifactID != other.ID {
		t.Fatalf("missed better family outside side picks: %+v", p)
	}
}

func TestRecommendationEngineFilterKeepsWinner(t *testing.T) {
	eng := core.EngineAsset{Family: "mlx-lm", Backend: "metal", Name: "mlx"}
	s := newRegistryState("models", []core.EngineAsset{eng}, nil)
	s.browseModels("mlx-lm", "mlx")
	st := s.ensureModelCatalogUI()
	low := engineTestFamily("Featured", "Qwen", scoredVariant("featured", 4, 90))
	high := engineTestFamily("Measured", "Qwen", scoredVariant("winner", 4, 116))
	low.FeaturedRank = 100
	compat, _ := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{low, high}, st, "", "en")
	if idx := s.filteredRecommendation(compat, st); idx < 0 || compat[idx].ID != "Measured" {
		t.Fatalf("filter ignored comparable measurements, idx=%d, first=%s", idx, compat[0].ID)
	}
}

func TestRecommendationEngineBadgesTrackBudget(t *testing.T) {
	s := newRegistryState("engines", nil, nil)
	snap := inferyard.ModelCatalogSnapshot{Hardware: inferyard.ModelCatalogHardware{RAMTotalBytes: 32 << 30}, Families: []inferyard.ModelCatalogFamily{engineTestFamily("Only", "Qwen", scoredVariant("mlx", 8, 100))}}
	s.ensureModelCatalogUI().snapshots["local"] = snap
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":34359738368,"memory_available_bytes":17179869184}}`)
	if !s.recommendedEngineFamilies()["mlx-lm"] || s.recommendedEngineFamilies()["llama-cpp"] {
		t.Fatal("badge did not follow the available model")
	}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":34359738368,"memory_available_bytes":1073741824}}`)
	if s.recommendedEngineFamilies()["mlx-lm"] {
		t.Fatal("badge remained when no variant could launch")
	}
}

func TestRecommendationDoesNotShowShortSpeedAt64K(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	v := scoredVariant("fast", 4, 100)
	v.RecommendedContext = 65536
	v.ReferenceOnly = true
	fam := engineTestFamily("Long", "Qwen", v)
	tt := renderThemed(func(c *ui.Context) { s.renderCatalogSpotlightPrimary(c, fam, unifiedCatalogOpts{nodeKey: "local"}) }, 640, 550)
	requireNoTexts(t, tt, "35.0 tok/s")
	requireTexts(t, tt, l10n.TR("models.catalog.unmeasured"))
}

func TestRecommendationCurationAfterSwitchingEngines(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.browseModels("omlx", "")
	st := s.ensureModelCatalogUI()
	st.curationFilter = "verified"
	fam := engineTestFamily("Asset", "Qwen", scoredVariant("measured-mlx", 4, 113))
	if rows, _ := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, st, "", "en"); len(rows) != 0 {
		t.Fatal("the MLX score leaked into verified oMLX rows")
	}
	st.curationFilter = "pending"
	if rows, _ := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, st, "", "en"); len(rows) != 1 || rows[0].CurationTier != "pending" {
		t.Fatal("unmeasured oMLX variant disappeared")
	}
}

func TestRecommendationUsesScannedContextForSpeed(t *testing.T) {
	v := scoredVariant("mlx", 4, 100)
	v.Evidence.ContextSize = ptr(int64(8192))
	m := core.ModelAsset{Name: "weights", Available: true, Format: "directory", QuantFormat: "mlx", Path: "/weights", SourceURL: v.URL, ContextLength: ptr(int64(4096))}
	eng := core.EngineAsset{Name: "mlx", Family: "mlx-lm", Backend: "metal"}
	s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m})
	fam := engineTestFamily("Asset", "Qwen", v)
	p := s.catalogLaunchFor(fam, v)
	if !p.installed || !p.ready || p.opt.RecommendedContext != 4096 || p.variant.RecommendedContext != 4096 || !p.variant.ReferenceOnly || catalogSpeedAtContext(p.variant) {
		t.Fatalf("8K measurement used at scanned 4K context: context=%d, variant=%d, reference=%v, installed=%v, ready=%v", p.opt.RecommendedContext, p.variant.RecommendedContext, p.variant.ReferenceOnly, p.installed, p.ready)
	}
}

func TestRecommendationStarterLabelsReferenceSpeed(t *testing.T) {
	rec, ok := core.ParseStarterRecommendation(json.RawMessage(`{"starter_recommendation":{"definition":"starter-recommendation.v1","status":"recommended","engine":"llama-cpp","model_id":"m","benchmark":{"suite":"zh-core","reasoning_mode":"on","passed":74,"total":120,"speed_tps":8.01,"speed_metric":"decode_tps","reference_only":true}}}`))
	if !ok || rec.Benchmark == nil {
		t.Fatal("missing starter benchmark")
	}
	if key, rate := starterBenchmarkSpeedText(rec.Benchmark); key != "models.catalog.metric.reference_speed" || rate == "" {
		t.Fatalf("starter reference shown as %q %q", key, rate)
	}
}

func TestRecommendationSelectedGPUCannotBorrowFreeMemory(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","memory_total_bytes":34359738368,"gpu":{"devices":[{"vendor":"nvidia","memory_total_bytes":12884901888,"memory_free_bytes":0},{"vendor":"nvidia","memory_total_bytes":8589934592,"memory_free_bytes":8589934592}]}}}`)
	hw := catalog.ExtractHardwareProfile(s.device.Snapshot)
	v := engineTestCatalog().Families[0].BestVariant
	v.DownloadBytes = 4 << 30
	v.Fit.Backend, v.Fit.MemCapBytes = "cuda", hw.VRAMBytes
	v = v.WithHardwareBudget(hw)
	p := s.catalogLaunchFor(engineTestFamily("GPU", "Qwen", v), v)
	if p.canRecommend() || p.fit.MemCapBytes != 0 {
		t.Fatalf("borrowed second GPU's memory for a single-GPU recommendation: %+v", p.fit)
	}
}

func TestRecommendationHidesDisabledScores(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	v := scoredVariant("mlx", 4, 120)
	v.Evidence.ReasoningMode = "off"
	fam := engineTestFamily("Model", "Qwen", v)
	tt := renderThemed(func(c *ui.Context) { s.renderCatalogSpotlightPrimary(c, fam, unifiedCatalogOpts{nodeKey: "local"}) }, 680, 500)
	requireNoTexts(t, tt, "120/120", "35.0 tok/s")
	requireTexts(t, tt, l10n.TR("models.catalog.unmeasured"))
	st := defaultCatalogFilter()
	st.curationFilter = "verified"
	if rows, _ := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, st, "", "en"); len(rows) != 0 {
		t.Fatal("off-only combo remained verified")
	}
}
