package core

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
)

const StarterRecommendationDefinition = "starter-recommendation.v1"

type StarterBenchmark struct {
	ReasoningMode string  `json:"reasoning_mode,omitempty"`
	ReferenceOnly bool    `json:"reference_only,omitempty"`
	Suite         string  `json:"suite,omitempty"`
	Passed        int     `json:"passed,omitempty"`
	Total         int     `json:"total,omitempty"`
	PassRate      float64 `json:"pass_rate,omitempty"`
	SpeedTPS      float64 `json:"speed_tps,omitempty"`
	SpeedMetric   string  `json:"speed_metric,omitempty"`
	PeakMemBytes  *int64  `json:"peak_mem_bytes,omitempty"`
	HardwareLabel string  `json:"hardware_label,omitempty"`
}

type StarterAlternative struct {
	Engine                 string            `json:"engine"`
	Backend                string            `json:"backend"`
	ModelID                string            `json:"model_id"`
	ModelTitle             string            `json:"model_title"`
	Family                 *string           `json:"family,omitempty"`
	Size                   *string           `json:"size,omitempty"`
	EngineCore             *string           `json:"engine_core,omitempty"`
	ModelFormat            string            `json:"model_format"`
	FitLevel               string            `json:"fit_level"`
	Tier                   string            `json:"tier,omitempty"`
	RecommendedContext     int64             `json:"recommended_context"`
	EstimatedDownloadBytes int64             `json:"estimated_download_bytes"`
	EstimatedRAMBytes      int64             `json:"estimated_ram_bytes"`
	Benchmark              *StarterBenchmark `json:"benchmark,omitempty"`
	RecommendedArgs        []string          `json:"recommended_args,omitempty"`
}

type StarterRecommendationGPU struct {
	Name               string `json:"name"`
	Vendor             string `json:"vendor"`
	ArchFamily         string `json:"arch_family,omitempty"`
	VRAMBytes          *int64 `json:"vram_bytes,omitempty"`
	UnifiedMemoryBytes *int64 `json:"unified_memory_bytes,omitempty"`
	Driver             string `json:"driver_version,omitempty"`
	ComputeCap         string `json:"compute_capability,omitempty"`
}

type StarterRecommendation struct {
	Definition             string                    `json:"definition"`
	Status                 string                    `json:"status"`
	Engine                 string                    `json:"engine,omitempty"`
	Backend                string                    `json:"backend,omitempty"`
	ModelID                string                    `json:"model_id,omitempty"`
	ModelTitle             string                    `json:"model_title,omitempty"`
	Family                 *string                   `json:"family,omitempty"`
	Size                   *string                   `json:"size,omitempty"`
	EngineCore             *string                   `json:"engine_core,omitempty"`
	ModelFormat            string                    `json:"model_format,omitempty"`
	FitLevel               string                    `json:"fit_level,omitempty"`
	Tier                   string                    `json:"tier,omitempty"`
	RecommendedContext     int64                     `json:"recommended_context,omitempty"`
	EstimatedDownloadBytes int64                     `json:"estimated_download_bytes,omitempty"`
	EstimatedRAMBytes      int64                     `json:"estimated_ram_bytes,omitempty"`
	Benchmark              *StarterBenchmark         `json:"benchmark,omitempty"`
	RecommendedArgs        []string                  `json:"recommended_args,omitempty"`
	DiskFreeBytes          *int64                    `json:"disk_free_bytes,omitempty"`
	Reason                 string                    `json:"reason,omitempty"`
	GPU                    *StarterRecommendationGPU `json:"gpu,omitempty"`
	Notes                  []string                  `json:"notes,omitempty"`
	Alternatives           []StarterAlternative      `json:"alternatives,omitempty"`
	PolystrataModels       []StarterAlternative      `json:"polystrata_models,omitempty"`
	FromSnapshot           bool                      `json:"from_snapshot"`
}

func validStarterRecommendation(rec StarterRecommendation) bool {
	if rec.Definition != StarterRecommendationDefinition {
		return false
	}
	if rec.Status == "blocked" {
		return true
	}
	return rec.Status == "recommended" && strings.TrimSpace(rec.Engine) != "" && strings.TrimSpace(rec.ModelID) != ""
}

func (b *StarterBenchmark) thinkingOnly() *StarterBenchmark {
	if b == nil || b.ReasoningMode != ReasoningModeOn {
		return nil
	}
	return b
}

const (
	starterRecCacheLimit    = 32
	starterRecCacheMaxBytes = 512 << 10
)

type starterRecCacheEntry struct {
	rec StarterRecommendation
	ok  bool
}

var (
	starterRecCacheMu    sync.RWMutex
	starterRecCache      = map[string]starterRecCacheEntry{}
	starterRecCacheOrder []string
)

func cloneStarterBenchmark(b *StarterBenchmark) *StarterBenchmark {
	if b == nil {
		return nil
	}
	cp := *b
	cp.PeakMemBytes = cloneValPtr(b.PeakMemBytes)
	return &cp
}

func cloneStarterAlternatives(items []StarterAlternative) []StarterAlternative {
	if items == nil {
		return nil
	}
	out := make([]StarterAlternative, len(items))
	for i, item := range items {
		item.Family = cloneValPtr(item.Family)
		item.Size = cloneValPtr(item.Size)
		item.EngineCore = cloneValPtr(item.EngineCore)
		item.Benchmark = cloneStarterBenchmark(item.Benchmark)
		item.RecommendedArgs = append([]string(nil), item.RecommendedArgs...)
		out[i] = item
	}
	return out
}

