package pages

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	benchmarkInterferenceMaxShown    = 4
	deviceDetailInterferenceMaxShown = 5
	autoDeviceRefreshMinInterval     = 20 * time.Second
)

type interferenceProcessItem struct {
	Name           string
	PIDs           []int
	Reasons        []string
	RSSBytes       int64
	GPUMemoryBytes int64
	CPUPercent     float64
}

type interferenceProcessReport struct {
	Status       string
	Processes    []interferenceProcessItem
	TotalMatched int
	Truncated    bool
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
		items = append(items, interferenceProcessItem{
			Name:           name,
			PIDs:           pids,
			Reasons:        deviceStringSlice(m.list("reasons")),
			RSSBytes:       deviceInt64Value(m["rss_bytes"]),
			GPUMemoryBytes: deviceInt64Value(m["gpu_memory_bytes"]),
			CPUPercent:     deviceFloat64Value(m["cpu_percent"]),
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

func formatInterferenceItemDetail(c *ui.Context, item interferenceProcessItem) string {
	hasAI := slices.Contains(item.Reasons, "ai_runtime")
	hasGPU := slices.Contains(item.Reasons, "gpu_memory")
	hasMem := slices.Contains(item.Reasons, "high_memory")
	hasCPU := slices.Contains(item.Reasons, "high_cpu")

	var parts []string
	if hasAI {
		parts = append(parts, tr(c, "device.interference.reason.ai_runtime"))
	}
	if item.GPUMemoryBytes > 0 {
		parts = append(parts, trf(c, "device.interference.metric.vram", "size", formatInterferenceBytesCompact(item.GPUMemoryBytes)))
	} else if hasGPU {
		parts = append(parts, tr(c, "device.interference.reason.gpu_memory"))
	}
	if item.RSSBytes > 0 && (hasMem || (!hasAI && !hasGPU && !hasCPU) || (hasAI && item.RSSBytes >= 512<<20)) {
		parts = append(parts, trf(c, "device.interference.metric.memory", "size", formatInterferenceBytesCompact(item.RSSBytes)))
	} else if hasMem {
		parts = append(parts, tr(c, "device.interference.reason.high_memory"))
	}
	if item.CPUPercent >= 1 && (hasCPU || item.CPUPercent >= 5) {
		parts = append(parts, trf(c, "device.interference.metric.cpu", "percent", strconv.Itoa(int(math.Round(item.CPUPercent)))))
	} else if hasCPU {
		parts = append(parts, tr(c, "device.interference.reason.high_cpu"))
	}
	return strings.Join(parts, " · ")
}

func formatInterferenceSummary(c *ui.Context, report interferenceProcessReport, maxShown int) string {
	if len(report.Processes) == 0 {
		return ""
	}
	if maxShown <= 0 {
		maxShown = benchmarkInterferenceMaxShown
	}
	limit := min(len(report.Processes), maxShown)
	sep := tr(c, "device.interference.list_sep")
	formatted := make([]string, 0, limit)
	for _, item := range report.Processes[:limit] {
		detail := formatInterferenceItemDetail(c, item)
		if detail != "" {
			formatted = append(formatted, trf(c, "device.interference.item", "name", item.Name, "detail", detail))
		} else {
			formatted = append(formatted, item.Name)
		}
	}
	joined := strings.Join(formatted, sep)
	total := max(report.TotalMatched, len(report.Processes))
	if report.Truncated || total > limit {
		more := trf(c, "device.interference.more", "count", strconv.Itoa(total))
		return trf(c, "device.interference.summary_truncated", "items", joined, "more", more)
	}
	return trf(c, "device.interference.summary", "items", joined)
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

func (s *viewState) renderProcessInterferenceNotice(
	c *ui.Context,
	key string,
	show bool,
	snapshot deviceObject,
	maxShown int,
	showRecheck bool,
	excludePIDs ...int,
) {
	t := tokens(c)
	report := extractProcessInterference(snapshot, excludePIDs...)
	visible := show && len(report.Processes) > 0
	summary := ""
	if visible {
		summary = formatInterferenceSummary(c, report, maxShown)
	}
	var actions func()
	if showRecheck && !s.remoteView() && s.service != nil {
		actions = func() {
			refreshIconButton(c, tr(c, "device.interference.recheck"), s.device.Refreshing || s.actionBusy("refresh-device")).
				Disabled(s.deviceCollectionBlocked()).OnClick(s.refreshDevice)
		}
	}
	collapseReveal(c, key, visible, t.Density.Tight, func() {
		noticeBanner(c, noticeBannerOptions{
			Key:          key + "-notice",
			Kind:         stateWarning,
			Size:         bannerCompact,
			Title:        tr(c, "device.interference.title"),
			Message:      summary,
			Actions:      actions,
			NoTransition: true,
		})
	})
}

func (s *viewState) renderBenchmarkProcessInterference(c *ui.Context, key string, show bool, excludePIDs ...int) {
	if show {
		s.maybeRefreshBenchmarkDeviceSnapshot()
	}
	snapshot, parseErr := parseDeviceSnapshot(s.activeDevice().Snapshot)
	if parseErr != nil {
		snapshot = nil
	}
	s.renderProcessInterferenceNotice(c, key, show, snapshot, benchmarkInterferenceMaxShown, true, excludePIDs...)
}
