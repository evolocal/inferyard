package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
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

func starterTierLabel(tier string) string {
	if label := deviceLabel("tier_" + tier); label != "tier_"+tier {
		return label
	}
	return l10n.TR("downloads.starter.tier_fallback")
}

func starterTierState(tier string) stateKind {
	switch tier {
	case "best":
		return stateActive
	case "balanced":
		return stateInfo
	default:
		return stateNeutral
	}
}

func polystrataModelRequestForOption(opt starterOption, modelSource string) core.PolystrataModelRequest {
	req := core.PolystrataModelRequest{
		CatalogID: opt.ModelID, Title: starterOptionTitle(opt), Family: emptyText(opt.Family),
		Model: emptyText(opt.Size), ModelSource: modelSource, TotalBytes: opt.EstimatedDownloadBytes,
	}
	if opt.RecommendedContext > 0 && opt.RecommendedContext <= 524288 {
		req.Context = int(opt.RecommendedContext)
	}
	if slices.Contains([]string{"auto", "cuda", "hip", "metal"}, opt.Backend) {
		req.Backend = opt.Backend
	}
	return req
}

func starterEngineLabel(engine string) string { return engineFamilyTitle(engine, engine) }

func starterEngineDisplayLabel(engine, backend string) string {
	if engine == "vllm" && backend == "metal" {
		return "vllm-metal"
	}
	return starterEngineLabel(engine)
}

func starterContextShort(ctx int64) string {
	if ctx <= 0 {
		return "—"
	}
	if ctx%1024 == 0 {
		return fmt.Sprintf("%dK", ctx/1024)
	}
	return fmt.Sprintf("%d", ctx)
}

func starterBenchmarkScoreText(b *core.StarterBenchmark) string {
	if b == nil || b.Total <= 0 {
		return ""
	}
	if b.PassRate > 0 {
		return fmt.Sprintf("%d/%d (%.1f%%)", b.Passed, b.Total, b.PassRate*100)
	}
	return fmt.Sprintf("%d/%d", b.Passed, b.Total)
}

func starterBenchmarkSpeedText(b *core.StarterBenchmark) (labelKey, value string) {
	if b == nil || b.SpeedTPS <= 0 {
		return "", ""
	}
	key := pick(b.SpeedMetric == "decode_tps", "common.metric.decode_speed", "common.metric.output_throughput")
	if b.ReferenceOnly {
		key = "models.catalog.metric.reference_speed"
	}
	return key, fmt.Sprintf("%.1f tok/s", b.SpeedTPS)
}

