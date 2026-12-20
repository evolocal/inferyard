package pages

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	benchmarkInterferenceMaxShown    = 4
	deviceDetailInterferenceMaxShown = 5
	sidebarInterferenceMaxShown      = 3
	autoDeviceRefreshMinInterval     = 20 * time.Second
)

type interferenceProcessItem struct {
	Name           string
	PIDs           []int
	Reasons        []string
	RSSBytes       int64
	GPUMemoryBytes int64
	CPUPercent     float64
	Closable       bool
	Targets        []platforms.ProcessCloseTarget
}

type interferenceProcessReport struct {
	Status       string
	Processes    []interferenceProcessItem
	TotalMatched int
	Truncated    bool
}

func (item interferenceProcessItem) isHighImpact() bool {
	return slices.Contains(item.Reasons, "ai_runtime") || slices.Contains(item.Reasons, "gpu_memory")
}

func (report interferenceProcessReport) hasHighImpact() bool {
	for _, item := range report.Processes {
		if item.isHighImpact() {
			return true
		}
	}
	return false
}

func extractProcessInterference(snapshot deviceObject, excludePIDs ...int) interferenceProcessReport {
	if snapshot == nil {
		return interferenceProcessReport{}
	}
	pi := snapshot.object("process_interference")
	if len(pi) == 0 {
		return interferenceProcessReport{}
	}
	excluded := make(map[int]bool, len(excludePIDs))
	for _, pid := range excludePIDs {
		if pid > 0 {
			excluded[pid] = true
		}
	}

	rawList := pi.list("processes")
	items := make([]interferenceProcessItem, 0, len(rawList))
	filteredCount := 0
	for _, entry := range rawList {
		m := deviceItem(entry)
		if len(m) == 0 {
			continue
		}
		name := strings.TrimSpace(m.valueWithMissing("name", ""))
		if name == "" {
			continue
		}
		pids := deviceIntSlice(m.list("pids"))
		if len(excluded) > 0 && len(pids) > 0 && allPIDsExcluded(pids, excluded) {
			filteredCount++
			continue
		}
		targets := deviceCloseTargets(m.list("targets"), excluded)
		items = append(items, interferenceProcessItem{
			Name:           name,
			PIDs:           pids,
			Reasons:        deviceStringSlice(m.list("reasons")),
			RSSBytes:       deviceInt64Value(m["rss_bytes"]),
			GPUMemoryBytes: deviceInt64Value(m["gpu_memory_bytes"]),
			CPUPercent:     deviceFloat64Value(m["cpu_percent"]),
			Closable:       m.flag("closable") && len(targets) > 0,
			Targets:        targets,
		})
	}

	total := int(deviceInt64Value(pi["total_matched"]))
	if total > 0 && filteredCount > 0 {
		total = max(len(items), total-filteredCount)
	}
	if total < len(items) {
		total = len(items)
	}
	return interferenceProcessReport{
		Status:       strings.TrimSpace(pi.valueWithMissing("status", "")),
		Processes:    items,
		TotalMatched: total,
		Truncated:    pi.flag("truncated") || total > len(items),
	}
}

func allPIDsExcluded(pids []int, excluded map[int]bool) bool {
	for _, pid := range pids {
		if !excluded[pid] {
			return false
		}
	}
	return true
}

func deviceIntSlice(list []any) []int {
	if len(list) == 0 {
		return nil
	}
	out := make([]int, 0, len(list))
	for _, item := range list {
		if v := deviceInt64Value(item); v > 0 {
			out = append(out, int(v))
		}
	}
	return out
}

func deviceCloseTargets(list []any, excluded map[int]bool) []platforms.ProcessCloseTarget {
	if len(list) == 0 {
		return nil
	}
	out := make([]platforms.ProcessCloseTarget, 0, len(list))
	for _, entry := range list {
		m := deviceItem(entry)
		if len(m) == 0 {
			continue
		}
		pid := int(deviceInt64Value(m["pid"]))
		ticks := deviceInt64Value(m["start_ticks"])
		if pid <= 1 || ticks <= 0 || excluded[pid] {
			continue
		}
		out = append(out, platforms.ProcessCloseTarget{PID: pid, StartTicks: ticks})
	}
	return out
}

func deviceStringSlice(list []any) []string {
	if len(list) == 0 {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func deviceInt64Value(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int64(f)
		}
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return int64(x)
		}
	}
	return 0
}

func deviceFloat64Value(v any) float64 {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) {
			return x
		}
	case int:
		return float64(x)
	case int64:
		return float64(x)
	}
	return 0
}

func formatInterferenceBytesCompact(bytes int64) string {
	const gib = int64(1 << 30)
	const mib = int64(1 << 20)
	if bytes >= gib {
		return fmt.Sprintf("%.2f GiB", float64(bytes)/float64(gib))
	}
	return fmt.Sprintf("%.0f MiB", float64(bytes)/float64(mib))
}

