package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type starterOption = core.StarterAlternative

func (s *viewState) starterRecommendation() core.StarterRecommendation {
	if rec, ok := core.ParseStarterRecommendation(s.device.Snapshot); ok {
		return rec
	}
	if s.service != nil {
		return s.service.RecommendedStarter()
	}
	return core.StaticFallbackStarterRecommendation()
}

func starterOptions(rec core.StarterRecommendation) []starterOption {
	var opts []starterOption
	if rec.Status != "blocked" && strings.TrimSpace(rec.Engine) != "" && strings.TrimSpace(rec.ModelID) != "" {
		opts = append(opts, starterOption{
			Engine: rec.Engine, Backend: rec.Backend, ModelID: rec.ModelID, ModelTitle: rec.ModelTitle,
			Family: rec.Family, Size: rec.Size, EngineCore: rec.EngineCore, ModelFormat: rec.ModelFormat,
			FitLevel: rec.FitLevel, Tier: rec.Tier, RecommendedContext: rec.RecommendedContext,
			EstimatedDownloadBytes: rec.EstimatedDownloadBytes, EstimatedRAMBytes: rec.EstimatedRAMBytes,
			Benchmark: rec.Benchmark, RecommendedArgs: append([]string(nil), rec.RecommendedArgs...),
		})
	}
	for _, alt := range rec.Alternatives {
		if strings.TrimSpace(alt.Engine) == "" || strings.TrimSpace(alt.ModelID) == "" {
			continue
		}
		alt.RecommendedArgs = append([]string(nil), alt.RecommendedArgs...)
		opts = append(opts, alt)
	}
	for i := range opts {
		opts[i].Tier = resolveStarterTier(i, opts[i])
	}
	return opts
}

func resolveStarterTier(index int, opt starterOption) string {
	switch tier := strings.TrimSpace(opt.Tier); tier {
	case "best", "balanced", "lightweight", "fallback":
		return tier
	}
	switch {
	case index == 0:
		return "best"
	case opt.Engine == "llama-cpp":
		return "fallback"
	case emptyText(opt.EngineCore) == "strata-poly":
		return "lightweight"
	default:
		return "balanced"
	}
}

func starterEngineLabel(engine string) string { return engineFamilyTitle(engine, engine) }

func starterContextShort(ctx int64) string {
	if ctx <= 0 {
		return "—"
	}
	if ctx%1024 == 0 {
		return fmt.Sprintf("%dK", ctx/1024)
	}
	return fmt.Sprintf("%d", ctx)
}

func starterOptionTitle(opt starterOption) string {
	return cmp.Or(strings.TrimSpace(opt.ModelTitle), opt.ModelID)
}

func starterGPUChipText(rec core.StarterRecommendation) string {
	if rec.GPU == nil || strings.TrimSpace(rec.GPU.Name) == "" {
		return ""
	}
	gpuText := strings.TrimSpace(rec.GPU.Name)
	for _, bytes := range []*int64{rec.GPU.VRAMBytes, rec.GPU.UnifiedMemoryBytes} {
		if bytes != nil && *bytes > 0 {
			return gpuText + " · " + formatDownloadBytes(*bytes)
		}
	}
	return gpuText
}

func validDeviceBytes(value any) (string, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return "", false
	}
	if _, err := n.Int64(); err != nil {
		return "", false
	}
	return deviceBytes(n), true
}

func (s *viewState) starterHardwareSummary(rec core.StarterRecommendation) string {
	var parts []string
	hasUnified := rec.GPU != nil && rec.GPU.UnifiedMemoryBytes != nil && *rec.GPU.UnifiedMemoryBytes > 0
	if gpuText := starterGPUChipText(rec); gpuText != "" {
		parts = append(parts, pick(hasUnified, l10n.TRf("downloads.starter.hw.unified_memory", "gpu", gpuText), gpuText))
	}
	if snapshot, err := parseDeviceSnapshot(s.device.Snapshot); err == nil && snapshot != nil {
		hw := snapshot.object("hardware")
		if !hasUnified {
			if mem, ok := validDeviceBytes(hw["memory_total_bytes"]); ok && mem != "" {
				parts = append(parts, l10n.TRf("downloads.starter.hw.memory", "size", mem))
			}
		}
		_, hasModelsDiskKey := hw["models_disk_free_bytes"]
		if rec.DiskFreeBytes == nil && !hasModelsDiskKey && hw.object("missing")["models_disk_free_bytes"] == nil {
			if disk, ok := validDeviceBytes(hw["disk_free_bytes"]); ok && disk != "" {
				parts = append(parts, l10n.TRf("downloads.starter.hw.disk_free", "size", disk))
			}
		}
	}
	if rec.DiskFreeBytes != nil && *rec.DiskFreeBytes > 0 {
		parts = append(parts, l10n.TRf("downloads.starter.hw.disk_free", "size", formatDownloadBytes(*rec.DiskFreeBytes)))
	}
	return joinParts(parts)
}

func (s *viewState) collapseStarterAndOpenOverview(navigate bool) {
	if navigate {
		s.navigateTo("overview", "")
	}
}
