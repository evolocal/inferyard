package pages

import (
	"bytes"
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const uiBytesPerGiB = 1024.0 * 1024.0 * 1024.0

type uiHardwareMemoryInfo = catalog.MemoryPool

type uiHardwareMemoryCache struct {
	valid      bool
	rawCopy    []byte
	host       uiHardwareMemoryInfo
	discrete   uiHardwareMemoryInfo
	parseCount int
}

func roundUIMemoryGB(v float64) float64 {
	return pick(v <= 0, 0.0, math.Round(v*100)/100)
}

func isUICPUOnlyGPULayers(gpuLayers *int) bool { return gpuLayers != nil && *gpuLayers == 0 }

func uiServiceUsesMemoryPool(hw uiHardwareMemoryInfo, svcGPULayers *int) bool {
	return hw.Unified || isUICPUOnlyGPULayers(svcGPULayers) == hw.UsingHostPool
}

func parseUIMemoryTimestamp(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, trimmed); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func uiDevicePoolCapturedAt(dev core.DeviceResponse, hw uiHardwareMemoryInfo) *string {
	if hw.UsingHostPool && dev.HostMemoryCapturedAt != nil {
		return dev.HostMemoryCapturedAt
	}
	return dev.CapturedAt
}

func uiServiceReflectedInSnapshot(startedAt string, capturedAt *string) bool {
	if capturedAt == nil {
		return false
	}
	capTime, okCap := parseUIMemoryTimestamp(*capturedAt)
	startTime, okStart := parseUIMemoryTimestamp(startedAt)
	return okCap && okStart && !startTime.After(capTime)
}

func parseUIHardwareMemory(raw []byte) (uiHardwareMemoryInfo, uiHardwareMemoryInfo) {
	return catalog.LaunchMemoryPools(raw)
}

func (s *viewState) localHardwareMemoryBudget(forceHostMemory bool) uiHardwareMemoryInfo {
	snap := s.activeDevice().Snapshot
	if !s.hwMemoryCache.valid || !bytes.Equal(s.hwMemoryCache.rawCopy, snap) {
		hostInfo, discreteInfo := parseUIHardwareMemory(snap)
		s.hwMemoryCache = uiHardwareMemoryCache{
			valid: true, rawCopy: append(s.hwMemoryCache.rawCopy[:0], snap...), host: hostInfo, discrete: discreteInfo,
			parseCount: s.hwMemoryCache.parseCount + 1,
		}
	}
	return pick(forceHostMemory, s.hwMemoryCache.host, s.hwMemoryCache.discrete)
}

func uiEffectiveAvailableMemoryGB(hw uiHardwareMemoryInfo, reflectedUsedGB, excludedReflectedGB float64) float64 {
	if !hw.Known {
		return 0
	}
	avail := hw.CapGB
	if hw.HasSnapshotFree {
		avail = min(avail, hw.SnapshotFreeGB+reflectedUsedGB+excludedReflectedGB)
	}
	return roundUIMemoryGB(avail)
}

func (s *viewState) activeLocalServicesMemoryForPool(hw uiHardwareMemoryInfo, excludeServiceID string) (usedGB, reflectedUsedGB, excludedReflectedGB float64) {
	for _, st := range s.activeManagedServices() {
		if (st.State != "starting" && st.State != "running") || (hw.Known && !uiServiceUsesMemoryPool(hw, st.GPULayers)) {
			continue
		}
		var usage float64
		if st.EstimatedMemoryGB > 0 {
			usage = st.EstimatedMemoryGB
		} else if st.RuntimeMemoryGB != nil && *st.RuntimeMemoryGB > 0 {
			usage = *st.RuntimeMemoryGB
		} else if m, ok := s.findModelAsset(cmp.Or(strings.TrimSpace(st.ModelName), displayName(st.Model))); ok {
			if memBytes := m.EffectiveMemoryBytes(); memBytes != nil && *memBytes > 0 {
				_, _, usage, _ = catalog.EstimateModelMemoryWithArch(*memBytes, st.ContextSize, 1.0, m.KVArch())
			}
		}
		if usage <= 0 {
			continue
		}
		reflected := st.State == "running" && uiServiceReflectedInSnapshot(st.StartedAt, uiDevicePoolCapturedAt(s.activeDevice(), hw))
		if excludeServiceID != "" && (st.ServiceID == excludeServiceID || serviceKey(st) == excludeServiceID) {
			if reflected {
				excludedReflectedGB += usage
			}
			continue
		}
		usedGB += usage
		if reflected {
			reflectedUsedGB += usage
		}
	}
	return roundUIMemoryGB(usedGB), roundUIMemoryGB(reflectedUsedGB), roundUIMemoryGB(excludedReflectedGB)
}

func (s *viewState) estimateLocalMemoryBudgetWithFactor(model, engine string, contextSize int64, gpuLayers *int, kvFactor float64) (core.ServiceMemoryBudget, float64, float64) {
	m, _ := s.findModelAsset(model)
	return s.modelMemoryBudgetWithArch(m.EffectiveMemoryBytes(), m.KVArch(), model, engine, contextSize, gpuLayers, kvFactor)
}

func (s *viewState) modelMemoryBudget(memBytes *int64, model, engine string, contextSize int64, gpuLayers *int, kvFactor float64) (core.ServiceMemoryBudget, float64, float64) {
	var arch catalog.ModelKVArch
	if m, ok := s.findModelAsset(model); ok {
		arch = m.KVArch()
	}
	return s.modelMemoryBudgetWithArch(memBytes, arch, model, engine, contextSize, gpuLayers, kvFactor)
}

func (s *viewState) modelMemoryBudgetWithArch(memBytes *int64, arch catalog.ModelKVArch, model, engine string, contextSize int64, gpuLayers *int, kvFactor float64) (core.ServiceMemoryBudget, float64, float64) {
	forceHost := isUICPUOnlyGPULayers(gpuLayers)
	hw := s.localHardwareMemoryBudget(forceHost)
	excludeID := pick(strings.TrimSpace(model) != "" && strings.TrimSpace(engine) != "", core.ServiceIDFor(model, engine), "")
	used, reflectedUsed, excludedReflected := s.activeLocalServicesMemoryForPool(hw, excludeID)
	var totalGB, availGB float64
	var hwKnown bool
	if hw.Known {
		totalGB, availGB, hwKnown = hw.TotalGB, uiEffectiveAvailableMemoryGB(hw, reflectedUsed, excludedReflected), true
	} else if !s.remoteView() && !forceHost && s.memorySummary.Known {
		totalGB, availGB, hwKnown = s.memorySummary.TotalGB, s.memorySummary.AvailableGB, true
	}
	var weightsGB, kvGB, est float64
	var estKnown bool
	if memBytes != nil && *memBytes > 0 {
		weightsGB, kvGB, est, estKnown = catalog.EstimateModelMemoryWithArch(*memBytes, contextSize, kvFactor, arch)
	}
	remaining := roundUIMemoryGB(max(0.0, availGB-used))
	known := hwKnown && estKnown
	return core.ServiceMemoryBudget{
		TotalGB: totalGB, AvailableGB: availGB, UsedGB: used, EstimatedGB: est,
		RemainingGB: remaining, Enough: !known || est <= remaining+1e-6, Known: known,
	}, weightsGB, kvGB
}

func (s *viewState) estimateLocalMemoryBudget(model, engine string, contextSize int64, gpuLayers *int) core.ServiceMemoryBudget {
	b, _, _ := s.estimateLocalMemoryBudgetWithFactor(model, engine, contextSize, gpuLayers, 1.0)
	return b
}

func (s *viewState) checkMemoryBudget(model, engine string, contextSize int64, gpuLayers *int) core.ServiceMemoryBudget {
	return s.estimateLocalMemoryBudget(model, engine, contextSize, gpuLayers)
}

func (s *viewState) currentMemorySummary() core.ServiceMemoryBudget {
	if !s.remoteView() && s.memorySummary.Known {
		return s.memorySummary
	}
	return s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
}

func (s *viewState) memorySummaryForPool(hw uiHardwareMemoryInfo) core.ServiceMemoryBudget {
	used, reflectedUsed, _ := s.activeLocalServicesMemoryForPool(hw, "")
	if !hw.Known {
		return core.ServiceMemoryBudget{UsedGB: used, Enough: true, Known: false}
	}
	availGB := uiEffectiveAvailableMemoryGB(hw, reflectedUsed, 0)
	remaining := roundUIMemoryGB(max(0.0, availGB-used))
	return core.ServiceMemoryBudget{
		TotalGB: hw.TotalGB, AvailableGB: availGB, UsedGB: used,
		RemainingGB: remaining, Enough: remaining > 0, Known: true,
	}
}

type serviceMemoryBarOptions struct {
	WeightsGB        float64
	KVGB             float64
	HasLowMemoryTier bool
	CanLowerContext  bool
	OnRefresh        func()
}

func engineSupportsLowMemoryTier(family string) bool {
	fam := strings.ToLower(strings.TrimSpace(family))
	return fam == "llama-cpp" || fam == "vllm"
}

func engineSupportsContextTuning(family string) bool {
	return !strings.EqualFold(strings.TrimSpace(family), "mlx-lm")
}

func (s *viewState) refreshDrawerMemorySnapshotSync() {
	if s.remoteView() || s.service == nil {
		return
	}
	if s.service.RefreshHostMemorySnapshot() {
		s.device = s.service.Device()
		s.memorySummary = s.service.CurrentServiceMemorySummary()
	}
}

func (s *viewState) refreshDrawerMemorySnapshot() {
	if s.remoteView() || s.service == nil {
		return
	}
	if s.win == nil && s.updateWindow == nil {
		s.refreshDrawerMemorySnapshotSync()
		return
	}
	svc := s.service
	go func() {
		if !svc.RefreshHostMemorySnapshot() {
			return
		}
		dev := svc.Device()
		summary := svc.CurrentServiceMemorySummary()
		s.updateView(func() {
			if !s.remoteView() {
				s.device = dev
				s.memorySummary = summary
			}
		})
	}()
}

func (s *viewState) drawerMemoryRefreshAction() func() {
	if s.remoteView() || s.service == nil {
		return nil
	}
	return s.refreshDrawerMemorySnapshot
}

func insufficientMemoryNoticeText(budget core.ServiceMemoryBudget, opts serviceMemoryBarOptions) string {
	rem := fmt.Sprintf("%.1f", budget.RemainingGB)
	est := fmt.Sprintf("%.1f", budget.EstimatedGB)
	if opts.HasLowMemoryTier {
		return trf("services.params.memory.insufficient", "remaining", rem, "est", est)
	}
	hasRunning := budget.UsedGB > 0
	switch {
	case hasRunning && opts.CanLowerContext:
		return trf("services.params.memory.insufficient_ctx_stop", "remaining", rem, "est", est)
	case hasRunning:
		return trf("services.params.memory.insufficient_stop", "remaining", rem, "est", est)
	case opts.CanLowerContext:
		return trf("services.params.memory.insufficient_ctx", "remaining", rem, "est", est)
	default:
		return trf("services.params.memory.insufficient_free_ram", "remaining", rem, "est", est)
	}
}

func (s *viewState) serviceMemoryBudgetBar(budget core.ServiceMemoryBudget) {
	s.serviceMemoryBudgetBarWithOptions(budget, serviceMemoryBarOptions{
		CanLowerContext: true,
		OnRefresh:       s.drawerMemoryRefreshAction(),
	})
}

func (s *viewState) serviceMemoryBreakdownBar(budget core.ServiceMemoryBudget, weightsGB, kvGB float64) {
	s.serviceMemoryBudgetBarWithOptions(budget, serviceMemoryBarOptions{
		WeightsGB:        weightsGB,
		KVGB:             kvGB,
		HasLowMemoryTier: true,
		CanLowerContext:  true,
		OnRefresh:        s.drawerMemoryRefreshAction(),
	})
}

func (s *viewState) serviceMemoryBudgetBarWithOptions(budget core.ServiceMemoryBudget, opts serviceMemoryBarOptions) {
	c := ui.Current()
	weightsGB, kvGB := opts.WeightsGB, opts.KVGB
	t := design.TokensOf()
	collapseReveal("service-memory-budget-reveal", budget.Known && budget.AvailableGB > 0, t.Space.Rel.Atomic, func() {
		ratio := max(0.0, min(1.0, (budget.UsedGB+budget.EstimatedGB)/budget.AvailableGB))
		kvColor, statusKind := t.Color.Success.Solid, design.StateSuccess
		statusLabel := trf("services.params.memory.headroom", "free", fmt.Sprintf("%.1f", max(0.0, budget.RemainingGB-budget.EstimatedGB)))
		if !budget.Enough {
			kvColor, statusKind, statusLabel = t.Color.Danger.Solid, design.StateDanger, tr("services.params.memory.over_budget")
		} else if ratio >= 0.85 {
			kvColor, statusKind, statusLabel = t.Color.Warning.Solid, design.StateWarning, tr("services.params.memory.tight")
		}
		badgeFont := c.Theme().Rem(.86)
		statusMinW := min(float32(160), max(
			tabularSampleWidth(trf("services.params.memory.headroom", "free", "999.9"), badgeFont, 400),
			max(
				tabularSampleWidth(tr("services.params.memory.tight"), badgeFont, 400),
				tabularSampleWidth(tr("services.params.memory.over_budget"), badgeFont, 400),
			),
		)+t.Space.Rel.Tight*2+2)
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Atomic, func() {
				ui.Text(tr("services.params.memory.title")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				if opts.OnRefresh != nil {
					cardGhostIconButton(remixicon.RefreshCw, tr("services.params.memory.refresh")).
						Style(style.NoShrink(true)).OnClick(func() {
						opts.OnRefresh()
						s.notify()
					})
				}
				badge(statusLabel, statusKind, badgeOptions{Size: design.SizeSM}).Style(style.MinWidth(statusMinW))
			})
			ui.Row().Style(style.Width(style.Fill), style.Height(6), style.Radius(t.Radius.Full), style.Overflow(style.Clip), style.Background(t.Color.BorderSubtle)).Children(func() {
				usedPct := min(100.0, (budget.UsedGB/budget.AvailableGB)*100)
				if budget.UsedGB > 0 {
					ui.Box().Style(style.Width(style.Percent(float32(usedPct))), style.Height(6), style.Background(t.Color.FgTertiary.Alpha(0.45)))
				}
				if weightsGB > 0 || kvGB > 0 {
					wPct := min(100-usedPct, (weightsGB/budget.AvailableGB)*100)
					kvPct := min(100-usedPct-wPct, (kvGB/budget.AvailableGB)*100)
					if wPct > 0 {
						ui.Box().Style(style.Width(style.Percent(float32(wPct))), style.Height(6), style.Background(t.Color.Accent))
					}
					if kvPct > 0 {
						ui.Box().Style(style.Width(style.Percent(float32(kvPct))), style.Height(6), style.Background(kvColor))
					}
				} else if ratio > 0 {
					ui.Box().Style(style.Width(style.Percent(float32(ratio*100))), style.Height(6), style.Radius(t.Radius.Full), style.Background(kvColor))
				}
			})
			summaryText := trf("services.params.memory.summary",
				"used", fmt.Sprintf("%.1f", budget.UsedGB), "est", fmt.Sprintf("%.1f", budget.EstimatedGB),
				"remaining", fmt.Sprintf("%.1f", budget.RemainingGB), "available", fmt.Sprintf("%.1f", budget.AvailableGB))
			if weightsGB > 0 || kvGB > 0 {
				summaryText = trf("services.params.memory.breakdown",
					"weights", fmt.Sprintf("%.1f", weightsGB), "kv", fmt.Sprintf("%.1f", kvGB),
					"est", fmt.Sprintf("%.1f", budget.EstimatedGB), "remaining", fmt.Sprintf("%.1f", budget.RemainingGB))
			}
			ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight()*2)).Children(func() {
				captionNum(summaryText)
			})
		}).Key("service-memory-budget-card").Style(sizeHeightTransition())
		compactNoticeReveal("service-memory-over-budget", !budget.Enough, t.Space.Rel.Atomic, design.StateDanger, insufficientMemoryNoticeText(budget, opts))
	})
}