func formatInterferenceChipMetric(item interferenceProcessItem) (compact string, fullDetail string, tooltip string) {
	hasAI := slices.Contains(item.Reasons, "ai_runtime")
	hasGPU := slices.Contains(item.Reasons, "gpu_memory")
	hasMem := slices.Contains(item.Reasons, "high_memory")
	hasCPU := slices.Contains(item.Reasons, "high_cpu")

	var shortParts, fullParts []string
	if hasAI {
		lbl := tr("device.interference.reason.ai_runtime")
		shortParts, fullParts = append(shortParts, lbl), append(fullParts, lbl)
	}
	if item.GPUMemoryBytes > 0 {
		vram := trf("device.interference.metric.vram", "size", formatInterferenceBytesCompact(item.GPUMemoryBytes))
		shortParts, fullParts = append(shortParts, vram), append(fullParts, vram)
	} else if hasGPU {
		lbl := tr("device.interference.reason.gpu_memory")
		shortParts, fullParts = append(shortParts, lbl), append(fullParts, lbl)
	}
	if item.RSSBytes > 0 && (hasMem || (!hasAI && !hasGPU && !hasCPU) || (hasAI && item.GPUMemoryBytes == 0 && item.RSSBytes >= 512<<20)) {
		sz := formatInterferenceBytesCompact(item.RSSBytes)
		shortParts = append(shortParts, sz)
		fullParts = append(fullParts, trf("device.interference.metric.memory", "size", sz))
	} else if hasMem {
		lbl := tr("device.interference.reason.high_memory")
		shortParts, fullParts = append(shortParts, lbl), append(fullParts, lbl)
	}
	if item.CPUPercent >= 1 && (hasCPU || item.CPUPercent >= 5) {
		cpu := trf("device.interference.metric.cpu", "percent", strconv.Itoa(int(math.Round(item.CPUPercent))))
		shortParts, fullParts = append(shortParts, cpu), append(fullParts, cpu)
	} else if hasCPU {
		lbl := tr("device.interference.reason.high_cpu")
		shortParts, fullParts = append(shortParts, lbl), append(fullParts, lbl)
	}
	compact = strings.Join(shortParts, " · ")
	fullDetail = strings.Join(fullParts, " · ")
	if fullDetail != "" {
		tooltip = item.Name + " · " + fullDetail
	} else {
		tooltip = item.Name
	}
	return compact, fullDetail, tooltip
}

func (s *viewState) reusableStandalonePIDForBenchmark() int {
	if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok && svc.Pid > 0 {
		return int(svc.Pid)
	}
	return 0
}

func (s *viewState) maybeRefreshBenchmarkDeviceSnapshot() {
	if s.win == nil || s.remoteView() || s.service == nil || s.busy || s.device.Refreshing || s.environmentMissing() {
		return
	}
	now := time.Now()
	if !s.lastAutoDeviceRefresh.IsZero() && now.Sub(s.lastAutoDeviceRefresh) < autoDeviceRefreshMinInterval {
		return
	}
	if s.device.CapturedAt != nil {
		if captured, err := time.Parse(time.RFC3339Nano, *s.device.CapturedAt); err == nil && now.Sub(captured) < autoDeviceRefreshMinInterval {
			return
		}
	}
	s.lastAutoDeviceRefresh = now
	_ = s.service.RefreshDevice()
}

func (s *viewState) renderInterferenceProcessChip(item interferenceProcessItem, warnScale design.StateColorScale, allowClose bool) {
	t := design.TokensOf()
	metric, fullDetail, tip := formatInterferenceChipMetric(item)
	highImpact := item.isHighImpact()
	canClose := allowClose && item.Closable && len(item.Targets) > 0
	chipBg := pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface)
	chipBorder := pick(highImpact, warnScale.Border, t.Color.BorderSubtle)
	metricColor := pick(highImpact, warnScale.Fg, t.Color.FgSecondary)

	padRight := t.Space.Inset.MicroX
	if canClose {
		padRight = t.Space.Inset.MicroY
	}
	chip := ui.Row().Style(
		style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, padRight, t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		style.Radius(t.Radius.SM), style.Background(chipBg), style.BorderWidth(1), style.BorderColor(chipBorder),
	).Label(tip)
	chip.Children(func() {
		ui.Text(item.Name).Style(style.FontSize(currentTheme().Rem(.88)), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
		if metric != "" {
			ui.Text("·").Style(style.FontSize(currentTheme().Rem(.84)), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
			ui.Text(metric).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(metricColor), style.NoShrink(true), style.SingleLine(true))
		}
		if canClose {
			closeLabel := trf("device.interference.close.action", "name", item.Name)
			dangerScale := design.StateScale(design.StateDanger)
			btnAttrs := []style.Attr{
				style.Width(16), style.Height(16), style.NoShrink(true), style.Radius(t.Radius.Full),
				style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
			}
			iconAttrs := []style.Attr{style.Width(10), style.Height(10), style.TextColor(t.Color.FgTertiary)}
			if !s.busy {
				btnAttrs = append(btnAttrs, style.Hover(style.Background(dangerScale.SubtleBg)))
				iconAttrs = append(iconAttrs, style.GroupHover(style.TextColor(dangerScale.Fg)))
			}
			btn := ui.ButtonBase().Group().Role(ui.RoleButton).Style(btnAttrs...).
				Label(closeLabel).Disabled(s.busy)
			btn.Children(func() {
				design.Icon(remixicon.X).Style(iconAttrs...).Role(ui.RoleNone)
			})
			design.Tooltip(btn, closeLabel)
			btn.OnClick(func() {
				s.requestCloseInterferenceProcess(item, fullDetail)
				s.notify()
			})
		}
	})
	design.Tooltip(chip, tip)
}

