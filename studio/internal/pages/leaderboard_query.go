package pages

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

func collectLeaderboardFilterOptions(rows []leaderboardRow) leaderboardFilterOptions {
	hwSet := map[string]string{}
	engSet := map[string]struct{}{}
	quantSet := map[string]struct{}{}
	suiteSet := map[string]struct{}{}
	for _, r := range rows {
		if r.HardwareKey != "" {
			if _, ok := hwSet[r.HardwareKey]; !ok {
				hwSet[r.HardwareKey] = r.HardwareLabel
			}
		}
		if r.Engine != "" {
			engSet[r.Engine] = struct{}{}
		}
		if r.Quantization != "" {
			quantSet[r.Quantization] = struct{}{}
		}
		if r.Suite != "" {
			suiteSet[r.Suite] = struct{}{}
		}
	}
	opts := leaderboardFilterOptions{HWLabels: hwSet}
	for k := range hwSet {
		opts.Hardwares = append(opts.Hardwares, k)
	}
	sort.Slice(opts.Hardwares, func(i, j int) bool {
		return strings.ToLower(hwSet[opts.Hardwares[i]]) < strings.ToLower(hwSet[opts.Hardwares[j]])
	})
	for k := range engSet {
		opts.Engines = append(opts.Engines, k)
	}
	sort.Strings(opts.Engines)
	for k := range quantSet {
		opts.Quants = append(opts.Quants, k)
	}
	sort.Strings(opts.Quants)
	for k := range suiteSet {
		opts.Suites = append(opts.Suites, k)
	}
	sort.Strings(opts.Suites)
	return opts
}

func filterLeaderboardRows(rows []leaderboardRow, f leaderboardFilters) []leaderboardRow {
	q := strings.ToLower(strings.TrimSpace(f.Query))
	out := make([]leaderboardRow, 0, len(rows))
	for _, r := range rows {
		if f.Reasoning != "" && f.Reasoning != leaderboardReasonAll && r.ReasoningMode != f.Reasoning {
			continue
		}
		if f.Hardware != "" && r.HardwareKey != f.Hardware {
			continue
		}
		if f.Engine != "" && r.Engine != f.Engine {
			continue
		}
		if f.Quant != "" && r.Quantization != f.Quant {
			continue
		}
		if f.Suite != "" && r.Suite != f.Suite {
			continue
		}
		if q != "" && !matchesLeaderboardQuery(r, q) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func reconcileLeaderboardFilters(f *leaderboardFilters, opts leaderboardFilterOptions) {
	if f.Hardware != "" && opts.HWLabels[f.Hardware] == "" {
		f.Hardware = ""
	}
	if f.Engine != "" && !containsString(opts.Engines, f.Engine) {
		f.Engine = ""
	}
	if f.Quant != "" && !containsString(opts.Quants, f.Quant) {
		f.Quant = ""
	}
	if f.Suite != "" && !containsString(opts.Suites, f.Suite) {
		f.Suite = ""
	}
	if !isOSOpsSuite(f.Suite) && isLeaderboardOSSortKey(f.SortKey) {
		f.SortKey = leaderboardSortPassRate
		f.SortAsc = false
	}
}

func isLeaderboardOSSortKey(key string) bool {
	return key == leaderboardSortOSWindows || key == leaderboardSortOSLinux || key == leaderboardSortOSMacOS
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func matchesHandleQuery(login, q string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(login))
	if trimmed == "" {
		return false
	}
	return strings.Contains(trimmed, q) || strings.Contains("@"+trimmed, q)
}

func matchesLeaderboardQuery(r leaderboardRow, q string) bool {
	fields := []string{
		r.ModelTitle, r.ArtifactID, r.Quantization, r.Publisher,
		r.HardwareLabel, r.HardwareKey, r.Engine, r.Backend, r.Suite,
	}
	for _, fld := range fields {
		if strings.Contains(strings.ToLower(fld), q) {
			return true
		}
	}
	return matchesHandleQuery(r.Submitter, q)
}

func rowPrimaryMemory(r leaderboardRow) *float64 {
	if r.PeakGPUMemBytes != nil && *r.PeakGPUMemBytes > 0 {
		v := float64(*r.PeakGPUMemBytes)
		return &v
	}
	if r.PeakMemBytes != nil && *r.PeakMemBytes > 0 {
		v := float64(*r.PeakMemBytes)
		return &v
	}
	return nil
}

func compareNullableFloat(a, b *float64, asc bool) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return 1
	}
	if b == nil {
		return -1
	}
	diff := *a - *b
	if math.Abs(diff) < 1e-9 {
		return 0
	}
	if asc {
		if diff < 0 {
			return -1
		}
		return 1
	}
	if diff > 0 {
		return -1
	}
	return 1
}

