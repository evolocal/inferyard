package core

import (
	"bytes"
	"encoding/json"
	"strings"

	"inferyard/internal/catalog"
)

func ParseStarterRecommendation(snapshot json.RawMessage) (StarterRecommendation, bool) {
	var w struct {
		StarterRecommendation json.RawMessage `json:"starter_recommendation"`
	}
	var rec StarterRecommendation
	if s := bytes.TrimSpace(snapshot); len(s) == 0 || s[0] != '{' || json.Unmarshal(s, &w) != nil {
		return rec, false
	}
	if raw := bytes.TrimSpace(w.StarterRecommendation); len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &rec) != nil || rec.Definition != StarterRecommendationDefinition {
		return StarterRecommendation{}, false
	}
	if rec.Status != "blocked" {
		if rec.Status != "recommended" || len(rec.Frontier) == 0 {
			return StarterRecommendation{}, false
		}
		for _, item := range rec.Frontier {
			if strings.TrimSpace(item.Engine) == "" || strings.TrimSpace(item.ModelID) == "" {
				return StarterRecommendation{}, false
			}
		}
	}
	keep := func(b *StarterBenchmark) *StarterBenchmark {
		if b == nil || b.Total <= 0 {
			return nil
		}
		if b.ReasoningMode == ReasoningModeOn || (b.ReferenceOnly && b.SpeedMetric == "estimated_tps" && b.ReasoningMode == "") {
			return b
		}
		return nil
	}
	rec.FromSnapshot = true
	for _, list := range [][]StarterAlternative{rec.Frontier, rec.PolystrataModels} {
		for i := range list {
			list[i].Benchmark = keep(list[i].Benchmark)
		}
	}
	return rec, true
}

func StaticFallbackStarterRecommendation() StarterRecommendation {
	primaryTitle, primaryBytes := "Qwen3-0.6B-Q8_0 (GGUF)", int64(639446688)
	if e, ok := CatalogEntryByID("model-qwen3-0.6b-q8"); ok {
		primaryTitle, primaryBytes = e.Title, e.Bytes
	}
	items := []StarterAlternative{{
		Engine:                 "llama-cpp",
		Backend:                "cpu",
		ModelID:                "model-qwen3-0.6b-q8",
		ModelTitle:             primaryTitle,
		ModelFormat:            "gguf",
		FitLevel:               "fits",
		RecommendedContext:     8192,
		EstimatedDownloadBytes: primaryBytes,
		EstimatedRAMBytes:      2147483648,
	}}
	for _, sp := range []struct {
		id       string
		ctx, ram int64
	}{
		{"model-qwen3-4b-q4km", 8192, 6442450944},
		{"model-smollm2-135m", 4096, 1073741824},
	} {
		if e, ok := CatalogEntryByID(sp.id); ok {
			items = append(items, StarterAlternative{
				Engine:                 "llama-cpp",
				Backend:                "cpu",
				ModelID:                e.ID,
				ModelTitle:             e.Title,
				ModelFormat:            "gguf",
				FitLevel:               "fits",
				RecommendedContext:     sp.ctx,
				EstimatedDownloadBytes: e.Bytes,
				EstimatedRAMBytes:      sp.ram,
			})
		}
	}
	return StarterRecommendation{
		Definition:     StarterRecommendationDefinition,
		Status:         "fallback_static",
		QualityFloor:   catalog.DefaultQualityFloor,
		Frontier:       []StarterAlternative{},
		FallbackModels: items,
		Reason:         "device_snapshot_unavailable",
	}
}

func (s *Service) RecommendedStarter() StarterRecommendation {
	rec, ok := ParseStarterRecommendation(s.Device().Snapshot)
	return pick(ok, rec, StaticFallbackStarterRecommendation())
}