func starterFitState(fitLevel string) stateKind {
	switch fitLevel {
	case "fits":
		return stateSuccess
	case "tight":
		return stateWarning
	default:
		return stateNeutral
	}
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

func starterCardNotes(notes []string, excludeXcodeCLT bool) []string {
	if len(notes) == 0 {
		return nil
	}
	filtered := make([]string, 0, len(notes))
	for _, note := range notes {
		if !excludeXcodeCLT || strings.TrimSpace(note) != "xcode_clt_missing" {
			filtered = append(filtered, note)
		}
	}
	return localizedDeviceNotes(filtered)
}

func (s *viewState) hasUnresolvedDownloadTask() bool {
	for i, task := range s.downloads {
		if (task.State == "failed" || task.State == "cancelled") && !s.downloadResolved(task, i) {
			return true
		}
	}
	return false
}

func (s *viewState) hasStarterContent(rec core.StarterRecommendation) bool {
	return (s.device.Refreshing && !rec.FromSnapshot) || len(starterOptions(rec)) > 0 || rec.Status == "blocked"
}

func (s *viewState) starterDefaultCollapsed() bool {
	assets := s.availableTaskAssets()
	return assets.engine || assets.model || s.downloadActive("engine") || s.downloadActive("model") ||
		s.downloadActive("polystrata") || s.downloadActive(core.ManagedStrataInstallMode) ||
		s.downloadActive("polystrata_model") || s.hasUnresolvedDownloadTask()
}

func (s *viewState) setStarterPanelExpanded(expanded bool) {
	st := s.ensureDownloadsUI()
	st.starterExpandedOverride = &expanded
}

func (s *viewState) openDownloadsWithStarterExpanded() {
	s.setStarterPanelExpanded(true)
	s.navigateTo("overview", "")
}

func (s *viewState) collapseStarterAndOpenOverview(navigate bool) {
	if navigate {
		s.setStarterPanelExpanded(false)
		s.navigateTo("overview", "")
	}
}

func (s *viewState) startStarterDirectOption(st *downloadsUIState, opt starterOption, navigateToDownloads bool) {
	engineInstalled, modelInstalled := s.isStarterEngineInstalled(opt), s.isStarterModelInstalled(opt)
	if engineInstalled && modelInstalled {
		return
	}
	hostPlatform := s.downloadsHostPlatform()
	engineURL := starterDirectEngineURL(s.starterRecommendation(), hostPlatform, opt)
	modelURL := starterModelURLForOption(opt, st.modelSource)
	switch {
	case engineInstalled && modelURL != "":
		s.collapseStarterAndOpenOverview(navigateToDownloads)
		s.acquireModelSource(modelURL, "")
	case modelInstalled && engineURL != "":
		s.collapseStarterAndOpenOverview(navigateToDownloads)
		s.acquireEngine(engineURL, "")
	case !engineInstalled && !modelInstalled && engineURL != "" && modelURL != "":
		s.collapseStarterAndOpenOverview(navigateToDownloads)
		s.acquireStarterBundle(engineURL, modelURL)
	default:
		if navigateToDownloads {
			s.navigateTo("engines", "")
		}
		famID, relID, buildID := starterDirectDrawerTarget(s.engineCatalogRegistry(), hostPlatform, opt)
		st.openEngineDrawer(famID, relID, hostPlatform, buildID)
	}
}

func (s *viewState) startStarterOption(opt starterOption, navigateToDownloads bool) {
	st := s.ensureDownloadsUI()
	switch opt.Engine {
	case "polystrata":
		s.collapseStarterAndOpenOverview(navigateToDownloads)
		s.acquirePolystrataModel(polystrataModelRequestForOption(opt, st.polystrataModelSource))
	case "mlx-lm", "omlx", "vllm":
		s.startStarterManagedVenvOption(opt, navigateToDownloads)
	default:
		s.startStarterDirectOption(st, opt, navigateToDownloads)
	}
}

func (s *viewState) renderStarterRecommendationPanel(c *ui.Context, contextMode string) {
	st, rec := s.ensureDownloadsUI(), s.starterRecommendation()
	onCanvas := contextMode == "overview" || contextMode == "library"
	if s.device.Refreshing && !rec.FromSnapshot {
		renderStarterDetectingPanel(c, onCanvas)
		return
	}
	opts := starterOptions(rec)
	if len(opts) == 0 && rec.Status != "blocked" {
		return
	}
	if st.starterChoice < 0 || st.starterChoice >= len(opts) {
		st.starterChoice = 0
	}
	meta := starterPanelMeta{
		contextMode:  contextMode,
		hwSummary:    s.starterHardwareSummary(rec),
		onCanvas:     onCanvas,
		showCollapse: contextMode == "downloads" && s.starterDefaultCollapsed(),
		openHwPopover: func() {
			if contextMode == "overview" {
				s.openOverviewHardwareDetails()
				return
			}
			s.closeSidebarPopoversExcept(&s.libraryHwExpanded)
			s.libraryHwExpanded = true
		},
	}
	if rec.Status == "blocked" && len(opts) == 0 {
		s.renderStarterBlockedPanel(c, rec, meta)
		return
	}
	s.renderStarterOptionsPanel(c, st, rec, opts, meta)
}