func sortLeaderboardRows(rows []leaderboardRow, sortKey string, asc bool) []leaderboardRow {
	out := append([]leaderboardRow(nil), rows...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		var cmp int
		switch sortKey {
		case leaderboardSortOSWindows, leaderboardSortOSLinux, leaderboardSortOSMacOS:
			cmp = compareNullableFloat(osOpsPassRateFor(a, sortKey), osOpsPassRateFor(b, sortKey), asc)
		case leaderboardSortSpeed:
			cmp = compareNullableFloat(a.SpeedTPS, b.SpeedTPS, asc)
		case leaderboardSortMemory:
			cmp = compareNullableFloat(rowPrimaryMemory(a), rowPrimaryMemory(b), asc)
		case leaderboardSortLatency:
			cmp = compareNullableFloat(a.LatencyP50Ms, b.LatencyP50Ms, asc)
		case leaderboardSortDate:
			if a.Date != b.Date {
				if asc {
					cmp = strings.Compare(a.Date, b.Date)
				} else {
					cmp = strings.Compare(b.Date, a.Date)
				}
			}
		default:
			cmp = compareNullableFloat(a.PassRate, b.PassRate, asc)
		}
		if cmp != 0 {
			return cmp < 0
		}
		if c := compareNullableFloat(a.SpeedTPS, b.SpeedTPS, false); c != 0 {
			return c < 0
		}
		return a.Key < b.Key
	})
	return out
}

func effectiveLeaderboardGroup(tab int, groupBy string) string {
	if groupBy == "" || groupBy == leaderboardGroupAuto {
		if tab == leaderboardTabSubmissions {
			return leaderboardGroupNone
		}
		return leaderboardGroupModel
	}
	return groupBy
}

func groupLeaderboardRows(rows []leaderboardRow, groupBy string) []leaderboardGroup {
	if groupBy == leaderboardGroupNone {
		groups := make([]leaderboardGroup, 0, len(rows))
		for _, r := range rows {
			groups = append(groups, leaderboardGroup{Key: r.Key, Lead: r})
		}
		return groups
	}
	index := map[string]int{}
	var groups []leaderboardGroup
	for _, r := range rows {
		var key, label string
		switch groupBy {
		case leaderboardGroupHardware:
			key, label = r.HardwareKey, r.HardwareLabel
		case leaderboardGroupEngine:
			key, label = r.Engine, r.Engine
		case leaderboardGroupQuant:
			key, label = r.Quantization, r.Quantization
			if key == "" {
				key, label = "unknown", "—"
			}
		default:
			key, label = r.ModelTitle, r.ModelTitle
		}
		if pos, ok := index[key]; ok {
			groups[pos].Rest = append(groups[pos].Rest, r)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, leaderboardGroup{Key: key, Label: label, Lead: r})
	}
	return groups
}

func computeLeaderboardSummary(rows []leaderboardRow) leaderboardSummary {
	s := leaderboardSummary{TotalRows: len(rows)}
	models := map[string]struct{}{}
	hws := map[string]struct{}{}
	for _, r := range rows {
		if r.ModelTitle != "" {
			models[r.ModelTitle] = struct{}{}
		}
		if r.HardwareKey != "" {
			hws[r.HardwareKey] = struct{}{}
		}
		if r.PassRate != nil && (s.BestPassRate == nil || *r.PassRate > *s.BestPassRate) {
			v := *r.PassRate
			s.BestPassRate = &v
		}
		if r.SpeedTPS != nil && (s.BestSpeed == nil || *r.SpeedTPS > *s.BestSpeed) {
			v := *r.SpeedTPS
			s.BestSpeed = &v
		}
	}
	s.ModelCount = len(models)
	s.HardwareCnt = len(hws)
	return s
}

func formatLeaderboardPassRate(r leaderboardRow) string {
	if r.PassRate == nil {
		return "—"
	}
	pct := fmt.Sprintf("%.1f%%", *r.PassRate*100)
	if r.Passed != nil && r.Total != nil && *r.Total > 0 {
		return fmt.Sprintf("%s (%d/%d)", pct, *r.Passed, *r.Total)
	}
	return pct
}

func formatLeaderboardSpeed(r leaderboardRow) string {
	if r.SpeedTPS == nil {
		return "—"
	}
	base := fmt.Sprintf("%.1f tok/s", *r.SpeedTPS)
	if r.SpeedRange != "" {
		return fmt.Sprintf("%s (%s)", base, r.SpeedRange)
	}
	return base
}

func formatLeaderboardMem(r leaderboardRow) string {
	mem := r.PeakGPUMemBytes
	if mem == nil || *mem <= 0 {
		mem = r.PeakMemBytes
	}
	if mem == nil || *mem <= 0 {
		return "—"
	}
	gib := float64(*mem) / (1024 * 1024 * 1024)
	if gib >= 10 {
		return fmt.Sprintf("%.1f GiB", gib)
	}
	return fmt.Sprintf("%.2f GiB", gib)
}

func formatLeaderboardLatency(r leaderboardRow) string {
	if r.LatencyP50Ms == nil || *r.LatencyP50Ms <= 0 {
		return "—"
	}
	if *r.LatencyP50Ms >= 1000 {
		return fmt.Sprintf("%.2f s", *r.LatencyP50Ms/1000)
	}
	return fmt.Sprintf("%.0f ms", *r.LatencyP50Ms)
}

func formatShortISODate(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 10 {
		return trimmed[:10]
	}
	if trimmed == "" {
		return "—"
	}
	return trimmed
}