func cloneStarterRecommendation(rec StarterRecommendation) StarterRecommendation {
	rec.Family = cloneValPtr(rec.Family)
	rec.Size = cloneValPtr(rec.Size)
	rec.EngineCore = cloneValPtr(rec.EngineCore)
	rec.Benchmark = cloneStarterBenchmark(rec.Benchmark)
	rec.RecommendedArgs = append([]string(nil), rec.RecommendedArgs...)
	rec.DiskFreeBytes = cloneValPtr(rec.DiskFreeBytes)
	if rec.GPU != nil {
		g := *rec.GPU
		g.VRAMBytes = cloneValPtr(g.VRAMBytes)
		g.UnifiedMemoryBytes = cloneValPtr(g.UnifiedMemoryBytes)
		rec.GPU = &g
	}
	rec.Notes = append([]string(nil), rec.Notes...)
	rec.Alternatives = cloneStarterAlternatives(rec.Alternatives)
	rec.PolystrataModels = cloneStarterAlternatives(rec.PolystrataModels)
	return rec
}

func parseStarterRecommendationUncached(trimmed []byte) (StarterRecommendation, bool) {
	var wrapper struct {
		StarterRecommendation json.RawMessage `json:"starter_recommendation"`
	}
	if json.Unmarshal(trimmed, &wrapper) != nil {
		return StarterRecommendation{}, false
	}
	rawRec := bytes.TrimSpace(wrapper.StarterRecommendation)
	if len(rawRec) == 0 || bytes.Equal(rawRec, []byte("null")) || rawRec[0] != '{' {
		return StarterRecommendation{}, false
	}
	var rec StarterRecommendation
	if json.Unmarshal(rawRec, &rec) != nil || !validStarterRecommendation(rec) {
		return StarterRecommendation{}, false
	}
	rec.Benchmark = rec.Benchmark.thinkingOnly()
	for _, opts := range [][]StarterAlternative{rec.Alternatives, rec.PolystrataModels} {
		for i := range opts {
			opts[i].Benchmark = opts[i].Benchmark.thinkingOnly()
		}
	}
	rec.FromSnapshot = true
	return rec, true
}

func ParseStarterRecommendation(snapshot json.RawMessage) (StarterRecommendation, bool) {
	trimmed := bytes.TrimSpace(snapshot)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return StarterRecommendation{}, false
	}
	if len(trimmed) > starterRecCacheMaxBytes {
		return parseStarterRecommendationUncached(trimmed)
	}
	key := string(trimmed)
	starterRecCacheMu.RLock()
	if entry, found := starterRecCache[key]; found {
		starterRecCacheMu.RUnlock()
		if !entry.ok {
			return StarterRecommendation{}, false
		}
		return cloneStarterRecommendation(entry.rec), true
	}
	starterRecCacheMu.RUnlock()

	rec, ok := parseStarterRecommendationUncached(trimmed)
	starterRecCacheMu.Lock()
	if _, exists := starterRecCache[key]; !exists {
		if len(starterRecCacheOrder) >= starterRecCacheLimit {
			delete(starterRecCache, starterRecCacheOrder[0])
			starterRecCacheOrder = starterRecCacheOrder[1:]
		}
		starterRecCache[key] = starterRecCacheEntry{rec: cloneStarterRecommendation(rec), ok: ok}
		starterRecCacheOrder = append(starterRecCacheOrder, key)
	}
	starterRecCacheMu.Unlock()
	if !ok {
		return StarterRecommendation{}, false
	}
	return rec, true
}

func StaticFallbackStarterRecommendation() StarterRecommendation {
	primaryTitle, primaryBytes := "Qwen3-0.6B-Q8_0 (GGUF)", int64(639446688)
	if entry, ok := CatalogEntryByID("model-qwen3-0.6b-q8"); ok {
		primaryTitle, primaryBytes = entry.Title, entry.Bytes
	}
	alternatives := []StarterAlternative{}
	for _, spec := range []struct {
		id, tier string
		ctx, ram int64
	}{
		{"model-qwen3-4b-q4km", "balanced", 8192, 6442450944},
		{"model-smollm2-135m", "lightweight", 4096, 1073741824},
	} {
		if entry, ok := CatalogEntryByID(spec.id); ok {
			alternatives = append(alternatives, StarterAlternative{
				Engine: "llama-cpp", Backend: "cpu", ModelID: entry.ID, ModelTitle: entry.Title, ModelFormat: "gguf",
				FitLevel: "fits", Tier: spec.tier, RecommendedContext: spec.ctx, EstimatedDownloadBytes: entry.Bytes, EstimatedRAMBytes: spec.ram,
			})
		}
	}
	return StarterRecommendation{
		Definition: StarterRecommendationDefinition, Status: "fallback_static", Engine: "llama-cpp", Backend: "cpu",
		ModelID: "model-qwen3-0.6b-q8", ModelTitle: primaryTitle, ModelFormat: "gguf", FitLevel: "fits", Tier: "best",
		RecommendedContext: 8192, EstimatedDownloadBytes: primaryBytes, EstimatedRAMBytes: 2147483648,
		Reason:       "device_snapshot_unavailable",
		Alternatives: alternatives,
	}
}

func (s *Service) RecommendedStarter() StarterRecommendation {
	if rec, ok := ParseStarterRecommendation(s.Device().Snapshot); ok {
		return rec
	}
	return StaticFallbackStarterRecommendation()
}