type serviceMetricTileSpec struct {
	Radius  float32
	Label   string
	Value   string
	Sub     string
	Tabular bool
	Icon    func()
}

func serviceMetricTile(radius float32, label, value, sub string, tabular bool) {
	serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: radius, Label: label, Value: value, Sub: sub, Tabular: tabular})
}

func serviceMetricTileWithIcon(spec serviceMetricTileSpec) {
	radius, label, value, sub, tabular, icon := spec.Radius, spec.Label, spec.Value, spec.Sub, spec.Tabular, spec.Icon
	t := design.TokensOf()
	cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Atomic))).Style(style.Radius(radius)).Children(func() {
		lblEl := ui.Text(label).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(lblEl, label, label, t.Type.ShellLabel, false)
		renderVal := func() {
			v := truncTextMiddle(value, t.Type.Section, 600, t.Color.FgPrimary, tabular)
			if icon != nil {
				v.Style(style.Grow(1))
			}
		}
		if icon != nil {
			hRow(t.Space.Rel.Atomic, func() {
				ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(icon)
				renderVal()
			}).Style(style.MinWidth(0))
		} else {
			renderVal()
		}
		hRow(0, func() {
			if sub != "" {
				truncTextMiddle(sub, t.Type.Caption, 400, t.Color.FgSecondary, hasDigit(sub))
			}
		}).Style(style.MinHeight(t.Control.SM))
	})
}

func nonEmptyOrMissing(v string) string {
	return pick(strings.TrimSpace(v) == "", "—", v)
}