func (s *viewState) activeRunEnginePID() int {
	if s.remoteView() || s.engineState.Pid <= 0 {
		return 0
	}
	st := strings.TrimSpace(s.engineState.State)
	if st == "" || st == "stopped" || st == "failed" {
		return 0
	}
	if strings.TrimSpace(s.engineState.Origin) == core.EngineOriginStandalone {
		return 0
	}
	return int(s.engineState.Pid)
}

func (s *viewState) renderProcessInterferenceNotice(
	key string,
	show bool,
	snapshot deviceObject,
	maxShown int,
	showRecheck bool,
	excludePIDs ...int,
) {
	c := ui.Current()
	t := design.TokensOf()
	if pid := s.activeRunEnginePID(); pid > 0 {
		excludePIDs = append(excludePIDs, pid)
	}
	report := extractProcessInterference(snapshot, excludePIDs...)
	visible := show && len(report.Processes) > 0
	if maxShown <= 0 {
		maxShown = benchmarkInterferenceMaxShown
	}
	compactHeader := maxShown <= sidebarInterferenceMaxShown
	warnScale := design.StateScale(design.StateWarning)
	elevated := report.hasHighImpact()

	collapseReveal(key, visible, t.Space.Rel.Atomic, func() {
		rowAttrs := []style.Attr{
			style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center),
			style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
			style.Radius(t.Radius.Control),
		}
		switch {
		case c.Preferences().HighContrast:
			rowAttrs = append(rowAttrs, style.Background(t.Color.Surface))
		case elevated:
			rowAttrs = append(rowAttrs, style.Background(warnScale.SubtleBg), style.BorderWidth(1), style.BorderColor(warnScale.Border))
		default:
			rowAttrs = append(rowAttrs, style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
		}
		row := ui.Row().Key(key + "-card").Style(rowAttrs...)
		if c.Preferences().HighContrast {
			borderColor := pick(elevated, warnScale.Solid, t.Color.BorderStrong)
			design.ApplyBorderOverlay(row, 1.5, borderColor, t.Radius.Control)
		}

		row.Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					design.Icon(defaultStateIcon(design.StateWarning)).Style(
						style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(semanticAccentColor(warnScale)),
					).Role(ui.RoleNone)
					ui.Text(tr("device.interference.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary)).Role(ui.RoleStatus)
					if !compactHeader {
						ui.Text("· "+tr("device.interference.hint")).
							Style(style.FontSize(currentTheme().Rem(.86)), style.TextColor(t.Color.FgSecondary))
					}
				})

				allowClose := !s.remoteView() && (s.service != nil || s.closeInterferenceProcessFn != nil)
				limit := min(len(report.Processes), maxShown)
				total := max(report.TotalMatched, len(report.Processes))
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					for _, item := range report.Processes[:limit] {
						s.renderInterferenceProcessChip(item, warnScale, allowClose)
					}
					if remaining := total - limit; remaining > 0 {
						ui.Text(trf("device.interference.more_count", "count", strconv.Itoa(remaining))).
							Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.Padding(t.Space.Inset.MicroY, t.Space.Rel.Atomic))
					}
				})
			})
			if showRecheck && !s.remoteView() && s.service != nil {
				refreshIconButton(tr("device.interference.recheck"), s.device.Refreshing || s.actionBusy("refresh-device")).
					Disabled(s.deviceCollectionBlocked()).OnClick(func() {
					s.refreshDevice()
					s.notify()
				})
			}
		})
	})
}

func (s *viewState) renderBenchmarkProcessInterference(key string, show bool, excludePIDs ...int) {
	if show {
		s.maybeRefreshBenchmarkDeviceSnapshot()
	}
	snapshot, parseErr := parseDeviceSnapshot(s.activeDevice().Snapshot)
	if parseErr != nil {
		snapshot = nil
	}
	s.renderProcessInterferenceNotice(key, show, snapshot, benchmarkInterferenceMaxShown, true, excludePIDs...)
}
